package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func (s *SQLiteStore) migrateContextHistory() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS session_contexts (
  session TEXT PRIMARY KEY,
  generation INTEGER NOT NULL,
  reset_at INTEGER NOT NULL
)`); err != nil {
		return err
	}
	has, err := s.hasColumn("message_events", "context_generation")
	if err != nil {
		return err
	}
	if !has {
		if _, err := s.db.Exec(`ALTER TABLE message_events ADD COLUMN context_generation INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return s.repairContextGenerations()
}

// contextGenerationForEventSQL 是新写入的消息所属的上下文代：会话没清空过记 0；
// 时间早于最近一次清空的记 -1，不进上下文；其余记当前代。两个占位符依次是消息时间
// （Unix 秒，见 contextGenerationEventTime）和会话。
//
// 入站队列落库以前不写这一列，入站消息一律是默认的 0：会话一旦 /new 过（代数 ≥1），
// 群友的发言就全被 ListContextMessageEvents 滤掉，提示词里只剩机器人自己的回复和
// 进程内存里那一小段缓冲（2026-12-05 生产 group-1002009003 整份组装时历史为空）。
const contextGenerationForEventSQL = `COALESCE((SELECT CASE WHEN ? < reset_at THEN -1 ELSE generation END FROM session_contexts WHERE session = ?), 0)`

// contextGenerationEventTime 是和 reset_at 比较用的消息时间；没有时间的按落库时刻算。
func contextGenerationEventTime(eventTime int64, now time.Time) int64 {
	if eventTime > 0 {
		return eventTime
	}
	return now.Unix()
}

// repairContextGenerations 修补两类错记的上下文代。一次性数据迁移，2026-12-06 加入，
// 按仓库约定保留 6 个月：
//   - reset_at 存成了 RFC3339 文本（生产上手工修数据留下的）。整数和文本比较时
//     整数永远更小，之后写入的每条消息都被记成 -1、不进上下文。转回 Unix 秒。
//   - 最近一次清空之后的消息记成了别的代：入站队列以前不写这一列（见
//     contextGenerationForEventSQL），或者被上面那条文本 reset_at 记成 -1。
//     清空之后到达的消息本来就属于当前代，改回来。清空之前的不动。
func (s *SQLiteStore) repairContextGenerations() error {
	if _, err := s.db.Exec(`
UPDATE session_contexts
SET reset_at = CAST(strftime('%s', reset_at) AS INTEGER)
WHERE typeof(reset_at) = 'text' AND strftime('%s', reset_at) IS NOT NULL
`); err != nil {
		return fmt.Errorf("normalize context reset time: %w", err)
	}
	if _, err := s.db.Exec(`
UPDATE message_events
SET context_generation = (SELECT c.generation FROM session_contexts c WHERE c.session = message_events.session)
WHERE session IN (SELECT session FROM session_contexts WHERE typeof(reset_at) = 'integer')
  AND event_time > (SELECT c.reset_at FROM session_contexts c WHERE c.session = message_events.session)
  AND context_generation != (SELECT c.generation FROM session_contexts c WHERE c.session = message_events.session)
`); err != nil {
		return fmt.Errorf("repair context generations: %w", err)
	}
	return nil
}

// ResetContextHistory starts a new prompt generation without deleting the chat
// archive. Generations also distinguish messages received in the same second;
// replaying an existing message preserves its original generation on conflict.
func (s *SQLiteStore) ResetContextHistory(ctx context.Context, session string, at time.Time) error {
	session = strings.TrimSpace(session)
	if session == "" {
		return fmt.Errorf("context reset requires a session")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO session_contexts(session, generation, reset_at) VALUES (?, 1, ?)
ON CONFLICT(session) DO UPDATE SET generation = generation + 1, reset_at = excluded.reset_at
`, session, at.Unix()); err != nil {
		return err
	}
	nowNano := at.UTC().UnixNano()
	if _, err := tx.ExecContext(ctx, `UPDATE thread_states SET status = 'cancelled', updated_at = ?, version = version + 1 WHERE session = ? AND status = 'active'`, nowNano, session); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM group_prompt_sessions WHERE session = ?`, session); err != nil {
		return err
	}
	namespace := memorySessionNamespace(session)
	sessionScope := assistant.MemoryAddress{Scope: "session", Target: strings.TrimPrefix(session, namespace)}
	if _, err := tx.ExecContext(ctx, `UPDATE memory_items SET status = 'forgotten', updated_at = ? WHERE source_session = ? AND (kind = 'thread' OR scope_key = ?) AND status = 'active'`, at.Unix(), session, sessionScope.Key(strings.TrimSuffix(namespace, ":"))); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE inbound_events
SET status = ?,
    outcome = 'superseded_session_reset',
    last_error = NULL,
    lease_owner = NULL,
    lease_until = NULL,
    completed_at = ?,
    updated_at = ?
WHERE session = ? AND status = ?
`, inboundStatusDone, nowNano, nowNano, session, inboundStatusPending); err != nil {
		return err
	}
	return tx.Commit()
}

// ContextResetAt 返回会话最近一次 /new 清空上下文的时刻；没清空过时返回零值。
func (s *SQLiteStore) ContextResetAt(ctx context.Context, session string) (time.Time, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return time.Time{}, nil
	}
	var resetAt int64
	err := s.db.QueryRowContext(ctx, `SELECT reset_at FROM session_contexts WHERE session = ? AND typeof(reset_at) = 'integer'`, session).Scan(&resetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(resetAt, 0), nil
}

// CancelSessionPendingInboundEvents drops not-yet-started queued inbound items
// for session when a session reset clears pending turns.
func (s *SQLiteStore) CancelSessionPendingInboundEvents(ctx context.Context, session string, at time.Time) error {
	session = strings.TrimSpace(session)
	if session == "" {
		return nil
	}
	nowNano := at.UTC().UnixNano()
	_, err := s.db.ExecContext(ctx, `
UPDATE inbound_events
SET status = ?,
    outcome = 'superseded_session_reset',
    last_error = NULL,
    lease_owner = NULL,
    lease_until = NULL,
    completed_at = ?,
    updated_at = ?
WHERE session = ? AND status = ?
`, inboundStatusDone, nowNano, nowNano, session, inboundStatusPending)
	return err
}
