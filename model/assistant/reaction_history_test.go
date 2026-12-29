// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func reactionHistoryRuntime() (*Runtime, *recordingChannel, MessageEvent) {
	channel := &recordingChannel{}
	cfg := BotConfig{ID: "qq-bot", Name: "Diana", BotAccount: "10000", Platform: PlatformOneBotV11}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{ProfileID: "qq-bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20002", SelfID: "10000",
		UserID: "10005", SenderName: "小明", MessageID: "8801", Time: 1700000000,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "🌹"}}}}
	rt.remember(event)
	return rt, channel, event
}

// 只有成功发送的回应才进入主回复历史。
func TestSentReactionEntersPromptHistory(t *testing.T) {
	rt, channel, event := reactionHistoryRuntime()
	ctx := context.Background()
	result, err := newDianaReactionTool(rt, event).Run(ctx, map[string]any{"emoji": "🌻"})
	if err != nil || !strings.Contains(result, `"action":"skipped"`) {
		t.Fatalf("未映射的表情应跳过，得到 %s, err = %v", result, err)
	}
	rt.sendFinalizeReaction(ctx, event, "🌻", "")
	rt.sendFinalizeReaction(ctx, event, "🌹", "")
	calls := recordedCallsByAction(channel.callsSnapshot(), "set_msg_emoji_like")
	if len(calls) != 1 || calls[0].params["emoji_id"] != "127801" {
		t.Fatalf("calls = %#v", calls)
	}
	// 同一个表情贴第二次、贴不了的表情都没有发出去，不能记成贴过。
	rt.sendFinalizeReaction(ctx, event, "🌹", "")
	rt.sendFinalizeReaction(ctx, event, "🇨🇳", "")

	next := event
	next.MessageID, next.Time = "8802", event.Time+60
	cfg := rt.effectiveConfigForEvent(next)
	var narrations []MessageEvent
	for _, item := range rt.promptContextHistory(next, cfg) {
		if isReactionHistoryEvent(item) {
			narrations = append(narrations, item)
		}
	}
	if len(narrations) != 1 {
		t.Fatalf("narrations = %#v", narrations)
	}
	messages := rt.renderPromptHistoryEvent(ctx, next, narrations[0], cfg, true)
	if len(messages) != 1 || messages[0].Role != llm.RoleUser ||
		!strings.HasSuffix(messages[0].Content, "] [贴表情] 你 给 小明（10005） 的 #8801 贴了 🌹") || strings.Contains(messages[0].Content, "local-reaction") {
		t.Fatalf("rendered = %#v", messages)
	}
	if assistantHistoryEvent(narrations[0], "10000") || recallableOutboundMessageID(narrations[0]) != "" {
		t.Fatal("贴表情不能算发言，也不能拿去撤回")
	}
}

// 贴表情不算说话也不算有人接话：接话判断读到的历史和没贴时一样。
func TestSentReactionStaysOutOfRoutingHistory(t *testing.T) {
	rt, _, event := reactionHistoryRuntime()
	next := event
	next.MessageID, next.Time = "8802", event.Time+60
	before := len(rt.contextHistory(next))
	rt.sendFinalizeReaction(context.Background(), event, "424", "")
	if after := rt.contextHistory(next); len(after) != before {
		t.Fatalf("routing history = %#v", after)
	}
	if got := rt.ruleTriggerHistory(next); len(got) != before {
		t.Fatalf("rule trigger history = %#v", got)
	}
	if payload := rt.proactiveReplyPayload(next, "然后呢"); payload.LastBotMessage != nil {
		t.Fatalf("reaction counted as bot message: %#v", payload.LastBotMessage)
	}
}

// 失败的不记。
func TestFailedReactionIsNotRemembered(t *testing.T) {
	rt, _, event := reactionHistoryRuntime()
	rt.sendFinalizeReaction(context.Background(), event, "🔥", "99999")
	for _, item := range rt.promptContextHistory(MessageEvent{ProfileID: "qq-bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20002", SelfID: "10000", Time: event.Time + 1}, rt.effectiveConfigForEvent(event)) {
		if isReactionHistoryEvent(item) {
			t.Fatalf("failed reaction remembered: %#v", item)
		}
	}
}

func TestReactionTurnKeepsQuestionAndReplyTogether(t *testing.T) {
	question := MessageEvent{Kind: EventKindGroup, UserID: "10005", MessageID: "1", Time: 100, RawMessage: "在吗"}
	reaction := MessageEvent{Kind: EventKindGroup, SubType: reactionHistorySubType, UserID: "10000", MessageID: "local-reaction-1", Time: 101, Outbound: true}
	reply := MessageEvent{Kind: EventKindGroup, UserID: "10000", MessageID: "2", Time: 101, RawMessage: "在", Outbound: true}
	if turns := groupHistoryContextTurns([]MessageEvent{question, reaction, reply}, 200, "10000"); len(turns) != 1 || len(turns[0].events) != 3 {
		t.Fatalf("turns = %#v", turns)
	}
}

func TestReactionLabel(t *testing.T) {
	for _, item := range []struct{ raw, sent, want string }{
		{"㊗️", "12951", "㊗️"}, {"12951", "12951", "㊗"}, {"128557", "128557", "😭"},
		{"424", "424", "续标识"}, {"124", "124", "OK"}, {"9999", "9999", "✏"}, {"351", "351", "QQ 表情 351"}, {"🔥", "🔥", "🔥"},
	} {
		if got := reactionLabel(item.raw, item.sent); got != item.want {
			t.Errorf("reactionLabel(%q, %q) = %q, want %q", item.raw, item.sent, got, item.want)
		}
	}
}
