// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 目标重开库后还在，接着做的进度（轮数、记录、token）一样不少。
func TestGoalStatesRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if empty, err := store.LoadGoalStates(ctx); err != nil || len(empty) != 0 {
		t.Fatalf("fresh store goals = %v, %v", empty, err)
	}
	want := assistant.GoalSnapshot{
		ID: "task-1", Title: "目标：整理周报", Goal: "整理周报",
		Event: assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "100200", UserID: "10001", MessageID: "m-1"},
		Round: 3, Notes: []string{"列好待办", "整理了一半"}, PendingQuestion: "只要本月的吗？",
		Phase: "need_input", TokenBudget: 200000, TokensUsed: 1234, GoalEditedAfterRound: 2, StartedAt: 1700000000123456789,
	}
	if err := store.SaveGoalStates(ctx, map[string]assistant.GoalSnapshot{want.ID: want}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	reopened, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	got, err := reopened.LoadGoalStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved := got[want.ID]
	if len(got) != 1 || saved.Goal != want.Goal || saved.Round != 3 || len(saved.Notes) != 2 || saved.TokensUsed != 1234 ||
		saved.Event.GroupID != "100200" || saved.PendingQuestion != want.PendingQuestion || saved.StartedAt != want.StartedAt || saved.GoalEditedAfterRound != 2 {
		t.Fatalf("goals = %+v", got)
	}
}
