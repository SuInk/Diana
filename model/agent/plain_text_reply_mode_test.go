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
			if !strings.Contains(td.Description, "中途消息") {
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

// 显式指定 CoreTools 的纯文本任务仍支持按需目录，主聊天不再使用这种配置。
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

func TestPlainTextToolProgressAndExplicitSend(t *testing.T) {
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
		&llm.GenerateResponse{Text: "数据还在加载。", ToolCalls: []llm.ToolCall{lookup("t1")}},
		&llm.GenerateResponse{Text: "<silent/>", ToolCalls: []llm.ToolCall{lookup("t2")}},
		&llm.GenerateResponse{ToolCalls: []llm.ToolCall{lookup("t3")}},
		&llm.GenerateResponse{Text: "查完了，结果正常"},
	)
	if strings.Join(sends, "|") != "数据还在加载。" || final != "查完了，结果正常" || tool.calls != 3 {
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
	sends, final, _ = run(true,
		&llm.GenerateResponse{Text: "不应用作空消息的正文", ToolCalls: []llm.ToolCall{{ID: "s1", Name: FinalizeToolName, Arguments: map[string]any{}}}},
		&llm.GenerateResponse{Text: "已补充正文"},
	)
	if len(sends) != 0 || final != "已补充正文" {
		t.Fatalf("empty send exposed side text: %q, %q", sends, final)
	}
}

func TestPlainTextToolProgressKeepsPlainText(t *testing.T) {
	calls := []llm.ToolCall{
		{ID: "step_42", Name: "search", Arguments: map[string]any{"action": "web", "queries": []string{"蓝色星原"}}},
		{ID: "job_13", Name: "file_read", Arguments: map[string]any{"path": "说明书"}},
		{ID: "job_14", Name: "sticker", Arguments: map[string]any{"operation": "find", "query": "开心"}},
	}
	for _, text := range []string{
		"数据还在加载。", "结果（第二页）有了！", "我去查一下蓝色星原", "Google Search 的结果出来了。", "说明书里提到过。", "下载了 100200 字节", "官网是 example.test",
		"第一步完成。\n第二步还在跑。", "Almost done.", "結果を確認中です。", "🎉 已经找到啦",
	} {
		if got := plainTextToolProgress(text, calls); got != text {
			t.Errorf("lost progress %q -> %q", text, got)
		}
	}
	for _, block := range []string{
		`<search><action>web</action><queries>["另一个值"]</queries></search>`,
		`<file_read path="a>b"/>`, `<search-operations/>`, `<sticker operation="find"/>`, `<send messages={["内容"]}/>`,
		`<tool_call><tool_name>search</tool_name><args>{"q":"词"}</args></tool_call>`,
		`<tools_execute name="search" input='{"q":"词"}'/>`,
		`<diana-cmd>tools_execute({"name":"search","input":{}})</diana-cmd>`,
		`search({"x":{"nested":"}括号"}})`, `{"name":"search","arguments":{"q":"词"}}`,
		`{"tool":"search","queries":["词"]}`, `[{"name":"search","arguments":{}}]`,
	} {
		if got := plainTextToolProgress("前文"+block+"后文", calls); got != "前文后文" {
			t.Errorf("%q -> %q", block, got)
		}
		if got := plainTextToolProgress(block, calls); got != "" {
			t.Errorf("sent %q", got)
		}
	}
	for in, want := range map[string]string{
		"[进度]正文<search/>结尾":              "[进度]正文结尾",
		"正文<sticker><operation>还没结束":     "正文",
		"正文\nsticker operation find\n后文": "正文\n后文",
		"开头<search><action>未闭合":          "开头", "甲<search/>乙<file_read/>丙": "甲乙丙",
		"开头<tool_call>半截": "开头", "开头search({": "开头",
		"甲\nsearch action web\n乙": "甲\n乙", "先核对 search action web": "先核对", "step_42": "", "<silent/>": "",
	} {
		if got := plainTextToolProgress(in, calls); got != want {
			t.Errorf("%q -> %q want %q", in, got, want)
		}
	}
}

func TestAutomaticProgressDropsAllAngleTags(t *testing.T) {
	calls := []llm.ToolCall{{Name: "search", ID: "job_1"}}
	for in, want := range map[string]string{
		`我去查一下蓝色星原<react emoji="1"/>`:                     "我去查一下蓝色星原",
		`<diana-quote id="123"/>有新线索`:                     "有新线索",
		`<quote id='123'/>有新线索`:                           "有新线索",
		`<sticker>开心</sticker>继续找`:                        "继续找",
		`前文<unknown attr="x>y"><arg>隐藏</arg></unknown>后文`: "前文后文",
		`甲<新标记/>乙<>丙`:                                     "甲乙丙",
		`<react emoji="1"/>`:                              "",
		`甲<diana-message/>乙<diana-br/>丙`:                  "甲\n乙\n丙",
		`前文<unknown attr="一半`:                             "前文",
		`<silent/>继续`:                                     "",
	} {
		if got := plainTextToolProgress(in, calls); got != want {
			t.Errorf("%q -> %q want %q", in, got, want)
		}
	}
}

func TestPlainTextNativeToolsExposeBrowserAndPreserveLegacyCall(t *testing.T) {
	open := &familyTestTool{name: "browser_open", schema: toolObjectSchema([]string{"url"}, map[string]any{"url": toolStringParam("地址")})}
	readSchema := (&BrowserRenderTool{}).InputSchema()
	readSchema["properties"].(map[string]any)["new_field"] = toolStringParam("新增参数")
	registry := NewToolRegistry(&familyTestTool{name: browserRenderToolName, schema: readSchema}, open, &countingTool{name: FinalizeToolName})
	registry.RegisterFamily(BrowserToolFamily())
	const input = `{"action":"open","url":"https://example.org"}`
	legacy := llm.ToolCall{ID: "demo-open", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "browser", "input": input}}
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{legacy}},
		{Text: "页面已打开"},
	}}
	runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, registry)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "打开示例页面"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 2 || len(resp.Steps) != 1 || resp.Steps[0].Tool != open.name || len(open.inputs) != 1 || open.inputs[0]["url"] != "https://example.org" {
		t.Fatalf("legacy call did not reach browser_open: steps=%+v inputs=%+v", resp.Steps, open.inputs)
	}
	for _, req := range client.requests {
		if names := strings.Join(toolDefinitionNames(req.Tools), ","); names != "browser,send" {
			t.Fatalf("want full browser family and a single send, got %s", names)
		}
		props := req.Tools[0].Parameters["properties"].(map[string]any)
		actions := props["action"].(map[string]any)["enum"].([]any)
		if len(actions) != 2 || actions[0] != "read" || actions[1] != "open" || props["engine"] == nil || props["urls"] == nil || props["new_field"] == nil {
			t.Fatalf("reduced browser schema: %#v", props)
		}
	}
	calls := SucceededToolCalls(resp.Executed.Messages)
	if len(calls) != 1 || calls[0].Name != legacy.Name || calls[0].ID != legacy.ID || calls[0].Arguments["input"] != input {
		t.Fatalf("provider call envelope changed: %+v", calls)
	}
	registry.Remove(open.name)
	if _, err := registry.NativeHistoryToolCall(legacy); err == nil {
		t.Fatal("legacy envelope must not restore a revoked browser action")
	}
	if actions := familyActions(t, registry, "browser"); len(actions) != 1 || actions[0] != "read" {
		t.Fatalf("actions after removal = %v", actions)
	}
	read := llm.ToolCall{Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "browser", "input": map[string]any{"action": "read", "url": "https://example.org"}}}
	if action, ok := runner.parallelReadAction(read); !ok || action.Tool != browserRenderToolName {
		t.Fatalf("legacy read not eligible for parallel execution: %+v", action)
	}
}

