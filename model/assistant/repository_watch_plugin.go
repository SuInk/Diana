// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/netguard"
)

const (
	repositoryWatchPluginID = "official.repository-watch"

	repositoryWatchSettingToken   = "github_token"
	repositoryWatchSettingTimeout = "timeout_seconds"
	repositoryWatchSettingLimit   = "summary_commit_limit"
	repositoryWatchSettingPatch   = "follow_up_include_patch"

	repositoryWatchSettingReleaseNotes      = "release_notes"
	repositoryWatchSettingReleaseNotesLimit = "release_notes_limit"
	// repositoryWatchReleaseBodyMaxRunes 是 Release 正文的读取上限，取 GitHub 自己的
	// 正文长度上限（125000 字符）：推送默认附完整更新说明，读的时候不能先截一刀。
	repositoryWatchReleaseBodyMaxRunes = 125000
	// repositoryWatchReferenceBodyMaxRunes 是跟评参考资料里每段正文的上限，跟评只需要
	// 知道大意，几万字的更新说明整段塞进提示词只会挤掉别的上下文。
	repositoryWatchReferenceBodyMaxRunes = 4000

	// repositoryWatchDefaultTimeoutSeconds 是单次 GitHub 请求的默认上限。
	// 原来是 20 秒：正常一页 PR（约 130KB）连头带体两秒出头就回来了，20 秒看着
	// 很宽。但超时打不中「慢」，打中的是「传到一半停住」——出网绕代理时这种停滞
	// 按十秒计，20 秒刚好卡在上面，于是每天攒出几次 context deadline exceeded，
	// 一轮轮询失败、三五轮攒够就去群里报一次。
	//
	// 订阅是后台任务，等久一点没有代价，等不到才有：超时到了这一轮就整个失败，
	// 而重试要等下一个轮询周期。所以宁可给足——真正兜住「一轮无限期卡着」的是
	// repositoryWatchRoundBudget 那道整轮上限，不是这个数。
	repositoryWatchDefaultTimeoutSeconds = 90

	defaultGitHubAPIURL            = "https://api.github.com"
	repositoryWatchNoReleaseCursor = "__none__"
	repositoryWatchNoPullCursor    = "__none__"
	// repositoryWatchDefaultLimit 是每类动态默认列出的条数，同时用作抓取上限。
	repositoryWatchDefaultLimit = 10
	// 文件概览始终有独立预算；用户明确允许后，patch 另走更严格的文件、hunk 和
	// 上下文窗口预算，不能拿完整 diff 挤掉会话历史。
	repositoryWatchDiffFileLimit   = 12
	repositoryWatchDiffDigestRunes = 1200
	repositoryWatchNoIssueCursor   = "__none__"
)

type RepositoryWatchPlugin struct {
	client  *http.Client
	baseURL string
	// now 只给测试注入时钟；为空时用 time.Now。
	now func() time.Time
	// paceMu / lastRequestAt / requestSpacing 把发往 GitHub 的请求拉开距离，见 awaitRequestSlot。
	// requestSpacing 只有测试会改成 0——几百个桩请求各等 700ms 会让整包测试多跑几分钟。
	paceMu         sync.Mutex
	lastRequestAt  time.Time
	requestSpacing time.Duration
	// divergedMu / diverged 跟踪上游 force-push 或分支重写导致的持久分叉，连续确认多次后
	// 自动重定基线，避免游标永久卡死。
	divergedMu sync.Mutex
	diverged   map[string]repositoryDivergedCommit
	// ghAuthToken 只给凭据检测用（订阅轮询本身不调 gh）；测试注入桩，为空时调服务器上的 gh。
	ghAuthToken func(context.Context) (string, error)
}

// awaitRequestSlot 保证两次 GitHub 请求之间至少隔 repositoryWatchRequestSpacing。
//
// 一轮检查要连打 commits、PR、issue、release、events 五六个接口，原来是背靠背发的：
// 一条链路正在抖的时候，这几个请求全落在同一个抖动窗口里，于是整轮一起失败。拉开
// 之后它们落在不同的时刻，抖动最多打掉其中一个，而不是整轮。
//
// 等待发生在单请求超时开始计时之前（调用方随后才 WithTimeout），所以间隔不会吃掉
// 请求自己的预算。多个订阅同时到点时它们共享同一个节流点，这正是想要的：对 GitHub
// 的总发送速率被压平，而不是每个订阅各自开闸。
func (p *RepositoryWatchPlugin) awaitRequestSlot(ctx context.Context) error {
	p.paceMu.Lock()
	now := p.clock()
	wait := p.requestSpacing - now.Sub(p.lastRequestAt)
	if wait < 0 {
		wait = 0
	}
	p.lastRequestAt = now.Add(wait)
	p.paceMu.Unlock()
	if wait == 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

const (
	// repositoryWatchCheckClockSkew：游标是 __none__ 时拿上次检查的本机时间和 GitHub 的
	// updated_at 比较，留一点余量，免得本机时钟偏快把刚好卡在检查前后的记录漏掉。
	repositoryWatchCheckClockSkew = time.Minute
	// repositoryWatchRequestSpacing 是相邻两次 GitHub 请求之间的最小间隔，见 awaitRequestSlot。
	// 700ms 是按「一轮五六个请求，整体只多花三四秒」定的：订阅半小时一轮，这点延迟
	// 看不出来，但足以让一轮里的请求不再挤在同一个抖动窗口里。
	repositoryWatchRequestSpacing = 700 * time.Millisecond
	// repositoryWatchPageSize 是列表接口的分页大小。原来一律 per_page=100，而每类动态
	// 默认只展示 summary_commit_limit（10）条——多取的九成解析完就扔。取 30 是给
	// 「两轮之间攒了一批」留的余量：命中游标就停，攒多了才会翻第二页。
	repositoryWatchPageSize = 30
	// repositoryWatchIssueScanPages 是没有可用游标时，为了找到最新 issue 最多翻的页数。
	repositoryWatchIssueScanPages = 5
	// repositoryWatchEventPages 是仓库事件流最多翻的页数，GitHub 最多只给 300 条。
	repositoryWatchEventPages = 3
	// repositoryWatchMaxResponseBytes 是单个 GitHub API 响应的读取上限。compare 接口
	// 不论 per_page 多少都会带上整个区间的文件 patch，go-gitea/gitea 这类一次改动大量
	// 语言文件的仓库很容易超过 4 MiB，而游标核对依赖它，截断就整轮失败，所以放宽到 32 MiB。
	repositoryWatchMaxResponseBytes = 32 << 20
	// repositoryWatchReleasePageSize 是 releases 列表的分页大小。每个 Release 都带着
	// 完整的 assets 列表，go-gitea/gitea 这类每版挂几十个二进制的仓库，一页 50 条
	// 就有好几 MiB；取 10 条一页，需要时再往后翻。
	repositoryWatchReleasePageSize = 10
	// repositoryWatchReleasePages 是 releases 最多翻的页数，合计仍覆盖最近 50 个 Release。
	repositoryWatchReleasePages = 5
)

func (p *RepositoryWatchPlugin) clock() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

type repositoryWatchSnapshot struct {
	CommitSHA string
	// CheckedAt 是这次检查开始的时间；作为输入时是上一次成功检查的开始时间。
	// 游标是 __none__ 时，只有在它之后更新的记录才算新动态。
	CheckedAt          time.Time
	PullRequestCursor  string
	IssueCursor        string
	ReleaseTag         string
	ReleasePublishedAt time.Time
	ReleaseID          int64
	StarCount          int
	HasStarCount       bool
	// StarEventID 是最近一条已处理的 WatchEvent id，空串表示还没初始化过。
	StarEventID string
	// StarEventAt 是那条事件的 GitHub 时间，只在 id 被挤出事件窗口时当兜底用。
	StarEventAt          time.Time
	StarNotifiedCount    int
	HasStarNotifiedCount bool
	previous             *repositoryWatchSnapshot
	repository           string
	branch               string
	selection            repositoryWatchSelection
}

// repositoryWatchStarState 是 Star 监控这一轮要写回的游标。
type repositoryWatchStarState struct {
	Count   int
	EventID string
	EventAt time.Time
}

type repositoryWatchSelection struct {
	BlockedUsers []string
	Commits      bool
	PullRequests bool
	Issues       bool
	Releases     bool
	Stars        bool
	// Diff 只在这一轮确实有人要读 diff 时才置位（目前是跟评）。通知正文从不展示
	// diff，无条件拉取等于每轮白花一次 compare 加每个 PR 一次 files。
	Diff bool
	// PullRequestEvents / IssueEvents / ReleaseKinds 为 nil 时兼容旧订阅并表示全选；
	// 显式空数组表示全不选。
	PullRequestEvents []string
	IssueEvents       []string
	ReleaseKinds      []string
}

// wants 判断某一类动态要不要报。nil 是旧订阅的“未存字段”，仍按全选处理；
// 非 nil 空数组是用户明确取消全部勾选。
func (s repositoryWatchSelection) wants(kinds []string, status string) bool {
	if kinds == nil {
		return true
	}
	return slices.Contains(kinds, strings.ToLower(strings.TrimSpace(status)))
}

type repositoryWatchChange struct {
	blockedStarCount int
	Repository       string                       `json:"repository"`
	Description      string                       `json:"description,omitempty"`
	Branch           string                       `json:"branch,omitempty"`
	Commits          []repositoryWatchCommit      `json:"commits,omitempty"`
	CommitDiff       *repositoryWatchDiff         `json:"commit_diff,omitempty"`
	PullRequests     []repositoryWatchPullRequest `json:"pull_requests,omitempty"`
	Issues           []repositoryWatchIssue       `json:"issues,omitempty"`
	Releases         []repositoryWatchRelease     `json:"releases,omitempty"`
	Stars            *repositoryWatchStarChange   `json:"stars,omitempty"`
	// Private 是这一轮顺带读到的仓库可见性，没读就是 nil。
	Private   *bool `json:"-"`
	Truncated bool  `json:"commits_truncated,omitempty"`
	// OmittedCommits 是超出「摘要动态上限」而没有列出的提交数，只影响通知末尾那句提示。
	OmittedCommits int                     `json:"omitted_commits,omitempty"`
	Snapshot       repositoryWatchSnapshot `json:"-"`
}

type repositoryWatchCommit struct {
	SHA      string    `json:"sha"`
	Title    string    `json:"title"`
	Author   string    `json:"author,omitempty"`
	URL      string    `json:"url,omitempty"`
	PushedAt time.Time `json:"pushed_at,omitempty"`
}

type repositoryWatchRelease struct {
	Tag         string    `json:"tag"`
	Name        string    `json:"name,omitempty"`
	Body        string    `json:"body,omitempty"`
	URL         string    `json:"url,omitempty"`
	PublishedAt time.Time `json:"published_at,omitempty"`
	Prerelease  bool      `json:"prerelease,omitempty"`
}

type repositoryWatchPullRequest struct {
	Number         int                       `json:"number"`
	Title          string                    `json:"title"`
	Body           string                    `json:"body,omitempty"`
	Author         string                    `json:"author,omitempty"`
	Status         string                    `json:"status"`
	URL            string                    `json:"url,omitempty"`
	BaseBranch     string                    `json:"base_branch,omitempty"`
	HeadBranch     string                    `json:"head_branch,omitempty"`
	MergeCommitSHA string                    `json:"merge_commit_sha,omitempty"`
	UpdatedAt      time.Time                 `json:"updated_at,omitempty"`
	OccurredAt     time.Time                 `json:"occurred_at,omitempty"`
	Files          []repositoryWatchDiffFile `json:"files,omitempty"`
	FilesTruncated bool                      `json:"files_truncated,omitempty"`
	// Commits 是本次更新里新推上来的提交；PR 只说「有更新」看不出改了什么，
	// 点进去才知道，通知里直接列出来省一次跳转。
	Commits        []repositoryWatchPullCommit `json:"commits,omitempty"`
	OmittedCommits int                         `json:"omitted_commits,omitempty"`
	// RewrittenCommits 是这轮被变基或强推重写、但内容并非新写的提交数。
	RewrittenCommits int `json:"rewritten_commits,omitempty"`

	Comments          []repositoryWatchComment `json:"comments,omitempty"`
	CommentsTruncated bool                     `json:"comments_truncated,omitempty"`
}

// repositoryWatchPullCommit 是 PR 里的一条提交，只留通知要用的字段。
type repositoryWatchPullCommit struct {
	SHA         string    `json:"sha"`
	Title       string    `json:"title"`
	Author      string    `json:"author,omitempty"`
	CommittedAt time.Time `json:"committed_at,omitempty"`
}

type repositoryWatchIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	Author    string    `json:"author,omitempty"`
	Status    string    `json:"status"`
	URL       string    `json:"url,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	ClosedAt  time.Time `json:"closed_at,omitempty"`
	// ReopenedAt 是最近一次被重新打开的时间；只有这轮真的重开了才填。
	ReopenedAt time.Time `json:"reopened_at,omitempty"`

	Comments          []repositoryWatchComment `json:"comments,omitempty"`
	CommentsTruncated bool                     `json:"comments_truncated,omitempty"`
}

type repositoryWatchDiff struct {
	Base           string                    `json:"base,omitempty"`
	Head           string                    `json:"head,omitempty"`
	TotalCommits   int                       `json:"total_commits,omitempty"`
	AheadBy        int                       `json:"ahead_by,omitempty"`
	Files          []repositoryWatchDiffFile `json:"files,omitempty"`
	FilesTruncated bool                      `json:"files_truncated,omitempty"`
}

type repositoryWatchDiffFile struct {
	Filename  string `json:"filename"`
	Status    string `json:"status,omitempty"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
	Changes   int    `json:"changes,omitempty"`
	Patch     string `json:"patch,omitempty"`
}

