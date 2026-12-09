// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

type dianaTasksTool struct {
	runtime *Runtime
	event   MessageEvent
}

type dianaTasksResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action"`
	Scope   string `json:"scope,omitempty"`
	Message string `json:"message"`
	// Items 是提醒、事件触发任务和周期订阅；kind 不含 schedule 时不出现。
	Items []dianaTask `json:"items,omitempty"`
	// Background 是当前会话的后台任务（生图、视频、子任务、后台调研），新的在前。
	Background []dianaBackgroundTaskItem `json:"background,omitempty"`
	// BackgroundBefore 非零表示还有更早的，下一页带 kind=background、before 填它。
	BackgroundBefore int64 `json:"background_next_before,omitempty"`
	// ToolCalls 是当前会话之前实际执行过的工具调用，新的在前。
	ToolCalls       []dianaToolCallItem `json:"tool_calls,omitempty"`
	ToolCallsBefore int64               `json:"tool_calls_next_before,omitempty"`
}

type dianaBackgroundTaskItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Request string `json:"request,omitempty"`
	Phase   string `json:"phase"`
	// Active 表示任务此刻还在运行时里排队或运行。落库记录没结束却不 active 的，是
	// 进程重启或异常中断留下的，不会再完成。
	Active     bool       `json:"active"`
	Completed  int        `json:"completed,omitempty"`
	Total      int        `json:"total,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	Error      string     `json:"error,omitempty"`
	MessageID  string     `json:"message_id,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type dianaToolCallItem struct {
	ID   int64  `json:"id"`
	Tool string `json:"tool"`
	// Input 是当时的参数；InputHidden 表示这个工具当前发言者用不了，参数不给看。
	Input       json.RawMessage `json:"input,omitempty"`
	InputHidden bool            `json:"input_hidden,omitempty"`
	Failed      bool            `json:"failed,omitempty"`
	Error       string          `json:"error,omitempty"`
	MessageID   string          `json:"message_id,omitempty"`
	UserID      string          `json:"user_id,omitempty"`
	DurationMS  int64           `json:"duration_ms"`
	CreatedAt   time.Time       `json:"created_at"`
}

const (
	tasksKindAll        = "all"
	tasksKindSchedule   = "schedule"
	tasksKindBackground = "background"
	tasksKindToolCalls  = "tool_calls"
	tasksDefaultPage    = 20
	tasksMaxPage        = 100
)

