// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type slowReadTool struct {
	name   string
	delays map[string]time.Duration
	mu     sync.Mutex
	order  []string
	active *atomic.Int32
	peak   *atomic.Int32
}

func (t *slowReadTool) Name() string        { return t.name }
func (t *slowReadTool) Description() string { return t.name }
func (t *slowReadTool) Run(_ context.Context, input map[string]any) (string, error) {
	key := stringFromInput(input, "query") + stringFromInput(input, "url")
	if now := t.active.Add(1); now > t.peak.Load() {
		t.peak.Store(now)
	}
	defer t.active.Add(-1)
	time.Sleep(t.delays[key])
	t.mu.Lock()
	t.order = append(t.order, key)
	t.mu.Unlock()
	return `{"result":"` + key + `"}`, nil
}

type batchClient struct {
	first    []llm.ToolCall
	requests []llm.GenerateRequest
}

func (c *batchClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) == 1 {
		return &llm.GenerateResponse{ToolCalls: c.first}, nil
	}
	return &llm.GenerateResponse{Text: `{"action":"final","content":"done"}`}, nil
}

func toolResults(req llm.GenerateRequest) []llm.Message {
	var out []llm.Message
	for _, msg := range req.Messages {
		if msg.Role == llm.RoleTool {
			out = append(out, msg)
		}
	}
	return out
}

func TestParallelReadsRunConcurrentlyAndKeepCallOrder(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "tools_execute"}[wrapped], func(t *testing.T) {
			testParallelReadsRunConcurrentlyAndKeepCallOrder(t, wrapped)
		})
	}
}

func testParallelReadsRunConcurrentlyAndKeepCallOrder(t *testing.T, wrapped bool) {
	var active, peak atomic.Int32
	search := &slowReadTool{name: WebSearchToolName, active: &active, peak: &peak, delays: map[string]time.Duration{"slow": 60 * time.Millisecond}}
	render := &slowReadTool{name: browserRenderToolName, active: &active, peak: &peak, delays: map[string]time.Duration{"https://ai.google.dev/x": 20 * time.Millisecond}}
	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: WebSearchToolName, Arguments: map[string]any{"query": "slow"}},
		{ID: "c2", Name: finalizeToolName, Arguments: map[string]any{"content": "太早了"}},
		{ID: "c3", Name: browserRenderToolName, Arguments: map[string]any{"url": "https://ai.google.dev/x"}},
	}}
	cfg := Config{}
	if wrapped {
		cfg.CoreTools = []string{search.Name(), render.Name()}
		for i := range client.first {
			call := &client.first[i]
			if call.Name != finalizeToolName {
				call.Arguments = map[string]any{"name": call.Name, "input": call.Arguments}
				call.Name = ToolsExecuteToolName
			}
		}
	}
	runner, err := NewRunner(client, cfg, NewToolRegistry(search, render))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if peak.Load() < 2 {
		t.Fatalf("read calls were not run concurrently, peak=%d", peak.Load())
	}
	// 慢的先发：完成顺序是 render 在前，但回填和步骤记录仍按模型的调用顺序。
	if search.order[0] != "slow" || len(render.order) != 1 {
		t.Fatalf("tools not executed: %v %v", search.order, render.order)
	}
	results := toolResults(client.requests[1])
	if len(results) != 3 || results[0].ToolCallID != "c1" || results[1].ToolCallID != "c2" || results[2].ToolCallID != "c3" {
		t.Fatalf("results must follow call order: %+v", results)
	}
	if !strings.Contains(results[0].Content, "slow") || results[0].ToolError || !results[1].ToolError || !strings.Contains(results[1].Content, "send 没有发出") {
		t.Fatalf("unexpected results: %+v", results)
	}
	if wrapped && (results[0].ToolName != ToolsExecuteToolName || client.first[0].Arguments["name"] != search.Name()) {
		t.Fatal("provider envelope was replaced with the execution target")
	}
	if len(resp.Steps) != 2 || resp.Steps[0].Tool != WebSearchToolName || resp.Steps[1].Tool != browserRenderToolName || resp.Steps[1].Index != 2 {
		t.Fatalf("steps out of order: %+v", resp.Steps)
	}
	if resp.Text != "done" {
		t.Fatalf("finalize should wait for the next step, got %q", resp.Text)
	}
}

