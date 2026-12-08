// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDefaultContextWindowIs128K(t *testing.T) {
	if DefaultContextWindowTokens != 128000 || DefaultMaxContextTokens != 128000 {
		t.Fatalf("default context window/max = %d/%d, want 128000/128000", DefaultContextWindowTokens, DefaultMaxContextTokens)
	}
}

func TestApplyContextBudgetPreservesLayeredPriorities(t *testing.T) {
	req := GenerateRequest{
		MaxOutputTokens: 64,
		Messages: []Message{
			{Role: RoleSystem, Content: "系统规则" + strings.Repeat("甲", 90), Priority: MessagePrioritySystem},
			{Role: RoleUser, Content: "长期记忆" + strings.Repeat("乙", 90), Priority: MessagePriorityMemory},
			{Role: RoleUser, Content: "压缩摘要" + strings.Repeat("丙", 90), Priority: MessagePrioritySummary},
			{Role: RoleUser, Content: "最旧历史" + strings.Repeat("丁", 220), Priority: MessagePriorityHistory},
			{Role: RoleUser, Content: "较新历史" + strings.Repeat("戊", 120), Priority: MessagePriorityHistory},
			{Role: RoleUser, Content: "当前问题" + strings.Repeat("己", 40), Priority: MessagePriorityCurrent},
		},
	}
	const window = 576
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: window, MaxContextTokens: window}
	inputBudget := int64(window - 64 - contextBudgetSafetyReserve)
	requireOverBudget(t, req.Messages, inputBudget)

	got := applyContextBudget(req, cfg)
	joined := messageTextForTest(got.Messages)
	for _, want := range []string{"系统规则", "长期记忆", "压缩摘要", "当前问题"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("budgeted messages missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "最旧历史") {
		t.Fatalf("old history should be removed before layered memory: %s", joined)
	}
	if tokens := estimateMessagesTokens(got.Messages); tokens > inputBudget {
		t.Fatalf("estimated tokens = %d, budget = %d", tokens, inputBudget)
	}
}

// requireOverBudget 确认场景确实超出预算。
//
// 这两个裁剪测试的窗口是按当时的估算器手工标定的字面量。估算器一旦调准（中文那档
// 从每字 2 token 降到 7/8），同样的文本就全装得下，裁剪逻辑一次都不会执行，断言
// 却还是绿的——测试会安静地退化成一个空壳。宁可在这里显式炸掉，也不要让它假装还
// 在守着裁剪顺序。
func requireOverBudget(t *testing.T, messages []Message, inputBudget int64) {
	t.Helper()
	if tokens := estimateMessagesTokens(messages); tokens <= inputBudget {
		t.Fatalf("scenario no longer exceeds the budget (%d <= %d): the trimming path is untested, retune the window", tokens, inputBudget)
	}
}

func TestContextBudgetKeepsLoadedContractsInlineAfterHistoryDrops(t *testing.T) {
	const contract = "<system_note>\n系统补充指令，不是用户发言。\n当前群会话已经加载、可直接通过 tools_execute 调用的完整契约：\n" +
		`[{"name":"alpha","description":"lookup","inputSchema":{"type":"object"}}]`
	req := GenerateRequest{MaxOutputTokens: 64, Messages: []Message{
		{Role: RoleSystem, Content: "fixed-agent " + strings.Repeat("protocol ", 2000), Priority: MessagePrioritySystem},
		{Role: RoleSystem, Content: "fixed-persona", Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: "history-question " + strings.Repeat("history ", 2000), Priority: MessagePriorityHistory, ContextGroup: "history"},
		{Role: RoleAssistant, Content: "history-answer", Priority: MessagePriorityHistory, ContextGroup: "history", CacheBreakpoint: true},
		{Role: RoleUser, Content: contract, Priority: MessagePrioritySystem},
		{Role: RoleSystem, Content: "runtime-clock", Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: "current-input", Priority: MessagePriorityCurrent, CacheBreakpoint: true},
	}}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: 1024, MaxContextTokens: 1024}
	inputBudget := InputTokenBudget(1024, 64)
	requireOverBudget(t, req.Messages, inputBudget)
	got := applyContextBudget(req, cfg)
	if EstimateRequestInputTokens(got) > inputBudget {
		t.Fatal("narrow context budget exceeded")
	}
	if strings.Contains(messageTextForTest(got.Messages), "history-question") || strings.Contains(messageTextForTest(got.Messages), "history-answer") {
		t.Fatal("fixture must evict history to exercise consecutive leading system messages")
	}
	if last := got.Messages[len(got.Messages)-1]; last.Content != "current-input" || !last.CacheBreakpoint || currentInputIndex(got.Messages) != len(got.Messages)-1 {
		t.Fatalf("contracts displaced current input: %#v", got.Messages)
	}
	system, chat := splitSystemPrompt(got.Messages)
	if strings.Contains(system, "完整契约") || strings.Contains(system, "runtime-clock") {
		t.Fatalf("budgeting hoisted volatile tail into system: %s", system)
	}
	if len(chat) != 3 || chat[0].Content != contract || chat[0].Role != RoleUser || chat[0].Priority != MessagePrioritySystem {
		t.Fatalf("loaded contracts lost priority, content, or position after trimming: %#v", chat)
	}
	wire := openAIChatCompletionMessages(got.Messages, nil)
	if wire[len(wire)-3].Role != "user" || wire[len(wire)-3].Content != contract || wire[len(wire)-1].Content != "current-input" {
		t.Fatalf("narrow-budget wire order changed: %#v", wire)
	}
}

