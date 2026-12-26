// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/assistant"

	"github.com/google/uuid"
)

const (
	defaultStructuredMemoryCandidates = 80
	maxStructuredMemoryCandidates     = 200
	maxMemoryCandidatesPerWrite       = 16
	// maxActiveMemoriesPerSubject 是单个主体在一个作用域里能同时活跃的长期记忆
	// 条数上限。
	//
	// 记忆只增不减时，检索窗口会被一堆边角料填满，真正重要的那几条反而挤不进
	// 提示词；条数还会一路推高 existing_memories 的体积，每次门控都要重发一遍。
	// 满了就按重要度淘汰最不值钱的那条，行还留着（状态置为 forgotten），出处和
	// 审计链不丢。
	maxActiveMemoriesPerSubject = 20
)

// memoryJobNotRetrying 挑出没在等重试的任务。失败过的任务放回队列时都写了 last_error，
// 它的 available_at 是退避时间，不是合批的静默期，新消息不能把它提前。
//
// 以前不分这两种：会话积压满 MemoryWindowBatchMax 条后，每来一条消息就把所有任务改成
// 立即执行；领取时又顺带拉走两倍静默期（12 分钟）内到期的任务，而上游故障只延后 10
// 分钟。生产 2026-12-24 的 503 里，同一批 25 条消息因此被重发了 23 次。
const memoryJobNotRetrying = `COALESCE(last_error, '') = ''`

func (s *SQLiteStore) EnqueueMemoryJob(ctx context.Context, payload assistant.MemoryJobPayload) (string, bool, error) {
	defer s.observeStorage(ctx, "EnqueueMemoryJob", "write")()
	if s == nil || s.db == nil {
		return "", false, nil
	}
	payload.Session = strings.TrimSpace(payload.Session)
	if payload.Session == "" || (payload.Kind != assistant.MemoryJobEvent && payload.Kind != assistant.MemoryJobSummary && payload.Kind != assistant.MemoryJobDream) {
		return "", false, fmt.Errorf("invalid memory job payload")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	id := memoryJobID(payload)
	nowTime := time.Now().UTC()
	now := nowTime.UnixNano()
	availableAt := now
	delay := s.memoryEventDelay()
	flushSessionNow := false
	slideSessionUntil := int64(0)
	if payload.Kind == assistant.MemoryJobEvent && delay > 0 {
		var pendingCount int
		var earliestCreated int64
		_ = s.eventReader().QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(MIN(created_at), 0)
FROM memory_jobs
WHERE status = 'pending' AND kind = 'event' AND session = ? AND `+memoryJobNotRetrying, payload.Session).Scan(&pendingCount, &earliestCreated)
		switch {
		case pendingCount+1 >= assistant.MemoryWindowBatchMax:
			// 会话攒满短窗条数上限时立即触发整批提取，不再等静默期。
			availableAt = now
			flushSessionNow = true
		case pendingCount > 0 && earliestCreated > 0:
			// 会话仍在活跃发言：顺延静默窗口，但最晚不超过首条入队后的 2 倍静默期，防止长聊饿死。
			quietAt := nowTime.Add(delay).UnixNano()
			maxWaitAt := earliestCreated + int64(2*delay)
			if quietAt > maxWaitAt {
				quietAt = maxWaitAt
			}
			if quietAt < now {
				quietAt = now
			}
			availableAt = quietAt
			slideSessionUntil = quietAt
		default:
			availableAt = nowTime.Add(delay).UnixNano()
		}
	}
	result, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO memory_jobs
  (id, kind, session, payload, status, attempts, available_at, created_at, updated_at)
VALUES (?, ?, ?, ?, 'pending', 0, ?, ?, ?)
`, id, string(payload.Kind), payload.Session, string(raw), availableAt, now, now)
	if err != nil {
		return "", false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return id, false, err
	}
	if rows > 0 {
		switch {
		case flushSessionNow:
			_, _ = s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET available_at = ?, updated_at = ?
WHERE status = 'pending' AND kind = 'event' AND session = ? AND available_at > ? AND `+memoryJobNotRetrying,
				now, now, payload.Session, now)
		case slideSessionUntil > 0:
			_, _ = s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET available_at = ?, updated_at = ?
WHERE status = 'pending' AND kind = 'event' AND session = ? AND available_at > 0 AND available_at < ? AND `+memoryJobNotRetrying,
				slideSessionUntil, now, payload.Session, slideSessionUntil)
		}
	}
	return id, rows > 0, nil
}

func (s *SQLiteStore) ClaimNextMemoryJob(ctx context.Context, leaseOwner string, leaseUntil time.Time) (assistant.MemoryJob, bool, error) {
	defer s.observeStorage(ctx, "ClaimNextMemoryJob", "write")()
	if s == nil || s.db == nil {
		return assistant.MemoryJob{}, false, nil
	}
	leaseOwner = strings.TrimSpace(leaseOwner)
	if leaseOwner == "" {
		return assistant.MemoryJob{}, false, fmt.Errorf("memory lease owner is required")
	}
	if !s.memoryJobMaybeDue(ctx) {
		return assistant.MemoryJob{}, false, nil
	}
	tx, err := s.beginWriteTx(ctx, "ClaimNextMemoryJob")
	if err != nil {
		return assistant.MemoryJob{}, false, err
	}
	defer observeTransaction("ClaimNextMemoryJob")()
	defer func() { _ = tx.Rollback() }()

	var id, raw, lastError string
	var attempts, timeouts int
	err = tx.QueryRowContext(ctx, `
SELECT id, payload, attempts, COALESCE(last_error, ''), consecutive_timeouts
FROM memory_jobs
WHERE status = 'pending' AND available_at <= ?
ORDER BY available_at, created_at, id
LIMIT 1
`, time.Now().UTC().UnixNano()).Scan(&id, &raw, &attempts, &lastError, &timeouts)
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.MemoryJob{}, false, nil
	}
	if err != nil {
		return assistant.MemoryJob{}, false, err
	}
	result, err := tx.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'processing', attempts = attempts + 1, lease_owner = ?, lease_until = ?, updated_at = ?
WHERE id = ? AND status = 'pending'
`, leaseOwner, leaseUntil.UTC().UnixNano(), time.Now().UTC().UnixNano(), id)
	if err != nil {
		return assistant.MemoryJob{}, false, err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		return assistant.MemoryJob{}, false, err
	}
	job, err := decodeMemoryJob(id, raw, attempts, lastError, timeouts)
	if err != nil {
		return assistant.MemoryJob{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return assistant.MemoryJob{}, false, err
	}
	return job, true, nil
}

// ClaimMemoryJobBatch 一次领走可以合并处理的一批任务。
//
// 短窗合批按「同一会话、同一机器人」聚合整段对话（不再按单个发言者拆单），让一次
// 模型调用同时看清多人互动并产出画像、长期记忆与会话线程；摘要与做梦任务
// 各自独立，单独返回。
func (s *SQLiteStore) ClaimMemoryJobBatch(ctx context.Context, leaseOwner string, leaseUntil time.Time, max int) ([]assistant.MemoryJob, error) {
	defer s.observeStorage(ctx, "ClaimMemoryJobBatch", "write")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	leaseOwner = strings.TrimSpace(leaseOwner)
	if leaseOwner == "" {
		return nil, fmt.Errorf("memory lease owner is required")
	}
	if max < 1 {
		max = 1
	}
	if !s.memoryJobMaybeDue(ctx) {
		return nil, nil
	}
	tx, err := s.beginWriteTx(ctx, "ClaimMemoryJobBatch")
	if err != nil {
		return nil, err
	}
	defer observeTransaction("ClaimMemoryJobBatch")()
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().UnixNano()
	var firstID, firstKind, firstRaw, firstLastError string
	var firstAttempts, firstTimeouts int
	err = tx.QueryRowContext(ctx, `
SELECT id, kind, payload, attempts, COALESCE(last_error, ''), consecutive_timeouts
FROM memory_jobs
WHERE status = 'pending' AND available_at <= ?
ORDER BY available_at, created_at, id
LIMIT 1
`, now).Scan(&firstID, &firstKind, &firstRaw, &firstAttempts, &firstLastError, &firstTimeouts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	first, err := decodeMemoryJob(firstID, firstRaw, firstAttempts, firstLastError, firstTimeouts)
	if err != nil {
		return nil, err
	}
	claimed := []assistant.MemoryJob{first}
	if firstKind == string(assistant.MemoryJobEvent) && max > 1 {
		// 第一条到期时，把同会话、同机器人窗口内已入队的其余事件任务一并领走，
		// 按消息时间与入队顺序合进同一次短窗调用。等重试的任务要到了退避时间才一起领。
		rows, err := tx.QueryContext(ctx, `
SELECT id, payload, attempts, COALESCE(last_error, ''), consecutive_timeouts
FROM memory_jobs
WHERE status = 'pending' AND (available_at <= ? OR available_at <= ? AND `+memoryJobNotRetrying+`)
  AND kind = 'event' AND session = ? AND id <> ?