func TestPlainTextNativeToolValidationAndNameConflicts(t *testing.T) {
	registry, _ := familyTestRegistry()
	registry.DenyTools("owner_demo")
	runner, err := NewRunner(&plainTextModeClient{}, Config{PlainTextReplyMode: true}, registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []llmAction{
		{Tool: "page", Input: map[string]any{"action": "open"}},
		{Tool: "page", Input: map[string]any{"action": "open", "url": true}},
		{Tool: ToolsExecuteToolName, Input: map[string]any{"name": "page", "input": "malformed"}},
		{Tool: ToolsExecuteToolName, Input: map[string]any{"name": "page", "input": map[string]any{"action": "tabs_drop"}}},
		{Tool: ToolsExecuteToolName, Input: map[string]any{"name": "owner_demo", "input": map[string]any{}}},
		{Tool: ToolsExecuteToolName, Input: map[string]any{"name": FinalizeToolName, "input": map[string]any{}}},
	} {
		if _, err := runner.dispatchAction(action); err == nil {
			t.Errorf("invalid call accepted: %#v", action)
		}
	}
	registry.Register(&countingTool{name: "page"})
	registry.Register(&countingTool{name: ToolsExecuteToolName})
	for _, action := range []llmAction{
		{Tool: "page_open", Input: map[string]any{"url": "https://example.org"}},
		{Tool: ToolsExecuteToolName, Input: map[string]any{"key": "demo"}},
	} {
		if got, err := runner.dispatchAction(action); err != nil || got.Tool != action.Tool {
			t.Errorf("registered tool %q redirected: %#v, %v", action.Tool, got, err)
		}
	}
}

func TestPlainTextPendingLookupRetriesBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first *llm.GenerateResponse
	}{
		{"claim", &llm.GenerateResponse{Text: "查了下，今年笔试是今天。"}},
		{"promise_before_answer", &llm.GenerateResponse{Text: "好，这就认真查<diana-message/>考试是下周。"}},
		{"xml", &llm.GenerateResponse{Text: "<web_search><queries><query>考试时间</query></queries></web_search>"}},
		{"plain", &llm.GenerateResponse{Text: "哦哦，我刚才理解错了\n稍等翻翻<diana-message/>"}},
		{"send", &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "s1", Name: "send", Arguments: map[string]any{"messages": []any{"明白了", "我去查一下。"}}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &plainTextModeStubTool{name: "lookup", output: "在杭州"}
			client := &plainTextModeClient{responses: []*llm.GenerateResponse{
				tc.first,
				{Text: "我去查一下", ToolCalls: []llm.ToolCall{{ID: "c1", Name: tool.name, Arguments: map[string]any{"task": "住处"}}}},
				{Text: "你住在杭州。"},
			}}
			runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, NewToolRegistry(tool))
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			resp, err := runner.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "我住哪？"}}})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Text != "你住在杭州。" || len(client.requests) != 3 || tool.calls != 1 {
				t.Fatalf("reply %q, requests=%d calls=%d", resp.Text, len(client.requests), tool.calls)
			}
			msgs := client.requests[1].Messages
			last := msgs[len(msgs)-1]
			if !strings.Contains(last.Content, "还没调用查询工具") || last.ToolError || (tc.name == "send" && (last.Role != llm.RoleTool || last.ToolCallID != "s1")) {
				t.Fatalf("feedback = %#v", last)
			}
		})
	}
}

