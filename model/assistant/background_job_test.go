// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBackgroundJobRunsZeroLLMAndHandsOffToMainSession(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()
	event.Kind = EventKindGroup
	event.GroupID = "group-job"
	event.MessageID = "98765"
	event.SenderName = "Alice"

	var mu sync.Mutex
	var handoffReq string
	var handoffPhase string

	jobTool := newDianaBackgroundJobTool(runtime, event)
	jobTool.handoff = func(_ context.Context, state backgroundAgentState, phase, body string) (string, error) {
		mu.Lock()
		handoffPhase = phase
		handoffReq = renderBackgroundHandoffRequest(state, phase, body)
		mu.Unlock()
		return "脚本跑完啦：" + body, nil
	}

	// 不替换 jobTool.run，直接走真实 runBackgroundJobScript + agent.RunCodeModeScript（零 LLM）！
	out, err := jobTool.Run(context.Background(), map[string]any{
		"title": "统计简单算术",
		"code":  `const sum = [10, 20, 12].reduce((a, b) => a + b, 0); return {sum};`,
	})
	if err != nil {
		t.Fatalf("start background_job failed: %v", err)
	}
	var started struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal([]byte(out), &started)
	if !strings.HasPrefix(started.ID, "job-") || started.Status != "started" {
		t.Fatalf("unexpected started payload: %s", out)
	}

	waitForCondition(t, 5*time.Second, func() bool {
		return strings.Contains(sentText(channel), `"sum":42`)
	})

	mu.Lock()
	gotPhase, gotReq := handoffPhase, handoffReq
	mu.Unlock()
	if gotPhase != "completed" {
		t.Fatalf("handoff phase = %q, want completed", gotPhase)
	}
	if !strings.Contains(gotReq, fmt.Sprintf("[job %s done ↪ #98765] 统计简单算术", started.ID)) {
		t.Fatalf("handoff request = %q", gotReq)
	}

	// 通过 background_task(status) 能统一查到这个 job，且 message 会明确拒绝 job。
	taskTool := newDianaBackgroundTaskTool(runtime, event)
	statusOut, err := taskTool.Run(context.Background(), map[string]any{"operation": "status", "id": started.ID})
	if err != nil || !strings.Contains(statusOut, `"kind":"job"`) || !strings.Contains(statusOut, `"phase":"completed"`) {
		t.Fatalf("job status = %s, %v", statusOut, err)
	}
	if _, err := taskTool.Run(context.Background(), map[string]any{"operation": "message", "id": started.ID, "text": "追加"}); err == nil {
		t.Fatal("message on background job should fail")
	}
}

func TestBackgroundJobFailureHandoffAndCancelAndConcurrencyLimit(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()

	// 1. 失败时回流 failed 状态。
	failTool := newDianaBackgroundJobTool(runtime, event)
	failTool.run = func(context.Context, backgroundAgentState) (string, error) {
		return "", errors.New("script boom")
	}
	if _, err := failTool.Run(context.Background(), map[string]any{"title": "必败脚本", "code": "return 1;"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return strings.Contains(sentText(channel), "执行失败") && strings.Contains(sentText(channel), "script boom")
	})

	// 2. 并发上限（4 个）且可由 background_task(cancel) 取消。
	release := make(chan struct{})
	defer close(release)
	blockTool := newDianaBackgroundJobTool(runtime, event)
	blockTool.run = func(ctx context.Context, _ backgroundAgentState) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "ok", nil
		}
	}
	ids := make([]string, 0, backgroundJobPerSession)
	for i := range backgroundJobPerSession {
		out, err := blockTool.Run(context.Background(), map[string]any{
			"title": fmt.Sprintf("长脚本-%d", i+1),
			"code":  "return 1;",
		})
		if err != nil {
			t.Fatalf("start job %d: %v", i+1, err)
		}
		var started struct{ ID string }
		_ = json.Unmarshal([]byte(out), &started)
		ids = append(ids, started.ID)
	}
	if _, err := blockTool.Run(context.Background(), map[string]any{"title": "超出上限", "code": "return 1;"}); err == nil {
		t.Fatal("expected 5th concurrent background_job to hit limit")
	}

	// 通过 background_task(cancel) 取消其中一个 job。
	taskTool := newDianaBackgroundTaskTool(runtime, event)
	if _, err := taskTool.Run(context.Background(), map[string]any{"operation": "cancel", "id": ids[0]}); err != nil {
		t.Fatalf("cancel job failed: %v", err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		for _, st := range runtime.backgroundAgentsFor(event) {
			if st.ID == ids[0] && st.Phase == "cancelled" {
				return true
			}
		}
		return false
	})
}

// job 是等外部状态（对面落子、构建跑完）的正规出口：描述里要教会模型在脚本里
// 用 bash sleep 隔一段再查，到了再 return 回流，而不是在主会话里一轮轮空等。
func TestBackgroundJobDescriptionTeachesPollingWithBashSleep(t *testing.T) {
	tool := newDianaBackgroundJobTool(nil, MessageEvent{})
	for _, want := range []string{"等外部状态", `tools.bash({command: "sleep`, "return", "回流主会话"} {
		if !strings.Contains(tool.Description(), want) {
			t.Fatalf("job description missing %q: %s", want, tool.Description())
		}
	}
	// 按需目录里显示的是 work 族那一行（族定位 + 动作名），job 自己的说明进不去：
	// 「等外部状态用 job」必须写在族定位里，模型才会在目录里看到它。
	work := workToolFamily()
	if !strings.Contains(work.Description, "外部状态") || !strings.Contains(work.Description, "job") {
		t.Fatalf("work family description does not route waiting to job: %s", work.Description)
	}
	for _, member := range work.Members {
		if member.Action == "job" && !strings.Contains(member.Summary, "sleep") {
			t.Fatalf("job member summary missing polling usage: %s", member.Summary)
		}
	}
}

// 后台脚本也要留调试记录：起止两步带上任务号、脚本代码和交出的结果，事件页的
// 「调试信息」按任务号筛出来就是这个 job 的全过程。
func TestBackgroundJobRecordsDebugTraceUnderTaskID(t *testing.T) {
	channel := &concurrentRecordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", DebugModeEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "message-job-trace"}

	jobTool := newDianaBackgroundJobTool(runtime, event)
	jobTool.handoff = func(_ context.Context, _ backgroundAgentState, _ string, body string) (string, error) {
		return "跑完了：" + body, nil
	}
	ctx := runtime.withDebugTraceContext(context.Background(), event)
	out, err := jobTool.Run(ctx, map[string]any{
		"title": "算个和",
		"code":  `return {sum: 1 + 2};`,
	})
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(out), &started)

	phaseOf := func(phase string) map[string]any {
		for _, entry := range logs.entriesSnapshot() {
			if entry.Action == "debug_trace" && entry.Metadata["subtask_id"] == started.ID && entry.Metadata["phase"] == phase {
				return entry.Metadata
			}
		}
		return nil
	}
	waitForCondition(t, 5*time.Second, func() bool { return phaseOf("background_job_finished") != nil })

	begin := phaseOf("background_job_started")
	if begin == nil {
		t.Fatal("缺少后台脚本开始的调试记录")
	}
	input, _ := begin["tool_input"].(map[string]any)
	if !strings.Contains(fmt.Sprint(input["code"]), "1 + 2") {
		t.Fatalf("开始记录没带脚本代码：%#v", begin)
	}
	end := phaseOf("background_job_finished")
	if !strings.Contains(fmt.Sprint(end["tool_output"]), `"sum":3`) || end["error"] != nil {
		t.Fatalf("结束记录没带结果：%#v", end)
	}
}
