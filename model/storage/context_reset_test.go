package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func TestContextResetPersistsWithoutDeletingArchive(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "context.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	session := "bot:group:one"
	event := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "one", UserID: "owner", MessageID: "old", Time: now.Unix(), RawMessage: "旧话题"}
	appendEvent := func(session string, event assistant.MessageEvent) {
		t.Helper()
		if err := store.AppendMessageEvent(ctx, session, event); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent(session, event)
	appendEvent("bot:group:two", event)
	appendEvent("other-bot:group:one", event)
	if err := store.ResetContextHistory(ctx, session, now); err != nil {
		t.Fatal(err)
	}
	// Replaying an old ID must not move it into the new generation, even in the same second.
	appendEvent(session, event)
	next := event
	next.MessageID = "new"
	next.RawMessage = "新话题"
	appendEvent(session, next)
	delayed := event
	delayed.MessageID = "backfill"
	delayed.Time = now.Add(-time.Hour).Unix()
	appendEvent(session, delayed)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.ListContextMessageEvents(ctx, session, 20)
	if err != nil || len(got) != 1 || got[0].MessageID != "new" {
		t.Fatalf("context=%v err=%v", got, err)
	}
	archive, err := store.ListRecentMessageEvents(ctx, session, 20)
	if err != nil || len(archive) != 3 {
		t.Fatalf("archive=%v err=%v", archive, err)
	}
	for _, other := range []string{"bot:group:two", "other-bot:group:one"} {
		got, err = store.ListContextMessageEvents(ctx, other, 20)
		if err != nil || len(got) != 1 {
			t.Fatalf("other=%s events=%v err=%v", other, got, err)
		}
	}
	if err := store.ResetContextHistory(ctx, session, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err = store.ListContextMessageEvents(ctx, session, 20)
	if err != nil || len(got) != 0 {
		t.Fatalf("second reset=%v err=%v", got, err)
	}
}

func TestContextResetClearsTemporaryStateOnly(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "context.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	request := threadWriteRequest("旧任务", now, "m1")
	if _, err := store.ApplyMemoryCandidates(ctx, request); err != nil {
		t.Fatal(err)
	}
	request.Candidates[0].Kind = assistant.MemoryKindFact
	request.Candidates[0].Key = "fact.keep"
	request.Candidates[0].Content = "长期事实"
	if _, err := store.ApplyMemoryCandidates(ctx, request); err != nil {
		t.Fatal(err)
	}
	state, err := store.PutThreadState(ctx, assistant.ThreadStatePutRequest{ProfileID: "bot", Session: request.Session, UserID: "owner", Scope: assistant.ThreadStateScopeUser, TaskKind: "game", State: []byte(`{"answer":"a"}`), Now: now, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ResetContextHistory(ctx, request.Session, now); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := store.db.QueryRow(`SELECT status FROM thread_states WHERE id=?`, state.ID).Scan(&status); err != nil || status != "cancelled" {
		t.Fatalf("status=%s err=%v", status, err)
	}
	items, err := store.ListStructuredMemories(ctx, assistant.StructuredMemoryQuery{Session: request.Session, Now: now, MaxCandidates: 20, CurrentSessionOnly: true})
	if err != nil || len(items) != 1 || items[0].Kind != assistant.MemoryKindFact {
		t.Fatalf("memories=%v err=%v", items, err)
	}
}

func TestContextHistoryMigratesExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	event := assistant.MessageEvent{Kind: assistant.EventKindPrivate, UserID: "owner", MessageID: "legacy", Time: time.Now().Unix(), RawMessage: "旧版历史"}
	if err := store.AppendMessageEvent(ctx, "private:owner", event); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`ALTER TABLE message_events DROP COLUMN context_generation`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`DROP TABLE session_contexts`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	got, err := store.ListContextMessageEvents(ctx, "private:owner", 20)
	if err != nil || len(got) != 1 || got[0].MessageID != "legacy" {
		t.Fatalf("migrated context=%v err=%v", got, err)
	}
	if err := store.ResetContextHistory(ctx, "private:owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err = store.ListContextMessageEvents(ctx, "private:owner", 20)
	if err != nil || len(got) != 0 {
		t.Fatalf("reset migrated context=%v err=%v", got, err)
	}
}

func TestContextResetCancelsPendingInboundEventsForTargetSessionOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reset-inbound.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now()
	sessionA := "tg:group:-1001"
	sessionB := "tg:group:-1002"
	queuedA := assistant.MessageEvent{
		Kind:      assistant.EventKindGroup,
		GroupID:   "-1001",
		UserID:    "u1",
		MessageID: "q-a-1",
		Time:      now.Unix(),
		Segments:  []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "旧排队消息"}}},
	}
	queuedB := queuedA
	queuedB.GroupID = "-1002"
	queuedB.MessageID = "q-b-1"

	if _, inserted, err := store.EnqueueInboundEvent(ctx, sessionA, queuedA); err != nil || !inserted {
		t.Fatalf("enqueue A: inserted=%v err=%v", inserted, err)
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, sessionB, queuedB); err != nil || !inserted {
		t.Fatalf("enqueue B: inserted=%v err=%v", inserted, err)
	}

	if err := store.ResetContextHistory(ctx, sessionA, now); err != nil {
		t.Fatalf("reset A: %v", err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "worker", time.Now().Add(time.Minute))
	if err != nil || !ok || item.Session != sessionB {
		t.Fatalf("expected only sessionB to remain claimable, claimed=%+v ok=%v err=%v", item, ok, err)
	}
	if next, more, err := store.ClaimNextInboundEvent(ctx, "worker-2", time.Now().Add(time.Minute)); err != nil || more {
		t.Fatalf("expected sessionA pending item to be cleared, claimed=%+v ok=%v err=%v", next, more, err)
	}
}

