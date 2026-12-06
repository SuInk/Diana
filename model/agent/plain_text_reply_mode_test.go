// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type plainTextModeStubTool struct {
	name   string
	calls  int
	output string
}

func (t *plainTextModeStubTool) Name() string { return t.name }
func (t *plainTextModeStubTool) Description() string {
	return "delegate external actions"
}
func (t *plainTextModeStubTool) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{"type": "string"},
		},
		"required": []string{"task"},
	}
}
func (t *plainTextModeStubTool) Run(_ context.Context, _ map[string]any) (string, error) {
	t.calls++
	return t.output, nil
}

type plainTextModeClient struct {
	requests  []llm.GenerateRequest
	responses []*llm.GenerateResponse
}

func (c *plainTextModeClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	idx := len(c.requests) - 1
	if idx < len(c.responses) {
		return c.responses[idx], nil
	}
	return &llm.GenerateResponse{Text: "fallback"}, nil
}

func TestPlainTextReplyModeOmitsSendToolAndAgentSystemPrompt(t *testing.T) {
	tool := &plainTextModeStubTool{name: "demo_tool", output: "ok"}
	client := &plainTextModeClient{
		responses: []*llm.GenerateResponse{
			{Text: "<think>先想一下</think>早 周六怎么起这么早"},
		},
	}
	runner, err := NewRunner(client, Config{MaxSteps: 4, PlainTextReplyMode: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是 Diana，一个群友。", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "你好", Priority: llm.MessagePriorityCurrent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Silent || resp.Text != "早 周六怎么起这么早" {
		t.Fatalf("resp = %q silent=%v, want plain text without think block", resp.Text, resp.Silent)
	}
	if len(client.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(client.requests))
	}
	req := client.requests[0]
	if len(req.Tools) != 1 || req.Tools[0].Name != "demo_tool" {
		t.Fatalf("tools = %#v, want only demo_tool without send", req.Tools)
	}
	for _, msg := range req.Messages {
		if strings.Contains(msg.Content, "内置 Agent") {
			t.Fatalf("PlainTextReplyMode must not inject built-in Agent prompt: %q", msg.Content)
		}
	}
}

func TestPlainTextReplyModeHandlesSilentTagAndToolLoop(t *testing.T) {
	t.Run("silent tag", func(t *testing.T) {
		tool := &plainTextModeStubTool{name: "demo_tool", output: "ok"}
		client := &plainTextModeClient{
			responses: []*llm.GenerateResponse{{Text: "<think>不用回</think>\n<silent/>"}},
		}
		runner, err := NewRunner(client, Config{MaxSteps: 4, PlainTextReplyMode: true}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "你是 Diana。", Priority: llm.MessagePrioritySystem},
				{Role: llm.RoleUser, Content: "[篮球]", Priority: llm.MessagePriorityCurrent},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Silent {
			t.Fatalf("expected silent finish, got text=%q", resp.Text)
		}
	})

	t.Run("silent tag with reason", func(t *testing.T) {
		for raw, want := range map[string]string{
			`<silent reason="在跟别人聊"/>`: "在跟别人聊",
			`<silent reason='只是表情包'>`:  "只是表情包",
			`<silent reason=""/>`:      "模型输出 <silent/> 选择静默",
			`<silent/>`:                "模型输出 <silent/> 选择静默",
			// 不写 reason、直接在标记后面补一句的，那句话就是理由，不发出去。
			"<silent/>图还在画，等出图":      "图还在画，等出图",
			"<silent>不跟我说话</silent>": "不跟我说话",
		} {
			text, silent, reason := parsePlainTextReplyOutput(raw)
			if !silent || text != "" || reason != want {
				t.Fatalf("parse %q = (%q, %v, %q), want silent with reason %q", raw, text, silent, reason, want)
			}
		}
	})

	t.Run("silent tag in the middle is stripped", func(t *testing.T) {
		text, silent, _ := parsePlainTextReplyOutput("好的，图画好了<silent/>")
		if silent || text != "好的，图画好了" {
			t.Fatalf("parse = (%q, %v), want the text without the tag", text, silent)
		}
	})

	t.Run("send wrapper around silent tag", func(t *testing.T) {
		tool := &plainTextModeStubTool{name: "demo_tool", output: "ok"}
		client := &plainTextModeClient{
			responses: []*llm.GenerateResponse{{Text: "<send><silent/></send>"}},
		}
		runner, err := NewRunner(client, Config{MaxSteps: 4, PlainTextReplyMode: true}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "你是 Diana。", Priority: llm.MessagePrioritySystem},
				{Role: llm.RoleUser, Content: "嗯", Priority: llm.MessagePriorityCurrent},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Silent {
			t.Fatalf("expected silent finish for <send><silent/></send>, got text=%q", resp.Text)
		}
	})

	t.Run("tool call then plain text reply", func(t *testing.T) {
		tool := &plainTextModeStubTool{name: "demo_tool", output: "Go 最新稳定版是 1.24.2"}
		client := &plainTextModeClient{
			responses: []*llm.GenerateResponse{
				{ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "demo_tool", Arguments: map[string]any{"task": "查 Go 版本"}}}},
				{Text: "查了下，现在最新稳定版是 Go 1.24.2"},
			},
		}
		runner, err := NewRunner(client, Config{MaxSteps: 4, PlainTextReplyMode: true}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "你是 Diana。", Priority: llm.MessagePrioritySystem},
				{Role: llm.RoleUser, Content: "Go 最新版是啥", Priority: llm.MessagePriorityCurrent},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if tool.calls != 1 {
			t.Fatalf("tool calls = %d, want 1", tool.calls)
		}
		if resp.Text != "查了下，现在最新稳定版是 Go 1.24.2" {
			t.Fatalf("resp.Text = %q", resp.Text)
		}
		if len(client.requests) != 2 {
			t.Fatalf("requests = %d, want 2", len(client.requests))
		}
	})
}

