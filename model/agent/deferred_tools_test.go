// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type deferredLoadClient struct {
	requests []llm.GenerateRequest
}

func (c *deferredLoadClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	switch len(c.requests) {
	case 1:
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "load", Name: ToolsLoadToolName, Arguments: map[string]any{"names": []any{"rare"}}}}}, nil
	case 2:
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "rare", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "rare", "input": map[string]any{"query": "x"}}}}}, nil
	default:
		return &llm.GenerateResponse{Text: `{"action":"final","content":"done"}`}, nil
	}
}

func toolDefinitionNames(definitions []llm.ToolDefinition) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

func TestRunnerDefersNonCoreToolsUntilLoaded(t *testing.T) {
	client := &deferredLoadClient{}
	common := &countingTool{name: "common"}
	rare := &countingTool{name: "rare"}
	runner, err := NewRunner(client, Config{MaxSteps: 4, CoreTools: []string{"common"}}, NewToolRegistry(common, rare))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "用一下冷门工具"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "done" || rare.calls != 1 || len(client.requests) != 3 {
		t.Fatalf("response=%#v rare calls=%d requests=%d", response, rare.calls, len(client.requests))
	}
	first := strings.Join(toolDefinitionNames(client.requests[0].Tools), ",")
	if first != "common,"+ToolsLoadToolName+","+ToolsExecuteToolName+","+finalizeToolName {
		t.Fatalf("first turn tools = %s", first)
	}
	second := strings.Join(toolDefinitionNames(client.requests[1].Tools), ",")
	if second != first {
		t.Fatalf("after loading, tools = %s", second)
	}
	system := client.requests[0].Messages[0].Content
	if !strings.Contains(system, "按需加载的工具") || !strings.Contains(system, "- rare(参数不限):") {
		t.Fatalf("system prompt lacks deferred catalog:\n%s", system)
	}
	if strings.Contains(system, "- common(") {
		t.Fatalf("core tool repeated in system catalog:\n%s", system)
	}
}

func TestRunnerKeepsAllToolDefinitionsWithoutCoreTools(t *testing.T) {
	client := &scriptedClient{}
	runner, err := NewRunner(client, Config{MaxSteps: 2}, NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "rare"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(toolDefinitionNames(client.requests[0].Tools), ","); names != "common,rare,"+finalizeToolName {
		t.Fatalf("tools = %s", names)
	}
	if system := client.requests[0].Messages[0].Content; strings.Contains(system, "按需加载的工具") {
		t.Fatal("deferred catalog present without CoreTools")
	}
}

func TestToolsLoadRejectsUnknownNamesAndSystemCatalogStaysStable(t *testing.T) {
	registry := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "rare"})
	loader := newDeferredToolLoader(registry, []string{"common"}, nil, nil)
	before := loader.catalog()
	if _, err := loader.Run(context.Background(), map[string]any{"names": []any{"missing"}}); err == nil {
		t.Fatal("unknown tool accepted")
	}
	output, err := loader.Run(context.Background(), map[string]any{"names": []any{"rare"}})
	if err != nil || !strings.Contains(output, `"name":"rare"`) || !strings.Contains(output, `"inputSchema"`) {
		t.Fatalf("output=%q err=%v", output, err)
	}
	if after := loader.catalog(); after != before {
		t.Fatalf("catalog changed after loading; prompt cache would break:\n%s\n---\n%s", before, after)
	}
	if names := strings.Join(toolDefinitionNames(loader.filter(registry.Definitions())), ","); names != "common,tool_search,tools_execute" {
		t.Fatalf("filtered = %s", names)
	}
}

func TestDeferredDefinitionsRemainByteStable(t *testing.T) {
	registry := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: webSearchToolName}, &countingTool{name: "rare"})
	r, _ := NewRunner(&scriptedClient{}, Config{CoreTools: []string{"common", webSearchToolName}}, registry)
	r.loader = newDeferredToolLoader(registry, r.cfg.CoreTools, nil, nil)
	before, _ := json.Marshal(r.turnDefinitions(false))
	if _, err := r.loader.Run(context.Background(), map[string]any{"names": []string{"rare"}}); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(r.turnDefinitions(true))
	if string(before) != string(after) {
		t.Fatalf("definitions changed: %s -> %s", before, after)
	}
}

