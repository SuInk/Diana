// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"time"
)

// WebUI 的目标面板：/goal 设的目标只活在运行时和 app_state 里，聊天里 /goal 能看，
// WebUI 此前一点都看不到。这里给管理端列出各会话的目标（含做完一小时内的），
// 带上每轮记录、发起人补充和结果，并能像 /goal edit、/goal clear 一样改和结束。

// GoalStatus 是 WebUI 看到的一个目标。
type GoalStatus struct {
	ID              string    `json:"id"`
	Goal            string    `json:"goal"`
	Phase           string    `json:"phase"`
	PhaseLabel      string    `json:"phase_label"`
	Finished        bool      `json:"finished"`
	Round           int       `json:"round"`
	TokenBudget     int64     `json:"token_budget,omitempty"`
	TokensUsed      int64     `json:"tokens_used,omitempty"`
	PendingQuestion string    `json:"pending_question,omitempty"`
	Notes           []string  `json:"notes,omitempty"`
	UserMessages    []string  `json:"user_messages,omitempty"`
	Result          string    `json:"result,omitempty"`
	ProfileID       string    `json:"profile_id,omitempty"`
	Platform        string    `json:"platform,omitempty"`
	ChatType        string    `json:"chat_type,omitempty"`
	GroupID         string    `json:"group_id,omitempty"`
	UserID          string    `json:"user_id,omitempty"`
	SenderName      string    `json:"sender_name,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ErrGoalNotFound 表示目标不存在、已做完或已被清理。
var ErrGoalNotFound = errors.New("目标不存在或已结束")

// GoalHistoryStore 记下每个目标的完整经过（含做完的），WebUI 记录页的「目标」一档读它。
// /goal 是斜杠指令，不进入站事件，事件明细里挂不上它的后台任务，只能单独存一份。
type GoalHistoryStore interface {
	SaveGoalHistory(ctx context.Context, goals []GoalStatus) error
	ListGoalHistory(ctx context.Context, limit int) ([]GoalStatus, error)
	DeleteGoalHistory(ctx context.Context, id string) error
}

func goalStatusFromState(state *backgroundAgentState) GoalStatus {
	event := state.Event
	return GoalStatus{
		ID:              state.ID,
		Goal:            state.Goal,
		Phase:           state.Phase,
		PhaseLabel:      goalPhaseLabel(state.Phase),
		Finished:        backgroundAgentFinished(state.Phase),
		Round:           state.Round,
		TokenBudget:     state.TokenBudget,
		TokensUsed:      state.TokensUsed,
		PendingQuestion: state.PendingQuestion,
		Notes:           append([]string(nil), state.Notes...),
		UserMessages:    append([]string(nil), state.UserMessages...),
		Result:          strings.TrimSpace(state.Result),
		ProfileID:       event.ProfileID,
		Platform:        event.Platform,
		ChatType:        event.MessageType,
		GroupID:         event.GroupID,
		UserID:          event.UserID,
		SenderName:      event.SenderName,
		StartedAt:       state.StartedAt,
		UpdatedAt:       state.UpdatedAt,
	}
}

func sortGoalStatuses(out []GoalStatus) {
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Finished != out[j].Finished {
			return !out[i].Finished
		}
		return out[i].StartedAt.After(out[j].StartedAt)
	})
}

// Goals 列出内存里的目标（做完的保留一小时），没做完的在前，各自按开始时间新的在前。
func (r *Runtime) Goals() []GoalStatus {
	r.subagentMu.Lock()
	r.pruneBackgroundAgentsLocked(time.Now())
	out := make([]GoalStatus, 0)
	for _, state := range r.backgroundAgents {
		if state.IsGoal {
			out = append(out, goalStatusFromState(state))
		}
	}
	r.subagentMu.Unlock()
	sortGoalStatuses(out)
	return out
}

// GoalHistory 读库里的目标历史，内存里有的以内存为准（更新更及时）。
func (r *Runtime) GoalHistory(ctx context.Context, limit int) ([]GoalStatus, error) {
	live := r.Goals()
	store := r.goalHistoryStore()
	if store == nil {
		return live, nil
	}
	saved, err := store.ListGoalHistory(ctx, limit)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]int, len(saved))
	for i, goal := range saved {
		byID[goal.ID] = i
	}
	for _, goal := range live {
		if i, ok := byID[goal.ID]; ok {
			saved[i] = goal
		} else {
			saved = append(saved, goal)
		}
	}
	sortGoalStatuses(saved)
	if limit > 0 && len(saved) > limit {
		saved = saved[:limit]
	}
	return saved, nil
}

func (r *Runtime) goalHistoryStore() GoalHistoryStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.messageStore.(GoalHistoryStore)
	return store
}

// saveGoalHistory 把内存里的目标整份写进历史，persistGoals 每次状态变化时顺带调用。
func (r *Runtime) saveGoalHistory(ctx context.Context) {
	store := r.goalHistoryStore()
	if store == nil {
		return
	}
	r.subagentMu.Lock()
	goals := make([]GoalStatus, 0)
	for _, state := range r.backgroundAgents {
		if state.IsGoal && state.ID != "" {
			goals = append(goals, goalStatusFromState(state))
		}
	}
	r.subagentMu.Unlock()
	if len(goals) == 0 {
		return
	}
	if err := store.SaveGoalHistory(ctx, goals); err != nil {
		log.Printf("diana goal history save failed: %v", err)
	}
}

// goalEvent 找到没做完的目标所在会话，WebUI 的改和结束都照聊天指令的路径走。
func (r *Runtime) goalEvent(id string) (MessageEvent, error) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	state, ok := r.backgroundAgents[strings.TrimSpace(id)]
	if !ok || !state.IsGoal || backgroundAgentFinished(state.Phase) {
		return MessageEvent{}, ErrGoalNotFound
	}
	return state.Event, nil
}

// ClearGoal 结束一个目标，同 /goal clear。
func (r *Runtime) ClearGoal(id string) error {
	event, err := r.goalEvent(id)
	if err != nil {
		return err
	}
	if !r.cancelSessionSubagentTask(event, id) {
		return ErrGoalNotFound
	}
	r.markBackgroundAgentCancelled(event, id)
	return nil
}

// EditGoal 改目标、保留进度，同 /goal edit。
func (r *Runtime) EditGoal(id, goal string) error {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return errors.New("目标不能为空")
	}
	event, err := r.goalEvent(id)
	if err != nil {
		return err
	}
	if current, ok := r.currentGoal(event); !ok || current.ID != id {
		return ErrGoalNotFound
	}
	r.editGoal(event, goal)
	return nil
}

// GoalPhaseLabel 是目标状态的中文说法，存储层读历史时也用它。
func GoalPhaseLabel(phase string) string { return goalPhaseLabel(phase) }

// GoalPhaseFinished 报告这个状态是不是已经结束。
func GoalPhaseFinished(phase string) bool { return backgroundAgentFinished(phase) }
