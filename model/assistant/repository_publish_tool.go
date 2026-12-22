// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/applog"
)

const (
	// 对外工具名、Go 类型名和日志动作名都叫 github，三处必须一致：不一致时统计
	// 一个工具要把每种写法都列一遍，漏列一处那一项就悄悄归零。
	//
	// 名字刻意不带点号。点号命名在线上会被编码成 diana_x2e_repository_issues，
	// 模型看到的和代码里写的不是一个名字；改名当天线上还有四次 tool not found:
	// diana_x2e_repository_issues，是模型照着上下文里的旧名字调的。所以这个名字
	// 一旦定下就不再改：历史里所有该工具的调用都按这个名字记，换名字会让它们失去
	// 定义，还要清一次前缀缓存。
	dianaGitHubToolName       = "github"
	repositoryIssueBodyLimit  = 60_000
	repositoryIssueTitleLimit = 256
	// repositoryIssueConfirmationCodeLength 是确认码取草稿 ID 前缀的长度。
	// 6 位十六进制既短到能手打，又不可能在正常聊天里被无意打出来。
	repositoryIssueConfirmationCodeLength = 6
	repositoryIssueCommentLimit           = 60_000
	// repositoryIssueDraftTTL 是待审批草稿的有效期。过期之后确认码永久失效，
	// 草稿只作为记录保留，不能再确认，也不能重新计时。
	repositoryIssueDraftTTL = 7 * 24 * time.Hour
	// repositoryIssueDraftPurgeAfter 是过期草稿再保留多久。到期后整条删掉：
	// 一份躺了一个多月没人理的草稿，留着既不能用也没人查。
	repositoryIssueDraftPurgeAfter = 30 * 24 * time.Hour
	repositoryIssueListLimit       = 100
	repositoryIssueRecentWindow    = 90 * 24 * time.Hour
	repositoryIssueCommentMaxPages = 100
	repositoryIssueListMaxPages    = 10
	repositoryIssueConfirmationTTL = 15 * time.Minute
	repositoryIssueResponseLimit   = 16 << 20
)

var (
	repositoryIssueCreateMarkerPattern    = regexp.MustCompile(`<!--\s*diana-operation:create:([a-f0-9]{64})(?::[a-f0-9]{64})?\s*-->`)
	repositoryIssueAnyMarkerPattern       = regexp.MustCompile(`<!--\s*diana-operation:[a-z_]+:[a-f0-9]{64}(?::[a-f0-9]{64})?\s*-->`)
	repositoryIssueCQPattern              = regexp.MustCompile(`(?i)\[CQ:[^\]]+\]`)
	repositoryIssueIPv4Pattern            = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	repositoryIssueRuntimeIDPattern       = regexp.MustCompile(`(?i)\b(user_id|group_id|message_id|self_id|qq|uin)\b\s*[:=]\s*["']?[A-Za-z0-9_-]{4,}["']?`)
	repositoryIssueUUIDPattern            = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b`)
	repositoryIssueURLPattern             = regexp.MustCompile(`https?://[^\s<>"']+`)
	repositoryIssueNumberMentionPattern   = regexp.MustCompile(`(?i)(?:#\s*|issues?\s*(?:#|/)?\s*|工单\s*#?\s*|议题\s*#?\s*)([0-9]+)`)
	repositoryIssueSearchQualifierPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])-?(?:repo|org|user|is|state|type|in|label|assignee|author|mentions|milestone|comments|created|updated|closed|no|language|archived|draft|linked|sort):`)
	repositoryIssueSearchBooleanPattern   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:AND|OR|NOT)(?:[^A-Za-z0-9_]|$)`)
)

type dianaGitHubTool struct {
	trustedWebOwner bool
	// sharedDeclaration 为 true 时说明写给全群看，不带主人的仓库清单。
	sharedDeclaration bool
	runtime           *Runtime
	event             MessageEvent
	plugin            *RepositoryPublishPlugin
	settings          SettingValues
	// mu 保护下面三个按调用记账的字段。同一个工具实例会被并发 Run（消息重投、群里多人
	// 同时打确认码），不加锁 map 并发写会直接让进程崩掉。
	mu sync.Mutex
	// credentialSource 记下本次请求实际用了哪种凭据，只用于把 404 之类的报错说清楚，
	// 不含 Token 本身。
	credentialSource string
	// renamedFrom 记下这次调用里 GitHub 确认过的改名（新名小写 → 旧名）。设置里的
	// 凭据绑定、按用户授权都还按旧名写着，跟到新名字之后照样要认得出来。
	renamedFrom map[string]string
	// repositoryNames 缓存这次调用里问过的仓库现名，同一个仓库不问第二遍。
	repositoryNames map[string]string
}

type repositoryIssueResult struct {
	OK              bool   `json:"ok"`
	Operation       string `json:"operation"`
	Outcome         string `json:"outcome,omitempty"`
	Repository      string `json:"repository,omitempty"`
	RequestedNumber int    `json:"requested_number,omitempty"`
	FailureCode     string `json:"failure_code,omitempty"`
	Message         string `json:"message"`
	// RelayHint 只在失败时出现：提醒模型把 message 原样转达，别含糊成「没有权限」。
	RelayHint string                   `json:"relay_hint,omitempty"`
	Issue     *repositoryIssueSummary  `json:"issue,omitempty"`
	Items     []repositoryIssueSummary `json:"items,omitempty"`
	// RequestedNumbers 和 Failures 只在批量写入（numbers）时出现：Items 是成功的那些，
	// Failures 逐条说明哪个编号为什么没写上。
	RequestedNumbers []int                         `json:"requested_numbers,omitempty"`
	Failures         []repositoryIssueBatchFailure `json:"failures,omitempty"`
	CommentURL       string                        `json:"comment_url,omitempty"`
	// ReplyHint 只在写入真正落到 GitHub 时出现，见 repositoryIssueLandedReplyHint。
	ReplyHint string `json:"reply_hint,omitempty"`
	// IssueBody 和 Comments 只在 get 返回：update 是整段覆盖，模型不先看一眼原文
	// 就没法安全地改；以前没有任何操作能把正文和评论读回来。
	// 分页规则见 get；IssueBodyLines 只在正文没有一次给全时出现。
	IssueBody      string                       `json:"issue_body,omitempty"`
	IssueBodyLines *repositoryTextLines         `json:"issue_body_lines,omitempty"`
	Comments       []repositoryIssueCommentView `json:"comments,omitempty"`
	// PullRequest、Reviews 只在 get 读到 PR 时返回；Files 只在 pull_files 返回。
	PullRequest    *repositoryPullRequestView        `json:"pull_request,omitempty"`
	Reviews        []repositoryPullRequestReviewView `json:"reviews,omitempty"`
	Files          []repositoryPullRequestFileView   `json:"files,omitempty"`
	FilesTruncated bool                              `json:"files_truncated,omitempty"`
	// NextFileOffset 是文件太多、一次没列完时下一次传的 file_offset。
	NextFileOffset int `json:"next_file_offset,omitempty"`
	// Commit 只在 commit_files 返回，Comparison 只在 compare_files 返回，Tree 只在 list_files 返回。
	Commit     *repositoryCommitView  `json:"commit,omitempty"`
	Comparison *repositoryCompareView `json:"comparison,omitempty"`
	Tree       *repositoryTreeView    `json:"tree,omitempty"`
	// Repositories 只在 repo_search 返回，RepositoryProfile 只在 repo 返回。
	Repositories         []repositoryProfileView    `json:"repositories,omitempty"`
	RepositoryProfile    *repositoryProfileView     `json:"repository_profile,omitempty"`
	ReviewURL            string                     `json:"review_url,omitempty"`
	File                 *repositoryFileView        `json:"file,omitempty"`
	Fingerprint          string                     `json:"fingerprint,omitempty"`
	Idempotent           bool                       `json:"idempotent,omitempty"`
	Reconciled           bool                       `json:"reconciled,omitempty"`
	RequiresConfirmation bool                       `json:"requires_confirmation,omitempty"`
	ConfirmationToken    string                     `json:"confirmation_token,omitempty"`
	RequiresApproval     bool                       `json:"requires_approval,omitempty"`
	Draft                *repositoryIssueDraftView  `json:"draft,omitempty"`
	Drafts               []repositoryIssueDraftView `json:"drafts,omitempty"`
	Redactions           int                        `json:"redactions,omitempty"`
}

type RepositoryIssueDraft struct {
	RequestMessageID string `json:"request_message_id,omitempty"`
	ID               string `json:"id"`
	Platform         string `json:"platform,omitempty"`
	ProfileID        string `json:"profile_id,omitempty"`
	GroupID          string `json:"group_id"`
	Repository       string `json:"repository"`
	// Operation 记录这份草稿最终要执行的写操作。以前草稿只用于 create，其余写操作
	// 靠比对用户措辞放行；措辞判断已经移除，所有写操作统一走草稿加确认码。
	Operation     string         `json:"operation,omitempty"`
	RequesterID   string         `json:"requester_id"`
	RequesterName string         `json:"requester_name,omitempty"`
	Input         map[string]any `json:"input"`
	Status        string         `json:"status"`
	IssueNumber   int            `json:"issue_number,omitempty"`
	IssueURL      string         `json:"issue_url,omitempty"`
	ResolvedBy    string         `json:"resolved_by,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	// ConfirmationCode 是这份草稿当前的确认码。后台还原过期草稿时会换一个：
	// 旧码在群里公开过，又躺了至少七天。历史草稿没有这个字段，仍按 ID 前缀取。
	ConfirmationCode string `json:"confirmation_code,omitempty"`
	// ExpiresAt 是待审批草稿的失效时刻。状态列有 CHECK 约束，加一个 expired 取值要
	// 重建整张表；过期与否本来就只取决于时间，存在 payload 里按时间判断即可。
	// 历史草稿没有这个字段，零值按创建时间加有效期折算。
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// ExpiresAtOrDefault 给历史草稿补出失效时刻。
func (d RepositoryIssueDraft) ExpiresAtOrDefault() time.Time {
	if !d.ExpiresAt.IsZero() {
		return d.ExpiresAt
	}
	return d.CreatedAt.Add(repositoryIssueDraftTTL)
}

// Expired 判断这份草稿是不是已经过了有效期。只有待审批的草稿会过期：
// 已创建和已取消都是终态，留着做记录。
func (d RepositoryIssueDraft) Expired(now time.Time) bool {
	if d.Status != "pending" {
		return false
	}
	return now.After(d.ExpiresAtOrDefault())
}

type repositoryIssueDraft = RepositoryIssueDraft

type RepositoryIssueDraftStore interface {
	SaveRepositoryIssueDraft(context.Context, RepositoryIssueDraft) error
	RepositoryIssueDraft(context.Context, string) (RepositoryIssueDraft, bool, error)
	ListRepositoryIssueDrafts(context.Context, string, string) ([]RepositoryIssueDraft, error)
	DeleteRepositoryIssueDraft(context.Context, string) (bool, error)
}

// repositoryIssueDraftView 是交给模型转述给用户看的草稿内容。
//
// 确认码要成立，用户必须看得到「确认之后到底会写什么」，所以这里列出全部会进入
// 请求体的字段——以前 assignees、milestone 和目标 Issue 编号靠比对用户措辞来防止
// 模型夹带，那层措辞判断已经移除，改由这份清单让用户自己核对。
type repositoryIssueDraftView struct {
	ID string `json:"id"`
	// Operation 区分这份草稿要执行的写操作。历史草稿没有这个字段，读取时按
	// create 处理。
	Operation   string `json:"operation,omitempty"`
	IssueTarget int    `json:"issue_target,omitempty"`
	// IssueTargets 是批量草稿要改的全部编号；单个目标时只有 IssueTarget。
	IssueTargets []int  `json:"issue_targets,omitempty"`
	GroupID      string `json:"group_id"`
	Repository   string `json:"repository"`
	Title        string `json:"title"`
	Body         string `json:"body,omitempty"`
	// AppendBody 是 update 草稿里「追加到正文末尾」的那段，和整段覆盖的 Body 分开。
	AppendBody string `json:"append_body,omitempty"`
	// ReviewComments 是 review 草稿里的行内评论，确认前要让人看到每条落在哪个文件哪一行。
	ReviewComments []repositoryPullRequestReviewComment `json:"review_comments,omitempty"`
	Labels         []string                             `json:"labels,omitempty"`
	Assignees      []string                             `json:"assignees,omitempty"`
	Milestone      any                                  `json:"milestone,omitempty"`
	State          string                               `json:"state,omitempty"`
	RequesterID    string                               `json:"requester_id"`
	RequesterName  string                               `json:"requester_name,omitempty"`
	Status         string                               `json:"status"`
	// ConfirmationCode 是这份草稿的确认码，只对还等着审批的草稿给。草稿列表原先只
	// 有 id，模型要自己去截前六位才能报出确认码——那是让它做字符串运算，不可靠；
	// 报错了用户照着打也过不了校验。直接给出来。
	ConfirmationCode string    `json:"confirmation_code,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	IssueNumber      int       `json:"issue_number,omitempty"`
	IssueURL         string    `json:"issue_url,omitempty"`
}

type repositoryIssueSummary struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	URL       string    `json:"url"`
	Labels    []string  `json:"labels,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type githubRepositoryIssue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	HTMLURL     string    `json:"html_url"`
	UpdatedAt   time.Time `json:"updated_at"`
	ClosedAt    time.Time `json:"closed_at"`
	PullRequest *struct{} `json:"pull_request,omitempty"`
	// Comments 是评论总数，get 据此只取要用的那几页评论。
	Comments int `json:"comments"`
	Labels   []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

type githubIssueComment struct {
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	User      *struct {
		Login string `json:"login"`
	} `json:"user,omitempty"`
}

// repositoryIssueBatchFailure 记录批量写入里没成功的那一条。
type repositoryIssueBatchFailure struct {
	Number      int    `json:"number"`
	FailureCode string `json:"failure_code"`
	Message     string `json:"message"`
}

// repositoryIssueCommentView 是 get 返回给模型看的评论：去掉了运行时对账用的
// 隐藏标记。Lines 只在这条太长、只给了一段时出现。
type repositoryIssueCommentView struct {
	Author    string               `json:"author,omitempty"`
	Body      string               `json:"body"`
	Lines     *repositoryTextLines `json:"lines,omitempty"`
	URL       string               `json:"url,omitempty"`
	CreatedAt time.Time            `json:"created_at,omitempty"`
}

type repositoryIssueAPIError struct {
	Code      string
	Status    int
	Uncertain bool
	// RenamedTo 是 GitHub 报告的仓库新全名，只在 Code 为 repository_renamed 时有值。
	RenamedTo string
}

type repositoryIssueMarkerMatch int

const (
	repositoryIssueMarkerMissing repositoryIssueMarkerMatch = iota
	repositoryIssueMarkerExact
	repositoryIssueMarkerConflict
)

func (e *repositoryIssueAPIError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code
}

func newDianaGitHubTool(runtime *Runtime, event MessageEvent, plugin *RepositoryPublishPlugin, settings SettingValues) *dianaGitHubTool {
	return &dianaGitHubTool{runtime: runtime, event: event, plugin: plugin, settings: settings}
}

func (t *dianaGitHubTool) Name() string {
	return dianaGitHubToolName
}

// Description 先一句话说这个工具是什么，再把 operation 的分工写在这里（原先挂在
// operation 枚举说明里，600 多字）。
//
// 第一句要写成完整的动宾句并点明「由 operation 决定」。压成「GitHub 仓库、Issue
// 和 PR：……」这种名词清单后，回放里主人要求修改人员数据，gpt-6-sol 有
// 6/10 次先拿 repo_search 随便搜一个词，换回这句后 0/8。
//
// 这句会在第一个分号处截断、最多 40 字放进工具目录，模型多半只看这一句：点 Star
// 不写在前面，主人叫它点 star 时它回「我没有 GitHub 账号」（生产 2026-12-10）。
// 「允许 GitHub Star」没开时这句不提 Star，见函数里 starEnabled。
//
// 后面只留模型不说就会做错的几条：
//   - 推荐仓库用 repo_search/repo，不靠网页搜索或印象。
//   - 读代码和 diff 用专门的 operation，GitHub 链接按路径映射，不改用网页渲染
//     （live_github_tool_shape_test 盯着）。
//   - review 之前先 pull_files，只看 PR 描述不算读过代码。
//   - review 只评论，不批准不合并；update/close/reopen 只对 Issue。
//
// 续读参数由结果 message 给出，确认码流程写在 user_confirmed_write 和草稿结果的
// message 里，「被拒绝时把 message 原样转达」在 repositoryIssueResult.fail 里。
func (t *dianaGitHubTool) Description() string {
	// 「允许 GitHub Star」默认关闭。关着的时候目录里不写点 Star：写了模型就会去点，
	// 撞上 star_disabled 才回头说没开；主人那份说明里改成告诉他去哪开。
	starEnabled := t != nil && t.settings.Bool(repositoryPublishSettingStarEnabled, false)
	head := "找仓库、读代码，搜索和管理 Issues，评论和 review PR"
	if starEnabled {
		head = "找仓库、点 Star、读代码，搜索管理 Issues，评论和 review PR"
	}
	description := head + `；具体做什么由 operation 决定。
