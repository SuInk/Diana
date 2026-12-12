// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"testing"
	"time"
)

func TestLegacyEvaluationLogRetention(t *testing.T) {
	store, err := NewSQLiteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	cutoff := time.Unix(100, 0)
	if count, err := store.PruneRelationshipEvaluations(ctx, cutoff); err != nil || count != 0 {
		t.Fatalf("empty store: count=%d err=%v", count, err)
	}
	for _, name := range []string{"relationship_evaluations", "user_favorability_changes"} {
		if exists, err := store.hasTable(name); exists || err != nil {
			t.Fatalf("fresh store: %s exists=%v err=%v", name, exists, err)
		}
	}
	if _, err = store.db.Exec("CREATE TABLE relationship_evaluations (id INTEGER PRIMARY KEY, created_at INTEGER); INSERT INTO relationship_evaluations VALUES (1,1),(2,100000000000)"); err != nil {
		t.Fatal(err)
	}
	if count, err := store.PruneRelationshipEvaluations(ctx, cutoff); err != nil || count != 1 {
		t.Fatalf("legacy store: count=%d err=%v", count, err)
	}
}
