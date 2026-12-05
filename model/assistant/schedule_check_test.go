// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// stubScheduleCheck 换掉前置检查的执行，结果按调用顺序给；调用过的命令记下来。
func stubScheduleCheck(t *testing.T, results ...scheduleCheckStubResult) *[]string {
	t.Helper()
	previous := runScheduleCheckCommand
	commands := []string{}
	runScheduleCheckCommand = func(_ context.Context, _ *Runtime, _ MessageEvent, command string) (agent.BoxCheckResult, error) {
		commands = append(commands, command)
		if len(results) == 0 {
			t.Fatalf("unexpected check command run: %q", command)
		}
		next := results[0]
		if len(results) > 1 {
			results = results[1:]
		}
		return next.result, next.err
	}
	t.Cleanup(func() { runScheduleCheckCommand = previous })
	return &commands
}

type scheduleCheckStubResult struct {
	result agent.BoxCheckResult
	err    error
}

func checkedScheduleItem(now time.Time) Reminder {
	return Reminder{
		ID:              "chess-01",
		Kind:            ReminderKindQuery,
		OwnerID:         "10001",
		GroupID:         "123456",
		UserID:          "10001",
		Message:         "轮到黑方时从合法着法里选一步走",
		CheckCommand:    `curl -sf https://xiangqi.example.com/api/v1/rooms/r1 | jq -e '.turn == "b"'`,
		TriggerAt:       now.Add(-time.Second),
		IntervalSeconds: 60,
		CreatedAt:       now.Add(-time.Hour),
	}
}

func checkedScheduleRuntime(store *stubReminderStore, channel Channel, provider *sequenceLLMProvider) *Runtime {
	return NewRuntime(BotConfig{
		OwnerID:        "10001",
		AgentEnabled:   true,
		RequestTimeout: 5 * time.Second,
	}, channel, NewPluginManager(), nil, store, nil, func() (LLMProvider, error) {
		return provider, nil
	})
}

// 「没轮到我方」是这类任务的常态：检查命令退出 1 时不叫模型、不发消息、不记失败，
// 排到下一格接着等。之前攒下的失败流水原样留着——模型这轮没跑，证明不了它好了。
func TestScheduledQueryCheckSkipDoesNotCallModelOrCountFailure(t *testing.T) {
	now := time.Now()
	item := checkedScheduleItem(now)
	item.ConsecutiveFailures = 2
	item.LastError = "上游模型服务请求超时"
	store := &stubReminderStore{items: []Reminder{item}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{}
	runtime := checkedScheduleRuntime(store, channel, provider)
	commands := stubScheduleCheck(t, scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: scheduleCheckSkipExitCode, Output: "false"}})

	runtime.fireDueReminders(context.Background())

	if len(*commands) != 1 || (*commands)[0] != item.CheckCommand {
		t.Fatalf("check commands = %#v", *commands)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("skipped round still called the model: %d requests", len(provider.requests))
	}
	if len(channel.sent) != 0 {
		t.Fatalf("skipped round sent messages: %#v", channel.sent)
	}
	got := store.items[0]
	if got.ConsecutiveFailures != 2 || got.LastError != item.LastError {
		t.Fatalf("skip touched the failure state: %#v", got)
	}
	if got.LastRunAt.IsZero() {
		t.Fatalf("skipped round not recorded as run: %#v", got)
	}
	if next := time.Until(got.TriggerAt); next <= 0 || next > time.Minute+time.Second {
		t.Fatalf("skipped round rescheduled in %s, want the next 1m slot", next)
	}
}