// 清空过上下文的会话里，入站队列落库的群友发言也要进当前代：以前这条路径不写
// context_generation，清空之后的群友发言全被上下文历史滤掉，只剩机器人自己的回复。
func TestInboundMessagesAfterResetStayInContext(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "inbound-reset.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	session := "bot:group:one"
	if err := store.ResetContextHistory(ctx, session, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	inbound := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "one", UserID: "u1", MessageID: "after", Time: now.Unix(), RawMessage: "清空之后的发言"}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, session, inbound); err != nil || !inserted {
		t.Fatalf("enqueue: inserted=%v err=%v", inserted, err)
	}
	stale := inbound
	stale.MessageID = "before"
	stale.Time = now.Add(-time.Hour).Unix()
	if _, inserted, err := store.EnqueueInboundEvent(ctx, session, stale); err != nil || !inserted {
		t.Fatalf("enqueue stale: inserted=%v err=%v", inserted, err)
	}
	got, err := store.ListContextMessageEvents(ctx, session, 20)
	if err != nil || len(got) != 1 || got[0].MessageID != "after" {
		t.Fatalf("context=%v err=%v", got, err)
	}
}

// 生产上手工写进去的文本 reset_at 让之后的每条消息都被记成 -1；入站队列又曾把
// 群友发言记成 0。启动迁移把 reset_at 转回 Unix 秒，并把清空之后的消息改回当前代。
func TestContextGenerationRepairMigratesMisfiledMessages(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "repair.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	reset := time.Date(2026, 12, 5, 4, 53, 31, 0, time.UTC)
	session := "bot:group:one"
	if _, err := store.db.Exec(`INSERT INTO session_contexts(session, generation, reset_at) VALUES (?, 3, ?)`, session, "2026-12-05T04:53:31Z"); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id  string
		at  time.Time
		gen int
	}{
		{"before", reset.Add(-time.Hour), 2},
		{"bot-after", reset.Add(time.Hour), -1},
		{"user-after", reset.Add(2 * time.Hour), 0},
	} {
		event := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "one", UserID: "u1", MessageID: item.id, Time: item.at.Unix(), RawMessage: item.id}
		if err := store.AppendMessageEvent(ctx, session, event); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(`UPDATE message_events SET context_generation = ? WHERE session = ? AND message_id = ?`, item.gen, session, item.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var resetAt any
	if err := store.db.QueryRow(`SELECT reset_at FROM session_contexts WHERE session = ?`, session).Scan(&resetAt); err != nil {
		t.Fatal(err)
	}
	if got, ok := resetAt.(int64); !ok || got != reset.Unix() {
		t.Fatalf("reset_at=%#v, want %d", resetAt, reset.Unix())
	}
	got, err := store.ListContextMessageEvents(ctx, session, 20)
	if err != nil || len(got) != 2 || got[0].MessageID != "bot-after" || got[1].MessageID != "user-after" {
		t.Fatalf("context=%v err=%v", got, err)
	}
	later := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "one", UserID: "u2", MessageID: "later", Time: reset.Add(3 * time.Hour).Unix(), RawMessage: "later"}
	if err := store.AppendMessageEvent(ctx, session, later); err != nil {
		t.Fatal(err)
	}
	if got, err = store.ListContextMessageEvents(ctx, session, 20); err != nil || len(got) != 3 {
		t.Fatalf("after repair append context=%v err=%v", got, err)
	}
}

func TestContextResetAtReturnsLatestReset(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "context.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if at, err := store.ContextResetAt(ctx, "group:100200"); err != nil || !at.IsZero() {
		t.Fatalf("never reset: %v, %v", at, err)
	}
	first := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	second := first.Add(3 * time.Hour)
	for _, at := range []time.Time{first, second} {
		if err := store.ResetContextHistory(ctx, "group:100200", at); err != nil {
			t.Fatal(err)
		}
	}
	if at, err := store.ContextResetAt(ctx, "group:100200"); err != nil || !at.Equal(second) {
		t.Fatalf("latest reset = %v, %v; want %v", at, err, second)
	}
}
