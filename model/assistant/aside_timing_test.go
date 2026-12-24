// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func asideTestRuntime(level string, reply *string) *Runtime {
	provider := func() (LLMProvider, error) { return &capturingLLMProvider{reply: *reply}, nil }
	return NewRuntime(BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{TriggerMode: triggerModeSemantic, ChatLevel: level}},
		nilChannel{}, NewPluginManager(), nil, nil, nil, provider)
}

// 随口吐槽看时机：头一两轮照常接，没人问它还连着接，门槛逐轮抬高；有人找它就重新算。
func TestAsideBarRisesUntilSomeoneAsks(t *testing.T) {
	rating := func(directed, expects bool, score float64) string {
		return fmt.Sprintf(`{"relevance":{"directed":%t,"expects_reply":%t,"reason":"理由"},"chat_in":{"score":%.2f,"reason":"理由"}}`, directed, expects, score)
	}
	reply := rating(true, false, 0.75)
	r := asideTestRuntime("medium", &reply)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "m", RawMessage: "恶心啊"}
	route := func() (MessageEvent, bool) {
		routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
		return routed, allowed
	}
	sent := event
	sent.proactiveReply, sent.chatInReply = true, true
	for round := 0; round < 3; round++ {
		routed, allowed := route()
		if !allowed || !routed.chatInReply || !routed.routingDirected {
			t.Fatalf("已接 %d 轮时 0.75 分应该还能接：%s", round, routed.routingReason)
		}
		r.markGroupReplied(sent)
	}
	routed, allowed := route()
	if allowed || routed.proactiveReply || routed.chatInReply {
		t.Fatalf("连着接了 3 轮后应该收住：%s", routed.routingReason)
	}
	if !strings.Contains(routed.routingReason, "已经接了 3 轮") || !strings.Contains(routed.routingReason, "0.80") {
		t.Fatalf("日志没写明为什么没接：%s", routed.routingReason)
	}

	// 在等回应的不受影响，别人之间的话题插不插也照旧只看档位。
	reply = rating(true, true, 0.10)
	if routed, allowed = route(); !allowed || routed.chatInReply {
		t.Fatalf("追问应该照回：%s", routed.routingReason)
	}
	reply = rating(false, false, 0.55)
	if routed, allowed = route(); !allowed {
		t.Fatalf("普通插话不该受影响：%s", routed.routingReason)
	}

	// 有人找它、它回了，又轮到它说话。
	r.markGroupReplied(event)
	reply = rating(true, false, 0.55)
	if routed, allowed = route(); !allowed {
		t.Fatalf("回过提问后应该重新算：%s", routed.routingReason)
	}
}

func TestAsideBarWindowAndLevels(t *testing.T) {
	reply := ""
	r := asideTestRuntime("medium", &reply)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", chatInReply: true}
	r.markGroupReplied(event)
	r.markGroupReplied(event)
	now := time.Now()
	if got := r.unaskedReplies(event, now); got != 2 {
		t.Fatalf("unasked = %d", got)
	}
	if got := r.unaskedReplies(event, now.Add(asideWindow+time.Second)); got != 0 {
		t.Fatalf("过了窗口还记着 %d 轮", got)
	}
	other := event
	other.GroupID = "other"
	if got := r.unaskedReplies(other, now); got != 0 {
		t.Fatalf("别的群记了 %d 轮", got)
	}
	for _, tc := range []struct {
		level   string
		unasked int
		want    string
	}{{"medium", 0, "0.50"}, {"medium", 1, "0.50"}, {"medium", 2, "0.65"}, {"low", 3, "1.00"}, {"always", 9, "0.00"}} {
		if got := fmt.Sprintf("%.2f", (ParticipationPreferences{ChatLevel: tc.level}).asideBar(tc.unasked)); got != tc.want {
			t.Errorf("%s 接过 %d 轮：%s，应为 %s", tc.level, tc.unasked, got, tc.want)
		}
	}
}

// 合并评分选中前面那条吐槽时，按那一条看时机。
func TestAsideBarUsesBurstTarget(t *testing.T) {
	reply := `{"relevance":{"directed":false,"expects_reply":false,"reason":"问别人"},"burst_1":{"directed":true,"expects_reply":false,"reason":"接机器人的话"},"chat_in":{"score":0.60,"reason":"接着吐槽","target":"burst_1"}}`
	r := asideTestRuntime("medium", &reply)
	now := time.Now()
	batch := []proactiveReplyCandidate{
		{Event: debounceTestEvent("m1", "u1", "恶心啊", now.Add(-time.Second)), Text: "恶心啊"},
		{Event: debounceTestEvent("m2", "u2", "晚上吃啥", now), Text: "晚上吃啥"},
	}
	routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), batch)
	if !allowed || routed.MessageID != "m1" {
		t.Fatalf("刚开始应该能接 m1：%s allowed=%v %s", routed.MessageID, allowed, routed.routingReason)
	}
	r.markGroupReplied(routed)
	r.markGroupReplied(routed)
	if routed, _, _, allowed = r.routeProactiveReplyBatch(context.Background(), batch); allowed {
		t.Fatalf("接过 2 轮后 0.60 分不该再接：%s", routed.routingReason)
	}
}
