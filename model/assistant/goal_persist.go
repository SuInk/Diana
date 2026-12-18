// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"time"
)

// 目标要扛过重启：照 Codex 把 goal 存进数据库（每个对话一条，重启后接着做），/goal 设的
// 目标在每次状态变化时整份写进 app_state，启动后把没做完的接着跑，带上已有的各轮记录、
// 发起人补充和 token 用量；停机前正在等回答的，接着等。普通后台任务不落库，重启就没了。

// GoalSnapshot 是落库的一个目标。
type GoalSnapshot struct {
	ID                   string       `json:"id"`
	Title                string       `json:"title"`
	Goal                 string       `json:"goal"`
	Event                MessageEvent `json:"event"`
	Round                int          `json:"round"`
	Notes                []string     `json:"notes,omitempty"`
	UserMessages         []string     `json:"user_messages,omitempty"`
	PendingQuestion      string       `json:"pending_question,omitempty"`
	Phase                string       `json:"phase"`
	TokenBudget          int64        `json:"token_budget,omitempty"`
	TokensUsed           int64        `json:"tokens_used,omitempty"`
	GoalEditedAfterRound int          `json:"goal_edited_after_round,omitempty"`
	StartedAt            int64        `json:"started_at"`
}

// GoalStateStore 保存没做完的目标，整份覆盖。
type GoalStateStore interface {
	SaveGoalStates(ctx context.Context, goals map[string]GoalSnapshot) error
	LoadGoalStates(ctx context.Context) (map[string]GoalSnapshot, error)
}

func (r *Runtime) goalStore() GoalStateStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.messageStore.(GoalStateStore)
	return store
}

// persistGoals 写一份没做完的目标。写之前才取快照，并按 goalPersistMu 排队，最后写进去
// 的总是最新状态。做完的目标不再写，下次整份覆盖时自然从库里去掉。
func (r *Runtime) persistGoals() {
	store := r.goalStore()
	if store == nil {
		return
	}
	r.goalPersistMu.Lock()
	defer r.goalPersistMu.Unlock()
	goals := map[string]GoalSnapshot{}
	r.subagentMu.Lock()
	for id, state := range r.backgroundAgents {
		if !state.IsGoal || backgroundAgentFinished(state.Phase) {
			continue
		}
		goals[id] = GoalSnapshot{
			ID:                   id,
			Title:                state.Title,
			Goal:                 state.Goal,
			Event:                state.Event,
			Round:                state.Round,
			Notes:                append([]string(nil), state.Notes...),
			UserMessages:         append([]string(nil), state.UserMessages...),
			PendingQuestion:      state.PendingQuestion,
			Phase:                state.Phase,
			TokenBudget:          state.TokenBudget,
			TokensUsed:           state.TokensUsed,
			GoalEditedAfterRound: state.GoalEditedAfterRound,
			StartedAt:            state.StartedAt.UnixNano(),
		}
	}
	r.subagentMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.SaveGoalStates(ctx, goals); err != nil {
		log.Printf("diana goal persist failed: %v", err)
	}
	r.saveGoalHistory(ctx)
}

// ResumeGoals 启动后把库里没做完的目标接着跑，在 Start 之后调用。返回接上的个数。
func (r *Runtime) ResumeGoals(ctx context.Context) (int, error) {
	return r.resumeGoals(ctx, nil, nil)
}

func (r *Runtime) resumeGoals(ctx context.Context, run backgroundRoundRunner, handoff backgroundHandoffRunner) (int, error) {
	if r == nil {
		return 0, nil
	}
	store := r.goalStore()
	if store == nil {
		return 0, nil
	}
	saved, err := store.LoadGoalStates(ctx)
	if err != nil {
		return 0, err
	}
	if run == nil {
		run = r.runBackgroundAgentRound
	}
	if handoff == nil {
		handoff = r.runBackgroundHandoff
	}
	resumed := 0
	for _, goal := range saved {
		if strings.TrimSpace(goal.Goal) == "" || backgroundAgentFinished(goal.Phase) {
			continue
		}
		startedAt := time.Unix(0, goal.StartedAt)
		if goal.StartedAt <= 0 {
			startedAt = time.Now()
		}
		phase := "queued"
		if goal.PendingQuestion != "" {
			phase = "need_input"
		}
		// 停机时正在跑的那一轮没跑完，接上后重跑这一轮，轮数不白白往前跳。
		if goal.Phase == "running" && goal.Round > 0 {
			goal.Round--
		}
		state := &backgroundAgentState{
			Kind:                 backgroundKindTask,
			Title:                goal.Title,
			Session:              sessionKey(goal.Event),
			Event:                goal.Event,
			Goal:                 goal.Goal,
			IsGoal:               true,
			TokenBudget:          goal.TokenBudget,
			TokensUsed:           goal.TokensUsed,
			GoalEditedAfterRound: goal.GoalEditedAfterRound,
			Round:                goal.Round,
			Notes:                append([]string(nil), goal.Notes...),
			UserMessages:         append([]string(nil), goal.UserMessages...),
			PendingQuestion:      goal.PendingQuestion,
			Phase:                phase,
			StartedAt:            startedAt,
			UpdatedAt:            time.Now(),
			wakeCh:               make(chan struct{}, 1),
		}
		id, err := r.launchBackgroundAgent(ctx, state, run, handoff)
		if err != nil {
			log.Printf("diana goal resume failed: old_id=%s err=%v", goal.ID, err)
			continue
		}
		log.Printf("diana goal resumed: old_id=%s id=%s round=%d", goal.ID, id, goal.Round)
		// 接上的目标换了新 ID，旧 ID 那条历史停在「进行中」，删掉免得记录页出现两条。
		if history := r.goalHistoryStore(); history != nil {
			if err := history.DeleteGoalHistory(ctx, goal.ID); err != nil {
				log.Printf("diana goal history delete failed: id=%s err=%v", goal.ID, err)
			}
		}
		resumed++
	}
	// 接上的目标换了新 ID，整份重写一遍，旧 ID 从库里去掉。
	r.persistGoals()
	return resumed, nil
}