推荐仓库用 repo_search/repo 查 star 和推送时间，不靠网页搜索。读 README 或 /blob 文件用 read_file（必填 path），列目录用 list_files。看 /pull、/commit、/compare 的 diff 分别用 pull_files、commit_files、compare_files。review 前先 pull_files；review 只评论，不批准不合并。update/close/reopen 仅 Issue，改前先 get。`
	if t == nil || t.runtime == nil {
		return description
	}
	// 把当前会话有写入授权的仓库直接写进描述：用户往往只说简称（「给 acme 提个
	// issue」），模型手里没有清单就只能反问一句完整的 owner/repo，白白多一轮。
	// 注意这份清单只圈非主人的写操作范围——读操作（search、get、pull_files、
	// read_file）按仓库可见性分流，公开仓库全员可读（关闭 #576），不能拿「不在
	// 清单里」去拒绝读取公开仓库；私有仓库的读取限制写在正文里，由
	// validatePrivateReadAccess 执行。主人的写入不受白名单限制，清单对他只是
	// 简称对照表。
	// 这里只需要「是不是主人」，用配置里的 OwnerID 直接比即可；relationshipPolicy
	// 还会去读用户记忆档案，构造工具描述时不值得为此多打一次库。
	isOwner := t.runtime.effectiveConfigForEvent(t.event).IsManagerEvent(t.event)
	repositories := repositoryPublishEventRepositories(t.event, isOwner, t.settings)
	if isOwner {
		star := "\nStar 未开启：主人要点 Star 时，告诉他在插件「GitHub Issue 与 PR」的设置里打开「允许 GitHub Star」，开启后才能点。"
		if starEnabled {
			star = "\nStar 仅主人可用：operation=star、repository=owner/repo 直接点。使用该仓库当前配置的 GitHub 账号。"
		}
		if t.sharedDeclaration {
			// 全群看同一份说明，仓库清单（可能有私有仓库）不能写在这里。
			return description + star + "\n写操作按发言者的授权执行，公开仓库照常可读。用户只说仓库简称时 repository 直接填简称，会按发言者可操作的仓库匹配。"
		}
		if len(repositories) == 0 {
			return description + star + "\n你是主人：写操作不受仓库白名单限制，按用户给的 owner/repo 直接执行。"
		}
		return description + star + "\n你是主人：写操作不受仓库白名单限制。白名单仓库：" + strings.Join(repositories, "、") +
			"，用户给简称时优先按它匹配，匹配不上照用户给的 owner/repo 执行。"
	}
	// 非主人的授权清单按发言者变，放进尾部（见 accessPrompt）。工具定义排在请求最前面，
	// 同一个群里有授权和没授权的人交替说话时，描述一变整段前缀缓存连同历史都作废。
	return description + "\n写入授权限于哪些仓库以尾部“GitHub 授权”为准；公开仓库照常可读，别以未授权为由拒读。"
}

// accessPrompt 是非主人那份按发言者变化的授权说明，由系统提示词放在尾部。主人的
// 清单写在描述里：主人的工具集本来就和别人不同，前缀到不了这里。
func (t *dianaGitHubTool) accessPrompt() string {
	if t == nil || t.runtime == nil || t.trustedWebOwner || t.runtime.effectiveConfigForEvent(t.event).IsManagerEvent(t.event) {
		return ""
	}
	repositories := repositoryPublishEventRepositories(t.event, false, t.settings)
	if len(repositories) == 0 {
		return "【GitHub 授权】当前会话无写入授权，写操作会被拒；公开仓库照常可读，别以未授权为由拒读。"
	}
	return "【GitHub 授权】当前会话有写入授权的仓库：" + strings.Join(repositories, "、") +
		"。写操作仅限清单内，用户给简称时按清单填 repository，不要反问；读操作不受清单限制。"
}

// resolveRepository 规范化仓库名。只给了简称时，在当前发言者本人可操作的仓库里找唯一的
// 同名仓库；对不上时把这份清单写进报错。群里的工具说明对所有人相同，清单只能在这里按身份给。
func (t *dianaGitHubTool) resolveRepository(raw string) (string, error) {
	repository, err := normalizeGitHubRepository(raw)
	name := strings.TrimSpace(raw)
	if err == nil || name == "" || strings.Contains(name, "/") {
		return repository, err
	}
	owner := t.trustedWebOwner || t.runtime.effectiveConfigForEvent(t.event).IsManagerEvent(t.event)
	reachable := repositoryPublishEventRepositories(t.event, owner, t.settings)
	var matched []string
	for _, candidate := range reachable {
		account, repo, _ := strings.Cut(candidate, "/")
		if strings.EqualFold(account, name) || strings.EqualFold(repo, name) {
			matched = append(matched, candidate)
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	if len(matched) > 1 {
		return "", fmt.Errorf("简称 %q 对得上多个仓库：%s，请用 owner/repo 指定", name, strings.Join(matched, "、"))
	}
	if len(reachable) > 0 {
		return "", fmt.Errorf("%w。当前发言者可操作的仓库：%s", err, strings.Join(reachable, "、"))
	}
	return "", err
}

// InputSchema 声明参数契约。写操作要走确认码写在 user_confirmed_write 的字段说明里
// ——这是最容易踩的一条，放在参数旁边比埋在描述中段更显眼。
// comments 的 line 必须落在 patch 里、标题/正文超长截断、numbers 超上限，都由
// 代码校验或返回 message 说明，这里不重复。
func (t *dianaGitHubTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("要执行的操作，分工见工具描述。",
			"repo_search", "repo", "search", "get", "read_file", "pull_files", "commit_files", "compare_files", "list_files", "create", "update", "comment", "review", "close", "reopen", "star", "approve", "cancel_draft", "list_drafts"),
		"repository": toolStringParam("owner/repo；repo_search 与草稿类操作不需要。"),
		"number":     toolIntParam("Issue 或 PR 编号。", 1, 1_000_000),
		"numbers":    toolIntArrayParam("多个 Issue 做同样改动，合成一份草稿；最多 "+itoa(repositoryIssueBatchLimit)+" 个。", 1, 1_000_000),
		"query":      toolStringParam("检索词，不带 repo:、language: 等限定符。"),
		"kind":       toolEnumParam("search 专用，默认 issue。", "issue", "pull_request", "all"),
		"language":   toolStringParam("repo_search 可选：语言，如 go。"),
		"sort": toolEnumParam("repo_search 排序，默认 best_match。",
			"best_match", "stars", "forks", "updated"),
		"limit":         toolIntParam("repo_search 返回个数，默认 "+itoa(repositoryDiscoveryDefaultLimit)+"。", 1, repositoryDiscoveryMaxLimit),
		"path":          toolStringParam("read_file 必填的文件路径，如 README.md；list_files 的目录，默认根目录。"),
		"ref":           toolStringParam("分支/标签/SHA，commit_files 必填；默认为默认分支，带 number 时为 PR head。"),
		"base":          toolStringParam("compare_files 起点。"),
		"head":          toolStringParam("compare_files 终点。"),
		"recursive":     toolBoolParam("list_files 是否递归，默认 false。"),
		"file_offset":   toolIntParam("续读：按上次 message 给的值传。", 0, 1_000_000),
		"patch_line":    toolIntParam("续读：按上次 message 给的值传。", 1, 10_000_000),
		"item_offset":   toolIntParam("get、repo_search 续读：按上次 message 给的值传。", 0, 1_000_000),
		"commit_offset": toolIntParam("compare_files 续读：按上次 message 给的值传。", 0, 1_000_000),
		"start_line":    toolIntParam("get、read_file 续读时按 message 给的值传；read_file 默认 1。", 1, 10_000_000),
		"end_line":      toolIntParam("read_file 结束行，一次最多 "+itoa(repositoryFileMaxLines)+" 行。", 1, 10_000_000),
		"paths":         toolStringArrayParam("只读这些文件或目录的 diff；默认全部，按整个文件分页。"),
		"comments": map[string]any{
			"type":        "array",
			"description": "review 行内评论，最多 " + itoa(repositoryPullRequestReviewCommentLimit) + " 条，line 须在 patch 内。",
			"items": toolObjectSchema([]string{"path", "line", "body"}, map[string]any{
				"path": toolStringParam("文件路径。"),
				"line": toolIntParam("行号。", 1, 1_000_000),
				"side": toolEnumParam("RIGHT 新代码（默认），LEFT 旧代码。", "RIGHT", "LEFT"),
				"body": toolStringParam("评论内容。"),
			}),
		},
		"title":                toolStringParam("Issue 标题，create 必填。"),
		"body":                 toolStringParam("正文/评论/review 总评；update 时覆盖原文。勿写凭据、运行时 ID 或私密内容。"),
		"append_body":          toolStringParam("update 专用：追加到正文末尾；补充信息用它，不用 body 重写。"),
		"labels":               toolStringArrayParam("标签，空数组为清空。"),
		"assignees":            toolStringArrayParam("负责人，空数组为清空。"),
		"milestone":            toolStringParam("里程碑，null 为清空。"),
		"user_confirmed_write": toolBoolParam("本条消息确实要求写入时传 true，写操作必填。主人的 star 直接执行；其余写操作先生成草稿，等有权限者在后续消息同意后再 approve，由你带上对应 draft_id，不要让用户回复草稿 ID 或固定句式。"),
		"operation_id":         toolStringParam("幂等标识，重试时传相同值。"),
		"draft_id":             toolStringParam("approve、cancel_draft 必填，可用 list_drafts 查。"),
		"confirmation_token":   toolStringParam("审批返回的确认令牌，原样回传。"),
	})
}

func (t *dianaGitHubTool) Run(ctx context.Context, input map[string]any) (string, error) {
	return t.runOperation(ctx, t.CanonicalOperation(input), input)
}

func (t *dianaGitHubTool) runOperation(ctx context.Context, operation string, input map[string]any) (string, error) {
	result := repositoryIssueResult{Operation: operation, Message: "GitHub Issue 操作未执行。"}
	if operation == "" {
		return t.finish(ctx, result.fail("invalid_operation", "operation 必须是 repo_search、repo、search、get、read_file、pull_files、commit_files、compare_files、list_files、create、update、comment、review、close、reopen、star、approve、cancel_draft 或 list_drafts。"))
	}
	if t == nil || t.runtime == nil || t.plugin == nil || t.plugin.client == nil {
		return t.finish(ctx, result.fail("plugin_unavailable", "GitHub Issue 与 PR 插件未正确配置。"))
	}
	if operation == "approve" {
		return t.finish(ctx, t.approveDraft(ctx, input))
	}
	if operation == "list_drafts" {
		return t.finish(ctx, t.listDrafts(ctx, input))
	}
	if operation == "cancel_draft" {
		return t.finish(ctx, t.cancelDraft(ctx, input))
	}
	// repo_search 搜的是全站公开仓库，没有目标仓库可填，所以排在 repository
	// 规范化之前；它自己在查询里钉死 is:public，不经过按仓库分流的读 ACL。
	if operation == "repo_search" {
		return t.finish(ctx, t.searchRepositories(ctx, input))
	}
	repository, err := t.resolveRepository(configToolString(input, "repository"))
	if err != nil {
		return t.finish(ctx, result.fail("invalid_repository", err.Error()))
	}
	result.Repository = repository
	owner := t.runtime.relationshipPolicy(ctx, t.event).Owner
	if operation == "star" {
		if code, message := t.validateStarAccess(ctx); code != "" {
			return t.finish(ctx, result.fail(code, message))
		}
	}
	readOperation := repositoryIssueReadOnlyOperation(operation) && operation != "repo_search"
	redirectedFrom := ""
	var filePath string
	if readOperation {
		if operation == "read_file" {
			filePath = strings.Trim(strings.TrimSpace(configToolString(input, "path")), "/")
			if filePath == "" || strings.Contains(filePath, "..") {
				// 参数错误可以自行纠正，无须先探测仓库或让用户处理权限问题。
				result = result.fail("invalid_input", "read_file 要传 repository 和仓库内的文件 path，例如 README.md。")
				result.RelayHint = "按已知文件路径重试，路径不确定时先用 github 的 list_files 查目录。"
				return t.finish(ctx, result)
			}
		}
		// search 的 query 本地校验先于任何网络探测：注入仓库限定符、布尔操作或
		// 引号必须零请求被拒，不能先挨一发仓库元信息探测。
		if operation == "search" {
			if _, _, _, _, _, code, message := parseSearchInput(input); code != "" {
				return t.finish(ctx, result.fail(code, message))
			}
		}
		// 已按用户授权的用户保留旧版个人 Token 要求：这类用户已被显式授予该仓库的
		// 操作权，访问应归因到本人，而不是悄悄走共享公共凭据。未在任何用户名单里的
		// 用户不受此约束——公开仓库按新规则直接可读。同样必须在网络探测之前完成。
		if !owner {
			if code, message := t.validateReadCredential(repository); code != "" {
				return t.finish(ctx, result.fail(code, message))
			}
		}
		// 读操作按仓库可见性分流 ACL（关闭 #565）：
		// 公开仓库默认全员可查，不再要求逐用户授权和全局白名单；
		// 私有仓库仅主人与「私有仓库源码读取授权」名单（含 Issue 管理人员、
		// 用户仓库授权名单）内的用户可读，其余人明确拒绝且不泄露仓库信息。
		// 元信息探测返回 404 时不在这里拦截：凭据看不到的仓库，真正的读取接口
		// 同样会 404，让后续请求给出带凭据归因的错误即可，行为与旧版一致。
		visibility, apiErr := t.repositoryVisibility(ctx, repository)
		// 仓库改过名，旧名的元信息探测会收到 301。读操作不写东西，直接换新名字接着读。
		if apiErr != nil && apiErr.Code == "redirect_refused" {
			if renamed, ok := t.renamedRepository(ctx, repository); ok {
				redirectedFrom, repository = repository, renamed
				result.Repository = renamed
				visibility, apiErr = t.repositoryVisibility(ctx, repository)
			}
		}
		if apiErr != nil && apiErr.Code != "not_found" {
			return t.finish(ctx, result.fail(apiErr.Code, t.failureMessage(apiErr.Code)))
		}
		if apiErr == nil && visibility == repositoryVisibilityPrivate && !owner {
			code, message := t.validatePrivateReadAccess(ctx, repository)
			// 授权名单里写的可能还是旧名。
			if code != "" && redirectedFrom != "" {
				if previousCode, _ := t.validatePrivateReadAccess(ctx, redirectedFrom); previousCode == "" {
					code, message = "", ""
				}
			}
			if code != "" {
				return t.finish(ctx, result.fail(code, message))
			}
		}
	} else {
		userAllowed, groupAllowed, code, message := repositoryPublishAccessForEvent(t.event, repository, owner, t.settings, t.groupRoleResolver(ctx))
		if code != "" {
			return t.finish(ctx, result.fail(code, message))
		}
		if operation == "create" && !userAllowed && groupAllowed {
			return t.finish(ctx, t.createWriteDraft(ctx, repository, operation, input))
		}
		if !userAllowed {
			return t.finish(ctx, result.fail("permission_denied", "当前用户没有该仓库的审批或写入权限。"))
		}
	}
	if operation != "create" && operation != "search" && operation != "repo" {
		result.RequestedNumber = repositoryIssueNumber(input)
		result.RequestedNumbers = repositoryIssueBatchTargets(input)
	}
	if readOperation {
		if operation == "repo" {
			return t.finishRead(ctx, redirectedFrom, t.repositoryProfile(ctx, repository))
		}
		if operation == "get" {
			return t.finishRead(ctx, redirectedFrom, t.get(ctx, repository, input))
		}
		if operation == "pull_files" {
			return t.finishRead(ctx, redirectedFrom, t.pullFiles(ctx, repository, input))
		}
		if operation == "read_file" {
			return t.finishRead(ctx, redirectedFrom, t.readFile(ctx, repository, filePath, input))
		}
		if operation == "commit_files" {
			return t.finishRead(ctx, redirectedFrom, t.commitFiles(ctx, repository, input))
		}
		if operation == "compare_files" {
			return t.finishRead(ctx, redirectedFrom, t.compareFiles(ctx, repository, input))
		}
		if operation == "list_files" {
			return t.finishRead(ctx, redirectedFrom, t.listFiles(ctx, repository, input))
		}
		return t.finishRead(ctx, redirectedFrom, t.search(ctx, repository, input))
	}
	if code, message := t.validateWriteAccess(repository, owner); code != "" {
		return t.finish(ctx, result.fail(code, message))
	}
	// 写操作一律先落草稿给用户过目；有权限的人在后续消息里同意后才由 approve 执行。
	return t.finish(ctx, t.createWriteDraft(ctx, repository, operation, input))
}

// draftScope 是草稿归属的会话范围：群聊按群，私聊按用户。
func (t *dianaGitHubTool) draftScope() string {
	if t.event.Kind != EventKindGroup {
		return "private:" + strings.TrimSpace(t.event.UserID)
	}
	return strings.TrimSpace(t.event.GroupID)
}

// backgroundRunContext 判断当前是不是定时任务、事件触发这类后台运行。
// 它们的原文可能带着旧指令，不能当成本轮用户的确认。
func backgroundRunContext(ctx context.Context) bool {
	if ctx.Value(scheduledQueryRunContextKey{}) == true || eventTriggerRunFromContext(ctx) {
		return true
	}
	switch llmUsagePurposeFromContext(ctx) {
	case PurposeScheduledQuery, PurposeEventTrigger, PurposeFeedReply:
		return true
	}
	return false
}

func normalizeRepositoryIssueOperation(operation, state string) string {
	switch strings.ToLower(strings.TrimSpace(operation)) {
	case "search", "find", "list":
		return "search"
	case "repo_search", "search_repositories", "search_repos", "find_repository", "find_repositories", "recommend_repository":
		return "repo_search"
	case "repo", "repository", "repo_info", "repository_info", "repo_profile":
		return "repo"
	case "get", "get_issue", "view", "read", "show":
		return "get"
	case "star":
		return "star"
	case "create", "create_issue", "new":
		return "create"
	case "update", "update_issue", "edit":
		return "update"
	case "pull_files", "files", "diff", "pull_diff", "get_pull_files":
		return "pull_files"
	case "read_file", "file", "get_file", "file_content":
		return "read_file"
	case "commit_files", "commit", "commit_diff", "get_commit":
		return "commit_files"
	case "compare_files", "compare", "compare_diff":
		return "compare_files"
	case "list_files", "tree", "ls", "list_dir", "list_directory":
		return "list_files"
	case "review", "review_pull", "pull_review":
		return "review"
	case "comment", "comment_issue", "reply":
		return "comment"
	case "close", "closed":
		return "close"
	case "reopen":
		return "reopen"
	case "approve", "approve_draft":
		return "approve"
	case "list_drafts", "drafts", "list_draft":
		return "list_drafts"
	case "cancel_draft", "cancel_draft_issue":
		return "cancel_draft"
	case "set_state":
		switch strings.ToLower(strings.TrimSpace(state)) {
		case "closed", "close":
			return "close"
		case "open", "reopen":
			return "reopen"
		}
	}
	return ""
}

// repositoryPublishUserScopedAllowed limits standalone drafter grants to private chats.
// Manager grants are matched separately and apply in both private and group chats.
func repositoryPublishUserScopedAllowed(event MessageEvent, access map[string]map[string]bool, repositoryKey string) bool {
	if event.Kind == EventKindGroup {
		return false
	}
	return access[strings.TrimSpace(event.UserID)][repositoryKey]
}

func repositoryPublishAccessForEvent(event MessageEvent, repository string, owner bool, settings SettingValues, groupRole groupRoleResolver) (bool, bool, string, string) {
	if owner {
		return true, event.Kind == EventKindGroup, "", ""
	}
	legacyUsers, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return false, false, "invalid_user_repository_access", "用户仓库授权配置无效。"
	}
	legacyGroups, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return false, false, "invalid_group_repository_access", "群聊草稿范围配置无效。"
	}
	key := strings.ToLower(repository)
	managerUsers, managerGroups, draftUsers, draftGroups, err := repositoryPublishEffectiveAccess(settings, legacyUsers, legacyGroups)
	if err != nil {
		return false, false, "invalid_repository_access", "Issue 授权配置无效。"
	}
	managerGroupRoles, draftGroupRoles, err := repositoryPublishEffectiveGroupRoles(settings)
	if err != nil {
		return false, false, "invalid_repository_access", "按群授权的身份要求配置无效。"
	}
	userID, groupID := strings.TrimSpace(event.UserID), strings.TrimSpace(event.GroupID)
	inGroup := event.Kind == EventKindGroup
	groupManager := inGroup && managerGroups[groupID][key]
	groupDrafter := inGroup && draftGroups[groupID][key]

	// 个人管理授权跨会话生效；单独的草稿提交授权仍限私聊。
	userManager := managerUsers[userID][key]
	userDrafter := userManager || repositoryPublishUserScopedAllowed(event, draftUsers, key)
	// 记下「这个人确实有按用户的授权，只是在群里不算数」，拒绝时好说清差在哪。
	userGrantPrivateOnly := inGroup && !userManager && draftUsers[userID][key]

	// 身份要求只有真的写了后缀才去查身份：绝大多数部署一条都没有，不该为了「万一
	// 要判」给每次调用多打一次群成员查询。
	var role GroupRole
	var roleResolved bool
	satisfies := func(requirement repositoryAccessRole) bool {
		if requirement == repositoryAccessRoleAllMembers {
			return true
		}
		if !roleResolved {
			role, roleResolved = resolvedGroupRole(groupRole), true
		}
		return requirement.satisfiedBy(role)
	}
	blocked := repositoryAccessRoleAllMembers
	if groupManager {
		if requirement := managerGroupRoles.requirement(groupID, key); !satisfies(requirement) {
			groupManager, blocked = false, requirement
		}
	}
	if groupDrafter {
		if requirement := draftGroupRoles.requirement(groupID, key); !satisfies(requirement) {
			groupDrafter = false
			if blocked == repositoryAccessRoleAllMembers {
				blocked = requirement
			}
		}
	}

	directAllowed := userManager || groupManager
	draftAllowed := userDrafter || groupDrafter
	if !directAllowed && !draftAllowed {
		// 「你有授权，但那是按用户的、只在私聊算数」是最容易撞上也最容易修的一种，先说它。
		if userGrantPrivateOnly {
			return false, false, "permission_denied", "你对该仓库只有按用户的草稿提交授权，这项授权仅在私聊生效。" +
				"请在私聊里操作；要在本群操作，让主人把这个群加进该仓库的按群授权，或把你加进本群的群聊草稿审批人。"
		}
		if blocked != repositoryAccessRoleAllMembers {
			return false, false, "permission_denied", repositoryPublishGroupRoleDeniedMessage(blocked, role)
		}
		return false, false, "permission_denied", "当前群聊不能为该仓库发起草稿，当前用户也没有该仓库权限。"
	}
	allowed, err := repositoryPublishAllowlist(settings.String(repositoryPublishSettingAllowlist, ""))
	if err != nil {
		return false, false, "invalid_allowlist", "仓库写入白名单配置无效，请使用逗号或换行分隔的精确 owner/repo。"
	}
	if !allowed[key] {
		return false, false, "repository_not_allowed", "目标仓库不在“GitHub Issue 与 PR”插件的全局白名单中。"
	}
	return directAllowed, draftAllowed, "", ""
}

// repositoryPublishEffectiveGroupRoles 返回按群授权的身份要求，合并口径与
// repositoryPublishEffectiveAccess 的名单一致：草稿侧要把管理侧并进来，重合的组合
// 取更宽的一条——否则「管理人员限管理员」会连带把本来放给全体成员的草稿权收走。
// 这里自己重新解析一遍「群聊草稿范围」，不复用调用方手上那份：
// repositoryPublishEffectiveAccess 会把管理人员就地合并进它收到的 legacy map，
// 拿被改过的 map 来判断「草稿侧本来就授过这个组合」会把每条都判成授过，
// 身份要求随之被放宽成所有成员。
func repositoryPublishEffectiveGroupRoles(settings SettingValues) (repositoryAccessRoles, repositoryAccessRoles, error) {
	_, managerRoles, err := repositoryPublishGroupAccessRules(settings.String(repositoryPublishSettingManagerGroups, ""))
	if err != nil {
		return nil, nil, err
	}
	draftAccess, draftRoles, err := repositoryPublishGroupAccessRules(settings.String(repositoryPublishSettingDraftGroups, ""))
	if err != nil {
		return nil, nil, err
	}
	if len(draftAccess) == 0 {
		draftAccess, draftRoles, err = repositoryPublishGroupAccessRules(settings.String(repositoryPublishSettingGroupAccess, ""))
		if err != nil {
			return nil, nil, err
		}
	}
	effectiveDraft := repositoryAccessRoles{}
	for scopeID, repositories := range draftRoles {
		for repository, requirement := range repositories {
			effectiveDraft.set(scopeID, repository, requirement)
		}
	}
	for scopeID, repositories := range managerRoles {
		for repository, requirement := range repositories {
			if draftAccess[scopeID][repository] {
				requirement = requirement.looser(effectiveDraft.requirement(scopeID, repository))
			}
			effectiveDraft.set(scopeID, repository, requirement)
		}
	}
	return managerRoles, effectiveDraft, nil
}

// repositoryPublishGroupRoleDeniedMessage 说清楚差在哪：是身份不够，还是平台压根
// 没告诉我们身份。后者要写明，否则群主自己被拒会以为是配置错了。
func repositoryPublishGroupRoleDeniedMessage(requirement repositoryAccessRole, role GroupRole) string {
	const tail = "（这里说的是你在群里的身份，不是 Diana 的“Issue 管理人员”名单。" +
		"想在本群单独放行某个人，让主人把他加进“群聊草稿审批人（按群）”；也可配置该仓库的按用户管理授权。）"
	if label := GroupRoleLabel(role); label != "" {
		return "本群对该仓库的授权只对" + requirement.label() + "生效，你当前的群身份是" + label + "，已拒绝。" + tail
	}
	return "本群对该仓库的授权只对" + requirement.label() + "生效，但当前平台没有提供你的群身份，无法确认，已拒绝。" + tail
}

func repositoryPublishEffectiveAccess(settings SettingValues, legacyUsers, legacyGroups map[string]map[string]bool) (map[string]map[string]bool, map[string]map[string]bool, map[string]map[string]bool, map[string]map[string]bool, error) {
	managerUsers, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingManagerUsers, ""))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	managerGroups, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingManagerGroups, ""))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	draftUsers, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingDraftUsers, ""))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	draftGroups, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingDraftGroups, ""))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if len(managerUsers) == 0 {
		managerUsers = legacyUsers
	}
	if len(draftGroups) == 0 {
		draftGroups = legacyGroups
	}
	// Managers can always submit a draft as well.
	for id, repos := range managerUsers {
		if draftUsers[id] == nil {
			draftUsers[id] = map[string]bool{}
		}
		for repo := range repos {
			draftUsers[id][repo] = true
		}
	}
	for id, repos := range managerGroups {
		if draftGroups[id] == nil {
			draftGroups[id] = map[string]bool{}
		}
		for repo := range repos {
			draftGroups[id][repo] = true
		}
	}
	return managerUsers, managerGroups, draftUsers, draftGroups, nil
}

func repositoryIssueCurrentRequestText(event MessageEvent) string {
	var builder strings.Builder
	for _, segment := range event.Segments {
		if segment.Type == "text" && segment.Data["source_type"] != "forward" {
			builder.WriteString(segment.Data["text"])
		}
	}
	text := repositoryIssueStripUntrustedContext(builder.String())
	if text != "" || len(event.Segments) > 0 {
		return text
	}
	return repositoryIssueStripUntrustedContext(event.RawMessage)
}

func repositoryIssueStripUntrustedContext(text string) string {
	for _, marker := range []string{"<" + quotedMessageTag + ">", "<" + resolvedReferenceTag + ">", "【合并转发 "} {
		if index := strings.Index(text, marker); index >= 0 {
			text = text[:index]
		}
	}
	return strings.TrimSpace(text)
}

func repositoryIssueMentionedNumbers(text string) map[int]bool {
	result := map[int]bool{}
	for _, match := range repositoryIssueNumberMentionPattern.FindAllStringSubmatchIndex(text, -1) {
		if len(match) < 4 || match[2] < 0 {
			continue
		}
		number, err := strconv.Atoi(text[match[2]:match[3]])
		if err != nil || number <= 0 {
			continue
		}
		result[number] = true
	}
	return result
}

// repositoryIssueFailureRelayHint 跟着每一次失败回去，而不是写在工具描述里。
//
// 拒绝的理由都在 message 里：差在哪个身份档、当前是什么身份、想单独放行该改哪项
// 配置。模型把它含糊成一句「我没有权限」，用户就不知道下一步该做什么。这句提醒只在
// 真的失败时才需要，挂在结果上只付一次，写进描述则是每个请求都付。
const repositoryIssueFailureRelayHint = "把上面这条 message 原样转达给用户，说清差在哪、下一步能做什么，不要含糊成一句我没有权限。"

// repositoryIssueLandedReplyHint 跟着每一次落地的写入回去。模型在历史里见过订阅推送的
// 「GitHub 动态：…」卡片，刚建完 Issue 就照着格式在回复里自己拼一张，二十几秒后真正的
// 推送再来一张。说清楚卡片由订阅负责，它只需要用自己的话交代结果。
const repositoryIssueLandedReplyHint = "用自己的话简短说明结果并附上链接即可，不要照着“GitHub 动态：…”这类订阅推送卡片的格式自己拼一张；订阅了这个仓库的会话，卡片由系统自动推送。"

func (r repositoryIssueResult) fail(code, message string) repositoryIssueResult {
	r.OK = false
	r.Outcome = "failed"
	r.FailureCode = strings.TrimSpace(code)
	r.Message = strings.TrimSpace(message)
	r.RelayHint = repositoryIssueFailureRelayHint
	return r
}

func (t *dianaGitHubTool) finish(ctx context.Context, result repositoryIssueResult) (string, error) {
	if result.Operation != "" && !repositoryIssueReadOnlyOperation(result.Operation) {
		t.audit(result)
	}
	// GitHub 上已经落地的写入不可撤销：标记之后，这一轮回复不会再被后续消息
	// 打断丢弃，用户至少能看到「已经建好了」和链接。草稿只存在本地，不算。
	if result.OK && result.Outcome != "" && result.Outcome != "draft_pending" && result.Operation != "list_drafts" && !repositoryIssueReadOnlyOperation(result.Operation) {
		markExternalSideEffect(ctx)
		if result.Operation != "cancel_draft" {
			result.ReplyHint = repositoryIssueLandedReplyHint
			// 仓库订阅下一轮会把这次写入当成新动态报回来，跟评据此跳过，见 repository_own_writes.go。
			if t != nil && t.runtime != nil {
				t.runtime.noteOwnRepositoryWriteResult(result)
			}
		}
	}
	body, err := marshalRepositoryResult(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// repositoryIssueReadOnlyOperation 圈出纯查询操作：它们不写 GitHub，既不进操作审计，
// 也不该把这一轮回复标成「有外部副作用、不可打断」。
func repositoryIssueReadOnlyOperation(operation string) bool {
	switch operation {
	case "search", "repo_search", "repo", "get", "pull_files", "read_file", "commit_files", "compare_files", "list_files":
		return true
	}
	return false
}

// groupRoleResolver 返回「取当前发言人在本群的身份」的惰性闭包。事件里带就用事件
// 里的——OneBot 每条群消息都带 sender.role；带不到再回查一次群成员信息。查不到返回
// 空串，按「身份未知」处理，不当成普通成员放行。
//
// 这里说的是发言人在群里的身份（群主 / 群管理员 / 群成员），和 Diana 自己的
// 「Issue 管理人员」是两回事：后者是这个插件的授权名单，跟着人或群走，私聊也算数。
func (t *dianaGitHubTool) groupRoleResolver(ctx context.Context) groupRoleResolver {
	return func() GroupRole {
		if t == nil || t.event.Kind != EventKindGroup || strings.TrimSpace(t.event.GroupID) == "" {
			return ""
		}
		if role := NormalizeGroupRole(t.event.SenderRole); role != "" {
			return role
		}
		if t.runtime == nil {
			return ""
		}
		member, err := t.runtime.getGroupMemberInfoForEvent(ctx, t.event, t.event.GroupID, t.event.UserID)
		if err != nil {
			return ""
		}
		return NormalizeGroupRole(member.Role)
	}
}

func (t *dianaGitHubTool) validateWriteAccess(repository string, owner bool) (string, string) {
	// 主人不受写入白名单限制：白名单是给其他用户划的边界，主人自己的写入本来
	// 就要过确认码，仓库范围不必再替他圈一遍。非主人继续精确匹配白名单。
	if !owner {
		allowed, err := repositoryPublishAllowlist(t.settings.String(repositoryPublishSettingAllowlist, ""))
		if err != nil {
			return "invalid_allowlist", "仓库写入白名单配置无效，请使用逗号或换行分隔的精确 owner/repo。"
		}
		if !allowed[strings.ToLower(repository)] {
			return "repository_not_allowed", "目标仓库不在“GitHub Issue 与 PR”插件的精确写入白名单中。"
		}
		legacyUsers, err := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
		if err != nil {
			return "invalid_user_repository_access", "用户仓库授权配置无效。"
		}
		legacyGroups, err := repositoryPublishGroupAccess(t.settings.String(repositoryPublishSettingGroupAccess, ""))
		if err != nil {
			return "invalid_group_repository_access", "群聊仓库授权配置无效。"
		}
		managerUsers, managerGroups, _, _, err := repositoryPublishEffectiveAccess(t.settings, legacyUsers, legacyGroups)
		if err != nil {
			return "invalid_repository_access", "Issue 授权配置无效。"
		}
		userID := strings.TrimSpace(t.event.UserID)
		key := strings.ToLower(repository)
		// 个人管理授权跨会话生效；按群授权和本群审批人提供其他授权路径。
		userDirect := managerUsers[userID][key]
		groupDirect := t.event.Kind == EventKindGroup && managerGroups[strings.TrimSpace(t.event.GroupID)][key]
		groupApprover := false
		if !userDirect && !groupDirect && t.event.Kind == EventKindGroup {
			approvers, approverErr := repositoryPublishGroupApprovers(t.settings.String(repositoryPublishSettingApproverGroups, ""))
			if approverErr != nil {
				return "invalid_group_approver_access", "群聊草稿审批人配置无效，请按每行“群 ID = 用户 ID, 用户 ID”填写。"
			}
			groupApprover = approvers[strings.TrimSpace(t.event.GroupID)][userID]
		}
		if !userDirect && !groupDirect && !groupApprover {
			return "permission_denied", "当前用户没有该仓库的写入权限。"
		}
		// 整个群被放开时用公共 Token；落到个人头上的放行（私聊里的管理员、群里的审批人）
		// 都要用本人的 Token，写到 GitHub 上的东西必须归因到具体的人。
		if groupDirect {
			return "", ""
		}
		tokens, err := repositoryPublishUserTokens(t.settings.String(repositoryPublishSettingUserTokens, ""))
		if err != nil {
			return "invalid_user_tokens", "用户 GitHub Token 配置无效。"
		}
		modes, err := repositoryPublishUserAuthModes(t.settings.String(repositoryPublishSettingUserAuth, ""))
		if err != nil {
			return "invalid_user_auth_modes", "用户 GitHub 认证来源配置无效。"
		}
		mode := modes[userID]
		// 未配置来源的旧规则继续要求个人 Token，避免升级后悄然扩大凭据权限。
		if (mode == "" || mode == repositoryPublishAuthToken) && strings.TrimSpace(tokens[userID]) == "" {
			return "user_token_required", "当前授权用户尚未配置自己的 GitHub Token。"
		}
		if mode == repositoryPublishUserAuthInherit && repositoryPublishAuthMode(t.settings) == repositoryPublishAuthToken && t.effectiveGlobalToken() == "" {
			return "token_required", "当前用户沿用的全局认证方式要求配置 GitHub Token，请在“GitHub 仓库 · 设置”里填写。"
		}
		return "", ""
	}
	if _, _, ok := t.repositoryBoundCredential(repository); ok {
		return "", ""
	}
	mode := repositoryPublishAuthMode(t.settings)
	if mode == repositoryPublishAuthToken && t.effectiveGlobalToken() == "" {
		return "token_required", "当前认证方式要求配置 GitHub Token，请在“GitHub 仓库 · 设置”里填写。"
	}
	return "", ""
}

const (
	repositoryVisibilityPublic  = "public"
	repositoryVisibilityPrivate = "private"
)

// repositoryVisibility 读取仓库元信息判断公开/私有。走凭据链（用户 Token、仓库绑定
// 凭据、公共 Token、gh）：凭据可见的私有仓库返回 private，公开仓库无论带不带凭据
// 都返回 public；凭据也看不到的仓库按 GitHub 的口径返回 not_found——不区分「不存在」
// 和「无权访问」，免得拿探测接口枚举别人的私有仓库。
func (t *dianaGitHubTool) repositoryVisibility(ctx context.Context, repository string) (string, *repositoryIssueAPIError) {
	var meta struct {
		Private bool `json:"private"`
	}
	if apiErr := t.doJSON(ctx, http.MethodGet, "/repos/"+repository, nil, &meta); apiErr != nil {
		return "", apiErr
	}
	if meta.Private {
		return repositoryVisibilityPrivate, nil
	}
	return repositoryVisibilityPublic, nil
}

// validateReadCredential 保留旧版对「已按用户授权」用户的个人 Token 要求（关闭
// #565）：这类用户已被显式授予该仓库的操作权，读操作也应归因到本人，而不是用共享
// 公共凭据代替。未在任何用户名单里的用户不受此约束。返回非空 code 即拒绝。
func (t *dianaGitHubTool) validateReadCredential(repository string) (string, string) {
	key := strings.ToLower(repository)
	legacyUsers, err := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return "invalid_user_repository_access", "用户仓库授权配置无效。"
	}
	legacyGroups, err := repositoryPublishGroupAccess(t.settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return "invalid_group_repository_access", "群聊仓库授权配置无效。"
	}
	managerUsers, managerGroups, _, _, err := repositoryPublishEffectiveAccess(t.settings, legacyUsers, legacyGroups)
	if err != nil {
		return "invalid_repository_access", "Issue 授权配置无效。"
	}
	groupDirect := t.event.Kind == EventKindGroup && managerGroups[strings.TrimSpace(t.event.GroupID)][key]
	// 可见性探测前保持公开读取兼容：群内不强制个人 Token。探测确认私有后，
	// 按用户放行的管理人员由 validateGroupPrivateReadAccess 补做个人凭据校验。
	if !repositoryPublishUserScopedAllowed(t.event, managerUsers, key) || groupDirect {
		return "", ""
	}
	return t.validatePersonalReadCredential()
}

func (t *dianaGitHubTool) validatePersonalReadCredential() (string, string) {
	userID := strings.TrimSpace(t.event.UserID)
	tokens, err := repositoryPublishUserTokens(t.settings.String(repositoryPublishSettingUserTokens, ""))
	if err != nil {
		return "invalid_user_tokens", "用户 GitHub Token 配置无效。"
	}
	modes, err := repositoryPublishUserAuthModes(t.settings.String(repositoryPublishSettingUserAuth, ""))
	if err != nil {
		return "invalid_user_auth_modes", "用户 GitHub 认证来源配置无效。"
	}
	mode := modes[userID]
	// 未配置来源的旧规则继续要求个人 Token，避免升级后悄然扩大凭据权限。
	if (mode == "" || mode == repositoryPublishAuthToken) && strings.TrimSpace(tokens[userID]) == "" {
		return "user_token_required", "当前授权用户尚未配置自己的 GitHub Token。"
	}
	if mode == repositoryPublishUserAuthInherit && repositoryPublishAuthMode(t.settings) == repositoryPublishAuthToken && t.effectiveGlobalToken() == "" {
		return "token_required", "当前用户沿用的全局认证方式要求配置 GitHub Token，请在“GitHub 仓库 · 设置”里填写。"
	}
	return "", ""
}

// validatePrivateReadAccess 校验非主人用户是否有私有仓库的源码读取授权。
// 授权来源按宽口径取并集：「私有仓库源码读取授权」+ Issue 管理人员（含「用户仓库
// 授权」回落）——这两拨人都已被后台显式授予该仓库的操作权，读代码不该比写 Issue
// 更严。返回非空 code 即拒绝，提示里只说授权路径，不泄露仓库内容。
func (t *dianaGitHubTool) validatePrivateReadAccess(ctx context.Context, repository string) (string, string) {
	key := strings.ToLower(repository)
	if t.event.Kind == EventKindGroup {
		return t.validateGroupPrivateReadAccess(ctx, repository)
	}
	userID := strings.TrimSpace(t.event.UserID)
	codeUsers, err := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingCodeUsers, ""))
	if err != nil {
		return "invalid_repository_access", "私有仓库源码读取授权配置无效，请按每行“用户ID = owner/repo, owner/repo”填写。"
	}
	if codeUsers[userID][key] {
		return "", ""
	}
	legacyUsers, _ := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
	managerUsers, _, _, _, effErr := repositoryPublishEffectiveAccess(t.settings, legacyUsers, map[string]map[string]bool{})
	if effErr != nil {
		return "invalid_repository_access", "Issue 授权配置无效。"
	}
	if managerUsers[userID][key] {
		return "", ""
	}
	return "permission_denied", "该仓库是私有仓库，仅机器人主人、该仓库的授权管理人员及私聊中的源码读取授权用户可以读取；当前用户不在授权名单。"
}

// 群聊私有读取只放行该仓库的管理人员；单独源码授权、草稿提交者和
// 群管理员身份本身均不授予此权限。管理人员的写入另受白名单和确认码校验。
func (t *dianaGitHubTool) validateGroupPrivateReadAccess(ctx context.Context, repository string) (string, string) {
	key := strings.ToLower(repository)
	legacyUsers, err := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return "invalid_repository_access", "用户仓库授权配置无效。"
	}
	managerUsers, managerGroups, _, _, err := repositoryPublishEffectiveAccess(t.settings, legacyUsers, map[string]map[string]bool{})
	if err != nil {
		return "invalid_repository_access", "Issue 授权配置无效。"
	}
	groupID := strings.TrimSpace(t.event.GroupID)
	if managerGroups[groupID][key] {
		roles, _, err := repositoryPublishEffectiveGroupRoles(t.settings)
		if err != nil {
			return "invalid_repository_access", "Issue 授权配置无效。"
		}
		requirement := roles.requirement(groupID, key)
		if requirement == repositoryAccessRoleAllMembers || requirement.satisfiedBy(resolvedGroupRole(t.groupRoleResolver(ctx))) {
			return "", ""
		}
	}
	if managerUsers[strings.TrimSpace(t.event.UserID)][key] {
		// 与私聊中的个人管理授权使用同一凭据要求，不影响群内公开仓库读取。
		return t.validatePersonalReadCredential()
	}
	return "permission_denied", "群聊中查看私有仓库需要该仓库的管理人员授权；群管理员身份或草稿提交权限不能代替仓库授权。"
}

// effectiveGlobalToken 返回实际会用到的公共 Token：优先发布插件自己的那份，为空时
// 回落到订阅插件，与 repositoryPublishCredential 的取值口径保持一致。
func (t *dianaGitHubTool) effectiveGlobalToken() string {
	if token := strings.TrimSpace(t.settings.String(repositoryPublishSettingToken, "")); token != "" {
		return token
	}
	return t.sharedGitHubToken()
}

func repositoryPublishAuthMode(settings SettingValues) string {
	switch strings.ToLower(strings.TrimSpace(settings.String(repositoryPublishSettingAuthMode, repositoryPublishAuthToken))) {
	case repositoryPublishAuthGH:
		return repositoryPublishAuthGH
	case repositoryPublishAuthAuto:
		return repositoryPublishAuthAuto
	default:
		return repositoryPublishAuthToken
	}
}

func repositoryPublishUserHasAccess(userID string, settings SettingValues) bool {
	legacy, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return false
	}
	managers, _, drafts, _, err := repositoryPublishEffectiveAccess(settings, legacy, map[string]map[string]bool{})
	return err == nil && (len(managers[strings.TrimSpace(userID)]) > 0 || len(drafts[strings.TrimSpace(userID)]) > 0)
}

func repositoryPublishEventHasAccess(event MessageEvent, settings SettingValues) bool {
	if event.Kind != EventKindGroup {
		return repositoryPublishUserHasAccess(event.UserID, settings)
	}
	if strings.TrimSpace(event.GroupID) == "" {
		return false
	}
	legacy, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return false
	}
	legacyUsers, userErr := repositoryPublishUserAccess(settings.String(repositoryPublishSettingUserAccess, ""))
	if userErr != nil {
		return false
	}
	users, managers, _, drafts, err := repositoryPublishEffectiveAccess(settings, legacyUsers, legacy)
	return err == nil && (len(users[strings.TrimSpace(event.UserID)]) > 0 || len(managers[strings.TrimSpace(event.GroupID)]) > 0 || len(drafts[strings.TrimSpace(event.GroupID)]) > 0)
}

// repositoryPublishToolExposed 决定非主人这一轮要不要登记 github 工具。群聊按群判定：
// 本群有授权，或者配了按人的授权（那个人可能就在这个群里），就对全群登记。没授权的人
// 拿到的也只是 Run 本来就放开的那些（公开仓库可读，#576），写入照样按白名单拒。
// 按人登记会让同一个群里的工具定义随发言者增减，整段前缀缓存跟着作废。
func repositoryPublishToolExposed(event MessageEvent, settings SettingValues) bool {
	if repositoryPublishHasPublicReadCredential(settings) {
		return true
	}
	if repositoryPublishEventHasAccess(event, settings) {
		return true
	}
	if event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return false
	}
	legacyGroups, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return false
	}
	legacyUsers, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return false
	}
	managerUsers, _, _, _, err := repositoryPublishEffectiveAccess(settings, legacyUsers, legacyGroups)
	return err == nil && len(managerUsers) > 0
}

func repositoryPublishHasPublicReadCredential(settings SettingValues) bool {
	if strings.TrimSpace(settings.String(repositoryPublishSettingToken, "")) != "" {
		return true
	}
	return repositoryPublishAuthMode(settings) != repositoryPublishAuthToken
}

func (r *Runtime) repositoryPublishToolExposedForEvent(event MessageEvent, settings SettingValues) bool {
	if repositoryPublishToolExposed(event, settings) {
		return true
	}
	if r != nil && r.plugins != nil {
		if _, watchSettings, enabled := r.pluginWithSettingsForEvent(repositoryWatchPluginID, event); enabled {
			if strings.TrimSpace(watchSettings.String(repositoryWatchSettingToken, "")) != "" {
				return true
			}
		}
	}
	return false
}

// repositoryPublishGroupApprovers 解析「群 ID = 用户 ID, 用户 ID」。
//
// Group approvers supplement repository managers within this group draft scope.
func repositoryPublishGroupApprovers(raw string) (map[string]map[string]bool, error) {
	approvers := map[string]map[string]bool{}
	for _, line := range strings.FieldsFunc(raw, func(char rune) bool { return char == '\n' || char == '\r' || char == ';' || char == '；' }) {
		groupID, users, ok := strings.Cut(line, "=")
		groupID = strings.TrimSpace(groupID)
		if !ok || groupID == "" || strings.Contains(users, "=") {
			return nil, fmt.Errorf("invalid group approver rule")
		}
		if approvers[groupID] == nil {
			approvers[groupID] = map[string]bool{}
		}
		for _, item := range strings.Split(users, ",") {
			user := strings.TrimSpace(item)
			if user == "" {
				return nil, fmt.Errorf("invalid group approver rule")
			}
			approvers[groupID][user] = true
		}
	}
	return approvers, nil
}

// repositoryPublishEventCanApprove 判定这次事件能不能审批或取消某个仓库的草稿。
//
// 除了本来就有直接写入权限的人，群里还认「群聊草稿审批人」名单。审批人只能推动草稿，
// 不能绕过草稿直接写：能批哪些仓库由本群的草稿范围决定，否则填一个审批人等于把整份
// 白名单都交给他。
func repositoryPublishEventCanApprove(event MessageEvent, repository string, owner bool, settings SettingValues, groupRole groupRoleResolver) (bool, string, string) {
	direct, draftScoped, code, message := repositoryPublishAccessForEvent(event, repository, owner, settings, groupRole)
	if direct {
		return true, "", ""
	}
	if event.Kind != EventKindGroup || !draftScoped {
		if code == "" {
			code, message = "permission_denied", "当前用户没有该仓库的审批权限。"
		}
		return false, code, message
	}
	approvers, err := repositoryPublishGroupApprovers(settings.String(repositoryPublishSettingApproverGroups, ""))
	if err != nil {
		return false, "invalid_group_approver_access", "群聊草稿审批人配置无效，请按每行“群 ID = 用户 ID, 用户 ID”填写。"
	}
	if !approvers[strings.TrimSpace(event.GroupID)][strings.TrimSpace(event.UserID)] {
		return false, "permission_denied", "当前用户不是本群的草稿审批人。群聊草稿可由该仓库的授权管理人员或本群草稿审批人审批。"
	}
	return true, "", ""
}

func repositoryPublishUserAccess(raw string) (map[string]map[string]bool, error) {
	return repositoryPublishScopedAccess(raw, "user")
}

func repositoryPublishGroupAccess(raw string) (map[string]map[string]bool, error) {
	return repositoryPublishScopedAccess(raw, "group")
}

func repositoryPublishScopedAccess(raw, scope string) (map[string]map[string]bool, error) {
	access, _, err := repositoryPublishScopedAccessRules(raw, scope)
	return access, err
}

// repositoryPublishGroupAccessRules 在解析按群授权的同时取出每条的身份要求。
func repositoryPublishGroupAccessRules(raw string) (map[string]map[string]bool, repositoryAccessRoles, error) {
	return repositoryPublishScopedAccessRules(raw, "group")
}

// repositoryPublishScopedAccessRules 解析「ID = owner/repo, owner/repo」。按群授权的
// 每个仓库后面可以跟 #group_admin 这样的身份要求后缀，不写等于「所有成员」，老配置
// 读进来语义不变。用户授权没有群身份可言，带后缀直接判错，免得填错地方还悄悄生效。
func repositoryPublishScopedAccessRules(raw, scope string) (map[string]map[string]bool, repositoryAccessRoles, error) {
	access := map[string]map[string]bool{}
	roles := repositoryAccessRoles{}
	for _, line := range strings.FieldsFunc(raw, func(char rune) bool { return char == '\n' || char == '\r' || char == ';' || char == '；' }) {
		scopeID, repositories, ok := strings.Cut(line, "=")
		scopeID = strings.TrimSpace(scopeID)
		if !ok || scopeID == "" || strings.Contains(repositories, "=") {
			return nil, nil, fmt.Errorf("invalid %s repository rule", scope)
		}
		if access[scopeID] == nil {
			access[scopeID] = map[string]bool{}
		}
		for _, item := range strings.Split(repositories, ",") {
			item, suffix, hasSuffix := strings.Cut(item, repositoryAccessRoleSeparator)
			if hasSuffix && scope != "group" {
				return nil, nil, fmt.Errorf("invalid %s repository rule: group role requirement is only valid for group access", scope)
			}
			requirement, err := parseRepositoryAccessRole(suffix)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid %s repository rule: %w", scope, err)
			}
			repository, err := normalizeGitHubRepository(item)
			if err != nil {
				return nil, nil, err
			}
			key := strings.ToLower(repository)
			access[scopeID][key] = true
			if requirement != repositoryAccessRoleAllMembers {
				roles.set(scopeID, key, requirement)
			}
		}
	}
	return access, roles, nil
}

func repositoryPublishAllowlist(raw string) (map[string]bool, error) {
	items := strings.FieldsFunc(raw, func(char rune) bool {
		return char == ',' || char == ';' || char == '\n' || char == '\r'
	})
	allowed := make(map[string]bool, len(items))
	for _, item := range items {
		repository, err := normalizeGitHubRepository(item)
		if err != nil {
			return nil, err
		}
		allowed[strings.ToLower(repository)] = true
	}
	return allowed, nil
}

// repositoryPublishAllowlistNames 按配置顺序返回白名单里的仓库，保留原始大小写。
// repositoryPublishAllowlist 为了比对把键统一小写了，展示给人看时得用原始写法。
func repositoryPublishAllowlistNames(raw string) []string {
	items := strings.FieldsFunc(raw, func(char rune) bool {
		return char == ',' || char == ';' || char == '\n' || char == '\r'
	})
	names := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		repository, err := normalizeGitHubRepository(item)
		if err != nil {
			continue
		}
		key := strings.ToLower(repository)
		if seen[key] {
			continue
		}
		seen[key] = true
		names = append(names, repository)
	}
	return names
}

// repositoryPublishEventRepositories 列出当前会话实际能操作的仓库。Owner 拿到整份
// 白名单；其他人只拿到自己或本群被授权、且仍在白名单里的那些。模型有了这份清单，
// 用户说「给 acme 提个 issue」时就能直接对上号，不用再反问完整的 owner/repo。
func repositoryPublishEventRepositories(event MessageEvent, owner bool, settings SettingValues) []string {
	names := repositoryPublishAllowlistNames(settings.String(repositoryPublishSettingAllowlist, ""))
	if len(names) == 0 || owner {
		return names
	}
	legacyUsers, err := repositoryPublishUserAccess(settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return nil
	}
	legacyGroups, err := repositoryPublishGroupAccess(settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return nil
	}
	managerUsers, managerGroups, draftUsers, draftGroups, err := repositoryPublishEffectiveAccess(settings, legacyUsers, legacyGroups)
	if err != nil {
		return nil
	}
	groupID := strings.TrimSpace(event.GroupID)
	granted := make([]string, 0, len(names))
	for _, repository := range names {
		key := strings.ToLower(repository)
		reachable := managerUsers[strings.TrimSpace(event.UserID)][key] ||
			repositoryPublishUserScopedAllowed(event, draftUsers, key)
		if !reachable && event.Kind == EventKindGroup {
			reachable = managerGroups[groupID][key] || draftGroups[groupID][key]
		}
		if reachable {
			granted = append(granted, repository)
		}
	}
	return granted
}

// parseSearchInput 解析并本地校验 search 参数，返回规范化后的 query/state/kind、
// 拼进 GitHub 搜索串的类型限定符，以及脱敏计数。任何一步不合法都返回非空的
// code/message——这些检查不触碰网络，Run 在读操作探测仓库可见性之前先跑一遍，
// 保证注入类输入零请求被拒。
func parseSearchInput(input map[string]any) (query, state, kind, typeQualifier string, redactions int, code, message string) {
	query, redactions = sanitizeRepositoryIssueText(configToolString(input, "query"), 500, true)
	if query == "" {
		return "", "", "", "", redactions, "invalid_input", "search 必须提供 query。"
	}
	if repositoryIssueSearchQualifierPattern.MatchString(query) || repositoryIssueSearchBooleanPattern.MatchString(query) || strings.ContainsAny(query, "\"`") {
		return "", "", "", "", redactions, "invalid_input", "query 只能包含普通关键词，不能注入仓库限定符、布尔操作或引号。"
	}
	state = strings.ToLower(strings.TrimSpace(configToolString(input, "state")))
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" && state != "all" {
		return "", "", "", "", redactions, "invalid_input", "state 必须是 open、closed 或 all。"
	}
	kind = strings.ToLower(strings.TrimSpace(configToolString(input, "kind")))
	typeQualifier = " is:issue "
	switch kind {
	case "", "issue":
		kind = "issue"
	case "pull_request", "pr", "pull":
		kind, typeQualifier = "pull_request", " is:pr "
	case "all":
		typeQualifier = " "
	default:
		return "", "", "", "", redactions, "invalid_input", "kind 必须是 issue、pull_request 或 all。"
	}
	return query, state, kind, typeQualifier, redactions, "", ""
}

