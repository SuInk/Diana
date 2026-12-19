// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func TestGoalHistoryRoundTripsAndUpdates(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "goals.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	start := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	older := assistant.GoalStatus{ID: "task-a", Goal: "旧目标", Phase: "completed", Round: 2, Result: "做完了", GroupID: "10020", StartedAt: start.Add(-time.Hour), UpdatedAt: start}
	live := assistant.GoalStatus{ID: "task-b", Goal: "写报告", Phase: "running", Round: 1, Notes: []string{"第 1 轮"}, TokensUsed: 1200, StartedAt: start, UpdatedAt: start}
	if err := store.SaveGoalHistory(ctx, []assistant.GoalStatus{older, live}); err != nil {
		t.Fatal(err)
	}
	live.Phase, live.Round, live.Notes, live.Result = "completed", 2, []string{"第 1 轮", "第 2 轮"}, "报告已发"
	live.UpdatedAt = start.Add(time.Minute)
	if err := store.SaveGoalHistory(ctx, []assistant.GoalStatus{live}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListGoalHistory(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "task-b" || got[1].ID != "task-a" {
		t.Fatalf("history = %+v, want newest first", got)
	}
	if b := got[0]; !b.Finished || b.PhaseLabel != "已完成" || len(b.Notes) != 2 || b.Result != "报告已发" || !b.StartedAt.Equal(start) {
		t.Fatalf("updated goal = %+v", b)
	}
	if err := store.DeleteGoalHistory(ctx, "task-a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListGoalHistory(ctx, 10); len(got) != 1 {
		t.Fatalf("after delete = %d goals", len(got))
	}
}
