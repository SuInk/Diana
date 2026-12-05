// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	minimumScheduleInterval   = 1 * time.Minute
	maximumScheduleInterval   = 365 * 24 * time.Hour
	maximumScheduleMonths     = 12
	maximumScheduleQueryRunes = 2000
)

type dianaScheduleTool struct {
	runtime *Runtime
	event   MessageEvent
}

type dianaScheduleResult struct {
	OK       bool            `json:"ok"`
	Action   string          `json:"action"`
	Message  string          `json:"message,omitempty"`
	Schedule *dianaSchedule  `json:"schedule,omitempty"`
	Items    []dianaSchedule `json:"items,omitempty"`
}

type dianaSchedule struct {
	ID       string `json:"id"`
	Query    string `json:"query"`
	Interval string `json:"interval"`
	// Rule 是按月重复时的日期规则说明，例如「每月最后一天」「每月第 1 个周一」。
	Rule                string    `json:"rule,omitempty"`
	NextRunAt           time.Time `json:"next_run_at"`
	LastRunAt           time.Time `json:"last_run_at,omitempty"`
	Status              string    `json:"status"`
	CancelledAt         time.Time `json:"cancelled_at,omitempty"`
	LastError           string    `json:"last_error,omitempty"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
	PendingDelivery     bool      `json:"pending_delivery,omitempty"`
	PendingSince        time.Time `json:"pending_since,omitempty"`
	CheckCommand        string    `json:"check_command,omitempty"`
	PausedAt            time.Time `json:"paused_at,omitempty"`
	PauseReason         string    `json:"pause_reason,omitempty"`
	GroupID             string    `json:"group_id,omitempty"`
	UserID              string    `json:"user_id,omitempty"`
}

func newDianaScheduleTool(runtime *Runtime, event MessageEvent) *dianaScheduleTool {
	return &dianaScheduleTool{runtime: runtime, event: event}
}

func (t *dianaScheduleTool) Name() string {
	return "schedule"
}

func (t *dianaScheduleTool) Description() string {
	return `管理周期任务：按固定间隔重复查询或提醒，如每天八点提醒。at 定首次时间，interval 定间隔。一次性提醒用 reminder。不要用 sleep 或后台进程代替。初识及以上可用。`
}

// InputSchema 声明参数契约。interval 的上下限直接引用校验用的同一份常量，
// 避免文案和校验代码各写一份数字然后漂移。
func (t *dianaScheduleTool) InputSchema() map[string]any {
	item := map[string]any{
		"interval":      toolStringParam(scheduleIntervalDescription),
		"query":         toolStringParam(scheduleQueryDescription),
		"check_command": toolStringParam(scheduleCheckCommandDescription),
		"at":            toolStringParam(scheduleAtDescription),
		"weekdays":      toolEnumArrayParam(scheduleWeekdaysDescription, scheduleWeekdayOrder...),
		"month_days":    toolIntArrayParam(scheduleMonthDaysDescription, -31, 31),
		"date":          toolStringParam("首次日期，系统换算：" + taskDateDescription),
		"time":          toolStringParam("每次触发时刻，可代替 at；" + taskTimeDescription),
		"weekday":       toolEnumParam(scheduleWeekdayDescription, scheduleWeekdayOrder...),
		"week":          toolIntParam(scheduleWeekDescription, -5, 5),
	}
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("cancel 停止并保留记录，delete 彻底删除，resume 恢复已暂停的",
			"create", "list", "update", "cancel", "resume", "delete"),
		"interval":      item["interval"],
		"query":         item["query"],
		"check_command": item["check_command"],
		"at":            item["at"],
		"weekdays":      item["weekdays"],
		"month_days":    item["month_days"],
		"date":          item["date"],
		"time":          item["time"],
		"weekday":       item["weekday"],
		"week":          item["week"],
		"items": toolItemsParam("create 批量创建，最多 "+itoa(maximumTasksPerToolCall)+" 项",
			maximumTasksPerToolCall, []string{"interval", "query"}, item),
		"id":             toolStringParam("订阅 ID，可用 list 查"),
		"target_user_id": toolStringParam("代管的目标用户，仅主人；占对方额度"),
	})
}

func (t *dianaScheduleTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana schedule: runtime is not configured")
	}
	// 按 id 改、取消、删除之前先认归属：别的机器人名下的任务一律按找不到处理，
	// 不管什么模式。见 taskOfOtherBot。
	if id := strings.TrimSpace(configToolString(input, "id")); id != "" && t.runtime.taskOfOtherBot(id, t.event) {
		return "", fmt.Errorf("没有找到任务 %s", id)
	}
	targetID, err := taskTargetUserID(context.Background(), t.runtime, t.event, input)
	if err != nil {
		return "", err
	}
	targetEvent := t.event
	targetEvent.UserID = targetID
	targetEvent.taskRequester = t.event.UserID
	// date/time 换算成首次触发的 at；落在过去的由订阅自己顺延到下一个周期，不报错。
	input, dateNotes, err := applyTaskDateTime(input, t.runtime.taskClockForEvent(t.event), false)
	if err != nil {
		return "", err
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	switch operation {
	case "create", "add":
		requests, err := parseScheduleCreateRequests(input)
		if err != nil {
			return "", err
		}
		for _, request := range requests {
			if request.CheckCommand != "" {
				if err := t.checkCommandAllowed(ctx); err != nil {
					return "", err
				}
				break
			}
		}
		items, err := t.runtime.addScheduledQueries(targetEvent, requests)
		if err != nil {
			return "", err
		}
		message := fmt.Sprintf("已创建并持久化 %d 个周期查询，将在到期后自动执行并发送到当前会话。", len(items))
		if len(items) < len(requests) {
			message = fmt.Sprintf("本次请求 %d 个周期查询，按剩余额度创建了 %d 个。", len(requests), len(items))
		}
		if len(dateNotes) > 0 {
			message += " 首次触发时间" + strings.Join(dateNotes, " ") + " 实际首次时间以 next_run_at 为准（已过去或不符合日期规则时会顺延）。"
		}
		result := dianaScheduleResult{
			OK:      true,
			Action:  "created",
			Message: message,
			Items:   make([]dianaSchedule, 0, len(items)),
		}
		for _, item := range items {
			result.Items = append(result.Items, *scheduleForTool(item))
		}
		if len(items) == 1 {
			result.Schedule = scheduleForTool(items[0])
		}
		return marshalDianaScheduleResult(result)
	case "list":
		items := t.runtime.scheduledQueries(targetID)
		result := make([]dianaSchedule, 0, len(items))
		for _, item := range items {
			// 查别人的只看这台机器人名下的，理由同提醒列表。
			if !sameAccountID(targetID, t.event.UserID) && !t.runtime.sameBotAsEvent(item.ProfileID, t.event) {
				continue
			}
			result = append(result, *scheduleForTool(item))
		}
		return marshalDianaScheduleResult(dianaScheduleResult{
			OK:      true,
			Action:  "listed",
			Message: fmt.Sprintf("当前共有 %d 个周期查询。", len(result)),
			Items:   result,
		})
	case "update", "edit":
		id := strings.TrimSpace(configToolString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("修改定时订阅时必须提供 id")
		}
		if command, present, _ := parseScheduleCheckCommand(input); present && command != "" {
			if err := t.checkCommandAllowed(ctx); err != nil {
				return "", err
			}
		}
		item, err := t.runtime.updateScheduledQuery(targetID, id, input)
		if err != nil {
			return "", err
		}
		message := "定时订阅已更新。"
		if !item.PausedAt.IsZero() {
			message += " 订阅仍处于暂停状态（" + item.PauseReason + "），确认问题修好后用 resume 恢复。"
		}
		return marshalDianaScheduleResult(dianaScheduleResult{
			OK:       true,
			Action:   "updated",
			Message:  strings.TrimSpace(message + " " + strings.Join(dateNotes, " ")),
			Schedule: scheduleForTool(item),
		})
	case "resume":
		id := strings.TrimSpace(configToolString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("恢复定时订阅时必须提供 id")
		}
		item, err := t.runtime.resumeScheduledQuery(targetID, id)
		if err != nil {
			return "", err
		}
		return marshalDianaScheduleResult(dianaScheduleResult{
			OK:       true,
			Action:   "resumed",
			Message:  "定时订阅已恢复，失败计数清零，按原周期继续执行。",
			Schedule: scheduleForTool(item),
		})
	case "cancel":
		id := strings.TrimSpace(configToolString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("取消定时订阅时必须提供 id")
		}
		item, err := t.runtime.cancelScheduledQuery(targetID, id)
		if err != nil {
			return "", err
		}
		return marshalDianaScheduleResult(dianaScheduleResult{
			OK:       true,
			Action:   "cancelled",
			Message:  "定时订阅已取消并释放额度，记录仍保留。",
			Schedule: scheduleForTool(item),
		})
	case "delete", "remove":
		id := strings.TrimSpace(configToolString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("删除定时订阅时必须提供 id")
		}
		removed, err := t.runtime.deleteScheduledQuery(targetID, id)
		if err != nil {
			return "", err
		}
		if !removed {
			return "", fmt.Errorf("没有找到属于目标用户的定时订阅 %s", id)
		}
		return marshalDianaScheduleResult(dianaScheduleResult{
			OK:      true,
			Action:  "deleted",
			Message: "定时订阅已删除。",
		})
	default:
		return "", fmt.Errorf("operation 必须是 create、list、update、cancel、resume 或 delete")
	}
}

// checkCommandAllowed 检查发起人能不能给任务设前置检查命令。检查命令到点在工作区
// 容器里跑，等于替发起人调了一次 bash，所以和 bash 工具同一道闸：工作区档位放行这个
// 人、不在安全模式、Docker 可用。
func (t *dianaScheduleTool) checkCommandAllowed(ctx context.Context) error {
	if t.runtime.boxExposed(t.event, t.runtime.relationshipPolicy(ctx, t.event).Owner) {
		return nil
	}
	return fmt.Errorf("前置检查命令要在工作区容器里跑，当前会话没有开放 bash（工作区没打开、只对主人开放或 Docker 不可用），不能设置 check_command")
}

// scheduleQueryDescription 是 query 参数的说明，schedule 和 subscription 两处共用。
// 周期提醒也走 query，说明里不能只写「查询」，否则模型会觉得「提醒睡觉」不属于这里。
const scheduleQueryDescription = "每次触发要做的事，一句完整指令：要查的写查询要求，纯提醒写提醒内容"

// scheduleIntervalDescription 是 interval 参数的说明，schedule 和 subscription 两处共用。
// 「月是 mo 不是 m」要留：每月写成 1m 会变成每分钟触发。按月混用
// 其他单位、超出上下限都由 parseScheduleInterval 返回具体原因。
var scheduleIntervalDescription = "重复间隔，如 1h、1d、1w、1mo、1y；月写 mo 不是 m，最短 " + formatDurationUnits(minimumScheduleInterval)

// scheduleCheckCommandDescription 是 check_command 参数的说明，schedule 和 subscription
// 两处共用。「接口出错别用 1」要留：最顺手的写法 curl -s | jq -e 会把鉴权失败的报错
// 正文判成「没轮到」，任务就此悄无声息地停在原地。
var scheduleCheckCommandDescription = "可选前置 bash 命令，到点先在本会话工作区跑、不调模型：退出 0 才执行并附上输出，" +
	itoa(scheduleCheckSkipExitCode) + " 跳过本轮，其他码或超 " + formatDurationUnits(scheduleCheckTimeout) +
	"算失败；接口或鉴权出错须用别的码（curl 加 -f）。适合分钟级轮询，update 填 " + scheduleCheckClearValue + " 清除"

// scheduleAtDescription 是 at 参数的说明，schedule 和 subscription 两处共用。
// 有固定时间点却不传 at，就会从「现在起过一个 interval」开始，每天八点的提醒变成
// 每天此刻；所以「固定时刻必传」要留着。已过去的时间按 interval 顺延，返回里会写明。
const scheduleAtDescription = "首次触发 RFC3339；固定时刻必传（可改用 date+time），省略则一个间隔后"

type scheduleCreateRequest struct {
	Interval calendarDuration
	Query    string
	// CheckCommand 是前置检查命令，空表示每次到点直接叫模型。
	CheckCommand string
	// FirstAt 是用户指定的首次触发时间，零值表示从现在起过一个 Interval。
	FirstAt time.Time
	// Rule 是按月重复时的日期规则，零值表示沿用起点那天的日子。
	Rule scheduleDayRule
}

func parseScheduleCreateRequests(input map[string]any) ([]scheduleCreateRequest, error) {
	batch, batched, err := toolBatchItems(input)
	if err != nil {
		return nil, err
	}
	if !batched {
		batch = []map[string]any{input}
	}
	requests := make([]scheduleCreateRequest, 0, len(batch))
	for index, item := range batch {
		interval, err := parseScheduleInterval(configToolString(item, "interval"))
		if err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		query := strings.TrimSpace(configToolString(item, "query"))
		if query == "" {
			return nil, fmt.Errorf("第 %d 个周期任务 query 不能为空", index+1)
		}
		if len([]rune(query)) > maximumScheduleQueryRunes {
			return nil, fmt.Errorf("第 %d 个周期任务 query 不能超过 %d 个字符", index+1, maximumScheduleQueryRunes)
		}
		firstAt, err := parseScheduleFirstAt(configToolString(item, "at"))
		if err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		rule, _, err := parseScheduleDayRule(item)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		if _, err := firstScheduleTrigger(firstAt, interval, rule, time.Now()); err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		checkCommand, _, err := parseScheduleCheckCommand(item)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		requests = append(requests, scheduleCreateRequest{Interval: interval, Query: query, CheckCommand: checkCommand, FirstAt: firstAt, Rule: rule})
	}
	return requests, nil
}

func parseScheduleInterval(raw string) (calendarDuration, error) {
	interval, err := parseDurationUnits(raw)
	if err != nil {
		return calendarDuration{}, fmt.Errorf("周期格式不正确：%w", err)
	}
	if err := validateScheduleInterval(interval); err != nil {
		return calendarDuration{}, err
	}
	return interval, nil
}

// validateScheduleInterval 校验周期：按月（年）重复的只能是整月，按日历排；其余是
// 固定长度。两种混在一起（1mo2d）没有清楚的日历含义，直接拒绝。
func validateScheduleInterval(interval calendarDuration) error {
	if interval.Months > 0 {
		if interval.Fixed != 0 {
			return fmt.Errorf("按月或按年重复时只写 mo/y，不要和 s/m/h/d/w 混用")
		}
		if interval.Months > maximumScheduleMonths {
			return fmt.Errorf("周期不能超过 1y")
		}
		return nil
	}
	if interval.Fixed < minimumScheduleInterval {
		return fmt.Errorf("周期不能短于 %s", formatDurationUnits(minimumScheduleInterval))
	}
	if interval.Fixed > maximumScheduleInterval {
		return fmt.Errorf("周期不能超过 1y")
	}
	return nil
}

// reminderScheduleInterval 读出一条周期任务的重复间隔：IntervalMonths 非零按日历月，
// 否则是 IntervalSeconds 的固定长度。
func reminderScheduleInterval(item Reminder) calendarDuration {
	if item.IntervalMonths > 0 {
		return calendarDuration{Months: item.IntervalMonths}
	}
	return calendarDuration{Fixed: time.Duration(item.IntervalSeconds) * time.Second}
}

// setReminderScheduleInterval 把间隔写回记录。按月的也写 IntervalSeconds（折算值）：
// 「IntervalSeconds > 0 就是周期任务」这条判断散在各处，WebUI 也靠它显示，不能让
// 按月的订阅在那里变成一次性提醒。
func setReminderScheduleInterval(item *Reminder, interval calendarDuration) {
	item.IntervalMonths = interval.Months
	item.IntervalSeconds = int64(interval.Approximate() / time.Second)
}

// scheduleIntervalSlotAfter 是 anchor 网格上第一个晚于 now 的格子，按月的走日历。
func scheduleIntervalSlotAfter(anchor time.Time, interval calendarDuration, now time.Time) time.Time {
	if interval.Months > 0 {
		return calendarSlotAfter(anchor, interval.Months, now)
	}
	return scheduleSlotAfter(anchor, interval.Fixed, now)
}

// parseScheduleFirstAt 解析首次触发时间，空串返回零值。
func parseScheduleFirstAt(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := parseReminderAt(raw)
	if err != nil {
		return time.Time{}, err
	}
	if limit := time.Now().AddDate(1, 0, 0); at.After(limit) {
		return time.Time{}, fmt.Errorf("首次触发时间不能晚于一年之后")
	}
	return at, nil
}

// firstScheduleTrigger 算新订阅第一次什么时候跑，也就是它的时间网格原点。没给 at
// 就是现在起过一个 interval；给了就对齐到 at，已经过去的顺延到网格上的下一个格子，
// 所以周日 23 点说「每周日 22 点」，第一次是下周日 22 点，而不是立刻补跑一次。
//
// 带日期规则时，at 只提供起始月份和时刻：第一次是 at 当月起、按规则落到的第一个
// 不早于 at 且晚于现在的日子，后续都以它为原点。
// scheduleStartIn 决定任务按哪个时区排期。起点自带的偏移和 location 在那一刻一致
// （date/time 换算出来的，或者模型按同一时区写的 at）就换进 location 并记下它的名字，
// 往后跨夏令时也按当地钟点走；不一致说明 at 是按别的时区写的，尊重它自带的偏移，
// 不记时区，按起点自己的偏移数日子。没给起点时按 location。
func scheduleStartIn(start time.Time, location *time.Location) (time.Time, string) {
	if start.IsZero() {
		return start, location.String()
	}
	_, given := start.Zone()
	if _, local := start.In(location).Zone(); local != given {
		return start, ""
	}
	return start.In(location), location.String()
}

func firstScheduleTrigger(firstAt time.Time, interval calendarDuration, rule scheduleDayRule, now time.Time) (time.Time, error) {
	if !rule.IsZero() {
		if err := checkRuleInterval(rule, interval); err != nil {
			return time.Time{}, err
		}
		if firstAt.IsZero() {
			return time.Time{}, fmt.Errorf("使用 weekdays、month_days 或 weekday 时必须传 at，指定从哪周/哪月开始和几点触发")
		}
		slot := ruleSlotAfter(firstAt, interval, rule, now, firstAt)
		if slot.IsZero() {
			return time.Time{}, fmt.Errorf("按这个规则在很长时间内都找不到符合的日子，请换一个规则")
		}
		return slot, nil
	}
	if firstAt.IsZero() {
		return interval.AddTo(now), nil
	}
	return scheduleIntervalSlotAfter(firstAt, interval, now), nil
}

func (r *Runtime) addScheduledQueries(event MessageEvent, requests []scheduleCreateRequest) ([]Reminder, error) {
	if r.reminders == nil {
		return nil, fmt.Errorf("当前未启用定时任务存储")
	}
	if len(requests) == 0 {
		return nil, fmt.Errorf("至少需要一个周期任务")
	}
	if len(requests) > maximumTasksPerToolCall {
		return nil, fmt.Errorf("一次最多创建 %d 个任务", maximumTasksPerToolCall)
	}
	policy := r.relationshipPolicy(context.Background(), event)
	limit := policy.personalScheduleLimit()
	// 规则按建任务时的时区数日子（发言者记过时区用他的），并记进任务里。取时区要读
	// 配置锁，放在拿提醒锁之前。
	location := r.taskClockForEvent(event).Location
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	remaining := limit - r.activeRecurringTaskCount(items, event)
	if remaining <= 0 {
		return nil, fmt.Errorf("当前最多可创建 %d 个定时订阅，额度已满", limit)
	}
	if len(requests) > remaining {
		requests = requests[:remaining]
	}
	now := time.Now().In(location)
	created := make([]Reminder, 0, len(requests))
	for index, request := range requests {
		query := strings.TrimSpace(request.Query)
		if err := validateScheduleInterval(request.Interval); err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务间隔无效：%w", index+1, err)
		}
		if query == "" || len([]rune(query)) > maximumScheduleQueryRunes {
			return nil, fmt.Errorf("第 %d 个周期任务 query 无效", index+1)
		}
		firstAt, timezone := scheduleStartIn(request.FirstAt, location)
		triggerAt, err := firstScheduleTrigger(firstAt, request.Interval, request.Rule, now)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个周期任务: %w", index+1, err)
		}
		reminder := Reminder{
			ID:               uuid.NewString()[:8],
			Kind:             ReminderKindQuery,
			Platform:         event.Platform,
			ProfileID:        event.ProfileID,
			ContextNamespace: event.ContextNamespace,
			OwnerID:          event.UserID,
			GroupID:          event.GroupID,
			UserID:           event.UserID,
			RequestedBy:      firstNonEmpty(event.taskRequester, event.UserID),
			Message:          query,
			CheckCommand:     strings.TrimSpace(request.CheckCommand),
			TriggerAt:        triggerAt,
			ScheduleAnchorAt: triggerAt,
			Timezone:         timezone,
			CreatedAt:        now,
		}
		setReminderScheduleInterval(&reminder, request.Interval)
		setReminderDayRule(&reminder, request.Rule)
		created = append(created, reminder)
	}
	if err := r.reminders.SaveReminders(append(items, created...)); err != nil {
		return nil, fmt.Errorf("保存定时订阅失败: %w", err)
	}
	return created, nil
}

func (r *Runtime) scheduledQueries(ownerID string) []Reminder {
	if r.reminders == nil {
		return nil
	}
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	out := make([]Reminder, 0, len(items))
	for _, item := range items {
		if reminderIsScheduledQuery(item) && item.OwnerID == ownerID {
			out = append(out, item)
		}
	}
	return out
}

func (r *Runtime) deleteScheduledQuery(ownerID string, id string) (bool, error) {
	if r.reminders == nil {
		return false, fmt.Errorf("当前未启用定时任务存储")
	}
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	next := make([]Reminder, 0, len(items))
	removed := false
	for _, item := range items {
		if reminderIsScheduledQuery(item) && item.OwnerID == ownerID && item.ID == id {
			removed = true
			continue
		}
		next = append(next, item)
	}
	if !removed {
		return false, nil
	}
	if err := r.reminders.SaveReminders(next); err != nil {
		return false, fmt.Errorf("删除定时订阅失败: %w", err)
	}
	return true, nil
}

func (r *Runtime) cancelScheduledQuery(ownerID string, id string) (Reminder, error) {
	if r.reminders == nil {
		return Reminder{}, fmt.Errorf("当前未启用定时任务存储")
	}
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	for index := range items {
		item := &items[index]
		if !reminderIsScheduledQuery(*item) || item.OwnerID != ownerID || item.ID != id {
			continue
		}
		if !item.CancelledAt.IsZero() {
			return Reminder{}, fmt.Errorf("定时订阅 %s 已经取消", id)
		}
		item.CancelledAt = time.Now()
		item.PendingDelivery = ""
		item.PendingSince = time.Time{}
		if err := r.reminders.SaveReminders(items); err != nil {
			return Reminder{}, fmt.Errorf("取消定时订阅失败: %w", err)
		}
		return *item, nil
	}
	return Reminder{}, fmt.Errorf("没有找到属于当前用户的定时订阅 %s", id)
}

func (r *Runtime) updateScheduledQuery(ownerID string, id string, input map[string]any) (Reminder, error) {
	if r.reminders == nil {
		return Reminder{}, fmt.Errorf("当前未启用定时任务存储")
	}
	rawInterval := strings.TrimSpace(configToolString(input, "interval"))
	query := strings.TrimSpace(configToolString(input, "query"))
	firstAt, err := parseScheduleFirstAt(configToolString(input, "at"))
	if err != nil {
		return Reminder{}, err
	}
	rule, rulePresent, err := parseScheduleDayRule(input)
	if err != nil {
		return Reminder{}, err
	}
	checkCommand, checkPresent, err := parseScheduleCheckCommand(input)
	if err != nil {
		return Reminder{}, err
	}
	if rawInterval == "" && query == "" && firstAt.IsZero() && !rulePresent && !checkPresent {
		return Reminder{}, fmt.Errorf("修改定时订阅时至少提供 interval、at、日期规则、query 或 check_command")
	}
	var interval calendarDuration
	if rawInterval != "" {
		interval, err = parseScheduleInterval(rawInterval)
		if err != nil {
			return Reminder{}, err
		}
	}
	if len([]rune(query)) > maximumScheduleQueryRunes {
		return Reminder{}, fmt.Errorf("定时订阅查询不能超过 %d 个字符", maximumScheduleQueryRunes)
	}
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	for index := range items {
		// 在副本上改，校验失败直接返回时存储里的记录原样不动。
		updated := items[index]
		item := &updated
		if !reminderIsScheduledQuery(*item) || item.OwnerID != ownerID || item.ID != id {
			continue
		}
		if !item.CancelledAt.IsZero() {
			return Reminder{}, fmt.Errorf("定时订阅 %s 已取消，不能修改；请新建订阅", id)
		}
		now := time.Now()
		if rawInterval != "" {
			setReminderScheduleInterval(item, interval)
		}
		current := reminderScheduleInterval(*item)
		if query != "" {
			item.Message = query
			item.PendingDelivery = ""
			item.PendingSince = time.Time{}
		}
		if checkPresent {
			item.CheckCommand = checkCommand
		}
		if query != "" || checkPresent {
			// 改了要做的事或怎么判断要不要做，就当重新开始：旧的失败流水说明不了新配置，
			// 因凭证失效被自动暂停的也一并恢复——换凭证正是改这两处。
			clearScheduleFailureState(item)
		}
		switch {
		case !firstAt.IsZero() || rawInterval != "" || rulePresent:
			// 改了时间、间隔或日期规则就重新定网格原点；只改间隔没给 at 时从现在起算，
			// 和新建一致。没给新规则就沿用原规则，规则需要的 at 没给时用原来的原点。
			if !rulePresent {
				rule = ruleFromReminder(*item)
			}
			start := firstAt
			if start.IsZero() && !rule.IsZero() {
				start = item.ScheduleAnchorAt
			}
			// 重新定原点时按任务自己的时区排；没记过时区的旧任务按机器人时区重新认定。
			location := reminderScheduleLocation(*item)
			if location == nil {
				location = profileLocation(item.ProfileID)
			}
			start, item.Timezone = scheduleStartIn(start, location)
			next, err := firstScheduleTrigger(start, current, rule, now.In(location))
			if err != nil {
				return Reminder{}, err
			}
			item.TriggerAt = next
			item.ScheduleAnchorAt = next
			setReminderDayRule(item, rule)
		case !item.ScheduleAnchorAt.IsZero():
			// 只改查询内容：时间点不动，落回原来网格上的下一格。
			item.TriggerAt = nextRecurringTrigger(*item, now, now)
		default:
			item.TriggerAt = current.AddTo(now)
		}
		items[index] = updated
		if err := r.reminders.SaveReminders(items); err != nil {
			return Reminder{}, fmt.Errorf("修改定时订阅失败: %w", err)
		}
		return *item, nil
	}
	return Reminder{}, fmt.Errorf("没有找到属于目标用户的定时订阅 %s", id)
}

func reminderIsScheduledQuery(item Reminder) bool {
	return item.Kind == ReminderKindQuery && item.IntervalSeconds > 0
}

func scheduleForTool(item Reminder) *dianaSchedule {
	return &dianaSchedule{
		ID:                  item.ID,
		Query:               item.Message,
		Interval:            reminderScheduleInterval(item).String(),
		Rule:                scheduleRuleLabel(item),
		NextRunAt:           item.TriggerAt,
		LastRunAt:           item.LastRunAt,
		Status:              scheduleStatus(item),
		CancelledAt:         item.CancelledAt,
		LastError:           item.LastError,
		ConsecutiveFailures: item.ConsecutiveFailures,
		PendingDelivery:     strings.TrimSpace(item.PendingDelivery) != "",
		PendingSince:        item.PendingSince,
		CheckCommand:        item.CheckCommand,
		PausedAt:            item.PausedAt,
		PauseReason:         item.PauseReason,
		GroupID:             item.GroupID,
		UserID:              item.UserID,
	}
}

func scheduleStatus(item Reminder) string {
	if !item.CancelledAt.IsZero() {
		return "cancelled"
	}
	if !item.PausedAt.IsZero() {
		return "paused"
	}
	if item.ConsecutiveFailures > 0 {
		return "retrying"
	}
	return "active"
}

func marshalDianaScheduleResult(result dianaScheduleResult) (string, error) {
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// CanonicalOperation 是 Run 实际执行的操作；投递目标不是当前会话时带 _elsewhere，
// 见 taskCanonicalOperation。
func (t *dianaScheduleTool) CanonicalOperation(input map[string]any) string {
	return t.runtime.taskCanonicalOperation(t.event, input, "")
}
