// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"

	"github.com/gin-gonic/gin"
)

type groupTestRecallPayload struct {
	MessageID string `json:"message_id"`
}

type groupTestRecallResponse struct {
	MessageID string         `json:"message_id"`
	Recalled  bool           `json:"recalled"`
	Result    map[string]any `json:"result,omitempty"`
}

type groupTestFilePayload struct {
	GroupID   string `json:"group_id"`
	FileID    string `json:"file_id"`
	BusID     string `json:"busid,omitempty"`
	Name      string `json:"name"`
	LocalPath string `json:"local_path,omitempty"`
}

type groupTestFileResponse struct {
	GroupID string `json:"group_id"`
	FileID  string `json:"file_id"`
	Name    string `json:"name"`
	Context string `json:"context"`
}

type groupTestUploadFilePayload struct {
	GroupID string `json:"group_id"`
	File    string `json:"file"`
	Name    string `json:"name"`
}

type groupTestOneBotPayload struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type botAutoInfoResponse struct {
	BotAccount    string             `json:"bot_account,omitempty"`
	Nickname      string             `json:"nickname,omitempty"`
	AvatarURL     string             `json:"avatar_url,omitempty"`
	Groups        []botAutoGroupInfo `json:"groups,omitempty"`
	RecentGroupID string             `json:"recent_group_id,omitempty"`
	RecentUserID  string             `json:"recent_user_id,omitempty"`
}

type botAutoGroupInfo struct {
	GroupID         string `json:"group_id"`
	ExternalGroupID string `json:"external_group_id,omitempty"`
	GroupName       string `json:"group_name,omitempty"`
	MemberCount     int    `json:"member_count,omitempty"`
	MaxMemberCount  int    `json:"max_member_count,omitempty"`
	// QQAvatar 表示这个群适用 QQ 的群头像地址规则。只有 OneBot 平台成立；
	// 其余平台按这个规则拼出来的既是死链，也会把群号送去腾讯的服务器。
	QQAvatar bool `json:"-"`
	// BotProfileID 是这个群归属的机器人配置档，用于拼出头像代理地址。
	BotProfileID string `json:"-"`
}

type botTasksResponse struct {
	Items []botTaskPayload `json:"items"`
}

type repositoryWatchCreatePayload struct {
	Repository           string                         `json:"repository"`
	Branch               string                         `json:"branch,omitempty"`
	IntervalSeconds      int64                          `json:"interval_seconds"`
	WatchCommits         bool                           `json:"watch_commits"`
	WatchPullRequests    bool                           `json:"watch_pull_requests"`
	PullRequestEvents    []string                       `json:"watch_pull_request_events,omitempty"`
	IssueEvents          []string                       `json:"watch_issue_events,omitempty"`
	WatchIssues          bool                           `json:"watch_issues"`
	WatchReleases        bool                           `json:"watch_releases"`
	ReleaseKinds         []string                       `json:"watch_release_kinds,omitempty"`
	BlockedUsers         []string                       `json:"blocked_users"`
	WatchStars           bool                           `json:"watch_stars"`
	StarNotifyMode       string                         `json:"star_notify_mode,omitempty"`
	StarNotifyThreshold  int                            `json:"star_notify_threshold,omitempty"`
	StarNotifyMilestones []int                          `json:"star_notify_milestones,omitempty"`
	DisplayName          string                         `json:"repository_display_name,omitempty"`
	Mask                 string                         `json:"repository_mask,omitempty"`
	ProfileID            string                         `json:"profile_id"`
	Destination          string                         `json:"destination"`
	GroupID              string                         `json:"group_id,omitempty"`
	UserID               string                         `json:"user_id,omitempty"`
	NotificationEnabled  *bool                          `json:"notification_enabled,omitempty"`
	NotificationTargets  []repositoryWatchTargetPayload `json:"notification_targets,omitempty"`
}

type repositoryWatchTargetPayload struct {
	ProfileID   string `json:"profile_id,omitempty"`
	Platform    string `json:"platform,omitempty"`
	Destination string `json:"destination"`
	GroupID     string `json:"group_id,omitempty"`
	UserID      string `json:"user_id,omitempty"`
}

type repositoryWatchUpdatePayload struct {
	Repository           string                         `json:"repository,omitempty"`
	Branch               *string                        `json:"branch,omitempty"`
	IntervalSeconds      int64                          `json:"interval_seconds,omitempty"`
	WatchCommits         *bool                          `json:"watch_commits,omitempty"`
	WatchPullRequests    *bool                          `json:"watch_pull_requests,omitempty"`
	PullRequestEvents    []string                       `json:"watch_pull_request_events,omitempty"`
	IssueEvents          []string                       `json:"watch_issue_events,omitempty"`
	WatchIssues          *bool                          `json:"watch_issues,omitempty"`
	WatchReleases        *bool                          `json:"watch_releases,omitempty"`
	ReleaseKinds         []string                       `json:"watch_release_kinds,omitempty"`
	BlockedUsers         []string                       `json:"blocked_users"`
	WatchStars           *bool                          `json:"watch_stars,omitempty"`
	StarNotifyMode       *string                        `json:"star_notify_mode,omitempty"`
	StarNotifyThreshold  *int                           `json:"star_notify_threshold,omitempty"`
	StarNotifyMilestones []int                          `json:"star_notify_milestones,omitempty"`
	DisplayName          *string                        `json:"repository_display_name,omitempty"`
	Mask                 *string                        `json:"repository_mask,omitempty"`
	ProfileID            string                         `json:"profile_id"`
	Destination          string                         `json:"destination"`
	GroupID              string                         `json:"group_id,omitempty"`
	UserID               string                         `json:"user_id,omitempty"`
	NotificationEnabled  *bool                          `json:"notification_enabled,omitempty"`
	NotificationTargets  []repositoryWatchTargetPayload `json:"notification_targets,omitempty"`
}

type rssWatchCreatePayload struct {
	NotificationTargets []repositoryWatchTargetPayload `json:"notification_targets,omitempty"`
	FeedURL             string                         `json:"feed_url,omitempty"`
	TwitterHandle       string                         `json:"twitter_handle,omitempty"`
	// 多来源写法：一条订阅盯一批账号或 Feed，共用同一套判断规则。
	FeedURLs           []string `json:"feed_urls,omitempty"`
	TwitterHandles     []string `json:"twitter_handles,omitempty"`
	RuleMode           string   `json:"rule_mode"`
	MediaMode          string   `json:"media_mode"`
	MediaFailure       string   `json:"media_failure"`
	ReplyMode          string   `json:"reply_mode,omitempty"`
	ReplyPrompt        *string  `json:"reply_prompt,omitempty"`
	JudgeModelID       string   `json:"judge_model_id,omitempty"`
	TranslationModelID string   `json:"translation_model_id,omitempty"`
	JudgePrompt        string   `json:"judge_prompt"`
	Delivery           string   `json:"delivery"`
	IntervalSeconds    int64    `json:"interval_seconds"`
	ProfileID          string   `json:"profile_id"`
	Destination        string   `json:"destination"`
	GroupID            string   `json:"group_id,omitempty"`
	UserID             string   `json:"user_id,omitempty"`
}