func TestResidentBrowserKeepsPublicReadSchemaWithScopedDeferredActions(t *testing.T) {
	makeRegistry := func(tools ...Tool) *ToolRegistry {
		registry := NewToolRegistry(append([]Tool{NewBrowserRenderTool(nil)}, tools...)...)
		registry.RegisterFamily(BrowserToolFamily())
		return registry
	}
	owner := makeRegistry(&countingTool{name: "browser_open"})
	member := makeRegistry()
	core := []string{BrowserToolFamilyName}
	shared := map[string]bool{browserRenderToolName: true}
	ownerLoader := newDeferredToolLoader(owner, core, shared, nil)
	memberLoader := newDeferredToolLoader(member, core, shared, nil)
	ownerDefs := ownerLoader.filter(owner.Definitions())
	memberDefs := memberLoader.filter(member.Definitions())
	if !reflect.DeepEqual(ownerDefs, memberDefs) {
		t.Fatalf("resident definitions differ by permission: owner=%v member=%v", ownerDefs, memberDefs)
	}
	if names := toolDefinitionNames(memberDefs); !reflect.DeepEqual(names, []string{BrowserToolFamilyName, ToolsLoadToolName, ToolsExecuteToolName}) {
		t.Fatalf("resident tool names = %v", names)
	}
	properties, _ := memberDefs[0].Parameters["properties"].(map[string]any)
	action, _ := properties["action"].(map[string]any)
	if !reflect.DeepEqual(action["enum"], []any{"read"}) {
		t.Fatalf("resident browser actions = %v, want read only", action["enum"])
	}
	if catalog := ownerLoader.catalog(); catalog != memberLoader.catalog() || !strings.Contains(catalog, "- browser(") {
		t.Fatalf("browser should be discoverable in a stable catalog: %q / %q", catalog, memberLoader.catalog())
	}
	if entries := owner.OwnerToolCatalog(shared, nil); len(entries) != 0 {
		t.Fatalf("mixed browser family should not look owner-only: %v", entries)
	}
	for _, item := range []struct {
		loader   *deferredToolLoader
		wantOpen bool
	}{
		{ownerLoader, true},
		{memberLoader, false},
	} {
		if contract, err := item.loader.Run(context.Background(), map[string]any{"query": "browser"}); err != nil || strings.Contains(contract, `"open"`) != item.wantOpen {
			t.Fatalf("full browser contract = %s, err = %v, want open = %v", contract, err, item.wantOpen)
		}
		call := llmAction{Tool: ToolsExecuteToolName, Input: map[string]any{
			"name": BrowserToolFamilyName, "input": map[string]any{"action": "open"},
		}}
		_, err := item.loader.dispatch(call)
		if (err == nil) != item.wantOpen {
			t.Fatalf("tools_execute browser open err = %v, want open = %v", err, item.wantOpen)
		}
	}
	withoutRead := NewToolRegistry(&countingTool{name: "common"}, NewWebpageScreenshotTool(nil), &countingTool{name: "browser_open"})
	withoutRead.RegisterFamily(BrowserToolFamily())
	sharedScreenshot := map[string]bool{"common": true, "webpage_screenshot": true}
	loader := newDeferredToolLoader(withoutRead, []string{"common"}, sharedScreenshot, nil)
	if catalog := loader.catalog(); !strings.Contains(catalog, "- browser(") || len(withoutRead.OwnerToolCatalog(sharedScreenshot, []string{"common"})) != 0 {
		t.Fatalf("public screenshots are hidden from the catalog without read: %q", catalog)
	}
}

type dispatchTestClient struct {
	replies  []*llm.GenerateResponse
	requests []llm.GenerateRequest
	hook     func(int)
}

func (c *dispatchTestClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if c.hook != nil {
		c.hook(len(c.requests))
	}
	if len(c.replies) == 0 {
		return &llm.GenerateResponse{Text: `{"action":"final","content":"done"}`}, nil
	}
	result := c.replies[0]
	c.replies = c.replies[1:]
	return result, nil
}
func dispatchReply(native bool, name string, input map[string]any) *llm.GenerateResponse {
	if native {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "call-" + name, Name: name, Arguments: input}}}
	}
	raw, _ := json.Marshal(map[string]any{"action": "tool", "tool": name, "input": input})
	return &llm.GenerateResponse{Text: string(raw)}
}
func loadReply(native bool, names ...string) *llm.GenerateResponse {
	return dispatchReply(native, ToolsLoadToolName, map[string]any{"names": names})
}
func executeReply(native bool, name string, input map[string]any) *llm.GenerateResponse {
	return dispatchReply(native, ToolsExecuteToolName, map[string]any{"name": name, "input": input})
}

type schemaDispatchTool struct {
	countingTool
	schema map[string]any
}

func (t *schemaDispatchTool) InputSchema() map[string]any { return t.schema }

func TestDeferredEncodedInputPreservesIntegersAndPolicy(t *testing.T) {
	tool := &schemaDispatchTool{countingTool: countingTool{name: "lookup"}, schema: toolObjectSchema([]string{"id"}, map[string]any{"id": map[string]any{"type": "integer"}})}
	registry := NewToolRegistry(tool)
	loader := newDeferredToolLoader(registry, []string{finalizeToolName}, nil, nil)
	input := map[string]any{"name": "lookup", "input": `{"id":9007199254740993}`}
	action, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: input})
	if err != nil || action.Input["id"] != json.Number("9007199254740993") {
		t.Fatalf("integer changed: %#v, %v", action.Input, err)
	}
	if input["input"] != `{"id":9007199254740993}` {
		t.Fatal("provider envelope mutated")
	}
	registry.DisableTools(testDisableReason, "lookup")
	if _, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: input}); err == nil {
		t.Fatal("encoded input bypassed tool policy")
	}
}

