// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// blockingShellTool 第一次调用一直等到 ctx 取消；started 在开始等时关闭。
type blockingShellTool struct {
	started chan struct{}
	calls   int
}

func (t *blockingShellTool) Name() string        { return "bash" }
func (t *blockingShellTool) Description() string { return `input: {"command":"..."}` }
func (t *blockingShellTool) Run(ctx context.Context, _ map[string]any) (string, error) {
	t.calls++
	close(t.started)
	<-ctx.Done()
	return "", &BoxRunDetachedError{RunID: "abc123", OutputPath: "/work/s-x/.output/a-abc123.log"}
}

// 每做完一批工具调用把执行过的交换交给 OnExecuted；服务关停打断的那一批照样交出去，
// 被打断的调用换成 ShutdownInterruptedToolError，同一批里已经做完的保留，续跑时把它换成
// 命令的真结果。
func TestRunnerCheckpointsEachBatchAndMarksShutdownInterruption(t *testing.T) {
	search := &recordingSearchTool{output: `{"results":[{"title":"ok"}]}`}
	shell := &blockingShellTool{started: make(chan struct{})}
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "w1", Name: WebSearchToolName, Arguments: map[string]any{"query": "q"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "b1", Name: "bash", Arguments: map[string]any{"command": "sleep 600"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "好了"}}}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 6}, NewToolRegistry(search, shell))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		<-shell.started
		cancel(ErrShutdown)
	}()
	var snapshots []ExecutedTools
	_, _ = runner.Run(ctx, Request{
		Messages:   []llm.Message{{Role: llm.RoleUser, Content: "跑一下"}},
		OnExecuted: func(executed ExecutedTools) { snapshots = append(snapshots, executed) },
	})
	if len(snapshots) < 2 {
		t.Fatalf("snapshots = %d, want one per batch", len(snapshots))
	}
	if first := snapshots[0]; len(first.Steps) != 1 || first.Steps[0].Tool != WebSearchToolName {
		t.Fatalf("first snapshot = %#v", first.Steps)
	}
	last := snapshots[len(snapshots)-1]
	if len(last.Steps) != 2 || !last.Steps[1].Interrupted || !strings.HasPrefix(last.Steps[1].Error, ShutdownInterruptedToolError) {
		t.Fatalf("interrupted step = %#v", last.Steps)
	}
	if !strings.Contains(last.Steps[1].Error, "/work/s-x/.output/a-abc123.log") {
		t.Fatalf("interrupted step should name the output log: %q", last.Steps[1].Error)
	}
	interrupted := -1
	for index, message := range last.Messages {
		if message.ToolCallID == "b1" {
			interrupted = index
		}
	}
	if interrupted < 0 || !strings.Contains(last.Messages[interrupted].Content, ShutdownInterruptedToolError) {
		t.Fatalf("interrupted result missing: %#v", last.Messages)
	}

	content := ToolObservationText("bash", `{"exit_code":0,"output":"done"}`, true)
	if !ReplaceInterruptedToolResult(&last, "bash", content, Step{Tool: "bash", Output: `{"exit_code":0,"output":"done"}`}) {
		t.Fatal("interrupted result not replaced")
	}
	if got := last.Messages[interrupted]; got.Content != content || got.ToolError || got.ToolCallID != "b1" {
		t.Fatalf("replaced message = %#v", got)
	}
	if step := last.Steps[1]; step.Interrupted || step.Index != 2 || step.Output == "" {
		t.Fatalf("replaced step = %#v", step)
	}
	if ReplaceInterruptedToolResult(&last, "bash", content, Step{Tool: "bash"}) {
		t.Fatal("a second replacement must find nothing left to replace")
	}
}

// 用户取消（不是关停）时不写这一批：结果是 context canceled，不是真结果。
func TestRunnerSkipsCheckpointForPlainCancel(t *testing.T) {
	shell := &blockingShellTool{started: make(chan struct{})}
	client := &mixedReplyClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "b1", Name: "bash", Arguments: map[string]any{"command": "sleep 600"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"text": "好了"}}}},
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 6}, NewToolRegistry(shell))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-shell.started
		cancel()
	}()
	calls := 0
	_, _ = runner.Run(ctx, Request{
		Messages:   []llm.Message{{Role: llm.RoleUser, Content: "跑一下"}},
		OnExecuted: func(ExecutedTools) { calls++ },
	})
	if calls != 0 {
		t.Fatalf("plain cancel wrote %d checkpoint(s)", calls)
	}
}