type rssWatchUpdatePayload struct {
	NotificationTargets *[]repositoryWatchTargetPayload `json:"notification_targets,omitempty"`
	FeedURL             *string                         `json:"feed_url,omitempty"`
	TwitterHandle       *string                         `json:"twitter_handle,omitempty"`
	FeedURLs            *[]string                       `json:"feed_urls,omitempty"`
	TwitterHandles      *[]string                       `json:"twitter_handles,omitempty"`
	RuleMode            *string                         `json:"rule_mode,omitempty"`
	MediaMode           *string                         `json:"media_mode,omitempty"`
	MediaFailure        *string                         `json:"media_failure,omitempty"`
	ReplyMode           *string                         `json:"reply_mode,omitempty"`
	ReplyPrompt         *string                         `json:"reply_prompt,omitempty"`
	JudgeModelID        *string                         `json:"judge_model_id,omitempty"`
	TranslationModelID  *string                         `json:"translation_model_id,omitempty"`
	JudgePrompt         *string                         `json:"judge_prompt,omitempty"`
	Delivery            *string                         `json:"delivery,omitempty"`
	IntervalSeconds     int64                           `json:"interval_seconds,omitempty"`
}

// rssWatchSourcePayload 是一条 RSS 订阅里的单个来源。
type rssWatchSourcePayload struct {
	FeedURL string `json:"feed_url"`
	Source  string `json:"source,omitempty"`
	Handle  string `json:"handle,omitempty"`
	Name    string `json:"name,omitempty"`
}

type botTaskPayload struct {
	ID                  string    `json:"id"`
	Kind                string    `json:"kind"`
	Platform            string    `json:"platform,omitempty"`
	ProfileID           string    `json:"profile_id,omitempty"`
	OwnerID             string    `json:"owner_id"`
	GroupID             string    `json:"group_id,omitempty"`
	UserID              string    `json:"user_id,omitempty"`
	Message             string    `json:"message"`
	RunQuery            bool      `json:"run_query,omitempty"`
	Status              string    `json:"status"`
	TriggerAt           time.Time `json:"trigger_at"`
	IntervalSeconds     int64     `json:"interval_seconds,omitempty"`
	IntervalMonths      int       `json:"interval_months,omitempty"`
	ScheduleRule        string    `json:"schedule_rule,omitempty"`
	LastRunAt           time.Time `json:"last_run_at,omitempty"`
	CancelledAt         time.Time `json:"cancelled_at,omitempty"`
	LastError           string    `json:"last_error,omitempty"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
	PendingDelivery     bool      `json:"pending_delivery,omitempty"`
	PendingSince        time.Time `json:"pending_since,omitempty"`
	// CheckCommand、PausedAt、PauseReason 只在周期查询上有值：前置检查命令，以及
	// 鉴权失败告警后自动暂停的时间和原因。
	CheckCommand     string    `json:"check_command,omitempty"`
	PausedAt         time.Time `json:"paused_at,omitempty"`
	PauseReason      string    `json:"pause_reason,omitempty"`
	Repository       string    `json:"repository,omitempty"`
	RepositoryBranch string    `json:"repository_branch,omitempty"`
	// RepositoryMasked 是推送实际会不会打码（自动模式下取决于仓库是否私有）。
	RepositoryDisplayName  string   `json:"repository_display_name,omitempty"`
	RepositoryMask         string   `json:"repository_mask,omitempty"`
	RepositoryPrivate      *bool    `json:"repository_private,omitempty"`
	RepositoryMasked       bool     `json:"repository_masked,omitempty"`
	WatchCommits           bool     `json:"watch_commits,omitempty"`
	WatchPullRequests      bool     `json:"watch_pull_requests,omitempty"`
	PullRequestEvents      []string `json:"watch_pull_request_events"`
	IssueEvents            []string `json:"watch_issue_events"`
	WatchIssues            bool     `json:"watch_issues,omitempty"`
	WatchReleases          bool     `json:"watch_releases,omitempty"`
	ReleaseKinds           []string `json:"watch_release_kinds"`
	BlockedUsers           []string `json:"blocked_users"`
	WatchStars             bool     `json:"watch_stars,omitempty"`
	StarNotifyMode         string   `json:"star_notify_mode,omitempty"`
	StarNotifyThreshold    int      `json:"star_notify_threshold,omitempty"`
	StarNotifyMilestones   []int    `json:"star_notify_milestones,omitempty"`
	LastCommitSHA          string   `json:"last_commit_sha,omitempty"`
	LastPullRequestCursor  string   `json:"last_pull_request_cursor,omitempty"`
	LastIssueCursor        string   `json:"last_issue_cursor,omitempty"`
	LastReleaseTag         string   `json:"last_release_tag,omitempty"`
	LastStarCount          int      `json:"last_star_count,omitempty"`
	LastNotifiedStarCount  int      `json:"last_notified_star_count,omitempty"`
	FeedURL                string   `json:"feed_url,omitempty"`
	FeedSource             string   `json:"feed_source,omitempty"`
	FeedHandle             string   `json:"feed_handle,omitempty"`
	FeedJudgePrompt        string   `json:"feed_judge_prompt,omitempty"`
	FeedRuleMode           string   `json:"feed_rule_mode,omitempty"`
	FeedMediaMode          string   `json:"feed_media_mode,omitempty"`
	FeedMediaFailure       string   `json:"feed_media_failure,omitempty"`
	FeedReplyMode          string   `json:"feed_reply_mode,omitempty"`
	FeedReplyPrompt        *string  `json:"feed_reply_prompt,omitempty"`
	FeedJudgeModelID       string   `json:"feed_judge_model_id,omitempty"`
	FeedTranslationModelID string   `json:"feed_translation_model_id,omitempty"`
	FeedDelivery           string   `json:"feed_delivery,omitempty"`
	FeedTopicPoolSize      int      `json:"feed_topic_pool_size,omitempty"`
	// FeedSources 让编辑框读得回多来源订阅的完整名单，只有 feed_url 的话
	// 一打开就只剩第一个来源，保存等于把其余的人删掉。
	FeedSources         []rssWatchSourcePayload `json:"feed_sources,omitempty"`
	LastFeedItemID      string                  `json:"last_feed_item_id,omitempty"`
	LastFeedPublishedAt time.Time               `json:"last_feed_published_at,omitempty"`
	// Trigger* 只在事件触发任务上有值：条件摘要、动作、已触发次数和到期时间。
	Trigger             string    `json:"trigger,omitempty"`
	TriggerAction       string    `json:"trigger_action,omitempty"`
	TriggerRepeat       bool      `json:"trigger_repeat,omitempty"`
	TriggerFireCount    int       `json:"trigger_fire_count,omitempty"`
	TriggerExpiresAt    time.Time `json:"trigger_expires_at,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	ConsumesQuota       bool      `json:"consumes_quota"`
	NotificationEnabled bool      `json:"notification_enabled,omitempty"`
	// 响应必须和请求用同一个形状：存储层的 ReminderDeliveryTarget 只有 group_id/user_id，
	// 没有 destination，直接回给前端会让编辑框读不出通知对象类型，一打开全是空行。
	NotificationTargets []repositoryWatchTargetPayload `json:"notification_targets,omitempty"`
}

type pluginTaskRunner interface {
	RunPluginTask(context.Context, assistant.PluginTask) (assistant.PluginTaskResult, error)
}

