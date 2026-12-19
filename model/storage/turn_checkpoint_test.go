// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestTurnCheckpointRoundTripAndPrune(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "turn-checkpoints.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, ok, err := store.LoadTurnCheckpoint(ctx, "evt-1"); err != nil || ok {
		t.Fatalf("empty load ok=%v err=%v", ok, err)
	}
	if err := store.SaveTurnCheckpoint(ctx, "evt-1", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTurnCheckpoint(ctx, "evt-1", []byte(`{"v":1,"steps":[]}`)); err != nil {
		t.Fatal(err)
	}
	payload, ok, err := store.LoadTurnCheckpoint(ctx, "evt-1")
	if err != nil || !ok || string(payload) != `{"v":1,"steps":[]}` {
		t.Fatalf("load = %q ok=%v err=%v", payload, ok, err)
	}
	// 过了保留期的旧检查点在下一次写入时删掉。
	if _, err := store.db.Exec(`UPDATE inbound_turn_checkpoints SET updated_at = ? WHERE inbound_event_id = ?`, time.Now().Add(-turnCheckpointRetention-time.Hour).UnixNano(), "evt-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTurnCheckpoint(ctx, "evt-2", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.LoadTurnCheckpoint(ctx, "evt-1"); ok {
		t.Fatal("expired checkpoint was not pruned")
	}
	if err := store.DeleteTurnCheckpoint(ctx, "evt-2"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.LoadTurnCheckpoint(ctx, "evt-2"); ok {
		t.Fatal("checkpoint not deleted")
	}
}
