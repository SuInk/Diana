// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"errors"
	"testing"
	"time"
)

func TestGoalsListsGoalsForWebUIAndEditsThem(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "1", MessageID: "m1", ProfileID: "bot-a"}
	now := time.Now()
	runtime.subagentMu.Lock()
	if runtime.backgroundAgents == nil {
		runtime.backgroundAgents = map[string]*backgroundAgentState{}
	}
	runtime.backgroundAgents["task-done"] = &backgroundAgentState{ID: "task-done", IsGoal: true, Goal: "旧目标", Session: sessionKey(event), Event: event, Phase: "completed", Result: "做完了", StartedAt: now.Add(-time.Hour), UpdatedAt: now}
	runtime.backgroundAgents["task-live"] = &backgroundAgentState{ID: "task-live", IsGoal: true, Goal: "写报告", Session: sessionKey(event), Event: event, Phase: "need_input", Round: 2, Notes: []string{"第 1 轮", "第 2 轮"}, PendingQuestion: "要几页？", StartedAt: now.Add(-time.Minute), UpdatedAt: now, wakeCh: make(chan struct{}, 1)}
	runtime.backgroundAgents["task-plain"] = &backgroundAgentState{ID: "task-plain", Goal: "普通后台任务", Session: sessionKey(event), Event: event, Phase: "running", StartedAt: now, UpdatedAt: now}
	runtime.subagentMu.Unlock()

	goals := runtime.Goals()
	if len(goals) != 2 || goals[0].ID != "task-live" || goals[1].ID != "task-done" {
		t.Fatalf("goals = %+v, want live goal first and no plain task", goals)
	}
	if live := goals[0]; live.Finished || live.PhaseLabel != "等你回答" || len(live.Notes) != 2 || live.ProfileID != "bot-a" || live.GroupID != "20001" {
		t.Fatalf("live goal = %+v", live)
	}
	if done := goals[1]; !done.Finished || done.Result != "做完了" {
		t.Fatalf("finished goal = %+v", done)
	}

	if err := runtime.EditGoal("task-done", "新目标"); !errors.Is(err, ErrGoalNotFound) {
		t.Fatalf("editing a finished goal: %v", err)
	}
	if err := runtime.EditGoal("task-live", "  "); err == nil {
		t.Fatal("empty goal accepted")
	}
	if err := runtime.EditGoal("task-live", "写一份三页的报告"); err != nil {
		t.Fatal(err)
	}
	runtime.subagentMu.Lock()
	state := runtime.backgroundAgents["task-live"]
	goal, phase := state.Goal, state.Phase
	runtime.subagentMu.Unlock()
	if goal != "写一份三页的报告" || phase != "running" {
		t.Fatalf("edited goal = %q phase = %q, want new goal resumed", goal, phase)
	}
	if err := runtime.ClearGoal("task-missing"); !errors.Is(err, ErrGoalNotFound) {
		t.Fatalf("clearing a missing goal: %v", err)
	}
}