var groupTestOneBotReadActions = map[string]struct{}{
	"get_version_info":      {},
	"get_login_info":        {},
	"get_stranger_info":     {},
	"get_group_list":        {},
	"get_group_member_info": {},
	"get_group_member_list": {},
	"get_group_msg_history": {},
	"get_forward_msg":       {},
	"get_group_file_url":    {},
	"get_file":              {},
	"get_image":             {},
	"get_msg":               {},
}

func (h *BotHandler) listGroupTestFiles(c *gin.Context) {
	groupID := strings.TrimSpace(c.Query("group_id"))
	parsedGroupID, err := strconv.ParseInt(groupID, 10, 64)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_files", fmt.Errorf("valid group_id is required"), groupID, nil)
		return
	}
	result, err := h.runtime.CallOneBotAPI(c.Request.Context(), "get_group_root_files", map[string]any{"group_id": parsedGroupID})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_files", err, groupID, map[string]any{"group_id": groupID})
		return
	}
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "result": result})
}

func (h *BotHandler) uploadGroupTestFile(c *gin.Context) {
	var payload groupTestUploadFilePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_upload_file", err, "", nil)
		return
	}
	groupID := strings.TrimSpace(payload.GroupID)
	file := strings.TrimSpace(payload.File)
	name := strings.TrimSpace(payload.Name)
	parsedGroupID, err := strconv.ParseInt(groupID, 10, 64)
	if err != nil || file == "" || name == "" {
		h.writeError(c, http.StatusBadRequest, "group_test_upload_file", fmt.Errorf("valid group_id, file and name are required"), groupID, nil)
		return
	}
	uploadSource := file
	if h.localMedia != nil {
		if sharedURL, ok := h.localMedia.Share(file, 10*time.Minute); ok {
			uploadSource = sharedURL
		}
	}
	result, err := h.runtime.CallOneBotAPI(c.Request.Context(), "upload_group_file", map[string]any{
		"group_id": parsedGroupID,
		"file":     uploadSource,
		"name":     name,
	})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_upload_file", err, groupID, map[string]any{"group_id": groupID, "name": name})
		return
	}
	recordRequestOperation(c, h.logs, "group_test_upload_file", "群测试文件已上传", groupID, map[string]any{"group_id": groupID, "name": name})
	c.JSON(http.StatusOK, gin.H{"group_id": groupID, "name": name, "result": result})
}

func (h *BotHandler) autoInfo(c *gin.Context) {
	status := h.runtime.Status()
	profileID := botProfileScope(c)
	info := botAutoInfoResponse{
		BotAccount: strings.TrimSpace(status.Channel.SelfID),
		AvatarURL:  h.consoleAvatarURL(avatarKindMember, profileID, status.Channel.SelfID),
	}
	if data, err := h.runtime.CallOneBotAPI(c.Request.Context(), "get_login_info", map[string]any{}); err == nil {
		if userID := firstNonEmptyWebUI(stringFromAnyWebUI(data["user_id"]), stringFromAnyWebUI(data["self_id"])); userID != "" {
			info.BotAccount = userID
			info.AvatarURL = h.consoleAvatarURL(avatarKindMember, profileID, userID)
		}
		info.Nickname = firstNonEmptyWebUI(stringFromAnyWebUI(data["nickname"]), stringFromAnyWebUI(data["user_name"]), stringFromAnyWebUI(data["name"]))
	}
	if info.BotAccount != "" && info.Nickname == "" {
		if data, err := h.runtime.CallOneBotAPI(c.Request.Context(), "get_stranger_info", map[string]any{"user_id": oneBotIDParam(info.BotAccount), "no_cache": true}); err == nil {
			info.Nickname = firstNonEmptyWebUI(stringFromAnyWebUI(data["nickname"]), stringFromAnyWebUI(data["user_name"]), stringFromAnyWebUI(data["name"]))
		}
	}
	if data, err := h.runtime.CallOneBotAPI(c.Request.Context(), "get_group_list", map[string]any{"no_cache": true}); err == nil {
		info.Groups = autoGroupsFromOneBotData(data)
	}
	for _, event := range status.RecentEvents {
		if info.RecentGroupID == "" && strings.TrimSpace(event.GroupID) != "" {
			info.RecentGroupID = strings.TrimSpace(event.GroupID)
		}
		if info.RecentUserID == "" && strings.TrimSpace(event.UserID) != "" && strings.TrimSpace(event.UserID) != info.BotAccount {
			info.RecentUserID = strings.TrimSpace(event.UserID)
		}
		if info.RecentGroupID != "" && info.RecentUserID != "" {
			break
		}
	}
	c.JSON(http.StatusOK, info)
}

func autoGroupsFromOneBotData(data map[string]any) []botAutoGroupInfo {
	for _, key := range []string{"items", "list", "groups"} {
		if groups := autoGroupsFromAny(data[key]); len(groups) > 0 {
			return groups
		}
	}
	if groups := autoGroupsFromAny(data["data"]); len(groups) > 0 {
		return groups
	}
	return autoGroupsFromAny(data)
}

func autoGroupsFromAny(value any) []botAutoGroupInfo {
	switch typed := value.(type) {
	case []any:
		groups := make([]botAutoGroupInfo, 0, len(typed))
		for _, item := range typed {
			if group := autoGroupFromAny(item); group.GroupID != "" {
				groups = append(groups, group)
			}
		}
		return groups
	case []map[string]any:
		groups := make([]botAutoGroupInfo, 0, len(typed))
		for _, item := range typed {
			if group := autoGroupFromMap(item); group.GroupID != "" {
				groups = append(groups, group)
			}
		}
		return groups
	case map[string]any:
		if group := autoGroupFromMap(typed); group.GroupID != "" {
			return []botAutoGroupInfo{group}
		}
	}
	return nil
}

func autoGroupFromAny(value any) botAutoGroupInfo {
	if item, ok := value.(map[string]any); ok {
		return autoGroupFromMap(item)
	}
	return botAutoGroupInfo{}
}

func autoGroupFromMap(item map[string]any) botAutoGroupInfo {
	groupID := firstNonEmptyWebUI(stringFromAnyWebUI(item["group_id"]), stringFromAnyWebUI(item["id"]))
	return botAutoGroupInfo{
		GroupID:         groupID,
		ExternalGroupID: assistant.ExternalGroupIDFromData(item, groupID),
		GroupName:       firstNonEmptyWebUI(stringFromAnyWebUI(item["group_name"]), stringFromAnyWebUI(item["name"])),
		MemberCount:     intFromAnyWebUI(item["member_count"]),
		MaxMemberCount:  intFromAnyWebUI(item["max_member_count"]),
	}
}

func (h *BotHandler) callGroupTestOneBot(c *gin.Context) {
	var payload groupTestOneBotPayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_onebot", err, "", nil)
		return
	}
	action := strings.TrimSpace(payload.Action)
	if _, ok := groupTestOneBotReadActions[action]; !ok {
		h.writeError(c, http.StatusBadRequest, "group_test_onebot", fmt.Errorf("OneBot action %q is not allowed", action), action, nil)
		return
	}
	if payload.Params == nil {
		payload.Params = map[string]any{}
	}
	result, err := h.runtime.CallOneBotAPI(c.Request.Context(), action, payload.Params)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_onebot", err, action, nil)
		return
	}
	c.JSON(http.StatusOK, gin.H{"action": action, "result": result})
}