func (t *dianaGitHubTool) search(ctx context.Context, repository string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "search", Repository: repository}
	query, state, kind, typeQualifier, redactions, code, message := parseSearchInput(input)
	result.Redactions = redactions
	if code != "" {
		return result.fail(code, message)
	}
	searchQuery := "repo:" + repository + typeQualifier + query
	if state != "all" {
		searchQuery += " is:" + state
	}
	values := url.Values{"q": {searchQuery}, "per_page": {"10"}}
	var payload struct {
		Items []githubRepositoryIssue `json:"items"`
	}
	if apiErr := t.doJSON(ctx, http.MethodGet, "/search/issues?"+values.Encode(), nil, &payload); apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	items := make([]repositoryIssueSummary, 0, len(payload.Items))
	for _, item := range payload.Items {
		if (kind == "issue" && item.PullRequest != nil) || (kind == "pull_request" && item.PullRequest == nil) {
			continue
		}
		if !validRepositoryIssueCanonicalURL(item.HTMLURL, repository, repositoryIssueResource(item), item.Number) {
			return result.fail("invalid_response", "GitHub 搜索返回了目标仓库之外的 Issue，结果已拒绝。")
		}
		items = append(items, repositoryIssueSummaryFromGitHub(item))
	}
	result.OK = true
	result.Outcome = "searched"
	result.Items = items
	label := map[string]string{"issue": "Issue", "pull_request": "Pull Request", "all": "Issue 或 Pull Request"}[kind]
	result.Message = fmt.Sprintf("已在 %s 中找到 %d 个匹配的 %s。", repository, len(items), label)
	return result
}