// 2026-10-31 生产 ETH 问题中 swe-2 返回的参数形状；首次调用和纠错回放
// 都把 input 写成字符串。用真实搜索 schema 确认拆封后能进入执行流程。
func TestDeferredEncodedSearchInput(t *testing.T) {
	loader := newDeferredToolLoader(NewToolRegistry(&WebSearchTool{}), []string{finalizeToolName}, nil, nil)
	input := map[string]any{
		"name":  WebSearchToolName,
		"input": `{"query":"OpenAI 推翻 指数时间假设 ETH","queries":["OpenAI model disproves exponential time hypothesis","ETH hypothesis disproved AI proof 2026"]}`,
	}
	action, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: input})
	if err != nil || action.Tool != WebSearchToolName || action.Input["query"] != "OpenAI 推翻 指数时间假设 ETH" {
		t.Fatalf("production search call rejected: %#v, %v", action, err)
	}
}

// 2026-11-03 生产私聊里 swe-2 把工具名写进了 input，连撞三次「不符合 /required」
// 后放弃，头像和群消息都没查成。信封只缺 name 时把它挪出来；目标工具自己的
// name 参数在正常信封里不受影响。
func TestDeferredExecuteLiftsNameFromInput(t *testing.T) {
	tool := &schemaDispatchTool{countingTool: countingTool{name: "lookup"}, schema: toolObjectSchema([]string{"query"}, map[string]any{
		"query": map[string]any{"type": "string"},
		"name":  map[string]any{"type": "string"},
	})}
	loader := newDeferredToolLoader(NewToolRegistry(tool), []string{finalizeToolName}, nil, nil)
	envelope := map[string]any{"input": map[string]any{"name": "lookup", "query": "头像"}}
	action, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: envelope})
	if err != nil || action.Tool != "lookup" || action.Input["query"] != "头像" || action.Input["name"] != nil {
		t.Fatalf("nested name not lifted: %#v, %v", action, err)
	}
	if inner := envelope["input"].(map[string]any); inner["name"] != "lookup" {
		t.Fatal("provider envelope mutated")
	}

	action, err = loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: map[string]any{"name": "lookup", "input": map[string]any{"name": "Alice", "query": "x"}}})
	if err != nil || action.Input["name"] != "Alice" {
		t.Fatalf("target name parameter changed: %#v, %v", action, err)
	}

	_, err = loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: map[string]any{"input": map[string]any{"name": "invented", "query": "x"}}})
	if err == nil || !strings.Contains(err.Error(), "缺少必填参数 name") {
		t.Fatalf("unknown nested name should report the missing envelope field: %v", err)
	}
}

// 按需工具不必先 tool_search：直接点名或直接 tools_execute，参数合法就执行；参数不合法、
// 工具已移除或不存在时照旧拒绝，且报错不回显非法值。
func TestDeferredDispatchRunsValidCallsAndRejectsInvalidInput(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, name := range []string{"diana.rare", "mcp__demo__rare"} {
			for _, kind := range []string{"direct", "direct_after_load", "unloaded", "missing", "type", "enum", "extra", "removed", "changed", "empty", "no_input", "array_input", "encoded", "encoded_invalid", "encoded_array", "encoded_null", "encoded_broken", "encoded_trailing", "unknown", "valid"} {
				t.Run(fmt.Sprintf("native=%v/%s/%s", native, name, kind), func(t *testing.T) {
					tool := &schemaDispatchTool{countingTool: countingTool{name: name}, schema: toolObjectSchema([]string{"count"}, map[string]any{"count": map[string]any{"type": "integer", "enum": []int{1, 2}}})}
					registry := NewToolRegistry(&countingTool{name: "common"}, tool)
					input := map[string]any{"count": 1}
					client := &dispatchTestClient{}
					if kind != "unloaded" && kind != "direct" {
						client.replies = append(client.replies, loadReply(native, name))
					}
					reply := executeReply(native, name, input)
					switch kind {
					case "direct", "direct_after_load":
						reply = dispatchReply(native, name, input)
					case "missing":
						delete(input, "count")
					case "type":
						input["count"] = "PRIVATE-SECRET"
					case "enum":
						input["count"] = 3
					case "extra":
						input["extra"] = true
					case "removed":
						client.hook = func(n int) {
							if n == 2 {
								registry.Remove(name)
							}
						}
					case "changed":
						client.hook = func(n int) {
							if n == 2 {
								tool.schema["required"] = []string{"new"}
							}
						}
					case "empty":
						reply = executeReply(native, "", input)
					case "unknown":
						reply = executeReply(native, "unknown", input)
					case "no_input":
						reply = dispatchReply(native, ToolsExecuteToolName, map[string]any{"name": name})
					case "encoded", "encoded_invalid", "encoded_array", "encoded_null", "encoded_broken", "encoded_trailing":
						raw := map[string]string{"encoded": `{"count":1}`, "encoded_invalid": `{"count":"PRIVATE-SECRET"}`, "encoded_array": `[]`, "encoded_null": `null`, "encoded_broken": `{"count":`, "encoded_trailing": `{"count":1} {"count":2}`}[kind]
						reply = dispatchReply(native, ToolsExecuteToolName, map[string]any{"name": name, "input": raw})
					case "array_input":
						reply = dispatchReply(native, ToolsExecuteToolName, map[string]any{"name": name, "input": []any{}})
					}
					// Compatibility JSON is serialized eagerly, so capture final mutated input.
					if kind == "missing" || kind == "type" || kind == "enum" || kind == "extra" {
						reply = executeReply(native, name, input)
					}
					client.replies = append(client.replies, reply)
					runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, registry)
					result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}})
					if err != nil {
						t.Fatal(err)
					}
					want := 0
					if kind == "valid" || kind == "encoded" || kind == "direct_after_load" || kind == "direct" || kind == "unloaded" {
						want = 1
					}
					if tool.calls != want {
						t.Fatalf("target calls=%d want=%d steps=%#v", tool.calls, want, result.Steps)
					}
					if want == 0 {
						last := result.Steps[len(result.Steps)-1]
						if !last.Skipped || strings.Contains(last.Error, "PRIVATE-SECRET") {
							t.Fatalf("invalid rejection: %#v", last)
						}
					}
					if native {
						// Rejected and successful execute envelopes must both be replayed unchanged.
						messages := client.requests[len(client.requests)-1].Messages
						found := false
						for i, m := range messages {
							if m.Role == llm.RoleAssistant && len(m.ToolCalls) > 0 && reflect.DeepEqual(m.ToolCalls, reply.ToolCalls) {
								found = true
								if i+1 >= len(messages) || messages[i+1].ToolCallID != reply.ToolCalls[0].ID || messages[i+1].ToolName != reply.ToolCalls[0].Name {
									t.Fatal("unpaired native call")
								}
							}
						}
						if !found {
							t.Fatal("original native envelope missing")
						}
					}
				})
			}
		}
	}
}