type dianaTask struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	OwnerID string `json:"owner_id"`
	GroupID string `json:"group_id,omitempty"`
	UserID  string `json:"user_id,omitempty"`
	Message string `json:"message"`
	// RunQuery 表示这条一次性提醒到点会执行 Message 里的事，而不是原样念出来。
	RunQuery bool   `json:"run_query,omitempty"`
	Status   string `json:"status"`
	// HeldBySafeMode 表示机器人在安全模式，这条任务往当前会话以外投递，到点暂停发送；
	// 任务保留，切回标准模式后恢复。
	HeldBySafeMode bool      `json:"held_by_safe_mode,omitempty"`
	TriggerAt      time.Time `json:"trigger_at"`
	Interval       string    `json:"interval,omitempty"`
	// Trigger 是事件触发任务的条件摘要，其他种类为空。
	Trigger               string    `json:"trigger,omitempty"`
	LastRunAt             time.Time `json:"last_run_at,omitempty"`
	CancelledAt           time.Time `json:"cancelled_at,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	ConsecutiveFailures   int       `json:"consecutive_failures,omitempty"`
	PendingDelivery       bool      `json:"pending_delivery,omitempty"`
	Repository            string    `json:"repository,omitempty"`
	RepositoryBranch      string    `json:"repository_branch,omitempty"`
	WatchCommits          bool      `json:"watch_commits,omitempty"`
	WatchPullRequests     bool      `json:"watch_pull_requests,omitempty"`
	PullRequestEvents     []string  `json:"watch_pull_request_events"`
	IssueEvents           []string  `json:"watch_issue_events"`
	WatchIssues           bool      `json:"watch_issues,omitempty"`
	WatchReleases         bool      `json:"watch_releases,omitempty"`
	ReleaseKinds          []string  `json:"watch_release_kinds"`
	BlockedUsers          []string  `json:"blocked_users"`
	WatchStars            bool      `json:"watch_stars,omitempty"`
	StarNotifyMode        string    `json:"star_notify_mode,omitempty"`
	StarNotifyThreshold   int       `json:"star_notify_threshold,omitempty"`
	StarNotifyMilestones  []int     `json:"star_notify_milestones,omitempty"`
	LastCommitSHA         string    `json:"last_commit_sha,omitempty"`
	LastPullRequestCursor string    `json:"last_pull_request_cursor,omitempty"`
	LastReleaseTag        string    `json:"last_release_tag,omitempty"`
	LastStarCount         int       `json:"last_star_count,omitempty"`
	LastNotifiedStarCount int       `json:"last_notified_star_count,omitempty"`
	// FeedSources 是多来源订阅盯的全部账号或 Feed；单来源时和 feed_url 一致。
	FeedSources            []string  `json:"feed_sources,omitempty"`
	FeedURL                string    `json:"feed_url,omitempty"`
	FeedSource             string    `json:"feed_source,omitempty"`
	FeedHandle             string    `json:"feed_handle,omitempty"`
	FeedJudgePrompt        string    `json:"feed_judge_prompt,omitempty"`
	FeedRuleMode           string    `json:"feed_rule_mode,omitempty"`
	FeedMediaMode          string    `json:"feed_media_mode,omitempty"`
	FeedMediaFailure       string    `json:"feed_media_failure,omitempty"`
	FeedReplyMode          string    `json:"feed_reply_mode,omitempty"`
	FeedReplyPrompt        *string   `json:"feed_reply_prompt,omitempty"`
	FeedJudgeModelID       string    `json:"feed_judge_model_id,omitempty"`
	FeedTranslationModelID string    `json:"feed_translation_model_id,omitempty"`
	LastFeedItemID         string    `json:"last_feed_item_id,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
	ConsumesQuota          bool      `json:"consumes_quota"`
}

func newDianaTasksTool(runtime *Runtime, event MessageEvent) *dianaTasksTool {
	return &dianaTasksTool{runtime: runtime, event: event}
}

func (t *dianaTasksTool) Name() string {
	return "tasks"
}

// 「不要分别去查」留着：用户问全部任务时，模型会挨个调 reminder、subscription、
// event_trigger 的 list，三轮还容易漏掉一类。
//
// 后台任务和工具调用 11-23 加进来：工具调用不跨轮，下一轮看不到上一轮调过什么，
// 「图画好没」「刚才按什么画的」「你搜了什么」只能凭回复正文猜。
func (t *dianaTasksTool) CatalogDescription() string {
	return "一次查全提醒/订阅、当前会话后台任务（生图/视频/子任务进度与失败原因）及之前执行过的工具调用；问进度或确认上轮搜了/画了什么时先查"
}

func (t *dianaTasksTool) Description() string {
	return `查任务和之前做过的事，一次列全：提醒、事件触发任务和周期订阅（含状态和额度占用）；当前会话的后台任务（生图、视频、子任务、后台调研：在跑的、排队的、已结束的，含当时的请求、进度和失败原因）；当前会话之前实际执行过的工具调用（工具名、参数、成败，不含结果）。用户问“我有哪些任务/提醒/订阅”“图画好没”“刚才按什么画的、搜了什么”，或你要接着上一轮的图和查询做、确认上一轮到底调没调时用它，别凭聊天记录猜，也不要分别去查。之前的工具结果不在这里，要现在的数据就重新调。`
}