// describeResolvedDraft 说明一份已经处理过的草稿的真实归宿。
func (t *dianaGitHubTool) describeResolvedDraft(draft repositoryIssueDraft) repositoryIssueResult {
	result := repositoryIssueResult{
		Operation:  "approve",
		Repository: draft.Repository,
		Draft:      repositoryIssueDraftViewFromDraft(draft),
	}
	switch strings.TrimSpace(draft.Status) {
	case "created":
		result.OK = true
		result.Outcome = "already_applied"
		result.Idempotent = true
		result.Message = "这份草稿已经提交过了，本次没有重复写入。"
		if draft.IssueNumber > 0 {
			result.RequestedNumber = draft.IssueNumber
			result.Message = fmt.Sprintf("这份草稿已经提交过了（#%d），本次没有重复写入。", draft.IssueNumber)
			result.Issue = &repositoryIssueSummary{Number: draft.IssueNumber, URL: draft.IssueURL, Title: configToolString(draft.Input, "title")}
		}
		return result
	case "cancelled":
		return result.fail("draft_cancelled", "这份草稿已经被取消，没有提交。")
	}
	return result.fail("draft_not_found", "本群没有可审批的 Issue 草稿，或草稿已处理。")
}

// repositoryIssueDraftOperation 返回草稿要执行的写操作。
//
// 新草稿把它存在 Operation 字段上；更早的版本存在 Input["operation"] 里，再早的
// 版本压根没存（那时只有 create 会落草稿）。三种都要认，否则升级前留下的待审批草稿
// 会被当成 create 执行。
func repositoryIssueDraftOperation(draft repositoryIssueDraft) string {
	if operation := strings.TrimSpace(draft.Operation); operation != "" {
		return operation
	}
	if operation := strings.TrimSpace(configToolString(draft.Input, "operation")); operation != "" {
		return operation
	}
	return "create"
}

// createWriteDraft 把一次写操作存成待确认草稿。
//
// 以前只有 create 和 comment 会走这里，update/close/reopen 直接执行，靠比对用户措辞
// （字段名、否定词、清空词）确认「用户真的要求了这件事」。措辞判断已经移除，而替代
// 不能是「什么都不查」——那就只剩模型自报。改为所有写操作先落草稿，由用户原样打出
// 确认码之后再执行：用户看到的是将要写入的确切内容，比猜措辞更强也更好解释。
func (t *dianaGitHubTool) createWriteDraft(ctx context.Context, repository, operation string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: operation, Repository: repository}
	draftScope := strings.TrimSpace(t.event.GroupID)
	if t.event.Kind != EventKindGroup {
		if strings.TrimSpace(t.event.UserID) == "" {
			return result.fail("permission_denied", "Issue 草稿需要明确的私聊对象。")
		}
		draftScope = "private:" + strings.TrimSpace(t.event.UserID)
	}
	title, redactions := sanitizeRepositoryIssueText(configToolString(input, "title"), repositoryIssueTitleLimit, true)
	body, bodyRedactions := sanitizeRepositoryIssueText(configToolString(input, "body"), repositoryIssueBodyLimit, false)
	result.Redactions = redactions + bodyRedactions
	var reviewComments []repositoryPullRequestReviewComment
	if operation == "comment" || operation == "review" {
		if body == "" {
			if operation == "review" {
				return result.fail("invalid_input", "review 草稿必须提供非空 body（总体意见）。")
			}
			return result.fail("invalid_input", "评论草稿必须提供非空 body。")
		}
		result.RequestedNumber = repositoryIssueNumber(input)
		if operation == "review" {
			if len(repositoryIssueBatchTargets(input)) > 0 {
				return result.fail("invalid_input", "review 一次只能针对一个 PR，用 number。")
			}
			comments, commentRedactions, code, message := repositoryPullRequestReviewComments(input)
			if code != "" {
				return result.fail(code, message)
			}
			result.Redactions += commentRedactions
			reviewComments = comments
		}
	} else if operation == "create" && title == "" {
		return result.fail("invalid_input", "生成 Issue 草稿必须提供标题。")
	}
	// 同标题的草稿不重复建。上一轮批准提交的结果还没进入这一轮的上下文时，模型会
	// 把同一个 Issue 再起一份草稿：待审批的直接把原草稿和确认码再给一次，刚提交过
	// 的直接报编号——用户明确要再建一份时传 allow_duplicate。
	// 带了 operation_id 的调用方自己在管幂等，交给指纹那条路。
	if operation == "create" && !boolInput(input, "allow_duplicate") && strings.TrimSpace(configToolString(input, "operation_id")) == "" {
		if existing, kind := t.findSameTitleDraft(ctx, draftScope, repository, title); kind == "pending" {
			result.OK = true
			result.Outcome = "draft_pending"
			result.RequiresApproval = true
			result.Draft = repositoryIssueDraftViewFromDraft(existing)
			result.Message = "同标题的草稿已经在等待审批，没有重复创建。完整展示草稿，等有权限的用户在后续消息同意后再 approve。"
			return result
		} else if kind == "created" {
			result.OK = true
			result.Outcome = "already_created"
			result.Idempotent = true
			result.RequestedNumber = existing.IssueNumber
			result.Issue = &repositoryIssueSummary{Number: existing.IssueNumber, URL: existing.IssueURL, Title: configToolString(existing.Input, "title")}
			result.Draft = repositoryIssueDraftViewFromDraft(existing)
			result.Message = fmt.Sprintf(
				"同标题的 Issue 刚刚已经提交成功（#%d %s），这次没有再建草稿，也不需要确认码。"+
					"直接把这个编号和链接告诉用户；只有用户明确要再建一份时才带 allow_duplicate=true 重试。",
				existing.IssueNumber, existing.IssueURL)
			return result
		}
	}
	numbers, code, message := repositoryIssueNumbers(input)
	if code != "" {
		return result.fail(code, message)
	}
	if operation != "create" && operation != "star" && len(numbers) == 0 {
		return result.fail("invalid_input", "改动已有 Issue 必须提供 issue 编号（number 或 numbers）。")
	}
	if (operation == "create" || operation == "star") && len(numbers) > 0 {
		return result.fail("invalid_input", "create 和 star 不接受 number/numbers。")
	}
	result.RequestedNumbers = repositoryIssueBatchTargets(input)
	appendBody, appendRedactions := sanitizeRepositoryIssueText(configToolString(input, "append_body"), repositoryIssueBodyLimit, false)
	result.Redactions += appendRedactions
	if operation == "update" && !repositoryIssueUpdateHasChanges(input, title, body, appendBody) {
		// 空 update 以前要等到审批那一步才被拒，用户先确认了一个什么都不改的草稿。
		return result.fail("invalid_input", "update 至少要提供 title、body、append_body、labels、assignees 或 milestone 中的一项。")
	}
	labels, _, code, message := repositoryIssueStringList(input, "labels", 20)
	if code != "" {
		return result.fail(code, message)
	}
	// 只把调用方真正传了的字段写进草稿。无条件塞 title/body 会让 update 把没提到的
	// 字段当成「要求清空」，把一次改标题变成连正文一起抹掉。
	draftInput := map[string]any{"user_confirmed_write": true}
	if _, present := input["title"]; present || operation == "create" {
		draftInput["title"] = title
	}
	if _, present := input["body"]; present {
		draftInput["body"] = body
	}
	if appendBody != "" {
		draftInput["append_body"] = appendBody
	}
	if len(reviewComments) > 0 {
		draftInput["comments"] = repositoryPullRequestReviewCommentsPayload(reviewComments)
	}
	// 单个目标仍然写 number，老草稿和执行路径都认它；多个目标才写 numbers。
	if len(numbers) == 1 {
		draftInput["number"] = numbers[0]
	} else if len(numbers) > 1 {
		draftInput["numbers"] = numbers
	}
	// 幂等键、去重放行和确认令牌都属于本次写操作的一部分，必须跟着草稿走，否则
	// 确认之后执行的是一个丢了这些参数的请求。
	for _, key := range []string{"operation_id", "allow_duplicate", "confirmation_token"} {
		if value, present := input[key]; present {
			draftInput[key] = value
		}
	}
	// 记下提出这次写操作的那条用户消息。确认阶段的消息里只有确认码，而重复候选校验
	// 要看的是「提出者有没有点名候选编号」，那件事发生在提出的时候。
	if requestText := repositoryIssueCurrentRequestText(t.event); requestText != "" {
		draftInput["request_text"] = requestText
	}
	if state := strings.TrimSpace(configToolString(input, "state")); state != "" {
		draftInput["state"] = state
	}
	if len(labels) > 0 {
		draftInput["labels"] = labels
	}
	if assignees, present, code, message := repositoryIssueStringList(input, "assignees", 10); code != "" {
		return result.fail(code, message)
	} else if present {
		draftInput["assignees"] = assignees
	}
	if milestone, present, code, message := repositoryIssueMilestone(input, false); code != "" {
		return result.fail(code, message)
	} else if present {
		draftInput["milestone"] = milestone
	}
	if operation == "star" {
		// Star 不携带 Issue 字段，确认卡片明确展示目标与账号来源。
		draftInput = map[string]any{"title": "为 " + repository + " 点 Star（使用该仓库当前配置的 GitHub 账号）"}
	}
	draftInput["request_text"] = repositoryIssueCurrentRequestText(t.event)
	draft, err := t.plugin.saveDraft(ctx, repositoryIssueDraft{
		RequestMessageID: t.event.MessageID,
		Platform:         t.event.Platform, ProfileID: t.event.ProfileID,
		GroupID: draftScope, Repository: repository, Operation: operation,
		RequesterID: strings.TrimSpace(t.event.UserID), RequesterName: strings.TrimSpace(t.event.SenderName), Input: draftInput,
	})
	if err != nil {
		return result.fail("draft_store_failed", "Issue 草稿保存失败。")
	}
	// 主人在聊天里要点的 Star 直接点，草稿只留作记录：只动主人自己的账号，点错了
	// 取消就行。Issue/PR 写入是公开的，转发文字和假设问句又容易被误当成指令，仍等
	// 后续消息同意；后台任务的原文可能带着旧指令，也不直接执行。
	if operation == "star" && t.runtime.relationshipPolicy(ctx, t.event).Owner && !backgroundRunContext(ctx) {
		return t.executeDraft(ctx, draft, input, operation)
	}
	result.OK = true
	result.Outcome = "draft_pending"
	result.Message = "草稿已生成，尚未写入 GitHub。完整展示将要写入的内容，等有权限的用户在后续消息同意后再调用 approve（带上 draft_id），不要让用户回复草稿 ID 或固定句式。"
	result.RequiresApproval = true
	result.Draft = repositoryIssueDraftViewFromDraft(draft)
	return result
}

func (t *dianaGitHubTool) approveDraft(ctx context.Context, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "approve", Message: "Issue 草稿未提交。"}
	// 后台任务的原文可能带着旧指令，不能当成本轮用户的新确认。
	if backgroundRunContext(ctx) {
		return result.fail("explicit_approval_required", "后台任务不能确认 GitHub 写入，请主人或授权用户在聊天中确认。")
	}
	scope := t.draftScope()
	if strings.TrimSpace(configToolString(input, "draft_id")) == "" {
		// 不指定草稿时只在没有歧义的情况下替用户挑：多份待审批时由模型按用户说的是哪份
		// 传 draft_id，而不是让用户去抄 ID。
		if pending, err := t.plugin.listDrafts(ctx, scope, "pending"); err == nil && len(dropExpiredDrafts(pending)) > 1 {
			return result.fail("draft_id_required", "有多份待审批草稿：按用户指的那份（或逐份）带 draft_id 调用 approve，不要让用户回复草稿 ID。")
		}
	}
	draft, ok, err := t.plugin.findDraft(ctx, scope, configToolString(input, "draft_id"))
	if err != nil {
		return result.fail("draft_store_failed", "读取 Issue 草稿失败。")
	}
	if !ok {
		// 并发审批时草稿可能已经被前一条消息消费掉。这时必须照实说明它已经
		// 执行过，而不是含糊地报「找不到」——后者会让用户以为写入失败，可
		// GitHub 上其实已经建好了。
		if resolved, found, findErr := t.plugin.findResolvedDraft(ctx, scope, configToolString(input, "draft_id")); findErr == nil && found {
			if resolved.Expired(time.Now()) {
				return result.fail("draft_expired", "这份草稿已经超过 7 天有效期，确认码失效了。让主人在 WebUI 里还原（会换一个新码）或者直接提交，也可以重新提一份。")
			}
			return t.describeResolvedDraft(resolved)
		}
		return result.fail("draft_not_found", "本群没有可审批的 Issue 草稿，或草稿已处理。")
	}
	result.Repository = draft.Repository
	if repositoryIssueDraftOperation(draft) == "star" {
		if code, message := t.validateStarAccess(ctx); code != "" {
			return result.fail(code, message)
		}
	}
	owner := t.runtime.relationshipPolicy(ctx, t.event).Owner
	// 仓库改过名时，设置里可能还是旧名，也可能已经换成新名而草稿记的是旧名：两个
	// 名字指同一个仓库，哪个过了授权都算。
	names := repositoryRenameCandidates{tool: t, original: draft.Repository}
	if code, message := names.check(ctx, func(repository string) (string, string) {
		userAllowed, code, message := repositoryPublishEventCanApprove(t.event, repository, owner, t.settings, t.groupRoleResolver(ctx))
		if !userAllowed && code == "" {
			code, message = "permission_denied", "当前用户没有该仓库的审批权限。"
		}
		return code, message
	}); code != "" {
		return result.fail(code, message)
	}
	// 审批人身份上面已经核过；这里只要求确认来自草稿之后的另一条消息，不再要求抄写
	// 固定句式或草稿 ID。
	if !t.confirmsDraft(draft) {
		return result.fail("explicit_approval_required", "这份草稿刚在本条消息里生成，等有权限的人在后续消息里同意后再 approve。")
	}
	if code, message := names.check(ctx, func(repository string) (string, string) {
		return t.validateWriteAccess(repository, owner)
	}); code != "" {
		return result.fail(code, message)
	}
	return t.executeDraft(ctx, draft, input, "approve")
}

// confirmsDraft 要求批准来自同一机器人、同一平台上创建草稿之后的另一条消息，
// 免得模型在提出草稿的那一轮顺手把它批掉。
func (t *dianaGitHubTool) confirmsDraft(draft repositoryIssueDraft) bool {
	text := strings.TrimSpace(repositoryIssueCurrentRequestText(t.event))
	if repositoryIssueRequestConfirms(text, draft) {
		return true // 兼容已经发出的旧确认码。
	}
	if draft.ProfileID != t.event.ProfileID || draft.Platform != t.event.Platform {
		return false
	}
	if draft.RequestMessageID != "" && draft.RequestMessageID == t.event.MessageID {
		return false
	}
	original := strings.TrimSpace(configToolString(draft.Input, "request_text"))
	return original != "" && text != original
}

// executeDraft 执行草稿记录的写操作并把草稿标记为已用掉。
// 群里的确认码审批和 WebUI 的直接发布都走这里，免得两条链路各写一份。
func (t *dianaGitHubTool) executeDraft(ctx context.Context, draft repositoryIssueDraft, input map[string]any, operationName string) repositoryIssueResult {
	result := repositoryIssueResult{Operation: operationName, Repository: draft.Repository}
	writeInput := make(map[string]any, len(draft.Input)+2)
	for key, value := range draft.Input {
		writeInput[key] = value
	}
	for _, key := range []string{"allow_duplicate", "confirmation_token"} {
		if value, ok := input[key]; ok {
			writeInput[key] = value
		}
	}
	// 执行草稿记录的那个操作，而不是一律当成 create：草稿现在也承载 update、comment
	// 和开关状态。旧草稿没有 operation 字段，按 create 处理保持兼容。
	operation := repositoryIssueDraftOperation(draft)
	if operation != "create" && operation != "update" && operation != "comment" && operation != "review" && operation != "close" && operation != "reopen" && operation != "star" {
		return result.fail("invalid_operation", "草稿记录的操作无法执行。")
	}
	if operation == "star" {
		if code, message := t.validateStarAccess(ctx); code != "" {
			return result.fail(code, message)
		}
	}
	// 草稿确认过之后仓库在 GitHub 上改了名：旧名的 REST 请求会被 301，GraphQL 返回的
	// 链接又全是新名，按旧名写一定失败。GitHub 认定是同一个仓库，确认的也是这份内容，
	// 所以直接换成新名写入，并在回复里说明。
	repository := draft.Repository
	renamedFrom := ""
	if current := t.currentRepositoryName(ctx, repository); current != "" && !strings.EqualFold(current, repository) {
		renamedFrom, repository = repository, current
		draft.Repository = current
		result.Repository = current
	}
	run := func(repository string) repositoryIssueResult {
		if targets := repositoryIssueBatchTargets(writeInput); len(targets) > 1 {
			return t.executeBatch(ctx, repository, operation, writeInput, targets)
		}
		return t.executeWrite(ctx, repository, operation, writeInput)
	}
	executed := run(repository)
	// 上面的预查靠 GraphQL，没有 Token 或查询失败时认不出改名，旧名请求就会被 301/307
	// 挡回来。重定向说明 GitHub 根本没执行这次请求，这时再用 REST 问出新名字换名重试
	// 一次不会写重。只认 redirect_refused：invalid_response 可能是写进去了但回包不对。
	if renamedFrom == "" && !executed.OK && len(executed.Items) == 0 && executed.FailureCode == "redirect_refused" {
		if current := t.restRepositoryName(ctx, repository); current != "" && !strings.EqualFold(current, repository) {
			t.noteRename(repository, current)
			renamedFrom, repository = repository, current
			draft.Repository = current
			result.Repository = current
			executed = run(repository)
		}
	}
	if renamedFrom != "" {
		executed.Message = fmt.Sprintf("仓库 %s 已改名为 %s，已按新名执行。", renamedFrom, repository) + executed.Message
	}
	executed.Operation = operationName
	executed.Draft = repositoryIssueDraftViewFromDraft(draft)
	// 批量里只要有一条写上了，草稿就算用掉：再批一次会把成功的那些重做一遍
	// （update 不幂等）。没写上的编号在 Failures 里逐条列出，用户另起一份草稿。
	if executed.OK || len(executed.Items) > 0 {
		draft.Status = "created"
		draft.ResolvedBy = strings.TrimSpace(t.event.UserID)
		if executed.Issue != nil {
			draft.IssueNumber = executed.Issue.Number
			draft.IssueURL = executed.Issue.URL
		}
		if err := t.plugin.updateDraft(ctx, draft); err != nil {
			executed.Message += " 写操作已执行，但草稿状态保存失败。"
		}
	}
	return executed
}