// 每次运行都从空的加载状态开始，但不需要重新加载：下一次直接 tools_execute 也能执行。
func TestDeferredToolRunsInLaterRunWithoutReload(t *testing.T) {
	tool := &countingTool{name: "rare"}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{loadReply(true, "rare"), executeReply(true, "rare", map[string]any{})}}
	runner, _ := NewRunner(client, Config{MaxSteps: 4, CoreTools: []string{"common"}}, NewToolRegistry(&countingTool{name: "common"}, tool))
	req := Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}}
	if _, err := runner.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	client.replies = []*llm.GenerateResponse{executeReply(true, "rare", map[string]any{})}
	if _, err := runner.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if tool.calls != 2 {
		t.Fatalf("calls=%d", tool.calls)
	}
}

func TestDeferredContractBoundsAreAtomicAndNeverTruncated(t *testing.T) {
	tool := &longDescriptionTestTool{description: strings.Repeat("完整描述", 3000)}
	registry := NewToolRegistry(&countingTool{name: "common"}, tool)
	loader := newDeferredToolLoader(registry, []string{"common"}, nil, nil)
	if _, err := loader.Run(context.Background(), map[string]any{"names": []string{tool.Name(), "missing"}}); err == nil || len(loader.loaded) != 0 {
		t.Fatal("partial load committed")
	}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{loadReply(true, tool.Name())}}
	runner, _ := NewRunner(client, Config{CoreTools: []string{"common"}}, registry)
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}})
	if err != nil {
		t.Fatal(err)
	}
	var output map[string]any
	if json.Unmarshal([]byte(result.Steps[0].Output), &output) != nil || !strings.Contains(result.Steps[0].Output, tool.description) {
		t.Fatal("contract truncated")
	}
	tool.description = strings.Repeat("x", maxLoadedContractChars)
	if _, err := loader.Run(context.Background(), map[string]any{"names": []string{tool.Name()}}); err == nil || len(loader.loaded) != 0 {
		t.Fatal("oversized contract committed")
	}
	if _, err := loader.Run(context.Background(), map[string]any{"names": []string{"common", "common", "common", "common", "common", "common", "common", "common", "common"}}); err == nil {
		t.Fatal("load count not bounded")
	}
}