func TestParallelReadsFallBackToSequentialWithSideEffects(t *testing.T) {
	var active, peak atomic.Int32
	search := &slowReadTool{name: WebSearchToolName, active: &active, peak: &peak, delays: map[string]time.Duration{}}
	writer := &countingTool{name: "memory"}
	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: "memory", Arguments: map[string]any{"query": "先写"}},
		{ID: "c2", Name: WebSearchToolName, Arguments: map[string]any{"query": "再搜"}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 4}, NewToolRegistry(search, writer))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "记一下再查"}}}); err != nil {
		t.Fatal(err)
	}
	// 带副作用的调用混在里面时不并行：按模型写的顺序一个一个执行，但都要执行到。
	if writer.calls != 1 || len(search.order) != 1 || peak.Load() > 1 {
		t.Fatalf("mixed batch must run every call one by one: writes=%d searches=%v peak=%d", writer.calls, search.order, peak.Load())
	}
}

func TestParallelReadsRespectStepBudget(t *testing.T) {
	var active, peak atomic.Int32
	search := &slowReadTool{name: WebSearchToolName, active: &active, peak: &peak, delays: map[string]time.Duration{}}
	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: WebSearchToolName, Arguments: map[string]any{"query": "a"}},
		{ID: "c2", Name: WebSearchToolName, Arguments: map[string]any{"query": "b"}},
		{ID: "c3", Name: WebSearchToolName, Arguments: map[string]any{"query": "c"}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 2}, NewToolRegistry(search))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查"}}}); err != nil {
		t.Fatal(err)
	}
	if len(search.order) != 2 {
		t.Fatalf("ran %d searches with a budget of 2", len(search.order))
	}
	results := toolResults(client.requests[1])
	if len(results) != 3 || !results[2].ToolError || !strings.Contains(results[2].Content, "步数已用完") {
		t.Fatalf("over-budget call must be reported: %+v", results)
	}
}

func TestParallelReadsRespectDeferredContracts(t *testing.T) {
	for _, kind := range []string{"unloaded", "invalid", "valid"} {
		t.Run(kind, func(t *testing.T) {
			search := &schemaDispatchTool{countingTool: countingTool{name: WebSearchToolName}, schema: toolObjectSchema([]string{"query"}, map[string]any{"query": toolStringParam("query")})}
			render := &schemaDispatchTool{countingTool: countingTool{name: browserRenderToolName}, schema: toolObjectSchema([]string{"url"}, map[string]any{"url": toolStringParam("url")})}
			client := &dispatchTestClient{}
			if kind != "unloaded" {
				client.replies = append(client.replies, loadReply(true, search.Name()), loadReply(true, render.Name()))
			}
			query := any("news")
			if kind == "invalid" {
				query = 123
			}
			client.replies = append(client.replies, &llm.GenerateResponse{ToolCalls: []llm.ToolCall{
				{ID: "search", Name: search.Name(), Arguments: map[string]any{"query": query}},
				{ID: "render", Name: render.Name(), Arguments: map[string]any{"url": "https://example.com"}},
			}})
			runner, err := NewRunner(client, Config{MaxSteps: 5, CoreTools: []string{"common"}}, NewToolRegistry(&countingTool{name: "common"}, search, render))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "research"}}}); err != nil {
				t.Fatal(err)
			}
			// 没加载也能直接并行执行；参数不合法的那一批照旧不执行。
			want := 1
			if kind == "invalid" {
				want = 0
			}
			if search.calls != want || render.calls != want {
				t.Fatalf("%s: search=%d render=%d want each %d", kind, search.calls, render.calls, want)
			}
		})
	}
}