func TestApplyContextBudgetReservesToolSchemas(t *testing.T) {
	tools := []ToolDefinition{{
		Name:        "large_lookup",
		Description: strings.Repeat("large schema description ", 500),
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"query": map[string]any{"type": "string", "description": strings.Repeat("query field ", 300)},
		}},
	}}
	req := GenerateRequest{MaxOutputTokens: 1024, Tools: tools, Messages: []Message{
		{Role: RoleSystem, Content: "system"},
		{Role: RoleUser, Content: strings.Repeat("old history ", 6000), Priority: MessagePriorityHistory},
		{Role: RoleUser, Content: "current question", Priority: MessagePriorityCurrent},
	}}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: 16384, MaxContextTokens: 16384}
	got := applyContextBudget(req, cfg)
	if estimated := EstimateRequestInputTokens(got); estimated > InputTokenBudget(16384, 1024) {
		t.Fatalf("request estimate %d exceeds input budget", estimated)
	}
	if gotCost := EstimateRequestInputTokens(got); gotCost+estimateTextTokens(strings.Repeat("old history ", 5000)) <= InputTokenBudget(16384, 1024) {
		t.Fatal("history did not yield meaningful space to the persistent tool schema")
	}
	if !strings.Contains(messageTextForTest(got.Messages), "current question") {
		t.Fatal("current input was lost")
	}
}

func TestContextBudgetKeepsToolCallBatchAtomicWithoutExplicitGroup(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: "question", Priority: MessagePriorityHistory},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call-1", Name: "lookup", Arguments: map[string]any{"query": strings.Repeat("x", 300)}}}, Priority: MessagePriorityHistory},
		{Role: RoleTool, ToolCallID: "call-1", ToolName: "lookup", Content: strings.Repeat("result ", 600), Priority: MessagePriorityHistory},
		{Role: RoleUser, Content: "current", Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 256)
	for _, message := range got {
		if len(message.ToolCalls) > 0 || message.Role == RoleTool {
			t.Fatalf("partial tool exchange survived: %#v", got)
		}
	}
}