func TestPlainTextPendingLookupAfterRejectedCall(t *testing.T) {
	tool := &plainTextModeStubTool{name: "lookup", output: "在杭州"}
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{Text: "我去查一下", ToolCalls: []llm.ToolCall{{ID: "bad", Name: tool.name, Arguments: map[string]any{}}}},
		{Text: "稍等翻翻"},
		{ToolCalls: []llm.ToolCall{{ID: "fixed", Name: tool.name, Arguments: map[string]any{"task": "住处"}}}},
		{Text: "在杭州"},
	}}
	sends := 0
	runner, err := NewRunner(client, Config{
		PlainTextReplyMode: true, PlainTextAllowSendTool: true, PlainTextSendToolCallText: true,
		MidTurnSend: func(context.Context, MidTurnSendInput) (string, error) {
			sends++
			return "已发送", nil
		},
	}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	resp, err := runner.Run(context.Background(), Request{Directed: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "我住哪？"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "在杭州" || len(client.requests) != 4 || tool.calls != 1 || sends != 1 || len(resp.Steps) != 3 || !resp.Steps[1].Skipped {
		t.Fatalf("reply=%q requests=%d calls=%d sends=%d steps=%#v", resp.Text, len(client.requests), tool.calls, sends, resp.Steps)
	}
	if unstartedLookup("稍等翻翻", resp.Steps, true) {
		t.Fatal("a completed lookup must not trigger another retry")
	}
}

func TestPlainTextPendingLookupIsBounded(t *testing.T) {
	for _, tc := range []struct {
		directed  bool
		wantCalls int
		wantText  string
	}{{true, 2, "这次没能发起查询，暂时没有结果。"}, {false, 1, "我先查查，稍等"}} {
		client := &plainTextModeClient{responses: []*llm.GenerateResponse{{Text: "我先查查，稍等"}, {Text: "我再搜搜"}}}
		runner, err := NewRunner(client, Config{PlainTextReplyMode: true}, NewToolRegistry(&plainTextModeStubTool{name: "lookup"}))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{Directed: tc.directed, Messages: []llm.Message{{Role: llm.RoleUser, Content: "帮我查查"}}})
		runner.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.Text != tc.wantText || len(client.requests) != tc.wantCalls {
			t.Fatalf("reply %q, requests=%d", resp.Text, len(client.requests))
		}
	}
	for _, s := range []string{"你让我去查一下？", "他说「我去查查」", "稍等", "你自己翻翻", "查不到，我没法查"} {
		if unstartedLookup(s, nil, true) {
			t.Errorf("误拦 %q", s)
		}
	}
}

func TestUnstartedLookupClaims(t *testing.T) {
	for _, text := range []string{
		"没有哦，我专门去查了，仍然未解", "查了下，今年笔试是今天。", "好好好，这次真查了——是昨天", "我刚搜了一下官网，时间改了",
		"我查一下，查到了，周五。", "等等<diana-message/>我核实过了，明天", `<message quote="12">我查过，周六。</message>`,
	} {
		if !unstartedLookup(text, []Step{{Tool: "send"}, {Tool: "search", Skipped: true}, {Tool: "react"}}, false) {
			t.Errorf("漏拦 %q", text)
		}
		if unstartedLookup(text, []Step{{Tool: "search", Output: "周六"}}, true) {
			t.Errorf("已经查过却又要求查 %q", text)
		}
	}
	for _, text := range []string{
		"你查了吗？", "他查了下，是周五", "他说「我查了下，是周五」", "你又没查", "我没查过，不确定",
		"上次我查了，是周五", "查到了吗", "查了也没用", "比如 <web_search><query>示例</query></web_search>", "我去查一下", "查了就知道了", "查不了，抱歉",
	} {
		if unstartedLookup(text, nil, false) {
			t.Errorf("误拦 %q", text)
		}
	}
}

func TestPlainTextLookupClaimWithoutMentionIsBounded(t *testing.T) {
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: "send", Arguments: map[string]any{"messages": []any{"我查过了，今天。"}}}}},
		{Text: `<react emoji="1" id="12"/>查了下，是昨天。`},
	}}
	runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, NewToolRegistry(&plainTextModeStubTool{name: "search"}))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "小助理帮我查查"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinishReason != "lookup_not_started" || len(client.requests) != 2 || strings.Contains(resp.Text, "昨天") {
		t.Fatalf("reply %q, reason=%q, requests=%d", resp.Text, resp.FinishReason, len(client.requests))
	}
}

