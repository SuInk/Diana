// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func replyTargetTestRuntime() (*Runtime, BotConfig) {
	cfg := BotConfig{Name: "Diana", BotAccount: "10000", Platform: PlatformOneBotV11}.WithDefaults()
	return NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil), cfg
}

// 机器人自己的发言记下在回谁；提醒、推送、主动开口和私聊没有回复对象。
func TestOutgoingHistoryRecordsReplyTarget(t *testing.T) {
	r, _ := replyTargetTestRuntime()
	source := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", SelfID: "10000", UserID: "50001", SenderName: "晴天", MessageID: "12", Time: 100}
	if got := r.outgoingHistoryEvent(source, OutgoingMessage{Text: "是月季"}).ReplyTarget.label(); got != "晴天（50001）#12" {
		t.Fatalf("回复对象 = %q", got)
	}
	private := source
	private.Kind, private.GroupID = EventKindPrivate, ""
	for name, event := range map[string]MessageEvent{
		"私聊": private,
		"提醒": reminderSourceEvent(Reminder{Platform: PlatformOneBotV11, GroupID: "20001", UserID: "50001", Message: "喝水"}),
	} {
		if got := r.outgoingHistoryEvent(event, OutgoingMessage{Text: "喝水"}).ReplyTarget; got != nil {
			t.Errorf("%s不该有回复对象: %+v", name, got)
		}
	}
	ctx := context.Background()
	r.rememberOutgoingWithMessageID(ctx, source, OutgoingMessage{Text: "回你的"}, "13")
	r.rememberOutgoingWithMessageID(withProactiveInitiative(ctx, "i1"), source, OutgoingMessage{Text: "主动说的"}, "14")
	history, _ := r.sessionContextHistory(source)
	if len(history) != 2 || history[0].ReplyTarget == nil || history[1].ReplyTarget != nil {
		t.Fatalf("主动开口的不该有回复对象: %+v", history)
	}
}

// 历史里标出回复对象；带平台引用的已经写明了，不再标。接连回两个人的话不合并。
func TestStableHistoryShowsReplyTarget(t *testing.T) {
	r, cfg := replyTargetTestRuntime()
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", SelfID: "10000", UserID: "50001", MessageID: "99", Time: 500}
	own := func(id, text, target string, at int64) MessageEvent {
		item := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", SelfID: "10000", UserID: "10000", MessageID: id, Time: at, Outbound: true,
			RawMessage: text, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}}}
		if target != "" {
			item.ReplyTarget = &ReplyTarget{MessageID: target, UserID: "5000" + target, SenderName: "群友[主人]"}
		}
		return item
	}
	quoted := own("6", "引用着回", "3", 400)
	quoted.Segments = append([]MessageSegment{{Type: "reply", Data: map[string]string{"id": "3"}}}, quoted.Segments...)
	history := []MessageEvent{own("2", "回第一个人", "1", 100), own("4", "回第二个人", "2", 101), own("5", "接着回第二个人", "2", 102), quoted}
	messages, _ := r.stableGroupHistory(context.Background(), event, cfg, history, true, nil)
	messages = sanitizeChatGatewayHistoryMessages(messages, nil, false)
	messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "当前", Priority: llm.MessagePriorityCurrent})
	got := r.transcriptContext("k", event, cfg, messages).messages[0].Content
	assertOrder(t, got, "#2] Diana（10000）[you] 回复 ", "（50001）#1: 回第一个人", "#4] Diana（10000）[you] 回复 ", "（50002）#2: 回第二个人\n接着回第二个人", "#6] Diana（10000）[you]: ", "引用着回")
	if strings.Contains(got, "[主人]") {
		t.Fatalf("昵称里的身份标记要中和: %s", got)
	}
}

// 回复对象带着账号，开了隐私代理也要换成别名。
func TestReplyTargetIsRegisteredForPrivacy(t *testing.T) {
	scope := newIdentityPrivacyScopeWithSalt("test-salt")
	scope.registerEvent(MessageEvent{Kind: EventKindGroup, UserID: "10020010000", ReplyTarget: &ReplyTarget{MessageID: "7654321", UserID: "10020050001"}})
	if got := scope.protectText("[you] 回复 晴天（10020050001）#7654321: 好"); strings.Contains(got, "10020050001") {
		t.Fatalf("账号没有换成别名: %s", got)
	}
}