func TestParallelWrappedReadsPreserveGuards(t *testing.T) {
	for _, kind := range []string{"valid", "invalid", "missing", "disabled", "sequential", "no-loader", "string-input"} {
		t.Run(kind, func(t *testing.T) {
			search := &schemaDispatchTool{countingTool: countingTool{name: WebSearchToolName}, schema: toolObjectSchema([]string{"query"}, map[string]any{"query": toolStringParam("query")})}
			registry := NewToolRegistry(search, &countingTool{name: "memory"})
			runner, err := NewRunner(&batchClient{}, Config{CoreTools: []string{"common"}}, registry)
			if err != nil {
				t.Fatal(err)
			}
			runner.loader = newDeferredToolLoader(registry, []string{"common"}, nil, nil)
			name := search.Name()
			var input any = map[string]any{"query": "news"}
			switch kind {
			case "invalid":
				input = map[string]any{"query": 123}
			case "missing":
				registry.Remove(name)
			case "disabled":
				registry.DisableOperations("blocked", DisabledOperation{Tool: name, Field: "query", Values: []string{"news"}})
			case "sequential":
				name = "memory"
			case "no-loader":
				runner.loader = nil
			case "string-input":
				input = `{"query":"news"}`
			}
			call := llm.ToolCall{Name: ToolsExecuteToolName, Arguments: map[string]any{"name": name, "input": input}}
			// 第二个调用换一个查询词：同批完全相同的调用本来就退回逐个执行。
			other := input
			switch typed := input.(type) {
			case map[string]any:
				if _, isString := typed["query"].(string); isString {
					other = map[string]any{"query": "weather"}
				}
			case string:
				other = `{"query":"weather"}`
			}
			second := llm.ToolCall{Name: ToolsExecuteToolName, Arguments: map[string]any{"name": name, "input": other}}
			_, ok := runner.parallelReadBatch([]llm.ToolCall{call, second})
			want := kind == "valid" || kind == "string-input"
			if ok != want {
				t.Fatalf("parallel=%v, want %v", ok, want)
			}
			if search.calls != 0 {
				t.Fatal("eligibility check executed a tool")
			}
		})
	}
}

func TestParallelReadsResolveSearchToolFamily(t *testing.T) {
	var active, peak atomic.Int32
	web := &slowReadTool{name: WebSearchToolName, delays: map[string]time.Duration{"diana": 60 * time.Millisecond}, active: &active, peak: &peak}
	render := &slowReadTool{name: browserRenderToolName, delays: map[string]time.Duration{"https://example.com": 60 * time.Millisecond}, active: &active, peak: &peak}
	registry := NewToolRegistry(web, render)
	registry.RegisterFamily(SearchToolFamily())

	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: SearchFamilyName, Arguments: map[string]any{"action": "web", "query": "diana"}},
		{ID: "c2", Name: SearchFamilyName, Arguments: map[string]any{"action": "read", "url": "https://example.com"}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 6}, registry)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var displayTools []string
	_, err = runner.Run(context.Background(), Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "查两件事"}},
		Observer: func(_ context.Context, ev RunEvent) {
			if ev.Phase == RunPhaseToolCompleted {
				mu.Lock()
				displayTools = append(displayTools, ev.DisplayTool)
				mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if peak.Load() < 2 {
		t.Fatalf("search family calls did not run in parallel: peak=%d", peak.Load())
	}
	if len(displayTools) != 2 || displayTools[0] != SearchFamilyName || displayTools[1] != SearchFamilyName {
		t.Fatalf("displayTools = %#v, want two %q", displayTools, SearchFamilyName)
	}
}

type isolatedHistoryTool struct{ richResultTestTool }

func (*isolatedHistoryTool) Name() string          { return "chat_history" }
func (*isolatedHistoryTool) NewReadTool(bool) Tool { return &isolatedHistoryTool{} }
func (t *isolatedHistoryTool) Run(_ context.Context, input map[string]any) (string, error) {
	t.imageURL = "data:image/png;base64," + stringFromInput(input, "query")
	return "已读图片", nil
}

func TestParallelReadsPreserveIndependentImages(t *testing.T) {
	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: "chat_history", Arguments: map[string]any{"query": "YQ=="}},
		{ID: "c2", Name: "chat_history", Arguments: map[string]any{"query": "Yg=="}},
	}}
	tool := &isolatedHistoryTool{}
	runner, err := NewRunner(client, Config{MaxSteps: 6, PlainTextReplyMode: true}, NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := runner.parallelReadBatch(client.first); !ok {
		t.Fatal("独立的历史查询应保留并行")
	}
	if _, err = runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "查两张图"}}}); err != nil || len(client.requests) < 2 {
		t.Fatalf("缺少第二轮请求: %v", err)
	}
	var images []string
	for _, m := range client.requests[1].Messages {
		for _, p := range m.Parts {
			if p.Type == llm.ContentPartImageURL {
				images = append(images, p.ImageURL)
			}
		}
	}
	if tool.imageURL != "" || len(images) != 2 || !strings.HasSuffix(images[0], "YQ==") || !strings.HasSuffix(images[1], "Yg==") {
		t.Fatalf("附件未按调用隔离: %v", images)
	}
}

