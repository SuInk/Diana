// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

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