// executeWrite 对单个目标执行草稿记录的写操作。
func (t *dianaGitHubTool) executeWrite(ctx context.Context, repository, operation string, input map[string]any) repositoryIssueResult {
	switch operation {
	case "star":
		return t.star(ctx, repository)
	case "create":
		return t.create(ctx, repository, input)
	case "update":
		return t.update(ctx, repository, input)
	case "comment":
		return t.comment(ctx, repository, input)
	case "review":
		return t.review(ctx, repository, input)
	default:
		return t.setState(ctx, repository, input, operation)
	}
}

// executeBatch 把同一份改动逐个写到 targets 上。一条失败不拦后面的：用户要的是
// 「这几个都改掉」，中途停下只会留下一半改了一半没改、还得自己数哪些成了。
func (t *dianaGitHubTool) executeBatch(ctx context.Context, repository, operation string, input map[string]any, targets []int) repositoryIssueResult {
	result := repositoryIssueResult{Operation: operation, Repository: repository, RequestedNumbers: targets}
	for _, number := range targets {
		single := make(map[string]any, len(input))
		for key, value := range input {
			if key == "numbers" {
				continue
			}
			single[key] = value
		}
		single["number"] = number
		one := t.executeWrite(ctx, repository, operation, single)
		result.Redactions += one.Redactions
		if !one.OK {
			result.Failures = append(result.Failures, repositoryIssueBatchFailure{Number: number, FailureCode: one.FailureCode, Message: one.Message})
			continue
		}
		if one.Issue != nil {
			result.Items = append(result.Items, *one.Issue)
		}
	}
	succeeded := len(targets) - len(result.Failures)
	switch {
	case succeeded == len(targets):
		result.OK = true
		result.Outcome = repositoryIssueBatchOutcome(operation)
		result.Message = fmt.Sprintf("GitHub 已对 %d 个 Issue 完成 %s。", succeeded, operation)
	case succeeded == 0:
		result.Outcome = "failed"
		result.FailureCode = result.Failures[0].FailureCode
		result.Message = fmt.Sprintf("%d 个 Issue 全部未能完成 %s，见 failures。", len(targets), operation)
	default:
		result.Outcome = "partial"
		result.FailureCode = "partial_failure"
		result.Message = fmt.Sprintf("%d 个 Issue 完成了 %s，%d 个失败，见 failures；失败的编号需要另起草稿重试。", succeeded, operation, len(result.Failures))
	}
	return result
}

func repositoryIssueBatchOutcome(operation string) string {
	switch operation {
	case "update":
		return "updated"
	case "comment":
		return "commented"
	case "close":
		return "closed"
	case "reopen":
		return "reopened"
	}
	return operation
}

const repositoryIssueBatchLimit = 20

// repositoryIssueNumbers 汇总 number 与 numbers：去重、保序、全部必须是正整数。
func repositoryIssueNumbers(input map[string]any) ([]int, string, string) {
	seen := map[int]bool{}
	var out []int
	add := func(number int) {
		if !seen[number] {
			seen[number] = true
			out = append(out, number)
		}
	}
	if _, present := input["number"]; present {
		number := repositoryIssueNumber(input)
		if number <= 0 {
			return nil, "invalid_input", "number 必须是正整数。"
		}
		add(number)
	}
	if raw, present := input["numbers"]; present && raw != nil {
		var items []any
		switch typed := raw.(type) {
		case []any:
			items = typed
		case []int:
			for _, item := range typed {
				items = append(items, item)
			}
		default:
			return nil, "invalid_input", "numbers 必须是 Issue 编号数组。"
		}
		for _, item := range items {
			value, ok := numberValue(item)
			if !ok || value <= 0 || value != float64(int(value)) {
				return nil, "invalid_input", "numbers 里每一项都必须是正整数。"
			}
			add(int(value))
		}
	}
	if len(out) > repositoryIssueBatchLimit {
		return nil, "invalid_input", "一次最多改 " + itoa(repositoryIssueBatchLimit) + " 个 Issue。"
	}
	return out, "", ""
}

// repositoryIssueBatchTargets 只在确实是批量（两个及以上）时返回编号列表。
func repositoryIssueBatchTargets(input map[string]any) []int {
	numbers, code, _ := repositoryIssueNumbers(input)
	if code != "" || len(numbers) < 2 {
		return nil
	}
	return numbers
}

func (t *dianaGitHubTool) listDrafts(ctx context.Context, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "list_drafts", Message: "没有找到 Issue 草稿。"}
	if t.event.Kind != EventKindGroup && strings.TrimSpace(t.event.UserID) == "" {
		return result.fail("permission_denied", "只能在有明确对象的会话中列出 Issue 草稿。")
	}
	scope := strings.TrimSpace(t.event.GroupID)
	if t.event.Kind != EventKindGroup {
		scope = "private:" + strings.TrimSpace(t.event.UserID)
	}
	groups, err := repositoryPublishGroupAccess(t.settings.String(repositoryPublishSettingGroupAccess, ""))
	managerUsers, managerGroups, draftUsers, draftGroups, effectiveErr := repositoryPublishEffectiveAccess(t.settings, func() map[string]map[string]bool {
		v, _ := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
		return v
	}(), groups)
	// 按用户授权的人在群里同样有权限：create 和 approve 都只看 managerUsers/draftUsers，
	// 不限会话类型。这里以前在群聊里只查群维度配置，于是「群友甲是管理员、但整个群
	// 没放开」时他能建能批，却列不出草稿。
	userID := strings.TrimSpace(t.event.UserID)
	groupID := strings.TrimSpace(t.event.GroupID)
	reachable := len(draftUsers[userID]) > 0 || len(managerUsers[userID]) > 0
	if !reachable && t.event.Kind == EventKindGroup {
		reachable = len(draftGroups[groupID]) > 0 || len(managerGroups[groupID]) > 0
	}
	// 主人建得了也批得了，列表没理由把他拦在外面：这里以前只看名单，主人没把自己
	// 写进名单就列不出草稿，而 create/approve 都是认主人的。
	if !reachable && t.runtime.relationshipPolicy(ctx, t.event).Owner {
		reachable = true
	}
	if err != nil || effectiveErr != nil || !reachable {
		return result.fail("permission_denied", "当前会话没有任何已授权的 Issue 草稿仓库。")
	}
	status := strings.ToLower(strings.TrimSpace(configToolString(input, "status")))
	if status == "" {
		status = "recent"
	}
	if status != "recent" && status != "pending" && status != "created" && status != "cancelled" && status != "all" {
		return result.fail("invalid_input", "status 必须是 recent、pending、created、cancelled 或 all。")
	}
	queryStatus := status
	if status == "recent" {
		queryStatus = "all"
	}
	drafts, err := t.plugin.listDrafts(ctx, scope, queryStatus)
	if err != nil {
		return result.fail("draft_store_failed", "读取 Issue 草稿列表失败。")
	}
	drafts = dropExpiredDrafts(drafts)
	// 默认列表以前只有待审批的：一份草稿刚被批准提交，下一轮模型再 list 就看不到
	// 它了，于是把「已经提交」读成「草稿丢了」，接着重新建一份、再要一次确认码。
	// 今晚 #67 和 #70 都是这么重复出来的——上一轮的回复还没进入下一轮的上下文，
	// 模型手里只有这份列表。所以默认把最近处理完的草稿也列出来，带着状态和编号。
	resolved := 0
	if status == "recent" {
		kept := make([]repositoryIssueDraft, 0, len(drafts))
		cutoff := time.Now().Add(-repositoryIssueRecentDraftWindow)
		for _, draft := range drafts {
			if draft.Status == "pending" {
				kept = append(kept, draft)
				continue
			}
			if resolved >= repositoryIssueRecentResolvedLimit || draft.UpdatedAt.Before(cutoff) {
				continue
			}
			resolved++
			kept = append(kept, draft)
		}
		drafts = kept
	}
	result.OK = true
	result.Outcome = "listed"
	result.Message = fmt.Sprintf("共找到 %d 条 Issue 草稿。逐条完整展示标题和内容；有权限的人在后续消息同意后，按其所指带 draft_id 调用 approve，不要让用户回复草稿 ID。同意前不要调用 approve。", len(drafts))
	if resolved > 0 {
		result.Message += fmt.Sprintf(" 其中 %d 条是最近已处理的：status=created 的已经写进 GitHub（issue_number/issue_url 就是结果），"+
			"status=cancelled 的已被用户取消；这两种都不要再为同一件事重新建草稿或要确认码。", resolved)
	}
	result.Drafts = make([]repositoryIssueDraftView, 0, len(drafts))
	for _, draft := range drafts {
		result.Drafts = append(result.Drafts, *repositoryIssueDraftViewFromDraft(draft))
	}
	return result
}

// RepositoryIssueDraftPurgeCutoff 返回「创建时间早于它就该删掉」的时刻。
// 草稿记的是创建时间，有效期和保留期都是固定长度，直接往前推即可。
func RepositoryIssueDraftPurgeCutoff(now time.Time) time.Time {
	return now.Add(-(repositoryIssueDraftTTL + repositoryIssueDraftPurgeAfter))
}

// dropExpiredDrafts 去掉超过有效期的待审批草稿。它们的确认码已经永久失效，
// 在 WebUI 里还能查到，直到保留期满被删掉。
func dropExpiredDrafts(drafts []repositoryIssueDraft) []repositoryIssueDraft {
	now := time.Now()
	kept := make([]repositoryIssueDraft, 0, len(drafts))
	for _, draft := range drafts {
		if draft.Expired(now) {
			continue
		}
		kept = append(kept, draft)
	}
	return kept
}

const (
	// repositoryIssueRecentDraftWindow 是默认草稿列表里保留已处理草稿的时长。
	repositoryIssueRecentDraftWindow   = 12 * time.Hour
	repositoryIssueRecentResolvedLimit = 10
)

// repositoryIssueDraftTitleKey 把标题归一成比对键：大小写、首尾和连续空白都不算差异。
func repositoryIssueDraftTitleKey(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), " "))
}

// findSameTitleDraft 在当前会话范围里找同仓库、同标题的草稿：待审批的直接复用，
// 最近刚提交成功的当成「已经建好」。返回的第二个值说明找到的是哪一种。
func (t *dianaGitHubTool) findSameTitleDraft(ctx context.Context, scope, repository, title string) (repositoryIssueDraft, string) {
	key := repositoryIssueDraftTitleKey(title)
	if key == "" {
		return repositoryIssueDraft{}, ""
	}
	drafts, err := t.plugin.listDrafts(ctx, scope, "all")
	if err != nil {
		return repositoryIssueDraft{}, ""
	}
	cutoff := time.Now().Add(-repositoryIssueRecentDraftWindow)
	var created repositoryIssueDraft
	for _, draft := range drafts {
		if !strings.EqualFold(draft.Repository, repository) || repositoryIssueDraftOperation(draft) != "create" {
			continue
		}
		if repositoryIssueDraftTitleKey(configToolString(draft.Input, "title")) != key {
			continue
		}
		switch draft.Status {
		case "pending":
			if draft.Expired(time.Now()) {
				continue
			}
			return draft, "pending"
		case "created":
			if created.ID == "" && draft.IssueNumber > 0 && !draft.UpdatedAt.Before(cutoff) {
				created = draft
			}
		}
	}
	if created.ID != "" {
		return created, "created"
	}
	return repositoryIssueDraft{}, ""
}

func (t *dianaGitHubTool) cancelDraft(ctx context.Context, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "cancel_draft", Message: "Issue 草稿未取消。"}
	scope := strings.TrimSpace(t.event.GroupID)
	if t.event.Kind != EventKindGroup {
		scope = "private:" + strings.TrimSpace(t.event.UserID)
	}
	draft, ok, err := t.plugin.findDraft(ctx, scope, configToolString(input, "draft_id"))
	if err != nil {
		return result.fail("draft_store_failed", "读取 Issue 草稿失败。")
	}
	if !ok {
		if resolved, found, findErr := t.plugin.findResolvedDraft(ctx, scope, configToolString(input, "draft_id")); findErr == nil && found && resolved.Expired(time.Now()) {
			return result.fail("draft_expired", "这份草稿已经超过 7 天有效期，不用再取消了。")
		}
		return result.fail("draft_not_found", "本群没有可取消的待审批草稿。")
	}
	result.Repository = draft.Repository
	owner := t.runtime.relationshipPolicy(ctx, t.event).Owner
	userAllowed, code, message := repositoryPublishEventCanApprove(t.event, draft.Repository, owner, t.settings, t.groupRoleResolver(ctx))
	if !userAllowed {
		if code != "permission_denied" && code != "" {
			return result.fail(code, message)
		}
		return result.fail("permission_denied", "当前用户没有该仓库的草稿管理权限。")
	}
	// 取消草稿只会让写操作不发生，判错的代价是「本该写的没写」，用户重说一次即可。
	// 这里原本扫「取消/拒绝/作废」确认意图，属于关键词判断；权限已在上面校验过，
	// 安全方向的动作不需要再猜措辞。
	draft.Status = "cancelled"
	draft.ResolvedBy = strings.TrimSpace(t.event.UserID)
	if err := t.plugin.updateDraft(ctx, draft); err != nil {
		return result.fail("draft_store_failed", "取消草稿时保存状态失败。")
	}
	result.OK = true
	result.Outcome = "cancelled"
	result.Message = "Issue 草稿已取消，不会写入 GitHub。"
	result.Draft = repositoryIssueDraftViewFromDraft(draft)
	return result
}

// repositoryIssueConfirmationCode 取草稿 ID 的前缀作为确认码。
//
// 确认要用一个运行时自己生成、用户必须原样打出来的记号，而不是去猜「同意/批准」
// 这类措辞——那是拿关键词判断意图。前缀足够短到能手打，又不可能在正常聊天里撞上。
func repositoryIssueConfirmationCode(draftID string) string {
	draftID = strings.TrimSpace(draftID)
	if len(draftID) <= repositoryIssueConfirmationCodeLength {
		return draftID
	}
	return draftID[:repositoryIssueConfirmationCodeLength]
}

// draftConfirmationCode 返回草稿当前的确认码。
func draftConfirmationCode(draft repositoryIssueDraft) string {
	if code := strings.TrimSpace(draft.ConfirmationCode); code != "" {
		return code
	}
	return repositoryIssueConfirmationCode(draft.ID)
}

// repositoryIssueRequestConfirms 判断用户本人这条消息里是否原样写出了确认码。
// 只看用户自己的话：引用和转发内容已由 repositoryIssueStripUntrustedContext 去掉，
// 免得别人贴一段带确认码的记录就能替他确认。
func repositoryIssueRequestConfirms(text string, draft repositoryIssueDraft) bool {
	code := draftConfirmationCode(draft)
	if code == "" {
		return false
	}
	pattern := regexp.MustCompile(`(?i)(?:^|[^a-z0-9])` + regexp.QuoteMeta(code) + `(?:[^a-z0-9]|$)`)
	return pattern.MatchString(text)
}

// writeRequestText 返回提出这次写操作的用户消息。走草稿时它记在草稿里，因为确认阶段
// 的消息只有确认码；直接调用时就是当前消息。
func (t *dianaGitHubTool) writeRequestText(input map[string]any) string {
	if recorded := strings.TrimSpace(configToolString(input, "request_text")); recorded != "" {
		return recorded
	}
	return repositoryIssueCurrentRequestText(t.event)
}

func repositoryIssueDraftViewFromDraft(draft repositoryIssueDraft) *repositoryIssueDraftView {
	labels, _, _, _ := repositoryIssueStringList(draft.Input, "labels", 20)
	assignees, _, _, _ := repositoryIssueStringList(draft.Input, "assignees", 10)
	operation := strings.TrimSpace(draft.Operation)
	if operation == "" {
		operation = "create"
	}
	return &repositoryIssueDraftView{
		ID: draft.ID, GroupID: draft.GroupID, Repository: draft.Repository, Operation: operation,
		IssueTarget:  repositoryIssueNumber(draft.Input),
		IssueTargets: repositoryIssueBatchTargets(draft.Input),
		Title:        configToolString(draft.Input, "title"),
		Body:         configToolString(draft.Input, "body"), Labels: labels,
		AppendBody:     configToolString(draft.Input, "append_body"),
		ReviewComments: repositoryPullRequestReviewCommentsForView(draft.Input),
		Assignees:      assignees,
		Milestone:      draft.Input["milestone"],
		State:          configToolString(draft.Input, "state"),
		RequesterID:    draft.RequesterID, RequesterName: draft.RequesterName, Status: draft.Status, CreatedAt: draft.CreatedAt,
		// 只有待审批的草稿需要确认码：已提交和已取消的草稿再报一个码，只会让人以为
		// 还能确认。
		ConfirmationCode: confirmationCodeForPendingDraft(draft),
		IssueNumber:      draft.IssueNumber, IssueURL: draft.IssueURL,
	}
}

func confirmationCodeForPendingDraft(draft repositoryIssueDraft) string {
	if strings.TrimSpace(draft.Status) != "pending" {
		return ""
	}
	return draftConfirmationCode(draft)
}

func (t *dianaGitHubTool) create(ctx context.Context, repository string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "create", Repository: repository}
	title, titleRedactions := sanitizeRepositoryIssueText(configToolString(input, "title"), repositoryIssueTitleLimit, true)
	body, bodyRedactions := sanitizeRepositoryIssueText(configToolString(input, "body"), repositoryIssueBodyLimit, false)
	result.Redactions = titleRedactions + bodyRedactions
	if title == "" {
		return result.fail("invalid_input", "create 必须提供非空 title。")
	}
	labels, _, code, message := repositoryIssueStringList(input, "labels", 20)
	if code != "" {
		return result.fail(code, message)
	}
	assignees, _, code, message := repositoryIssueStringList(input, "assignees", 10)
	if code != "" {
		return result.fail(code, message)
	}
	sort.Strings(labels)
	sort.Strings(assignees)
	milestone, milestoneSet, code, message := repositoryIssueMilestone(input, false)
	if code != "" {
		return result.fail(code, message)
	}
	operationID := strings.TrimSpace(configToolString(input, "operation_id"))
	fingerprint, payloadHash, code, message := repositoryIssueFingerprint(repository, "create", operationID, map[string]any{
		"title": title, "body": body, "labels": labels, "assignees": assignees, "milestone": milestone,
	})
	if code != "" {
		return result.fail(code, message)
	}
	result.Fingerprint = fingerprint
	marker := repositoryIssueOperationMarkerWithPayload("create", fingerprint, payloadHash)
	legacyMarker := repositoryIssueOperationMarker("create", fingerprint)
	markerPrefix := repositoryIssueOperationMarkerPrefix("create", fingerprint)
	operationKey := strings.ToLower(repository) + ":create:" + fingerprint
	unlock := t.plugin.operationLock(operationKey)
	defer unlock()

	// 防重复只需要看本凭据的账号自己发过的 issue：标记只会出现在它们里面。以前把整个
	// 仓库的 issue 翻一遍，microsoft/vscode 这种几十万条的仓库永远翻不完，创建一直卡在
	// idempotency_scan_incomplete。
	own, apiErr, scannedAll := t.listOwnIssues(ctx, repository)
	if apiErr != nil {
		if apiErr.Code == "repository_renamed" {
			return result.fail(apiErr.Code, repositoryIssueRenamedMessage(repository, apiErr.RenamedTo))
		}
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	if existing, ok := repositoryIssueWithAnyMarker(own, marker, legacyMarker); ok {
		t.plugin.clearOperationUncertain(operationKey)
		result.OK = true
		result.Outcome = "reused"
		result.Message = "该创建操作已经由 GitHub 确认，已返回原 Issue。"
		result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(existing))
		result.Idempotent = true
		return result
	}
	if operationID != "" {
		if _, ok := repositoryIssueWithMarkerPrefix(own, markerPrefix); ok {
			return result.fail("operation_id_conflict", "operation_id 已用于不同的创建内容；请更新原 Issue 或使用新的 operation_id。")
		}
	}
	if t.plugin.operationUncertain(operationKey) {
		return result.fail("pending_reconciliation", "此前写入结果仍不确定；为避免重复创建，本操作只允许继续对账，请稍后再试或使用新的 operation_id。")
	}
	// 相似 issue 只是提醒：仓库太大翻不完时，用最近更新的那一批比对，不拦创建。
	issues := own
	if !scannedAll {
		issues, apiErr = t.listRecentIssues(ctx, repository)
		if apiErr != nil && apiErr.Code != "idempotency_scan_incomplete" {
			return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
		}
	}
	candidates := similarRepositoryIssues(issues, title, labels, time.Now(), 5)
	if len(candidates) > 0 {
		confirmation := strings.TrimSpace(configToolString(input, "confirmation_token"))
		confirmed := boolInput(input, "allow_duplicate") &&
			repositoryIssueRequestMentionsCandidate(t.writeRequestText(input), candidates) &&
			t.verifyDuplicateConfirmation(confirmation, repository, fingerprint, candidates)
		if !confirmed {
			result.OK = false
			result.Outcome = "duplicate_candidate"
			result.FailureCode = "duplicate_candidate"
			result.Message = "发现标题或标签相似的现有 Issue；请先向用户展示候选。用户必须在新消息中点名候选编号并明确坚持另行新建。"
			result.Items = candidates
			result.RequiresConfirmation = true
			result.ConfirmationToken = t.newDuplicateConfirmation(repository, fingerprint, candidates)
			return result
		}
	}

	payload := map[string]any{
		"title": title,
		"body":  appendRepositoryIssueMarker(body, marker),
	}
	if len(labels) > 0 {
		payload["labels"] = labels
	}
	if len(assignees) > 0 {
		payload["assignees"] = assignees
	}
	if milestoneSet {
		payload["milestone"] = milestone
	}
	var created githubRepositoryIssue
	apiErr = t.doJSON(ctx, http.MethodPost, "/repos/"+repository+"/issues", payload, &created)
	if apiErr == nil {
		result.OK = true
		result.Outcome = "created"
		result.Message = "GitHub 已创建 Issue。"
		result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(created))
		return result
	}
	if apiErr.Uncertain {
		t.plugin.markOperationUncertain(operationKey)
		if existing, ok := t.reconcileIssueMarker(repository, marker); ok {
			t.plugin.clearOperationUncertain(operationKey)
			result.OK = true
			result.Outcome = "reconciled"
			result.Message = "创建确认一度不确定，已通过远端操作标记对账到唯一 Issue。"
			result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(existing))
			result.Idempotent = true
			result.Reconciled = true
			return result
		}
	}
	return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
}

