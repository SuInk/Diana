// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 照 Claude Code 的子 agent：不限做多久，但一直没进展就停；一直在动的照常做完。
func TestSubtaskAgentStopsWhenStalledButKeepsBusyOnes(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	runtime := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"}
	tool := newDianaSubtaskTool(runtime, event)
	tool.stall = 80 * time.Millisecond
	finished := make(chan string, 1)
	tool.agentRun = func(ctx context.Context, _ MessageEvent, finish bool, request string) (string, error) {
		switch {
		case finish:
			finished <- request
			return "收尾", nil
		case strings.Contains(request, "卡住的活"):
			<-ctx.Done()
			return "", ctx.Err()
		default:
			// 一直有进展，总时长远超卡住超时也照样做完。
			for range 20 {
				noteSubtaskProgress(ctx)
				time.Sleep(20 * time.Millisecond)
			}
			return "一直在动的活做完了", nil
		}
	}
	out, err := tool.Run(context.Background(), map[string]any{"tasks": []any{
		map[string]any{"id": "busy", "mode": "agent", "objective": "一直在动的活"},
		map[string]any{"id": "stuck", "mode": "agent", "objective": "卡住的活"},
	}})
	if err != nil || !strings.Contains(out, `"status":"started"`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	select {
	case request := <-finished:
		if !strings.Contains(request, "一直在动的活做完了") || !strings.Contains(request, "没有进展") {
			t.Fatalf("finish request:\n%s", request)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("batch never reached finish")
	}
}

// search/analyze/expert 也挂同一道卡住超时。
func TestSubtaskInlineTaskStopsWhenStalled(t *testing.T) {
	runtime, _ := subtaskRuntime("unused")
	tool := newDianaSubtaskTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"})
	tool.stall = 50 * time.Millisecond
	ctx, stop := withSubtaskStallWatch(context.Background(), tool.stallTimeout())
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stall watch never fired")
	}
	if err := subtaskStallError(ctx, ctx.Err()); err != errSubtaskStalled {
		t.Fatalf("err = %v", err)
	}
	busy, stopBusy := withSubtaskStallWatch(context.Background(), 50*time.Millisecond)
	for range 10 {
		noteSubtaskProgress(busy)
		time.Sleep(20 * time.Millisecond)
	}
	if busy.Err() != nil {
		t.Fatal("有进展的子任务被停了")
	}
	stopBusy()
}

// 一个会话同时派几批子 agent 都行。
func TestSubtaskAgentBatchesNotCappedPerSession(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	runtime := NewRuntime(BotConfig{BotAccount: "42", AgentEnabled: true}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"}
	release := make(chan struct{})
	defer close(release)
	for index := range 4 {
		tool := newDianaSubtaskTool(runtime, event)
		tool.agentRun = func(ctx context.Context, _ MessageEvent, _ bool, _ string) (string, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "好了", nil
		}
		out, err := tool.Run(context.Background(), map[string]any{"tasks": []any{map[string]any{"id": fmt.Sprint(index), "mode": "agent", "objective": "长活"}}})
		if err != nil || !strings.Contains(out, `"status":"started"`) {
			t.Fatalf("batch %d out=%s err=%v", index, out, err)
		}
	}
}

// 照 Pi：一次最多 8 个，材料写多长不限；超过 8 个整次报错、一个都不跑，让模型拆开提交。
func TestSubtaskToolCapsTasksPerCallButNotMaterial(t *testing.T) {
	runtime, provider := subtaskRuntime("结论")
	tool := newDianaSubtaskTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"})
	tasks := make([]any, 0, subtaskMaxTasks+1)
	for index := range subtaskMaxTasks + 1 {
		tasks = append(tasks, map[string]any{"id": fmt.Sprint(index), "mode": "analyze", "objective": strings.Repeat("问", 2000), "material": strings.Repeat("材", 10000)})
	}
	if _, err := tool.Run(context.Background(), map[string]any{"tasks": tasks}); err == nil || !strings.Contains(err.Error(), "拆成几次提交") {
		t.Fatalf("超过 %d 个应报错让模型拆开：%v", subtaskMaxTasks, err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("超限时不应跑任何任务，实际调用 %d 次", len(provider.requests))
	}
	if _, err := tool.Run(context.Background(), map[string]any{"tasks": tasks[:subtaskMaxTasks]}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"tasks": tasks[:1]}); err != nil {
		t.Fatalf("同一轮再派被拦：%v", err)
	}
	if len(provider.requests) != subtaskMaxTasks+1 {
		t.Fatalf("provider calls = %d", len(provider.requests))
	}
}
