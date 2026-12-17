// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 照 Codex 的 goal 和 Pi 的子代理：不按轮数、时长截停，做到【完成】为止。
func TestBackgroundAgentHasNoRoundOrTimeLimit(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()
	tool := newDianaBackgroundTaskTool(runtime, event)
	var hadDeadline bool
	tool.run = func(ctx context.Context, state backgroundAgentState) (string, error) {
		if _, ok := ctx.Deadline(); ok {
			hadDeadline = true
		}
		if state.Round < 9 {
			return "【进度】第一步还没完", nil
		}
		return "【完成】九轮做完了", nil
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "start", "goal": "要做很多轮的事"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, func() bool { return strings.Contains(sentText(channel), "九轮做完了") })
	states := runtime.backgroundAgentsFor(event)
	if len(states) != 1 || states[0].Phase != "completed" || states[0].Round != 9 || states[0].MaxRounds != 0 {
		t.Fatalf("states = %+v", states)
	}
	if hadDeadline {
		t.Fatal("后台任务还带着总时限")
	}
	if strings.Contains(tool.Description(), "最多") || strings.Contains(mustJSON(tool.InputSchema()), "max_rounds") {
		t.Fatal("工具说明里还留着轮数上限")
	}
}

// 同一个阻塞连续三轮推进不了时，模型报【受阻】，任务停下回报，不再空转。
func TestBackgroundAgentStopsWhenBlocked(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()
	run := func(_ context.Context, state backgroundAgentState) (string, error) {
		if state.Round < 3 {
			return "【进度】仓库要权限，还是拉不下来", nil
		}
		return "【受阻】连续三轮都拉不下私有仓库，需要你给读权限", nil
	}
	if _, err := runtime.startBackgroundAgent(context.Background(), event, "", "改私有仓库的 bug", 0, run, nil); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channel), "需要你给读权限") })
	if states := runtime.backgroundAgentsFor(event); len(states) != 1 || states[0].Phase != "blocked" || states[0].Round != 3 {
		t.Fatalf("states = %+v", states)
	}
	if !strings.Contains(sentText(channel), "卡住了") {
		t.Fatalf("回报 = %q", sentText(channel))
	}
}

func TestBackgroundReportToolBlockedEndsRound(t *testing.T) {
	tool := newBackgroundReportTool(&backgroundReportSink{})
	out, err := tool.Run(context.Background(), map[string]any{"kind": "blocked", "text": "缺权限"})
	if err != nil {
		t.Fatal(err)
	}
	result, terminal := tool.TerminalResult(out)
	if !terminal || result != backgroundAgentBlockedTag+"缺权限" {
		t.Fatalf("result=%q terminal=%v", result, terminal)
	}
	if kind, body := parseBackgroundAgentOutput(result); kind != backgroundAgentBlockedTag || body != "缺权限" {
		t.Fatalf("kind=%q body=%q", kind, body)
	}
}

// 给了 token 预算的目标，用完就停；请求里告诉模型用了多少、还剩多少。
func TestGoalStopsAtTokenBudget(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()
	var lastRequest string
	run := func(_ context.Context, state backgroundAgentState) (string, error) {
		lastRequest = renderBackgroundAgentRequest(state, time.UTC)
		runtime.addBackgroundAgentTokens(state.ID, 400)
		return "【进度】又整理了一部分", nil
	}
	if _, err := runtime.startGoal(context.Background(), event, "整理全部周报", 1000, run, nil); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		state, ok := runtime.currentGoal(event)
		return ok && state.Phase == "budget_limited"
	})
	state, _ := runtime.currentGoal(event)
	if state.Round != 3 || state.TokensUsed != 1200 {
		t.Fatalf("state = %+v", state)
	}
	if !strings.Contains(lastRequest, "token 已用 800，预算 1000，还剩 200") {
		t.Fatalf("请求里没有预算：%q", lastRequest)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channel), "token 预算") })
	if got := runtime.runSlashGoal(context.Background(), event, ""); !strings.Contains(got, "预算用完") || !strings.Contains(got, "1.2k / 预算 1k") {
		t.Fatalf("/goal = %q", got)
	}
}

func TestParseGoalBudget(t *testing.T) {
	cases := []struct {
		in     string
		goal   string
		budget int64
		ok     bool
	}{
		{"整理周报", "整理周报", 0, true},
		{"预算 200k 整理周报", "整理周报", 200_000, true},
		{"budget 1.5m 整理周报", "整理周报", 1_500_000, true},
		{"预算 5万 整理周报", "整理周报", 50_000, true},
		{"预算 很多 整理周报", "整理周报", 0, false},
		{"预算 200k", "", 200_000, true},
	}
	for _, c := range cases {
		goal, budget, ok := parseGoalBudget(c.in)
		if goal != c.goal || budget != c.budget || ok != c.ok {
			t.Errorf("parseGoalBudget(%q) = %q %d %v", c.in, goal, budget, ok)
		}
	}
}
