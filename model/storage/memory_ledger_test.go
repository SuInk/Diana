// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func TestMigrateMemoryJobsDreamKindFromLegacySchema(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-jobs.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
CREATE TABLE memory_jobs (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('event', 'summary')),
  session TEXT NOT NULL,
  payload TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'done')),
  attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  available_at INTEGER NOT NULL,
  lease_owner TEXT,
  lease_until INTEGER,
  last_error TEXT,
  consecutive_timeouts INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  completed_at INTEGER
);
INSERT INTO memory_jobs (id, kind, session, payload, status, attempts, available_at, created_at, updated_at)
VALUES ('legacy-1', 'event', 'group:123', '{"kind":"event","session":"group:123"}', 'pending', 0, 1, 1, 1);
`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatal(err)
	}

	store, err := NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	if _, inserted, err := store.EnqueueMemoryJob(ctx, assistant.MemoryJobPayload{
		Kind:      assistant.MemoryJobDream,
		ProfileID: "bot-a",
		Session:   "group:123",
		Nonce:     "2026-12-01",
	}); err != nil || !inserted {
		t.Fatalf("enqueue dream after migration: inserted=%v err=%v", inserted, err)
	}
	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 10)
	if err != nil || len(jobs) != 1 || jobs[0].ID != "legacy-1" {
		t.Fatalf("legacy job lost after migration: jobs=%#v err=%v", jobs, err)
	}
	dreamJobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 10)
	if err != nil || len(dreamJobs) != 1 || dreamJobs[0].Payload.Kind != assistant.MemoryJobDream {
		t.Fatalf("dream job not claimed solo: jobs=%#v err=%v", dreamJobs, err)
	}
}

func TestLegacyWindowLedgerDisplayNote(t *testing.T) {
	for raw, want := range map[string]string{
		"合批 12 条消息：记忆 1 条、画像 1 项、好感 2 人变动": "合批 12 条消息：记忆 1 条、画像 1 项",
		"合批 7 条消息：好感 1 人变动":                "合批 7 条消息",
		"审阅 3 条消息，无新增记忆或关系变动":              "审阅 3 条消息，无新增记忆",
		"合批 3 条消息：心情 +1":                   "合批 3 条消息：心情 +1",
	} {
		if got := windowLedgerDisplayNote(raw); got != want {
			t.Errorf("windowLedgerDisplayNote(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestMemoryLedgerRecordListSummarizeAndPrune(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	base := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	winRec, err := store.RecordMemoryLedger(ctx, assistant.MemoryLedgerRecord{
		BotProfileID:  "bot-a",
		Session:       "bot-a:group:1001",
		GroupID:       "1001",
		Stage:         assistant.MemoryLedgerStageWindow,
		Status:        assistant.MemoryLedgerStatusApplied,
		TriggerReason: "会话静默合批",
		MessageCount:  12,
		WindowStart:   base.Add(-10 * time.Minute),
		WindowEnd:     base,
		Participants: []assistant.MemoryLedgerParticipant{
			{UserID: "u1", SenderName: "Alice"},
			{UserID: "u2", SenderName: "Bob"},
		},
		MemoryChanges: []assistant.MemoryLedgerMemoryChange{
			{Action: "added", Key: "preference.drink.coffee", Kind: "preference", SubjectUserID: "u1", SubjectName: "Alice", Content: "Alice每天喝美式"},
		},
		PortraitChanges: []assistant.MemoryLedgerPortraitChange{
			{UserID: "u1", SenderName: "Alice", Field: "habit", Label: "生活习惯", Value: "每天喝冰美式", Source: "stated"},
		},
		MoodDelta:         2,
		Model:             "gemini-2.5-flash",
		InputTokens:       1800,
		CachedInputTokens: 1200,
		OutputTokens:      240,
		DurationMS:        850,
		SummaryNote:       "合并 12 条对话：新增 1 条记忆、1 项画像",
		CreatedAt:         base,
	})
	if err != nil || winRec.ID <= 0 {
		t.Fatalf("record window ledger: rec=%#v err=%v", winRec, err)
	}

	dreamRec, err := store.RecordMemoryLedger(ctx, assistant.MemoryLedgerRecord{
		BotProfileID:  "bot-a",
		Session:       "bot-a:group:1001",
		GroupID:       "1001",
		Stage:         assistant.MemoryLedgerStageDream,
		Manual:        true,
		Status:        assistant.MemoryLedgerStatusApplied,
		TriggerReason: "控制台手动触发",
		MessageCount:  48,
		WindowEnd:     base.Add(90 * time.Minute),
		Participants:  []assistant.MemoryLedgerParticipant{{UserID: "u1", SenderName: "Alice"}},
		MemoryChanges: []assistant.MemoryLedgerMemoryChange{
			{Action: "merged", Key: "preference.drink.coffee", Kind: "preference", SubjectUserID: "u1", SubjectName: "Alice", Content: "Alice只喝无糖冰美式", Reason: "合并重复饮品偏好"},
			{Action: "public_wiki", Key: "wiki.server.miku", Kind: "fact", Entity: "miku", Topic: "部署节点", Content: "生产节点代号为 miku"},
		},
		StyleUpdated:      true,
		StylePreview:      "短句吐槽为主，常聊部署和模型缓存",
		Model:             "claude-sonnet-4-6",
		InputTokens:       6200,
		CachedInputTokens: 4000,
		OutputTokens:      680,
		DurationMS:        2400,
		SummaryNote:       "做梦深整：合并 1 条记忆、提纯 1 条群词条并刷新群风格",
		CreatedAt:         base.Add(2 * time.Hour),
	})
	if err != nil || dreamRec.ID <= winRec.ID {
		t.Fatalf("record dream ledger: rec=%#v err=%v", dreamRec, err)
	}

	latestDream, ok, err := store.LatestDream(ctx, "bot-a", "bot-a:group:1001")
	if err != nil || !ok || !latestDream.At.Equal(base.Add(2*time.Hour)) || !latestDream.WindowEnd.Equal(base.Add(90*time.Minute)) {
		t.Fatalf("LatestDream = (%v, %v, %v)", latestDream, ok, err)
	}

	summary, err := store.SummarizeMemoryLedger(ctx, assistant.MemoryLedgerFilter{BotProfileID: "bot-a"})
	if err != nil {
		t.Fatal(err)
	}
	if summary.TotalRuns != 2 || summary.WindowRuns != 1 || summary.DreamRuns != 1 || summary.MemoryChanges != 3 || summary.StyleUpdates != 1 || summary.InputTokens != 8000 || summary.TotalTokens != 8920 {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	filtered, err := store.ListMemoryLedger(ctx, assistant.MemoryLedgerFilter{
		BotProfileID:   "bot-a",
		Stage:          assistant.MemoryLedgerStageDream,
		HasStyleUpdate: true,
		Query:          "miku",
	})
	if err != nil || len(filtered) != 1 || filtered[0].ID != dreamRec.ID {
		t.Fatalf("filtered list = %#v, err = %v", filtered, err)
	}

	pruned, err := store.PruneMemoryLedger(ctx, base.Add(time.Hour))
	if err != nil || pruned != 1 {
		t.Fatalf("pruned = %d, err = %v", pruned, err)
	}
	remaining, err := store.ListMemoryLedger(ctx, assistant.MemoryLedgerFilter{BotProfileID: "bot-a"})
	if err != nil || len(remaining) != 1 || remaining[0].ID != dreamRec.ID {
		t.Fatalf("remaining = %#v, err = %v", remaining, err)
	}
}

func TestPruneStructuredMemoriesAndCompactInboundPayloads(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "prune.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	oldUnix := now.AddDate(0, 0, -45).Unix()
	pastExpiry := now.Add(-2 * time.Hour).Unix()

	if _, err := store.db.ExecContext(ctx, `