func (t *dianaTasksTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":      toolEnumParam("固定 list", "list"),
		"kind":           toolEnumParam("all 全部（默认）；schedule 提醒和订阅；background 后台任务；tool_calls 工具调用", tasksKindAll, tasksKindSchedule, tasksKindBackground, tasksKindToolCalls),
		"scope":          toolEnumParam("提醒和订阅：mine 只看自己（默认）；all 所有用户，仅主人", "mine", "all"),
		"target_user_id": toolStringParam("提醒和订阅：查指定用户，仅主人"),
		"tool":           toolStringParam("工具调用：只看这个工具，如 image、web_search"),
		"limit":          toolIntParam(fmt.Sprintf("后台任务、工具调用每页条数，默认 %d", tasksDefaultPage), 1, tasksMaxPage),
		"before":         toolIntParam("翻到更早一页：kind 填 background 或 tool_calls，这里填上一页的 background_next_before 或 tool_calls_next_before", 1, math.MaxInt32),
	})
}

func (t *dianaTasksTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("当前未启用任务存储")
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	if operation == "" {
		operation = "list"
	}
	if operation != "list" {
		return "", fmt.Errorf("operation 必须是 list")
	}
	kind := strings.ToLower(strings.TrimSpace(configToolString(input, "kind")))
	if kind == "" {
		kind = tasksKindAll
	}
	switch kind {
	case tasksKindAll, tasksKindSchedule, tasksKindBackground, tasksKindToolCalls:
	default:
		return "", fmt.Errorf("kind 必须是 all、schedule、background 或 tool_calls")
	}
	before := int64(intFromAny(input["before"]))
	if before > 0 && kind != tasksKindBackground && kind != tasksKindToolCalls {
		return "", fmt.Errorf("before 要和 kind=background 或 kind=tool_calls 一起用")
	}
	limit := intFromAny(input["limit"])
	if limit <= 0 {
		limit = tasksDefaultPage
	}
	limit = min(limit, tasksMaxPage)
	result := dianaTasksResult{OK: true, Action: "listed"}
	var counts []string
	// kind=all 时没开提醒存储就跳过这一类，后台任务和工具调用照查。
	if kind == tasksKindSchedule || (kind == tasksKindAll && t.runtime.reminders != nil) {
		scope, items, err := t.listSchedules(ctx, input)
		if err != nil {
			return "", err
		}
		result.Scope, result.Items = scope, items
		counts = append(counts, fmt.Sprintf("%d 个提醒和订阅", len(items)))
	}
	if kind == tasksKindAll || kind == tasksKindBackground {
		items, next, err := t.listBackground(ctx, before, limit)
		if err != nil {
			return "", err
		}
		result.Background, result.BackgroundBefore = items, next
		counts = append(counts, fmt.Sprintf("%d 个后台任务", len(items)))
	}
	if kind == tasksKindAll || kind == tasksKindToolCalls {
		items, next, err := t.listToolCalls(ctx, strings.TrimSpace(configToolString(input, "tool")), before, limit)
		if err != nil {
			return "", err
		}
		result.ToolCalls, result.ToolCallsBefore = items, next
		counts = append(counts, fmt.Sprintf("%d 次工具调用", len(items)))
	}
	result.Message = "已读取 " + strings.Join(counts, "、") + "。"
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// listSchedules 列提醒、事件触发任务和周期订阅。
func (t *dianaTasksTool) listSchedules(ctx context.Context, input map[string]any) (string, []dianaTask, error) {
	if t.runtime.reminders == nil {
		return "", nil, fmt.Errorf("当前未启用任务存储")
	}
	scope := strings.ToLower(strings.TrimSpace(configToolString(input, "scope")))
	if scope == "" {
		scope = "mine"
	}
	if scope != "mine" && scope != "all" {
		return "", nil, fmt.Errorf("scope 必须是 mine 或 all")
	}
	requester := t.runtime.relationshipPolicy(ctx, t.event)
	targetID := normalizeRelationshipUserID(configToolString(input, "target_user_id"))
	if configToolString(input, "target_user_id") != "" && targetID == "" {
		return "", nil, fmt.Errorf("target_user_id 必须是有效账号")
	}
	if scope == "all" && !requester.Owner {
		return "", nil, fmt.Errorf("只有主人可以查询所有用户的提醒和订阅")
	}
	if targetID != "" && targetID != t.event.UserID && !requester.Owner {
		return "", nil, fmt.Errorf("只有主人可以查询其他用户的提醒和订阅")
	}
	if targetID != "" {
		scope = "target:" + targetID
	}

	t.runtime.reminderMu.Lock()
	stored := t.runtime.reminders.Reminders()
	t.runtime.reminderMu.Unlock()
	// 查别人的（全部或指定用户）只能查这台机器人名下的：主人权限是按机器人给的，
	// 同一个 Runtime 里另一台机器人的用户和订阅不归这位主人管。查自己的不按机器人
	// 过滤，和额度的统计口径保持一致。
	crossUser := scope == "all" || (targetID != "" && targetID != t.event.UserID)
	holds := t.runtime.safeModeHoldChecker()
	now := time.Now()
	items := make([]dianaTask, 0, len(stored))
	for _, item := range stored {
		if crossUser && !t.runtime.sameProfileAsEvent(item.ProfileID, t.event) {
			continue
		}
		if scope == "mine" && item.OwnerID != t.event.UserID {
			continue
		}
		if targetID != "" && item.OwnerID != targetID {
			continue
		}
		task := taskForTool(item)
		task.HeldBySafeMode = reminderStillPending(item, now) && holds(item)
		items = append(items, task)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.Before(items[j].CreatedAt)
		}
		return items[i].ID < items[j].ID
	})
	return scope, items, nil
}