func (h *BotHandler) listTasks(c *gin.Context) {
	if h.sqlite == nil {
		h.writeError(c, http.StatusServiceUnavailable, "tasks_list", fmt.Errorf("task store is unavailable"), "", nil)
		return
	}
	items, _, err := h.sqlite.LoadReminders(c.Request.Context())
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "tasks_list", err, "", nil)
		return
	}
	// 列表和单条详情必须走同一个映射：手抄两份的结果是列表悄悄漏字段——Star 的
	// 通知模式、阈值和里程碑就是这么丢的，编辑框读列表，一打开全是默认值，再一保存
	// 把真配置覆盖掉。
	out := make([]botTaskPayload, 0, len(items))
	for _, item := range items {
		out = append(out, botTaskFromReminder(item))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	c.JSON(http.StatusOK, botTasksResponse{Items: out})
}

func (h *BotHandler) createRepositoryWatch(c *gin.Context) {
	manager, ok := h.runtime.(repositoryWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "repository_watch_create", fmt.Errorf("repository watch runtime is unavailable"), "", nil)
		return
	}
	var payload repositoryWatchCreatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_create", err, "", nil)
		return
	}
	profile, err := h.repositoryWatchProfile(payload.ProfileID)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_create", err, payload.Repository, nil)
		return
	}
	destination := strings.ToLower(strings.TrimSpace(payload.Destination))
	if destination == "" {
		destination = "private"
	}
	if destination != "private" && destination != "group" {
		h.writeError(c, http.StatusBadRequest, "repository_watch_create", fmt.Errorf("destination 必须是 private 或 group"), payload.Repository, nil)
		return
	}
	targets, err := h.subscriptionTargets(payload.NotificationTargets, profile)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_create", err, payload.Repository, nil)
		return
	}
	notificationEnabled := payload.NotificationEnabled == nil || *payload.NotificationEnabled
	if len(targets) == 0 && (notificationEnabled || strings.TrimSpace(payload.GroupID) != "" || strings.TrimSpace(payload.UserID) != "") {
		groupID, userID := "", ""
		if destination == "group" {
			groupID = strings.TrimSpace(payload.GroupID)
		} else {
			userID = strings.TrimSpace(payload.UserID)
		}
		if groupID == "" && userID == "" {
			h.writeError(c, http.StatusBadRequest, "repository_watch_create", fmt.Errorf("启用通知时至少填写一个群聊或私聊发送对象"), payload.Repository, nil)
			return
		}
		targets = []assistant.ReminderDeliveryTarget{{Platform: profile.Platform, ProfileID: profile.ID, ContextNamespace: strings.TrimSpace(profile.ID), GroupID: groupID, UserID: userID}}
	}
	groupID, userID := "", ""
	if len(targets) > 0 {
		groupID, userID = targets[0].GroupID, targets[0].UserID
	}
	interval := time.Duration(payload.IntervalSeconds) * time.Second
	item, err := manager.CreateRepositoryWatch(c.Request.Context(), assistant.RepositoryWatchCreateInput{
		Repository: payload.Repository, Branch: payload.Branch, Interval: interval,
		WatchCommits: payload.WatchCommits, WatchPullRequests: payload.WatchPullRequests,
		WatchIssues: payload.WatchIssues, WatchReleases: payload.WatchReleases, WatchStars: payload.WatchStars,
		WatchPullRequestEvents: payload.PullRequestEvents, WatchIssueEvents: payload.IssueEvents,
		WatchReleaseKinds: payload.ReleaseKinds,
		BlockedUsers:      payload.BlockedUsers,
		StarNotifyMode:    payload.StarNotifyMode, StarNotifyThreshold: payload.StarNotifyThreshold, StarNotifyMilestones: payload.StarNotifyMilestones,
		DisplayName: payload.DisplayName, Mask: payload.Mask,
		Platform: profile.Platform, ProfileID: profile.ID, OwnerID: "webui:" + strings.TrimSpace(profile.ID), UserID: userID, GroupID: groupID,
		ContextNamespace:    strings.TrimSpace(profile.ID),
		NotificationEnabled: notificationEnabled, NotificationTargets: targets,
	})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_create", err, payload.Repository, nil)
		return
	}
	recordRequestOperation(c, h.logs, "repository_watch_create", "仓库更新订阅已创建", item.ID, map[string]any{"repository": item.Repository, "profile_id": item.ProfileID, "group_id": item.GroupID})
	c.JSON(http.StatusCreated, botTaskFromReminder(item))
}