func TestPlainTextReplyModeAllowSendToolSupportsMidTurnMultipleSends(t *testing.T) {
	tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
	var midSends []string
	client := &plainTextModeClient{
		responses: []*llm.GenerateResponse{
			{
				ToolCalls: []llm.ToolCall{
					{ID: "s1", Name: FinalizeToolName, Arguments: map[string]any{"messages": []any{"等下我查一下"}}},
					{ID: "t1", Name: "lookup", Arguments: map[string]any{"task": "step 1"}},
				},
			},
			{
				ToolCalls: []llm.ToolCall{
					{ID: "s2", Name: FinalizeToolName, Arguments: map[string]any{"messages": []any{"快查完了"}}},
					{ID: "t2", Name: "lookup", Arguments: map[string]any{"task": "step 2"}},
				},
			},
			{Text: "查完了，结果正常"},
		},
	}
	runner, err := NewRunner(client, Config{
		MaxSteps:               6,
		PlainTextReplyMode:     true,
		PlainTextAllowSendTool: true,
		MidTurnSend: func(_ context.Context, input MidTurnSendInput) (string, error) {
			midSends = append(midSends, input.Text)
			return "已发送", nil
		},
	}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "帮我查两件事", Priority: llm.MessagePriorityCurrent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(client.requests))
	}
	hasSend := false
	for _, td := range client.requests[0].Tools {
		if td.Name == FinalizeToolName {
			hasSend = true
			if td.Strict {
				t.Fatalf("PlainTextAllowSendTool send schema must not set Strict=true (avoids forcing empty null/false fields)")
			}
			if props, _ := td.Parameters["properties"].(map[string]any); props != nil {
				for _, unwanted := range []string{"silent", "silent_reason", "task_state"} {
					if _, exists := props[unwanted]; exists {
						t.Fatalf("PlainTextAllowSendTool send schema should omit redundant field %q: %#v", unwanted, props)
					}
				}
			}
			if !strings.Contains(td.Description, "mid-turn") {
				t.Fatalf("send description should mention mid-turn sends: %q", td.Description)
			}
		}
	}
	if !hasSend {
		t.Fatalf("expected send tool exposed when PlainTextAllowSendTool=true: %#v", client.requests[0].Tools)
	}
	if len(midSends) != 2 || midSends[0] != "等下我查一下" || midSends[1] != "快查完了" {
		t.Fatalf("midSends = %#v, want 2 mid-turn messages", midSends)
	}
	if !resp.MidTurnSent || resp.Silent || resp.Text != "查完了，结果正常" {
		t.Fatalf("resp = {MidTurnSent:%v Silent:%v Text:%q}", resp.MidTurnSent, resp.Silent, resp.Text)
	}
}