// taskCanonicalOperation 给提醒和订阅按操作拦截用，和工具自己的换算一致：add 算
// create、edit 算 update、remove 算 delete、check 算 run，defaultOp 是工具对空
// operation 的缺省。
//
// 建、改、立即执行的任务投递到的不是当前会话时，名字加上 _elsewhere：那是一条定时往
// 别人私聊或别的群发消息的通道，周期查询还会在那边跑一轮 Agent。判断规则：
//   - create：私聊里 target_user_id 指向别人算别处；群里建的任务投递回当前群，
//     target_user_id 只决定@谁、算谁的额度，不算别处；
//   - update / run：target_user_id 指向别人，或者按 id 找到的那条已有任务投递到当前会话
//     以外（别的群、别人的私聊、WebUI 配的投递目标、别的机器人），都算别处——改的是
//     发往那边的话，立即执行就是现在往那边发。
//
// cancel / delete 不分别处：它们只会让任务少发，不会往外发新东西；按 id 碰到别的
// 机器人的任务由各工具的归属检查挡住（见 taskOfOtherBot）。
func (r *Runtime) taskCanonicalOperation(event MessageEvent, input map[string]any, defaultOp string) string {
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	if operation == "" {
		operation = defaultOp
	}
	switch operation {
	case "add":
		operation = "create"
	case "edit":
		operation = "update"
	case "remove":
		operation = "delete"
	case "check":
		operation = "run"
	case "pause":
		operation = "cancel"
	}
	switch operation {
	case "create":
		if taskTargetsElsewhere(event, input, false) {
			return operation + "_elsewhere"
		}
	case "update", "run":
		if taskTargetsElsewhere(event, input, true) {
			return operation + "_elsewhere"
		}
		if item, ok := r.taskByID(configToolString(input, "id")); ok && r.taskDeliversOutsideConversation(item, event) {
			return operation + "_elsewhere"
		}
	}
	return operation
}

