// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// /goal 设的目标轮数和时限比普通后台任务宽，同一会话只留一个，能查看、能结束。
func TestSlashGoalLifecycle(t *testing.T) {
	runtime, channel, event := backgroundTestRuntime()
	ctx := context.Background()
	if got := runtime.runSlashGoal(ctx, event, ""); !strings.Contains(got, "当前没有目标") {
		t.Fatalf("没有目标时 = %q", got)
	}
	run := func(ctx context.Context, state backgroundAgentState) (string, error) {
		if state.Round == 1 {
			return "【进度】列好了待办", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	}
	id, err := runtime.startGoal(ctx, event, "把周报整理成表格", run, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		state, ok := runtime.currentGoal(event)
		return ok && state.Round == 2
	})
	state, _ := runtime.currentGoal(event)
	if !state.IsGoal || state.MaxRounds != goalAgentMaxRounds || state.ID != id {
		t.Fatalf("目标状态 = %+v", state)
	}
	status := runtime.runSlashGoal(ctx, event, "status")
	for _, want := range []string{"把周报整理成表格", "进行中", "第 2/20 轮", "列好了待办", id} {
		if !strings.Contains(status, want) {
			t.Fatalf("/goal status 缺 %q：%q", want, status)
		}
	}
	if _, err := runtime.startGoal(ctx, event, "第二个目标", run, nil); err == nil || !strings.Contains(err.Error(), "/goal clear") {
		t.Fatalf("同一会话第二个目标没被拦：%v", err)
	}
	// 普通后台任务不受「一个目标」的限制。
	other, err := runtime.startBackgroundAgent(ctx, event, "", "顺手查个资料", 1, func(context.Context, backgroundAgentState) (string, error) { return "【完成】查到了", nil }, nil)
	if err != nil {
		t.Fatalf("有目标时普通后台任务被拦：%v", err)
	}
	if got := runtime.runSlashGoal(ctx, event, "clear"); !strings.Contains(got, "已结束目标") {
		t.Fatalf("/goal clear = %q", got)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		state, ok := runtime.currentGoal(event)
		return ok && state.Phase == "cancelled" && strings.Contains(sentText(channel), "列好了待办")
	})
	if got := runtime.runSlashGoal(ctx, event, "clear"); !strings.Contains(got, "没有在做的目标") {
		t.Fatalf("结束后再 clear = %q", got)
	}
	if got := runtime.runSlashGoal(ctx, event, ""); !strings.Contains(got, "已结束") {
		t.Fatalf("结束后查看 = %q", got)
	}
	_ = other
}

func TestSlashGoalPermissionAndUsage(t *testing.T) {
	runtime, _, event := backgroundTestRuntime()
	ctx := context.Background()
	if got := runtime.runSlashGoal(ctx, event, "整理周报"); !strings.Contains(got, "权限不足") {
		t.Fatalf("非管理员设目标 = %q", got)
	}
	if got := runtime.runSlashGoal(ctx, event, "pause"); !strings.Contains(got, "暂不支持") {
		t.Fatalf("/goal pause = %q", got)
	}
	if got := runtime.runSlashGoal(ctx, event, "status 多余"); got != goalCommandUsage {
		t.Fatalf("/goal status 多余 = %q", got)
	}
	if states := runtime.backgroundAgentsFor(event); len(states) != 0 {
		t.Fatalf("不该开任务：%+v", states)
	}
}

func TestSessionCommandsListsGoal(t *testing.T) {
	found := false
	for _, spec := range NewSessionCommandsPlugin().Manifest().Commands {
		found = found || spec.Name == "goal"
	}
	if !found {
		t.Fatal("会话指令里没有 /goal")
	}
}