func TestDeferredRunnerPreservesCrossCuttingBehavior(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, kind := range []string{"terminal", "rich", "image", "permission", "duplicate", "timeout", "error", "search"} {
			t.Run(fmt.Sprintf("%v/%s", native, kind), func(t *testing.T) {
				var tool Tool
				switch kind {
				case "terminal":
					tool = &terminalTestTool{}
				case "rich":
					tool = &richResultTestTool{imageURL: "data:image/png;base64,YQ=="}
				case "image":
					tool = &queuedImageTestTool{}
				case "permission":
					tool = &guardedMutationTool{}
				case "duplicate":
					tool = &countingTool{name: "rare"}
				case "timeout":
					tool = &blockingTool{}
				case "error":
					tool = &errorTestTool{message: "upstream failed"}
				case "search":
					tool = &countingWebSearchTool{}
				}
				client := &dispatchTestClient{replies: []*llm.GenerateResponse{loadReply(native, tool.Name()), executeReply(native, tool.Name(), map[string]any{})}}
				if kind == "duplicate" {
					client.replies = append(client.replies, executeReply(native, tool.Name(), map[string]any{}))
				}
				if kind == "image" {
					client.replies = append(client.replies, &llm.GenerateResponse{Text: `{"action":"final","content":""}`}, &llm.GenerateResponse{Text: `{"action":"final","task_state":"pending","content":"queued"}`})
				}
				if kind == "search" {
					// 搜索不单独限次：加载后的第一次调用加上这里四次都会执行。
					for i := 0; i < 4; i++ {
						client.replies = append(client.replies, executeReply(native, tool.Name(), map[string]any{"query": fmt.Sprint(i)}))
					}
				}
				var events []RunEvent
				// 只有专测超时的用例才给 1 毫秒：race 模式下其他用例的工具（比如计数的搜索）
				// 也会被这 1 毫秒掐掉，次数对不上。
				timeoutMS := 0
				if kind == "timeout" {
					timeoutMS = 1
				}
				runner, _ := NewRunner(client, Config{CoreTools: []string{"common"}, MaxSteps: 10, ToolTimeoutMS: timeoutMS}, NewToolRegistry(&countingTool{name: "common"}, tool))
				result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}, Observer: func(_ context.Context, e RunEvent) { events = append(events, e) }})
				if err != nil {
					t.Fatal(err)
				}
				if result.Steps[1].Tool != tool.Name() {
					t.Fatal("step lost real target name")
				}
				switch kind {
				case "terminal":
					if result.FinishReason != "terminal_tool" {
						t.Fatalf("%#v", result)
					}
				case "rich":
					found := false
					for _, m := range client.requests[len(client.requests)-1].Messages {
						for _, p := range m.Parts {
							if p.Type == llm.ContentPartImageURL {
								found = true
							}
						}
					}
					if !found {
						t.Fatal("image lost")
					}
				case "image":
					if result.Text != "queued" {
						t.Fatalf("pending guard lost: %#v", result)
					}
				case "permission":
					if !result.Steps[1].Skipped || tool.(*guardedMutationTool).calls != 0 {
						t.Fatal("permission bypassed")
					}
				case "duplicate":
					if tool.(*countingTool).calls != 1 || !result.Steps[2].Skipped {
						t.Fatal("duplicate guard bypassed")
					}
				case "timeout", "error":
					if result.Steps[1].Error == "" {
						t.Fatal("error lost")
					}
				case "search":
					if calls := tool.(*countingWebSearchTool).calls; calls != 5 {
						t.Fatalf("search calls = %d, want 5", calls)
					}
				}
				for _, e := range events {
					if e.Tool == ToolsExecuteToolName {
						t.Fatal("observer received envelope name")
					}
				}
			})
		}
	}
}

func TestDeferredParallelCallsPreserveOriginalBatch(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint(reject), func(t *testing.T) {
			first, second := &countingTool{name: "first"}, &countingTool{name: "second"}
			batch := executeReply(true, "first", map[string]any{})
			other := executeReply(true, "second", map[string]any{}).ToolCalls[0]
			other.ID = "second-id"
			batch.ToolCalls = append(batch.ToolCalls, other)
			client := &dispatchTestClient{}
			if !reject {
				client.replies = append(client.replies, loadReply(true, "first", "second"))
			}
			client.replies = append(client.replies, batch)
			runner, _ := NewRunner(client, Config{CoreTools: []string{"common"}}, NewToolRegistry(&countingTool{name: "common"}, first, second))
			if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}}); err != nil {
				t.Fatal(err)
			}
			// 没先加载也照样执行（参数合法），批里的两个调用按顺序都执行。
			if first.calls != 1 || second.calls != 1 {
				t.Fatal("batch must run every call")
			}
			messages := client.requests[len(client.requests)-1].Messages
			found := false
			for i, m := range messages {
				if reflect.DeepEqual(m.ToolCalls, batch.ToolCalls) {
					found = true
					for j, call := range batch.ToolCalls {
						result := messages[i+1+j]
						if result.ToolCallID != call.ID || result.ToolName != call.Name || result.ToolError {
							t.Fatal("batch pairing lost")
						}
					}
				}
			}
			if !found {
				t.Fatal("original batch lost")
			}
		})
	}
}

func TestDeferredProtocolRepairLimitDoesNotExecuteTargets(t *testing.T) {
	tool := &countingTool{name: "rare"}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{executeReply(true, "invented", map[string]any{}), executeReply(true, "invented", map[string]any{})}}
	runner, _ := NewRunner(client, Config{CoreTools: []string{"common"}, ProtocolRepairLimit: 2}, NewToolRegistry(&countingTool{name: "common"}, tool))
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}}})
	if err != nil {
		t.Fatal(err)
	}
	if tool.calls != 0 || result.FinishReason != "protocol_repair_exhausted" || len(result.Steps) != 2 {
		t.Fatalf("%#v", result)
	}
}