type repositoryWatchDiffFilePayload struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Changes   int    `json:"changes"`
	Patch     string `json:"patch"`
}

type repositoryWatchStarChange struct {
	Previous   int                        `json:"previous"`
	Current    int                        `json:"current"`
	Delta      int                        `json:"delta"`
	URL        string                     `json:"url,omitempty"`
	AddedUsers []repositoryWatchStargazer `json:"added_users,omitempty"`
	Milestones []int                      `json:"milestones,omitempty"`
	DetectedAt time.Time                  `json:"detected_at,omitempty"`
}

type repositoryWatchStargazer struct {
	// ID 是 WatchEvent 的事件 ID：不可变、一次性，用它去重就不会重复播报。
	ID        string    `json:"id,omitempty"`
	Login     string    `json:"login"`
	URL       string    `json:"url,omitempty"`
	StarredAt time.Time `json:"starred_at,omitempty"`
}

func NewRepositoryWatchPlugin(client *http.Client) *RepositoryWatchPlugin {
	return newRepositoryWatchPlugin(client, defaultGitHubAPIURL)
}

func newRepositoryWatchPlugin(client *http.Client, baseURL string) *RepositoryWatchPlugin {
	if client == nil {
		client = &http.Client{}
	}
	return &RepositoryWatchPlugin{
		client:         client,
		baseURL:        strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		requestSpacing: repositoryWatchRequestSpacing,
	}
}

func (p *RepositoryWatchPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:            repositoryWatchPluginID,
		Name:          "仓库订阅",
		Version:       "0.2.14",
		Description:   "在 WebUI 监控公开或私有 GitHub 仓库的 Commit、PR、Issue、Release 与 Star；检测到动态后生成事实摘要并通知指定群聊或私聊对象。私有仓库的推送默认打码：不写仓库路径、账号名和链接，可为每个订阅设置显示名。",
		Official:      true,
		BuiltIn:       true,
		CanAskAgent:   true,
		ReportsErrors: true,
		Permissions:   []string{"network:https", "task:persistent", "message:send", "llm:generate"},
		Settings: []PluginSettingSpec{
			{
				Key:         pluginSettingAskAgent,
				Label:       "允许机器人跟评",
				Description: "事实清单发出去之后，让机器人像群成员那样再顺口说一句反应。它只是感想，不承载「改了什么」——那些以清单为准。关闭后只发送确定性的变更明细。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			followUpPromptSetting(),
			{
				Key:         repositoryWatchSettingPatch,
				Label:       "跟评读取受限代码片段",
				Description: "允许把本轮 PR/Commit 中经过文件数、hunk 数和上下文预算裁剪的 patch 交给模型，让跟评能检查具体实现。默认关闭，尤其是私有仓库：开启表示同意将受限代码片段发送给当前 LLM Provider。",
				Type:        PluginSettingTypeBool,
				Default:     false,
			},
			{
				Key:         repositoryWatchSettingToken,
				Label:       "GitHub Token",
				Description: "Fine-grained token 只访问选定仓库和明确权限，适合按仓库最小授权；Classic token 权限范围更大，适合查看未加入白名单的仓库、跨账号或组织访问及更多旧版 API。公开仓库也可匿名读取，但配置 Token 后请求额度更高。保存后不会回显。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         repositoryCredentialSettingList,
				Label:       "GitHub 凭据列表",
				Description: "由凭据编辑器维护；每条凭据有自己的名字和认证方式，仓库可在「仓库管理」里各自选用。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         repositoryCredentialSettingTokens,
				Label:       "GitHub 凭据密钥",
				Description: "由凭据编辑器维护；每条凭据的 Token 独立保存且不会回显。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         repositoryCredentialSettingConfigured,
				Label:       "已配置 Token 的凭据",
				Description: "由凭据编辑器维护。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         repositoryCredentialSettingBindings,
				Label:       "仓库使用的凭据",
				Description: "由仓库管理维护；未指定的仓库使用公共 Token。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         repositoryWatchSettingTimeout,
				Label:       "仓库检查超时",
				Description: "单次 GitHub 请求的最长等待时间。超时会算作一次检查失败，连续失败到阈值才会告警。",
				Type:        PluginSettingTypeNumber,
				Default:     repositoryWatchDefaultTimeoutSeconds,
				Min:         settingRange(5),
				Max:         settingRange(300),
				Step:        1,
				Unit:        "秒",
			},
			{
				Key:         recurringFailureAlertSettingKey,
				Label:       "连续失败几次才报",
				Description: "订阅连着失败到这个次数才在聊天里说一声，一轮故障只报一次，恢复后再说一声好了。抖一下就报警只会让人不再看这类消息。报不报看下面的「发送错误通知」和机器人配置里的「出错时在聊天里提示」，任一关着都不报。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultRecurringFailureAlertThreshold,
				Min:         settingRange(1),
				Max:         settingRange(maxRecurringFailureAlertThreshold),
				Step:        1,
				Unit:        "次",
			},
			{
				Key:         repositoryWatchSettingLimit,
				Label:       "每类动态展示条数",
				Description: "一次检查里 Commit、PR、Issue、Release 各自最多列出多少条。超出的提交会在末尾注明还剩多少条未列出，游标仍会推进到最新动态。",
				Type:        PluginSettingTypeNumber,
				Default:     repositoryWatchDefaultLimit,
				Min:         settingRange(1),
				Max:         settingRange(30),
				Step:        1,
				Unit:        "条",
			},
			{
				Key:         repositoryWatchSettingReleaseNotes,
				Label:       "Release 推送附带更新说明",
				Description: "发布新版本时，在推送的链接下面附上 Release 正文。Markdown 会整理成纯文本（保留段落、列表和链接），太长时按平台消息长度自动分成几条发送。私有仓库打码推送时不附正文。关闭后只推版本号、发布时间和链接。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         repositoryWatchSettingReleaseNotesLimit,
				Label:       "更新说明字数上限",
				Description: "Release 更新说明最多显示多少字，超出部分在整行处截断并提示去 Release 页面看完整内容。0 表示完整显示。",
				Type:        PluginSettingTypeNumber,
				Default:     0,
				Min:         settingRange(0),
				Max:         settingRange(repositoryWatchReleaseBodyMaxRunes),
				Step:        100,
				Unit:        "字",
			},
			{
				Key:         repositoryWatchSettingTemplateHeader,
				Label:       "推送模板",
				Description: "整条通知的组装格式，可用 {repository} {summary} {body}。{body} 是五类动态的事实清单，排版固定为「类型 + 标识 + 标题」加「谁于何时做了什么 · 链接」两行。单独一行写 " + notificationSplitMarker + " 表示从这里分成下一条消息发送，删掉那一行则合并成一条。占位符所在行替换后为空会整行删除。",
				Type:        PluginSettingTypeText,
				Rows:        10,
				Default:     "",
				Fallback:    repositoryWatchDefaultHeaderTemplate,
			},
		},
	}
}

