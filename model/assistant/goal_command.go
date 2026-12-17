// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// /goal 照 Codex 的 goal（developers.openai.com/cookbook/examples/codex/using_goals_in_codex，
// 源码 openai/codex codex-rs/ext/goal）：给会话设一个持久目标，后台一轮轮往下做，不按轮数、
// 时长截停，交出【完成】、【受阻】，被结束，或用完发起人给的 token 预算才停。底下就是 task
// 后台任务（background_agent.go），一个会话同时只留一个目标，进度和结果照旧回流到会话里。
//
//	/goal <目标>             设目标并开始（仅主人和管理员：会长时间占用模型）
//	/goal 预算 200k <目标>   同上，用完 20 万 token 就停；预算只在这样写明时才有
//	/goal                    查看目标进度，同 /goal status
//	/goal edit <新目标>      改目标，已做的轮次、记录和 token 用量都留着，下一轮按新目标做
//
// 已有目标在做时又发 /goal <新目标>，照 Codex 先让人选（它弹「Replace current goal /
// Cancel」）：新目标先暂存，回 /goal replace 换掉旧目标从头做，/goal edit 改成新目标
// 并保留进度，/goal keep 保留旧目标。
//
//	/goal clear              结束目标，已有进度照旧回流
const goalCommandUsage = "用法：/goal <目标> 设目标并在后台做到完成；/goal 预算 200k <目标> 限定 token 用量；/goal 查看进度；/goal edit <新目标> 改目标；/goal clear 结束目标"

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
	switch strings.ToLower(head) {
	case "edit":
		if rest == "" {
			draft, ok := r.takeGoalDraft(event)
			if !ok {
				return goalCommandUsage
			}
			rest = draft.Goal
		} else {
			r.takeGoalDraft(event)
		}
		return r.editGoal(event, rest)
	case "replace":
		if rest != "" {
			return goalCommandUsage
		}
		return r.replaceGoal(ctx, event)
	case "keep":
		if rest != "" {
			return goalCommandUsage
		}
		if _, ok := r.takeGoalDraft(event); !ok {
			return "没有待选的新目标。"
		}
		return "好，保留当前目标，新目标不设了。"
	}
	goal, budget, ok := parseGoalBudget(args)
	if !ok || strings.TrimSpace(goal) == "" {
		return goalCommandUsage
	}
	if current, ok := r.currentGoal(event); ok && !backgroundAgentFinished(current.Phase) {
		return r.offerGoalChoice(event, current, goal, budget)
	}
	r.takeGoalDraft(event) // 直接设了新目标，之前没选的就作废
	return r.launchGoal(ctx, event, goal, budget)
}

func (r *Runtime) launchGoal(ctx context.Context, event MessageEvent, goal string, budget int64) string {
	id, err := r.startGoal(ctx, event, goal, budget, nil, nil)
	if err != nil {
		return "设目标失败：" + err.Error()
	}
	if budget > 0 {
		return fmt.Sprintf("已设目标（%s），在后台做到完成为止，token 预算 %s；/goal 看进度，/goal clear 结束。", id, formatGoalTokens(budget))
	}
	return fmt.Sprintf("已设目标（%s），在后台做到完成或卡住为止；/goal 看进度，/goal clear 结束。", id)
}

// parseGoalBudget 认开头的「预算 200k」「budget 2m」「预算 5万」，返回剩下的目标正文。
// 开头不是预算就整段当目标；写了预算却认不出数，返回 ok=false。
func parseGoalBudget(args string) (goal string, budget int64, ok bool) {
	head, rest := splitFirstCommandToken(args)
	switch strings.ToLower(head) {
	case "预算", "budget":
	default:
		return strings.TrimSpace(args), 0, true
	}
	amount, goal := splitFirstCommandToken(rest)
	budget, ok = parseTokenAmount(amount)
	return strings.TrimSpace(goal), budget, ok && budget > 0
}