// 运行中新注册的工具也走按需调度：进目录，直接调用时按它的定义校验后执行。
func TestDeferredNewCapabilityGoesThroughDispatcher(t *testing.T) {
	registry := NewToolRegistry(&countingTool{name: "common"})
	loader := newDeferredToolLoader(registry, []string{"common"}, nil, nil)
	if loader == nil {
		t.Fatal("dispatcher disabled for future capabilities")
	}
	rare := &countingTool{name: "new"}
	registry.Register(rare)
	if _, err := loader.dispatch(llmAction{Action: "tool", Tool: rare.Name(), Input: map[string]any{}}); err != nil {
		t.Fatalf("new deferred tool rejected: %v", err)
	}
	if _, loaded := loader.loaded[rare.Name()]; !loaded {
		t.Fatal("new deferred tool not recorded as loaded")
	}
	if !strings.Contains(loader.catalog(), "- new(参数不限):") {
		t.Fatal("new capability missing from catalog")
	}
}

func TestDeferredTargetCannotMutateProviderEnvelope(t *testing.T) {
	loader := newDeferredToolLoader(NewToolRegistry(&countingTool{name: "rare"}), []string{"common"}, nil, nil)
	if _, err := loader.Run(context.Background(), map[string]any{"names": []string{"rare"}}); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"nested": []any{map[string]any{"user": "original"}}}
	action, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: map[string]any{"name": "rare", "input": input}})
	if err != nil {
		t.Fatal(err)
	}
	action.Input["added"] = "local"
	action.Input["nested"].([]any)[0].(map[string]any)["user"] = "mutated"
	if input["added"] != nil || input["nested"].([]any)[0].(map[string]any)["user"] != "original" {
		t.Fatal("provider envelope mutated")
	}
}

func TestToolsLoadSeparatesUnknownToolFromDeniedTool(t *testing.T) {
	base := NewToolRegistry(&countingTool{name: "common"}, &MCPTool{serverName: "probe", modelName: "mcp__probe__ping"})
	view, err := base.NewView(Config{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	view.Retain(map[string]bool{"common": true})
	loader := newDeferredToolLoader(view, []string{"common"}, nil, nil)

	_, err = loader.Run(context.Background(), map[string]any{"names": []any{"mcp__probe__ping"}})
	if err == nil || !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("restricted tool error = %v", err)
	}
	_, err = loader.Run(context.Background(), map[string]any{"names": []any{"totally_made_up"}})
	if err == nil || !strings.Contains(err.Error(), "不存在或已禁用") {
		t.Fatalf("unknown tool error = %v", err)
	}

	// 主人视图没有白名单，查无此工具就照实说，不能反过来当成权限问题。
	ownerView, err := base.NewView(Config{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ownerView.Close()
	ownerLoader := newDeferredToolLoader(ownerView, []string{"common"}, nil, nil)
	if _, err := ownerLoader.Run(context.Background(), map[string]any{"names": []any{"mcp__probe__ping"}}); err != nil {
		t.Fatalf("owner load failed: %v", err)
	}
	_, err = ownerLoader.Run(context.Background(), map[string]any{"names": []any{"mcp__probe__missing"}})
	if err == nil || !strings.Contains(err.Error(), "不存在或已禁用") {
		t.Fatalf("owner unknown MCP tool error = %v", err)
	}
}

func TestToolsExecuteReportsRevokedToolAsPermission(t *testing.T) {
	base := NewToolRegistry(&countingTool{name: "common"}, &MCPTool{serverName: "probe", modelName: "mcp__probe__ping"})
	view, err := base.NewView(Config{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	loader := newDeferredToolLoader(view, []string{"common"}, nil, nil)
	if _, err := loader.Run(context.Background(), map[string]any{"names": []any{"mcp__probe__ping"}}); err != nil {
		t.Fatal(err)
	}
	// 加载之后才被机器人开关停用：执行时要说清是权限，而不是让模型重新加载。
	view.ApplyExtensionOverrides(map[string]bool{"mcp:probe": false})
	_, err = loader.dispatch(llmAction{Tool: ToolsExecuteToolName, Input: map[string]any{"name": "mcp__probe__ping", "input": map[string]any{}}})
	if err == nil || !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("revoked tool error = %v", err)
	}
}

type coreEnvelopeClient struct {
	requests []llm.GenerateRequest
}

func (c *coreEnvelopeClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) == 1 {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "core", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "common", "input": map[string]any{"query": "x"}}}}}, nil
	}
	return &llm.GenerateResponse{Text: `{"action":"final","content":"done"}`}, nil
}

// 常驻工具被裹进 tools_execute 时要照常执行，不能回「未在本轮加载，请先 tools_load」：
// 那一步对常驻工具不登记加载状态，模型照做回来还是同一个错，一直耗到协议修复次数用尽。
// 线上 browser_render 就这么连撞了两次。
func TestDeferredExecuteEnvelopeAcceptsCoreTools(t *testing.T) {
	client := &coreEnvelopeClient{}
	common := &countingTool{name: "common"}
	rare := &countingTool{name: "rare"}
	runner, err := NewRunner(client, Config{MaxSteps: 4, CoreTools: []string{"common"}}, NewToolRegistry(common, rare))
	if err != nil {
		t.Fatal(err)
	}
	response, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "用一下常驻工具"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "done" || common.calls != 1 || len(client.requests) != 2 {
		t.Fatalf("response=%#v common calls=%d requests=%d", response, common.calls, len(client.requests))
	}
}