func (h *BotHandler) updateRepositoryWatch(c *gin.Context) {
	manager, ok := h.runtime.(repositoryWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "repository_watch_update", fmt.Errorf("repository watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	var payload repositoryWatchUpdatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_update", err, c.Param("id"), nil)
		return
	}
	ownerID, err := h.repositoryWatchOwner(c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusNotFound, "repository_watch_update", err, c.Param("id"), nil)
		return
	}
	destination := strings.ToLower(strings.TrimSpace(payload.Destination))
	deliveryRequested := strings.TrimSpace(payload.ProfileID) != "" || destination != "" || strings.TrimSpace(payload.GroupID) != "" || strings.TrimSpace(payload.UserID) != "" || payload.NotificationEnabled != nil || payload.NotificationTargets != nil
	updateInput := assistant.RepositoryWatchUpdateInput{
		Repository: payload.Repository, Interval: time.Duration(payload.IntervalSeconds) * time.Second,
		WatchCommits: payload.WatchCommits, WatchPullRequests: payload.WatchPullRequests,
		WatchIssues: payload.WatchIssues, WatchReleases: payload.WatchReleases, WatchStars: payload.WatchStars,
		WatchPullRequestEvents: payload.PullRequestEvents, WatchIssueEvents: payload.IssueEvents,
		WatchReleaseKinds: payload.ReleaseKinds,
		BlockedUsers:      payload.BlockedUsers,
		StarNotifyMode:    payload.StarNotifyMode, StarNotifyThreshold: payload.StarNotifyThreshold, StarNotifyMilestones: payload.StarNotifyMilestones,
		DisplayName: payload.DisplayName, Mask: payload.Mask,
	}
	if deliveryRequested {
		profile, profileErr := h.repositoryWatchProfile(payload.ProfileID)
		if profileErr != nil {
			h.writeError(c, http.StatusBadRequest, "repository_watch_update", profileErr, c.Param("id"), nil)
			return
		}
		targets, err := h.subscriptionTargets(payload.NotificationTargets, profile)
		if err != nil {
			h.writeError(c, http.StatusBadRequest, "repository_watch_update", err, c.Param("id"), nil)
			return
		}
		if len(targets) == 0 && payload.NotificationEnabled != nil && *payload.NotificationEnabled {
			h.writeError(c, http.StatusBadRequest, "repository_watch_update", fmt.Errorf("启用通知时至少填写一个群聊或私聊对象"), c.Param("id"), nil)
			return
		}
		if len(targets) > 0 {
			destination = "targets"
		}
		if payload.NotificationEnabled != nil && !*payload.NotificationEnabled && len(targets) == 0 {
			destination = "none"
		}
		if destination != "private" && destination != "group" && destination != "targets" && destination != "none" {
			h.writeError(c, http.StatusBadRequest, "repository_watch_update", fmt.Errorf("destination 必须是 private 或 group"), c.Param("id"), nil)
			return
		}
		groupID, userID := "", ""
		if destination == "none" {
			// Notification is intentionally disabled; retain no primary target.
		} else if destination == "targets" {
			profile.Platform, profile.ID = targets[0].Platform, targets[0].ProfileID
			groupID, userID = targets[0].GroupID, targets[0].UserID
		} else if destination == "group" {
			groupID = strings.TrimSpace(payload.GroupID)
			if groupID == "" {
				h.writeError(c, http.StatusBadRequest, "repository_watch_update", fmt.Errorf("群聊通知必须填写群号或 Chat ID"), c.Param("id"), nil)
				return
			}
		} else {
			userID = strings.TrimSpace(payload.UserID)
			if userID == "" {
				h.writeError(c, http.StatusBadRequest, "repository_watch_update", fmt.Errorf("私聊通知必须填写发送对象 ID"), c.Param("id"), nil)
				return
			}
		}
		updateInput.Delivery = true
		updateInput.Platform = profile.Platform
		updateInput.ProfileID = profile.ID
		updateInput.ContextNamespace = strings.TrimSpace(profile.ID)
		updateInput.OwnerID = "webui:" + strings.TrimSpace(profile.ID)
		updateInput.GroupID = groupID
		updateInput.UserID = userID
		updateInput.NotificationEnabled = payload.NotificationEnabled
		updateInput.NotificationTargets = targets
	}
	var branch *string
	if payload.Branch != nil {
		value := strings.TrimSpace(*payload.Branch)
		branch = &value
	}
	updateInput.Branch = branch
	item, err := manager.UpdateRepositoryWatch(c.Request.Context(), ownerID, c.Param("id"), updateInput)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_update", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "repository_watch_update", "仓库更新订阅已更新", item.ID, map[string]any{"repository": item.Repository})
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) cancelRepositoryWatch(c *gin.Context) {
	manager, ok := h.runtime.(repositoryWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "repository_watch_cancel", fmt.Errorf("repository watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.repositoryWatchOwner(c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusNotFound, "repository_watch_cancel", err, c.Param("id"), nil)
		return
	}
	item, err := manager.CancelRepositoryWatch(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_cancel", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "repository_watch_cancel", "仓库更新订阅已取消", item.ID, nil)
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) runRepositoryWatch(c *gin.Context) {
	manager, ok := h.runtime.(repositoryWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "repository_watch_run", fmt.Errorf("repository watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.repositoryWatchOwner(c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusNotFound, "repository_watch_run", err, c.Param("id"), nil)
		return
	}
	item, err := manager.RunRepositoryWatchNow(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "repository_watch_run", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "repository_watch_run", "仓库更新订阅已安排立即检查", item.ID, map[string]any{"repository": item.Repository})
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) deleteRepositoryWatch(c *gin.Context) {
	manager, ok := h.runtime.(repositoryWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "repository_watch_delete", fmt.Errorf("repository watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.repositoryWatchOwner(c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusNotFound, "repository_watch_delete", err, c.Param("id"), nil)
		return
	}
	removed, err := manager.DeleteRepositoryWatch(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "repository_watch_delete", err, c.Param("id"), nil)
		return
	}
	if !removed {
		h.writeError(c, http.StatusNotFound, "repository_watch_delete", fmt.Errorf("仓库更新订阅不存在"), c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "repository_watch_delete", "仓库更新订阅已删除", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}

func (h *BotHandler) createRSSWatch(c *gin.Context) {
	manager, ok := h.runtime.(rssWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "rss_watch_create", fmt.Errorf("rss watch runtime is unavailable"), "", nil)
		return
	}
	var payload rssWatchCreatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_create", err, "", nil)
		return
	}
	profile, err := h.repositoryWatchProfile(payload.ProfileID)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_create", err, payload.FeedURL, nil)
		return
	}
	targets, err := h.subscriptionTargets(payload.NotificationTargets, profile)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_create", err, "", nil)
		return
	}
	if len(targets) > 0 {
		payload.GroupID, payload.UserID = targets[0].GroupID, targets[0].UserID
		payload.Destination = "private"
		if payload.GroupID != "" {
			payload.Destination = "group"
		}
	}
	destination := strings.ToLower(strings.TrimSpace(payload.Destination))
	if destination == "" {
		destination = "private"
	}
	if destination != "private" && destination != "group" {
		h.writeError(c, http.StatusBadRequest, "rss_watch_create", fmt.Errorf("destination 必须是 private 或 group"), payload.FeedURL, nil)
		return
	}
	groupID, userID := "", ""
	if destination == "group" {
		groupID = strings.TrimSpace(payload.GroupID)
		if groupID == "" {
			h.writeError(c, http.StatusBadRequest, "rss_watch_create", fmt.Errorf("群聊通知必须填写群号或 Chat ID"), payload.FeedURL, nil)
			return
		}
	} else {
		userID = strings.TrimSpace(payload.UserID)
		if userID == "" {
			h.writeError(c, http.StatusBadRequest, "rss_watch_create", fmt.Errorf("私聊通知必须填写发送对象 ID"), payload.FeedURL, nil)
			return
		}
	}
	item, err := manager.CreateRSSWatch(c.Request.Context(), assistant.RSSWatchCreateInput{
		NotificationTargets: targets,
		FeedURL:             payload.FeedURL, TwitterHandle: payload.TwitterHandle,
		FeedURLs: payload.FeedURLs, TwitterHandles: payload.TwitterHandles, MediaMode: payload.MediaMode, ReplyPrompt: payload.ReplyPrompt, ReplyMode: payload.ReplyMode, JudgeModelID: payload.JudgeModelID, TranslationModelID: payload.TranslationModelID, MediaFailure: payload.MediaFailure, RuleMode: payload.RuleMode, JudgePrompt: payload.JudgePrompt, Delivery: payload.Delivery,
		Interval: time.Duration(payload.IntervalSeconds) * time.Second, Platform: profile.Platform, ProfileID: profile.ID,
		OwnerID: "webui:" + strings.TrimSpace(profile.ID), GroupID: groupID, UserID: userID,
		ContextNamespace: strings.TrimSpace(profile.ID),
	})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_create", err, firstNonEmptyWeb(payload.TwitterHandle, payload.FeedURL), nil)
		return
	}
	recordRequestOperation(c, h.logs, "rss_watch_create", "RSS 订阅已创建", item.ID, map[string]any{"feed_url": item.FeedURL, "profile_id": item.ProfileID})
	c.JSON(http.StatusCreated, botTaskFromReminder(item))
}