// 工作区只读文件工具同一步发来多个时并行执行，结果仍按调用顺序回填。
func TestParallelReadsIncludeWorkspaceReadTools(t *testing.T) {
	var active, peak atomic.Int32
	delays := map[string]time.Duration{"a": 80 * time.Millisecond, "b": 80 * time.Millisecond, "c": 80 * time.Millisecond}
	read := &slowReadTool{name: "read", active: &active, peak: &peak, delays: delays}
	grep := &slowReadTool{name: "grep", active: &active, peak: &peak, delays: delays}
	list := &slowReadTool{name: "list_files", active: &active, peak: &peak, delays: delays}
	client := &batchClient{first: []llm.ToolCall{
		{ID: "c1", Name: "read", Arguments: map[string]any{"query": "a"}},
		{ID: "c2", Name: "grep", Arguments: map[string]any{"query": "b"}},
		{ID: "c3", Name: "list_files", Arguments: map[string]any{"query": "c"}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 6}, NewToolRegistry(read, grep, list))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "看看这几个文件"}}}); err != nil {
		t.Fatal(err)
	}
	if peak.Load() < 2 {
		t.Fatalf("workspace read tools should run concurrently, peak=%d", peak.Load())
	}
	results := toolResults(client.requests[1])
	if len(results) != 3 || !strings.Contains(results[0].Content, "a") || !strings.Contains(results[1].Content, "b") || !strings.Contains(results[2].Content, "c") {
		t.Fatalf("results must follow call order: %+v", results)
	}
}

// 默认并行：没登记成顺序的工具（这里模拟 bash）和只读工具同批并行；同批完全相同的调用和
// 登记为顺序的工具都退回逐个执行。
func TestParallelByDefaultExceptSequentialAndDuplicates(t *testing.T) {
	var active, peak atomic.Int32
	delays := map[string]time.Duration{"a": 80 * time.Millisecond, "b": 80 * time.Millisecond}
	bash := &slowReadTool{name: "bash", active: &active, peak: &peak, delays: delays}
	read := &slowReadTool{name: "read", active: &active, peak: &peak, delays: delays}
	runner, err := NewRunner(&batchClient{}, Config{MaxSteps: 6}, NewToolRegistry(bash, read, &countingTool{name: "memory"}))
	if err != nil {
		t.Fatal(err)
	}
	call := func(name, query string) llm.ToolCall {
		return llm.ToolCall{Name: name, Arguments: map[string]any{"query": query}}
	}
	if _, ok := runner.parallelReadBatch([]llm.ToolCall{call("bash", "a"), call("read", "b")}); !ok {
		t.Fatal("unregistered tools should run in parallel by default")
	}
	if _, ok := runner.parallelReadBatch([]llm.ToolCall{call("bash", "a"), call("memory", "b")}); ok {
		t.Fatal("a sequential tool must make the whole batch sequential")
	}
	if _, ok := runner.parallelReadBatch([]llm.ToolCall{call("bash", "a"), call("bash", "a")}); ok {
		t.Fatal("identical calls must fall back to sequential duplicate handling")
	}
}

// 照 Pi 的 file-mutation-queue：同一路径的写入互斥，不同路径不互相等待。
func TestLockFilePathSerializesSamePath(t *testing.T) {
	root := t.TempDir()
	unlock := lockFilePath(root, "a.txt")
	acquired := make(chan struct{})
	go func() {
		defer lockFilePath(root, "./a.txt")()
		close(acquired)
	}()
	otherDone := make(chan struct{})
	go func() {
		defer lockFilePath(root, "b.txt")()
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(time.Second):
		t.Fatal("a different path must not wait")
	}
	select {
	case <-acquired:
		t.Fatal("the same path must wait for the first writer")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("the second writer must proceed after unlock")
	}
}
