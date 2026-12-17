// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// /goal 照 Codex 的 goal（developers.openai.com/cookbook/examples/codex/using_goals_in_codex）：
// 给会话设一个持久目标，后台一轮轮往下做，交出【完成】或到了轮数、时限才停。
// 底下就是 task 后台任务（background_agent.go），只是轮数和时限放宽、一个会话同时只留一个，
// 进度和结果照旧回流到会话里由主会话自然回复。
//
//	/goal <目标>   设目标并开始（仅主人和管理员：会长时间占用模型）
//	/goal          查看目标进度，同 /goal status
//	/goal clear    结束目标，已有进度照旧回流
const goalCommandUsage = "用法：/goal <目标> 设目标并在后台做到完成；/goal 查看进度；/goal clear 结束目标"

func (r *Runtime) runSlashGoal(ctx context.Context, event MessageEvent, args string) string {
	head, rest := splitFirstCommandToken(args)
	switch strings.ToLower(head) {
	case "", "status":
		if rest != "" {
			return goalCommandUsage
		}
		return r.renderGoalStatus(event)
	case "clear", "cancel", "stop":
		if rest != "" {
			return goalCommandUsage
		}
		return r.clearGoal(event)
	case "pause", "resume":
		return "目标暂不支持暂停和恢复；/goal clear 结束后可以重新设。"
	}
	cfg := r.effectiveConfigForEvent(event)
	if denied, ok := requireSlashManager(cfg, event); !ok {
		return denied
	}
	id, err := r.startGoal(ctx, event, args, nil, nil)
	if err != nil {
		return "设目标失败：" + err.Error()
	}
	return fmt.Sprintf("已设目标（%s），在后台做到完成为止，最多 %d 轮、%s；/goal 看进度，/goal clear 结束。",
		id, goalAgentMaxRounds, formatGoalDuration(goalAgentTimeout))
}

// startGoal 开一个目标；run、handoff 为 nil 时用真模型，测试可替换。
func (r *Runtime) startGoal(ctx context.Context, event MessageEvent, goal string, run backgroundRoundRunner, handoff backgroundHandoffRunner) (string, error) {
	goal = strings.TrimSpace(goal)
	return r.startBackgroundAgentWith(ctx, event, "目标："+truncateRunes(goal, 24), goal, goalAgentMaxRounds, true, run, handoff)
}

// currentGoal 找本会话的目标：在做的优先，没有就给最近一个已结束的。
func (r *Runtime) currentGoal(event MessageEvent) (backgroundAgentState, bool) {
	var latest *backgroundAgentState
	for _, state := range r.backgroundAgentsFor(event) {
		if !state.IsGoal {
			continue
		}
		if !backgroundAgentFinished(state.Phase) {
			return state, true
		}
		if latest == nil {
			state := state
			latest = &state
		}
	}
	if latest == nil {
		return backgroundAgentState{}, false
	}
	return *latest, true
}

func (r *Runtime) renderGoalStatus(event MessageEvent) string {
	state, ok := r.currentGoal(event)
	if !ok {
		return "当前没有目标。" + goalCommandUsage
	}
	elapsed := time.Since(state.StartedAt).Round(time.Second)
	if elapsed < 0 || state.StartedAt.IsZero() {
		elapsed = 0
	}
	lines := []string{
		"目标：" + truncateRunes(state.Goal, 200),
		fmt.Sprintf("状态：%s｜第 %d/%d 轮｜已用 %s｜%s", goalPhaseLabel(state.Phase), state.Round, state.MaxRounds, elapsed, state.ID),
	}
	if state.PendingQuestion != "" {
		lines = append(lines, "在等回答："+truncateRunes(state.PendingQuestion, 200))
	} else if n := len(state.Notes); n > 0 {
		lines = append(lines, "最近一轮："+truncateRunes(strings.TrimSpace(state.Notes[n-1]), 200))
	}
	if result := strings.TrimSpace(state.Result); result != "" && backgroundAgentFinished(state.Phase) {
		lines = append(lines, "结果："+truncateRunes(result, 200))
	}
	return strings.Join(lines, "\n")
}

func (r *Runtime) clearGoal(event MessageEvent) string {
	state, ok := r.currentGoal(event)
	if !ok || backgroundAgentFinished(state.Phase) {
		return "当前没有在做的目标。"
	}
	if !r.cancelSessionSubagentTask(event, state.ID) {
		return "当前没有在做的目标。"
	}
	// 排队中被直接摘掉的任务不会再跑到收尾，这里补上状态。
	r.markBackgroundAgentCancelled(event, state.ID)
	return "已结束目标，已有进度会回流到会话。"
}

func goalPhaseLabel(phase string) string {
	switch phase {
	case "queued":
		return "排队中"
	case "running":
		return "进行中"
	case "need_input":
		return "等你回答"
	case "completed":
		return "已完成"
	case "exhausted":
		return "轮数或时间用完"
	case "failed":
		return "出错停止"
	case "cancelled":
		return "已结束"
	}
	return firstNonEmpty(phase, "进行中")
}

func formatGoalDuration(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	}
	return d.String()
}
