// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 生产原文（2026-12-08，k3 经 openai_responses 网关）：tool_calls 已经解析好了，
// 正文里还留着这整段，被当成中途消息按行拆成五条发进了群。
const leakedXMLToolCall = "<tool_call>\n<function=tools_execute>\n<parameter=name>search</parameter>\n<parameter=input>{\"action\":\"web\",\"queries\":[\"谷歌 大香蕉3 nano banana\",\"Gemini Nano Banana 3 发布\"]}</parameter>\n</function>\n</tool_call>"

func TestExtractXMLToolCallsProductionLeak(t *testing.T) {
	calls, rest, found := extractXMLToolCalls(leakedXMLToolCall)
	if !found || rest != "" || len(calls) != 1 {
		t.Fatalf("found=%v rest=%q calls=%#v", found, rest, calls)
	}
	call := calls[0]
	if call.Name != "tools_execute" || call.Arguments["name"] != "search" {
		t.Fatalf("call = %#v", call)
	}
	input, _ := call.Arguments["input"].(map[string]any)
	queries, _ := input["queries"].([]any)
	if input["action"] != "web" || len(queries) != 2 || queries[0] != "谷歌 大香蕉3 nano banana" {
		t.Fatalf("input = %#v", call.Arguments["input"])
	}
}

func TestExtractXMLToolCallsVariants(t *testing.T) {
	for _, tc := range []struct {
		name, text, tool, key, value, rest string
	}{
		{"invoke", "<minimax:tool_call>\n<invoke name=\"lookup\">\n<parameter name=\"query\">warp</parameter>\n</invoke>\n</minimax:tool_call>", "lookup", "query", "warp", ""},
		{"hermes", "<tool_call>\n{\"name\": \"lookup\", \"arguments\": {\"query\": \"warp\"}}\n</tool_call>", "lookup", "query", "warp", ""},
		{"hermes string arguments", `<tool_call>{"name":"lookup","arguments":"{\"query\":\"warp\"}"}</tool_call>`, "lookup", "query", "warp", ""},
		// 流被截断：结尾标签全丢了，也不能把半截协议当正文。
		{"truncated", "<tool_call>\n<function=lookup>\n<parameter=query>warp", "lookup", "query", "warp", ""},
		{"prose around", "我去翻翻\n<tool_call>\n<function=lookup>\n<parameter=query>\nwarp\n</parameter>\n</function>\n</tool_call>", "lookup", "query", "warp", "我去翻翻"},
	} {
		calls, rest, found := extractXMLToolCalls(tc.text)
		if !found || len(calls) != 1 || calls[0].Name != tc.tool || calls[0].Arguments[tc.key] != tc.value || rest != tc.rest {
			t.Fatalf("%s: found=%v rest=%q calls=%#v", tc.name, found, rest, calls)
		}
	}
}

func TestExtractXMLToolCallsIgnoresProse(t *testing.T) {
	for _, text := range []string{
		"",
		"a < b 而且 c > d",
		"用 <b>加粗</b> 就行",
		"Qwen 的工具调用用 <function> 标签包起来",
		"<parameter=query>warp</parameter>",
		"<tool_call>这不是 JSON</tool_call>",
		`<tool_call>{"arguments":{"query":"warp"}}</tool_call>`,
		`<diana-at id="u_1"/> 你好`,
	} {
		if calls, rest, found := extractXMLToolCalls(text); found || rest != text {
			t.Fatalf("%q misread as XML tool call: calls=%#v rest=%q", text, calls, rest)
		}
	}
}