ORDER BY created_at, id
LIMIT ?
`, now, now+int64(2*s.memoryEventDelay()), first.Payload.Session, first.ID, max*4)
		if err != nil {
			return nil, err
		}
		profile := firstNonEmptyMemory(first.Payload.ProfileID, first.Payload.Event.ProfileID)
		for rows.Next() {
			var id, raw, lastError string
			var attempts, timeouts int
			if err := rows.Scan(&id, &raw, &attempts, &lastError, &timeouts); err != nil {
				rows.Close()
				return nil, err
			}
			job, err := decodeMemoryJob(id, raw, attempts, lastError, timeouts)
			if err != nil {
				rows.Close()
				return nil, err
			}
			if firstNonEmptyMemory(job.Payload.ProfileID, job.Payload.Event.ProfileID) != profile {
				continue
			}
			claimed = append(claimed, job)
			if len(claimed) >= max {
				break
			}
		}
		closeErr := rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	for index := range claimed {
		result, err := tx.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'processing', attempts = attempts + 1, lease_owner = ?, lease_until = ?, updated_at = ?
WHERE id = ? AND status = 'pending'
`, leaseOwner, leaseUntil.UTC().UnixNano(), time.Now().UTC().UnixNano(), claimed[index].ID)
		if err != nil {
			return nil, err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if rows != 1 {
			// 被别的 worker 抢走了。第一条抢不到就整批作废，重新来过。
			if index == 0 {
				return nil, nil
			}
			claimed = claimed[:index]
			break
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// memoryJobMaybeDue 在读池上先看一眼有没有到期的任务。
//
// 记忆 worker 每 750ms 轮询一次，绝大多数时候队列是空的，但领取原先总是先开写
// 事务：每一轮都要排队等唯一的写连接，生产日志里 ClaimMemoryJobBatch 的慢记录
// 全是卡在 begin_transaction，排在它后面的入队和领取也跟着变慢。空队列时这里
// 直接返回，不碰写连接。
//
// 查完到开写事务之间新到期的任务，这一轮看不到，下一轮（或入队唤醒）照常领取；
// 查的时候有、开事务时被别的 worker 领走了，事务里的查询会发现并返回空。读池
// 出错时按「可能有」处理，退回原来的写事务路径，预检失败不会导致漏领。
func (s *SQLiteStore) memoryJobMaybeDue(ctx context.Context) bool {
	var due bool
	err := s.eventReader().QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM memory_jobs WHERE status = 'pending' AND available_at <= ?)
`, time.Now().UTC().UnixNano()).Scan(&due)
	return err != nil || due
}

func decodeMemoryJob(id, raw string, attempts int, lastError string, timeouts int) (assistant.MemoryJob, error) {
	var payload assistant.MemoryJobPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return assistant.MemoryJob{}, fmt.Errorf("decode memory job: %w", err)
	}
	return assistant.MemoryJob{ID: id, Payload: payload, Attempts: attempts + 1, LastError: lastError, ConsecutiveTimeouts: timeouts}, nil
}

// CompleteMemoryJob 把任务标成完成，成功和放弃都走这里。last_error 不清：被放弃
// 的任务事后要能查到最后是怎么失败的；领取只看 status 和 available_at，留着它
// 不影响任何调度。
func (s *SQLiteStore) CompleteMemoryJob(ctx context.Context, id string, leaseOwner string) error {
	defer s.observeStorage(ctx, "CompleteMemoryJob", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	now := time.Now().UTC().UnixNano()
	_, err := s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'done', lease_owner = NULL, lease_until = NULL,
    completed_at = ?, updated_at = ?
WHERE id = ? AND status = 'processing' AND lease_owner = ?
`, now, now, strings.TrimSpace(id), strings.TrimSpace(leaseOwner))
	return err
}

// PruneCompletedMemoryJobs 删掉 before 之前完成的记忆任务。任务 ID 由事件内容算出，
// 完成的行在入队时起去重作用；同一条消息被重投只会发生在处理后不久，留几天足够，
// 再往后这些行（摘要任务还带着整段对话）只是在占库。
func (s *SQLiteStore) PruneCompletedMemoryJobs(ctx context.Context, before time.Time) (int64, error) {
	defer s.observeStorage(ctx, "PruneCompletedMemoryJobs", "write")()
	if s == nil || s.db == nil || before.IsZero() {
		return 0, nil
	}
	var deleted int64
	for {
		result, err := s.db.ExecContext(ctx, `DELETE FROM memory_jobs WHERE id IN (
SELECT id FROM memory_jobs WHERE status = 'done' AND completed_at < ? LIMIT 500)`, before.UTC().UnixNano())
		if err != nil {
			return deleted, fmt.Errorf("prune memory jobs: %w", err)
		}
		n, err := result.RowsAffected()
		deleted += n
		if err != nil || n < 500 {
			return deleted, err
		}
		// 和 PruneLogs 一样，批与批之间让出唯一的写连接。
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return deleted, ctx.Err()
		case <-timer.C:
		}
	}
}