func TestValidateGenerateRequestRejectsImpossibleFixedFootprint(t *testing.T) {
	req := GenerateRequest{
		Model:            "test",
		MaxContextTokens: 2048,
		MaxOutputTokens:  1024,
		Messages:         []Message{{Role: RoleUser, Content: "current"}},
		Tools:            []ToolDefinition{{Name: "huge", Description: strings.Repeat("schema ", 3000), Parameters: map[string]any{"type": "object"}}},
	}
	if err := validateGenerateRequest(req); err == nil || !strings.Contains(err.Error(), "loaded tool schemas") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestContextBudgetRetainsRecentHistoryAndMemoryUnderOversizedAgentPrompts(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: "Agent 协议\n" + strings.Repeat("工具定义与执行规则。", 1800), Priority: MessagePrioritySystem},
		{Role: RoleSystem, Content: "Diana 系统提示\n" + strings.Repeat("人格与群聊规则。", 1400), Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: "【当前发言者长期记忆】\n喜欢测试上下文保留。" + strings.Repeat("长期事实。", 500), Priority: MessagePriorityMemory},
	}
	for index := 1; index <= 19; index++ {
		messages = append(messages, Message{
			Role:     RoleUser,
			Content:  fmt.Sprintf("【历史参考消息 %02d】用户在讨论连续话题。%s", index, strings.Repeat("上下文。", 45)),
			Priority: MessagePriorityHistory,
		})
	}
	messages = append(messages,
		Message{Role: RoleSystem, Content: "当前运行时钟：2026-08-14 00:30:00", Priority: MessagePrioritySystem},
		Message{Role: RoleUser, Content: "【当前需要回复的消息】继续刚才的话题。", Priority: MessagePriorityCurrent},
	)

	const window = 10240
	req := GenerateRequest{Messages: messages, MaxOutputTokens: 1024}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: window, MaxContextTokens: window}
	budget := int64(window - 1024 - contextBudgetSafetyReserve)
	requireOverBudget(t, messages, budget)

	got := applyContextBudget(req, cfg)
	joined := messageTextForTest(got.Messages)
	if !strings.Contains(joined, "【当前发言者长期记忆】") {
		t.Fatalf("structured memory was completely discarded: %s", joined)
	}
	historyCount := 0
	for _, message := range got.Messages {
		if strings.Contains(message.Content, "【历史参考消息") {
			historyCount++
		}
	}
	if historyCount < minimumRecentHistoryCount {
		t.Fatalf("retained history = %d, want at least %d; messages = %#v", historyCount, minimumRecentHistoryCount, got.Messages)
	}
	if !strings.Contains(joined, "【历史参考消息 19】") {
		t.Fatalf("most recent history was not retained: %s", joined)
	}
	if strings.Contains(joined, "【历史参考消息 01】") {
		t.Fatalf("oldest history displaced newer context: %s", joined)
	}
	for _, want := range []string{"Agent 协议", "Diana 系统提示", "当前运行时钟", "【当前需要回复的消息】"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("budgeted messages missing %q: %s", want, joined)
		}
	}
	if tokens := estimateMessagesTokens(got.Messages); tokens > budget {
		t.Fatalf("estimated tokens = %d, budget = %d", tokens, budget)
	}
}

func TestApplyContextBudgetCannotExceedModelWindow(t *testing.T) {
	req := GenerateRequest{
		Model:           "test-model",
		MaxOutputTokens: 256,
		Messages: []Message{
			{Role: RoleSystem, Content: strings.Repeat("system ", 1000)},
			{Role: RoleUser, Content: strings.Repeat("context ", 3000)},
		},
	}
	cfg := ProviderConfig{
		Provider:            ProviderOpenAICompatible,
		ContextWindowTokens: 2048,
		MaxContextTokens:    8192,
	}
	got := applyContextBudget(req, cfg)
	if got.MaxContextTokens != 2048 {
		t.Fatalf("request widened the model window to %d", got.MaxContextTokens)
	}
	// Answering a shortened question beats failing the turn (#518): the plain
	// text current input is cut to fit instead of being rejected.
	inputBudget := int64(2048 - 256 - contextBudgetSafetyReserve)
	if tokens := estimateMessagesTokens(got.Messages); tokens > inputBudget {
		t.Fatalf("estimated tokens = %d, model input budget = %d", tokens, inputBudget)
	}
	if err := validateGenerateRequest(got); err != nil {
		t.Fatalf("shrunk request should pass local validation: %v", err)
	}
}

func TestApplyContextBudgetKeepsSystemAndOversizedCurrentTurn(t *testing.T) {
	req := GenerateRequest{
		Model:           "test-model",
		MaxOutputTokens: 128,
		Messages: []Message{
			{Role: RoleSystem, Content: "系统规则必须保留" + strings.Repeat("甲", 2000)},
			{Role: RoleUser, Content: "旧历史应先丢弃" + strings.Repeat("乙", 2000), Priority: MessagePriorityHistory},
			{Role: RoleUser, Content: "当前问题必须保留" + strings.Repeat("丙", 5000), Priority: MessagePriorityCurrent},
		},
	}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: 2048, MaxContextTokens: 2048}
	got := applyContextBudget(req, cfg)
	joined := messageTextForTest(got.Messages)
	for _, want := range []string{"系统规则必须保留", "当前问题必须保留"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("budgeted messages missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "旧历史应先丢弃") {
		t.Fatalf("history should not displace required messages: %s", joined)
	}
	if err := validateGenerateRequest(got); err != nil {
		t.Fatalf("oversized plain current input should be shortened, not rejected: %v", err)
	}
}

