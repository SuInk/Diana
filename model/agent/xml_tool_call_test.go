// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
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
// XML 不当成「调工具同一步写的正文」先发出去，也不进下一轮的历史。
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
	if len(sends) != 1 || sends[0] != "我去翻翻" {
		t.Fatalf("sends = %q", sends)
	}
}

func TestNativeEchoNotSentOrReplayed(t *testing.T) {
	const echo = "<lookup>\n<task>额外参数</task>\n</lookup>"
	for text, want := range map[string]string{
		echo: "", "我去查一下" + echo: "我去查一下", "我来翻翻原生参数": "我来翻翻原生参数",
		"前文" + echo + "后文": "前文后文", "<think>过程</think>我去查查": "我去查查",
		"lookup({})": "", "好啦<lookup><task>半截": "好啦", `{"tool":"lookup","task":"示例"}`: "", "": "",
	} {
		tool := &plainTextModeStubTool{name: "lookup", output: "ok"}
		raw, _ := json.Marshal(map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": text}}})
		const call = `{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"task\":\"原生参数\"}"}`
		const reasoning = `{"type":"reasoning","id":"item"}`
		client := &plainTextModeClient{responses: []*llm.GenerateResponse{
			{Text: text, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup", Arguments: map[string]any{"task": "原生参数"}}}, ResponsesOutput: []json.RawMessage{json.RawMessage(reasoning), raw, json.RawMessage(call)}},
			{Text: "已查到"},
		}}
		var sends []string
		runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true, PlainTextSendToolCallText: true, MidTurnSend: func(_ context.Context, input MidTurnSendInput) (string, error) {
			sends = append(sends, input.Text)
			return "已发送", nil
		}}, NewToolRegistry(tool))
		if err != nil {
			t.Fatal(err)
		}
		defer runner.Close()
		resp, err := runner.Run(t.Context(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一查"}}})
		if err != nil {
			t.Fatal(err)
		}
		if tool.calls != 1 || resp.Text != "已查到" || strings.Join(sends, "|") != want || (want == "" && len(sends) > 0) {
			t.Fatalf("calls=%d sends=%q reply=%q", tool.calls, sends, resp.Text)
		}
		seen := false
		for _, m := range client.requests[1].Messages {
			if m.Role != llm.RoleAssistant || len(m.ToolCalls) == 0 {
				continue
			}
			seen = true
			if m.Content != "" || len(m.ToolCalls) != 1 || m.ToolCalls[0].Arguments["task"] != "原生参数" {
				t.Fatalf("unexpected continuation: %+v", m)
			}
			if len(m.ResponsesOutput) != 2 || string(m.ResponsesOutput[0]) != reasoning || string(m.ResponsesOutput[len(m.ResponsesOutput)-1]) != call {
				t.Fatal("lost native continuation")
			}
		}
		if !seen {
			t.Fatal("missing tool call history")
		}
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

func TestPlainTextRejectsUnparsedCallsOnce(t *testing.T) {
	const bare = "<lookup>\n<task>不要执行</task>\n</lookup>"
	const wrapper = `<tool_call><tool_name>lookup</tool_name><args>{"task":"不要执行"}</args></tool_call>`
	send := func(body string) *llm.GenerateResponse {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{Name: FinalizeToolName, ID: "s", Arguments: map[string]any{"messages": []any{body}}}}}
	}
	for _, tc := range []struct {
		name          string
		first, second *llm.GenerateResponse
		silent        bool
	}{
		{"bare", &llm.GenerateResponse{Text: "我查一下" + bare}, &llm.GenerateResponse{Text: "收到"}, false},
		{"wrapper", &llm.GenerateResponse{Text: wrapper}, &llm.GenerateResponse{Text: "收到"}, false},
		{"attribute", &llm.GenerateResponse{Text: `<tools_execute name="lookup" input='{"task":"不要执行"}'/>后文`}, send("收到"), false},
		{"cmd", &llm.GenerateResponse{Text: `前文<diana-cmd>tools_execute({"name":"lookup","input":{"task":"不要执行"}})</diana-cmd>`}, send("收到"), false},
		{"pseudo_send", &llm.GenerateResponse{Text: `<send messages={["不要执行"]}/>`}, send("收到"), false},
		{"tool_attr", &llm.GenerateResponse{Text: `<lookup task="不要执行"/>`}, send("收到"), false},
		{"json_attr", &llm.GenerateResponse{Text: `<lookup input={"task":"不要执行"} />`}, send("收到"), false},
		{"body_assign", &llm.GenerateResponse{Text: `<lookup>task="不要执行" aspect=square</lookup>`}, send("收到"), false},
		{"send", send(bare), send("收到"), false},
		{"json", &llm.GenerateResponse{Text: `{"name":"lookup","arguments":{"task":"不要执行"}}`}, send("收到"), false},
		{"send_json", send(`我去查一下 {"tool_calls":[{"name":"lookup","args":{}}]}`), send("收到"), false},
		{"repeat", &llm.GenerateResponse{Text: bare}, send(wrapper), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &plainTextModeStubTool{name: "lookup"}
			client := &plainTextModeClient{responses: []*llm.GenerateResponse{tc.first, tc.second}}
			runner, err := NewRunner(client, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true}, NewToolRegistry(tool))
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			resp, err := runner.Run(t.Context(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一下"}}})
			if err != nil {
				t.Fatal(err)
			}
			if len(client.requests) != 2 || tool.calls != 0 || resp.Silent != tc.silent || tc.silent && resp.Text != "" || !tc.silent && resp.Text != "收到" {
				t.Fatalf("requests=%d calls=%d silent=%t text=%q", len(client.requests), tool.calls, resp.Silent, resp.Text)
			}
			for _, m := range client.requests[1].Messages {
				if strings.Contains(m.Content, "不要执行") || len(m.ToolCalls) > 0 {
					t.Fatal("replayed rejected markup")
				}
			}
		})
	}
}

func TestToolMarkupBoundaries(t *testing.T) {
	defs := []llm.ToolDefinition{{Name: "lookup", Parameters: (&plainTextModeStubTool{}).InputSchema()}}
	for _, text := range []string{"<div><lookup><task>未完成", "<tool_calls>", "<TOOL_CALL>", "<function=lookup>", "<lookup task=", "我去查 tools_execute({", "<diana-cmd>", "<tools_execute name=", `<tts input={"text":"唱一下","style":"唱歌 俏皮"} />`, `<lookup args=[1]/>`, `<lookup>task="不要执行" aspect=square</lookup>`, "<lookup>\n今天的", "<lookup><title>示例</title></lookup>", `<lookup title="说明"/>`} {
		if !ContainsToolMarkup(text, defs) {
			t.Errorf("missed %q", text)
		}
	}
	for _, text := range []string{`<react emoji="76"/>`, "<sticker>开心 得意</sticker>", `<quote id='1062048998'/>好厉害`, "`<tools_execute name='lookup'/>`", "```xml\n<diana-cmd>tools_execute({})</diana-cmd>\n```", "<div><task>例</task></div>", "`<lookup><task>值</task></lookup>`", "<tool_callback>", `{"name":"示例","status":"ok"}`, `{"name":"data","input":"正常内容"}`, "```json\n" + `{"name":"lookup","arguments":{}}` + "\n```", "~~~xml\n" + leakedXMLToolCall + "\n~~~", "```go\nlookup({})\n```", "<div>task=1</div>", "<lookups>例</lookups>", "`<lookup>task=1</lookup>`", "<send>好的</send>"} {
		if ContainsToolMarkup(text, defs) {
			t.Errorf("blocked %q", text)
		}
		if _, _, ok := extractXMLToolCalls(text); ok {
			t.Errorf("executed example %q", text)
		}
	}
}

func TestMidTurnSendRejectsToolMarkup(t *testing.T) {
	tool := &plainTextModeStubTool{name: "lookup"}
	runner, err := NewRunner(&plainTextModeClient{}, Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true, MidTurnSend: func(_ context.Context, in MidTurnSendInput) (string, error) {
		if in.Text != "前文后文" {
			t.Fatalf("unexpected text %q", in.Text)
		}
		return "ok", nil
	}}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if _, ok := runner.executeMidTurnSend(t.Context(), map[string]any{"messages": []any{"<lookup><task>示例</task></lookup>"}}, nil); ok {
		t.Fatal("accepted tool markup")
	}
	if _, ok := runner.executeMidTurnSend(t.Context(), map[string]any{"messages": []any{"前文<lookup><task>示例</task></lookup>后文"}}, nil); !ok {
		t.Fatal("dropped text around markup")
	}
}
