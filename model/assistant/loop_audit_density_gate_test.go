// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"testing"
	"time"
)

// 空转判断要等回得够密才发起：10 分钟内回同一个账号不到三条时，@ 本机也不为它多发一次
// 审核。真人和机器人一样判。
func TestReplyLoopAuditWaitsForDensity(t *testing.T) {
	enabled := true
	cfg := BotConfig{BotAccount: "90001", BotReplyLoopDetectionEnabled: &enabled}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200",
		UserID: "10002", SelfID: "90001", MessageID: "m0",
		Segments: []MessageSegment{{Type: "at", Data: map[string]string{"qq": "90001"}}, {Type: "text", Data: map[string]string{"text": " 在吗"}}},
	}
	now := time.Now()
	for i, id := range []string{"a", "b", "c"} {
		if need := runtime.replyAuditNeed(event, "在吗", runtime.effectiveConfigForEvent(event), false); need.Loop {
			t.Fatalf("回过 %d 条时不该发起空转判断", i)
		}
		sent := event
		sent.MessageID = id
		runtime.recordReplyDensitySend(sent, now)
	}
	if need := runtime.replyAuditNeed(event, "在吗", runtime.effectiveConfigForEvent(event), false); !need.Loop {
		t.Fatal("回到第四条时应发起空转判断")
	}
	other := event
	other.UserID = "10003"
	if need := runtime.replyAuditNeed(other, "在吗", runtime.effectiveConfigForEvent(other), false); need.Loop {
		t.Fatal("密度按账号算，别人不受影响")
	}
}

// 已知机器人更严：回过它一条、它又接上来就判。
func TestReplyLoopAuditStricterForKnownBots(t *testing.T) {
	enabled := true
	cfg := BotConfig{BotAccount: "90001", BotReplyLoopDetectionEnabled: &enabled}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	bot := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200",
		UserID: "30003", SelfID: "90001", MessageID: "m0", SenderIsBot: true,
		Segments: []MessageSegment{{Type: "at", Data: map[string]string{"qq": "90001"}}, {Type: "text", Data: map[string]string{"text": " 你猜"}}},
	}
	if need := runtime.replyAuditNeed(bot, "你猜", runtime.effectiveConfigForEvent(bot), false); need.Loop {
		t.Fatal("还没回过它时不判")
	}
	sent := bot
	sent.MessageID = "a"
	runtime.recordReplyDensitySend(sent, time.Now())
	if need := runtime.replyAuditNeed(bot, "你猜", runtime.effectiveConfigForEvent(bot), false); !need.Loop {
		t.Fatal("已知机器人回过一条就该判")
	}
}

// 「没目的」只问机器人，门槛比「没内容」低；「没内容」仍要 0.90。
func TestReplyLoopPurposelessUsesLowerThreshold(t *testing.T) {
	purposeless := proactiveReplyQualityDecision{ReplyLoopPurposeless: true, ReplyLoopPurposelessConfidence: 0.7}.loopDecision()
	if !purposeless.counts() {
		t.Fatal("「没目的」0.70 应计数")
	}
	if low := (proactiveReplyQualityDecision{ReplyLoopPurposeless: true, ReplyLoopPurposelessConfidence: 0.6}).loopDecision(); low.counts() {
		t.Fatal("「没目的」0.60 不应计数")
	}
	if meaningless := (proactiveReplyQualityDecision{ReplyLoopMeaningless: true, ReplyLoopConfidence: 0.7}).loopDecision(); meaningless.counts() {
		t.Fatal("「没内容」0.70 不应计数")
	}
	if meaningless := (proactiveReplyQualityDecision{ReplyLoopMeaningless: true, ReplyLoopConfidence: 0.92}).loopDecision(); !meaningless.counts() {
		t.Fatal("「没内容」0.92 应计数")
	}
}

// seedReplyDensity 把回过这个账号的条数补到至少 n 条，已经记下的不动。给只关心审核判
// 什么、不关心怎么攒密度的测试用。
func seedReplyDensity(r *Runtime, event MessageEvent, n int) {
	key := botReplyLoopKey(event, event.UserID)
	now := time.Now()
	r.replyDensity.mu.Lock()
	defer r.replyDensity.mu.Unlock()
	if r.replyDensity.byKey == nil {
		r.replyDensity.byKey = map[string][]replyDensityHit{}
	}
	hits := pruneReplyDensityHits(r.replyDensity.byKey[key], now)
	for i := len(hits); i < n; i++ {
		hits = append(hits, replyDensityHit{MessageID: fmt.Sprintf("seed-%d", i), At: now})
	}
	r.replyDensity.byKey[key] = hits
}

// ensureLoopAuditDensity 补够这个账号发起空转判断要的密度（已知机器人和真人门槛不同）。
func ensureLoopAuditDensity(r *Runtime, event MessageEvent) {
	n := replyLoopAuditMinPriorReplies
	if r.senderKnownAsBot(event) {
		n = replyLoopAuditMinPriorRepliesForBots
	}
	seedReplyDensity(r, event, n)
}