func TestContextBudgetRetentionKeepsCompleteToolExchanges(t *testing.T) {
	for _, priority := range []MessagePriority{MessagePriorityHistory, MessagePriorityRecentHistory, MessagePriorityMemory, MessagePriorityPlugin, MessagePrioritySystem, MessagePriorityCurrent} {
		for _, explicit := range []string{"", "exchange"} {
			t.Run(fmt.Sprintf("priority_%d/group_%s", priority, explicit), func(t *testing.T) {
				messages := []Message{
					{Role: RoleSystem, Content: strings.Repeat("S", 25000)},
					{Role: RoleUser, Content: "old question", Priority: MessagePriorityHistory},
					{Role: RoleAssistant, ContextGroup: explicit, Priority: priority, ToolCalls: []ToolCall{
						{ID: "call-a", Name: "lookup", Arguments: map[string]any{"payload": strings.Repeat("P", 8000)}},
						{ID: "call-b", Name: "lookup", Arguments: map[string]any{"query": "short"}},
					}},
					{Role: RoleTool, ContextGroup: explicit, ToolCallID: "call-a", ToolName: "lookup", Content: "first observation", Priority: priority},
					{Role: RoleTool, ToolCallID: "call-b", ToolName: "lookup", Content: "second observation", Priority: MessagePriorityHistory},
					{Role: RoleUser, Content: "current", Priority: MessagePriorityCurrent},
				}
				for _, budget := range []int64{700, 9744, 16000} {
					got := fitMessagesToTokenBudget(messages, budget)
					assertCompleteBudgetExchanges(t, got)
					for _, message := range got {
						if len(message.ToolCalls) > 0 && fmt.Sprint(message.ToolCalls[0].Arguments["payload"]) != strings.Repeat("P", 8000) {
							t.Fatal("tool-call arguments were rewritten")
						}
					}
				}
			})
		}
	}
}

func assertCompleteBudgetExchanges(t *testing.T, messages []Message) {
	t.Helper()
	calls, results := map[string]int{}, map[string]int{}
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			calls[call.ID]++
		}
		if message.Role == RoleTool {
			results[message.ToolCallID]++
		}
	}
	if fmt.Sprint(calls) != fmt.Sprint(results) {
		t.Fatalf("partial exchange after budgeting: calls=%v results=%v", calls, results)
	}
}

func TestContextBudgetCurrentRequirementsSurviveOptionalContext(t *testing.T) {
	for _, atomic := range []bool{false, true} {
		current := "HEAD " + strings.Repeat("A", 1200) + " MIDDLE_REQUIREMENT " + strings.Repeat("B", 1200) + " TAIL"
		messages := []Message{
			{Role: RoleSystem, Content: "system"},
			{Role: RoleUser, Content: strings.Repeat("optional ", 5000), Priority: MessagePriorityMemory},
			{Role: RoleUser, Content: current, Priority: MessagePriorityCurrent, AtomicText: atomic},
			{Role: RoleUser, Content: "accepted correction", Priority: MessagePriorityCurrent},
		}
		got := fitMessagesToTokenBudget(messages, 1200)
		if got[len(got)-2].Content != current || got[len(got)-1].Content != "accepted correction" || estimateMessagesTokens(got) > 1200 {
			t.Fatalf("optional context displaced the intact request (atomic=%v)", atomic)
		}
		got = fitMessagesToTokenBudget(messages, 200)
		if atomic {
			// Producer-owned atoms are never cut; the footprint stays over budget
			// for local validation to reject.
			if got[len(got)-2].Content != current || estimateMessagesTokens(got) <= 200 {
				t.Fatal("atomic current request must remain whole for local rejection")
			}
			continue
		}
		// Plain text is shortened as a last resort (#518) rather than failing the turn.
		if estimateMessagesTokens(got) > 200 || !strings.Contains(messageTextForTest(got), "HEAD") || got[len(got)-1].Content != "accepted correction" {
			t.Fatalf("oversized plain current request should be shortened to fit: %d tokens", estimateMessagesTokens(got))
		}
	}
}