// 检查说「该动了」才叫模型，命令输出附在本次请求后面，省得模型再调一次工具拉同一份状态。
func TestScheduledQueryCheckPassRunsModelWithOutput(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{checkedScheduleItem(now)}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{`{"action":"final","content":"轮到我了，走炮二平五。"}`}}
	runtime := checkedScheduleRuntime(store, channel, provider)
	stubScheduleCheck(t, scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 0, Output: `{"turn":"b","version":17}`}})

	runtime.fireDueReminders(context.Background())

	if len(provider.requests) != 1 {
		t.Fatalf("model requests = %d, want 1", len(provider.requests))
	}
	if !requestMessagesContain(provider.requests[0].Messages, `{"turn":"b","version":17}`) || !requestMessagesContain(provider.requests[0].Messages, "前置检查命令") {
		t.Fatalf("check output missing from request: %#v", provider.requests[0].Messages)
	}
	if len(channel.sent) != 1 || !strings.Contains(channel.sent[0].Text, "炮二平五") {
		t.Fatalf("sent = %#v", channel.sent)
	}
	got := store.items[0]
	if got.ConsecutiveFailures != 0 || got.LastError != "" || !got.PausedAt.IsZero() {
		t.Fatalf("success state = %#v", got)
	}
}

// 其他退出码、超时、工作区不可用都算失败：计进连败、写明原因，不叫模型。退出 1 但输出
// 里是鉴权报错的也算失败——最顺手的 curl -s | jq -e 会把报错正文判成「没轮到」。
func TestScheduledQueryCheckFailuresCountAsFailures(t *testing.T) {
	cases := []struct {
		name   string
		stub   scheduleCheckStubResult
		reason string
	}{
		{"exit code", scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 22, Output: "curl: (22) The requested URL returned error: 502"}}, "退出码 22"},
		{"timeout", scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 124, TimedOut: true}}, "没跑完"},
		{"box unavailable", scheduleCheckStubResult{err: errors.New("工作区容器没有打开，或这台机器上 Docker 不可用")}, "没能运行"},
		{"skip code with auth error", scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: scheduleCheckSkipExitCode, Output: `{"error":"bad_token"}`}}, "bad_token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			store := &stubReminderStore{items: []Reminder{checkedScheduleItem(now)}}
			provider := &sequenceLLMProvider{}
			runtime := checkedScheduleRuntime(store, &recordingChannel{}, provider)
			stubScheduleCheck(t, tc.stub)

			runtime.fireDueReminders(context.Background())

			got := store.items[0]
			if got.ConsecutiveFailures != 1 || !strings.Contains(got.LastError, "前置检查命令") || !strings.Contains(got.LastError, tc.reason) {
				t.Fatalf("failure state = %#v", got)
			}
			if len(provider.requests) != 0 {
				t.Fatalf("failed check still called the model")
			}
		})
	}
}

// 检查命令的输出会进 LastError、WebUI 和告警，请求头里的凭据要换成掩码。
func TestScheduledQueryCheckFailureMasksCredentials(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{checkedScheduleItem(now)}}
	runtime := checkedScheduleRuntime(store, &recordingChannel{}, &sequenceLLMProvider{})
	stubScheduleCheck(t, scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 7, Output: "> Authorization: Bearer seat-secret-0123456789abcdef\ncurl: (7) Failed to connect"}})

	runtime.fireDueReminders(context.Background())

	if lastError := store.items[0].LastError; strings.Contains(lastError, "seat-secret-0123456789abcdef") || !strings.Contains(lastError, "退出码 7") {
		t.Fatalf("LastError leaked the credential or lost the reason: %q", lastError)
	}
}

func TestReminderAuthFailureRecognizesCredentialErrors(t *testing.T) {
	for _, message := range []string{
		"模型判断这轮不需要回复：静默巡检：房间接口返回 bad_token（席位密钥不被接受）",
		"前置检查命令退出码 22：curl: (22) The requested URL returned error: 401",
		"HTTP 403 Forbidden",
		`{"error":"invalid_token","error_description":"Token expired"}`,
		"401 Client Error: Unauthorized for url: https://example.com/api",
		"接口鉴权失败，请检查密钥",
	} {
		if !reminderAuthFailure(message) {
			t.Fatalf("auth failure not recognized: %q", message)
		}
	}
	for _, message := range []string{
		"HTTP 502 Bad Gateway",
		"巡检完成：当前轮到红方（version 401），无需操作",
		"前置检查命令退出码 4",
		"抓取 Feed 返回 HTTP 404",
	} {
		if reminderAuthFailure(message) {
			t.Fatalf("non-auth failure recognized as auth: %q", message)
		}
	}
}

