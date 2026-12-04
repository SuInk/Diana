// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 验证续接时系统状态差量和背景增量排在新到达的群聊历史之前，让「刚发生的群聊上文」紧贴着「当前 @ 消息」，
// 且续接不再重复注入后台滚动的会话便签（【当前会话进行状态】）。
func TestAppendContextContinuationKeepsFreshHistoryAdjacentToCurrentMessage(t *testing.T) {
	first := appendTestTurn(
		[]string{"[历史 10:00] 甲: 早"},
		"【当前心情】\n今天状态不错。",
		"【当前需要回复的消息】甲: 在吗",
	)
	log := appendTestLog(t, first, "在的")

	second := []llm.Message{
		first[0],
		{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早"},
		{Role: llm.RoleUser, Content: "[历史 10:05] 乙: 我手头还薅了一堆单片机", CacheBreakpoint: true},
		{Role: llm.RoleUser, Content: sessionThreadPromptPrefix + "之前在聊吉他单块", Priority: llm.MessagePrioritySummary},
		{Role: llm.RoleSystem, Content: "【当前发言者适用的工具规则】[版本:abc123]\n新规则内容", Priority: llm.MessagePrioritySystem, TrailingSystem: true},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】甲: @Diana 什么是单片机", Priority: llm.MessagePriorityCurrent},
	}

	cont := continueFrom(log, second)
	if cont == nil {
		t.Fatal("expected continuation")
	}
	for _, msg := range cont.Append {
		if strings.HasPrefix(msg.Content, sessionThreadPromptPrefix) {
			t.Fatalf("continuation must skip session thread summary: %#v", msg)
		}
	}
	if len(cont.Append) < 3 {
		t.Fatalf("expected system delta + fresh history + current message, got %#v", cont.Append)
	}
	historyIdx, currentIdx, sysIdx := -1, -1, -1
	for i, msg := range cont.Append {
		switch {
		case strings.Contains(msg.Content, "我手头还薅了一堆单片机"):
			historyIdx = i
		case strings.Contains(msg.Content, "什么是单片机"):
			currentIdx = i
		case msg.Role == llm.RoleSystem && strings.Contains(msg.Content, "新规则内容"):
			sysIdx = i
		}
	}
	if sysIdx < 0 || historyIdx < 0 || currentIdx < 0 {
		t.Fatalf("missing expected messages: sys=%d history=%d current=%d append=%#v", sysIdx, historyIdx, currentIdx, cont.Append)
	}
	if !(sysIdx < historyIdx && historyIdx+1 == currentIdx) {
		t.Fatalf("fresh history must sit directly adjacent to current @ message after system deltas: sys=%d history=%d current=%d append=%#v", sysIdx, historyIdx, currentIdx, cont.Append)
	}
}

// 验证 Telegram 4096 限制放在静态 systemHead 中，不再在当前消息前额外插一条独立的尾部 system 消息。
func TestTelegramBudgetLivesInStaticHeadWithoutDuplicateTrailingMessage(t *testing.T) {
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, BotAccount: "42", MaxReplyChars: 8000}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	head, _ := rt.systemPromptPartsWithRelationshipAndAgentTools(
		MessageEvent{ProfileID: "tg-bot", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "u1"},
		nil, false, RelationshipPolicy{}, true, nil,
	)
	if !strings.Contains(head, "4096") {
		t.Fatalf("Telegram systemHead should carry platform capacity rule: %s", head)
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "【当前需要回复的消息】甲: 哈喽", Priority: llm.MessagePriorityCurrent},
	}
	got := withReplyGenerationBudgetForConfig(messages, cfg)
	if len(got) != len(messages) {
		t.Fatalf("should not inject duplicate trailing Telegram budget message: len=%d want=%d msgs=%#v", len(got), len(messages), got)
	}
}
