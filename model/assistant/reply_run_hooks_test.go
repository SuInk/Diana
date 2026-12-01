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

func TestReplyRunHooksRefreshExpressionBoundary(t *testing.T) {
	for _, rule := range []string{replyUnclosedBracketRule, "只调整括号里的补充，保留句末语气符号。"} {
		cfg := BotConfig{PromptOverrides: PromptOverrides{promptReplyUnclosedBracketSpec.Key: rule}}
		hooks := newReplyRunHooks("", cfg)
		req := llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "old context", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: "current"},
		}}
		for i := 0; i < 2; i++ {
			got, err := hooks.PrepareRequest(context.Background(), req)
			if err != nil || len(got.Messages) != 4 || strings.Count(got.Messages[3].Content, rule) != 1 {
				t.Fatalf("expression reminder missing or duplicated: %+v err=%v", got, err)
			}
			if len(req.Messages) != 2 || got.Messages[2].Content != "current" || !got.Messages[0].CacheBreakpoint {
				t.Fatal("expression reminder changed history, current input or cache prefix")
			}
		}
	}
}

func TestReplyRunHooksUseActualExecutionAndKeepPrivateInputsOut(t *testing.T) {
	hooks := newReplyRunHooks("")
	ctx := context.Background()
	request := llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "stable", CacheBreakpoint: true}, {Role: llm.RoleUser, Content: "current"}}}
	first, err := hooks.PrepareRequest(ctx, request)
	if err != nil || !strings.Contains(first.Messages[1].Content, `"total":0`) {
		t.Fatalf("request=%+v err=%v", first, err)
	}
	hooks.AfterToolCall(ctx, agent.Step{Tool: "chat_history", Input: map[string]any{"scope": "current", "group_id": "group-1", "token": "secret", "query": "private question"}, Error: "denied", Skipped: true})
	second, err := hooks.PrepareRequest(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	note := second.Messages[1].Content
	if !strings.Contains(note, `"status":"not_executed"`) || !strings.Contains(note, `"group_id":"group-1"`) || strings.Contains(note, "secret") || strings.Contains(note, "private question") {
		t.Fatalf("bad ledger: %s", note)
	}
	if len(request.Messages) != 2 || request.Messages[1].Content != "current" || second.Messages[len(second.Messages)-1].Content != "current" || !second.Messages[0].CacheBreakpoint {
		t.Fatal("changed canonical history or cache prefix")
	}
	for i := 0; i < 20; i++ {
		hooks.AfterToolCall(ctx, agent.Step{Tool: "lookup"})
	}
	bounded, _ := hooks.PrepareRequest(ctx, request)
	if !strings.Contains(bounded.Messages[1].Content, `"omitted":9`) {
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

// 会渲染 Markdown 的平台在尾部多一句排版检查，纯文本平台不加。
func TestReplyRunHooksAddRichTextLayoutOnlyWhereRendered(t *testing.T) {
	for _, tc := range []struct {
		platform string
		want     bool
	}{{PlatformTelegram, true}, {PlatformOneBotV11, false}} {
		hooks := newReplyRunHooks("", BotConfig{Platform: tc.platform})
		got, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "current"}}})
		if err != nil {
			t.Fatal(err)
		}
		last := got.Messages[len(got.Messages)-1].Content
		if strings.Contains(last, replyRichTextLayoutRule) != tc.want {
			t.Fatalf("%s: rich text layout check present=%v, want %v", tc.platform, !tc.want, tc.want)
		}
	}
}

// 闲聊表态只贴在群聊的尾部检查里，私聊走独立的私聊闲聊检查。
func TestReplyRunHooksAddCasualTakeOnlyInGroups(t *testing.T) {
	for _, tc := range []struct {
		kind        EventKind
		wantGroup   bool
		wantPrivate bool
	}{
		{EventKindGroup, true, false},
		{EventKindPrivate, false, true},
		{"", false, false},
	} {
		hooks := newReplyRunHooks(tc.kind, BotConfig{Platform: PlatformTelegram})
		got, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "current"}}})
		if err != nil {
			t.Fatal(err)
		}
		last := got.Messages[len(got.Messages)-1].Content
		if strings.Contains(last, replyCasualTakeRule) != tc.wantGroup {
			t.Fatalf("%s: group casual take present=%v, want %v", tc.kind, !tc.wantGroup, tc.wantGroup)
		}
		if strings.Contains(last, replyPrivateCasualTakeRule) != tc.wantPrivate {
			t.Fatalf("%s: private casual take present=%v, want %v", tc.kind, !tc.wantPrivate, tc.wantPrivate)
		}
	}
}

func TestHumanlikeNaturalnessPromptContracts(t *testing.T) {
	if !strings.Contains(appendContextVerifyReminder, "不用翻历史记录") || !strings.Contains(appendContextVerifyReminder, "精确时间差") {
		t.Fatalf("verify reminder should exempt casual banter from history grep and timestamp math: %q", appendContextVerifyReminder)
	}
	if !strings.Contains(replyConversationalIntentRule, "裸缩写") || !strings.Contains(replyCasualTakeRule, "裸缩写") {
		t.Fatal("conversational intent and group pre-output check should ask to disambiguate bare abbreviations without context")
	}
	if !strings.Contains(memorySummaryRulesPrompt, "口癖") || !strings.Contains(sessionThreadPromptPrefix, "旧口癖") {
		t.Fatal("session thread rules must prevent speech quirks from leaking into standing group rules")
	}
}