// PruneStructuredMemories 先将已过 expires_at 但仍标为 active 的长期记忆（如过期 episode）
// 转为 forgotten，再分批物理清理早于 deadBefore 的 forgotten/superseded 记录。
// 删除前先解除后继版本的 supersedes_id 外键引用，避免触发自引用约束报错。
func (s *SQLiteStore) PruneStructuredMemories(ctx context.Context, now, deadBefore time.Time) (int64, int64, error) {
	defer s.observeStorage(ctx, "PruneStructuredMemories", "write")()
	if s == nil || s.db == nil {
		return 0, 0, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUnix := now.UTC().Unix()
	var expired int64
	for {
		result, err := s.db.ExecContext(ctx, `UPDATE memory_items
SET status = 'forgotten', updated_at = ?
WHERE id IN (
  SELECT id FROM memory_items
  WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at > 0 AND expires_at <= ?
  LIMIT 500
)`, nowUnix, nowUnix)
		if err != nil {
			return expired, 0, fmt.Errorf("expire structured memories: %w", err)
		}
		n, err := result.RowsAffected()
		expired += n
		if err != nil || n < 500 {
			if err != nil {
				return expired, 0, err
			}
			break
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return expired, 0, ctx.Err()
		case <-timer.C:
		}
	}
	if deadBefore.IsZero() {
		return expired, 0, nil
	}
	cutoffUnix := deadBefore.UTC().Unix()
	var deleted int64
	for {
		n, err := s.pruneDeadMemoryBatch(ctx, cutoffUnix)
		deleted += n
		if err != nil || n < 500 {
			return expired, deleted, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return expired, deleted, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *SQLiteStore) pruneDeadMemoryBatch(ctx context.Context, cutoffUnix int64) (int64, error) {
	tx, err := s.beginWriteTx(ctx, "PruneStructuredMemories")
	if err != nil {
		return 0, fmt.Errorf("begin prune structured memories: %w", err)
	}
	defer observeTransaction("PruneStructuredMemories")()
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT id FROM memory_items
WHERE status IN ('forgotten', 'superseded') AND updated_at > 0 AND updated_at < ?
ORDER BY updated_at ASC LIMIT 500`, cutoffUnix)
	if err != nil {
		return 0, fmt.Errorf("select dead structured memories: %w", err)
	}
	var ids []any
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return 0, scanErr
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	inClause := placeholders(len(ids))
	if _, err := tx.ExecContext(ctx, `UPDATE memory_items SET supersedes_id = NULL WHERE supersedes_id IN (`+inClause+`)`, ids...); err != nil {
		return 0, fmt.Errorf("unlink superseded structured memories: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_sources WHERE memory_id IN (`+inClause+`)`, ids...); err != nil {
		return 0, fmt.Errorf("delete dead memory sources: %w", err)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM memory_items WHERE id IN (`+inClause+`)`, ids...)
	if err != nil {
		return 0, fmt.Errorf("delete dead structured memories: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit prune structured memories: %w", err)
	}
	return n, nil
}

func (s *SQLiteStore) RetryMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string) error {
	defer s.observeStorage(ctx, "RetryMemoryJob", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'pending', available_at = ?, lease_owner = NULL, lease_until = NULL,
    last_error = ?, consecutive_timeouts = 0, updated_at = ?
WHERE id = ? AND status = 'processing' AND lease_owner = ?
`, availableAt.UTC().UnixNano(), lastError, time.Now().UTC().UnixNano(), strings.TrimSpace(id), strings.TrimSpace(leaseOwner))
	return err
}

var _ assistant.MemoryJobTimeoutRetrier = (*SQLiteStore)(nil)

// RetryTimedOutMemoryJob 和 RetryMemoryJob 一样把任务放回队列并照常计次，另外把
// 连续超时次数加一；中间夹一次别的失败（RetryMemoryJob）就重新从零数。
func (s *SQLiteStore) RetryTimedOutMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string) error {
	defer s.observeStorage(ctx, "RetryTimedOutMemoryJob", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'pending', available_at = ?, lease_owner = NULL, lease_until = NULL,
    last_error = ?, consecutive_timeouts = consecutive_timeouts + 1, updated_at = ?
WHERE id = ? AND status = 'processing' AND lease_owner = ?
`, availableAt.UTC().UnixNano(), lastError, time.Now().UTC().UnixNano(), strings.TrimSpace(id), strings.TrimSpace(leaseOwner))
	return err
}

// DeferMemoryJob 和 RetryMemoryJob 一样把任务放回队列，但退还这一次领取计入的
// 次数：上游整体不可用时失败与任务本身无关，不该耗掉它的重试额度。只退还
// refundCutoff 之后入队的任务，老任务照常计数，网关一直不恢复也总有放弃的一天。
func (s *SQLiteStore) DeferMemoryJob(ctx context.Context, id string, leaseOwner string, availableAt time.Time, lastError string, refundCutoff time.Time) error {
	defer s.observeStorage(ctx, "DeferMemoryJob", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE memory_jobs
SET status = 'pending', available_at = ?, lease_owner = NULL, lease_until = NULL,
    last_error = ?, updated_at = ?,
    attempts = CASE WHEN created_at >= ? AND attempts > 0 THEN attempts - 1 ELSE attempts END
WHERE id = ? AND status = 'processing' AND lease_owner = ?
`, availableAt.UTC().UnixNano(), lastError, time.Now().UTC().UnixNano(), refundCutoff.UTC().UnixNano(), strings.TrimSpace(id), strings.TrimSpace(leaseOwner))
	return err
}

func (s *SQLiteStore) ReleaseMemoryJobLeases(ctx context.Context, leaseOwner string) error {
	defer s.observeStorage(ctx, "ReleaseMemoryJobLeases", "write")()
	if s == nil || s.db == nil {
		return nil
	}
	leaseOwner = strings.TrimSpace(leaseOwner)
	query := `
UPDATE memory_jobs
SET status = 'pending', available_at = ?, lease_owner = NULL, lease_until = NULL, updated_at = ?
WHERE status = 'processing'`
	args := []any{time.Now().UTC().UnixNano(), time.Now().UTC().UnixNano()}
	if leaseOwner != "" {
		query += " AND lease_owner = ?"
		args = append(args, leaseOwner)
	}
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

func (s *SQLiteStore) ApplyMemoryCandidates(ctx context.Context, request assistant.MemoryWriteRequest) ([]assistant.StructuredMemoryItem, error) {
	defer s.observeStorage(ctx, "ApplyMemoryCandidates", "write")()
	if s == nil || s.db == nil || strings.TrimSpace(request.Session) == "" {
		return nil, nil
	}

	now := time.Now().UTC()
	sourceTime := request.SourceEventTime.UTC()
	if sourceTime.IsZero() {
		sourceTime = now
	}
	candidates := request.Candidates
	if len(candidates) > maxMemoryCandidatesPerWrite {
		candidates = candidates[:maxMemoryCandidatesPerWrite]
	}
	normalized := make([]assistant.MemoryCandidate, 0, len(candidates))
	for _, raw := range candidates {
		if candidate, ok := normalizeMemoryCandidate(raw, request); ok {
			normalized = append(normalized, candidate)
		}
	}
	tx, err := s.beginWriteTx(ctx, "ApplyMemoryCandidates")
	if err != nil {
		return nil, err
	}
	defer observeTransaction("ApplyMemoryCandidates")()
	defer func() { _ = tx.Rollback() }()

	// 同一条发言已通过主对话明确记下时，后台不能再换个 key 记成不限期。
	// 只影响这条消息的个人提取，不跳过会话摘要、便签和其他发言者。
	manuallyRecorded := false
	if request.SourceMessageID != "" {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM memory_sources s JOIN memory_items m ON s.memory_id=m.id
WHERE s.source_session=? AND s.source_message_id=? AND s.source_type='manual' AND (m.subject_user_id=? OR m.subject_user_id=''))`,
			request.Session, request.SourceMessageID, request.SubjectUserID).Scan(&manuallyRecorded)
		if err != nil {
			return nil, err
		}
	}
	written := make([]assistant.StructuredMemoryItem, 0, len(normalized))
	// touched 记下每个作用域本次新写入的记忆，容量淘汰时不动它们。
	touched := map[memoryScope][]string{}
	for _, candidate := range normalized {
		if manuallyRecorded && candidate.Action == assistant.MemoryActionUpsert && candidate.Kind != assistant.MemoryKindSummary && candidate.Kind != assistant.MemoryKindThread {
			continue
		}
		subjectUserID, subjectName := strings.TrimSpace(request.SubjectUserID), strings.TrimSpace(request.SubjectName)
		scopeKey := request.Session
		if candidate.Visibility == assistant.MemoryVisibilityUser {
			scopeKey = memorySessionNamespace(request.Session) + "user:" + subjectUserID
		}
		key := candidate.Key
		// 同一主题可以发生多次，只有新经历才按来源分键。纠错时门控回传的是
		// existing_memories 里的完整键，再拼一次来源会让错误和更正同时生效。
		existingEpisode := false
		if candidate.Kind == assistant.MemoryKindEpisode && candidate.Action == assistant.MemoryActionUpsert {
			if hasEpisodeSourceSuffix(key) {
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(
					SELECT 1 FROM memory_items WHERE scope_key = ? AND subject_user_id = ?
					AND memory_key = ? AND kind = 'episode')`, scopeKey, subjectUserID, key).Scan(&existingEpisode)
				if err != nil {
					return nil, err
				}
			}
			if !existingEpisode {
				key = normalizeMemoryKey(key) + "." + shortMemoryHash(firstNonEmptyMemory(request.SourceMessageID, sourceTime.Format(time.RFC3339Nano)))
			}
		}
		if candidate.Action == assistant.MemoryActionForget {
			forgotten, err := forgetActiveMemories(ctx, tx, request.Session, subjectUserID, key, sourceTime, now)
			if err != nil {
				return nil, err
			}
			written = append(written, forgotten...)
			continue
		}
		// 合并淘汰的旧键等新记忆落定后才失效，前面任何一处放弃写入都不会走到这里。
		retireObsolete := func() error {
			for _, raw := range candidate.ObsoleteKeys {
				oldKey := candidateMemoryKey(candidate.Kind, raw)
				if oldKey == "" || oldKey == key {
					continue
				}
				retired, err := forgetActiveMemories(ctx, tx, request.Session, subjectUserID, oldKey, sourceTime, now)
				if err != nil {
					return err
				}
				written = append(written, retired...)
			}
			return nil
		}
		sourceMessageID := memorySourceMessageID(request, candidate, sourceTime)
		if processed, found, err := findMemoryBySourceAndKey(ctx, tx, request.Session, sourceMessageID, subjectUserID, key); err != nil {
			return nil, err
		} else if found {
			written = append(written, processed)
			if processed.Status == assistant.MemoryStatusActive {
				if err := retireObsolete(); err != nil {
					return nil, err
				}
			}
			continue
		}

		active, found, err := findActiveMemory(ctx, tx, scopeKey, subjectUserID, key)
		if err != nil {
			return nil, err
		}
		// Older user memories used a global key. Keep updates working only
		// for their original namespace, never for a same-ID user elsewhere.
		if !found && candidate.Visibility == assistant.MemoryVisibilityUser && memorySessionNamespace(request.Session) != "" {
			legacy, exists, err := findActiveMemory(ctx, tx, "user:"+subjectUserID, subjectUserID, key)
			if err != nil {
				return nil, err
			}
			if exists && memorySessionNamespace(legacy.SourceSession) == memorySessionNamespace(request.Session) {
				active, found = legacy, true
			}
		}
		// 过期的纠错任务不能复活已遗忘的经历，也不能覆盖更晚的更正。
		if existingEpisode && (!found || active.Kind != assistant.MemoryKindEpisode) {
			continue
		}
		if found && active.Kind == assistant.MemoryKindEpisode &&
			(sourceTime.Before(active.SourceEventTime) || sourceTime.Before(active.LastVerifiedAt)) {
			continue
		}
		expiresAt := memoryCandidateExpiry(candidate, sourceTime)
		if found && equivalentMemoryContent(active.Content, candidate.Content) {
			if _, err := tx.ExecContext(ctx, `
UPDATE memory_items
SET subject_name = CASE WHEN ? = '' THEN subject_name ELSE ? END,
    topic = ?, entity = ?, evidence = CASE WHEN ? = '' THEN evidence ELSE ? END,
    confidence = MAX(confidence, ?), importance = MAX(importance, ?),
    expires_at = CASE WHEN ? = 0 THEN expires_at ELSE MAX(COALESCE(expires_at, 0), ?) END,
    last_verified_at = ?, updated_at = ?
WHERE id = ? AND status = 'active'
`, subjectName, subjectName, candidate.Topic, candidate.Entity,
				candidate.Evidence, candidate.Evidence, candidate.Confidence, candidate.Importance,
				timeToUnixMemory(expiresAt), timeToUnixMemory(expiresAt), sourceTime.Unix(), now.Unix(), active.ID); err != nil {
				return nil, err
			}
			if err := insertMemorySource(ctx, tx, active.ID, request, candidate, sourceTime, now); err != nil {
				return nil, err
			}
			updated, _, err := findMemoryByID(ctx, tx, active.ID)
			if err != nil {
				return nil, err
			}
			written = append(written, updated)
			if err := retireObsolete(); err != nil {
				return nil, err
			}
			continue
		}

		version := 1
		supersedesID := ""
		if found {
			version = active.Version + 1
			supersedesID = active.ID
			if _, err := tx.ExecContext(ctx, `
UPDATE memory_items SET status = 'superseded', updated_at = ? WHERE id = ? AND status = 'active'
`, now.Unix(), active.ID); err != nil {
				return nil, err
			}
		}
		item := assistant.StructuredMemoryItem{
			ID:              uuid.NewString(),
			ScopeKey:        scopeKey,
			SubjectUserID:   subjectUserID,
			SubjectName:     subjectName,
			Key:             key,
			Kind:            candidate.Kind,
			Topic:           candidate.Topic,
			Entity:          candidate.Entity,
			Content:         candidate.Content,
			Evidence:        candidate.Evidence,
			SourceType:      candidate.SourceType,
			SourceSession:   request.Session,
			SourceGroupID:   request.GroupID,
			SourceMessageID: request.SourceMessageID,
			SourceEventTime: sourceTime,
			Confidence:      candidate.Confidence,
			Importance:      candidate.Importance,
			Visibility:      candidate.Visibility,
			Sensitive:       candidate.Sensitive,
			ExpiresAt:       expiresAt,
			LastVerifiedAt:  sourceTime,
			Version:         version,
			SupersedesID:    supersedesID,
			Status:          assistant.MemoryStatusActive,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := insertMemoryItem(ctx, tx, item); err != nil {
			return nil, err
		}
		if err := insertMemorySource(ctx, tx, item.ID, request, candidate, sourceTime, now); err != nil {
			return nil, err
		}
		written = append(written, item)
		if err := retireObsolete(); err != nil {
			return nil, err
		}
		scope := memoryScope{scopeKey: scopeKey, subjectUserID: subjectUserID}
		touched[scope] = append(touched[scope], item.ID)
	}
	for scope, fresh := range touched {
		if err := enforceMemoryCapacity(ctx, tx, scope, fresh, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return written, nil
}

type memoryScope struct {
	scopeKey      string
	subjectUserID string
}

// enforceMemoryCapacity 把一个主体在一个作用域里的活跃长期记忆压到上限之内。
//
// 淘汰顺序看保留分：重要度按最近一次被证实的时间衰减，半衰期
// memoryRetentionHalfLife。只按重要度排时，新记下的事情（门控给的重要度多在
// 0.5 上下）比不过记满的老记忆，写进去当场就被淘汰——同一个人改口说了三次
// 「现在更推荐 X」，三次都没留下，旧说法却一直在。衰减之后，久未提起的老记忆
// 会慢慢让位；重新提起同一件事会刷新 last_verified_at，重要的事不会因为老就丢。
//
// fresh 是本次刚写入的记忆，不参与淘汰：刚记下就忘掉等于没记。一次最多写
// maxMemoryCandidatesPerWrite 条，远小于上限，不会因此超额。
//
// 摘要和会话便签不参与——它们条数自有其它机制管（memorySummaryRollupSize），
// 和"这个人有哪些长期事实"不是一回事。
//
// 淘汰掉的行置为 forgotten 而不是删除：memory_sources 里的出处还在，回头要查
// "这条记忆当初是哪句话带出来的"仍然查得到。
func enforceMemoryCapacity(ctx context.Context, tx *sql.Tx, scope memoryScope, fresh []string, now time.Time) error {
	if strings.TrimSpace(scope.scopeKey) == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
SELECT id, kind, topic, content, COALESCE(subject_name, ''), importance, last_verified_at, updated_at FROM memory_items
WHERE scope_key = ? AND subject_user_id = ? AND status = 'active'
  AND kind IN ('fact', 'preference', 'episode', 'instruction')
`, scope.scopeKey, scope.subjectUserID)
	if err != nil {
		return err
	}
	protected := make(map[string]bool, len(fresh))
	for _, id := range fresh {
		protected[id] = true
	}
	var items []retainedMemory
	for rows.Next() {
		var item retainedMemory
		var importance float64
		if err := rows.Scan(&item.id, &item.kind, &item.topic, &item.content, &item.subjectName, &importance, &item.verified, &item.updated); err != nil {
			_ = rows.Close()
			return err
		}
		item.protected = protected[item.id]
		item.score = memoryRetentionScore(importance, time.Unix(item.verified, 0), now)
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(items) <= maxActiveMemoriesPerSubject {
		return nil
	}
	// 先去重再按分淘汰：同一件事被门控换着说法记了好几遍时，名额全被它占着，
	// 按分淘汰挤掉的却是别的事（生产 2026-12：一个人 20 个名额里有 7 条是同一件事，
	// 他主要在做的项目反倒被挤没了）。重复的只留保留分最高的那条。
	kept, duplicates := splitDuplicateMemories(items)
	var evict []retainedMemory
	evict = append(evict, duplicates...)
	if overflow := len(kept) - maxActiveMemoriesPerSubject; overflow > 0 {
		var candidates []retainedMemory
		for _, item := range kept {
			if !item.protected {
				candidates = append(candidates, item)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			if a.score != b.score {
				return a.score < b.score
			}
			if a.verified != b.verified {
				return a.verified < b.verified
			}
			if a.updated != b.updated {
				return a.updated < b.updated
			}
			return a.id > b.id
		})
		if overflow > len(candidates) {
			overflow = len(candidates)
		}
		evict = append(evict, candidates[:overflow]...)
	}
	for _, item := range evict {
		if _, err := tx.ExecContext(ctx, `
UPDATE memory_items SET status = 'forgotten', updated_at = ? WHERE id = ? AND status = 'active'
`, now.Unix(), item.id); err != nil {
			return err
		}
	}
	return nil
}

type retainedMemory struct {
	id, kind, topic, content, subjectName string
	score                                 float64
	verified, updated                     int64
	protected                             bool
}

// splitDuplicateMemories 把同一件事的多条记忆分出来：每组留保留分最高的一条，刚写入的
// 都留下，其余算重复。
//
// 分组按正文从长到短，每条只和各组最长的那条比，和写入时间无关。以前按保留分排，拿
// 最近的说法去比：它碰巧写得短，别的说法就和它对不上，同一件事剩下好几条。也不做
// 「和组里任意一条像就并入」：一句笼统的短话会把两件不同的事串成一组。
func splitDuplicateMemories(items []retainedMemory) (kept, duplicates []retainedMemory) {
	ordered := append([]retainedMemory(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if left, right := len([]rune(a.content)), len([]rune(b.content)); left != right {
			return left > right
		}
		if a.content != b.content {
			return a.content < b.content
		}
		return a.id < b.id
	})
	var groups [][]retainedMemory
	for _, item := range ordered {
		index := slices.IndexFunc(groups, func(group []retainedMemory) bool {
			return duplicateMemory(item, group[0])
		})
		if index < 0 {
			groups = append(groups, []retainedMemory{item})
		} else {
			groups[index] = append(groups[index], item)
		}
	}
	for _, group := range groups {
		// 组内已按长度排好，分数和时间都相同时留更完整的那条。
		sort.SliceStable(group, func(i, j int) bool {
			a, b := group[i], group[j]
			if a.protected != b.protected {
				return a.protected
			}
			if a.score != b.score {
				return a.score > b.score
			}
			return a.verified > b.verified
		})
		for index, item := range group {
			if index == 0 || item.protected {
				kept = append(kept, item)
			} else {
				duplicates = append(duplicates, item)
			}
		}
	}
	return kept, duplicates
}

// duplicateMemory 判断两条记忆是不是同一件事换了说法。要同时满足：
//   - 类型相同、主题（topic）相同且不为空：门控给同一件事起的主题基本一致；
//   - 正文里的数字（日期、时间、金额）完全一样：同一句话在 12-09 和 12-16 各说一次是两件事；
//   - 去掉人名后，较短那条的二字片段有 85% 以上出现在另一条里。人名不去掉的话，
//     「某人不吃芹菜」和「某人喜欢吃辣」光凭名字就重合一大半。
//
// 「以后怎么做」的指令不合并：同主题下字面相近的两条往往是两个不同的要求。
func duplicateMemory(a, b retainedMemory) bool {
	if a.kind != b.kind || a.kind == string(assistant.MemoryKindInstruction) {
		return false
	}
	topic := normalizeMemoryDedupeText(a.topic)
	if topic == "" || topic != normalizeMemoryDedupeText(b.topic) {
		return false
	}
	if strings.Join(memoryDigitRuns(a.content), ",") != strings.Join(memoryDigitRuns(b.content), ",") {
		return false
	}
	left, right := a.content, b.content
	for _, name := range []string{a.subjectName, b.subjectName} {
		if name = strings.TrimSpace(name); name != "" {
			left, right = strings.ReplaceAll(left, name, ""), strings.ReplaceAll(right, name, "")
		}
	}
	leftGrams, rightGrams := memoryBigrams(left), memoryBigrams(right)
	smaller := min(len(leftGrams), len(rightGrams))
	if smaller < 4 {
		return false
	}
	common := 0
	for gram := range leftGrams {
		if rightGrams[gram] {
			common++
		}
	}
	return float64(common) >= 0.85*float64(smaller)
}

func normalizeMemoryDedupeText(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func memoryBigrams(value string) map[string]bool {
	runes := []rune(normalizeMemoryDedupeText(value))
	grams := make(map[string]bool, len(runes))
	for i := 0; i+1 < len(runes); i++ {
		grams[string(runes[i:i+2])] = true
	}
	return grams
}

func memoryDigitRuns(value string) []string {
	var runs []string
	var current strings.Builder
	for _, r := range value {
		if r >= '0' && r <= '9' {
			current.WriteRune(r)
			continue
		}
		if current.Len() > 0 {
			runs = append(runs, current.String())
			current.Reset()
		}
	}
	if current.Len() > 0 {
		runs = append(runs, current.String())
	}
	return runs
}

// memoryRetentionHalfLife 是容量淘汰时重要度的衰减半衰期。30 天下，0.74 的老
// 记忆约 17 天不被提起就排到 0.5 的新记忆后面，0.58 的约 6 天。
const memoryRetentionHalfLife = 30 * 24 * time.Hour

func memoryRetentionScore(importance float64, verified, now time.Time) float64 {
	age := now.Sub(verified)
	if age <= 0 {
		return importance
	}
	return importance * math.Exp2(-float64(age)/float64(memoryRetentionHalfLife))
}

func (s *SQLiteStore) ListStructuredMemories(ctx context.Context, query assistant.StructuredMemoryQuery) ([]assistant.StructuredMemoryItem, error) {
	defer s.observeStorage(ctx, "ListStructuredMemories", "read")()
	if s == nil || s.db == nil || strings.TrimSpace(query.Session) == "" {
		return nil, nil
	}
	now := query.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	limit := query.MaxCandidates
	if limit <= 0 {
		limit = defaultStructuredMemoryCandidates
	}
	if limit > maxStructuredMemoryCandidates {
		limit = maxStructuredMemoryCandidates
	}
	if query.Unlimited {
		limit = -1 // SQLite 的 LIMIT -1 是不限条数。
	}
	subjectUserID := strings.TrimSpace(query.SubjectUserID)
	args := []any{now.Unix(), strings.TrimSpace(query.Session)}
	scopeClause := `scope_key = ?`
	if query.PersonaID != "" {
		prefix := memorySessionNamespace(query.Session)
		profile := strings.TrimSuffix(prefix, ":")
		keys := []string{(assistant.MemoryAddress{Scope: "global"}).Key(profile), (assistant.MemoryAddress{Scope: "session", Target: strings.TrimPrefix(query.Session, prefix)}).Key(profile)}
		if !query.CurrentSessionOnly {
			keys = append(keys, (assistant.MemoryAddress{Scope: "persona", Target: query.PersonaID}).Key(profile))
			if group, ok := strings.CutPrefix(query.Session, prefix+"group:"); ok && group != "" {
				keys = append(keys, (assistant.MemoryAddress{Scope: "group", Target: group}).Key(profile))
				for _, uid := range trimmedNonEmpty(query.RecentSpeakerIDs, 8) {
					keys = append(keys, (assistant.MemoryAddress{Scope: "user", Target: uid}).Key(profile))
				}
			}
		}
		scopeClause = "(" + scopeClause + " OR (sensitive=0 AND scope_key IN (" + placeholders(len(keys)) + ")))"
		for _, key := range keys {
			args = append(args, key)
		}
	}
	if !query.CurrentSessionOnly {
		scopeClause = `(` + scopeClause + ` OR (subject_user_id = ? AND visibility = 'user'
			AND (source_session LIKE ? ESCAPE '\' OR source_session LIKE ? ESCAPE '\')))`
		prefix := memorySessionNamespace(query.Session)
		args = append(args, subjectUserID, escapeMessageHistoryLike(prefix+"group:")+"%", escapeMessageHistoryLike(prefix+"private:")+"%")
		// 关联账号（已核实是同一个人）的个人记忆，各按各自机器人的命名空间读。只放开
		// visibility=user 这一类：别的群、别的机器人的会话记忆照旧隔离。
		for _, linked := range query.LinkedSubjects {
			linkedUserID := strings.TrimSpace(linked.UserID)
			if linkedUserID == "" {
				continue
			}
			namespace := strings.TrimSpace(linked.Namespace)
			scopeClause = `(` + scopeClause + ` OR (subject_user_id = ? AND visibility = 'user'
			AND (source_session LIKE ? ESCAPE '\' OR source_session LIKE ? ESCAPE '\')))`
			args = append(args, linkedUserID, escapeMessageHistoryLike(namespace+"group:")+"%", escapeMessageHistoryLike(namespace+"private:")+"%")
		}
	}
	if sessionClause, sessionArgs, ok := crossGroupMemorySessionClause(query); ok {
		publicKinds := `'fact', 'summary'`
		if query.IncludeCrossGroupThread {
			publicKinds = `'fact', 'summary', 'thread'`
		}
		scopeClause = `(` + scopeClause + ` OR (
		scope_key = source_session AND visibility = 'session' AND sensitive = 0 AND COALESCE(source_group_id, '') != ''
		AND ` + sessionClause + `
		AND ((subject_user_id = '' AND kind IN (` + publicKinds + `)) OR (subject_user_id != '' AND subject_user_id = ?))
	))`
		args = append(append(args, sessionArgs...), subjectUserID)
	}
	kindClause := ""
	if len(query.CrossPlatformGroupPrefixes) > 0 {
		var namespaces []string
		for _, prefix := range query.CrossPlatformGroupPrefixes {
			prefix = strings.TrimSpace(prefix)
			if prefix == "" || prefix == "group:" || !strings.HasSuffix(prefix, ":group:") {
				continue
			}
			namespaces = append(namespaces, `source_session LIKE ? ESCAPE '\'`)
			args = append(args, escapeMessageHistoryLike(prefix)+"%")
		}
		if len(namespaces) > 0 {
			scopeClause = `(` + scopeClause + ` OR (
				scope_key = source_session AND visibility = 'session' AND sensitive = 0 AND COALESCE(subject_user_id, '') = ''
				AND COALESCE(source_group_id, '') != '' AND kind IN ('fact', 'summary')
				AND (` + strings.Join(namespaces, " OR ") + `)
			))`
		}
	}
	if query.SharedPublicOnly {
		publicClause, publicArgs := sharedPublicMemoryScope(query)
		scopeClause = publicClause
		args = append([]any{now.Unix()}, publicArgs...)
	}
	// 常规检索、按 ID 读取和为共享记忆预留的候选窗口使用相同的范围校验。
	if clause, params := crossPlatformScopedMemory(query); clause != "" {
		scopeClause = "(" + scopeClause + " OR " + clause + ")"
		args = append(args, params...)
	}
	if len(query.Kinds) > 0 {
		placeholders := make([]string, 0, len(query.Kinds))
		for _, kind := range query.Kinds {
			placeholders = append(placeholders, "?")
			args = append(args, string(kind))
		}
		kindClause = " AND kind IN (" + strings.Join(placeholders, ",") + ")"
	}
	if len(query.ExcludeKinds) > 0 {
		placeholders := make([]string, 0, len(query.ExcludeKinds))
		for _, kind := range query.ExcludeKinds {
			placeholders = append(placeholders, "?")
			args = append(args, string(kind))
		}
		kindClause += " AND kind NOT IN (" + strings.Join(placeholders, ",") + ")"
	}
	searchTerms := query.SearchTerms
	if len(query.IDs) > 0 {
		ids := query.IDs
		if len(ids) > 20 {
			ids = ids[:20]
		}
		kindClause += " AND id IN (" + placeholders(len(ids)) + ")"
		for _, id := range ids {
			args = append(args, strings.TrimSpace(id))
		}
	}
	if len(query.RelatedEntities) > 0 || len(query.RelatedTopics) > 0 {
		var links []string
		for _, field := range []struct {
			name   string
			values []string
		}{{"entity", query.RelatedEntities}, {"topic", query.RelatedTopics}} {
			for _, value := range field.values {
				value = strings.TrimSpace(value)
				if len([]rune(value)) < 2 || len([]rune(value)) > 80 {
					continue
				}
				links = append(links, "LOWER(TRIM("+field.name+")) = ?")
				args = append(args, strings.ToLower(value))
				if len(links) >= 6 {
					break
				}
			}
			if len(links) >= 6 {
				break
			}
		}
		if len(links) == 0 {
			return nil, nil
		}
		kindClause += " AND sensitive = 0 AND COALESCE(subject_user_id, '') = '' AND visibility = 'session' AND COALESCE(source_group_id, '') != '' AND kind IN ('fact', 'summary') AND (" + strings.Join(links, " OR ") + ")"
	}
	if len(searchTerms) == 0 && strings.TrimSpace(query.Text) != "" {
		searchTerms = strings.Fields(strings.ToLower(query.Text))
		if len(searchTerms) == 0 {
			searchTerms = []string{strings.ToLower(strings.TrimSpace(query.Text))}
		}
	}
	if len(searchTerms) > 48 {
		searchTerms = searchTerms[:48]
	}
	var scoreParts []string
	if len(searchTerms) > 0 {
		// subject_name 也算进来：排序端本来就按「人物」字段给分，候选端不认它的话，问
		// 「小明喜欢什么」时小明名下的记忆在 SQL 这层就被别的记忆挤出候选窗口了。
		searchable := `LOWER(COALESCE(memory_key, '') || CHAR(10) || COALESCE(topic, '') || CHAR(10) || COALESCE(entity, '') || CHAR(10) || COALESCE(subject_name, '') || CHAR(10) || COALESCE(content, '') || CHAR(10) || COALESCE(evidence, ''))`
		for _, term := range searchTerms {
			term = strings.TrimSpace(strings.ToLower(term))
			if term == "" {
				continue
			}
			// 长词命中比短词值钱：检索词生成端用三字/双字 n-gram 的权重挑词，
			// 打分端如果每个命中都记 1 分，一个三字词的精确命中就会被两个
			// 撞上的双字噪声压过去。按词长加权（封顶 4）恢复这层区分度。
			weight := len([]rune(term))
			if weight > 4 {
				weight = 4
			}
			scoreParts = append(scoreParts, fmt.Sprintf(`CASE WHEN `+searchable+` LIKE ? ESCAPE '\' THEN %d ELSE 0 END`, weight))
			args = append(args, "%"+escapeMessageHistoryLike(term)+"%")
		}
	}
	// 当前消息点到的人：他名下的记忆在候选窗口里优先，只改排序，不放开可见性。
	if mentioned := trimmedNonEmpty(query.MentionedSubjectUserIDs, 8); len(mentioned) > 0 {
		scoreParts = append(scoreParts, `CASE WHEN subject_user_id IN (`+placeholders(len(mentioned))+`) THEN 4 ELSE 0 END`)
		for _, id := range mentioned {
			args = append(args, id)
		}
	}
	searchOrder := ""
	if len(scoreParts) > 0 {
		searchOrder = "(" + strings.Join(scoreParts, " + ") + ") DESC, "
	}
	args = append(args, limit)
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT id, scope_key, subject_user_id, subject_name, memory_key, kind, topic, entity,
       content, evidence, source_type, source_session, source_group_id, source_message_id,
       source_event_time, confidence, importance, visibility, sensitive, expires_at,
       last_verified_at, version, supersedes_id, status, created_at, updated_at
FROM memory_items
WHERE status = 'active'
  AND (expires_at IS NULL OR expires_at = 0 OR expires_at > ?)
  AND `+scopeClause+kindClause+`
ORDER BY `+searchOrder+`importance DESC, confidence DESC, last_verified_at DESC, updated_at DESC
LIMIT ?
`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]assistant.StructuredMemoryItem, 0, max(limit, 0))
	for rows.Next() {
		item, err := scanStructuredMemory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// candidateMemoryKey 规范化候选里的键。原键最多 96 字，存储追加的来源后缀不在这个
// 限制内；历史上还可能叠过多次，带后缀的经历键原样保留。
func candidateMemoryKey(kind assistant.MemoryKind, raw string) string {
	raw = strings.TrimSpace(raw)
	if kind == assistant.MemoryKindEpisode && hasEpisodeSourceSuffix(raw) {
		return raw
	}
	return normalizeMemoryKey(raw)
}

func normalizeMemoryCandidate(candidate assistant.MemoryCandidate, request assistant.MemoryWriteRequest) (assistant.MemoryCandidate, bool) {
	if candidate.Action == "" {
		candidate.Action = assistant.MemoryActionUpsert
	}
	if candidate.Action != assistant.MemoryActionUpsert && candidate.Action != assistant.MemoryActionForget {
		return assistant.MemoryCandidate{}, false
	}
	candidate.Key = candidateMemoryKey(candidate.Kind, candidate.Key)
	candidate.Topic = truncateMemoryText(strings.TrimSpace(candidate.Topic), 80)
	candidate.Entity = truncateMemoryText(strings.TrimSpace(candidate.Entity), 80)
	contentLimit := 320
	if candidate.Kind == assistant.MemoryKindSummary || candidate.Kind == assistant.MemoryKindThread {
		contentLimit = 1200
	}
	candidate.Content = truncateMemoryText(strings.Join(strings.Fields(candidate.Content), " "), contentLimit)
	candidate.Evidence = truncateMemoryText(strings.Join(strings.Fields(candidate.Evidence), " "), 180)
	if candidate.Key == "" || candidate.Topic == "" || (candidate.Action == assistant.MemoryActionUpsert && candidate.Content == "") {
		return assistant.MemoryCandidate{}, false
	}
	switch candidate.Kind {
	case assistant.MemoryKindFact, assistant.MemoryKindPreference, assistant.MemoryKindEpisode,
		assistant.MemoryKindInstruction, assistant.MemoryKindSummary, assistant.MemoryKindThread:
	default:
		return assistant.MemoryCandidate{}, false
	}
	switch candidate.SourceType {
	case assistant.MemorySourceExplicit, assistant.MemorySourceInferred, assistant.MemorySourceSummary:
	default:
		candidate.SourceType = assistant.MemorySourceInferred
	}
	if candidate.Confidence < 0 || candidate.Confidence > 1 || candidate.Importance < 0 || candidate.Importance > 1 {
		return assistant.MemoryCandidate{}, false
	}
	if candidate.SourceType == assistant.MemorySourceInferred && candidate.Confidence < 0.9 {
		return assistant.MemoryCandidate{}, false
	}
	if candidate.SourceType != assistant.MemorySourceInferred && candidate.Confidence < 0.7 {
		return assistant.MemoryCandidate{}, false
	}
	if candidate.Visibility != assistant.MemoryVisibilityUser {
		candidate.Visibility = assistant.MemoryVisibilitySession
	}
	if candidate.Sensitive || candidate.SourceType != assistant.MemorySourceExplicit || strings.TrimSpace(request.SubjectUserID) == "" {
		candidate.Visibility = assistant.MemoryVisibilitySession
	}
	if request.EventKind == assistant.EventKindPrivate ||
		candidate.Kind == assistant.MemoryKindSummary || candidate.Kind == assistant.MemoryKindThread {
		candidate.Visibility = assistant.MemoryVisibilitySession
	}
	if candidate.RetentionDays < 0 {
		candidate.RetentionDays = 0
	}
	if candidate.RetentionDays > 3650 {
		candidate.RetentionDays = 3650
	}
	return candidate, true
}

func insertMemoryItem(ctx context.Context, tx *sql.Tx, item assistant.StructuredMemoryItem) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO memory_items
  (id, scope_key, subject_user_id, subject_name, memory_key, kind, topic, entity,
   content, evidence, source_type, source_session, source_group_id, source_message_id,
   source_event_time, confidence, importance, visibility, sensitive, expires_at,
   last_verified_at, version, supersedes_id, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, item.ID, item.ScopeKey, item.SubjectUserID, item.SubjectName, item.Key, string(item.Kind), item.Topic,
		item.Entity, item.Content, item.Evidence, string(item.SourceType), item.SourceSession, item.SourceGroupID,
		item.SourceMessageID, item.SourceEventTime.Unix(), item.Confidence, item.Importance, string(item.Visibility),
		boolMemoryInt(item.Sensitive), nullableMemoryUnix(item.ExpiresAt), item.LastVerifiedAt.Unix(), item.Version,
		nullableMemoryString(item.SupersedesID), string(item.Status), item.CreatedAt.Unix(), item.UpdatedAt.Unix())
	return err
}

func insertMemorySource(ctx context.Context, tx *sql.Tx, memoryID string, request assistant.MemoryWriteRequest, candidate assistant.MemoryCandidate, sourceTime time.Time, now time.Time) error {
	messageID := memorySourceMessageID(request, candidate, sourceTime)
	_, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO memory_sources
  (memory_id, source_session, source_group_id, source_message_id, source_event_time, source_type, evidence, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
`, memoryID, request.Session, request.GroupID, messageID, sourceTime.Unix(), string(candidate.SourceType), candidate.Evidence, now.Unix())
	return err
}

func findMemoryBySourceAndKey(ctx context.Context, tx *sql.Tx, session string, messageID string, subjectUserID string, key string) (assistant.StructuredMemoryItem, bool, error) {
	var memoryID string
	err := tx.QueryRowContext(ctx, `
SELECT memory_items.id
FROM memory_items
JOIN memory_sources AS source ON source.memory_id = memory_items.id
WHERE source.source_session = ? AND source.source_message_id = ?
  AND memory_items.subject_user_id = ? AND memory_items.memory_key = ?
ORDER BY memory_items.version DESC
LIMIT 1`, session, messageID, strings.TrimSpace(subjectUserID), key).Scan(&memoryID)
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.StructuredMemoryItem{}, false, nil
	}
	if err != nil {
		return assistant.StructuredMemoryItem{}, false, err
	}
	return findMemoryByID(ctx, tx, memoryID)
}

func findActiveMemory(ctx context.Context, tx *sql.Tx, scopeKey string, subjectUserID string, key string) (assistant.StructuredMemoryItem, bool, error) {
	return scanMemoryRow(tx.QueryRowContext(ctx, structuredMemorySelect+`
WHERE scope_key = ? AND subject_user_id = ? AND memory_key = ? AND status = 'active'
LIMIT 1`, scopeKey, strings.TrimSpace(subjectUserID), key))
}

// forgetActiveMemories 让这个人名下键为 key 的记忆失效，返回真正失效的条目。
//
// 不看候选自带的可见范围：门控和做梦看到的 existing_memories 不带 visibility，而
// 推断来源的候选写入前一律降成 session，照着它去找永远碰不到跨群可见的那条——
// 模型以为删了，记忆还在生效。所以本会话和本机器人名下的跨会话范围都找一遍，
// 别的群的 session 记忆和别的机器人的记忆不动。
func forgetActiveMemories(ctx context.Context, tx *sql.Tx, session, subjectUserID, key string, sourceTime, now time.Time) ([]assistant.StructuredMemoryItem, error) {
	namespace := memorySessionNamespace(session)
	scopes := []string{session}
	if subjectUserID != "" {
		scopes = append(scopes, namespace+"user:"+subjectUserID)
		if namespace != "" {
			scopes = append(scopes, "user:"+subjectUserID)
		}
	}
	var forgotten []assistant.StructuredMemoryItem
	for index, scope := range scopes {
		active, found, err := findActiveMemory(ctx, tx, scope, subjectUserID, key)
		if err != nil {
			return nil, err
		}
		// 最后一档是命名空间出现前的旧键，只认来源同属本机器人的，不碰别处同号的人。
		if !found || (index == 2 && memorySessionNamespace(active.SourceSession) != namespace) {
			continue
		}
		// 迟到的撤销不能删掉更晚的更正。
		if active.Kind == assistant.MemoryKindEpisode &&
			(sourceTime.Before(active.SourceEventTime) || sourceTime.Before(active.LastVerifiedAt)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE memory_items SET status = 'forgotten', updated_at = ? WHERE id = ? AND status = 'active'
`, now.Unix(), active.ID); err != nil {
			return nil, err
		}
		active.Status = assistant.MemoryStatusForgotten
		active.UpdatedAt = now
		forgotten = append(forgotten, active)
	}
	return forgotten, nil
}

func findMemoryByID(ctx context.Context, tx *sql.Tx, id string) (assistant.StructuredMemoryItem, bool, error) {
	return scanMemoryRow(tx.QueryRowContext(ctx, structuredMemorySelect+` WHERE id = ? LIMIT 1`, id))
}

const structuredMemorySelect = `
SELECT id, scope_key, subject_user_id, subject_name, memory_key, kind, topic, entity,
       content, evidence, source_type, source_session, source_group_id, source_message_id,
       source_event_time, confidence, importance, visibility, sensitive, expires_at,
       last_verified_at, version, supersedes_id, status, created_at, updated_at
FROM memory_items`

type memoryScanner interface {
	Scan(dest ...any) error
}

func scanMemoryRow(scanner memoryScanner) (assistant.StructuredMemoryItem, bool, error) {
	item, err := scanStructuredMemory(scanner)
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.StructuredMemoryItem{}, false, nil
	}
	return item, err == nil, err
}

func scanStructuredMemory(scanner memoryScanner) (assistant.StructuredMemoryItem, error) {
	var item assistant.StructuredMemoryItem
	var kind, sourceType, visibility, status string
	var subjectName, entity, evidence, groupID, messageID, supersedes sql.NullString
	var sourceTime, lastVerified, createdAt, updatedAt int64
	var expiresAt sql.NullInt64
	var sensitive int
	err := scanner.Scan(
		&item.ID, &item.ScopeKey, &item.SubjectUserID, &subjectName, &item.Key, &kind, &item.Topic, &entity,
		&item.Content, &evidence, &sourceType, &item.SourceSession, &groupID, &messageID,
		&sourceTime, &item.Confidence, &item.Importance, &visibility, &sensitive, &expiresAt,
		&lastVerified, &item.Version, &supersedes, &status, &createdAt, &updatedAt,
	)
	if err != nil {
		return assistant.StructuredMemoryItem{}, err
	}
	item.SubjectName = subjectName.String
	item.Entity = entity.String
	item.Evidence = evidence.String
	item.SourceGroupID = groupID.String
	item.SourceMessageID = messageID.String
	item.SupersedesID = supersedes.String
	item.Kind = assistant.MemoryKind(kind)
	item.SourceType = assistant.MemorySourceType(sourceType)
	item.Visibility = assistant.MemoryVisibility(visibility)
	item.Status = assistant.MemoryStatus(status)
	item.Sensitive = sensitive != 0
	item.SourceEventTime = time.Unix(sourceTime, 0).UTC()
	item.LastVerifiedAt = time.Unix(lastVerified, 0).UTC()
	item.CreatedAt = time.Unix(createdAt, 0).UTC()
	item.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	if expiresAt.Valid && expiresAt.Int64 > 0 {
		item.ExpiresAt = time.Unix(expiresAt.Int64, 0).UTC()
	}
	return item, nil
}

func memoryCandidateExpiry(candidate assistant.MemoryCandidate, sourceTime time.Time) time.Time {
	days := candidate.RetentionDays
	if days == 0 {
		switch {
		case candidate.Kind == assistant.MemoryKindEpisode:
			days = 90
		case candidate.SourceType == assistant.MemorySourceInferred:
			days = 180
		}
	}
	if days <= 0 {
		return time.Time{}
	}
	return sourceTime.Add(time.Duration(days) * 24 * time.Hour)
}

func memorySourceMessageID(request assistant.MemoryWriteRequest, candidate assistant.MemoryCandidate, sourceTime time.Time) string {
	if messageID := strings.TrimSpace(request.SourceMessageID); messageID != "" {
		return messageID
	}
	return "source:" + shortMemoryHash(request.Session+"|"+sourceTime.Format(time.RFC3339Nano)+"|"+candidate.Key)
}

func memoryJobID(payload assistant.MemoryJobPayload) string {
	parts := []string{string(payload.Kind), strings.TrimSpace(payload.ProfileID), strings.TrimSpace(payload.Session)}
	switch payload.Kind {
	case assistant.MemoryJobEvent:
		parts = append(parts, payload.Event.MessageID, payload.Event.UserID, fmt.Sprint(payload.Event.Time), payload.Event.RawMessage)
	case assistant.MemoryJobDream:
		parts = append(parts, strings.TrimSpace(payload.Nonce))
		if len(payload.Events) > 0 {
			first := payload.Events[0]
			last := payload.Events[len(payload.Events)-1]
			parts = append(parts, first.MessageID, fmt.Sprint(first.Time), last.MessageID, fmt.Sprint(last.Time), fmt.Sprint(len(payload.Events)))
		}
	default:
		if len(payload.Events) > 0 {
			first := payload.Events[0]
			last := payload.Events[len(payload.Events)-1]
			parts = append(parts, first.MessageID, fmt.Sprint(first.Time), last.MessageID, fmt.Sprint(last.Time), fmt.Sprint(len(payload.Events)))
		}
	}
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(strings.Join(parts, "|"))).String()
}

func normalizeMemoryKey(value string) string {
	value = strings.TrimSpace(strings.ToLower(value))
	var builder strings.Builder
	lastSeparator := false
	for _, r := range value {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			builder.WriteRune(r)
			lastSeparator = false
		case r == '.' || r == '-' || r == '_' || unicode.IsSpace(r):
			if builder.Len() > 0 && !lastSeparator {
				builder.WriteByte('.')
				lastSeparator = true
			}
		}
	}
	return strings.Trim(strings.TrimSpace(truncateMemoryText(builder.String(), 96)), ".")
}

func equivalentMemoryContent(left string, right string) bool {
	normalize := func(value string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), ""))
	}
	return normalize(left) == normalize(right)
}

func truncateMemoryText(value string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(value))
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes])
}

func hasEpisodeSourceSuffix(key string) bool {
	i := strings.LastIndexByte(key, '.')
	if i <= 0 || len(key)-i-1 != 12 {
		return false
	}
	_, err := hex.DecodeString(key[i+1:])
	return err == nil
}

func shortMemoryHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:6])
}

func boolMemoryInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func nullableMemoryUnix(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Unix()
}

func timeToUnixMemory(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UTC().Unix()
}

func nullableMemoryString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return strings.TrimSpace(value)
}

func firstNonEmptyMemory(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// TouchStructuredMemories 记录这批记忆刚刚被检索命中。
//
// 它只动 last_verified_at，不碰 updated_at：后者表示内容变化，被读一次不算改动。
// 命中回写是软遗忘的另一半——常被提起的旧事因此不会被龄期衰减压下去。
func (s *SQLiteStore) TouchStructuredMemories(ctx context.Context, ids []string, at time.Time) error {
	defer s.observeStorage(ctx, "TouchStructuredMemories", "write")()
	if s == nil || s.db == nil || len(ids) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, at.Unix())
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE memory_items
SET last_verified_at = ?
WHERE status = 'active' AND id IN (`+strings.Join(placeholders, ",")+`)
`, args...)
	return err
}

// ForgetStructuredMemoriesBySubject 清空一个人身上还生效的长期记忆。
//
// memoryID 为空表示整个清空；给了就只清那一条。作用域和人员页的列表完全一致，
// 看得到什么就清得掉什么，不会顺手清到别的机器人名下的同号账号。
//
// 和门控里的 forget 一样置为 forgotten 而不是删行：memory_sources 里的出处还
// 在，「这条当初是哪句话带出来的」仍然查得到。清空之后模型再遇到同一件事会重
// 新提议，这是清空不是拉黑。
func (s *SQLiteStore) ForgetStructuredMemoriesBySubject(ctx context.Context, profileID, userID, memoryID string) (int64, error) {
	defer s.observeStorage(ctx, "ForgetStructuredMemoriesBySubject", "write")()
	if s == nil || s.db == nil {
		return 0, nil
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return 0, nil
	}
	groupPrefix, privatePrefix := memoryProfileSessionPrefixes(profileID)
	query := `
UPDATE memory_items
SET status = 'forgotten', updated_at = ?
WHERE status = 'active'
  AND subject_user_id = ?
  AND (substr(source_session, 1, length(?)) = ? OR substr(source_session, 1, length(?)) = ?)`
	args := []any{time.Now().UTC().Unix(), userID, groupPrefix, groupPrefix, privatePrefix, privatePrefix}
	if memoryID = strings.TrimSpace(memoryID); memoryID != "" {
		query += `
  AND id = ?`
		args = append(args, memoryID)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ForgetStructuredMemory 让一条还生效的记忆失效，见 assistant.StructuredMemoryForgetStore。
// 谁能删由 memory 工具判定，这里只管按 ID 改状态。
func (s *SQLiteStore) ForgetStructuredMemory(ctx context.Context, id string) (bool, error) {
	defer s.observeStorage(ctx, "ForgetStructuredMemory", "write")()
	if s == nil || s.db == nil {
		return false, nil
	}
	if id = strings.TrimSpace(id); id == "" {
		return false, nil
	}
	result, err := s.db.ExecContext(ctx, `UPDATE memory_items SET status = 'forgotten', updated_at = ? WHERE id = ? AND status = 'active'`, time.Now().UTC().Unix(), id)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

// ListStructuredMemoriesBySubject 按人取这个人身上还生效的长期记忆，供控制台人员
// 页展示。
//
// 可以跨同一机器人的会话展示，但必须保留来源命名空间边界。
// 空 profileID 只匹配无命名空间的旧记录，不表示全部机器人。
func (s *SQLiteStore) ListStructuredMemoriesBySubject(ctx context.Context, profileID, userID string, limit int) ([]assistant.StructuredMemoryItem, error) {
	defer s.observeStorage(ctx, "ListStructuredMemoriesBySubject", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return []assistant.StructuredMemoryItem{}, nil
	}
	if limit <= 0 {
		limit = defaultStructuredMemoryCandidates
	}
	if limit > maxStructuredMemoryCandidates {
		limit = maxStructuredMemoryCandidates
	}
	groupPrefix, privatePrefix := memoryProfileSessionPrefixes(profileID)
	rows, err := s.eventReader().QueryContext(ctx, structuredMemorySelect+`
WHERE status = 'active'
  AND subject_user_id = ?
  AND kind != 'thread'
  AND (expires_at IS NULL OR expires_at = 0 OR expires_at > ?)
  AND (substr(source_session, 1, length(?)) = ? OR substr(source_session, 1, length(?)) = ?)
ORDER BY importance DESC, confidence DESC, source_event_time DESC, updated_at DESC
LIMIT ?
`, userID, time.Now().UTC().Unix(), groupPrefix, groupPrefix, privatePrefix, privatePrefix, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]assistant.StructuredMemoryItem, 0, max(limit, 0))
	for rows.Next() {
		item, err := scanStructuredMemory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CountStructuredMemoriesBySubjects 一次数完多个人的长期记忆条数，人员列表用它。
// 逐个 COUNT 会把一页 50 人变成 50 次查询。
func (s *SQLiteStore) CountStructuredMemoriesBySubjects(ctx context.Context, profileID string, userIDs []string) (map[string]int, error) {
	defer s.observeStorage(ctx, "CountStructuredMemoriesBySubjects", "read")()
	counts := map[string]int{}
	if s == nil || s.db == nil || len(userIDs) == 0 {
		return counts, nil
	}
	placeholders := make([]string, 0, len(userIDs))
	groupPrefix, privatePrefix := memoryProfileSessionPrefixes(profileID)
	args := []any{time.Now().UTC().Unix(), groupPrefix, groupPrefix, privatePrefix, privatePrefix}
	seen := map[string]struct{}{}
	for _, userID := range userIDs {
		userID = strings.TrimSpace(userID)
		if userID == "" {
			continue
		}
		if _, duplicate := seen[userID]; duplicate {
			continue
		}
		seen[userID] = struct{}{}
		placeholders = append(placeholders, "?")
		args = append(args, userID)
	}
	if len(placeholders) == 0 {
		return counts, nil
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT subject_user_id, COUNT(*)
FROM memory_items
WHERE status = 'active'
  AND kind != 'thread'
  AND (expires_at IS NULL OR expires_at = 0 OR expires_at > ?)
  AND (substr(source_session, 1, length(?)) = ? OR substr(source_session, 1, length(?)) = ?)
  AND subject_user_id IN (`+strings.Join(placeholders, ",")+`)
GROUP BY subject_user_id
`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var userID string
		var count int
		if err := rows.Scan(&userID, &count); err != nil {
			return nil, err
		}
		counts[userID] = count
	}
	return counts, rows.Err()
}

// GetStructuredMemoryBySubject 按 id 取一个人身上的一条长期记忆，作用域和
// ListStructuredMemoriesBySubject 相同：只认这台机器人名下的会话，别的机器人记下的
// 同号用户不会被串过来。已遗忘或被替换的记忆也能取到，控制台查来源时不必先确认状态。
func (s *SQLiteStore) GetStructuredMemoryBySubject(ctx context.Context, profileID, userID, memoryID string) (assistant.StructuredMemoryItem, bool, error) {
	defer s.observeStorage(ctx, "GetStructuredMemoryBySubject", "read")()
	if s == nil || s.db == nil {
		return assistant.StructuredMemoryItem{}, false, nil
	}
	userID = strings.TrimSpace(userID)
	memoryID = strings.TrimSpace(memoryID)
	if userID == "" || memoryID == "" {
		return assistant.StructuredMemoryItem{}, false, nil
	}
	groupPrefix, privatePrefix := memoryProfileSessionPrefixes(profileID)
	row := s.eventReader().QueryRowContext(ctx, structuredMemorySelect+`
WHERE id = ?
  AND subject_user_id = ?
  AND (substr(source_session, 1, length(?)) = ? OR substr(source_session, 1, length(?)) = ?)
LIMIT 1
`, memoryID, userID, groupPrefix, groupPrefix, privatePrefix, privatePrefix)
	item, err := scanStructuredMemory(row)
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.StructuredMemoryItem{}, false, nil
	}
	if err != nil {
		return assistant.StructuredMemoryItem{}, false, err
	}
	return item, true, nil
}

func trimmedNonEmpty(values []string, limit int) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}