// MergeSecretSetting 按凭据 ID 合并 Token：界面只提交本次真的输入了的那几条，没提交
// 的沿用已存值，提交空串表示删除。和「用户 GitHub Token」用的是同一套做法。
func (p *RepositoryWatchPlugin) MergeSecretSetting(key, previous, submitted string) (string, error) {
	if key != repositoryCredentialSettingTokens {
		return submitted, nil
	}
	current := parseRepositoryCredentialTokens(previous)
	var updates map[string]*string
	if err := json.Unmarshal([]byte(submitted), &updates); err != nil {
		return "", fmt.Errorf("diana: invalid credential token update")
	}
	for rawID, token := range updates {
		id := strings.TrimSpace(rawID)
		if id == "" {
			return "", fmt.Errorf("diana: invalid credential token update")
		}
		if token == nil || strings.TrimSpace(*token) == "" {
			delete(current, id)
			continue
		}
		current[id] = strings.TrimSpace(*token)
	}
	if len(current) == 0 {
		return "", nil
	}
	body, err := json.Marshal(current)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (*RepositoryWatchPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func normalizeGitHubRepository(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("repository 不能为空，请使用 owner/repo 或 GitHub 仓库链接")
	}
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		if !strings.EqualFold(parsed.Hostname(), "github.com") {
			return "", fmt.Errorf("当前只支持 github.com 仓库")
		}
		raw = strings.Trim(parsed.Path, "/")
	}
	raw = strings.TrimSuffix(strings.TrimSpace(raw), ".git")
	parts := strings.Split(raw, "/")
	if len(parts) != 2 || strings.EqualFold(parts[0], "github.com") || !validGitHubPathPart(parts[0]) || !validGitHubPathPart(parts[1]) {
		return "", fmt.Errorf("repository 格式不正确，请使用 owner/repo 或完整 GitHub 仓库链接")
	}
	return parts[0] + "/" + parts[1], nil
}

func validGitHubPathPart(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '-' || char == '_' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func (p *RepositoryWatchPlugin) snapshot(ctx context.Context, repository, branch string, watchCommits, watchReleases bool, settings SettingValues) (repositoryWatchSnapshot, error) {
	return p.snapshotSelected(ctx, repository, branch, repositoryWatchSelection{Commits: watchCommits, Releases: watchReleases}, settings)
}

func (p *RepositoryWatchPlugin) snapshotSelected(ctx context.Context, repository, branch string, selection repositoryWatchSelection, settings SettingValues) (repositoryWatchSnapshot, error) {
	change, err := p.checkSelected(ctx, repository, branch, repositoryWatchSnapshot{}, selection, settings)
	if err != nil {
		return repositoryWatchSnapshot{}, err
	}
	return change.Snapshot, nil
}

func (p *RepositoryWatchPlugin) check(ctx context.Context, repository, branch, commitCursor, releaseCursor string, watchCommits, watchReleases bool, settings SettingValues) (repositoryWatchChange, error) {
	return p.checkSelected(ctx, repository, branch, repositoryWatchSnapshot{CommitSHA: commitCursor, ReleaseTag: releaseCursor}, repositoryWatchSelection{Commits: watchCommits, Releases: watchReleases}, settings)
}

func (p *RepositoryWatchPlugin) checkSelected(ctx context.Context, repository, branch string, cursor repositoryWatchSnapshot, selection repositoryWatchSelection, settings SettingValues) (repositoryWatchChange, error) {
	if p == nil || p.client == nil {
		return repositoryWatchChange{}, fmt.Errorf("repository watch: plugin is not configured")
	}
	// 五类都不选是允许的：只拿这个仓库做 Issue 管理、不要动态推送。下面每类抓取都按
	// 自己的开关跳过，这时一次 GitHub 请求都不发。
	cursor.previous = nil
	change := repositoryWatchChange{Repository: repository, Branch: branch, Snapshot: repositoryWatchSnapshot{CheckedAt: p.clock(), previous: &cursor, repository: repository, branch: branch, selection: selection}}
	var errs []error
	if selection.Commits {
		commits, snapshot, truncated, err := p.fetchCommits(ctx, repository, branch, cursor.CommitSHA, settings, selection.BlockedUsers...)
		if err != nil {
			errs = append(errs, err)
		} else {
			change.Commits = commits
			change.Snapshot.CommitSHA = snapshot
			change.Truncated = truncated
		}
	}
	var pullRequestCommitSHAs map[int]map[string]bool
	if selection.PullRequests {
		pullRequests, snapshot, commitSHAs, err := p.fetchPullRequests(ctx, repository, branch, cursor.PullRequestCursor, cursor.CheckedAt, selection, settings)
		if err != nil {
			errs = append(errs, err)
		} else {
			change.PullRequests = pullRequests
			change.Snapshot.PullRequestCursor = snapshot
			pullRequestCommitSHAs = commitSHAs
		}
	}
	if selection.Commits && selection.PullRequests && len(change.Commits) > 0 && len(change.PullRequests) > 0 {
		change.Commits = p.foldMergedPullRequestCommits(ctx, repository, change.Commits, change.PullRequests, pullRequestCommitSHAs, settings)
	}
	if selection.Issues {
		issues, snapshot, err := p.fetchIssues(ctx, repository, cursor.IssueCursor, cursor.CheckedAt, selection, settings)
		if err != nil {
			errs = append(errs, err)
		} else {
			change.Issues = issues
			change.Snapshot.IssueCursor = snapshot
		}
	}
	if selection.Releases {
		releases, snapshot, err := p.fetchReleases(ctx, repository, cursor, selection, settings)
		if err != nil {
			errs = append(errs, err)
		} else {
			change.Releases = releases
			change.Snapshot.ReleaseTag = snapshot.ReleaseTag
			change.Snapshot.ReleasePublishedAt = snapshot.ReleasePublishedAt
			change.Snapshot.ReleaseID = snapshot.ReleaseID
		}
	}
	if selection.Stars {
		stars, state, err := p.fetchStars(ctx, repository, cursor, settings)
		if err != nil {
			errs = append(errs, err)
		} else {
			change.Stars = stars
			change.Snapshot.StarCount = state.Count
			change.Snapshot.HasStarCount = true
			change.Snapshot.StarEventID = state.EventID
			change.Snapshot.StarEventAt = state.EventAt
		}
	}
	if change.Stars != nil && len(selection.BlockedUsers) > 0 {
		kept := make([]repositoryWatchStargazer, 0, len(change.Stars.AddedUsers))
		for _, user := range change.Stars.AddedUsers {
			if repositoryWatchUserBlocked(selection.BlockedUsers, user.Login) {
				change.blockedStarCount++
				continue
			}
			kept = append(kept, user)
		}
		change.Snapshot.StarCount = max(change.Snapshot.StarCount, change.Stars.Current)
		change.Stars.AddedUsers = kept
		change.Stars.Delta = len(kept)
		if len(kept) == 0 {
			change.Stars = nil
		}
	}
	if len(errs) > 0 {
		return repositoryWatchChange{}, errors.Join(errs...)
	}
	if err := p.populateRepositoryComments(ctx, &change, cursor, selection, settings); err != nil {
		return repositoryWatchChange{}, err
	}
	if len(change.PullRequests) > 0 && len(change.Commits) > 0 {
		change.Commits = commitsWithoutPullRequestMerges(change.Commits, change.PullRequests)
	}
	// diff 拉取放在最后，且只在这一轮有人要读时才做：拉失败不影响这条动态本身，
	// 通知照发，跟评退化成只看事实清单。
	if selection.Diff && len(selection.BlockedUsers) == 0 && len(change.Commits) > 0 && strings.TrimSpace(cursor.CommitSHA) != "" && strings.TrimSpace(change.Snapshot.CommitSHA) != "" {
		diff, err := p.fetchCommitDiff(ctx, repository, cursor.CommitSHA, change.Snapshot.CommitSHA, settings)
		if err != nil {
			diff, err = p.fetchSingleCommitDiff(ctx, repository, change.Snapshot.CommitSHA, settings)
		}
		if err == nil {
			change.CommitDiff = diff
		}
	}
	// 跟评需要知道仓库本身是做什么的。只在确实有动态且开启跟评时读取，
	// 避免每个空轮询都额外消耗一次 GitHub API 请求。
	if selection.Diff && (len(change.Commits) > 0 || len(change.PullRequests) > 0 || len(change.Issues) > 0 || len(change.Releases) > 0 || change.Stars != nil) {
		if description, private, err := p.fetchRepositoryInfo(ctx, repository, settings); err == nil {
			change.Description = description
			change.Private = &private
		}
	}
	return change, nil
}

// fetchRepositoryInfo 读仓库简介和是否私有，一次请求两样都有。
func (p *RepositoryWatchPlugin) fetchRepositoryInfo(ctx context.Context, repository string, settings SettingValues) (string, bool, error) {
	var payload struct {
		Description string `json:"description"`
		Private     bool   `json:"private"`
	}
	if err := p.getJSON(ctx, "/repos/"+repository, settings, &payload); err != nil {
		return "", false, fmt.Errorf("读取 %s 仓库信息: %w", repository, err)
	}
	return truncateRunes(strings.TrimSpace(payload.Description), 1000), payload.Private, nil
}

func (p *RepositoryWatchPlugin) fetchCommitDiff(ctx context.Context, repository, base, head string, settings SettingValues) (*repositoryWatchDiff, error) {
	var payload struct {
		TotalCommits int                              `json:"total_commits"`
		AheadBy      int                              `json:"ahead_by"`
		Files        []repositoryWatchDiffFilePayload `json:"files"`
	}
	path := "/repos/" + repository + "/compare/" + url.PathEscape(strings.TrimSpace(base)) + "..." + url.PathEscape(strings.TrimSpace(head))
	if err := p.getJSON(ctx, path, settings, &payload); err != nil {
		return nil, fmt.Errorf("读取 %s commit diff: %w", repository, err)
	}
	files, truncated := repositoryWatchDiffFiles(payload.Files, repositoryWatchDiffFileLimit)
	return &repositoryWatchDiff{
		Base: strings.TrimSpace(base), Head: strings.TrimSpace(head), TotalCommits: payload.TotalCommits,
		AheadBy: payload.AheadBy, Files: files, FilesTruncated: truncated,
	}, nil
}

// fetchSingleCommitDiff 是 compare 失败时的兜底：强推之后旧游标可能已经不在仓库里，
// compare 会 404，但最新那个 commit 自己的 diff 还拿得到。
func (p *RepositoryWatchPlugin) fetchSingleCommitDiff(ctx context.Context, repository, sha string, settings SettingValues) (*repositoryWatchDiff, error) {
	var payload struct {
		Files []repositoryWatchDiffFilePayload `json:"files"`
	}
	path := "/repos/" + repository + "/commits/" + url.PathEscape(strings.TrimSpace(sha))
	if err := p.getJSON(ctx, path, settings, &payload); err != nil {
		return nil, fmt.Errorf("读取 %s commit %s diff: %w", repository, sha, err)
	}
	files, truncated := repositoryWatchDiffFiles(payload.Files, repositoryWatchDiffFileLimit)
	return &repositoryWatchDiff{Head: strings.TrimSpace(sha), TotalCommits: 1, AheadBy: 1, Files: files, FilesTruncated: truncated}, nil
}

func (p *RepositoryWatchPlugin) fetchPullRequestFiles(ctx context.Context, repository string, number int, settings SettingValues) ([]repositoryWatchDiffFile, bool, error) {
	var payload []repositoryWatchDiffFilePayload
	path := fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100", repository, number)
	if err := p.getJSON(ctx, path, settings, &payload); err != nil {
		return nil, false, fmt.Errorf("读取 %s PR #%d diff: %w", repository, number, err)
	}
	files, truncated := repositoryWatchDiffFiles(payload, repositoryWatchDiffFileLimit)
	return files, truncated, nil
}

func repositoryWatchDiffFiles(payload []repositoryWatchDiffFilePayload, limit int) ([]repositoryWatchDiffFile, bool) {
	if limit <= 0 {
		limit = repositoryWatchDiffFileLimit
	}
	ranked := append([]repositoryWatchDiffFilePayload(nil), payload...)
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].Changes > ranked[j].Changes
	})
	files := make([]repositoryWatchDiffFile, 0, min(limit, len(payload)))
	for _, item := range ranked {
		if len(files) >= limit {
			break
		}
		files = append(files, repositoryWatchDiffFile{
			Filename: strings.TrimSpace(item.Filename), Status: strings.TrimSpace(item.Status),
			Additions: item.Additions, Deletions: item.Deletions, Changes: item.Changes,
			Patch: strings.TrimSpace(item.Patch),
		})
	}
	return files, len(payload) > limit
}

