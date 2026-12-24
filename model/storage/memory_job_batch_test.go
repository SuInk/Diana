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

func batchJob(session, userID, messageID string, at int64) assistant.MemoryJobPayload {
	return assistant.MemoryJobPayload{Kind: assistant.MemoryJobEvent, Session: session, Event: assistant.MessageEvent{
		Kind:      assistant.EventKindGroup,
		GroupID:   "123",
		UserID:    userID,
		MessageID: messageID,
		Time:      at,
		Segments:  []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": messageID}}},
	}}
}

// 短窗攒批把同一会话、同一机器人的多人对话合进同一次调用；别的群或别的机器人的消息仍严格隔离。
func TestClaimMemoryJobBatchGroupsBySessionAndProfileAcrossSpeakers(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.SetMemoryEventJobDelay(0)

	otherBot := batchJob("group:123", "charlie", "m-other-bot", 250)
	otherBot.ProfileID = "bot-b"
	otherBot.Event.ProfileID = "bot-b"
	for _, payload := range []assistant.MemoryJobPayload{
		batchJob("group:123", "alice", "m1", 100),
		batchJob("group:123", "bob", "m2", 200),
		otherBot,
		batchJob("group:123", "alice", "m3", 300),
		batchJob("group:456", "alice", "m4", 400),
	} {
		if _, _, err := store.EnqueueMemoryJob(ctx, payload); err != nil {
			t.Fatal(err)
		}
	}

	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("claimed = %d, want 3 (group:123 同机器人的 m1, m2, m3)", len(jobs))
	}
	if jobs[0].Payload.Event.MessageID != "m1" || jobs[1].Payload.Event.MessageID != "m2" || jobs[2].Payload.Event.MessageID != "m3" {
		t.Fatalf("unexpected order or items: %#v", jobs)
	}
	for _, job := range jobs {
		if job.Payload.Session != "group:123" || job.Payload.Event.ProfileID != "" {
			t.Fatalf("批次混进了其他会话或机器人：%#v", job.Payload)
		}
		if job.Attempts != 1 {
			t.Fatalf("attempts = %d", job.Attempts)
		}
	}

	// 不同机器人的同群任务和另一群的任务各自独立领走。
	next, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 || next[0].Payload.Event.MessageID != "m-other-bot" {
		t.Fatalf("second batch = %#v", next)
	}
}

// 摘要任务形状不同，永远单独处理。
func TestClaimMemoryJobBatchKeepsSummaryAlone(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.SetMemoryEventJobDelay(0)

	if _, _, err := store.EnqueueMemoryJob(ctx, assistant.MemoryJobPayload{
		Kind:    assistant.MemoryJobSummary,
		Session: "group:123",
		Events:  []assistant.MessageEvent{{MessageID: "s1", Time: 10}, {MessageID: "s2", Time: 20}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:123", "alice", "m1", 100)); err != nil {
		t.Fatal(err)
	}
	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Payload.Kind != assistant.MemoryJobSummary {
		t.Fatalf("jobs = %#v", jobs)
	}
}

// 默认要有攒批窗口：入队之后不能立刻被领走。
func TestEventMemoryJobsWaitForBatchWindow(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	if _, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:123", "alice", "m1", 100)); err != nil {
		t.Fatal(err)
	}
	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("攒批窗口内不该被领走：%#v", jobs)
	}
	store.SetMemoryEventJobDelay(0)
	if _, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:123", "alice", "m2", 200)); err != nil {
		t.Fatal(err)
	}
	jobs, err = store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Payload.Event.MessageID != "m2" {
		t.Fatalf("jobs = %#v", jobs)
	}
}

// 第一条到期时，窗口内已入队、自己还没到期的同会话同机器人消息一起领走；
// 别的群还没到期的消息不被提前领走。
func TestClaimMemoryJobBatchPullsInNotYetDueSameSession(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.SetMemoryEventJobDelay(time.Hour)

	firstID, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:123", "alice", "m1", 100))
	if err != nil {
		t.Fatal(err)
	}
	// Make only the first job due without depending on CI finishing within a short timer window.
	if _, err := store.db.ExecContext(ctx, `UPDATE memory_jobs SET available_at = 0 WHERE id = ?`, firstID); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []assistant.MemoryJobPayload{
		batchJob("group:123", "alice", "m2", 200),
		batchJob("group:123", "bob", "m3", 300),
		batchJob("group:999", "bob", "m4", 400),
	} {
		if _, _, err := store.EnqueueMemoryJob(ctx, payload); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 || jobs[1].Payload.Event.MessageID != "m2" || jobs[2].Payload.Event.MessageID != "m3" {
		t.Fatalf("claimed = %#v, want 同会话的 m1, m2, m3", jobs)
	}
	if next, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), 6); err != nil || len(next) != 0 {
		t.Fatalf("group:999 的任务还没到期，不该被领走：%#v, %v", next, err)
	}
}

func TestEventMemoryJobsFlushImmediatelyAtWindowCap(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.SetMemoryEventJobDelay(time.Hour)

	for i := 0; i < assistant.MemoryWindowBatchMax; i++ {
		msgID := "cap-" + string(rune('a'+i))
		if _, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:busy", "alice", msgID, int64(100+i))); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), assistant.MemoryWindowBatchMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != assistant.MemoryWindowBatchMax {
		t.Fatalf("claimed = %d, want immediate flush of %d", len(jobs), assistant.MemoryWindowBatchMax)
	}
}

// 上游故障延后的任务在退避期内不能被同会话的新消息提前：既不算进攒满条数、不被一起
// 改成立即执行，也不被领取时的合批窗口顺带拉走。到了退避时间照常领取。
func TestDeferredMemoryJobsKeepBackoffWhileSessionStaysActive(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.SetMemoryEventJobDelay(time.Hour)

	size := assistant.MemoryWindowBatchMax
	for i := 0; i < size; i++ {
		if _, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:busy", "alice", "old-"+string(rune('a'+i)), int64(100+i))); err != nil {
			t.Fatal(err)
		}
	}
	claim := func() []assistant.MemoryJob {
		t.Helper()
		jobs, err := store.ClaimMemoryJobBatch(ctx, "worker", time.Now().Add(time.Minute), size)
		if err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	jobs := claim()
	if len(jobs) != size {
		t.Fatalf("claimed = %d, want %d", len(jobs), size)
	}
	// 延后时间落在合批窗口（两倍静默期）之内，和生产上的 10 分钟对 12 分钟一样。
	for _, job := range jobs {
		if err := store.DeferMemoryJob(ctx, job.ID, "worker", time.Now().Add(30*time.Minute), "503 Service Unavailable", time.Unix(0, 0)); err != nil {
			t.Fatal(err)
		}
	}

	freshID, _, err := store.EnqueueMemoryJob(ctx, batchJob("group:busy", "bob", "new-1", 500))
	if err != nil {
		t.Fatal(err)
	}
	if got := claim(); len(got) != 0 {
		t.Fatalf("新消息把 %d 条延后的任务提前了", len(got))
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE memory_jobs SET available_at = 0 WHERE id = ?`, freshID); err != nil {
		t.Fatal(err)
	}
	if got := claim(); len(got) != 1 || got[0].ID != freshID {
		t.Fatalf("新消息到期时只该领走它自己，claimed = %d", len(got))
	}

	if _, err := store.db.ExecContext(ctx, `UPDATE memory_jobs SET available_at = 0 WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	if got := claim(); len(got) != size {
		t.Fatalf("退避到点后 claimed = %d, want %d", len(got), size)
	}
}