func taskTargetsElsewhere(event MessageEvent, input map[string]any, anyConversation bool) bool {
	raw := stripAccountIDMarkup(configToolString(input, "target_user_id"))
	if raw == "" {
		return false
	}
	// 按账号原文比，非数字账号（QQ 官方 openid 等）也比得出来，见 sameAccountID。
	if sameAccountID(raw, event.UserID) {
		return false
	}
	return anyConversation || strings.TrimSpace(event.GroupID) == ""
}

// taskByID 按 id 取任务记录，不做任何归属判断。
func (r *Runtime) taskByID(id string) (Reminder, bool) {
	id = strings.TrimSpace(id)
	if r == nil || r.reminders == nil || id == "" {
		return Reminder{}, false
	}
	r.reminderMu.Lock()
	items := r.reminders.Reminders()
	r.reminderMu.Unlock()
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return Reminder{}, false
}

// sameBotAsEvent 判断记录是不是这条消息所属机器人的。ID 相同直接算；否则按
// sameProfileAsEvent 认旧号和单机器人时的空 ID。
//
// 没有机器人 ID 的是多机器人之前的旧记录，分不出归谁，按这台机器人的算：不然多机器人
// 部署里这些旧任务在对话里谁都改不了、删不掉。
func (r *Runtime) sameBotAsEvent(profileID string, event MessageEvent) bool {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || profileID == strings.TrimSpace(event.ProfileID) {
		return true
	}
	return r.sameProfileAsEvent(profileID, event)
}

// taskOfOtherBot 报告这个 id 是不是别的机器人名下的任务。改、取消、删除、立即执行都
// 先过这一关，不管什么模式：几台机器人共用一个 Runtime 时，任务按归属人匹配会让 A 的
// 主人按 id 改到 B 的任务（两台机器人主人是同一个号时尤其如此）。
func (r *Runtime) taskOfOtherBot(id string, event MessageEvent) bool {
	item, ok := r.taskByID(id)
	return ok && !r.sameBotAsEvent(item.ProfileID, event)
}

// taskDeliversOutsideConversation 报告一条已有任务是不是投递到当前会话以外：别的机器人、
// 别的群、别人的私聊，或者 WebUI 配的投递目标里有一个不是当前会话。
func (r *Runtime) taskDeliversOutsideConversation(item Reminder, event MessageEvent) bool {
	if !r.sameBotAsEvent(item.ProfileID, event) {
		return true
	}
	for _, target := range decodeReminderDeliveryTargets(item.NotificationTargetsJSON) {
		if profile := strings.TrimSpace(target.ProfileID); profile != "" && !r.sameBotAsEvent(profile, event) {
			return true
		}
		if !deliveryTargetIsConversation(target.GroupID, target.UserID, event) {
			return true
		}
	}
	return !deliveryTargetIsConversation(item.GroupID, item.UserID, event)
}

func deliveryTargetIsConversation(groupID, userID string, event MessageEvent) bool {
	if group := strings.TrimSpace(groupID); group != "" {
		return group == strings.TrimSpace(event.GroupID)
	}
	return strings.TrimSpace(event.GroupID) == "" && sameAccountID(userID, event.UserID)
}

func taskTargetUserID(ctx context.Context, runtime *Runtime, event MessageEvent, input map[string]any) (string, error) {
	raw := strings.TrimSpace(configToolString(input, "target_user_id"))
	if raw == "" {
		return strings.TrimSpace(event.UserID), nil
	}
	targetID := normalizeRelationshipUserID(raw)
	if targetID == "" {
		return "", fmt.Errorf("target_user_id 必须是有效账号")
	}
	if targetID != strings.TrimSpace(event.UserID) && !runtime.relationshipPolicy(ctx, event).Owner {
		return "", fmt.Errorf("只有主人可以管理其他用户的提醒和订阅")
	}
	return targetID, nil
}