// resolveRSSWatchSource 识别订阅表单里粘贴的链接：推特、B 站或网站首页，网页会去
// 找它声明的 Feed。只识别不保存，保存仍走创建接口。
func (h *BotHandler) resolveRSSWatchSource(c *gin.Context) {
	resolver, ok := h.runtime.(rssWatchSourceResolver)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "rss_watch_resolve", fmt.Errorf("rss watch runtime is unavailable"), "", nil)
		return
	}
	var payload struct {
		Input     string `json:"input"`
		ProfileID string `json:"profile_id"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_resolve", err, "", nil)
		return
	}
	resolved, err := resolver.ResolveRSSWatchSource(c.Request.Context(), payload.ProfileID, payload.Input)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_resolve", err, "", nil)
		return
	}
	c.JSON(http.StatusOK, resolved)
}

func (h *BotHandler) updateRSSWatch(c *gin.Context) {
	manager, ok := h.runtime.(rssWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "rss_watch_update", fmt.Errorf("rss watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	var payload rssWatchUpdatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_update", err, c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindRSSWatch, "RSS 订阅")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "rss_watch_update", err, c.Param("id"), nil)
		return
	}
	var targets *[]assistant.ReminderDeliveryTarget
	if payload.NotificationTargets != nil {
		values, err := h.subscriptionTargets(*payload.NotificationTargets, assistant.BotConfig{})
		if err != nil || len(values) == 0 {
			if err == nil {
				err = fmt.Errorf("至少配置一个通知目标")
			}
			h.writeError(c, http.StatusBadRequest, "rss_watch_update", err, c.Param("id"), nil)
			return
		}
		targets = &values
	}
	item, err := manager.UpdateRSSWatch(c.Request.Context(), ownerID, c.Param("id"), assistant.RSSWatchUpdateInput{
		NotificationTargets: targets,
		FeedURL:             payload.FeedURL, TwitterHandle: payload.TwitterHandle,
		FeedURLs: payload.FeedURLs, TwitterHandles: payload.TwitterHandles, MediaMode: payload.MediaMode, ReplyPrompt: payload.ReplyPrompt, ReplyMode: payload.ReplyMode, JudgeModelID: payload.JudgeModelID, TranslationModelID: payload.TranslationModelID, MediaFailure: payload.MediaFailure, RuleMode: payload.RuleMode, JudgePrompt: payload.JudgePrompt, Delivery: payload.Delivery,
		Interval: time.Duration(payload.IntervalSeconds) * time.Second,
	})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_update", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "rss_watch_update", "RSS 订阅已更新", item.ID, map[string]any{"feed_url": item.FeedURL})
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) cancelRSSWatch(c *gin.Context) {
	manager, ok := h.runtime.(rssWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "rss_watch_cancel", fmt.Errorf("rss watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindRSSWatch, "RSS 订阅")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "rss_watch_cancel", err, c.Param("id"), nil)
		return
	}
	item, err := manager.CancelRSSWatch(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "rss_watch_cancel", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "rss_watch_cancel", "RSS 订阅已取消", item.ID, nil)
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) deleteRSSWatch(c *gin.Context) {
	manager, ok := h.runtime.(rssWatchRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "rss_watch_delete", fmt.Errorf("rss watch runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindRSSWatch, "RSS 订阅")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "rss_watch_delete", err, c.Param("id"), nil)
		return
	}
	removed, err := manager.DeleteRSSWatch(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "rss_watch_delete", err, c.Param("id"), nil)
		return
	}
	if !removed {
		h.writeError(c, http.StatusNotFound, "rss_watch_delete", fmt.Errorf("RSS 订阅不存在"), c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "rss_watch_delete", "RSS 订阅已删除", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}

// 周期查询在聊天里创建；WebUI 能改它的前置检查命令，也能恢复因凭证失效被自动暂停的任务。
type scheduleCheckCommandPayload struct {
	CheckCommand string `json:"check_command"`
}

func (h *BotHandler) updateSchedule(c *gin.Context) {
	manager, ok := h.runtime.(scheduleRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "schedule_update", fmt.Errorf("schedule runtime is unavailable"), c.Param("id"), nil)
		return
	}
	var payload scheduleCheckCommandPayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "schedule_update", err, c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindQuery, "周期查询")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "schedule_update", err, c.Param("id"), nil)
		return
	}
	item, err := manager.UpdateScheduledQueryCheckCommand(ownerID, c.Param("id"), payload.CheckCommand)
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "schedule_update", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "schedule_update", "周期查询的前置检查命令已更新", item.ID, nil)
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) resumeSchedule(c *gin.Context) {
	manager, ok := h.runtime.(scheduleRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "schedule_resume", fmt.Errorf("schedule runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindQuery, "周期查询")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "schedule_resume", err, c.Param("id"), nil)
		return
	}
	item, err := manager.ResumeScheduledQuery(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "schedule_resume", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "schedule_resume", "周期查询已恢复", item.ID, nil)
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

// 事件触发任务只能在聊天里创建（条件要从对话里理解出来），WebUI 负责看和收。
func (h *BotHandler) cancelEventTrigger(c *gin.Context) {
	manager, ok := h.runtime.(eventTriggerRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "event_trigger_cancel", fmt.Errorf("event trigger runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindEventTrigger, "触发任务")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "event_trigger_cancel", err, c.Param("id"), nil)
		return
	}
	item, err := manager.CancelEventTrigger(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "event_trigger_cancel", err, c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "event_trigger_cancel", "触发任务已取消", item.ID, nil)
	c.JSON(http.StatusOK, botTaskFromReminder(item))
}

func (h *BotHandler) deleteEventTrigger(c *gin.Context) {
	manager, ok := h.runtime.(eventTriggerRuntime)
	if !ok {
		h.writeError(c, http.StatusServiceUnavailable, "event_trigger_delete", fmt.Errorf("event trigger runtime is unavailable"), c.Param("id"), nil)
		return
	}
	ownerID, err := h.taskOwner(c.Param("id"), assistant.ReminderKindEventTrigger, "触发任务")
	if err != nil {
		h.writeError(c, http.StatusNotFound, "event_trigger_delete", err, c.Param("id"), nil)
		return
	}
	removed, err := manager.DeleteEventTrigger(ownerID, c.Param("id"))
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "event_trigger_delete", err, c.Param("id"), nil)
		return
	}
	if !removed {
		h.writeError(c, http.StatusNotFound, "event_trigger_delete", fmt.Errorf("触发任务不存在"), c.Param("id"), nil)
		return
	}
	recordRequestOperation(c, h.logs, "event_trigger_delete", "触发任务已删除", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}

func firstNonEmptyWeb(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (h *BotHandler) repositoryWatchProfile(profileID string) (assistant.BotConfig, error) {
	set := h.profiles.Profiles().WithDefaults()
	profileID = strings.TrimSpace(profileID)
	if profileID == "" && len(set.Profiles) == 1 {
		profileID = set.Profiles[0].ID
	}
	for _, profile := range set.Profiles {
		if profile.ID == profileID {
			return profile.WithDefaults(), nil
		}
	}
	return assistant.BotConfig{}, fmt.Errorf("机器人配置 %s 不存在", profileID)
}

func (h *BotHandler) repositoryWatchOwner(id string) (string, error) {
	return h.taskOwner(id, assistant.ReminderKindRepositoryWatch, "仓库更新订阅")
}

func (h *BotHandler) taskOwner(id string, kind assistant.ReminderKind, label string) (string, error) {
	if h.sqlite == nil {
		return "", fmt.Errorf("task store is unavailable")
	}
	items, _, err := h.sqlite.LoadReminders(h.ctx)
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.ID == strings.TrimSpace(id) && item.Kind == kind {
			return item.OwnerID, nil
		}
	}
	return "", fmt.Errorf("%s %s 不存在", label, id)
}

func botTaskFromReminder(item assistant.Reminder) botTaskPayload {
	payload := botTaskPayloadFromReminder(item)
	if spec, ok := assistant.EventTriggerSpec(item); ok {
		payload.Trigger = assistant.EventTriggerSummary(item)
		payload.TriggerAction = spec.Action
		payload.TriggerRepeat = spec.Repeat
		payload.TriggerFireCount = spec.FireCount
		payload.TriggerExpiresAt = spec.ExpiresAt
	}
	return payload
}

func botTaskPayloadFromReminder(item assistant.Reminder) botTaskPayload {
	return botTaskPayload{
		ID: item.ID, Kind: botTaskKind(item), Platform: item.Platform, ProfileID: item.ProfileID,
		OwnerID: item.OwnerID, GroupID: item.GroupID, UserID: item.UserID, Message: item.Message, RunQuery: item.RunQuery,
		Status: botTaskStatus(item), TriggerAt: item.TriggerAt, IntervalSeconds: item.IntervalSeconds, IntervalMonths: item.IntervalMonths,
		ScheduleRule: assistant.ScheduleRuleLabel(item),
		LastRunAt:    item.LastRunAt, CancelledAt: item.CancelledAt, LastError: item.LastError,
		ConsecutiveFailures: item.ConsecutiveFailures, PendingDelivery: strings.TrimSpace(item.PendingDelivery) != "",
		PendingSince: item.PendingSince, CheckCommand: item.CheckCommand, PausedAt: item.PausedAt, PauseReason: item.PauseReason,
		Repository: item.Repository, RepositoryBranch: item.RepositoryBranch,
		RepositoryDisplayName: item.RepositoryDisplayName, RepositoryMask: item.RepositoryMask, RepositoryPrivate: item.RepositoryPrivate,
		RepositoryMasked: assistant.RepositoryWatchMasked(item),
		WatchCommits:     item.WatchCommits, WatchPullRequests: item.WatchPullRequests,
		WatchIssues: item.WatchIssues, WatchReleases: item.WatchReleases, WatchStars: item.WatchStars,
		PullRequestEvents: assistant.EffectiveRepositoryWatchPullRequestEvents(item.WatchPullRequestEvents),
		IssueEvents:       assistant.EffectiveRepositoryWatchIssueEvents(item.WatchIssueEvents),
		ReleaseKinds:      assistant.EffectiveRepositoryWatchReleaseKinds(item.WatchReleaseKinds),
		BlockedUsers:      append([]string{}, item.BlockedUsers...),
		StarNotifyMode:    item.StarNotifyMode, StarNotifyThreshold: item.StarNotifyThreshold, StarNotifyMilestones: append([]int(nil), item.StarNotifyMilestones...),
		LastCommitSHA: item.LastCommitSHA, LastPullRequestCursor: item.LastPullRequestCursor,
		LastIssueCursor: item.LastIssueCursor, LastReleaseTag: item.LastReleaseTag, LastStarCount: item.LastStarCount, LastNotifiedStarCount: item.LastNotifiedStarCount,
		CreatedAt: item.CreatedAt, ConsumesQuota: taskConsumesQuota(item),
		FeedURL: item.FeedURL, FeedSource: item.FeedSource, FeedHandle: item.FeedHandle,
		FeedMediaMode: item.FeedMediaMode, FeedReplyPrompt: item.FeedReplyPrompt, FeedReplyMode: item.FeedReplyMode, FeedJudgeModelID: item.FeedJudgeModelID, FeedTranslationModelID: item.FeedTranslationModelID, FeedMediaFailure: item.FeedMediaFailure, FeedRuleMode: item.FeedRuleMode, FeedJudgePrompt: item.FeedJudgePrompt, FeedDelivery: item.FeedDelivery, FeedTopicPoolSize: assistant.RSSTopicPoolSize(item, time.Now()), LastFeedItemID: item.LastFeedItemID, LastFeedPublishedAt: item.LastFeedPublishedAt,
		FeedSources:         rssWatchSourcesForWeb(item),
		NotificationEnabled: item.NotificationEnabled, NotificationTargets: reminderDeliveryTargetsForWeb(item),
	}
}

// rssWatchSourcesForWeb 把订阅的来源列表转成前端形状。老记录没有来源列表，
// assistant.ReminderFeedSources 会按单来源字段回落，这里不用另外兼容。
func rssWatchSourcesForWeb(item assistant.Reminder) []rssWatchSourcePayload {
	if item.Kind != assistant.ReminderKindRSSWatch {
		return nil
	}
	stored := assistant.ReminderFeedSources(item)
	if len(stored) == 0 {
		return nil
	}
	sources := make([]rssWatchSourcePayload, 0, len(stored))
	for _, source := range stored {
		sources = append(sources, rssWatchSourcePayload{FeedURL: source.FeedURL, Source: source.Source, Handle: source.Handle, Name: source.Name})
	}
	return sources
}

func reminderDeliveryTargetsForWeb(item assistant.Reminder) []repositoryWatchTargetPayload {
	stored := assistant.ReminderDeliveryTargets(item.NotificationTargetsJSON)
	if len(stored) == 0 {
		return nil
	}
	targets := make([]repositoryWatchTargetPayload, 0, len(stored))
	for _, target := range stored {
		// destination 由实际填了哪个 ID 反推，存储层不额外记一份，避免两处不一致。
		if groupID := strings.TrimSpace(target.GroupID); groupID != "" {
			targets = append(targets, repositoryWatchTargetPayload{ProfileID: target.ProfileID, Platform: target.Platform, Destination: "group", GroupID: groupID})
			continue
		}
		if userID := strings.TrimSpace(target.UserID); userID != "" {
			targets = append(targets, repositoryWatchTargetPayload{ProfileID: target.ProfileID, Platform: target.Platform, Destination: "private", UserID: userID})
		}
	}
	return targets
}

func repositoryWatchTargetsFromPayload(values []repositoryWatchTargetPayload, profile assistant.BotConfig) []assistant.ReminderDeliveryTarget {
	targets := make([]assistant.ReminderDeliveryTarget, 0, len(values))
	for _, value := range values {
		destination := strings.ToLower(strings.TrimSpace(value.Destination))
		target := assistant.ReminderDeliveryTarget{Platform: profile.Platform, ProfileID: profile.ID, ContextNamespace: strings.TrimSpace(profile.ID)}
		if destination == "group" {
			target.GroupID = strings.TrimSpace(value.GroupID)
		} else {
			target.UserID = strings.TrimSpace(value.UserID)
		}
		if target.GroupID != "" || target.UserID != "" {
			targets = append(targets, target)
		}
	}
	return targets
}

func botTaskKind(item assistant.Reminder) string {
	// 事件触发任务没有触发时间，落到默认分支会被当成一次性提醒，列表上显示成「已使用」的空提醒。
	if item.Kind == assistant.ReminderKindEventTrigger {
		return string(assistant.ReminderKindEventTrigger)
	}
	if item.Kind == assistant.ReminderKindRSSWatch && item.IntervalSeconds > 0 {
		return "rss_watch"
	}
	if item.Kind == assistant.ReminderKindRepositoryWatch && item.IntervalSeconds > 0 {
		return "repository_watch"
	}
	if item.Kind == assistant.ReminderKindQuery && item.IntervalSeconds > 0 {
		return "schedule"
	}
	return "reminder"
}

func botTaskStatus(item assistant.Reminder) string {
	if item.Kind == assistant.ReminderKindEventTrigger {
		return assistant.EventTriggerStatus(item)
	}
	if !item.CancelledAt.IsZero() {
		return "cancelled"
	}
	if !item.PausedAt.IsZero() {
		return "paused"
	}
	if item.ConsecutiveFailures > 0 {
		return "retrying"
	}
	if (item.Kind == assistant.ReminderKindQuery || item.Kind == assistant.ReminderKindRepositoryWatch || item.Kind == assistant.ReminderKindRSSWatch) && item.IntervalSeconds > 0 {
		return "active"
	}
	if !item.LastRunAt.IsZero() {
		return "used"
	}
	return "active"
}

func taskConsumesQuota(item assistant.Reminder) bool {
	if item.Kind == assistant.ReminderKindEventTrigger {
		return assistant.EventTriggerConsumesQuota(item)
	}
	if item.Kind == assistant.ReminderKindRepositoryWatch {
		return false
	}
	if item.Kind == assistant.ReminderKindRSSWatch {
		return !strings.HasPrefix(item.OwnerID, "webui") && item.CancelledAt.IsZero()
	}
	if item.Kind == assistant.ReminderKindQuery && item.IntervalSeconds > 0 {
		return item.CancelledAt.IsZero()
	}
	return item.LastRunAt.IsZero() && item.CancelledAt.IsZero()
}

func (h *BotHandler) recallGroupTestMessage(c *gin.Context) {
	var payload groupTestRecallPayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_recall", err, "", nil)
		return
	}
	messageID := strings.TrimSpace(payload.MessageID)
	if messageID == "" {
		h.writeError(c, http.StatusBadRequest, "group_test_recall", fmt.Errorf("message_id is required"), "", nil)
		return
	}
	result, err := h.runtime.CallOneBotAPI(c.Request.Context(), "delete_msg", map[string]any{"message_id": oneBotIDParam(messageID)})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_recall", err, messageID, map[string]any{"message_id": messageID})
		return
	}
	recordRequestOperation(c, h.logs, "group_test_recall", "群测试消息已撤回", messageID, map[string]any{"message_id": messageID})
	c.JSON(http.StatusOK, groupTestRecallResponse{MessageID: messageID, Recalled: true, Result: result})
}

func (h *BotHandler) parseGroupTestFile(c *gin.Context) {
	var payload groupTestFilePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_file", err, "", nil)
		return
	}
	groupID := strings.TrimSpace(payload.GroupID)
	fileID := strings.TrimSpace(payload.FileID)
	name := strings.TrimSpace(payload.Name)
	localPath := strings.TrimSpace(payload.LocalPath)
	if name == "" || (localPath == "" && (groupID == "" || fileID == "")) {
		h.writeError(c, http.StatusBadRequest, "group_test_file", fmt.Errorf("name and either local_path or group_id plus file_id are required"), groupID, nil)
		return
	}
	if localPath != "" && !filepath.IsAbs(localPath) {
		h.writeError(c, http.StatusBadRequest, "group_test_file", fmt.Errorf("local_path must be absolute"), name, nil)
		return
	}
	if groupID != "" {
		if _, err := strconv.ParseInt(groupID, 10, 64); err != nil {
			h.writeError(c, http.StatusBadRequest, "group_test_file", fmt.Errorf("invalid group_id %q", groupID), groupID, nil)
			return
		}
	}
	segmentData := map[string]string{
		"name":    name,
		"file_id": fileID,
		"busid":   strings.TrimSpace(payload.BusID),
	}
	if localPath != "" {
		segmentData["path"] = localPath
	}
	logTarget := fileID
	if logTarget == "" {
		logTarget = name
	}
	testCfg := h.runtime.ProfileConfig(botProfileScope(c))
	plugin := assistant.NewFileParserPlugin(nil)
	resp, err := plugin.Handle(c.Request.Context(), assistant.PluginRequest{
		Channel: runtimeAPICallChannel{runtime: h.runtime},
		// 带上当前 profile 身份：MultiChannel 只有在单 binding 时才会兜底，
		// 多机器人下裸事件会因为找不到通道而直接失败。
		Event: assistant.MessageEvent{
			Kind:      assistant.EventKindGroup,
			GroupID:   groupID,
			Platform:  testCfg.Platform,
			ProfileID: testCfg.ID,
			Segments:  []assistant.MessageSegment{{Type: "file", Data: segmentData}},
		},
		Text: "群文件解析测试",
	})
	if err != nil {
		h.writeError(c, http.StatusBadRequest, "group_test_file", err, logTarget, map[string]any{"group_id": groupID, "file_id": fileID})
		return
	}
	if resp == nil {
		h.writeError(c, http.StatusBadRequest, "group_test_file", fmt.Errorf("file parser returned no result"), logTarget, map[string]any{"group_id": groupID, "file_id": fileID})
		return
	}
	contextText := strings.TrimSpace(resp.Context)
	if contextText == "" && len(resp.Tasks) > 0 {
		runner, ok := h.runtime.(pluginTaskRunner)
		if !ok {
			h.writeError(c, http.StatusServiceUnavailable, "group_test_file", fmt.Errorf("plugin task runner is unavailable"), logTarget, map[string]any{"group_id": groupID, "file_id": fileID})
			return
		}
		results := make([]string, 0, len(resp.Tasks))
		for _, task := range resp.Tasks {
			result, taskErr := runner.RunPluginTask(c.Request.Context(), task)
			if taskErr != nil {
				h.writeError(c, http.StatusBadRequest, "group_test_file", taskErr, logTarget, map[string]any{"group_id": groupID, "file_id": fileID})
				return
			}
			if text := strings.TrimSpace(result.Reply); text != "" {
				results = append(results, text)
			}
		}
		contextText = strings.Join(results, "\n\n")
	}
	if contextText == "" {
		h.writeError(c, http.StatusBadRequest, "group_test_file", fmt.Errorf("file parser returned no result"), logTarget, map[string]any{"group_id": groupID, "file_id": fileID})
		return
	}
	recordRequestOperation(c, h.logs, "group_test_file", "群文件解析测试完成", logTarget, map[string]any{"group_id": groupID, "file_id": fileID, "name": name})
	c.JSON(http.StatusOK, groupTestFileResponse{GroupID: groupID, FileID: fileID, Name: name, Context: contextText})
}

func oneBotIDParam(value string) any {
	value = strings.TrimSpace(value)
	if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
		return parsed
	}
	return value
}

func firstNonEmptyWebUI(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func stringFromAnyWebUI(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return strings.TrimSpace(typed.String())
	case int:
		return strconv.Itoa(typed)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint:
		return strconv.FormatUint(uint64(typed), 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func intFromAnyWebUI(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case uint:
		return int(typed)
	case uint64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return int(parsed)
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(typed))
		return parsed
	default:
		return 0
	}
}

type runtimeAPICallChannel struct {
	runtime BotRuntime
}

func (c runtimeAPICallChannel) Connect(context.Context, assistant.EventHandler) error { return nil }
func (c runtimeAPICallChannel) Send(context.Context, assistant.OutgoingMessage) error { return nil }
func (c runtimeAPICallChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	return c.runtime.CallOneBotAPI(ctx, action, params)
}
func (c runtimeAPICallChannel) Status() assistant.ChannelStatus { return c.runtime.Status().Channel }
func (c runtimeAPICallChannel) Close() error                    { return nil }