// 模型编出来的工具名不能被当成延迟工具：那条回话让它去 tools_load 一个不存在的东西，
// 再撞一次「不存在」。直接告诉它没有这个工具、名字要照目录写。
func TestDeferredDispatchReportsInventedToolAsMissing(t *testing.T) {
	registry := NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "browser_screenshot"})
	for _, native := range []bool{false, true} {
		for _, reply := range []*llm.GenerateResponse{
			dispatchReply(native, "diana.interactive_browser_take_screenshot", map[string]any{"target_url": "https://example.com"}),
			executeReply(native, "diana.interactive_browser_take_screenshot", map[string]any{}),
		} {
			client := &dispatchTestClient{replies: []*llm.GenerateResponse{reply}}
			runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, registry)
			result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "截个图"}}})
			if err != nil {
				t.Fatal(err)
			}
			first := result.Steps[0]
			if !first.Skipped || !strings.Contains(first.Error, "不存在") || strings.Contains(first.Error, "请先 tools_load，再") {
				t.Fatalf("native=%v: %q", native, first.Error)
			}
		}
	}
	// 真正存在的延迟工具没加载就直接调用：参数合法就当场执行。
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{dispatchReply(false, "browser_screenshot", map[string]any{})}}
	runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, registry)
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "截个图"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Steps[0].Skipped || result.Steps[0].Tool != "browser_screenshot" {
		t.Fatalf("existing deferred tool: %#v", result.Steps[0])
	}
}

// 模型直接调用已加载的延迟工具（线上 gemini-3.8-flash-low 直接调 platform）：按
// tools_execute 同一套校验执行，不再多绕一轮协议修正；上一轮会话恢复的加载状态也算。
func TestDeferredDirectCallRunsLoadedTool(t *testing.T) {
	for _, native := range []bool{false, true} {
		schema := toolObjectSchema([]string{"operation"}, map[string]any{"operation": map[string]any{"type": "string", "enum": []string{"announce"}}})
		rare := &schemaDispatchTool{countingTool: countingTool{name: "platform"}, schema: schema}
		client := &dispatchTestClient{replies: []*llm.GenerateResponse{
			dispatchReply(native, "platform", map[string]any{"operation": "kick"}),
			dispatchReply(native, "platform", map[string]any{"operation": "announce"}),
		}}
		runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, NewToolRegistry(&countingTool{name: "common"}, rare))
		result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "发个群公告"}}, LoadedTools: []string{"platform"}})
		if err != nil {
			t.Fatal(err)
		}
		// 不合 schema 的入参照旧拦下，合规的那次才执行。
		if rare.calls != 1 || len(result.Steps) != 2 || !result.Steps[0].Skipped || result.Steps[1].Skipped || result.Steps[1].Tool != "platform" {
			t.Fatalf("native=%v calls=%d steps=%#v", native, rare.calls, result.Steps)
		}
	}
}

// 没加载过的按需工具被直接调用：参数合法就执行，加载状态照样落到会话里；参数不合法
// 才不执行，把完整契约连同报错交回，下一步照着重新调用。
func TestDeferredDirectCallRunsUnloadedTool(t *testing.T) {
	schema := toolObjectSchema([]string{"query"}, map[string]any{"query": map[string]any{"type": "string"}})
	rare := &schemaDispatchTool{countingTool: countingTool{name: "reminder"}, schema: schema}
	var persisted []string
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		dispatchReply(true, "reminder", map[string]any{"wrong": 1}),
		dispatchReply(true, "reminder", map[string]any{"query": "x"}),
	}}
	runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, NewToolRegistry(&countingTool{name: "common"}, rare))
	result, err := runner.Run(context.Background(), Request{
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "提醒我"}},
		ToolsLoaded: func(names []string) { persisted = names },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rare.calls != 1 || len(result.Steps) != 2 || !result.Steps[0].Skipped || result.Steps[1].Skipped {
		t.Fatalf("calls=%d steps=%#v", rare.calls, result.Steps)
	}
	if !reflect.DeepEqual(persisted, []string{"reminder"}) {
		t.Fatalf("persisted=%v", persisted)
	}
	found := false
	for _, message := range client.requests[1].Messages {
		if message.ToolCallID == "call-reminder" && strings.Contains(message.Content, `"inputSchema"`) {
			found = true
		}
	}
	if !found {
		t.Fatal("contract missing from repair message")
	}
}