// 一分钟一轮的任务鉴权失败时不能被周期压住上限：凭证不会过一分钟自己好，按周期重试就是
// 每分钟白叫一次模型。它和 404/410 一样突破周期做指数退避；别的失败仍守着周期。
func TestDurableReminderRetryDelayBacksOffPastIntervalForAuthFailures(t *testing.T) {
	item := Reminder{ID: "chess-auth", Kind: ReminderKindQuery, IntervalSeconds: 60}
	auth := errors.New("模型判断这轮不需要回复：房间接口返回 bad_token")
	if delay := durableReminderRetryDelay(item, auth, 1); delay < 5*time.Minute || delay > 6*time.Minute {
		t.Fatalf("first auth failure delay = %s, want ~5m", delay)
	}
	if delay := durableReminderRetryDelay(item, auth, 3); delay < 20*time.Minute || delay > 24*time.Minute {
		t.Fatalf("third auth failure delay = %s, want ~20m", delay)
	}
	if delay := durableReminderRetryDelay(item, auth, 20); delay != reminderRetryMaximumDelay {
		t.Fatalf("auth failure ceiling = %s, want %s", delay, reminderRetryMaximumDelay)
	}
	if delay := durableReminderRetryDelay(item, errors.New("HTTP 502"), 20); delay != time.Minute {
		t.Fatalf("non-auth failure delay = %s, want the task's own 1m interval", delay)
	}
}

// 凭证坏了的周期查询：退避重试，连败到告警阈值时报一次警并自动暂停，告警里写明怎么恢复；
// 暂停后到点也不认领。恢复后失败流水清零，按原周期接着跑。
func TestScheduledQueryAuthFailureAlertsThenPausesUntilResumed(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{checkedScheduleItem(now)}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{}
	runtime := checkedScheduleRuntime(store, channel, provider)
	commands := stubScheduleCheck(t, scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 22, Output: "curl: (22) The requested URL returned error: 401"}})

	for attempt := 1; attempt <= defaultRecurringFailureAlertThreshold; attempt++ {
		store.items[0].TriggerAt = time.Now().Add(-time.Second)
		runtime.fireDueReminders(context.Background())
		got := store.items[0]
		if got.ConsecutiveFailures != attempt {
			t.Fatalf("failure %d: ConsecutiveFailures = %d", attempt, got.ConsecutiveFailures)
		}
		if attempt < defaultRecurringFailureAlertThreshold {
			if len(channel.sent) != 0 {
				t.Fatalf("failure %d should stay quiet: %#v", attempt, channel.sent)
			}
			if !got.PausedAt.IsZero() {
				t.Fatalf("paused before the alert threshold: %#v", got)
			}
			if retryIn := time.Until(got.TriggerAt); retryIn < 5*time.Minute-2*time.Second {
				t.Fatalf("failure %d retried in %s: auth failures must back off past the 1m interval", attempt, retryIn)
			}
		}
	}
	if len(channel.sent) != 1 {
		t.Fatalf("alerts = %#v, want exactly one", channel.sent)
	}
	notice := channel.sent[0].Text
	for _, want := range []string{fmt.Sprintf("连续 %d 次", defaultRecurringFailureAlertThreshold), "已自动暂停", "修好凭证后恢复"} {
		if !strings.Contains(notice, want) {
			t.Fatalf("alert missing %q: %q", want, notice)
		}
	}
	paused := store.items[0]
	if paused.PausedAt.IsZero() || paused.FailureAlertedAt.IsZero() || !strings.Contains(paused.PauseReason, "鉴权失败") || scheduleStatus(paused) != "paused" {
		t.Fatalf("paused state = %#v status=%q", paused, scheduleStatus(paused))
	}

	// 暂停后到点也不跑：不跑检查、不叫模型、不再计数。
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runs := len(*commands)
	runtime.fireDueReminders(context.Background())
	if len(*commands) != runs || store.items[0].ConsecutiveFailures != defaultRecurringFailureAlertThreshold {
		t.Fatalf("paused task still ran: commands=%d state=%#v", len(*commands), store.items[0])
	}
	if _, next := runtime.claimDueRemindersWithNext(time.Now()); !next.IsZero() {
		t.Fatalf("paused task still counted toward the next wake-up: %s", next)
	}

	resumed, err := runtime.ResumeScheduledQuery("10001", "chess-01")
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.PausedAt.IsZero() || resumed.PauseReason != "" || resumed.ConsecutiveFailures != 0 || resumed.LastError != "" || !resumed.FailureAlertedAt.IsZero() || resumed.RecoveryNoticePending {
		t.Fatalf("resume left stale failure state: %#v", resumed)
	}
	if next := time.Until(resumed.TriggerAt); next <= 0 || next > time.Minute+time.Second {
		t.Fatalf("resumed task next run in %s, want the next 1m slot", next)
	}
	if _, err := runtime.ResumeScheduledQuery("10001", "chess-01"); err == nil {
		t.Fatal("resuming a running task should fail")
	}
}