func (p *RepositoryWatchPlugin) fetchCommits(ctx context.Context, repository, branch, cursor string, settings SettingValues, blockedUsers ...string) ([]repositoryWatchCommit, string, bool, error) {
	query := url.Values{"per_page": {strconv.Itoa(repositoryWatchPageSize)}}
	if strings.TrimSpace(branch) != "" {
		query.Set("sha", strings.TrimSpace(branch))
	}
	var payload []repositoryCommitRecord
	if err := p.getJSON(ctx, "/repos/"+repository+"/commits?"+query.Encode(), settings, &payload); err != nil {
		return nil, "", false, fmt.Errorf("读取 %s commits: %w", repository, err)
	}
	if len(payload) == 0 {
		if strings.TrimSpace(cursor) != "" {
			logRepositoryOpaqueCursorRetained(repository, "commit", cursor, "", "empty_response")
			return nil, cursor, false, nil
		}
		return nil, "", false, fmt.Errorf("仓库 %s 没有可监控的 commit", repository)
	}
	latest := strings.TrimSpace(payload[0].SHA)
	if latest == "" {
		return nil, cursor, false, fmt.Errorf("仓库 %s 返回了没有 SHA 的 commit", repository)
	}
	if strings.TrimSpace(cursor) == "" {
		return nil, latest, false, nil
	}
	found := false
	for _, item := range payload {
		if item.SHA == cursor {
			found = true
			break
		}
	}
	limit := settings.Int(repositoryWatchSettingLimit, repositoryWatchDefaultLimit)
	verifiedTotal := 0
	if !found {
		verified, total, forward, rebased, err := p.forwardCommitRange(ctx, repository, branch, cursor, latest, limit, settings)
		if err != nil {
			return nil, cursor, false, err
		}
		if rebased {
			return nil, latest, false, nil
		}
		if !forward {
			return nil, cursor, false, nil
		}
		payload, verifiedTotal = verified, total
	} else {
		p.clearDivergedCommit(repository, branch, cursor)
	}
	commits := make([]repositoryWatchCommit, 0, min(limit, len(payload)))
	newCommitCount := 0
	for _, item := range payload {
		if item.SHA == cursor {
			break
		}
		if item.Author != nil && repositoryWatchUserBlocked(blockedUsers, item.Author.Login) {
			continue
		}
		newCommitCount++
		if len(commits) >= limit {
			continue
		}
		author := strings.TrimSpace(item.Commit.Author.Name)
		if item.Author != nil && strings.TrimSpace(item.Author.Login) != "" {
			author = strings.TrimSpace(item.Author.Login)
		}
		commits = append(commits, repositoryWatchCommit{
			SHA:      item.SHA,
			Title:    firstLine(item.Commit.Message),
			Author:   author,
			URL:      item.HTMLURL,
			PushedAt: item.Commit.Author.Date,
		})
	}
	return commits, latest, max(newCommitCount, verifiedTotal) > limit, nil
}