// 直接调用不放宽权限：身份白名单外的工具不加载也不执行，已加载后被机器人开关停用的
// 工具同样说成没权限；操作开关（安全模式）照旧在执行前拦下。
func TestDeferredDirectCallKeepsPermissionChecks(t *testing.T) {
	base := NewToolRegistry(&countingTool{name: "common"}, &MCPTool{serverName: "probe", modelName: "mcp__probe__ping"})

	memberView, err := base.NewView(Config{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer memberView.Close()
	memberView.Retain(map[string]bool{"common": true})
	memberLoader := newDeferredToolLoader(memberView, []string{"common"}, nil, nil)
	memberLoader.restore([]string{"mcp__probe__ping"})
	if _, err := memberLoader.dispatch(llmAction{Action: "tool", Tool: "mcp__probe__ping", Input: map[string]any{}}); err == nil || !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("member direct call error = %v", err)
	}
	if len(memberLoader.loaded) != 0 {
		t.Fatalf("denied tool loaded: %v", memberLoader.order)
	}

	ownerView, err := base.NewView(Config{WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ownerView.Close()
	ownerLoader := newDeferredToolLoader(ownerView, []string{"common"}, nil, nil)
	ownerLoader.restore([]string{"mcp__probe__ping"})
	if _, err := ownerLoader.dispatch(llmAction{Action: "tool", Tool: "mcp__probe__ping", Input: map[string]any{}}); err != nil {
		t.Fatalf("owner direct call: %v", err)
	}
	ownerView.ApplyExtensionOverrides(map[string]bool{"mcp:probe": false})
	if _, err := ownerLoader.dispatch(llmAction{Action: "tool", Tool: "mcp__probe__ping", Input: map[string]any{}}); err == nil || !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("revoked direct call error = %v", err)
	}

	platform := &countingTool{name: "platform"}
	registry := NewToolRegistry(&countingTool{name: "common"}, platform)
	registry.DisableOperations("安全模式", DisabledOperation{Tool: "platform", Field: "operation", Values: []string{"kick"}})
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{dispatchReply(true, "platform", map[string]any{"operation": "kick"})}}
	runner, _ := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, registry)
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "踢了他"}}, LoadedTools: []string{"platform"}})
	if err != nil {
		t.Fatal(err)
	}
	if platform.calls != 0 || len(result.Steps) == 0 || !strings.Contains(result.Steps[0].Error, "安全模式") {
		t.Fatalf("disabled operation ran: calls=%d steps=%#v", platform.calls, result.Steps)
	}
}

// 信封写错时报错要直接写出改法，而不是只说不符合 /required。
func TestExecuteEnvelopeErrorShowsFix(t *testing.T) {
	envelope := map[string]any{"input": map[string]any{"name": "invented", "query": "PRIVATE-SECRET"}}
	err := executeEnvelopeError(envelope, validateToolInput(executeInputSchema(), envelope))
	if text := err.Error(); !strings.Contains(text, "缺少必填参数 name") || !strings.Contains(text, `"invented" 不是目录里的工具名`) || strings.Contains(text, "PRIVATE-SECRET") {
		t.Fatalf("nested name: %q", text)
	}
	envelope = map[string]any{"name": "chat_history", "operation": "search"}
	err = executeEnvelopeError(envelope, validateToolInput(executeInputSchema(), envelope))
	if text := err.Error(); !strings.Contains(text, "缺少必填参数 input") || !strings.Contains(text, "多了不支持的参数 operation") || !strings.Contains(text, "目标工具的参数都放进 input") {
		t.Fatalf("flat params: %q", text)
	}
}

// 模型没先 tool_search、直接 tools_execute 但字段名写错（线上 swe-2 把 operation 写成 action）：
// 以前回「未在本轮加载，请先 tool_search」，模型照做再调一遍，白走两步。现在说清哪里不对，
// 把契约一起交回并登记为已加载，下一步改好参数直接重调。
func TestToolsExecuteInvalidInputReturnsContractInsteadOfDemandingSearch(t *testing.T) {
	tool := &schemaTool{name: "chat_history", description: "读聊天记录", schema: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"operation"},
		"properties": map[string]any{
			"operation": map[string]any{"type": "string", "enum": []string{"search", "recent"}},
			"query":     map[string]any{"type": "string"},
		},
	}}
	loader := newDeferredToolLoader(NewToolRegistry(&countingTool{name: "common"}, tool), []string{"common"}, nil, nil)
	_, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: map[string]any{"name": "chat_history", "input": map[string]any{"action": "search", "keyword": "x"}}})
	if err == nil {
		t.Fatal("invalid input accepted")
	}
	if strings.Contains(err.Error(), "未在本轮加载") || !strings.Contains(err.Error(), "参数不符合定义") || !strings.Contains(err.Error(), `"inputSchema"`) || !strings.Contains(err.Error(), "operation") {
		t.Fatalf("error = %v", err)
	}
	if _, loaded := loader.loaded["chat_history"]; !loaded {
		t.Fatal("contract not registered as loaded")
	}
	action, err := loader.dispatch(llmAction{Action: "tool", Tool: ToolsExecuteToolName, Input: map[string]any{"name": "chat_history", "input": map[string]any{"operation": "search", "query": "x"}}})
	if err != nil || action.Tool != "chat_history" {
		t.Fatalf("corrected call: action=%+v err=%v", action, err)
	}
}