func TestPlainTextProactiveLookupNotStartedStaysSilent(t *testing.T) {
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{Text: "我查过了，今天。"}, {Text: "我查过了，明天。"},
	}}
	runner, err := NewRunner(client, Config{PlainTextReplyMode: true}, NewToolRegistry(&plainTextModeStubTool{name: "search"}))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	resp, err := runner.Run(context.Background(), Request{Proactive: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "快开始了"}}})
	if err != nil || !resp.Silent || resp.Text != "" || len(client.requests) != 2 {
		t.Fatalf("err=%v requests=%d response=%#v", err, len(client.requests), resp)
	}
}

func TestParsePlainTextReplyOutputStripsMetaThink(t *testing.T) {
	raw := "<meta name=\"think\">Playful tease. Banter back, short.</meta>\n发什么财，我就一穷机器人"
	text, silent, _ := parsePlainTextReplyOutput(raw)
	if silent || text != "发什么财，我就一穷机器人" {
		t.Fatalf("text=%q silent=%v", text, silent)
	}
	if text, silent, _ := parsePlainTextReplyOutput("<thinking>想一下</thinking>好"); silent || text != "好" {
		t.Fatalf("thinking: text=%q silent=%v", text, silent)
	}
	if text, silent, _ := parsePlainTextReplyOutput(`<meta name="think">只有独白</meta>`); !silent || text != "" {
		t.Fatalf("think-only: text=%q silent=%v", text, silent)
	}
}