// repositoryWatchPullRecord 是两种来源（GraphQL、REST）统一后的 PR 记录。
// 字段就是通知真正用得到的那些——REST 的 /pulls 每条还会附带 head 和 base 两份完整
// 仓库对象，占掉响应的六成，解析完直接丢。
type repositoryWatchPullRecord struct {
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	State          string     `json:"state"`
	HTMLURL        string     `json:"html_url"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	User           struct {
		Login string `json:"login"`
	} `json:"user"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func (p *RepositoryWatchPlugin) fetchPullRequests(ctx context.Context, repository, branch, cursor string, previousCheckAt time.Time, selection repositoryWatchSelection, settings SettingValues) ([]repositoryWatchPullRequest, string, map[int]map[string]bool, error) {
	payload, err := p.collectPullRecords(ctx, repository, branch, settings)
	if err != nil {
		return nil, "", nil, fmt.Errorf("读取 %s pull requests: %w", repository, err)
	}
	branch = strings.TrimSpace(branch)
	filtered := payload[:0]
	for _, item := range payload {
		if branch == "" || strings.EqualFold(strings.TrimSpace(item.Base.Ref), branch) {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == 0 {
		return nil, observedRepositoryWatchCursor(repository, "pull_request", cursor, repositoryWatchNoPullCursor), nil, nil
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt) || filtered[i].UpdatedAt.Equal(filtered[j].UpdatedAt) && filtered[i].Number > filtered[j].Number
	})
	observed := repositoryWatchNoPullCursor
	for _, item := range filtered {
		observed = advanceRepositoryWatchCursor(observed, repositoryWatchPullCursor(item.UpdatedAt, item.Number))
	}
	latest := observedRepositoryWatchCursor(repository, "pull_request", cursor, observed)
	if strings.TrimSpace(cursor) == "" {
		return nil, latest, nil, nil
	}
	limit := settings.Int(repositoryWatchSettingLimit, repositoryWatchDefaultLimit)
	result := make([]repositoryWatchPullRequest, 0, min(limit, len(filtered)))
	// 每条 PR 的全量提交 SHA：合并折叠复用它，不再为同一个 PR 重复请求一次提交列表。
	commitSHAs := make(map[int]map[string]bool, min(limit, len(filtered)))
	for _, item := range filtered {
		if !repositoryWatchRecordAfterCursor(item.UpdatedAt, item.Number, cursor, previousCheckAt) {
			continue
		}
		if len(result) >= limit {
			continue
		}
		status := "updated"
		occurredAt := item.UpdatedAt
		switch {
		case item.MergedAt != nil && !item.MergedAt.IsZero():
			status = "merged"
			occurredAt = *item.MergedAt
		case strings.EqualFold(item.State, "closed"):
			status = "closed"
			// 关闭时间用 closed_at，不能用 updated_at：PR 关掉之后还能被评论，
			// 那会把 updated_at 顶到今天，通知就成了「关闭于（刚刚）」。
			if item.ClosedAt != nil && !item.ClosedAt.IsZero() {
				occurredAt = *item.ClosedAt
			}
		case item.CreatedAt.Equal(item.UpdatedAt):
			status = "opened"
			occurredAt = item.CreatedAt
		}
		if repositoryWatchUserBlocked(selection.BlockedUsers, item.User.Login) || !selection.wants(selection.PullRequestEvents, status) {
			// 这类动态没订阅：连提交列表都不用拉。被跳过的合并 PR 也就不再替它带来的
			// 提交挡枪了——真想少看那些提交，把 Commit 一起关掉。
			continue
		}
		// 新建的 PR 列出全部提交，更新的只列这轮新推上来的。
		since := time.Time{}
		if status == "updated" {
			since = repositoryWatchPullCursorTime(cursor)
		}
		commits, omittedCommits, rewrittenCommits, allSHAs, err := p.fetchPullRequestCommits(ctx, repository, item.Number, since, limit, settings, selection.BlockedUsers...)
		if err != nil {
			return nil, "", nil, err
		}
		commitSHAs[item.Number] = allSHAs
		var files []repositoryWatchDiffFile
		filesTruncated := false
		if selection.Diff && len(selection.BlockedUsers) == 0 {
			// 拉不到就算了：PR 条目本身照常播报，跟评少一份参考资料而已。
			if fetched, truncated, fileErr := p.fetchPullRequestFiles(ctx, repository, item.Number, settings); fileErr == nil {
				files, filesTruncated = fetched, truncated
			}
		}
		result = append(result, repositoryWatchPullRequest{
			Number:         item.Number,
			Title:          strings.TrimSpace(item.Title),
			Body:           truncateRunes(strings.TrimSpace(item.Body), 4000),
			Author:         strings.TrimSpace(item.User.Login),
			Status:         status,
			URL:            strings.TrimSpace(item.HTMLURL),
			BaseBranch:     strings.TrimSpace(item.Base.Ref),
			HeadBranch:     strings.TrimSpace(item.Head.Ref),
			MergeCommitSHA: strings.TrimSpace(item.MergeCommitSHA),
			UpdatedAt:      item.UpdatedAt, OccurredAt: occurredAt,
			Files:            files,
			FilesTruncated:   filesTruncated,
			Commits:          commits,
			OmittedCommits:   omittedCommits,
			RewrittenCommits: rewrittenCommits,
		})
	}
	return result, latest, commitSHAs, nil
}

// repositoryWatchPullCursorTime 取出游标里的时间部分，也就是上一轮轮询的水位线。
// 游标缺失或格式不对时返回零值，调用方据此退回「不做时间过滤」。
func repositoryWatchPullCursorTime(cursor string) time.Time {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" || cursor == repositoryWatchNoPullCursor {
		return time.Time{}
	}
	separator := strings.LastIndex(cursor, "#")
	if separator <= 0 {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, cursor[:separator])
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// foldMergedPullRequestCommits 去掉那些已经被同一条通知里的「已合并 PR」代表了的
// 提交。PR 合并后它的提交才会落到被监控分支上，于是同一份工作报两次：一次是 PR
// 条目，一次是它带上来的每个提交，外加一条「Merge pull request #N」。PR 条目已经
// 给了标题、作者、分支和链接，逐个提交只是重复。
//
// 拿不到某个 PR 的提交列表时保留原样：宁可多报，不能因为一次 API 失败就把提交吞掉。
// known 是 fetchPullRequests 顺手带回来的「每条 PR 的全部提交 SHA」。它和这里要的是
// 同一份数据、来自同一个响应，所以先查它；只有查不到时才补一次请求。以前无条件请求，
// 每条 merged PR 都会对同一个 /pulls/{n}/commits 发两遍。
func (p *RepositoryWatchPlugin) foldMergedPullRequestCommits(ctx context.Context, repository string, commits []repositoryWatchCommit, pullRequests []repositoryWatchPullRequest, known map[int]map[string]bool, settings SettingValues) []repositoryWatchCommit {
	covered := make(map[string]bool)
	for _, pullRequest := range pullRequests {
		if !strings.EqualFold(strings.TrimSpace(pullRequest.Status), "merged") {
			continue
		}
		// 合并提交本身（squash 时就是那条压缩提交）与 PR 条目完全重复。
		if sha := strings.ToLower(strings.TrimSpace(pullRequest.MergeCommitSHA)); sha != "" {
			covered[sha] = true
		}
		shas, ok := known[pullRequest.Number]
		if !ok {
			fetched, err := p.fetchPullRequestCommitSHAs(ctx, repository, pullRequest.Number, settings)
			if err != nil {
				continue
			}
			shas = fetched
		}
		for sha := range shas {
			covered[sha] = true
		}
	}
	if len(covered) == 0 {
		return commits
	}
	kept := make([]repositoryWatchCommit, 0, len(commits))
	for _, commit := range commits {
		if covered[strings.ToLower(strings.TrimSpace(commit.SHA))] {
			continue
		}
		kept = append(kept, commit)
	}
	return kept
}

func (p *RepositoryWatchPlugin) fetchPullRequestCommitSHAs(ctx context.Context, repository string, number int, settings SettingValues) (map[string]bool, error) {
	var payload []struct {
		SHA string `json:"sha"`
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/commits?per_page=100", repository, number)
	if err := p.getJSON(ctx, path, settings, &payload); err != nil {
		return nil, fmt.Errorf("读取 %s PR #%d commits: %w", repository, number, err)
	}
	shas := make(map[string]bool, len(payload))
	for _, item := range payload {
		if sha := strings.ToLower(strings.TrimSpace(item.SHA)); sha != "" {
			shas[sha] = true
		}
	}
	return shas, nil
}

// fetchPullRequestCommits 取这个 PR 里比 since 更新的提交。since 用的是上一轮轮询的
// 水位线，所以拿到的正好是「上次通知之后新推上来的那些」。
//
// since 为零值（首次看到这个 PR）时返回全部提交，因为整个 PR 都是新的。
//
// 筛选用的是 committer date，强推之后的表现分两种，都不做特殊标记：
//   - rebase、amend 会把 committer date 刷成当前时间（author date 才保留），
//     于是整条分支的提交都晚于水位线，会被重列一遍，看上去像突然多了一批新提交；
//   - 把分支重置到更早的状态再推，提交时间还是旧的，筛不出来，那条更新就没有提交行。
//
// 后一种没办法，也不必要。前一种能靠 author date 认出来：变基只刷 committer date，
// author date 原样保留，所以「committer 新、author 旧」就是被重写的既有提交。它们
// 单独计数，不混进新增列表，免得一次变基看上去像一批新改动。
// 返回值里的 allSHAs 是这个 PR 的全部提交 SHA。合并提交折叠（foldMergedPullRequestCommits）
// 要的就是这份名单，而它和这里解析的是同一个响应——分开再请求一次纯属白发。
func (p *RepositoryWatchPlugin) fetchPullRequestCommits(ctx context.Context, repository string, number int, since time.Time, limit int, settings SettingValues, blockedUsers ...string) (fresh []repositoryWatchPullCommit, omitted, rewritten int, allSHAs map[string]bool, err error) {
	if limit <= 0 {
		limit = repositoryWatchDefaultLimit
	}
	var payload []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message   string `json:"message"`
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
			Author struct {
				Name string    `json:"name"`
				Date time.Time `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/commits?per_page=100", repository, number)
	if err := p.getJSON(ctx, path, settings, &payload); err != nil {
		return nil, 0, 0, nil, fmt.Errorf("读取 %s PR #%d 提交: %w", repository, number, err)
	}
	fresh = make([]repositoryWatchPullCommit, 0, len(payload))
	allSHAs = make(map[string]bool, len(payload))
	for _, item := range payload {
		if sha := strings.ToLower(strings.TrimSpace(item.SHA)); sha != "" {
			allSHAs[sha] = true
		}
		if repositoryWatchUserBlocked(blockedUsers, item.Author.Login) {
			continue
		}
		committedAt := item.Commit.Committer.Date
		if !since.IsZero() && !committedAt.IsZero() && !committedAt.After(since) {
			continue
		}
		// committer 时间新、author 时间旧，说明这条提交的内容早就写好了，这轮只是被
		// 变基或强推重写了一遍。照旧当成新提交列出来，读者会以为发生了一批新改动。
		if authoredAt := item.Commit.Author.Date; !since.IsZero() && !authoredAt.IsZero() && !authoredAt.After(since) {
			rewritten++
			continue
		}
		title := strings.TrimSpace(item.Commit.Message)
		if index := strings.IndexAny(title, "\r\n"); index >= 0 {
			title = strings.TrimSpace(title[:index])
		}
		fresh = append(fresh, repositoryWatchPullCommit{
			SHA:         strings.TrimSpace(item.SHA),
			Title:       title,
			Author:      strings.TrimSpace(firstNonEmpty(item.Author.Login, item.Commit.Author.Name)),
			CommittedAt: committedAt,
		})
	}
	// GitHub 按时间正序返回，通知里先看最新的更顺眼。
	for left, right := 0, len(fresh)-1; left < right; left, right = left+1, right-1 {
		fresh[left], fresh[right] = fresh[right], fresh[left]
	}
	if len(fresh) > limit {
		return fresh[:limit], len(fresh) - limit, rewritten, allSHAs, nil
	}
	return fresh, 0, rewritten, allSHAs, nil
}

func repositoryWatchPullCursor(updatedAt time.Time, number int) string {
	if updatedAt.IsZero() {
		return fmt.Sprintf("0#%d", number)
	}
	return fmt.Sprintf("%s#%d", updatedAt.UTC().Format(time.RFC3339Nano), number)
}

// repositoryWatchRecordAfterCursor 判断一条记录是否算新动态。
// 游标是 __none__ 时只认上次成功检查之后更新的记录，更早的静默成为基线。线上一个 PR 很多的
// 仓库，最近 100 条全是 PR，issue 被挤出去，游标长期停在 __none__；某次返回里出现了几条
// 旧 issue，就被全部当成新动态推进群里。检查周期由订阅自己设置，所以不能用固定时间窗口。
// 不知道上次检查时间时只建基线。
func repositoryWatchRecordAfterCursor(updatedAt time.Time, number int, cursor string, previousCheckAt time.Time) bool {
	if strings.TrimSpace(cursor) == repositoryWatchNoIssueCursor {
		return number > 0 && !previousCheckAt.IsZero() && updatedAt.After(previousCheckAt.Add(-repositoryWatchCheckClockSkew))
	}
	return repositoryWatchPullAfterCursor(updatedAt, number, cursor)
}

func repositoryWatchPullAfterCursor(updatedAt time.Time, number int, cursor string) bool {
	cursor = strings.TrimSpace(cursor)
	if cursor == repositoryWatchNoPullCursor {
		return number > 0
	}
	cursorTime, cursorNumber, valid := parseRepositoryWatchCursor(cursor)
	if !valid || number <= 0 {
		// A malformed checkpoint establishes a fresh baseline without replay.
		return false
	}
	return updatedAt.After(cursorTime) || updatedAt.Equal(cursorTime) && number > cursorNumber
}

func (p *RepositoryWatchPlugin) fetchIssues(ctx context.Context, repository, cursor string, previousCheckAt time.Time, selection repositoryWatchSelection, settings SettingValues) ([]repositoryWatchIssue, string, error) {
	query := url.Values{
		"state":     {"all"},
		"sort":      {"updated"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(repositoryWatchPageSize)},
	}
	// issues 接口会把 PR 一起返回。有可用游标时只拉游标之后更新过的，PR 再多也挤不掉 issue；
	// 没有游标时最多翻几页找最新的 issue。
	cursorTime := repositoryWatchPullCursorTime(cursor)
	if !cursorTime.IsZero() {
		query.Set("since", cursorTime.UTC().Format(time.RFC3339))
	}
	filtered, newestSeen, exhausted, reopenTimesFromQuery, err := p.collectIssues(ctx, repository, cursorTime, query, settings)
	if err != nil {
		return nil, "", err
	}
	if len(filtered) == 0 {
		if !exhausted && cursorTime.IsZero() && !newestSeen.IsZero() {
			// 翻了几页全是 PR：不能断定仓库没有 issue。记下已经扫过的时间当水位，之后只看
			// 这个时间以后更新的记录；编号取 1，只用来组成合法游标。
			return nil, observedRepositoryWatchCursor(repository, "issue", cursor, repositoryWatchPullCursor(newestSeen, 1)), nil
		}
		return nil, observedRepositoryWatchCursor(repository, "issue", cursor, repositoryWatchNoIssueCursor), nil
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt) || filtered[i].UpdatedAt.Equal(filtered[j].UpdatedAt) && filtered[i].Number > filtered[j].Number
	})
	observed := repositoryWatchNoIssueCursor
	for _, item := range filtered {
		observed = advanceRepositoryWatchCursor(observed, repositoryWatchPullCursor(item.UpdatedAt, item.Number))
	}
	latest := observedRepositoryWatchCursor(repository, "issue", cursor, observed)
	if strings.TrimSpace(cursor) == "" {
		return nil, latest, nil
	}
	limit := settings.Int(repositoryWatchSettingLimit, repositoryWatchDefaultLimit)
	watermark := repositoryWatchPullCursorTime(cursor)
	// 事件列表按需拉，而且一轮只拉一次：多数轮询里没有重开过的 issue，不该白花一次请求。
	// GraphQL 查询已经带回每个 issue 最近一次重新打开的时间时，直接用它，不再读事件流——
	// 仓库级事件列表只看得到最近一页，事件一多重开记录就漏了。
	var reopenTimesCache map[int]time.Time
	reopenTimesReady := false
	if reopenTimesFromQuery != nil {
		reopenTimesCache, reopenTimesReady = reopenTimesFromQuery, true
	}
	reopenTimes := func() map[int]time.Time {
		if reopenTimesCache == nil {
			times, err := p.fetchIssueReopenTimes(ctx, repository, settings)
			if err != nil {
				reopenTimesCache = map[int]time.Time{}
			} else {
				reopenTimesCache, reopenTimesReady = times, true
			}
		}
		return reopenTimesCache
	}
	result := make([]repositoryWatchIssue, 0, min(limit, len(filtered)))
	for _, item := range filtered {
		if !repositoryWatchRecordAfterCursor(item.UpdatedAt, item.Number, cursor, previousCheckAt) || len(result) >= limit {
			continue
		}
		status := "updated"
		reopenedAt := time.Time{}
		switch {
		case strings.EqualFold(item.State, "closed"):
			status = "closed"
		case strings.EqualFold(item.StateReason, "reopened"):
			// state_reason 重开之后就一直是 reopened，往后每条评论都会把它带出来。
			// 只认这个字段的话，一个重开过的 issue 之后所有更新都会报成「重新打开」。
			// 事件列表能给出真正的重开时间：落在这轮轮询窗口里才算重新打开。
			if at, ok := reopenTimes()[item.Number]; ok {
				if at.After(watermark) {
					status, reopenedAt = "reopened", at
				}
			} else if !reopenTimesReady {
				// 事件列表读不到（没权限、被限流）时退回旧判断：宁可把状态说粗，
				// 也不能把一次真的重新打开吞成普通更新。
				status = "reopened"
			}
		case item.CreatedAt.Equal(item.UpdatedAt):
			status = "opened"
		}
		if repositoryWatchUserBlocked(selection.BlockedUsers, item.User.Login) || !selection.wants(selection.IssueEvents, status) {
			continue
		}
		closedAt := time.Time{}
		if item.ClosedAt != nil {
			closedAt = *item.ClosedAt
		}
		result = append(result, repositoryWatchIssue{
			Number: item.Number, Title: strings.TrimSpace(item.Title), Body: truncateRunes(strings.TrimSpace(item.Body), 4000),
			Author: strings.TrimSpace(item.User.Login), Status: status, URL: strings.TrimSpace(item.HTMLURL),
			CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, ClosedAt: closedAt, ReopenedAt: reopenedAt,
		})
	}
	return result, latest, nil
}

// fetchIssueReopenTimes 读仓库级 issue 事件列表（新的在前），取出每个 issue 最近一次
// 被重新打开的时间。仓库级只要一次请求，比逐个 issue 翻时间线便宜得多。
// repositoryWatchIssueRecord 是两种来源（GraphQL、REST）统一后的 issue 记录。
type repositoryWatchIssueRecord struct {
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	StateReason string     `json:"state_reason"`
	HTMLURL     string     `json:"html_url"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ClosedAt    *time.Time `json:"closed_at"`
	User        struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest *json.RawMessage `json:"pull_request"`
}

// collectIssues 取游标之后（没有游标时取最新）的 issue。有 Token 时用 GraphQL 直接查 issue：
// REST 的 issues 接口会把 PR 混在一起返回，PR 多的仓库里 issue 会被挤出结果。GraphQL
// 失败或没有 Token 时退回 REST 翻页。reopenTimes 非空表示重开时间已随查询取回。
func (p *RepositoryWatchPlugin) collectIssues(ctx context.Context, repository string, cursorTime time.Time, query url.Values, settings SettingValues) ([]repositoryWatchIssueRecord, time.Time, bool, map[int]time.Time, error) {
	if token := repositoryWatchToken(repository, settings); token != "" {
		items, exhausted, reopenTimes, err := p.collectIssuesGraphQL(ctx, repository, cursorTime, token, settings)
		if err == nil {
			return items, time.Time{}, exhausted, reopenTimes, nil
		}
		log.Printf("diana repository_watch graphql issues failed, falling back to REST: repository=%q err=%v", repository, err)
	}
	var filtered []repositoryWatchIssueRecord
	newestSeen := time.Time{}
	exhausted := false
	for page := 1; page <= repositoryWatchIssueScanPages; page++ {
		query.Set("page", strconv.Itoa(page))
		var payload []repositoryWatchIssueRecord
		if err := p.getJSON(ctx, "/repos/"+repository+"/issues?"+query.Encode(), settings, &payload); err != nil {
			return nil, time.Time{}, false, nil, fmt.Errorf("读取 %s issues: %w", repository, err)
		}
		for _, item := range payload {
			if item.UpdatedAt.After(newestSeen) {
				newestSeen = item.UpdatedAt
			}
			if item.PullRequest == nil {
				filtered = append(filtered, item)
			}
		}
		if len(payload) < 100 {
			exhausted = true
			break
		}
		// 没有游标时只需要找到最新那条 issue 来建基线，找到就不必再翻。
		if cursorTime.IsZero() && len(filtered) > 0 {
			break
		}
	}
	return filtered, newestSeen, exhausted, nil, nil
}

// collectPullRecords 取最近更新的 PR。有 Token 时走 GraphQL：REST 的 /pulls 给每条 PR
// 内嵌 head 和 base 两份完整仓库对象，占掉响应的六成，而这里只用得上两个分支名——
// SuInk/Diana 一页 100 条是 1.81MB，其中约 1.1MB 解析完就丢。GraphQL 只要声明过的字段。
// 失败或没有 Token 时退回 REST，行为和以前一致。
func (p *RepositoryWatchPlugin) collectPullRecords(ctx context.Context, repository, branch string, settings SettingValues) ([]repositoryWatchPullRecord, error) {
	if token := repositoryWatchToken(repository, settings); token != "" {
		records, err := p.collectPullRecordsGraphQL(ctx, repository, branch, token, settings)
		if err == nil {
			return records, nil
		}
		log.Printf("diana repository_watch graphql pulls failed, falling back to REST: repository=%q err=%v", repository, err)
	}
	query := url.Values{
		"state":     {"all"},
		"sort":      {"updated"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(repositoryWatchPageSize)},
	}
	// 分支过滤交给服务端：本地从最近一页里挑的话，发往其他分支的 PR 一多，订阅分支的 PR
	// 就被挤出去了。调用方的本地过滤仍保留，兼容不认 base 参数的实现。
	if trimmedBranch := strings.TrimSpace(branch); trimmedBranch != "" {
		query.Set("base", trimmedBranch)
	}
	var payload []repositoryWatchPullRecord
	if err := p.getJSON(ctx, "/repos/"+repository+"/pulls?"+query.Encode(), settings, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func (p *RepositoryWatchPlugin) collectPullRecordsGraphQL(ctx context.Context, repository, branch, token string, settings SettingValues) ([]repositoryWatchPullRecord, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("仓库名无效：%s", repository)
	}
	variables := map[string]any{"owner": owner, "name": name, "first": repositoryWatchPageSize, "base": nil}
	if trimmedBranch := strings.TrimSpace(branch); trimmedBranch != "" {
		variables["base"] = trimmedBranch
	}
	var data struct {
		Repository *struct {
			PullRequests struct {
				Nodes []struct {
					Number      int        `json:"number"`
					Title       string     `json:"title"`
					Body        string     `json:"body"`
					State       string     `json:"state"`
					URL         string     `json:"url"`
					CreatedAt   time.Time  `json:"createdAt"`
					UpdatedAt   time.Time  `json:"updatedAt"`
					ClosedAt    *time.Time `json:"closedAt"`
					MergedAt    *time.Time `json:"mergedAt"`
					MergeCommit *struct {
						OID string `json:"oid"`
					} `json:"mergeCommit"`
					Author *struct {
						Login string `json:"login"`
					} `json:"author"`
					BaseRefName string `json:"baseRefName"`
					HeadRefName string `json:"headRefName"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := p.awaitRequestSlot(ctx); err != nil {
		return nil, err
	}
	timeout := time.Duration(settings.Int(repositoryWatchSettingTimeout, repositoryWatchDefaultTimeoutSeconds)) * time.Second
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	err := postGitHubGraphQL(requestCtx, p.client, p.baseURL, token, "Diana-Repository-Watch", repositoryWatchPullsGraphQLQuery, variables, &data)
	cancel()
	if err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, fmt.Errorf("GitHub GraphQL 找不到仓库 %s", repository)
	}
	records := make([]repositoryWatchPullRecord, 0, len(data.Repository.PullRequests.Nodes))
	for _, node := range data.Repository.PullRequests.Nodes {
		record := repositoryWatchPullRecord{
			Number:    node.Number,
			Title:     node.Title,
			Body:      node.Body,
			HTMLURL:   node.URL,
			CreatedAt: node.CreatedAt,
			UpdatedAt: node.UpdatedAt,
			ClosedAt:  node.ClosedAt,
			MergedAt:  node.MergedAt,
			// GraphQL 的 state 是 OPEN / CLOSED / MERGED 三档，REST 只有 open / closed
			// 外加 merged_at。统一成 REST 那套：合不合并由 MergedAt 决定，下游本来
			// 就是先看 MergedAt 再看 state。
			State: strings.ToLower(node.State),
		}
		if record.State == "merged" {
			record.State = "closed"
		}
		if node.MergeCommit != nil {
			record.MergeCommitSHA = node.MergeCommit.OID
		}
		if node.Author != nil {
			record.User.Login = node.Author.Login
		}
		record.Base.Ref = node.BaseRefName
		record.Head.Ref = node.HeadRefName
		records = append(records, record)
	}
	return records, nil
}

const repositoryWatchPullsGraphQLQuery = `query($owner: String!, $name: String!, $first: Int!, $base: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(first: $first, orderBy: {field: UPDATED_AT, direction: DESC}, baseRefName: $base) {
      nodes {
        number
        title
        body
        state
        url
        createdAt
        updatedAt
        closedAt
        mergedAt
        mergeCommit { oid }
        author { login }
        baseRefName
        headRefName
      }
    }
  }
}`

const repositoryWatchIssuesGraphQLQuery = `query($owner: String!, $name: String!, $since: DateTime, $after: String) {
  repository(owner: $owner, name: $name) {
    issues(first: 100, after: $after, orderBy: {field: UPDATED_AT, direction: DESC}, filterBy: {since: $since}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number title body state stateReason url createdAt updatedAt closedAt
        author { login }
        timelineItems(last: 1, itemTypes: [REOPENED_EVENT]) { nodes { ... on ReopenedEvent { createdAt } } }
      }
    }
  }
}`

func (p *RepositoryWatchPlugin) collectIssuesGraphQL(ctx context.Context, repository string, cursorTime time.Time, token string, settings SettingValues) ([]repositoryWatchIssueRecord, bool, map[int]time.Time, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" {
		return nil, false, nil, fmt.Errorf("仓库名无效：%s", repository)
	}
	variables := map[string]any{"owner": owner, "name": name, "since": nil, "after": nil}
	if !cursorTime.IsZero() {
		variables["since"] = cursorTime.UTC().Format(time.RFC3339)
	}
	timeout := time.Duration(settings.Int(repositoryWatchSettingTimeout, repositoryWatchDefaultTimeoutSeconds)) * time.Second
	var items []repositoryWatchIssueRecord
	reopenTimes := map[int]time.Time{}
	for page := 1; page <= repositoryWatchIssueScanPages; page++ {
		var data struct {
			Repository *struct {
				Issues struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						Number      int        `json:"number"`
						Title       string     `json:"title"`
						Body        string     `json:"body"`
						State       string     `json:"state"`
						StateReason string     `json:"stateReason"`
						URL         string     `json:"url"`
						CreatedAt   time.Time  `json:"createdAt"`
						UpdatedAt   time.Time  `json:"updatedAt"`
						ClosedAt    *time.Time `json:"closedAt"`
						Author      *struct {
							Login string `json:"login"`
						} `json:"author"`
						TimelineItems struct {
							Nodes []struct {
								CreatedAt time.Time `json:"createdAt"`
							} `json:"nodes"`
						} `json:"timelineItems"`
					} `json:"nodes"`
				} `json:"issues"`
			} `json:"repository"`
		}
		if err := p.awaitRequestSlot(ctx); err != nil {
			return nil, false, nil, err
		}
		requestCtx, cancel := context.WithTimeout(ctx, timeout)
		err := postGitHubGraphQL(requestCtx, p.client, p.baseURL, token, "Diana-Repository-Watch", repositoryWatchIssuesGraphQLQuery, variables, &data)
		cancel()
		if err != nil {
			return nil, false, nil, err
		}
		if data.Repository == nil {
			return nil, false, nil, fmt.Errorf("GitHub GraphQL 找不到仓库 %s", repository)
		}
		for _, node := range data.Repository.Issues.Nodes {
			item := repositoryWatchIssueRecord{
				Number: node.Number, Title: node.Title, Body: node.Body,
				State: strings.ToLower(node.State), StateReason: strings.ToLower(node.StateReason),
				HTMLURL: node.URL, CreatedAt: node.CreatedAt, UpdatedAt: node.UpdatedAt, ClosedAt: node.ClosedAt,
			}
			if node.Author != nil {
				item.User.Login = node.Author.Login
			}
			if len(node.TimelineItems.Nodes) > 0 && !node.TimelineItems.Nodes[0].CreatedAt.IsZero() {
				reopenTimes[node.Number] = node.TimelineItems.Nodes[0].CreatedAt
			}
			items = append(items, item)
		}
		info := data.Repository.Issues.PageInfo
		// 没有游标时第一页已经是最新的 issue，够建基线；有游标时把游标之后的翻完。
		if !info.HasNextPage || cursorTime.IsZero() {
			return items, !info.HasNextPage, reopenTimes, nil
		}
		variables["after"] = info.EndCursor
	}
	return items, false, reopenTimes, nil
}

func (p *RepositoryWatchPlugin) fetchIssueReopenTimes(ctx context.Context, repository string, settings SettingValues) (map[int]time.Time, error) {
	var payload []struct {
		Event     string    `json:"event"`
		CreatedAt time.Time `json:"created_at"`
		Issue     struct {
			Number int `json:"number"`
		} `json:"issue"`
	}
	if err := p.getJSON(ctx, fmt.Sprintf("/repos/%s/issues/events?per_page=%d", repository, repositoryWatchPageSize), settings, &payload); err != nil {
		return nil, fmt.Errorf("读取 %s issue events: %w", repository, err)
	}
	times := make(map[int]time.Time, len(payload))
	for _, event := range payload {
		if !strings.EqualFold(strings.TrimSpace(event.Event), "reopened") || event.Issue.Number == 0 {
			continue
		}
		if existing, ok := times[event.Issue.Number]; !ok || event.CreatedAt.After(existing) {
			times[event.Issue.Number] = event.CreatedAt
		}
	}
	return times, nil
}

func commitsWithoutPullRequestMerges(commits []repositoryWatchCommit, pullRequests []repositoryWatchPullRequest) []repositoryWatchCommit {
	mergeSHAs := make(map[string]struct{}, len(pullRequests))
	for _, pullRequest := range pullRequests {
		if sha := strings.TrimSpace(pullRequest.MergeCommitSHA); sha != "" {
			mergeSHAs[sha] = struct{}{}
		}
	}
	if len(mergeSHAs) == 0 {
		return commits
	}
	filtered := commits[:0]
	for _, commit := range commits {
		if _, mergedPullRequest := mergeSHAs[strings.TrimSpace(commit.SHA)]; !mergedPullRequest {
			filtered = append(filtered, commit)
		}
	}
	return filtered
}

// repositoryWatchNoStarEvent 表示「已经初始化过，只是那时仓库还没有 star 事件」。
// 必须和空串（从没查过）分开：混在一起的话，仓库第一次被 star 会被当成初始化而静默吞掉。
const repositoryWatchNoStarEvent = "__none__"

// fetchStars 用 WatchEvent 判断有没有人 star，stargazers_count 只用来显示数字。
//
// 反过来做——拿 stargazers_count 当触发器、再去 /stargazers 列表里倒着数出是谁——
// 每一环都是脆的：数字来自缓存会抖（垃圾号点完被封、点完立刻取消、副本不一致），
// 列表是另一份缓存会滞后，两边对不上就只能猜，于是「Star +1，可谁也没点」。
// WatchEvent 自带不可变 ID、actor 和 GitHub 侧时间戳，按 ID 去重，既不会重复播报，
// 也不用猜是谁。
//
// 代价是 Events API 只保留最近 300 条 / 90 天，有几分钟缓存延迟，而且取消 star 不产生
// 事件。这三条这里都不痛：数字仍取自 stargazers_count 所以显示是准的，晚几分钟无所谓，
// 「有人取消了 star」本来就不该推送。
func (p *RepositoryWatchPlugin) fetchStars(ctx context.Context, repository string, cursor repositoryWatchSnapshot, settings SettingValues) (*repositoryWatchStarChange, repositoryWatchStarState, error) {
	var repo struct {
		StargazersCount int    `json:"stargazers_count"`
		HTMLURL         string `json:"html_url"`
	}
	if err := p.getJSON(ctx, "/repos/"+repository, settings, &repo); err != nil {
		return nil, repositoryWatchStarState{}, fmt.Errorf("读取 %s stars: %w", repository, err)
	}
	events, err := p.fetchStarEvents(ctx, repository, strings.TrimSpace(cursor.StarEventID), settings)
	if err != nil {
		return nil, repositoryWatchStarState{}, err
	}
	state := repositoryWatchStarState{Count: repo.StargazersCount, EventID: strings.TrimSpace(cursor.StarEventID), EventAt: cursor.StarEventAt}
	if state.EventID == "" {
		state.EventID = repositoryWatchNoStarEvent
	}
	for _, item := range events {
		if item.ID == state.EventID {
			state.EventID, state.EventAt = advanceStarCursor(state.EventID, state.EventAt, item)
		}
	}
	for _, item := range events {
		state.EventID, state.EventAt = advanceStarCursor(state.EventID, state.EventAt, item)
	}
	if starCursorStalled(events, cursor.StarEventID, state.EventID) {
		logRepositoryOpaqueCursorRetained(repository, "star", cursor.StarEventID, events[0].ID, "older_response")
	}
	// 首轮只记游标：把仓库历史上的 star 一次性全播出去毫无意义。
	if strings.TrimSpace(cursor.StarEventID) == "" {
		return nil, state, nil
	}
	added := starEventsAfter(events, cursor.StarEventID, cursor.StarEventAt)
	if len(added) == 0 {
		// 数字动了却没有对应的事件：缓存不一致、有人取消了 star，或者事件被挤出了窗口。
		// 数字照常跟进，但不播报——播出去也只能说「有人 star 了，不知道是谁」。
		return nil, state, nil
	}
	// 以事件数为准算增量。stargazers_count 可能还是缓存里的旧值，直接相减会算出
	// 「+0」这种和名单自相矛盾的数字。
	current := max(repo.StargazersCount, cursor.StarCount+len(added))
	return &repositoryWatchStarChange{
		Previous:   cursor.StarCount,
		Current:    current,
		Delta:      len(added),
		URL:        strings.TrimSpace(repo.HTMLURL),
		DetectedAt: time.Now(),
		AddedUsers: added,
	}, state, nil
}

// starCursorStalled 判断这一轮要不要记一行「游标没往前走」。
//
// 只有「拿到了 star 事件，但游标停在原地」才值得记：那说明返回的顺序或内容和预期对不
// 上，是真该看一眼的事。事件流里一条 star 都没有是常态，不是异常——/repos/{repo}/events
// 只保留最近一段的事件，活跃仓库每分钟都有 push、PR、release 把它挤走，上一次 star 隔天
// 就翻不到了。原先这种情况也照记不误：线上两个仓库各 547 行/天，日志涨到 18 MB，每一行
// 都在说「今天也没人 star」。
func starCursorStalled(events []repositoryWatchStargazer, previous, next string) bool {
	if len(events) == 0 || previous == "" || previous == repositoryWatchNoStarEvent {
		return false
	}
	return next == previous && events[0].ID != previous
}

// fetchStarEvents 从仓库事件流里挑出 star 事件，按 GitHub 的顺序（新的在前）返回。
//
// 事件流是所有类型混在一起的（push、PR、评论……）。以前只看第一页 100 条，两次检查之间
// 动态超过 100 条（比如服务停过一阵）时新 star 就漏了。现在往后翻，直到看到上次处理过的
// 事件为止；GitHub 这个接口最多给 3 页。
func (p *RepositoryWatchPlugin) fetchStarEvents(ctx context.Context, repository, lastEventID string, settings SettingValues) ([]repositoryWatchStargazer, error) {
	type eventPayload struct {
		ID        string    `json:"id"`
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
		Actor     struct {
			Login string `json:"login"`
		} `json:"actor"`
		Payload struct {
			Action string `json:"action"`
		} `json:"payload"`
	}
	var payload []eventPayload
	for page := 1; page <= repositoryWatchEventPages; page++ {
		var batch []eventPayload
		if err := p.getJSON(ctx, fmt.Sprintf("/repos/%s/events?per_page=%d&page=%d", repository, repositoryWatchPageSize, page), settings, &batch); err != nil {
			if page > 1 {
				break
			}
			return nil, fmt.Errorf("读取 %s 事件: %w", repository, err)
		}
		payload = append(payload, batch...)
		seenLast := false
		for _, item := range batch {
			if lastEventID != "" && item.ID == lastEventID {
				seenLast = true
				break
			}
		}
		// 首轮（还没有游标）只记最新位置，第一页就够。
		if len(batch) < repositoryWatchPageSize || seenLast || lastEventID == "" || lastEventID == repositoryWatchNoStarEvent {
			break
		}
	}
	events := make([]repositoryWatchStargazer, 0, 8)
	for _, item := range payload {
		// WatchEvent 只有 started 一种 action——取消 star 不产生事件——但 GitHub 以后
		// 加了别的 action 时不该跟着一起播报。
		if item.Type != "WatchEvent" || !strings.EqualFold(strings.TrimSpace(item.Payload.Action), "started") {
			continue
		}
		id, login := strings.TrimSpace(item.ID), strings.TrimSpace(item.Actor.Login)
		if id == "" || login == "" {
			continue
		}
		events = append(events, repositoryWatchStargazer{
			ID: id, Login: login, URL: "https://github.com/" + login, StarredAt: item.CreatedAt,
		})
	}
	return events, nil
}

// repositoryWatchToken 取访问某个仓库用的 Token：仓库单独绑了凭据就用它，否则用公共 Token。
func repositoryWatchToken(repository string, settings SettingValues) string {
	token := strings.TrimSpace(settings.String(repositoryWatchSettingToken, ""))
	if _, credentialToken, ok := repositoryCredentialFor(repository, settings); ok && credentialToken != "" {
		token = credentialToken
	}
	return token
}

// githubGraphQLURL 由 REST 根地址推出 GraphQL 地址；GitHub Enterprise 的 REST 在 /api/v3 下。
func githubGraphQLURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(baseURL, "/api/v3") {
		return strings.TrimSuffix(baseURL, "/api/v3") + "/api/graphql"
	}
	return baseURL + "/graphql"
}

// postGraphQL 发一次 GitHub GraphQL 查询。GraphQL 必须带 Token，调用方在没有 Token 时应走 REST。
func postGitHubGraphQL(ctx context.Context, client *http.Client, baseURL, token, userAgent, query string, variables map[string]any, target any) error {
	encoded, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, githubGraphQLURL(baseURL), bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := netguard.ReadResponseBody(resp, 8<<20)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitHub GraphQL %s", resp.Status)
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("解析 GitHub GraphQL 响应: %w", err)
	}
	if len(envelope.Errors) > 0 {
		return fmt.Errorf("GitHub GraphQL: %s", envelope.Errors[0].Message)
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("GitHub GraphQL 没有返回数据")
	}
	return json.Unmarshal(envelope.Data, target)
}

func (p *RepositoryWatchPlugin) getJSON(ctx context.Context, path string, settings SettingValues, target any) error {
	return p.getJSONAccept(ctx, path, settings, "application/vnd.github+json", target)
}

func (p *RepositoryWatchPlugin) getJSONAccept(ctx context.Context, path string, settings SettingValues, accept string, target any) error {
	if err := p.awaitRequestSlot(ctx); err != nil {
		return err
	}
	timeout := time.Duration(settings.Int(repositoryWatchSettingTimeout, repositoryWatchDefaultTimeoutSeconds)) * time.Second
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, p.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "Diana-Repository-Watch")
	// 仓库单独绑了凭据就用它，否则沿用公共 Token。gh 类型的凭据这里取不到 Token，
	// 订阅轮询是后台任务、不便调用 gh，此时同样退回公共 Token。
	token := repositoryWatchToken(repositoryFromGitHubAPIPath(path), settings)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		message := strings.TrimSpace(string(body))
		var apiErr struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &apiErr) == nil && strings.TrimSpace(apiErr.Message) != "" {
			message = strings.TrimSpace(apiErr.Message)
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return fmt.Errorf("GitHub Token 无效或已过期，请在插件设置中重新配置")
		case http.StatusNotFound:
			if token == "" {
				return fmt.Errorf("仓库不存在或为私有仓库；私有仓库请先在插件设置中配置 GitHub Token")
			}
			return fmt.Errorf("仓库不存在，或 GitHub Token 未获目标仓库访问权限；fine-grained token 需要 Contents: read，启用 PR 时还需要 Pull requests: read")
		case http.StatusForbidden, http.StatusTooManyRequests:
			if strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" {
				if token == "" {
					return fmt.Errorf("GitHub API 匿名请求额度已耗尽（公开仓库同样受限）。请前往「插件 → 仓库更新订阅 → 设置」配置 GitHub Token，或等待额度恢复")
				}
				return fmt.Errorf("GitHub API Token 请求额度已耗尽。请等待额度恢复，或前往「插件 → 仓库更新订阅 → 设置」更换 Token")
			}
			if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(message), "rate limit") {
				return fmt.Errorf("GitHub API 暂时限流。请稍后重试；未配置 Token 时，可前往「插件 → 仓库更新订阅 → 设置」配置")
			}
			if token != "" {
				return fmt.Errorf("GitHub Token 权限不足；私有仓库需要 Contents: read，启用 PR 时还需要 Pull requests: read")
			}
		}
		return fmt.Errorf("GitHub API %s: %s", resp.Status, firstNonEmpty(message, "请求失败"))
	}
	// 先整段读进来再解析：直接把截断的 LimitReader 交给解码器，超限时只会报一句
	// unexpected EOF，看不出是响应太大。
	body, err := netguard.ReadLimited(resp.Body, repositoryWatchMaxResponseBytes)
	if err != nil {
		return fmt.Errorf("读取 GitHub API 响应: %w", err)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("解析 GitHub API 响应: %w", err)
	}
	return nil
}

func firstLine(value string) string {
	if index := strings.IndexAny(value, "\r\n"); index >= 0 {
		value = value[:index]
	}
	return strings.TrimSpace(value)
}
