// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"time"
)

// 后台任务要扛过重启：照 Codex 把 goal 存进数据库，/goal 目标、普通后台 task 和后台
// 脚本 job 在每次状态变化时整份写进 app_state，启动后把没做完的接着跑：task 带上已有的
// 各轮记录、发起人补充和 token 用量，停机前正在等回答的接着等；job 没有中途存档，
// 脚本整段重跑。接着跑的任务沿用原任务号和触发消息，事件页上还是原来那一行。

// 落库的任务种类。旧版本只存 /goal 目标，没有 kind 字段，读回来按 goal 算。
const (
	persistedKindGoal = "goal"
	persistedKindTask = "task"
	persistedKindJob  = "job"
)

// GoalSnapshot 是落库的一个后台任务（历史原因沿用 goal 的名字）。
type GoalSnapshot struct {
	ID                   string       `json:"id"`
	Kind                 string       `json:"kind,omitempty"`
	EventID              string       `json:"event_id,omitempty"`
	MaxRounds            int          `json:"max_rounds,omitempty"`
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

// GoalStateStore 保存没做完的后台任务，整份覆盖。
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

// persistGoals 写一份没做完的后台任务。写之前才取快照，并按 goalPersistMu 排队，最后
// 写进去的总是最新状态。做完的不再写，下次整份覆盖时自然从库里去掉。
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
		if backgroundAgentFinished(state.Phase) {
			continue
		}
		kind := persistedKindTask
		if state.effectiveKind() == backgroundKindJob {
			kind = persistedKindJob
		} else if state.IsGoal {
			kind = persistedKindGoal
		}
		goals[id] = GoalSnapshot{
			ID:                   id,
			Kind:                 kind,
			EventID:              state.EventID,
			MaxRounds:            state.MaxRounds,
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

// ResumeGoals 启动后把库里没做完的后台任务接着跑，在 Start 之后调用。返回接上的个数。
func (r *Runtime) ResumeGoals(ctx context.Context) (int, error) {
	return r.resumeBackgroundTasks(ctx, nil, nil, nil)
}

func (r *Runtime) resumeGoals(ctx context.Context, run backgroundRoundRunner, handoff backgroundHandoffRunner) (int, error) {
	return r.resumeBackgroundTasks(ctx, run, nil, handoff)
}

// backgroundTaskLive 说明这个任务号在本进程里还有人在跑（没挂起、没结束），不能再起一份。
func (r *Runtime) backgroundTaskLive(id string) bool {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	state, ok := r.backgroundAgents[id]
	return ok && !state.suspended && !backgroundAgentFinished(state.Phase)
}

func (r *Runtime) resumeBackgroundTasks(ctx context.Context, run backgroundRoundRunner, runJob backgroundJobRunner, handoff backgroundHandoffRunner) (int, error) {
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
		if strings.TrimSpace(goal.Goal) == "" || backgroundAgentFinished(goal.Phase) || r.backgroundTaskLive(goal.ID) {
			continue
		}
		startedAt := time.Unix(0, goal.StartedAt)
		if goal.StartedAt <= 0 {
			startedAt = time.Now()
		}
		if goal.Kind == persistedKindJob {
			state := &backgroundAgentState{
				ID:        goal.ID,
				EventID:   goal.EventID,
				Kind:      backgroundKindJob,
				Title:     goal.Title,
				Session:   sessionKey(goal.Event),
				Event:     goal.Event,
				Goal:      goal.Goal,
				Phase:     "queued",
				StartedAt: startedAt,
				UpdatedAt: time.Now(),
			}
			id, err := r.launchBackgroundJob(ctx, state, runJob, handoff)
			if err != nil {
				log.Printf("diana background job resume failed: id=%s err=%v", goal.ID, err)
				continue
			}
			log.Printf("diana background job resumed: id=%s", id)
			resumed++
			continue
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
			ID:                   goal.ID,
			EventID:              goal.EventID,
			Kind:                 backgroundKindTask,
			Title:                goal.Title,
			Session:              sessionKey(goal.Event),
			Event:                goal.Event,
			Goal:                 goal.Goal,
			IsGoal:               goal.Kind == "" || goal.Kind == persistedKindGoal,
			MaxRounds:            goal.MaxRounds,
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
			log.Printf("diana background task resume failed: id=%s err=%v", goal.ID, err)
			continue
		}
		log.Printf("diana background task resumed: id=%s round=%d", id, goal.Round)
		resumed++
	}
	r.persistGoals()
	return resumed, nil
}

// waitBackgroundTasksSuspended 在 Stop 之后等在跑的后台任务退出（挂起或结束），最多等
// timeout。超时也不拦着：没退完的那几个下次启动再接。
func (r *Runtime) waitBackgroundTasksSuspended(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		pending := false
		r.subagentMu.Lock()
		for _, state := range r.backgroundAgents {
			if !state.suspended && !backgroundAgentFinished(state.Phase) {
				pending = true
				break
			}
		}
		r.subagentMu.Unlock()
		if !pending || time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ActiveSubagentTaskIDs 列出本进程里还登记着的后台任务号。启动时收尾上次运行遗留的
// 未完成任务要跳过它们：接着跑的任务沿用原任务号，那一行还活着。
func (r *Runtime) ActiveSubagentTaskIDs() []string {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	ids := make([]string, 0, len(r.subagentTasks))
	for _, active := range r.subagentTasks {
		ids = append(ids, active.status.ID)
	}
	return ids
}
