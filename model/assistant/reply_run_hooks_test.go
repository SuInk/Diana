// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestReplyRunHooksSkipEmptyLedgerAndAppendAfterTools(t *testing.T) {
	hooks := newReplyRunHooks()
	ctx := context.Background()
	request := llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "stable", CacheBreakpoint: true}, {Role: llm.RoleUser, Content: "current"}}}
	first, err := hooks.PrepareRequest(ctx, request)
	if err != nil || len(first.Messages) != 2 {
		t.Fatalf("expected no ephemeral ledger before any tool runs, got request=%+v err=%v", first, err)
	}
	hooks.AfterToolCall(ctx, agent.Step{Tool: "chat_history", Input: map[string]any{"scope": "current", "group_id": "group-1", "token": "secret", "query": "private question"}, Error: "denied", Skipped: true})
	second, err := hooks.PrepareRequest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Messages) != 3 || second.Messages[1].Content != "current" || !second.Messages[0].CacheBreakpoint {
		t.Fatalf("expected ephemeral ledger appended after current user message without mutating prefix: %+v", second.Messages)
	}
	note := second.Messages[2].Content
	if !strings.Contains(note, `"status":"not_executed"`) || !strings.Contains(note, `"group_id":"group-1"`) || strings.Contains(note, "secret") || strings.Contains(note, "private question") {
		t.Fatalf("bad ledger: %s", note)
	}
	if len(request.Messages) != 2 || request.Messages[1].Content != "current" {
		t.Fatal("changed canonical history")
	}
	for i := 0; i < 20; i++ {
		hooks.AfterToolCall(ctx, agent.Step{Tool: "lookup"})
	}
	bounded, _ := hooks.PrepareRequest(ctx, request)
	if !strings.Contains(bounded.Messages[len(bounded.Messages)-1].Content, `"omitted":9`) {
		t.Fatal("unbounded execution context")
	}
	batch := llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "one", Name: "lookup"}, {ID: "two", Name: "lookup"}}},
		{Role: llm.RoleTool, ToolCallID: "one"},
		{Role: llm.RoleTool, ToolCallID: "two"},
	}}
	prepared, _ := hooks.PrepareRequest(ctx, batch)
	if prepared.Messages[1].ToolCallID != "one" || prepared.Messages[2].ToolCallID != "two" || prepared.Messages[3].Role != llm.RoleSystem {
		t.Fatal("execution context split a native tool batch")
	}
}

// 富文本排版与群聊/私聊口径现在一次性写在稳定系统头，不再每轮重复塞进尾部检查。
func TestHeadIncludesPlatformRichTextAndKindSpecificCasualTake(t *testing.T) {
	for _, tc := range []struct {
		platform    string
		kind        EventKind
		wantRich    bool
		wantGroup   bool
		wantPrivate bool
	}{
		{PlatformTelegram, EventKindGroup, true, true, false},
		{PlatformOneBotV11, EventKindGroup, false, true, false},
		{PlatformTelegram, EventKindPrivate, true, false, true},
	} {
		cfg := BotConfig{Platform: tc.platform, AgentEnabled: true}.WithDefaults()
		rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		event := MessageEvent{Kind: tc.kind, Platform: tc.platform, GroupID: "100", UserID: "u1"}
		head, _ := rt.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
		if strings.Contains(head, replyRichTextLayoutRule) != tc.wantRich {
			t.Fatalf("%s/%s: rich text layout in head=%v, want %v", tc.platform, tc.kind, !tc.wantRich, tc.wantRich)
		}
		if strings.Contains(head, replyCasualTakeRule) != tc.wantGroup {
			t.Fatalf("%s/%s: group casual take in head=%v, want %v", tc.platform, tc.kind, !tc.wantGroup, tc.wantGroup)
		}
		if strings.Contains(head, replyPrivateCasualTakeRule) != tc.wantPrivate {
			t.Fatalf("%s/%s: private casual take in head=%v, want %v", tc.platform, tc.kind, !tc.wantPrivate, tc.wantPrivate)
		}
	}
}

func TestHumanlikeNaturalnessPromptContracts(t *testing.T) {
	if !strings.Contains(casualVerificationExemptionRule, "硬翻历史记录") || !strings.Contains(casualVerificationExemptionRule, "精确时间差") || !strings.Contains(casualVerificationExemptionRule, "主动查证原文") {
		t.Fatalf("casual verification rule should avoid history grep/timestamp math while encouraging exploration: %q", casualVerificationExemptionRule)
	}
	if !strings.Contains(replyConversationalIntentRule, "裸缩写") || !strings.Contains(replyCasualTakeRule, "裸缩写") {
		t.Fatal("conversational intent and group casual rule should ask to disambiguate bare abbreviations without context")
	}
	if !strings.Contains(memorySummaryRulesPrompt, "口癖") || !strings.Contains(sessionThreadPromptPrefix, "旧口癖") {
		t.Fatal("session thread rules must prevent speech quirks from leaking into standing group rules")
	}
}