func taskForTool(item Reminder) dianaTask {
	kind := "reminder"
	status := reminderStatus(item)
	consumesQuota := item.LastRunAt.IsZero() && item.CancelledAt.IsZero()
	interval := ""
	trigger := ""
	if spec, ok := EventTriggerSpec(item); ok {
		kind = string(ReminderKindEventTrigger)
		status = eventTriggerStatus(item, spec)
		consumesQuota = eventTriggerArmed(item, spec, time.Now())
		trigger = eventTriggerSummary(item, spec)
	} else if reminderIsRecurring(item) {
		kind = "schedule"
		if reminderIsRepositoryWatch(item) {
			kind = "repository_watch"
			consumesQuota = false
		} else if reminderIsRSSWatch(item) {
			kind = "rss_watch"
			consumesQuota = !strings.HasPrefix(item.OwnerID, "webui") && item.CancelledAt.IsZero()
		} else {
			consumesQuota = item.CancelledAt.IsZero()
		}
		status = scheduleStatus(item)
		interval = reminderScheduleInterval(item).String()
		if label := scheduleRuleLabel(item); label != "" {
			interval += "（" + label + "）"
		}
	}
	return dianaTask{
		ID:                    item.ID,
		Kind:                  kind,
		OwnerID:               item.OwnerID,
		GroupID:               item.GroupID,
		UserID:                item.UserID,
		Message:               item.Message,
		RunQuery:              item.RunQuery,
		Status:                status,
		TriggerAt:             item.TriggerAt,
		Interval:              interval,
		Trigger:               trigger,
		LastRunAt:             item.LastRunAt,
		CancelledAt:           item.CancelledAt,
		LastError:             item.LastError,
		ConsecutiveFailures:   item.ConsecutiveFailures,
		PendingDelivery:       strings.TrimSpace(item.PendingDelivery) != "",
		Repository:            item.Repository,
		RepositoryBranch:      item.RepositoryBranch,
		WatchCommits:          item.WatchCommits,
		WatchPullRequests:     item.WatchPullRequests,
		PullRequestEvents:     EffectiveRepositoryWatchPullRequestEvents(item.WatchPullRequestEvents),
		IssueEvents:           EffectiveRepositoryWatchIssueEvents(item.WatchIssueEvents),
		WatchIssues:           item.WatchIssues,
		WatchReleases:         item.WatchReleases,
		ReleaseKinds:          EffectiveRepositoryWatchReleaseKinds(item.WatchReleaseKinds),
		BlockedUsers:          append([]string{}, item.BlockedUsers...),
		WatchStars:            item.WatchStars,
		StarNotifyMode:        item.StarNotifyMode,
		StarNotifyThreshold:   item.StarNotifyThreshold,
		StarNotifyMilestones:  append([]int(nil), item.StarNotifyMilestones...),
		LastCommitSHA:         item.LastCommitSHA,
		LastPullRequestCursor: item.LastPullRequestCursor,
		LastReleaseTag:        item.LastReleaseTag,
		LastStarCount:         item.LastStarCount,
		LastNotifiedStarCount: item.LastNotifiedStarCount,
		FeedSources:           rssWatchSourceLabels(item),
		FeedURL:               secretmask.URLs(item.FeedURL),
		FeedSource:            item.FeedSource,
		FeedHandle:            item.FeedHandle,
		FeedMediaMode:         item.FeedMediaMode, FeedReplyPrompt: item.FeedReplyPrompt, FeedReplyMode: item.FeedReplyMode, FeedJudgeModelID: item.FeedJudgeModelID, FeedTranslationModelID: item.FeedTranslationModelID, FeedMediaFailure: item.FeedMediaFailure, FeedRuleMode: item.FeedRuleMode, FeedJudgePrompt: item.FeedJudgePrompt,
		LastFeedItemID: item.LastFeedItemID,
		CreatedAt:      item.CreatedAt,
		ConsumesQuota:  consumesQuota,
	}
}