// 网关没解析的 XML 调用照常执行，不当正文，也不白烧一轮协议修复。
func TestRunnerExecutesXMLToolCallWrittenAsText(t *testing.T) {
	client := &scriptedClient{responses: []string{
		"<tool_call>\n<function=lookup>\n<parameter=query>warp</parameter>\n</function>\n</tool_call>",
		`{"action":"final","content":"查过了"}`,
	}}
	tool := &countingTool{name: "lookup"}
	runner, err := NewRunner(client, Config{MaxSteps: 4}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 || resp.Text != "查过了" || len(client.requests) != 2 {
		t.Fatalf("tool calls = %d, text = %q, model calls = %d", tool.calls, resp.Text, len(client.requests))
	}
}

// 写成 XML 的 send 按收尾解码，救回正文。
func TestRunnerSalvagesXMLSendCall(t *testing.T) {
	client := &scriptedClient{responses: []string{
		"<tool_call>\n<function=send>\n<parameter=messages>[\"出了呀\",\"官方公告在这\"]</parameter>\n</function>\n</tool_call>",
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 4}, NewToolRegistry(&countingTool{name: "lookup"}))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "大香蕉3出了吗"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "出了呀<diana-message/>官方公告在这" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestSalvageXMLToolCalls(t *testing.T) {
	for _, tc := range []struct{ text, body string }{
		{leakedXMLToolCall, ""},
		{"我去翻翻\n" + leakedXMLToolCall, "我去翻翻"},
		{"<function=send>\n<parameter=messages>[\"好的\"]</parameter>\n</function>", "好的"},
	} {
		if body, found := SalvageXMLToolCalls(tc.text); !found || body != tc.body {
			t.Fatalf("%q => body=%q found=%v", tc.text, body, found)
		}
	}
}

// 线上那次的形状：原生 tool_calls 和正文里的 XML 同时在。调用以 tool_calls 为准，
// XML 不当成「调工具同一步写的正文」先发出去，也不进下一轮的历史；XML 外的话照发。
func TestPlainTextSideTextDropsDuplicateXMLToolCall(t *testing.T) {
	run := func(text string) ([]string, *plainTextModeClient, *plainTextModeStubTool) {
		tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
		var midSends []string
		client := &plainTextModeClient{responses: []*llm.GenerateResponse{
			{Text: text, ToolCalls: []llm.ToolCall{{ID: "search_0_909808de", Name: "lookup", Arguments: map[string]any{"task": "nano banana 3"}}}},
			{Text: "出了呀"},
		}}
		runner, err := NewRunner(client, Config{
			PlainTextReplyMode:        true,
			PlainTextAllowSendTool:    true,
			PlainTextSendToolCallText: true,
			MidTurnSend: func(_ context.Context, input MidTurnSendInput) (string, error) {
				midSends = append(midSends, input.Text)
				return "已发送", nil
			},
		}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "谷歌大香蕉3是不是已经出了", Priority: llm.MessagePriorityCurrent},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Text != "出了呀" {
			t.Fatalf("Text = %q", resp.Text)
		}
		return midSends, client, tool
	}

	sends, client, tool := run(leakedXMLToolCall)
	if len(sends) != 0 || tool.calls != 1 {
		t.Fatalf("sends = %q, tool calls = %d", sends, tool.calls)
	}
	for _, msg := range client.requests[1].Messages {
		if strings.Contains(msg.Content, "<tool_call>") || strings.Contains(msg.Content, "<function=") {
			t.Fatalf("XML tool call leaked into history: %q", msg.Content)
		}
	}

	sends, _, _ = run("我去翻翻\n" + leakedXMLToolCall)
	if strings.Join(sends, "|") != "我去翻翻" {
		t.Fatalf("sends = %q", sends)
	}
}

// 纯文本直出模式下没有原生调用、正文是 XML 调用：执行工具，不当这一轮的回复发出去。
func TestPlainTextModeExecutesXMLToolCallWrittenAsText(t *testing.T) {
	tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{Text: "<tool_call>\n<function=lookup>\n<parameter=task>nano banana 3</parameter>\n</function>\n</tool_call>"},
		{Text: "出了呀"},
	}}
	runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "谷歌大香蕉3是不是已经出了", Priority: llm.MessagePriorityCurrent},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 || resp.Text != "出了呀" {
		t.Fatalf("tool calls = %d, text = %q", tool.calls, resp.Text)
	}
}

// 收尾阶段已经不能再执行工具：只剩 XML 调用时静默，绝不发出去。
func TestParsePlainTextReplyOutputDropsXMLToolCall(t *testing.T) {
	if text, silent, _ := parsePlainTextReplyOutput(leakedXMLToolCall); !silent || text != "" {
		t.Fatalf("text = %q silent = %v", text, silent)
	}
	if text, silent, _ := parsePlainTextReplyOutput("出了呀\n" + leakedXMLToolCall); silent || text != "出了呀" {
		t.Fatalf("text = %q silent = %v", text, silent)
	}
}

// 生产原文（2026-12-11，k3 纯文本直出）：没有原生调用，整段被当回复发出，图也没画。
const leakedCallSyntax = "懂了，是被降智后呆滞的流口水\ntools_execute({\"name\": \"image\", \"input\": {\"prompt\": \"Q版小女孩，表情呆滞、嘴角流口水\", \"operation\": \"generate\", \"aspect\": \"square\"}})"

func TestExtractCallSyntaxToolCall(t *testing.T) {
	calls, rest, found := extractXMLToolCalls(leakedCallSyntax)
	if !found || rest != "懂了，是被降智后呆滞的流口水" || len(calls) != 1 {
		t.Fatalf("found=%v rest=%q calls=%#v", found, rest, calls)
	}
	input, _ := calls[0].Arguments["input"].(map[string]any)
	if calls[0].Name != "tools_execute" || calls[0].Arguments["name"] != "image" || input["operation"] != "generate" {
		t.Fatalf("call = %#v", calls[0])
	}
	if calls, rest, found := extractXMLToolCalls(`  lookup({"query": "warp"});`); !found || rest != "" || len(calls) != 1 || calls[0].Arguments["query"] != "warp" {
		t.Fatalf("found=%v rest=%q calls=%#v", found, rest, calls)
	}
}

func TestExtractCallSyntaxIgnoresProse(t *testing.T) {
	for _, text := range []string{
		"world.execute(me);",
		"f(x) = x + 1",
		"可以写 lookup({\"query\": \"warp\"}) 这样调",
		"lookup({不是 JSON})",
		"lookup({\"query\": \"warp\"}",
		"(括号里的话)",
	} {
		if calls, rest, found := extractXMLToolCalls(text); found || rest != text {
			t.Fatalf("%q misread as tool call: calls=%#v rest=%q", text, calls, rest)
		}
	}
}

func TestPlainTextModeExecutesCallSyntaxWrittenAsText(t *testing.T) {
	tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
	client := &plainTextModeClient{responses: []*llm.GenerateResponse{
		{Text: "懂了\nlookup({\"task\": \"nano banana 3\"})"},
		{Text: "出了呀"},
	}}
	runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "谷歌大香蕉3是不是已经出了", Priority: llm.MessagePriorityCurrent},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 || resp.Text != "出了呀" {
		t.Fatalf("tool calls = %d, text = %q", tool.calls, resp.Text)
	}
	if text, silent, _ := parsePlainTextReplyOutput(leakedCallSyntax); silent || text != "懂了，是被降智后呆滞的流口水" {
		t.Fatalf("text = %q silent = %v", text, silent)
	}
}
