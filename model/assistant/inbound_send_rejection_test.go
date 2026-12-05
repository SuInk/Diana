// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// friendRejection 是实测那次的原话（result=16）：对方把机器人删了
// 好友，之后每条私聊回复都被同一句挡回来。
const friendRejection = "send private message rejected: result=16 err=发送失败，请先添加对方为好友"

type rejectingQueueChannel struct {
	*queueTestChannel
	mu       sync.Mutex
	attempts int
	err      error
}

func (c *rejectingQueueChannel) Send(_ context.Context, msg OutgoingMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts++
	if c.err != nil {
		return c.err
	}
	return c.queueTestChannel.Send(context.Background(), msg)
}

func (c *rejectingQueueChannel) sendAttempts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attempts
}

func TestIsPermanentSendRejection(t *testing.T) {
	rejected := &outboundSendError{Cause: errors.New("diana: send failed after 1 attempts: " + friendRejection)}
	if !isPermanentSendRejection(rejected) {
		t.Fatal("result=16 friend rejection was not classified as permanent")
	}
	transient := &outboundSendError{Cause: errors.New("diana: send failed after 3 attempts: websocket: close 1006")}
	if isPermanentSendRejection(transient) {
		t.Fatal("a transport failure must stay retryable")
	}
	// 同一句话出现在别的环节不能让整条消息落终态。
	if isPermanentSendRejection(errors.New("工具输出里引用了一条报错：请先添加对方为好友")) {
		t.Fatal("a non-send error was misclassified as a permanent send rejection")
	}
	if isPermanentSendRejection(nil) || isPermanentSendRejection(context.DeadlineExceeded) {
		t.Fatal("nil or cancellation must never count as a permanent rejection")
	}
}

// TestPermanentSendRejectionDropsWithoutRegenerating 上游明说这条发不出去时
// 只跑一次：以前它会按 inboundMaxAttempts 重跑五轮，等于同一条消息重新生成
// 五遍回复再被拒五次。
func TestPermanentSendRejectionDropsWithoutRegenerating(t *testing.T) {
	store := newMemoryInboundEventStore()
	channel := &rejectingQueueChannel{queueTestChannel: newQueueTestChannel(), err: errors.New(friendRejection)}
	provider := &sequenceLLMProvider{replies: []string{
		"第一次回复",
		"不该有的第二次回复",
		"不该有的第三次回复",
	}}
	runtime := newQueuedTestRuntime(channel, store, provider)

	event := MessageEvent{
		Kind: EventKindPrivate, Time: time.Now().Unix(), SelfID: "42", UserID: "30004",
		MessageID: "rejected-1", RawMessage: "在吗",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}},
	}
	id, inserted, err := store.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	startTestRuntime(t, runtime)
	waitForCondition(t, 5*time.Second, func() bool { return store.isDone(id) })
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}

	outcome, attempts := store.outcomeAndAttempts(id)
	if outcome != inboundOutcomeSendRejected {
		t.Fatalf("outcome = %q, want %s", outcome, inboundOutcomeSendRejected)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want exactly 1 — a permanent rejection must not be retried", attempts)
	}
	if got := channel.sendAttempts(); got != 1 {
		t.Fatalf("channel send attempts = %d, want 1", got)
	}
	// 原始错误留在事件明细里（record.Error → processing_error）。
	var audited bool
	store.mu.Lock()
	for _, entry := range store.audits {
		if entry.MessageID == event.MessageID && strings.Contains(entry.Error, "请先添加对方为好友") {
			audited = true
		}
	}
	store.mu.Unlock()
	if !audited {
		t.Fatal("original rejection was not preserved for the event detail view")
	}
}

// TestPermanentSendRejectionOutcomeIsExplained 事件页要说清楚为什么不再重试，
// 否则看起来像还在排队。
func TestPermanentSendRejectionOutcomeIsExplained(t *testing.T) {
	decision, reason, handled := DescribeEventOutcome(inboundOutcomeSendRejected)
	if decision != "error" || handled {
		t.Fatalf("decision=%q handled=%v", decision, handled)
	}
	if !strings.Contains(reason, "重试不可能成功") {
		t.Fatalf("reason = %q", reason)
	}
}

func TestIsPermanentSendRejectionQQOfficialProactiveDenied(t *testing.T) {
	denied := &outboundSendError{Cause: errors.New(`diana: send failed after 1 attempts: qq: 发送失败: http 400: {"message":"主动消息失败, 无权限","code":40034105}`)}
	if !isPermanentSendRejection(denied) {
		t.Fatal("QQ official 40034105 must not be retried")
	}
}

// 40034128/40034005/40034031 是被动回复额度耗尽或 msg_id 过期，重发同一条会再次被拒。
func TestIsPermanentSendRejectionQQOfficialQuotaExhausted(t *testing.T) {
	for _, msg := range []string{
		`diana: send failed after 1 attempts: qq: 发送失败: http 400: {"message":"回复消息失败，被动回复时间或者次数超过限制","code":40034128}`,
		`diana: send failed after 1 attempts: qq: 发送失败: http 400: {"message":"回复消息msg_id已过期","code":40034005}`,
		`diana: send failed after 1 attempts: qq: 发送失败: http 400: {"message":"msgid已经过期,不能回复","code":40034031}`,
	} {
		exhausted := &outboundSendError{Cause: errors.New(msg)}
		if !isPermanentSendRejection(exhausted) {
			t.Fatalf("QQ official passive rejection must not be retried: %s", msg)
		}
	}
}

// 40034128/40034005/40034031 只在 QQ 官方渠道的报错里认，别的平台碰巧带同一串数字不受影响。
func TestQQOfficialQuotaRejectionScopedToQQ(t *testing.T) {
	for _, code := range []string{"40034128", "40034005", "40034031"} {
		other := &outboundSendError{Cause: errors.New(`diana: send failed after 1 attempts: telegram: 发送失败: code ` + code)}
		if isPermanentSendRejection(other) || isPermanentOutboundRejection(other) {
			t.Fatalf("%s outside the QQ official channel must not be treated as permanent", code)
		}
	}
}