INSERT INTO memory_items (
  id, scope_key, subject_user_id, memory_key, kind, topic, content,
  source_type, source_session, source_event_time, confidence, importance,
  visibility, expires_at, last_verified_at, version, supersedes_id, status, created_at, updated_at
) VALUES
  ('m-expired', 'bot:group:1', 'u1', 'k-exp', 'episode', 't', '过期片段', 'explicit', 'bot:group:1', ?, 0.8, 0.5, 'session', ?, ?, 1, NULL, 'active', ?, ?),
  ('m-v1', 'bot:group:1', 'u1', 'k-fact', 'fact', 't', '旧版本', 'explicit', 'bot:group:1', ?, 0.8, 0.8, 'user', NULL, ?, 1, NULL, 'superseded', ?, ?),
  ('m-v2', 'bot:group:1', 'u1', 'k-fact', 'fact', 't', '新版本', 'explicit', 'bot:group:1', ?, 0.9, 0.8, 'user', NULL, ?, 2, 'm-v1', 'active', ?, ?)
`, oldUnix, pastExpiry, oldUnix, oldUnix, oldUnix,
		oldUnix, oldUnix, oldUnix, oldUnix,
		now.Unix(), now.Unix(), now.Unix(), now.Unix()); err != nil {
		t.Fatalf("seed memory_items: %v", err)
	}

	expired, deleted, err := store.PruneStructuredMemories(ctx, now, now.AddDate(0, 0, -30))
	if err != nil {
		t.Fatalf("PruneStructuredMemories: %v", err)
	}
	if expired != 1 || deleted != 1 {
		t.Fatalf("expired=%d deleted=%d, want 1 and 1", expired, deleted)
	}
	var v2Supersedes any
	if err := store.db.QueryRowContext(ctx, `SELECT supersedes_id FROM memory_items WHERE id = 'm-v2'`).Scan(&v2Supersedes); err != nil || v2Supersedes != nil {
		t.Fatalf("m-v2 supersedes_id = %v, err = %v; want nil", v2Supersedes, err)
	}

	bigPayload := `{"group_name":"测试群","sender_name":"Alice","profile_id":"bot","raw_message":"` + strings.Repeat("长消息", 120) + `"}`
	oldNano := now.AddDate(0, 0, -40).UnixNano()
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, event_time, text, payload, created_at)
VALUES ('ev-1', 'bot:group:1', 'group', '1', 'u1', 'm1', ?, '长消息', ?, ?)`,
		oldUnix, bigPayload, oldNano); err != nil {
		t.Fatalf("seed message_events: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (id, session, kind, group_id, user_id, message_id, event_time, payload, status, attempts, available_at, created_at, updated_at, completed_at)
VALUES ('ev-1', 'bot:group:1', 'group', '1', 'u1', 'm1', ?, ?, 'done', 1, ?, ?, ?, ?)`,
		oldUnix, bigPayload, oldNano, oldNano, oldNano, oldNano); err != nil {
		t.Fatalf("seed inbound_events: %v", err)
	}

	compacted, err := store.CompactOldInboundEventPayloads(ctx, now.AddDate(0, 0, -30))
	if err != nil || compacted != 1 {
		t.Fatalf("compacted=%d err=%v, want 1", compacted, err)
	}
	var slim string
	if err := store.db.QueryRowContext(ctx, `SELECT payload FROM inbound_events WHERE id = 'ev-1'`).Scan(&slim); err != nil {
		t.Fatalf("read compacted payload: %v", err)
	}
	if len(slim) >= 256 || groupNameFromEventPayload(slim) != "测试群" {
		t.Fatalf("slim payload = %q", slim)
	}
	prunedInbound, err := store.PruneCompletedInboundEvents(ctx, now.AddDate(0, 0, -35))
	if err != nil || prunedInbound != 1 {
		t.Fatalf("prunedInbound=%d err=%v, want 1", prunedInbound, err)
	}
}

// 启动补积压按会话取最近一次没失败的做梦：更早的和失败的都不算。
func TestListDreamCursorsTakesLatestNonFailedDreamPerSession(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	base := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	record := func(session, status, stage string, created, windowEnd time.Time) {
		t.Helper()
		if _, err := store.RecordMemoryLedger(ctx, assistant.MemoryLedgerRecord{
			BotProfileID: "bot-a", Session: session, Stage: stage, Status: status,
			WindowEnd: windowEnd, CreatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("bot-a:group:1001", assistant.MemoryLedgerStatusApplied, assistant.MemoryLedgerStageDream, base, base.Add(-time.Hour))
	record("bot-a:group:1001", assistant.MemoryLedgerStatusApplied, assistant.MemoryLedgerStageDream, base.Add(2*time.Hour), base.Add(90*time.Minute))
	record("bot-a:group:1001", assistant.MemoryLedgerStatusFailed, assistant.MemoryLedgerStageDream, base.Add(5*time.Hour), base.Add(4*time.Hour))
	record("bot-a:group:1001", assistant.MemoryLedgerStatusApplied, assistant.MemoryLedgerStageWindow, base.Add(6*time.Hour), base.Add(6*time.Hour))
	record("bot-a:group:1002", assistant.MemoryLedgerStatusApplied, assistant.MemoryLedgerStageDream, base.Add(time.Hour), base.Add(30*time.Minute))

	cursors, err := store.ListDreamCursors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]assistant.SessionDreamCursor{}
	for _, cursor := range cursors {
		got[cursor.Session] = cursor
	}
	if len(got) != 2 {
		t.Fatalf("cursors = %#v", cursors)
	}
	if c := got["bot-a:group:1001"]; c.ProfileID != "bot-a" || !c.At.Equal(base.Add(2*time.Hour)) || !c.WindowEnd.Equal(base.Add(90*time.Minute)) {
		t.Fatalf("group 1001 cursor = %#v", c)
	}
	if c := got["bot-a:group:1002"]; !c.At.Equal(base.Add(time.Hour)) || !c.WindowEnd.Equal(base.Add(30*time.Minute)) {
		t.Fatalf("group 1002 cursor = %#v", c)
	}
}