func (t *dianaGitHubTool) update(ctx context.Context, repository string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "update", Repository: repository, RequestedNumber: repositoryIssueNumber(input)}
	number := repositoryIssueNumber(input)
	if number <= 0 {
		return result.fail("invalid_input", "update 必须提供有效的 Issue number。")
	}
	current, apiErr := t.getIssue(ctx, repository, number)
	if apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	payload := map[string]any{}
	redactions := 0
	if _, present := input["title"]; present {
		title, count := sanitizeRepositoryIssueText(configToolString(input, "title"), repositoryIssueTitleLimit, true)
		redactions += count
		if title == "" {
			return result.fail("invalid_input", "title 不能清空。")
		}
		payload["title"] = title
	}
	if _, present := input["body"]; present {
		body, count := sanitizeRepositoryIssueText(configToolString(input, "body"), repositoryIssueBodyLimit, false)
		redactions += count
		payload["body"] = preserveRepositoryIssueCreateMarker(body, current.Body)
	}
	if appendBody, count := sanitizeRepositoryIssueText(configToolString(input, "append_body"), repositoryIssueBodyLimit, false); appendBody != "" {
		redactions += count
		// 追加是在「当前要写入的正文」上做：没传 body 就是远端现有正文。对账标记
		// 从正文里摘出来再补回末尾，免得新内容追加到隐藏注释后面。
		base := current.Body
		if replaced, ok := payload["body"].(string); ok {
			base = replaced
		}
		combined := appendRepositoryIssueBody(base, appendBody)
		if len(combined) > repositoryIssueBodyLimit {
			return result.fail("invalid_input", "追加后的正文超过 "+itoa(repositoryIssueBodyLimit)+" 字符上限。")
		}
		payload["body"] = preserveRepositoryIssueCreateMarker(combined, current.Body)
	}
	for _, key := range []string{"labels", "assignees"} {
		limit := 20
		if key == "assignees" {
			limit = 10
		}
		items, present, code, message := repositoryIssueStringList(input, key, limit)
		if code != "" {
			return result.fail(code, message)
		}
		if present {
			payload[key] = items
		}
	}
	if _, present := input["milestone"]; present {
		milestone, _, code, message := repositoryIssueMilestone(input, true)
		if code != "" {
			return result.fail(code, message)
		}
		if input["milestone"] == nil {
			payload["milestone"] = nil
		} else {
			payload["milestone"] = milestone
		}
	}
	result.Redactions = redactions
	if len(payload) == 0 {
		return result.fail("invalid_input", "update 至少要提供 title、body、append_body、labels、assignees 或 milestone 中的一项。")
	}
	var updated githubRepositoryIssue
	if apiErr := t.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repository, number), payload, &updated); apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	result.OK = true
	result.Outcome = "updated"
	result.Message = "GitHub 已更新 Issue。"
	result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(updated))
	return result
}

// get 把一个 Issue（或 PR）的标题、正文、全部评论和 review 读回来。update 是整段覆盖，
// 模型不先看原文就只能凭记忆重写，很容易把原内容冲掉。
//
// 照 Pi 的做法按整条分页：条目依次是正文（item_offset=0）、评论（1 到评论数）、review
// （接在评论后面），从 item_offset 起整条往单次上限里装，下一条装不下就停在它前面，
// message 写明续读的 item_offset。只有本页第一条单独都装不下时才按整行切它，续读再加
// start_line。以前只取最早 20 条评论、正文截到 8000 字、评论截到 2000 字，而且没法翻页。
func (t *dianaGitHubTool) get(ctx context.Context, repository string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "get", Repository: repository, RequestedNumber: repositoryIssueNumber(input)}
	number := repositoryIssueNumber(input)
	if number <= 0 {
		return result.fail("invalid_input", "get 必须提供有效的 Issue number。")
	}
	issue, apiErr := t.getIssueOrPullRequest(ctx, repository, number)
	if apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	if !validRepositoryIssueCanonicalURL(issue.HTMLURL, repository, repositoryIssueResource(issue), issue.Number) {
		return result.fail("invalid_response", "GitHub 返回了目标仓库之外的 Issue，结果已拒绝。")
	}
	// 评论总数用 Issue 自带的 comments 计数，只取这一页要用的那一两页评论，不必每翻
	// 一页都把全部评论重拉一遍。
	comments := repositoryCommentPages{tool: t, path: fmt.Sprintf("/repos/%s/issues/%d/comments", repository, number), pages: map[int][]githubIssueComment{}}
	commentCount := max(issue.Comments, 0)
	var reviews []githubPullRequestReview
	if issue.PullRequest != nil {
		pull, apiErr := t.getPullRequest(ctx, repository, number)
		if apiErr != nil {
			return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
		}
		result.PullRequest = repositoryPullRequestViewFromGitHub(pull)
		if reviews, apiErr = repositoryFetchAllPages[githubPullRequestReview](ctx, t, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repository, number)); apiErr != nil {
			return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
		}
	}
	offset, startLine := 0, 1
	if value, ok := numberValue(input["item_offset"]); ok && value > 0 {
		offset = int(value)
	}
	if value, ok := numberValue(input["start_line"]); ok && value > 1 {
		startLine = int(value)
	}
	total := 1 + commentCount + len(reviews)
	if offset >= total {
		return result.fail("invalid_input", fmt.Sprintf("item_offset 超出范围：正文加评论和 review 一共 %d 条（编号 0 到 %d）。", total, total-1))
	}
	result.OK = true
	result.Outcome = "fetched"
	result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(issue))

	entry := func(index int) (repositoryGetEntry, *repositoryIssueAPIError) {
		switch {
		case index == 0:
			return repositoryGetEntry{text: issue.Body}, nil
		case index <= commentCount:
			comment, ok, apiErr := comments.at(ctx, index)
			if apiErr != nil || !ok {
				return repositoryGetEntry{}, apiErr
			}
			view := repositoryIssueCommentView{URL: comment.HTMLURL, CreatedAt: comment.CreatedAt}
			if comment.User != nil {
				view.Author = comment.User.Login
			}
			return repositoryGetEntry{text: comment.Body, comment: &view}, nil
		default:
			review := reviews[index-1-commentCount]
			view := repositoryPullRequestReviewView{State: strings.TrimSpace(review.State), URL: review.HTMLURL, SubmittedAt: review.SubmittedAt}
			if review.User != nil {
				view.Author = review.User.Login
			}
			return repositoryGetEntry{text: review.Body, review: &view}, nil
		}
	}
	room := repositoryOutputBudget(ctx) - repositoryResultRunes(result) - repositoryOutputReserve
	used, next, nextLine, cut := 0, total, 0, 0
	for index := offset; index < total; index++ {
		item, apiErr := entry(index)
		if apiErr != nil {
			return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
		}
		if item.comment == nil && item.review == nil && index > 0 {
			// 评论计数比实际多（刚删了评论）：剩下的评论已经没有了，跳到 review。
			if index <= commentCount {
				index = commentCount
				continue
			}
		}
		lines := strings.Split(repositoryIssueDisplayText(item.text), "\n")
		from := 1
		if index == offset {
			from = startLine
		}
		if from > len(lines) {
			return result.fail("invalid_input", fmt.Sprintf("start_line 超出范围：第 %d 条共 %d 行。", index, len(lines)))
		}
		item.set(strings.Join(lines[from-1:], "\n"), from, len(lines), len(lines), 0)
		if cost := item.runes(); used+cost <= room {
			item.attach(&result)
			used += cost
			continue
		}
		if index > offset {
			next = index
			break
		}
		// 本页第一条单独都装不下：按整行切，续读从同一条的下一行接着；最后一行本身超长
		// 时只给开头，这一行算读过，省略的字数写进 lines.cut_runes。
		item.set("", from, from, len(lines), 1)
		window := takeLines(len(lines), func(i int) string { return lines[i] }, from, len(lines), room-item.runes()-80, repositoryJSONRunes)
		item.set(window.Text, from, window.End, len(lines), window.CutRunes)
		item.attach(&result)
		cut = window.CutRunes
		if resume := window.ResumeLine(); resume > 0 {
			next, nextLine = index, resume
		} else {
			next = index + 1
		}
		break
	}
	result.Message = repositoryGetMessage(repository, number, offset, next, nextLine, cut, commentCount, len(reviews), issue.PullRequest != nil)
	return result
}

// repositoryGetEntry 是 get 分页里的一条：正文、一条评论或一条 review。
type repositoryGetEntry struct {
	text    string
	body    string
	lines   *repositoryTextLines
	comment *repositoryIssueCommentView
	review  *repositoryPullRequestReviewView
}

// repositoryTextLines 说明一段文字只给了第几行到第几行（从 1 起）、一共多少行。
// 给全的条目不带这个字段。
type repositoryTextLines struct {
	StartLine  int `json:"start_line"`
	EndLine    int `json:"end_line"`
	TotalLines int `json:"total_lines"`
	// CutRunes 不为 0 时 end_line 那一行超过单次上限，只给了开头，省略了这么多字。
	CutRunes int `json:"cut_runes,omitempty"`
}

func (e *repositoryGetEntry) set(body string, start, end, total, cutRunes int) {
	e.body, e.lines = body, nil
	if start > 1 || end < total || cutRunes > 0 {
		e.lines = &repositoryTextLines{StartLine: start, EndLine: end, TotalLines: total, CutRunes: cutRunes}
	}
	switch {
	case e.comment != nil:
		e.comment.Body, e.comment.Lines = body, e.lines
	case e.review != nil:
		e.review.Body, e.review.Lines = body, e.lines
	}
}

// runes 是这一条编码进结果后占的字数。
func (e *repositoryGetEntry) runes() int {
	switch {
	case e.comment != nil:
		return repositoryJSONValueRunes(e.comment) + 1
	case e.review != nil:
		return repositoryJSONValueRunes(e.review) + 1
	}
	cost := repositoryJSONRunes(e.body) + len(`,"issue_body":""`)
	if e.lines != nil {
		cost += repositoryJSONValueRunes(e.lines) + len(`,"issue_body_lines":`)
	}
	return cost
}

func (e *repositoryGetEntry) attach(result *repositoryIssueResult) {
	switch {
	case e.comment != nil:
		result.Comments = append(result.Comments, *e.comment)
	case e.review != nil:
		result.Reviews = append(result.Reviews, *e.review)
	default:
		result.IssueBody, result.IssueBodyLines = e.body, e.lines
	}
}

// repositoryGetMessage 说清这一页给了哪些条目、后面还有什么、怎么续读。next 是下一页
// 的 item_offset，等于总条数表示读完了。
func repositoryGetMessage(repository string, number, offset, next, nextLine, cut int, comments, reviews int, pull bool) string {
	total := 1 + comments + reviews
	kind := "Issue"
	if pull {
		kind = "Pull Request"
	}
	last := next - 1
	if nextLine > 0 {
		last = next
	}
	var parts []string
	if offset == 0 {
		parts = append(parts, "正文")
	}
	if from, to := max(offset, 1), min(last, comments); from <= to {
		parts = append(parts, fmt.Sprintf("评论第 %d-%d 条", from, to))
	}
	if from, to := max(offset, comments+1)-comments, last-comments; to >= 1 && from <= to {
		parts = append(parts, fmt.Sprintf("review 第 %d-%d 条", from, to))
	}
	message := fmt.Sprintf("已读取 %s %s#%d 的%s（共 %d 条评论", kind, repository, number, strings.Join(parts, "、"), comments)
	if pull {
		message += fmt.Sprintf("、%d 条 review", reviews)
	}
	message += "）。"
	if cut > 0 {
		item := next
		if nextLine == 0 {
			item = next - 1
		}
		message += fmt.Sprintf(" 第 %d 条的最后给出的那一行超过单次上限，只给了开头，这一行后面 %d 字没有给出（这一行算读过）。", item, cut)
	}
	switch {
	case nextLine > 0:
		message += fmt.Sprintf(" 第 %d 条（0 是正文，1-%d 是评论，之后是 review）太长，单次上限只装下前面一部分，传 item_offset=%d、start_line=%d 接着读。", next, comments, next, nextLine)
	case next < total:
		message += fmt.Sprintf(" 后面还有 %d 条，传 item_offset=%d 继续读（0 是正文，1-%d 是评论，之后是 review），没读完之前不要断言没有别的评论。", total-next, next, comments)
	case cut > 0:
		message += " 除这一行省略的部分外已经读完。"
	default:
		message += " 已经读完。"
	}
	if pull {
		message += " 这里没有代码改动，review 或评价代码前先用 pull_files 读 patch。"
	}
	return message
}

// repositoryCommentPages 按需取 Issue 评论：第 i 条（从 1 起）在每页 100 条的第
// (i-1)/100+1 页，取过的页留着，同一次调用里不重复请求。
type repositoryCommentPages struct {
	tool  *dianaGitHubTool
	path  string
	pages map[int][]githubIssueComment
}

func (c *repositoryCommentPages) at(ctx context.Context, index int) (githubIssueComment, bool, *repositoryIssueAPIError) {
	page := (index-1)/repositoryCommentPageSize + 1
	batch, loaded := c.pages[page]
	if !loaded {
		values := url.Values{"per_page": {strconv.Itoa(repositoryCommentPageSize)}, "page": {strconv.Itoa(page)}}
		if apiErr := c.tool.doJSON(ctx, http.MethodGet, c.path+"?"+values.Encode(), nil, &batch); apiErr != nil {
			return githubIssueComment{}, false, apiErr
		}
		c.pages[page] = batch
	}
	position := (index - 1) % repositoryCommentPageSize
	if position >= len(batch) {
		return githubIssueComment{}, false, nil
	}
	return batch[position], true, nil
}

const repositoryCommentPageSize = 100

// repositoryFetchAllPages 按 Link 头逐页取完一个列表接口，不设页数上限。
func repositoryFetchAllPages[T any](ctx context.Context, t *dianaGitHubTool, path string) ([]T, *repositoryIssueAPIError) {
	var all []T
	for page := 1; ; page++ {
		values := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var batch []T
		headers, apiErr := t.doJSONWithHeaders(ctx, http.MethodGet, path+"?"+values.Encode(), nil, &batch)
		if apiErr != nil {
			return nil, apiErr
		}
		all = append(all, batch...)
		lastPage, known := repositoryIssueLastPage(headers.Get("Link"))
		if !known || page >= lastPage || len(batch) == 0 {
			return all, nil
		}
	}
}

// repositoryIssueDisplayText 去掉运行时对账用的隐藏标记，给模型看。
func repositoryIssueDisplayText(text string) string {
	return strings.TrimSpace(repositoryIssueAnyMarkerPattern.ReplaceAllString(text, ""))
}

// appendRepositoryIssueBody 把 addition 接到 base 正文末尾。base 里的对账标记先
// 摘掉，由调用方在合并后重新补到末尾。
func appendRepositoryIssueBody(base, addition string) string {
	base = strings.TrimSpace(repositoryIssueCreateMarkerPattern.ReplaceAllString(base, ""))
	addition = strings.TrimSpace(addition)
	switch {
	case base == "":
		return addition
	case addition == "":
		return base
	default:
		return base + "\n\n" + addition
	}
}

// repositoryIssueUpdateHasChanges 判断一份 update 请求到底有没有要改的东西。
func repositoryIssueUpdateHasChanges(input map[string]any, title, body, appendBody string) bool {
	if _, present := input["title"]; present && title != "" {
		return true
	}
	if _, present := input["body"]; present && body != "" {
		return true
	}
	if appendBody != "" {
		return true
	}
	for _, key := range []string{"labels", "assignees", "milestone"} {
		if _, present := input[key]; present {
			return true
		}
	}
	return false
}

func (t *dianaGitHubTool) comment(ctx context.Context, repository string, input map[string]any) repositoryIssueResult {
	result := repositoryIssueResult{Operation: "comment", Repository: repository, RequestedNumber: repositoryIssueNumber(input)}
	number := repositoryIssueNumber(input)
	if number <= 0 {
		return result.fail("invalid_input", "comment 必须提供有效的 Issue number。")
	}
	body, redactions := sanitizeRepositoryIssueText(configToolString(input, "body"), repositoryIssueCommentLimit, false)
	result.Redactions = redactions
	if body == "" {
		return result.fail("invalid_input", "comment 必须提供非空 body。")
	}
	issue, apiErr := t.getIssueOrPullRequest(ctx, repository, number)
	if apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	operationID := strings.TrimSpace(configToolString(input, "operation_id"))
	fingerprint, payloadHash, code, message := repositoryIssueFingerprint(repository, "comment:"+strconv.Itoa(number), operationID, map[string]any{
		"number": number, "body": body,
	})
	if code != "" {
		return result.fail(code, message)
	}
	result.Fingerprint = fingerprint
	marker := repositoryIssueOperationMarkerWithPayload("comment", fingerprint, payloadHash)
	legacyMarker := repositoryIssueOperationMarker("comment", fingerprint)
	markerPrefix := repositoryIssueOperationMarkerPrefix("comment", fingerprint)
	operationKey := fmt.Sprintf("%s:comment:%d:%s", strings.ToLower(repository), number, fingerprint)
	unlock := t.plugin.operationLock(operationKey)
	defer unlock()
	if existing, match, apiErr := t.findCommentMarker(ctx, repository, number, marker, legacyMarker, markerPrefix); apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	} else if match == repositoryIssueMarkerExact {
		t.plugin.clearOperationUncertain(operationKey)
		result.OK = true
		result.Outcome = "reused"
		result.Message = "该评论操作已经由 GitHub 确认，未重复发布。"
		result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(issue))
		result.CommentURL = existing.HTMLURL
		result.Idempotent = true
		return result
	} else if match == repositoryIssueMarkerConflict && operationID != "" {
		return result.fail("operation_id_conflict", "operation_id 已用于不同的评论内容；请使用新的 operation_id。")
	}
	if t.plugin.operationUncertain(operationKey) {
		return result.fail("pending_reconciliation", "此前评论写入结果仍不确定；为避免重复评论，本操作只允许继续对账，请稍后再试或使用新的 operation_id。")
	}
	var created githubIssueComment
	apiErr = t.doJSON(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repository, number), map[string]any{
		"body": appendRepositoryIssueMarker(body, marker),
	}, &created)
	if apiErr == nil {
		result.OK = true
		result.Outcome = "commented"
		result.Message = "GitHub 已添加 Issue 评论。"
		if issue.PullRequest != nil {
			result.Message = "GitHub 已添加 Pull Request 评论。"
		}
		result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(issue))
		result.CommentURL = created.HTMLURL
		return result
	}
	if apiErr.Uncertain {
		t.plugin.markOperationUncertain(operationKey)
		if existing, ok := t.reconcileCommentMarker(repository, number, marker, legacyMarker); ok {
			t.plugin.clearOperationUncertain(operationKey)
			result.OK = true
			result.Outcome = "reconciled"
			result.Message = "评论确认一度不确定，已通过远端操作标记对账，未重复发布。"
			result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(issue))
			result.CommentURL = existing.HTMLURL
			result.Idempotent = true
			result.Reconciled = true
			return result
		}
	}
	return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
}

func (t *dianaGitHubTool) setState(ctx context.Context, repository string, input map[string]any, operation string) repositoryIssueResult {
	result := repositoryIssueResult{Operation: operation, Repository: repository, RequestedNumber: repositoryIssueNumber(input)}
	number := repositoryIssueNumber(input)
	if number <= 0 {
		return result.fail("invalid_input", operation+" 必须提供有效的 Issue number。")
	}
	targetState := "closed"
	if operation == "reopen" {
		targetState = "open"
	}
	current, apiErr := t.getIssue(ctx, repository, number)
	if apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	if current.State == targetState {
		result.OK = true
		result.Outcome = "unchanged"
		result.Message = "Issue 已处于目标状态，未重复修改。"
		result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(current))
		result.Idempotent = true
		return result
	}
	var updated githubRepositoryIssue
	if apiErr := t.doJSON(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repository, number), map[string]any{"state": targetState}, &updated); apiErr != nil {
		return result.fail(apiErr.Code, t.failureMessage(apiErr.Code))
	}
	if !strings.EqualFold(updated.State, targetState) {
		return result.fail("invalid_response", repositoryIssueFailureMessage("invalid_response"))
	}
	result.OK = true
	result.Outcome = "closed"
	if operation == "reopen" {
		result.Outcome = "reopened"
	}
	result.Message = "GitHub 已" + map[bool]string{true: "重新打开", false: "关闭"}[operation == "reopen"] + " Issue。"
	result.Issue = ptrRepositoryIssueSummary(repositoryIssueSummaryFromGitHub(updated))
	return result
}

func (t *dianaGitHubTool) listRecentIssues(ctx context.Context, repository string) ([]githubRepositoryIssue, *repositoryIssueAPIError) {
	// REST 的 issues 接口把 PR 混在一起返回，PR 多的仓库很快超过翻页上限，查重和防重复
	// 就一直报「扫描不完整」。有凭据时用 GraphQL 只列 issue。
	if issues, apiErr, used := t.listIssuesGraphQL(ctx, repository); used {
		return issues, apiErr
	}
	readPage := func(page int) ([]githubRepositoryIssue, http.Header, *repositoryIssueAPIError) {
		values := url.Values{
			"state":     {"all"},
			"sort":      {"updated"},
			"direction": {"desc"},
			"per_page":  {strconv.Itoa(repositoryIssueListLimit)},
			"page":      {strconv.Itoa(page)},
		}
		var payload []githubRepositoryIssue
		headers, apiErr := t.doJSONWithHeaders(ctx, http.MethodGet, "/repos/"+repository+"/issues?"+values.Encode(), nil, &payload)
		return payload, headers, apiErr
	}
	payload, headers, apiErr := readPage(1)
	if apiErr != nil {
		return nil, apiErr
	}
	lastPage, paginationKnown := repositoryIssueLastPage(headers.Get("Link"))
	var incomplete *repositoryIssueAPIError
	if !paginationKnown || lastPage > repositoryIssueListMaxPages {
		// 翻不完时把最近更新的这一批交回去，同时报不完整：查重提醒用得上，
		// 要求完整的调用方按错误处理。
		incomplete = &repositoryIssueAPIError{Code: "idempotency_scan_incomplete"}
		lastPage = min(max(lastPage, 1), repositoryIssueListMaxPages)
	}
	for page := 2; page <= lastPage; page++ {
		items, _, apiErr := readPage(page)
		if apiErr != nil {
			return nil, apiErr
		}
		payload = append(payload, items...)
	}
	issues := payload[:0]
	for _, issue := range payload {
		if issue.PullRequest == nil {
			if !validRepositoryIssueCanonicalURL(issue.HTMLURL, repository, "issues", issue.Number) {
				return nil, &repositoryIssueAPIError{Code: "invalid_response"}
			}
			issues = append(issues, issue)
		}
	}
	return issues, incomplete
}

const repositoryPublishNameGraphQLQuery = `query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) { nameWithOwner }
}`