func TestContextBudgetReservesAtomicSystemBeforeOptionalHistory(t *testing.T) {
	system := Message{Role: RoleSystem, Content: strings.Repeat("atomic system ", 1800), AtomicText: true}
	messages := []Message{system,
		{Role: RoleUser, Content: strings.Repeat("optional history ", 1800), Priority: MessagePriorityHistory},
		{Role: RoleUser, Content: "current", Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 10000)
	if estimateMessagesTokens(got) > 10000 || got[0].Content != system.Content || got[len(got)-1].Content != "current" {
		t.Fatal("optional retention displaced an intact required atom")
	}
}

func TestContextBudgetProtectsUntaggedUserBeforeActiveToolBatch(t *testing.T) {
	current := "head " + strings.Repeat("a", 1200) + " critical middle requirement " + strings.Repeat("b", 1200) + " tail"
	messages := []Message{
		{Role: RoleSystem, Content: "system"},
		{Role: RoleUser, Content: strings.Repeat("old optional ", 5000), Priority: MessagePriorityHistory},
		{Role: RoleUser, Content: current},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "active-call", Name: "lookup"}}},
		{Role: RoleTool, ToolCallID: "active-call", ToolName: "lookup", Content: "result"},
	}
	got := fitMessagesToTokenBudget(messages, 1200)
	assertCompleteBudgetExchanges(t, got)
	if len(got) != 4 || got[1].Content != current || estimateMessagesTokens(got) > 1200 {
		t.Fatal("active continuation silently changed its original user request")
	}
}