func parseTokenAmount(text string) (int64, bool) {
	text = strings.ToLower(strings.TrimSpace(text))
	multiplier := int64(1)
	for _, unit := range []struct {
		suffix string
		value  int64
	}{{"k", 1_000}, {"m", 1_000_000}, {"千", 1_000}, {"万", 10_000}} {
		if strings.HasSuffix(text, unit.suffix) {
			text, multiplier = strings.TrimSuffix(text, unit.suffix), unit.value
			break
		}
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value <= 0 || value*float64(multiplier) > 1e15 {
		return 0, false
	}
	return int64(value * float64(multiplier)), true
}

func formatGoalTokens(tokens int64) string {
	switch {
	case tokens >= 1_000_000 && tokens%10_000 == 0:
		return strconv.FormatFloat(float64(tokens)/1_000_000, 'f', -1, 64) + "M"
	case tokens >= 1_000 && tokens%100 == 0:
		return strconv.FormatFloat(float64(tokens)/1_000, 'f', -1, 64) + "k"
	}
	return strconv.FormatInt(tokens, 10)
}

// startGoal 开一个目标；budget 为 0 是不设预算。run、handoff 为 nil 时用真模型，测试可替换。
func (r *Runtime) startGoal(ctx context.Context, event MessageEvent, goal string, budget int64, run backgroundRoundRunner, handoff backgroundHandoffRunner) (string, error) {
	goal = strings.TrimSpace(goal)
	return r.startBackgroundAgentWith(ctx, event, "目标："+truncateRunes(goal, 24), goal, 0,
		backgroundAgentOptions{IsGoal: true, TokenBudget: budget}, run, handoff)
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
		fmt.Sprintf("状态：%s｜第 %s 轮｜已用 %s｜%s", goalPhaseLabel(state.Phase), backgroundRoundLabel(state.Round, state.MaxRounds), elapsed, state.ID),
	}
	if state.TokenBudget > 0 {
		lines = append(lines, fmt.Sprintf("token：已用 %s / 预算 %s", formatGoalTokens(state.TokensUsed), formatGoalTokens(state.TokenBudget)))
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

// goalDraft 是已有目标时又发来的新目标，留到发起人选了或又发了新目标为止。
type goalDraft struct {
	Goal   string
	Budget int64
}

// offerGoalChoice 已有目标在做时，把新目标暂存起来，让发起人选怎么处理。
func (r *Runtime) offerGoalChoice(event MessageEvent, current backgroundAgentState, goal string, budget int64) string {
	r.subagentMu.Lock()
	if r.goalDrafts == nil {
		r.goalDrafts = map[string]goalDraft{}
	}
	r.goalDrafts[sessionKey(event)] = goalDraft{Goal: strings.TrimSpace(goal), Budget: budget}
	r.subagentMu.Unlock()
	return fmt.Sprintf("这个会话已经有一个目标在做（第 %s 轮）：%s\n要怎么处理新目标「%s」？\n"+
		"/goal replace：结束当前目标，换成新目标从头做\n"+
		"/goal edit：把当前目标改成新目标，已做的进度保留\n"+
		"/goal keep：保留当前目标，不设新目标",
		backgroundRoundLabel(current.Round, current.MaxRounds), truncateRunes(current.Goal, 60), truncateRunes(goal, 60))
}

// takeGoalDraft 取走本会话暂存的新目标。
func (r *Runtime) takeGoalDraft(event MessageEvent) (goalDraft, bool) {
	session := sessionKey(event)
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	draft, ok := r.goalDrafts[session]
	delete(r.goalDrafts, session)
	return draft, ok
}

// replaceGoal 结束当前目标（已有进度照旧回流），用暂存的新目标从头开始。
func (r *Runtime) replaceGoal(ctx context.Context, event MessageEvent) string {
	draft, ok := r.takeGoalDraft(event)
	if !ok {
		return "没有待选的新目标；直接 /goal <目标> 设一个。"
	}
	if current, ok := r.currentGoal(event); ok && !backgroundAgentFinished(current.Phase) {
		if r.cancelSessionSubagentTask(event, current.ID) {
			r.markBackgroundAgentCancelled(event, current.ID)
		}
	}
	return r.launchGoal(ctx, event, draft.Goal, draft.Budget)
}

// editGoal 照 Codex 的 /goal edit 改目标：已做的轮次、记录、发起人补充和 token 用量都留着，
// 下一轮请求写明目标已被改过、以新的为准。正在等回答的目标，改完直接按新目标接着做。
func (r *Runtime) editGoal(event MessageEvent, goal string) string {
	goal = strings.TrimSpace(goal)
	current, ok := r.currentGoal(event)
	if !ok || backgroundAgentFinished(current.Phase) {
		return "当前没有在做的目标，直接 /goal <目标> 设一个。"
	}
	r.subagentMu.Lock()
	state, ok := r.backgroundAgents[current.ID]
	if !ok || backgroundAgentFinished(state.Phase) {
		r.subagentMu.Unlock()
		return "当前没有在做的目标，直接 /goal <目标> 设一个。"
	}
	state.Goal = goal
	state.Title = "目标：" + truncateRunes(goal, 24)
	state.GoalEditedAfterRound = state.Round // 还没跑过一轮时模型没见过旧目标，不用提示改过
	var wakeCh chan struct{}
	if state.Phase == "need_input" {
		note := "发起人改了目标，按新目标接着做。"
		state.UserMessages = append(state.UserMessages, note)
		state.PendingMessages = append(state.PendingMessages, note)
		state.Phase = "running"
		state.PendingQuestion = ""
		wakeCh = state.wakeCh
	}
	state.UpdatedAt = time.Now()
	id := state.ID
	r.subagentMu.Unlock()
	if wakeCh != nil {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	r.persistGoals()
	return fmt.Sprintf("已改目标（%s），下一轮按新目标做，之前的进度都留着。", id)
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
		return "没做完就停了"
	case "blocked":
		return "卡住了"
	case "budget_limited":
		return "预算用完"
	case "failed":
		return "出错停止"
	case "cancelled":
		return "已结束"
	}
	return firstNonEmpty(phase, "进行中")
}