// 只有周期查询会因鉴权失败自动暂停；RSS 的 401/403 常是反爬或匿名额度，只退避不停。
// 结果发不出去是机器人这头的问题，也不停任务。
func TestReminderPausesOnAuthFailureOnlyForScheduledQueries(t *testing.T) {
	auth := errors.New("HTTP 401 Unauthorized")
	query := Reminder{ID: "q", Kind: ReminderKindQuery, IntervalSeconds: 60}
	rss := Reminder{ID: "r", Kind: ReminderKindRSSWatch, IntervalSeconds: 900, FeedURL: "https://example.invalid/feed.xml"}
	if !reminderPausesOnAuthFailure(query, auth) {
		t.Fatal("scheduled query with auth failure should pause")
	}
	if reminderPausesOnAuthFailure(rss, auth) {
		t.Fatal("rss watch must not pause on auth failure")
	}
	if reminderPausesOnAuthFailure(query, errors.New("HTTP 502")) {
		t.Fatal("non-auth failure must not pause")
	}
	if reminderPausesOnAuthFailure(query, &outboundSendError{Cause: errors.New("unauthorized")}) {
		t.Fatal("delivery failure must not pause the task")
	}
}

// 告警关着时不暂停：任务不能没人知道地停了，只靠退避省调用。
func TestScheduledQueryAuthFailureDoesNotPauseWhenAlertsAreOff(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{checkedScheduleItem(now)}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001", AgentEnabled: true, ErrorNotifyEnabled: boolPointer(false)}, &recordingChannel{}, NewPluginManager(), nil, store, nil, nil)
	stubScheduleCheck(t, scheduleCheckStubResult{result: agent.BoxCheckResult{ExitCode: 22, Output: "returned error: 401"}})

	for attempt := 1; attempt <= defaultRecurringFailureAlertThreshold+1; attempt++ {
		store.items[0].TriggerAt = time.Now().Add(-time.Second)
		runtime.fireDueReminders(context.Background())
	}
	if got := store.items[0]; !got.PausedAt.IsZero() || got.ConsecutiveFailures != defaultRecurringFailureAlertThreshold+1 {
		t.Fatalf("state with alerts off = %#v", got)
	}
}