// currentRepositoryName 查仓库在 GitHub 上现在的全名；改过名时 GraphQL 按旧名也能解析到
// 同一个仓库。没有凭据或查询失败返回空串，调用方按原名继续。
func (t *dianaGitHubTool) currentRepositoryName(ctx context.Context, repository string) string {
	if t == nil || t.plugin == nil || t.plugin.client == nil {
		return ""
	}
	key := strings.ToLower(strings.TrimSpace(repository))
	t.mu.Lock()
	cached, ok := t.repositoryNames[key]
	t.mu.Unlock()
	if ok {
		return cached
	}
	// 查询不在锁里做：并发时同一个仓库可能多问一遍，结果相同，后写的覆盖前写的无妨。
	current := t.graphQLRepositoryName(ctx, repository)
	t.mu.Lock()
	if t.repositoryNames == nil {
		t.repositoryNames = map[string]string{}
	}
	t.repositoryNames[key] = current
	t.mu.Unlock()
	if current != "" && !strings.EqualFold(current, repository) {
		t.noteRename(repository, current)
	}
	return current
}

func (t *dianaGitHubTool) setCredentialSource(source string) {
	t.mu.Lock()
	t.credentialSource = source
	t.mu.Unlock()
}

func (t *dianaGitHubTool) graphQLRepositoryName(ctx context.Context, repository string) string {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" {
		return ""
	}
	token, credentialErr := t.repositoryPublishCredential(ctx, repository)
	if credentialErr != nil || strings.TrimSpace(token) == "" {
		return ""
	}
	var data struct {
		Repository *struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, t.requestTimeout())
	defer cancel()
	if err := postGitHubGraphQL(requestCtx, t.plugin.client, t.plugin.baseURL, token, "Diana-Repository-Issues", repositoryPublishNameGraphQLQuery, map[string]any{"owner": owner, "name": name}, &data); err != nil || data.Repository == nil {
		return ""
	}
	current := strings.TrimSpace(data.Repository.NameWithOwner)
	if _, _, ok := strings.Cut(current, "/"); !ok {
		return ""
	}
	return current
}

const repositoryPublishIssuesGraphQLQuery = `query($owner: String!, $name: String!, $after: String, $createdBy: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    issues(first: 100, after: $after, filterBy: {createdBy: $createdBy}, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes { number title body state url updatedAt closedAt labels(first: 20) { nodes { name } } }
    }
  }
}`

const repositoryViewerGraphQLQuery = `query { viewer { login } }`

// listOwnIssues 列出本凭据的账号在这个仓库发过的 issue，给防重复标记用。查不到账号
// （没有凭据、GraphQL 不可用）时退回全仓库扫描，scannedAll 为 true 表示交回的是全仓库
// 的列表，调用方查相似时不用再扫一遍。
func (t *dianaGitHubTool) listOwnIssues(ctx context.Context, repository string) (issues []githubRepositoryIssue, apiErr *repositoryIssueAPIError, scannedAll bool) {
	if login := t.viewerLogin(ctx, repository); login != "" {
		if issues, apiErr, used := t.listIssuesGraphQLBy(ctx, repository, login); used {
			return issues, apiErr, false
		}
	}
	issues, apiErr = t.listRecentIssues(ctx, repository)
	return issues, apiErr, true
}

// viewerLogin 是这个仓库所用凭据的 GitHub 账号；取不到返回空串。
func (t *dianaGitHubTool) viewerLogin(ctx context.Context, repository string) string {
	if t == nil || t.plugin == nil || t.plugin.client == nil {
		return ""
	}
	token, credentialErr := t.repositoryPublishCredential(ctx, repository)
	if credentialErr != nil || strings.TrimSpace(token) == "" {
		return ""
	}
	var data struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, t.requestTimeout())
	defer cancel()
	if err := postGitHubGraphQL(requestCtx, t.plugin.client, t.plugin.baseURL, token, "Diana-Repository-Issues", repositoryViewerGraphQLQuery, map[string]any{}, &data); err != nil {
		return ""
	}
	return strings.TrimSpace(data.Viewer.Login)
}

// listIssuesGraphQL 用 GraphQL 列出仓库全部 issue（不含 PR）。used=false 表示没有可用凭据或
// 查询失败，调用方退回 REST。
func (t *dianaGitHubTool) listIssuesGraphQL(ctx context.Context, repository string) ([]githubRepositoryIssue, *repositoryIssueAPIError, bool) {
	return t.listIssuesGraphQLBy(ctx, repository, "")
}

// listIssuesGraphQLBy 同 listIssuesGraphQL；createdBy 非空时只列这个账号发的 issue。
// 翻不完时交回已读到的、最近更新的那一批，同时报 idempotency_scan_incomplete。
func (t *dianaGitHubTool) listIssuesGraphQLBy(ctx context.Context, repository, createdBy string) ([]githubRepositoryIssue, *repositoryIssueAPIError, bool) {
	if t == nil || t.plugin == nil || t.plugin.client == nil {
		return nil, nil, false
	}
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" {
		return nil, nil, false
	}
	token, credentialErr := t.repositoryPublishCredential(ctx, repository)
	if credentialErr != nil || strings.TrimSpace(token) == "" {
		return nil, nil, false
	}
	variables := map[string]any{"owner": owner, "name": name, "after": nil, "createdBy": nil}
	if createdBy != "" {
		variables["createdBy"] = createdBy
	}
	var issues []githubRepositoryIssue
	for page := 1; page <= repositoryIssueListMaxPages; page++ {
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				Issues        struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						Number    int        `json:"number"`
						Title     string     `json:"title"`
						Body      string     `json:"body"`
						State     string     `json:"state"`
						URL       string     `json:"url"`
						UpdatedAt time.Time  `json:"updatedAt"`
						ClosedAt  *time.Time `json:"closedAt"`
						Labels    struct {
							Nodes []struct {
								Name string `json:"name"`
							} `json:"nodes"`
						} `json:"labels"`
					} `json:"nodes"`
				} `json:"issues"`
			} `json:"repository"`
		}
		requestCtx, cancel := context.WithTimeout(ctx, t.requestTimeout())
		err := postGitHubGraphQL(requestCtx, t.plugin.client, t.plugin.baseURL, token, "Diana-Repository-Issues", repositoryPublishIssuesGraphQLQuery, variables, &data)
		cancel()
		if err != nil || data.Repository == nil {
			return nil, nil, false
		}
		// GraphQL 按旧名也能查到改过名的仓库，但返回的 Issue 链接全是新名，逐条比对会
		// 被当成「别的仓库的 Issue」报 invalid_response，重试多少次都一样。草稿审批会先
		// 换成新名（见 executeDraft），走到这里说明调用方没换，照实报出新名。
		if current := strings.TrimSpace(data.Repository.NameWithOwner); current != "" && !strings.EqualFold(current, repository) {
			return nil, &repositoryIssueAPIError{Code: "repository_renamed", RenamedTo: current}, true
		}
		for _, node := range data.Repository.Issues.Nodes {
			if !validRepositoryIssueCanonicalURL(node.URL, repository, "issues", node.Number) {
				return nil, &repositoryIssueAPIError{Code: "invalid_response"}, true
			}
			issue := githubRepositoryIssue{
				Number: node.Number, Title: node.Title, Body: node.Body, State: strings.ToLower(node.State),
				HTMLURL: node.URL, UpdatedAt: node.UpdatedAt,
			}
			if node.ClosedAt != nil {
				issue.ClosedAt = *node.ClosedAt
			}
			for _, label := range node.Labels.Nodes {
				issue.Labels = append(issue.Labels, struct {
					Name string `json:"name"`
				}{Name: label.Name})
			}
			issues = append(issues, issue)
		}
		if !data.Repository.Issues.PageInfo.HasNextPage {
			return issues, nil, true
		}
		variables["after"] = data.Repository.Issues.PageInfo.EndCursor
	}
	return issues, &repositoryIssueAPIError{Code: "idempotency_scan_incomplete"}, true
}

func (t *dianaGitHubTool) getIssue(ctx context.Context, repository string, number int) (githubRepositoryIssue, *repositoryIssueAPIError) {
	var issue githubRepositoryIssue
	apiErr := t.doJSON(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d", repository, number), nil, &issue)
	if apiErr == nil && issue.PullRequest != nil {
		apiErr = &repositoryIssueAPIError{Code: "not_an_issue"}
	}
	return issue, apiErr
}

func (t *dianaGitHubTool) findCommentMarker(ctx context.Context, repository string, number int, marker, legacyMarker, markerPrefix string) (githubIssueComment, repositoryIssueMarkerMatch, *repositoryIssueAPIError) {
	readPage := func(page int) ([]githubIssueComment, http.Header, *repositoryIssueAPIError) {
		values := url.Values{
			"per_page": {"100"},
			"page":     {strconv.Itoa(page)},
		}
		var comments []githubIssueComment
		headers, apiErr := t.doJSONWithHeaders(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/issues/%d/comments?%s", repository, number, values.Encode()), nil, &comments)
		return comments, headers, apiErr
	}
	find := func(comments []githubIssueComment) (githubIssueComment, repositoryIssueMarkerMatch) {
		for _, comment := range comments {
			if strings.Contains(comment.Body, marker) || (legacyMarker != "" && strings.Contains(comment.Body, legacyMarker)) {
				return comment, repositoryIssueMarkerExact
			}
			if markerPrefix != "" && strings.Contains(comment.Body, markerPrefix) {
				return comment, repositoryIssueMarkerConflict
			}
		}
		return githubIssueComment{}, repositoryIssueMarkerMissing
	}
	first, headers, apiErr := readPage(1)
	if apiErr != nil {
		return githubIssueComment{}, repositoryIssueMarkerMissing, apiErr
	}
	if comment, match := find(first); match != repositoryIssueMarkerMissing {
		return comment, match, nil
	}
	lastPage, paginationKnown := repositoryIssueLastPage(headers.Get("Link"))
	if !paginationKnown {
		return githubIssueComment{}, repositoryIssueMarkerMissing, &repositoryIssueAPIError{Code: "idempotency_scan_incomplete"}
	}
	if lastPage <= 1 {
		return githubIssueComment{}, repositoryIssueMarkerMissing, nil
	}
	last, _, apiErr := readPage(lastPage)
	if apiErr != nil {
		return githubIssueComment{}, repositoryIssueMarkerMissing, apiErr
	}
	if comment, match := find(last); match != repositoryIssueMarkerMissing {
		return comment, match, nil
	}
	if lastPage > repositoryIssueCommentMaxPages {
		return githubIssueComment{}, repositoryIssueMarkerMissing, &repositoryIssueAPIError{Code: "idempotency_scan_incomplete"}
	}
	for page := lastPage - 1; page >= 2; page-- {
		comments, _, apiErr := readPage(page)
		if apiErr != nil {
			return githubIssueComment{}, repositoryIssueMarkerMissing, apiErr
		}
		if comment, match := find(comments); match != repositoryIssueMarkerMissing {
			return comment, match, nil
		}
	}
	return githubIssueComment{}, repositoryIssueMarkerMissing, nil
}

func repositoryIssueLastPage(linkHeader string) (int, bool) {
	linkHeader = strings.TrimSpace(linkHeader)
	if linkHeader == "" {
		return 1, true
	}
	for _, item := range strings.Split(linkHeader, ",") {
		if !strings.Contains(item, `rel="last"`) {
			continue
		}
		start := strings.Index(item, "<")
		end := strings.Index(item, ">")
		if start < 0 || end <= start {
			continue
		}
		parsed, err := url.Parse(strings.TrimSpace(item[start+1 : end]))
		if err != nil {
			continue
		}
		page, err := strconv.Atoi(parsed.Query().Get("page"))
		if err == nil && page > 0 {
			return page, true
		}
	}
	return 0, false
}

func (t *dianaGitHubTool) reconcileIssueMarker(repository, marker string) (githubRepositoryIssue, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), min(t.requestTimeout(), 10*time.Second))
	defer cancel()
	issues, apiErr, _ := t.listOwnIssues(ctx, repository)
	if apiErr != nil {
		return githubRepositoryIssue{}, false
	}
	return repositoryIssueWithMarker(issues, marker)
}

func (t *dianaGitHubTool) reconcileCommentMarker(repository string, number int, marker, legacyMarker string) (githubIssueComment, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), min(t.requestTimeout(), 10*time.Second))
	defer cancel()
	comment, match, _ := t.findCommentMarker(ctx, repository, number, marker, legacyMarker, "")
	return comment, match == repositoryIssueMarkerExact
}

func repositoryIssueWithMarker(issues []githubRepositoryIssue, marker string) (githubRepositoryIssue, bool) {
	for _, issue := range issues {
		if strings.Contains(issue.Body, marker) {
			return issue, true
		}
	}
	return githubRepositoryIssue{}, false
}

func repositoryIssueSummaryFromGitHub(issue githubRepositoryIssue) repositoryIssueSummary {
	labels := make([]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		if name := strings.TrimSpace(label.Name); name != "" {
			labels = append(labels, name)
		}
	}
	sort.Strings(labels)
	return repositoryIssueSummary{
		Number:    issue.Number,
		Title:     strings.TrimSpace(issue.Title),
		State:     strings.TrimSpace(issue.State),
		URL:       strings.TrimSpace(issue.HTMLURL),
		Labels:    labels,
		UpdatedAt: issue.UpdatedAt,
	}
}

func ptrRepositoryIssueSummary(value repositoryIssueSummary) *repositoryIssueSummary {
	return &value
}

func repositoryIssueNumber(input map[string]any) int {
	value, ok := numberValue(input["number"])
	if !ok || value <= 0 || value != float64(int(value)) {
		return 0
	}
	return int(value)
}

func repositoryIssueStringList(input map[string]any, key string, limit int) ([]string, bool, string, string) {
	raw, present := input[key]
	if !present {
		return nil, false, "", ""
	}
	items, err := stringSliceValue(raw)
	if err != nil {
		return nil, true, "invalid_input", key + " 必须是字符串数组。"
	}
	if len(items) > limit {
		return nil, true, "invalid_input", fmt.Sprintf("%s 最多允许 %d 项。", key, limit)
	}
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || len([]rune(item)) > 100 {
			return nil, true, "invalid_input", key + " 包含空值或过长值。"
		}
		if _, redactions := sanitizeRepositoryIssueText(item, 100, true); redactions > 0 {
			return nil, true, "sensitive_input", key + " 包含疑似凭据或隐私标识，已拒绝公开写入。"
		}
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out, true, "", ""
}

func repositoryIssueMilestone(input map[string]any, allowNull bool) (int, bool, string, string) {
	raw, present := input["milestone"]
	if !present {
		return 0, false, "", ""
	}
	if raw == nil && allowNull {
		return 0, true, "", ""
	}
	value, ok := numberValue(raw)
	if !ok || value <= 0 || value != float64(int(value)) {
		return 0, true, "invalid_input", "milestone 必须是正整数；update 可传 null 清除。"
	}
	return int(value), true, "", ""
}

func boolInput(input map[string]any, key string) bool {
	value, _ := input[key].(bool)
	return value
}

func repositoryIssueFingerprint(repository, operation, operationID string, payload map[string]any) (string, string, string, string) {
	operationID = strings.TrimSpace(operationID)
	payloadBody, err := json.Marshal(payload)
	if err != nil {
		return "", "", "invalid_input", "无法生成稳定操作指纹。"
	}
	payloadSum := sha256.Sum256(payloadBody)
	payloadHash := hex.EncodeToString(payloadSum[:])
	var source []byte
	if operationID != "" {
		if len(operationID) > 128 {
			return "", "", "invalid_input", "operation_id 不能超过 128 个字符。"
		}
		for _, char := range operationID {
			if unicode.IsLetter(char) || unicode.IsDigit(char) || char == '-' || char == '_' || char == '.' || char == ':' {
				continue
			}
			return "", "", "invalid_input", "operation_id 只能包含字母、数字、点、冒号、下划线和连字符。"
		}
		source = []byte("client:" + operationID)
	} else {
		source = []byte("payload:" + payloadHash)
	}
	sum := sha256.Sum256(bytes.Join([][]byte{[]byte(strings.ToLower(repository)), []byte(operation), source}, []byte{0}))
	return hex.EncodeToString(sum[:]), payloadHash, "", ""
}

func repositoryIssueOperationMarker(operation, fingerprint string) string {
	return "<!-- diana-operation:" + operation + ":" + fingerprint + " -->"
}

func repositoryIssueOperationMarkerWithPayload(operation, fingerprint, payloadHash string) string {
	return "<!-- diana-operation:" + operation + ":" + fingerprint + ":" + payloadHash + " -->"
}

func repositoryIssueOperationMarkerPrefix(operation, fingerprint string) string {
	return "<!-- diana-operation:" + operation + ":" + fingerprint + ":"
}

func appendRepositoryIssueMarker(body, marker string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return marker
	}
	return body + "\n\n" + marker
}

func preserveRepositoryIssueCreateMarker(body, previous string) string {
	marker := repositoryIssueCreateMarkerPattern.FindString(previous)
	if marker == "" || strings.Contains(body, marker) {
		return body
	}
	return appendRepositoryIssueMarker(body, marker)
}

func repositoryIssueWithAnyMarker(issues []githubRepositoryIssue, markers ...string) (githubRepositoryIssue, bool) {
	for _, issue := range issues {
		for _, marker := range markers {
			if marker != "" && strings.Contains(issue.Body, marker) {
				return issue, true
			}
		}
	}
	return githubRepositoryIssue{}, false
}

func repositoryIssueWithMarkerPrefix(issues []githubRepositoryIssue, markerPrefix string) (githubRepositoryIssue, bool) {
	for _, issue := range issues {
		if markerPrefix != "" && strings.Contains(issue.Body, markerPrefix) {
			return issue, true
		}
	}
	return githubRepositoryIssue{}, false
}

func similarRepositoryIssues(issues []githubRepositoryIssue, title string, labels []string, now time.Time, limit int) []repositoryIssueSummary {
	type scoredIssue struct {
		summary repositoryIssueSummary
		score   float64
	}
	requestedLabels := map[string]bool{}
	for _, label := range labels {
		requestedLabels[strings.ToLower(strings.TrimSpace(label))] = true
	}
	result := make([]scoredIssue, 0, limit)
	for _, issue := range issues {
		if issue.State == "closed" && !issue.ClosedAt.IsZero() && now.Sub(issue.ClosedAt) > repositoryIssueRecentWindow {
			continue
		}
		score := repositoryIssueTitleSimilarity(title, issue.Title)
		labelMatch := false
		for _, label := range issue.Labels {
			if requestedLabels[strings.ToLower(strings.TrimSpace(label.Name))] {
				labelMatch = true
				break
			}
		}
		if score < 0.72 && !(labelMatch && score >= 0.55) {
			continue
		}
		if labelMatch {
			score += 0.1
		}
		result = append(result, scoredIssue{summary: repositoryIssueSummaryFromGitHub(issue), score: score})
	}
	sort.SliceStable(result, func(left, right int) bool {
		if result[left].score == result[right].score {
			return result[left].summary.UpdatedAt.After(result[right].summary.UpdatedAt)
		}
		return result[left].score > result[right].score
	})
	if len(result) > limit {
		result = result[:limit]
	}
	summaries := make([]repositoryIssueSummary, 0, len(result))
	for _, item := range result {
		summaries = append(summaries, item.summary)
	}
	return summaries
}

func repositoryIssueRequestMentionsCandidate(text string, candidates []repositoryIssueSummary) bool {
	numbers := repositoryIssueMentionedNumbers(text)
	for _, candidate := range candidates {
		if numbers[candidate.Number] {
			return true
		}
	}
	return false
}

func (t *dianaGitHubTool) newDuplicateConfirmation(repository, fingerprint string, candidates []repositoryIssueSummary) string {
	if t == nil || t.plugin == nil || !t.plugin.confirmationOK {
		return ""
	}
	origin := repositoryIssueEventDigest(t.event)
	if origin == "" {
		return ""
	}
	expires := time.Now().Add(repositoryIssueConfirmationTTL).Unix()
	scope := repositoryIssueConfirmationScope(t.event.UserID, repository, fingerprint, repositoryIssueCandidatesDigest(candidates), origin, expires)
	mac := hmac.New(sha256.New, t.plugin.confirmationKey[:])
	_, _ = mac.Write([]byte(scope))
	return strings.Join([]string{
		"v1",
		origin,
		strconv.FormatInt(expires, 10),
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)),
	}, ".")
}

