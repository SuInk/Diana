// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// silentFinishReply 是模型这一轮选择不发消息的终稿。
func silentFinishReply(reason string) string {
	return fmt.Sprintf(`{"action":"final","silent":true,"silent_reason":%q}`, reason)
}

func silentPatrolItem(now time.Time) Reminder {
	return Reminder{
		ID:              "patrol-01",
		Kind:            ReminderKindQuery,
		OwnerID:         "10001",
		GroupID:         "123456",
		UserID:          "10001",
		Message:         "看一眼棋局，全程不在群里发消息，没进展就静默结束",
		TriggerAt:       now.Add(-time.Second),
		IntervalSeconds: 60,
		CreatedAt:       now.Add(-time.Hour),
	}
}

// 「没进展就静默结束」的巡检任务照做时，这一轮是正常做完：连续静默多少轮都不计失败、
// 不显示重试中、不往群里发失败告警，按原周期排下一次。
func TestScheduledQuerySilentFinishIsNotAFailure(t *testing.T) {
	rounds := defaultRecurringFailureAlertThreshold + 2
	replies := make([]string, 0, rounds)
	for range rounds {
		replies = append(replies, silentFinishReply("静默巡检：还没轮到黑方，没有进展"))
	}
	store := &stubReminderStore{items: []Reminder{silentPatrolItem(time.Now())}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: replies}
	runtime := checkedScheduleRuntime(store, channel, provider)

	for round := 1; round <= rounds; round++ {
		store.items[0].TriggerAt = time.Now().Add(-time.Second)
		runtime.fireDueReminders(context.Background())

		got := store.items[0]
		if got.ConsecutiveFailures != 0 || got.LastError != "" {
			t.Fatalf("round %d counted the silent finish as a failure: failures=%d err=%q", round, got.ConsecutiveFailures, got.LastError)
		}
		if status := scheduleStatus(got); status != "active" {
			t.Fatalf("round %d status = %q, want active", round, status)
		}
		if got.LastRunAt.IsZero() {
			t.Fatalf("round %d not recorded as run", round)
		}
		if next := time.Until(got.TriggerAt); next <= 0 || next > time.Minute+time.Second {
			t.Fatalf("round %d next run in %s, want the next 1m slot", round, next)
		}
	}
	if len(provider.requests) != rounds {
		t.Fatalf("model requests = %d, want one per round (%d)", len(provider.requests), rounds)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("silent patrol sent messages (failure alert?): %#v", channel.sent)
	}
}

// 之前真坏过、已经告过警的任务，这一轮模型跑通了只是不用发，照现有逻辑算恢复。
func TestScheduledQuerySilentFinishRecoversAfterAlertedFailure(t *testing.T) {
	item := silentPatrolItem(time.Now())
	item.ConsecutiveFailures = defaultRecurringFailureAlertThreshold
	item.LastError = "上游模型服务返回 502"
	item.FailureAlertedAt = time.Now().Add(-10 * time.Minute)
	store := &stubReminderStore{items: []Reminder{item}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{silentFinishReply("没有进展")}}
	runtime := checkedScheduleRuntime(store, channel, provider)

	runtime.fireDueReminders(context.Background())

	got := store.items[0]
	if got.ConsecutiveFailures != 0 || got.LastError != "" || !got.FailureAlertedAt.IsZero() || got.RecoveryNoticePending {
		t.Fatalf("recovered state = %#v", got)
	}
	if len(channel.sent) != 1 || !strings.Contains(channel.sent[0].Text, "恢复") {
		t.Fatalf("recovery notice = %#v", channel.sent)
	}
}

// 模型拿着 bad_token 回去「看一眼没进展」也会静默；那是凭证坏了，仍照失败走，
// 才能越过周期退避、到阈值告警并自动暂停。
func TestScheduledQuerySilentFinishWithAuthFailureStillFails(t *testing.T) {
	store := &stubReminderStore{items: []Reminder{silentPatrolItem(time.Now())}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{silentFinishReply("静默巡检：接口返回 bad_token，座位 key 失效")}}
	runtime := checkedScheduleRuntime(store, channel, provider)

	runtime.fireDueReminders(context.Background())

	got := store.items[0]
	if got.ConsecutiveFailures != 1 || !strings.Contains(got.LastError, "bad_token") {
		t.Fatalf("auth silent finish state = %#v", got)
	}
	if retryIn := time.Until(got.TriggerAt); retryIn < 5*time.Minute-2*time.Second {
		t.Fatalf("auth silent finish retried in %s: must back off past the 1m interval", retryIn)
	}
}

func TestReminderModelSilentNoOp(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{newModelSilentFinishError("静默巡检：没有进展"), true},
		{fmt.Errorf("任务执行: %w", newModelSilentFinishError("")), true},
		{newModelSilentFinishError("接口返回 bad_token"), false},
		{newModelSilentFinishError("HTTP 401 Unauthorized"), false},
		{errors.New("模型判断这轮不需要回复"), false},
		{nil, false},
	}
	for _, tc := range cases {
		if got := reminderModelSilentNoOp(tc.err); got != tc.want {
			t.Fatalf("reminderModelSilentNoOp(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// 到点执行的一次性提醒「看一下，没变化就别说话」：模型判断不用发就是做完了，不重试、
// 不再叫模型、不发失败通知。
func TestOneTimeQueryReminderSilentFinishCompletes(t *testing.T) {
	store := &stubReminderStore{items: []Reminder{{
		ID:        "rq-silent",
		Kind:      ReminderKindMessage,
		OwnerID:   "10001",
		UserID:    "10001",
		Message:   "看看快递到没到，没变化就别说话",
		RunQuery:  true,
		TriggerAt: time.Now().Add(-time.Second),
		CreatedAt: time.Now().Add(-time.Hour),
	}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{silentFinishReply("快递状态没变化")}}
	runtime := checkedScheduleRuntime(store, channel, provider)

	runtime.fireDueReminders(context.Background())
	runtime.fireDueReminders(context.Background())

	if len(provider.requests) != 1 {
		t.Fatalf("model requests = %d, want 1", len(provider.requests))
	}
	if len(channel.sent) != 0 {
		t.Fatalf("silent reminder sent messages (failure notice?): %#v", channel.sent)
	}
	done := store.items[0]
	if done.LastRunAt.IsZero() || done.ConsecutiveFailures != 0 || done.LastError != "" || done.PendingDelivery != "" {
		t.Fatalf("silent reminder state = %#v", done)
	}
}