// 聊天里建任务时能带检查命令，但检查命令等于替发起人跑 bash，和 bash 工具同一道闸。
func TestDianaScheduleToolCheckCommandFollowsBoxAccess(t *testing.T) {
	t.Setenv("APP_DB_PATH", t.TempDir()+"/app.db")
	store := &stubReminderStore{}
	cfg := standardModeBotConfig()
	cfg.OwnerID = "10001"
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, store, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001"}
	tool := newDianaScheduleTool(runtime, event)
	input := map[string]any{
		"operation":     "create",
		"interval":      "1m",
		"query":         "轮到黑方时走一步",
		"check_command": `curl -sf https://xiangqi.example.com/api/v1/rooms/r1 | jq -e '.turn == "b"'`,
	}

	forceBox(t, false)
	if _, err := tool.Run(context.Background(), input); err == nil || !strings.Contains(err.Error(), "bash") {
		t.Fatalf("create without a box err = %v", err)
	}
	if len(store.items) != 0 {
		t.Fatalf("rejected create still saved: %#v", store.items)
	}

	forceBox(t, true)
	raw, err := tool.Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	var created dianaScheduleResult
	if err := json.Unmarshal([]byte(raw), &created); err != nil {
		t.Fatal(err)
	}
	if created.Schedule == nil || created.Schedule.CheckCommand != input["check_command"] || store.items[0].CheckCommand != input["check_command"] {
		t.Fatalf("created = %#v item = %#v", created.Schedule, store.items[0])
	}

	member := newDianaScheduleTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "30001"})
	if _, err := member.Run(context.Background(), map[string]any{"operation": "update", "id": store.items[0].ID, "check_command": "true"}); err == nil {
		t.Fatal("member without bash access set a check command")
	}
}

// 改任务内容或检查命令就当重新开始，因凭证失效暂停的一并恢复——换凭证正是改这两处；
// 只改时间不动暂停。空的 check_command 表示不改，none 才清掉。
func TestUpdateScheduledQueryCheckCommandClearsPause(t *testing.T) {
	now := time.Now()
	item := checkedScheduleItem(now)
	item.ScheduleAnchorAt = now.Add(-time.Hour)
	item.ConsecutiveFailures = 5
	item.LastError = "前置检查命令退出码 22：returned error: 401"
	item.FailureAlertedAt = now.Add(-time.Minute)
	item.PausedAt = now.Add(-time.Minute)
	item.PauseReason = "连续 5 次鉴权失败，修好凭证后恢复"
	store := &stubReminderStore{items: []Reminder{item}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001"}, nilChannel{}, NewPluginManager(), nil, store, nil, nil)

	stillPaused, err := runtime.updateScheduledQuery("10001", item.ID, map[string]any{"interval": "2m", "check_command": ""})
	if err != nil {
		t.Fatal(err)
	}
	if stillPaused.PausedAt.IsZero() || stillPaused.CheckCommand != item.CheckCommand {
		t.Fatalf("interval-only update changed pause or check: %#v", stillPaused)
	}

	updated, err := runtime.UpdateScheduledQueryCheckCommand("10001", item.ID, "curl -sf https://xiangqi.example.com/api/v1/rooms/r2 | jq -e .myTurn")
	if err != nil {
		t.Fatal(err)
	}
	if !updated.PausedAt.IsZero() || updated.ConsecutiveFailures != 0 || updated.LastError != "" || !updated.FailureAlertedAt.IsZero() || scheduleStatus(updated) != "active" {
		t.Fatalf("check command update kept stale state: %#v", updated)
	}
	if !strings.Contains(updated.CheckCommand, "rooms/r2") {
		t.Fatalf("check command not saved: %#v", updated)
	}

	cleared, err := runtime.UpdateScheduledQueryCheckCommand("10001", item.ID, "  ")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.CheckCommand != "" {
		t.Fatalf("empty WebUI value should clear the check command: %#v", cleared)
	}
}