func (t *dianaGitHubTool) verifyDuplicateConfirmation(token, repository, fingerprint string, candidates []repositoryIssueSummary) bool {
	if t == nil || t.plugin == nil || !t.plugin.confirmationOK {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return false
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() > expires {
		return false
	}
	current := repositoryIssueEventDigest(t.event)
	if current == "" || hmac.Equal([]byte(current), []byte(parts[1])) {
		return false
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	scope := repositoryIssueConfirmationScope(t.event.UserID, repository, fingerprint, repositoryIssueCandidatesDigest(candidates), parts[1], expires)
	mac := hmac.New(sha256.New, t.plugin.confirmationKey[:])
	_, _ = mac.Write([]byte(scope))
	return hmac.Equal(provided, mac.Sum(nil))
}

func repositoryIssueConfirmationScope(actor, repository, fingerprint, candidatesDigest, origin string, expires int64) string {
	return strings.Join([]string{actor, strings.ToLower(repository), fingerprint, candidatesDigest, origin, strconv.FormatInt(expires, 10)}, "\x00")
}

func repositoryIssueEventDigest(event MessageEvent) string {
	if strings.TrimSpace(event.MessageID) == "" {
		return ""
	}
	source := strings.Join([]string{
		event.Platform,
		event.ProfileID,
		event.ContextNamespace,
		string(event.Kind),
		event.GroupID,
		event.UserID,
		event.MessageID,
	}, "\x00")
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

func repositoryIssueCandidatesDigest(candidates []repositoryIssueSummary) string {
	items := append([]repositoryIssueSummary(nil), candidates...)
	sort.Slice(items, func(left, right int) bool { return items[left].Number < items[right].Number })
	hash := sha256.New()
	for _, item := range items {
		_, _ = io.WriteString(hash, strconv.Itoa(item.Number))
		_, _ = io.WriteString(hash, "\x00"+strings.ToLower(strings.TrimSpace(item.State))+"\x00"+strings.TrimSpace(item.Title)+"\x00")
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func repositoryIssueTitleSimilarity(left, right string) float64 {
	leftCompact := repositoryIssueCompactTitle(left)
	rightCompact := repositoryIssueCompactTitle(right)
	if leftCompact == "" || rightCompact == "" {
		return 0
	}
	if leftCompact == rightCompact {
		return 1
	}
	leftTerms := repositoryIssueTitleTerms(left)
	rightTerms := repositoryIssueTitleTerms(right)
	if len(leftTerms) == 0 || len(rightTerms) == 0 {
		return 0
	}
	intersection := 0
	for term := range leftTerms {
		if rightTerms[term] {
			intersection++
		}
	}
	if intersection < 2 {
		return 0
	}
	return float64(2*intersection) / float64(len(leftTerms)+len(rightTerms))
}

func repositoryIssueCompactTitle(value string) string {
	var builder strings.Builder
	for _, char := range strings.ToLower(value) {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

func repositoryIssueTitleTerms(value string) map[string]bool {
	terms := map[string]bool{}
	var ascii strings.Builder
	flushASCII := func() {
		if text := ascii.String(); len(text) >= 2 {
			terms[text] = true
		}
		ascii.Reset()
	}
	var han []rune
	flushHan := func() {
		for index := range han {
			terms[string(han[index])] = true
			if index+1 < len(han) {
				terms[string(han[index:index+2])] = true
			}
		}
		han = han[:0]
	}
	for _, char := range strings.ToLower(value) {
		switch {
		case char <= unicode.MaxASCII && (unicode.IsLetter(char) || unicode.IsDigit(char)):
			flushHan()
			ascii.WriteRune(char)
		case unicode.Is(unicode.Han, char):
			flushASCII()
			han = append(han, char)
		default:
			flushASCII()
			flushHan()
		}
	}
	flushASCII()
	flushHan()
	return terms
}

func (t *dianaGitHubTool) requestTimeout() time.Duration {
	seconds := t.settings.Int(repositoryPublishSettingTimeout, defaultRepositoryPublishTimeoutSecs)
	if seconds <= 0 {
		seconds = defaultRepositoryPublishTimeoutSecs
	}
	return time.Duration(seconds) * time.Second
}

func (t *dianaGitHubTool) doJSON(ctx context.Context, method, path string, payload any, target any) *repositoryIssueAPIError {
	_, apiErr := t.doJSONWithHeaders(ctx, method, path, payload, target)
	return apiErr
}

func (t *dianaGitHubTool) doJSONWithHeaders(ctx context.Context, method, path string, payload any, target any) (http.Header, *repositoryIssueAPIError) {
	return t.doJSONWithHeadersStatus(ctx, method, path, payload, target, 0)
}

// doJSONStatus 用于成功状态码不是默认值的接口：提交 PR review 成功返回 200 而不是 201。
func (t *dianaGitHubTool) doJSONStatus(ctx context.Context, method, path string, payload any, target any, expectedStatus int) *repositoryIssueAPIError {
	_, apiErr := t.doJSONWithHeadersStatus(ctx, method, path, payload, target, expectedStatus)
	return apiErr
}

func (t *dianaGitHubTool) doJSONWithHeadersStatus(ctx context.Context, method, path string, payload any, target any, expectedStatus int) (http.Header, *repositoryIssueAPIError) {
	requestCtx, cancel := context.WithTimeout(ctx, t.requestTimeout())
	defer cancel()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, &repositoryIssueAPIError{Code: "invalid_input"}
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(requestCtx, method, t.plugin.baseURL+path, body)
	if err != nil {
		return nil, &repositoryIssueAPIError{Code: "invalid_request"}
	}
	if _, raw := target.(*repositoryRawBody); raw {
		req.Header.Set("Accept", "application/vnd.github.raw+json")
	} else {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "Diana-Repository-Issues")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token, credentialErr := t.repositoryPublishCredential(requestCtx, repositoryFromGitHubAPIPath(path))
	if credentialErr != nil {
		return nil, credentialErr
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := t.plugin.client.Do(req)
	if err != nil {
		return nil, repositoryIssueTransportError(requestCtx, err, method == http.MethodPost)
	}
	defer resp.Body.Close()
	headers := resp.Header.Clone()
	if expectedStatus == 0 {
		expectedStatus = http.StatusOK
		if method == http.MethodPost {
			expectedStatus = http.StatusCreated
		}
	}
	if resp.StatusCode != expectedStatus {
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		responseText := strings.ToLower(string(responseBody))
		code := "github_api_error"
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			code = "redirect_refused"
		case http.StatusRequestTimeout:
			code = "timeout"
		case http.StatusUnauthorized:
			code = "unauthorized"
		case http.StatusForbidden:
			if strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" || strings.TrimSpace(resp.Header.Get("Retry-After")) != "" || strings.Contains(responseText, "rate limit") {
				code = "rate_limited"
			} else {
				code = "permission_denied"
			}
		case http.StatusTooManyRequests:
			code = "rate_limited"
		case http.StatusNotFound:
			code = "not_found"
		case http.StatusGone:
			code = "gone"
		case http.StatusUnprocessableEntity:
			if strings.Contains(responseText, "spam") {
				code = "rate_limited"
			} else {
				code = "validation_failed"
			}
		default:
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				code = "invalid_response"
			} else if resp.StatusCode >= 500 {
				code = "github_unavailable"
			}
		}
		return headers, &repositoryIssueAPIError{
			Code:      code,
			Status:    resp.StatusCode,
			Uncertain: method == http.MethodPost && (resp.StatusCode >= 500 || resp.StatusCode >= 200 && resp.StatusCode < 400),
		}
	}
	if target == nil {
		return headers, nil
	}
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, repositoryIssueResponseLimit+1))
	if err != nil {
		return headers, repositoryIssueTransportError(requestCtx, err, method == http.MethodPost)
	}
	if len(responseBody) > repositoryIssueResponseLimit {
		return headers, &repositoryIssueAPIError{Code: "response_too_large", Status: resp.StatusCode, Uncertain: method == http.MethodPost}
	}
	if raw, ok := target.(*repositoryRawBody); ok {
		raw.data = responseBody
		return headers, nil
	}
	if err := json.Unmarshal(responseBody, target); err != nil || !validRepositoryIssueAPIResponse(method, path, target) {
		return headers, &repositoryIssueAPIError{Code: "invalid_response", Status: resp.StatusCode, Uncertain: method == http.MethodPost}
	}
	return headers, nil
}

func (t *dianaGitHubTool) repositoryPublishCredential(ctx context.Context, repository string) (string, *repositoryIssueAPIError) {
	userID := strings.TrimSpace(t.event.UserID)
	userMode := ""
	tokens := map[string]string{}
	// 个人凭据只在这次放行确实落在个人头上时才用。以前只要设置里留着某人的认证来源就
	// 一律优先，整群放开的群里、主人、名单外的人也照用；而按用户选认证来源的编辑器早已
	// 下线，残留的 gh 设置界面上看不到也删不掉，换了公共 Token 仍然用旧账号写入。
	if t.personalCredentialApplies(repository) || t.personalCredentialApplies(t.previousName(repository)) {
		tokens, _ = repositoryPublishUserTokens(t.settings.String(repositoryPublishSettingUserTokens, ""))
		modes, _ := repositoryPublishUserAuthModes(t.settings.String(repositoryPublishSettingUserAuth, ""))
		userMode = modes[userID]
	}
	if userMode == "" || userMode == repositoryPublishAuthToken {
		if token := strings.TrimSpace(tokens[userID]); token != "" {
			t.setCredentialSource("用户 " + userID + " 的 Token")
			return token, nil
		}
	}
	if userMode == repositoryPublishAuthGH {
		t.setCredentialSource("gh CLI")
		return t.repositoryPublishGHCredential(ctx)
	}
	// 用户自己配了 Token 的情况上面已经处理；到这里先看目标仓库有没有绑定凭据。
	if credential, credentialToken, ok := t.repositoryBoundCredential(repository); ok {
		if credential.authMode() == repositoryCredentialAuthGH {
			t.setCredentialSource("凭据“" + credential.label() + "”（gh CLI）")
			return t.repositoryPublishGHCredential(ctx)
		}
		t.setCredentialSource("凭据“" + credential.label() + "”")
		return credentialToken, nil
	}
	token := strings.TrimSpace(t.settings.String(repositoryPublishSettingToken, ""))
	t.setCredentialSource("公共 GitHub Token")
	if token == "" {
		if token = t.sharedGitHubToken(); token != "" {
			t.setCredentialSource("公共 GitHub Token（来自仓库订阅插件）")
		}
	}
	mode := repositoryPublishAuthMode(t.settings)
	if mode == repositoryPublishAuthToken || mode == repositoryPublishAuthAuto && token != "" {
		if token == "" {
			return "", &repositoryIssueAPIError{Code: "token_required"}
		}
		return token, nil
	}
	t.setCredentialSource("gh CLI")
	return t.repositoryPublishGHCredential(ctx)
}

// personalCredentialApplies 判断这次请求是否该用发起人自己的凭据：私聊里按用户授权到
// 该仓库，或在群里是本群指定的草稿审批人。与 validateWriteAccess 的放行口径一致；
// 不带仓库的请求（跨仓库搜索等）不涉及归因，一律走公共凭据。
func (t *dianaGitHubTool) personalCredentialApplies(repository string) bool {
	key := strings.ToLower(strings.TrimSpace(repository))
	if key == "" {
		return false
	}
	legacyUsers, err := repositoryPublishUserAccess(t.settings.String(repositoryPublishSettingUserAccess, ""))
	if err != nil {
		return false
	}
	legacyGroups, err := repositoryPublishGroupAccess(t.settings.String(repositoryPublishSettingGroupAccess, ""))
	if err != nil {
		return false
	}
	managerUsers, _, _, _, err := repositoryPublishEffectiveAccess(t.settings, legacyUsers, legacyGroups)
	if err != nil {
		return false
	}
	if managerUsers[strings.TrimSpace(t.event.UserID)][key] {
		return true
	}
	if t.event.Kind != EventKindGroup {
		return false
	}
	approvers, err := repositoryPublishGroupApprovers(t.settings.String(repositoryPublishSettingApproverGroups, ""))
	if err != nil {
		return false
	}
	return approvers[strings.TrimSpace(t.event.GroupID)][strings.TrimSpace(t.event.UserID)]
}

// sharedGitHubToken 回落到「仓库订阅」插件里的 Token。
//
// 「GitHub 仓库 · 设置」把两个插件呈现成同一个「公共 Token」，界面上明写它同时用于
// 仓库更新检查和 Issue 创建。但两个插件各存各的：前端只在本次真的重新输入了 Token
// 时，才顺手往发布插件也写一份，而那个输入框每次保存后都会清空、显示成「已配置 —
// 留空沿用」。于是先配好 Token、之后再改别的设置并保存，发布插件这边始终是空的；
// 「已配置」的提示又是「两个插件任一有就算」，结果就是界面说配好了、Issue 却用不了。
// 与其指望前端每次都能镜像过去，不如让读取侧兑现界面的承诺。
func (t *dianaGitHubTool) sharedGitHubToken() string {
	return strings.TrimSpace(t.watchSettings().String(repositoryWatchSettingToken, ""))
}

// watchSettings 取回「仓库订阅」插件的设置。凭据列表和仓库绑定都存在那边——界面上
// 它们同属一个「GitHub 仓库 · 设置」，仓库本身也归订阅插件管。
func (t *dianaGitHubTool) watchSettings() SettingValues {
	if t == nil || t.runtime == nil || t.runtime.plugins == nil {
		return nil
	}
	_, settings, enabled := t.runtime.pluginWithSettingsForEvent(repositoryWatchPluginID, t.event)
	if !enabled {
		return nil
	}
	return settings
}

// repositoryBoundCredential 返回目标仓库单独绑定的凭据。没绑定就返回 false，调用方
// 继续走原来的用户 Token / 公共 Token / gh 顺序。
func (t *dianaGitHubTool) repositoryBoundCredential(repository string) (repositoryCredential, string, bool) {
	settings := t.watchSettings()
	if settings == nil {
		return repositoryCredential{}, "", false
	}
	if credential, token, ok := repositoryCredentialFor(repository, settings); ok {
		return credential, token, true
	}
	// 改名后按旧名绑定的凭据照样认。
	if previous := t.previousName(repository); previous != "" {
		return repositoryCredentialFor(previous, settings)
	}
	return repositoryCredential{}, "", false
}

func (t *dianaGitHubTool) repositoryPublishGHCredential(ctx context.Context) (string, *repositoryIssueAPIError) {
	if t.plugin == nil || t.plugin.ghAuthToken == nil {
		return "", &repositoryIssueAPIError{Code: "gh_unavailable"}
	}
	token, err := t.plugin.ghAuthToken(ctx)
	if err == nil && strings.TrimSpace(token) != "" {
		return strings.TrimSpace(token), nil
	}
	if errors.Is(err, errRepositoryPublishGHUnavailable) {
		return "", &repositoryIssueAPIError{Code: "gh_unavailable"}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", &repositoryIssueAPIError{Code: "timeout"}
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return "", &repositoryIssueAPIError{Code: "cancelled"}
	}
	return "", &repositoryIssueAPIError{Code: "gh_auth_required"}
}

func repositoryIssueTransportError(ctx context.Context, err error, uncertain bool) *repositoryIssueAPIError {
	code := "network_error"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = "timeout"
	} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		code = "cancelled"
	}
	return &repositoryIssueAPIError{Code: code, Uncertain: uncertain}
}

func validRepositoryIssueAPIResponse(method, path string, target any) bool {
	switch value := target.(type) {
	case *githubRepositoryIssue:
		resource := "issues"
		if value != nil && value.PullRequest != nil {
			resource = "pull"
		}
		if value == nil || value.Number <= 0 || !validRepositoryIssueCanonicalURL(value.HTMLURL, repositoryIssueRepositoryFromAPIPath(path), resource, value.Number) {
			return false
		}
		if expected := repositoryIssueNumberFromAPIPath(path); expected > 0 && expected != value.Number {
			return false
		}
	case *githubIssueComment:
		if value == nil || strings.TrimSpace(value.HTMLURL) == "" {
			return false
		}
		parsed, err := url.Parse(value.HTMLURL)
		expectedRepository := repositoryIssueRepositoryFromAPIPath(path)
		expectedNumber := repositoryIssueNumberFromAPIPath(path)
		if err != nil || parsed.RawQuery != "" || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Hostname(), "github.com") ||
			// 评论 PR 走的也是 Issue 评论接口，但 GitHub 给的链接在 /pull/ 下。
			(!strings.EqualFold(strings.TrimRight(parsed.Path, "/"), "/"+expectedRepository+"/issues/"+strconv.Itoa(expectedNumber)) &&
				!strings.EqualFold(strings.TrimRight(parsed.Path, "/"), "/"+expectedRepository+"/pull/"+strconv.Itoa(expectedNumber))) ||
			!strings.HasPrefix(parsed.Fragment, "issuecomment-") {
			return false
		}
	}
	return true
}

func repositoryIssueNumberFromAPIPath(path string) int {
	path = strings.SplitN(path, "?", 2)[0]
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 5 || parts[0] != "repos" || parts[3] != "issues" {
		return 0
	}
	number, _ := strconv.Atoi(parts[4])
	return number
}

func repositoryIssueRepositoryFromAPIPath(path string) string {
	path = strings.SplitN(path, "?", 2)[0]
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" || parts[3] != "issues" {
		return ""
	}
	return parts[1] + "/" + parts[2]
}

func validRepositoryIssueCanonicalURL(raw, repository, resource string, number int) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || repository == "" || parsed.RawQuery != "" || parsed.Fragment != "" || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return false
	}
	return strings.EqualFold(strings.TrimRight(parsed.Path, "/"), "/"+repository+"/"+resource+"/"+strconv.Itoa(number))
}

// failureMessage 在凭据相关的报错后面补一句「本次用的是哪种凭据」。配了 Token 却
// 报 404 时，这句话直接指出该去查哪一份配置；只报来源，不含 Token 本身。
func (t *dianaGitHubTool) failureMessage(code string) string {
	message := repositoryIssueFailureMessage(code)
	source := ""
	if t != nil {
		t.mu.Lock()
		source = strings.TrimSpace(t.credentialSource)
		t.mu.Unlock()
	}
	switch code {
	case "not_found", "unauthorized", "permission_denied":
		if source != "" {
			return message + "（本次凭据：" + source + "）"
		}
	}
	return message
}

func repositoryIssueRenamedMessage(repository, renamedTo string) string {
	return fmt.Sprintf("仓库 %s 已在 GitHub 上改名为 %s，操作已停止。请把 %s 加进 allowlist，再用新名重新发起草稿。", repository, renamedTo, renamedTo)
}

func repositoryIssueFailureMessage(code string) string {
	switch code {
	case "unauthorized":
		return "当前 GitHub 凭据无效或已过期。"
	case "permission_denied":
		return "GitHub 拒绝了操作；请确认当前凭据对目标仓库具有所需权限（Issue 需要 Issues 权限，PR 评论和 review 需要 Pull requests 权限）。"
	case "token_required":
		return "当前认证方式要求配置 GitHub Token，请在“GitHub 仓库 · 设置”里填写。"
	case "gh_unavailable":
		return "当前系统未安装 gh，无法使用 GitHub CLI 认证。"
	case "gh_auth_required":
		return "gh 尚未登录 github.com 或登录凭据不可用，请先执行 gh auth login。"
	case "rate_limited":
		return "GitHub API 已限流，请稍后再试。"
	case "not_found":
		// GitHub 对「看不到的私有仓库」和「不存在的仓库」都回 404，不区分二者是它
		// 的防探测设计。仓库能走到这一步说明已经过了白名单，所以凭据看不到的可能性
		// 通常更大，别让人以为是自己链接写错了。
		return "GitHub 返回 404：仓库或 Issue 不存在，或当前 GitHub 凭据看不到它。私有仓库没有授权给该 Token 时同样是 404，请先确认 Token 覆盖了这个仓库。"
	case "not_an_issue":
		return "目标编号属于 Pull Request。update、close、reopen 只能用于 Issue；PR 可以用 get 读描述、pull_files 读改动、comment 评论、review 提交 review。"
	case "not_a_pull_request":
		return "目标编号不是 Pull Request；pull_files 和 review 只能用于 PR，Issue 请用 get 或 comment。"
	case "gone":
		return "GitHub 端点或资源已不可用。"
	case "repository_renamed":
		return "目标仓库已在 GitHub 上改名，操作已停止；请用新名更新 allowlist 并重新发起草稿。"
	case "redirect_refused":
		return "GitHub 返回了仓库重定向，仓库可能已改名或转移；为避免跨仓库误写，操作已停止，请用仓库现在的名字更新 allowlist 并重新发起。"
	case "validation_failed":
		return "GitHub 拒绝了字段校验；请检查标题、标签、负责人或里程碑。"
	case "operation_id_conflict":
		return "operation_id 已绑定到不同内容，不能复用。"
	case "idempotency_scan_incomplete":
		return "评论历史过多，未能完整核对幂等标记；为避免重复发布，操作已停止。"
	case "pending_reconciliation":
		return "此前写入结果仍不确定；为避免重复发布，当前只允许继续对账。"
	case "timeout":
		return "GitHub 请求超时，且未能通过远端操作标记确认结果；重试会先再次对账。"
	case "cancelled":
		return "操作已取消，且未能确认 GitHub 是否接收。"
	case "network_error":
		return "GitHub 网络请求失败，且未能通过远端操作标记确认结果。"
	case "github_unavailable":
		return "GitHub 暂时不可用，且未能确认写入结果。"
	case "invalid_response":
		return "GitHub 返回了无法解析的响应；写操作不会盲目重试。"
	case "response_too_large":
		return fmt.Sprintf("GitHub 响应超过 %d MiB 读取上限，结果未采用；大仓库请缩小范围（例如指定编号或减少条数）后重试，写操作不会盲目重试。", repositoryIssueResponseLimit>>20)
	default:
		return "GitHub API 请求失败。"
	}
}

func sanitizeRepositoryIssueText(value string, limit int, singleLine bool) (string, int) {
	value = strings.TrimSpace(value)
	redactions := 0
	value, redactions = replaceRepositoryIssueSensitive(value, repositoryIssueCQPattern, "[REDACTED_MEDIA]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.PrivateKeyPattern, "[REDACTED_PRIVATE_KEY]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.TokenPattern, "[REDACTED_TOKEN]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.BearerPattern, "$1 [REDACTED]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.QuotedCredentialPattern, `${1}"[REDACTED]"`, redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.AuthorizationPattern, "Authorization=[REDACTED]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.CredentialPattern, "$1=[REDACTED]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.EmailPattern, "[REDACTED_EMAIL]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, secretmask.PhonePattern, "[REDACTED_PHONE]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, repositoryIssueIPv4Pattern, "[REDACTED_IP]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, repositoryIssueRuntimeIDPattern, "$1=[REDACTED_ID]", redactions)
	value, redactions = replaceRepositoryIssueSensitive(value, repositoryIssueUUIDPattern, "[REDACTED_ID]", redactions)
	value, signedURLRedactions := redactRepositoryIssueSignedURLs(value)
	redactions += signedURLRedactions
	if singleLine {
		value = strings.Join(strings.Fields(value), " ")
	}
	value = truncateRunes(strings.TrimSpace(value), limit)
	return value, redactions
}

func replaceRepositoryIssueSensitive(value string, pattern *regexp.Regexp, replacement string, count int) (string, int) {
	matches := pattern.FindAllStringIndex(value, -1)
	if len(matches) == 0 {
		return value, count
	}
	return pattern.ReplaceAllString(value, replacement), count + len(matches)
}

func redactRepositoryIssueSignedURLs(value string) (string, int) {
	count := 0
	redacted := repositoryIssueURLPattern.ReplaceAllStringFunc(value, func(raw string) string {
		trimmed := strings.TrimRight(raw, ".,;:!?)，。；：！？）")
		trailing := strings.TrimPrefix(raw, trimmed)
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return raw
		}
		sensitive := parsed.User != nil
		for key := range parsed.Query() {
			key = strings.ToLower(strings.TrimSpace(key))
			if strings.Contains(key, "token") || strings.Contains(key, "signature") || strings.Contains(key, "credential") || strings.Contains(key, "secret") || strings.Contains(key, "auth") || strings.Contains(key, "x-amz-") || key == "sig" || key == "expires" || key == "key" {
				sensitive = true
				break
			}
		}
		if !sensitive {
			return raw
		}
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		count++
		return parsed.String() + trailing
	})
	return redacted, count
}

func (t *dianaGitHubTool) audit(result repositoryIssueResult) {
	if t == nil || t.runtime == nil {
		return
	}
	writer := t.runtime.appLogWriter()
	if writer == nil {
		return
	}
	kind := applog.KindOperation
	level := applog.LevelInfo
	message := "GitHub Issue 操作完成"
	if !result.OK {
		kind = applog.KindError
		level = applog.LevelError
		message = "GitHub Issue 操作失败"
	}
	metadata := map[string]any{
		"repository":   result.Repository,
		"operation":    result.Operation,
		"outcome":      result.Outcome,
		"failure_code": result.FailureCode,
		"fingerprint":  result.Fingerprint,
		"idempotent":   result.Idempotent,
		"reconciled":   result.Reconciled,
		"redactions":   result.Redactions,
	}
	target := result.Repository
	if result.RequestedNumber > 0 {
		metadata["issue_number"] = result.RequestedNumber
	}
	if len(result.RequestedNumbers) > 0 {
		metadata["issue_numbers"] = result.RequestedNumbers
		metadata["failed_count"] = len(result.Failures)
	}
	if result.Issue != nil {
		metadata["issue_number"] = result.Issue.Number
		metadata["issue_url"] = result.Issue.URL
		target = result.Issue.URL
	}
	if result.CommentURL != "" {
		metadata["comment_url"] = result.CommentURL
	}
	logCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:     kind,
		Level:    level,
		Action:   dianaGitHubToolName,
		Message:  message,
		Actor:    oneBotEventActor(t.event),
		Target:   target,
		Metadata: metadata,
	})
}

// CanonicalOperation 套用 normalizeRepositoryIssueOperation 的别名表（create_issue、
// edit、reply、set_state+state=closed……），按操作拦截时和 Run 用同一套换算。
func (t *dianaGitHubTool) CanonicalOperation(input map[string]any) string {
	return normalizeRepositoryIssueOperation(configToolString(input, "operation"), configToolString(input, "state"))
}