func TestContextBudgetNativeContinuationDoesNotBypassRetentionLimit(t *testing.T) {
	large := strings.Repeat("native", 5000)
	for _, format := range []string{"reasoning", "responses", "anthropic"} {
		t.Run(format, func(t *testing.T) {
			historical := Message{Role: RoleAssistant, Content: "native model continuation", Priority: MessagePriorityHistory}
			switch format {
			case "reasoning":
				historical.ReasoningContent = &large
			case "responses":
				historical.ResponsesOutput = []json.RawMessage{json.RawMessage(`{"type":"reasoning","data":"` + large + `"}`)}
			case "anthropic":
				historical.AnthropicThinking = []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"` + large + `"}`)}
			}
			messages := []Message{
				{Role: RoleSystem, Content: strings.Repeat("system ", 2000)},
				{Role: RoleUser, Content: "old question", Priority: MessagePriorityHistory},
				historical,
				{Role: RoleUser, Content: "current", Priority: MessagePriorityCurrent},
			}
			got := fitMessagesToTokenBudget(messages, 9744)
			if estimateMessagesTokens(got) > 9744 {
				t.Fatal("immutable native metadata escaped its retention allocation")
			}
			for _, message := range got {
				if message.ReasoningContent != nil || len(message.ResponsesOutput) > 0 || len(message.AnthropicThinking) > 0 {
					t.Fatal("oversized optional native continuation must be dropped whole")
				}
			}
		})
	}
}

func TestApplyContextBudgetKeepsPluginEvidenceWholeBeforeSystemDetails(t *testing.T) {
	pluginEvidence := "插件证据开始" + strings.Repeat("乙", 300) + "插件证据结束"
	current := "当前问题" + strings.Repeat("丙", 40)
	req := GenerateRequest{
		MaxOutputTokens: 64,
		Messages: []Message{
			{Role: RoleSystem, Content: "通用系统规则" + strings.Repeat("甲", 1000), Priority: MessagePrioritySystem},
			{Role: RoleUser, Content: pluginEvidence, Priority: MessagePriorityPlugin},
			{Role: RoleUser, Content: current, Priority: MessagePriorityCurrent},
		},
	}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: 1024, MaxContextTokens: 1024}
	got := applyContextBudget(req, cfg)
	if len(got.Messages) != 3 {
		t.Fatalf("messages = %#v", got.Messages)
	}
	if got.Messages[1].Content != pluginEvidence {
		t.Fatalf("plugin evidence was trimmed: %q", got.Messages[1].Content)
	}
	if got.Messages[2].Content != current {
		t.Fatalf("current message was trimmed: %q", got.Messages[2].Content)
	}
	if !strings.Contains(got.Messages[0].Content, "上下文已按 token 预算裁剪") {
		t.Fatalf("system details should be trimmed first: %q", got.Messages[0].Content)
	}
	inputBudget := int64(1024 - 64 - contextBudgetSafetyReserve)
	if tokens := estimateMessagesTokens(got.Messages); tokens > inputBudget {
		t.Fatalf("estimated tokens = %d, budget = %d", tokens, inputBudget)
	}
}

func TestApplyContextBudgetReservesVisionTokens(t *testing.T) {
	req := GenerateRequest{
		MaxOutputTokens: 128,
		Messages: []Message{{
			Role:     RoleUser,
			Content:  "看这些图片",
			Priority: MessagePriorityCurrent,
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "看这些图片"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/1.jpg"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/2.jpg"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/3.jpg"},
			},
		}},
	}
	cfg := ProviderConfig{Provider: ProviderOpenAICompatible, ContextWindowTokens: 6000, MaxContextTokens: 6000}
	got := applyContextBudget(req, cfg)
	if len(got.Messages) != 1 {
		t.Fatalf("messages = %#v", got.Messages)
	}
	images := 0
	for _, part := range got.Messages[0].Parts {
		if part.Type == ContentPartImageURL {
			images++
		}
	}
	if images != 3 {
		t.Fatalf("images = %d, want all 3 at low detail; message = %#v", images, got.Messages[0])
	}
	for _, part := range got.Messages[0].Parts {
		if part.Type == ContentPartImageURL && part.Detail != "low" {
			t.Fatalf("image detail = %q, want low; message = %#v", part.Detail, got.Messages[0])
		}
	}
}

func TestContextBudgetKeepsCurrentImageDetailWhenOnlyHistoryOverflows(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: strings.Repeat("旧历史", 3000), Priority: MessagePriorityHistory},
		{Role: RoleUser, Content: "看图", Priority: MessagePriorityCurrent, Parts: []ContentPart{
			{Type: ContentPartText, Text: "看图"},
			{Type: ContentPartImageURL, ImageURL: "https://example.com/current.jpg", Detail: "auto"},
		}},
	}
	got := fitMessagesToTokenBudget(messages, 5000)
	if len(got) != 1 || len(got[0].Parts) != 2 {
		t.Fatalf("budgeted messages = %#v", got)
	}
	if got[0].Parts[1].Detail != "auto" {
		t.Fatalf("current image detail = %q, want auto", got[0].Parts[1].Detail)
	}
}

func TestContextBudgetDropsHistoricalImageLabelWithImage(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: "历史图片", Priority: MessagePriorityMemory, Parts: []ContentPart{
			{Type: ContentPartText, Text: "此消息包含 1 张真实图片"},
			{Type: ContentPartImageURL, ImageURL: "https://example.com/history.jpg", Detail: "low"},
		}},
		{Role: RoleUser, Content: strings.Repeat("当前问题", 200), Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 900)
	joined := messageTextForTest(got)
	if strings.Contains(joined, "此消息包含 1 张真实图片") {
		t.Fatalf("historical image label survived without its image: %#v", got)
	}
}

func TestContextBudgetKeepsHistoricalImageMessageAtomic(t *testing.T) {
	messages := []Message{
		{Role: RoleUser, Content: "两张历史图片", Priority: MessagePriorityPlugin, Parts: []ContentPart{
			{Type: ContentPartText, Text: "此消息包含 2 张真实图片"},
			{Type: ContentPartImageURL, ImageURL: "https://example.com/1.jpg", Detail: "low"},
			{Type: ContentPartImageURL, ImageURL: "https://example.com/2.jpg", Detail: "low"},
		}},
		{Role: RoleUser, Content: strings.Repeat("当前问题", 200), Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 1600)
	for _, message := range got {
		images := 0
		for _, part := range message.Parts {
			if part.Type == ContentPartImageURL {
				images++
			}
		}
		if images == 1 {
			t.Fatalf("historical multi-image message was partially retained: %#v", got)
		}
	}
}

func TestContextBudgetKeepsEightToolImagesTogetherAtDefaultWindow(t *testing.T) {
	parts := []ContentPart{{Type: ContentPartText, Text: "历史原图工具返回了 8 张图片"}}
	for index := 0; index < 8; index++ {
		parts = append(parts, ContentPart{Type: ContentPartImageURL, ImageURL: fmt.Sprintf("https://example.com/%d.jpg", index), Detail: "auto"})
	}
	messages := []Message{
		{Role: RoleSystem, Content: strings.Repeat("系统说明", 500), Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: "历史原图工具返回了 8 张图片", Priority: MessagePriorityPlugin, Parts: parts},
		{Role: RoleUser, Content: "比较这些图片", Priority: MessagePriorityCurrent},
	}
	// 默认窗口下 8 张 auto 图（各 4096）总计约 32K，128K 的预算放得下，
	// 不需要牺牲清晰度。
	got := fitMessagesToTokenBudget(messages, DefaultMaxContextTokens-DefaultMaxOutputTokens-contextBudgetSafetyReserve)
	images := 0
	for _, message := range got {
		for _, part := range message.Parts {
			if part.Type == ContentPartImageURL {
				images++
				if part.Detail != "auto" {
					t.Fatalf("tool image detail = %q, want auto to be preserved at the default window", part.Detail)
				}
			}
		}
	}
	if images != 8 {
		t.Fatalf("budget retained %d of 8 tool images: %#v", images, got)
	}

	// 窗口真的紧张时（小窗口本地模型）仍然整批降级保留，而不是丢图。
	tight := fitMessagesToTokenBudget(messages, 15232)
	images = 0
	for _, message := range tight {
		for _, part := range message.Parts {
			if part.Type == ContentPartImageURL {
				images++
				if part.Detail != "low" {
					t.Fatalf("tight budget must lower detail, got %q", part.Detail)
				}
			}
		}
	}
	if images != 8 {
		t.Fatalf("tight budget retained %d of 8 tool images: %#v", images, tight)
	}
}

func TestContextBudgetKeepsHistoryTurnAtomic(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: strings.Repeat("系统", 80), Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: strings.Repeat("过大的旧问题", 300), Priority: MessagePriorityHistory, ContextGroup: "old"},
		{Role: RoleAssistant, Content: strings.Repeat("过大的旧回答", 300), Priority: MessagePriorityHistory, ContextGroup: "old"},
		{Role: RoleUser, Content: "Melvor Idle 的深渊在哪", Priority: MessagePriorityHistory, ContextGroup: "recent"},
		{Role: RoleAssistant, Content: "先查看地下城列表", Priority: MessagePriorityHistory, ContextGroup: "recent"},
		{Role: RoleUser, Content: "具体入口在哪", Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 700)
	joined := messageTextForTest(got)
	for _, want := range []string{"Melvor Idle 的深渊在哪", "先查看地下城列表", "具体入口在哪"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("atomic recent turn missing %q: %#v", want, got)
		}
	}
	if strings.Contains(joined, "过大的旧问题") || strings.Contains(joined, "过大的旧回答") {
		t.Fatalf("oversized old turn leaked partially: %#v", got)
	}
}

func TestContextBudgetPrefersRecentHistoryOverMemoryAndSummary(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: strings.Repeat("系统", 60), Priority: MessagePrioritySystem},
		{Role: RoleUser, Content: strings.Repeat("长期记忆", 100), Priority: MessagePriorityMemory},
		{Role: RoleUser, Content: strings.Repeat("旧摘要", 100), Priority: MessagePrioritySummary},
		{Role: RoleUser, Content: "刚才用户说密码是 2468", Priority: MessagePriorityRecentHistory, ContextGroup: "recent"},
		{Role: RoleAssistant, Content: "我记住了密码 2468", Priority: MessagePriorityRecentHistory, ContextGroup: "recent"},
		{Role: RoleUser, Content: "我刚说的密码是什么", Priority: MessagePriorityCurrent},
	}
	got := fitMessagesToTokenBudget(messages, 360)
	joined := messageTextForTest(got)
	for _, want := range []string{"刚才用户说密码是 2468", "我记住了密码 2468", "我刚说的密码是什么"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("recent context lost %q: %#v", want, got)
		}
	}
	if strings.Count(joined, "长期记忆") >= 100 || strings.Contains(joined, "旧摘要") {
		t.Fatalf("lower-priority context was not trimmed after recent history: %#v", got)
	}
}

func messageTextForTest(messages []Message) string {
	var parts []string
	for _, message := range messages {
		parts = append(parts, message.Content)
		for _, part := range message.Parts {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}