// 主聊天（纯文本直出 + 常驻名单）的 Agent 系统提示词只有按需目录：没有旧的 send 协议
// 和工具规则，按需工具也不进工具定义；发言者专属的目录行在尾部，同样不带规则。
func TestPlainTextReplyModeWithCoreToolsShowsOnlyCatalog(t *testing.T) {
	shared := &plainTextModeStubTool{name: "poke", output: "戳了"}
	ownerOnly := &plainTextModeStubTool{name: "owner_ops", output: "ok"}
	client := &plainTextModeClient{
		responses: []*llm.GenerateResponse{
			{ToolCalls: []llm.ToolCall{{ID: "exec-1", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "poke", "input": map[string]any{"task": "戳一下"}}}}},
			{Text: "戳过啦"},
		},
	}
	registry := NewToolRegistry(shared, ownerOnly)
	runner, err := NewRunner(client, Config{
		MaxSteps:               4,
		PlainTextReplyMode:     true,
		PlainTextAllowSendTool: true,
		CoreTools:              []string{FinalizeToolName},
		SharedTools:            map[string]bool{"poke": true},
		OwnerTools:             registry.OwnerToolCatalog(map[string]bool{"poke": true}, []string{FinalizeToolName}),
	}, registry)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是 Diana，一个群友。", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "戳我", Priority: llm.MessagePriorityCurrent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "戳过啦" || shared.calls != 1 {
		t.Fatalf("resp = %q, poke calls = %d", resp.Text, shared.calls)
	}
	req := client.requests[0]
	var names []string
	for _, def := range req.Tools {
		names = append(names, def.Name)
	}
	if strings.Join(names, ",") != ToolsLoadToolName+","+ToolsExecuteToolName+","+FinalizeToolName {
		t.Fatalf("tools = %v, want only the catalog entry points and send", names)
	}
	var system, trailing string
	for _, msg := range req.Messages {
		if msg.Role != llm.RoleSystem {
			continue
		}
		if msg.TrailingSystem {
			trailing += msg.Content + "\n"
		} else {
			system += msg.Content + "\n"
		}
	}
	if !strings.Contains(system, "<tools_catalog>") || !strings.Contains(system, "- poke") {
		t.Fatalf("system prompt missing shared catalog: %q", system)
	}
	for _, unwanted := range []string{"内置 Agent", "只有 send 会公开发出", "规则："} {
		if strings.Contains(system, unwanted) {
			t.Fatalf("system prompt should not contain %q: %q", unwanted, system)
		}
	}
	// 主人专属工具和公共工具在同一份目录里，标「仅主人可用」，不再放进历史之后的尾部。
	if !strings.Contains(system, ownerToolsLead+"\n- owner_ops: ") {
		t.Fatalf("catalog missing owner-only tool: %q", system)
	}
	if strings.Contains(trailing, "owner_ops") {
		t.Fatalf("owner tools must not be repeated in the trailing block: %q", trailing)
	}
}

// PlainTextSendToolCallText：调工具同一步写的正文先当中途消息发出去；同一步显式调了 send
// 的以 send 为准，<silent/> 和空正文不发，开关关着时照旧丢掉。
func TestPlainTextSendToolCallTextSendsSideTextBeforeTools(t *testing.T) {
	run := func(enabled bool, steps ...*llm.GenerateResponse) ([]string, string, *plainTextModeStubTool) {
		tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
		var midSends []string
		client := &plainTextModeClient{responses: steps}
		runner, err := NewRunner(client, Config{
			PlainTextReplyMode:        true,
			PlainTextAllowSendTool:    true,
			PlainTextSendToolCallText: enabled,
			MidTurnSend: func(_ context.Context, input MidTurnSendInput) (string, error) {
				if tool.calls > 0 && len(midSends) == 0 {
					t.Fatalf("side text must go out before the tool runs")
				}
				midSends = append(midSends, input.Text)
				return "已发送", nil
			},
		}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "帮我查一下", Priority: llm.MessagePriorityCurrent},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return midSends, resp.Text, tool
	}
	lookup := func(id string) llm.ToolCall {
		return llm.ToolCall{ID: id, Name: "lookup", Arguments: map[string]any{"task": id}}
	}

	sends, final, tool := run(true,
		&llm.GenerateResponse{Text: "<think>先查</think>好嘞，我去翻翻", ToolCalls: []llm.ToolCall{lookup("t1")}},
		&llm.GenerateResponse{Text: "<silent/>", ToolCalls: []llm.ToolCall{lookup("t2")}},
		&llm.GenerateResponse{ToolCalls: []llm.ToolCall{lookup("t3")}},
		&llm.GenerateResponse{Text: "查完了，结果正常"},
	)
	if strings.Join(sends, "|") != "好嘞，我去翻翻" || final != "查完了，结果正常" || tool.calls != 3 {
		t.Fatalf("sends = %q, final = %q, tool calls = %d", sends, final, tool.calls)
	}

	sends, _, _ = run(true,
		&llm.GenerateResponse{Text: "我去翻翻", ToolCalls: []llm.ToolCall{
			{ID: "s1", Name: FinalizeToolName, Arguments: map[string]any{"messages": []any{"等我一下"}}},
			lookup("t1"),
		}},
		&llm.GenerateResponse{Text: "好了"},
	)
	if strings.Join(sends, "|") != "等我一下" {
		t.Fatalf("explicit send should win over side text: %q", sends)
	}

	sends, _, _ = run(false,
		&llm.GenerateResponse{Text: "我去翻翻", ToolCalls: []llm.ToolCall{lookup("t1")}},
		&llm.GenerateResponse{Text: "好了"},
	)
	if len(sends) != 0 {
		t.Fatalf("side text must stay unsent when the option is off: %q", sends)
	}
}
