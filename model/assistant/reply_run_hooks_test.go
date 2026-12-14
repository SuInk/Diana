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
	hooks := newReplyRunHooks(false, false)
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

func TestReplyRunHooksTelegramRichHint(t *testing.T) {
	hooks := newReplyRunHooks(false, false)
	req := llm.GenerateRequest{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "讲讲原理"}},
		Tools:    []llm.ToolDefinition{{Name: agent.FinalizeToolName, Parameters: map[string]any{"properties": map[string]any{"rich": map[string]any{"type": "string"}}}}},
	}
	for _, afterTool := range []bool{false, true} {
		if afterTool {
			hooks.AfterToolCall(t.Context(), agent.Step{Tool: "lookup"})
		}
		got, err := hooks.PrepareRequest(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		last := got.Messages[len(got.Messages)-1]
		if last.Role != llm.RoleSystem || !last.TrailingSystem || !last.Transient || last.Content != telegramRichDeliveryHint || got.ToolChoice != "" {
			t.Fatalf("unexpected guidance: %+v", last)
		}
		if afterTool && !strings.Contains(got.Messages[len(got.Messages)-2].Content, "</tool_status>") {
			t.Fatal("missing tool status before guidance")
		}
		if len(req.Messages) != 1 {
			t.Fatal("changed canonical messages")
		}
	}
	req.ToolChoice = "lookup"
	got, err := hooks.PrepareRequest(t.Context(), req)
	if err != nil || requestMessagesContain(got.Messages, telegramRichDeliveryHint) {
		t.Fatal("hint on forced tool call")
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
		if strings.Contains(head, "群聊口径：") || strings.Contains(head, "私聊口径：") {
			t.Fatalf("%s/%s: legacy casual-take wall should no longer bloat head", tc.platform, tc.kind)
		}
	}
}

func TestHumanlikeNaturalnessPromptContracts(t *testing.T) {
	if !strings.Contains(casualVerificationExemptionRule, "硬翻历史记录") || !strings.Contains(casualVerificationExemptionRule, "精确时间差") || !strings.Contains(casualVerificationExemptionRule, "主动查证原文") {
		t.Fatalf("casual verification rule should avoid history grep/timestamp math while encouraging exploration: %q", casualVerificationExemptionRule)
	}
	if !strings.Contains(replyConversationalIntentRule, "裸缩写") {
		t.Fatal("conversational intent rule should ask to disambiguate bare abbreviations without context")
	}
	if !strings.Contains(memorySummaryRulesPrompt, "口癖") || !strings.Contains(sessionThreadPromptPrefix, "旧口癖") {
		t.Fatal("session thread rules must prevent speech quirks from leaking into standing group rules")
	}
}

func TestReplyRunHooksFirstLookup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		web          bool
		tool, choice string
		want         bool
	}{
		{"available", true, agent.SearchFamilyName, "", true},
		{"chat only", false, agent.SearchFamilyName, "", false},
		{"not offered", true, "send", "", false},
		{"forced", true, agent.SearchFamilyName, "send", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hooks := newReplyRunHooks(false, tc.web)
			req := llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "问题"}}, Tools: []llm.ToolDefinition{{Name: tc.tool}}, ToolChoice: tc.choice}
			for i := 0; i < 2; i++ {
				got, err := hooks.PrepareRequest(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				last := got.Messages[len(got.Messages)-1]
				if (last.Content == firstLookupHint) != (i == 0 && tc.want) || last.Content == firstLookupHint && !last.Transient {
					t.Fatalf("round %d: %+v", i, last)
				}
			}
			if len(req.Messages) != 1 || req.Messages[0].Content != "问题" {
				t.Fatal("改写了原始消息")
			}
		})
	}
}

type lookupTestTool struct{ chatGatewayStubTool }

func (*lookupTestTool) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []string{"query"}}
}

func TestChatGatewayFirstLookupDoesNotAddModelTurn(t *testing.T) {
	cfg := DefaultBotConfig()
	for _, lookup := range []bool{false, true} {
		tool := &lookupTestTool{chatGatewayStubTool{name: agent.WebSearchToolName, output: `{"total_results":1,"results":[{"title":"查到的公开资料","url":"https://example.org"}]}`}}
		reg := agent.NewToolRegistry(tool)
		reg.RegisterFamily(assistantSearchToolFamily())
		provider := &chatGatewayScriptProvider{handler: func(_ context.Context, index int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			if index > 1 || index == 1 && !lookup {
				t.Fatal("多余的模型调用")
			}
			if requestMessagesContain(req.Messages, firstLookupHint) != (index == 0) {
				t.Fatalf("第 %d 步首轮提示异常", index)
			}
			if lookup && index == 0 {
				return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "a", Name: agent.SearchFamilyName, Arguments: map[string]any{"action": "web", "query": "公开资料"}}}}, nil
			}
			if lookup && !requestMessagesContain(req.Messages, "查到的公开资料") {
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						t.Log(m.Content)
					}
				}
				t.Fatalf("未收到工具结果 called=%d", tool.called)
			}
			return &llm.GenerateResponse{Text: "完成"}, nil
		}}
		rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
		ctx, _ := withTranscriptUndo(context.Background())
		event := MessageEvent{Kind: EventKindGroup, UserID: "111", GroupID: "222", MessageID: "333", ToMe: true}
		text, err := rt.generateReply(ctx, cfg, event, RelationshipPolicy{}, []llm.Message{{Role: llm.RoleUser, Content: "问题", Priority: llm.MessagePriorityCurrent}}, reg)
		if err != nil || text != "完成" || len(provider.calls) != 1+tool.called || (tool.called == 1) != lookup {
			t.Fatalf("lookup=%v reply=%q err=%v calls=%d tool=%d", lookup, text, err, len(provider.calls), tool.called)
		}
	}
}

func TestReplyRunHooksOnlyShowDeliveredSendText(t *testing.T) {
	ctx := t.Context()
	hooks := newReplyRunHooks(false, false)
	for _, step := range []agent.Step{
		{Tool: "send", Input: map[string]any{"messages": []string{"未确认的草稿"}}, Output: "已发送"},
		{Tool: "send", Error: "blocked", SentText: "发送失败"},
		{Tool: "send", Skipped: true, SentText: "未执行"},
		{Tool: "lookup", SentText: "其他工具"},
	} {
		hooks.AfterToolCall(ctx, step)
	}
	note := func() string {
		req, err := hooks.PrepareRequest(ctx, llm.GenerateRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return req.Messages[0].Content
	}
	if got := note(); strings.Contains(got, `"text"`) || strings.Contains(got, "未确认的草稿") || strings.Contains(got, "不要重复") {
		t.Fatalf("unexpected progress: %s", got)
	}
	hooks.AfterToolCall(ctx, agent.Step{Tool: "send", SentText: "先核对来源"})
	hooks.AfterToolCall(ctx, agent.Step{Tool: "render", Error: "empty"})
	hooks.AfterToolCall(ctx, agent.Step{Tool: "send", SentText: strings.Repeat("图", 201) + "文末"})
	got := note()
	if !strings.Contains(got, `"text":"先核对来源"`) || !strings.Contains(got, strings.Repeat("图", 200)+"...") || strings.Contains(got, "文末") || !strings.Contains(got, "不要重复") {
		t.Fatalf("bad progress: %s", got)
	}
	for range 12 {
		hooks.AfterToolCall(ctx, agent.Step{Tool: "lookup"})
	}
	if got := note(); strings.Contains(got, `"text"`) || strings.Contains(got, "不要重复") {
		t.Fatalf("stale progress: %s", got)
	}
}
