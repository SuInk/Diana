// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

const memoryLedgerSchema = `
CREATE TABLE IF NOT EXISTS memory_ledger (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bot_profile_id TEXT NOT NULL DEFAULT '',
  session TEXT NOT NULL,
  chat_kind TEXT NOT NULL DEFAULT 'group',
  group_id TEXT NOT NULL DEFAULT '',
  stage TEXT NOT NULL,
  manual INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  trigger_reason TEXT NOT NULL DEFAULT '',
  message_count INTEGER NOT NULL DEFAULT 0,
  window_start INTEGER NOT NULL DEFAULT 0,
  window_end INTEGER NOT NULL DEFAULT 0,
  participants TEXT NOT NULL DEFAULT '[]',
  memory_changes TEXT NOT NULL DEFAULT '[]',
  memory_change_count INTEGER NOT NULL DEFAULT 0,
  portrait_changes TEXT NOT NULL DEFAULT '[]',
  portrait_change_count INTEGER NOT NULL DEFAULT 0,
  favorability_changes TEXT NOT NULL DEFAULT '[]',
  favorability_change_count INTEGER NOT NULL DEFAULT 0,
  mood_delta INTEGER NOT NULL DEFAULT 0,
  style_updated INTEGER NOT NULL DEFAULT 0,
  style_preview TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  input_tokens INTEGER NOT NULL DEFAULT 0,
  cached_input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  summary_note TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_ledger_scope ON memory_ledger(bot_profile_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_memory_ledger_session_stage ON memory_ledger(bot_profile_id, session, stage, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_memory_ledger_created ON memory_ledger(created_at);
`

func (s *SQLiteStore) migrateMemoryLedger() error {
	if _, err := s.db.Exec(memoryLedgerSchema); err != nil {
		return fmt.Errorf("create memory ledger schema: %w", err)
	}
	return nil
}

// RecordMemoryLedger 记下一笔短窗合批或做梦深整的账本记录。
func (s *SQLiteStore) RecordMemoryLedger(ctx context.Context, record assistant.MemoryLedgerRecord) (assistant.MemoryLedgerRecord, error) {
	defer s.observeStorage(ctx, "RecordMemoryLedger", "write")()
	if s == nil || s.db == nil {
		return record, nil
	}
	record.Session = strings.TrimSpace(record.Session)
	record.Stage = strings.TrimSpace(record.Stage)
	record.Status = strings.TrimSpace(record.Status)
	if record.Session == "" || record.Stage == "" || record.Status == "" {
		return record, fmt.Errorf("记忆账本记录缺少会话、阶段或状态")
	}
	if record.ChatKind == "" {
		if strings.TrimSpace(record.GroupID) != "" {
			record.ChatKind = assistant.MemoryLedgerChatGroup
		} else {
			record.ChatKind = assistant.MemoryLedgerChatPrivate
		}
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now()
	}
	if record.Participants == nil {
		record.Participants = []assistant.MemoryLedgerParticipant{}
	}
	if record.MemoryChanges == nil {
		record.MemoryChanges = []assistant.MemoryLedgerMemoryChange{}
	}
	if record.PortraitChanges == nil {
		record.PortraitChanges = []assistant.MemoryLedgerPortraitChange{}
	}
	if record.FavorabilityChanges == nil {
		record.FavorabilityChanges = []assistant.MemoryLedgerFavorabilityChange{}
	}
	record.MemoryChangeCount = len(record.MemoryChanges)
	record.PortraitChangeCount = len(record.PortraitChanges)
	record.FavorabilityChangeCount = len(record.FavorabilityChanges)
	if record.TotalTokens == 0 && (record.InputTokens > 0 || record.OutputTokens > 0) {
		record.TotalTokens = record.InputTokens + record.OutputTokens
	}

	participantsJSON, err := json.Marshal(record.Participants)
	if err != nil {
		return record, err
	}
	memoriesJSON, err := json.Marshal(record.MemoryChanges)
	if err != nil {
		return record, err
	}
	portraitsJSON, err := json.Marshal(record.PortraitChanges)
	if err != nil {
		return record, err
	}
	favJSON, err := json.Marshal(record.FavorabilityChanges)
	if err != nil {
		return record, err
	}
	windowStart := int64(0)
	if !record.WindowStart.IsZero() {
		windowStart = record.WindowStart.UTC().UnixNano()
	}
	windowEnd := int64(0)
	if !record.WindowEnd.IsZero() {
		windowEnd = record.WindowEnd.UTC().UnixNano()
	}
	manualInt := 0
	if record.Manual {
		manualInt = 1
	}
	styleInt := 0
	if record.StyleUpdated {
		styleInt = 1
	}
	createdNano := record.CreatedAt.UTC().UnixNano()
	res, err := s.db.ExecContext(ctx, `
INSERT INTO memory_ledger (
  bot_profile_id, session, chat_kind, group_id, stage, manual, status, trigger_reason,
  message_count, window_start, window_end, participants,
  memory_changes, memory_change_count,
  portrait_changes, portrait_change_count,
  favorability_changes, favorability_change_count,
  mood_delta, style_updated, style_preview,
  model, input_tokens, cached_input_tokens, output_tokens, total_tokens, duration_ms,
  summary_note, error, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(record.BotProfileID), record.Session, strings.TrimSpace(record.ChatKind), strings.TrimSpace(record.GroupID),
		record.Stage, manualInt, record.Status, strings.TrimSpace(record.TriggerReason),
		record.MessageCount, windowStart, windowEnd, string(participantsJSON),
		string(memoriesJSON), record.MemoryChangeCount,
		string(portraitsJSON), record.PortraitChangeCount,
		string(favJSON), record.FavorabilityChangeCount,
		record.MoodDelta, styleInt, strings.TrimSpace(record.StylePreview),
		strings.TrimSpace(record.Model), record.InputTokens, record.CachedInputTokens, record.OutputTokens, record.TotalTokens, record.DurationMS,
		strings.TrimSpace(record.SummaryNote), strings.TrimSpace(record.Error), createdNano,
	)
	if err != nil {
		return record, err
	}
	if id, idErr := res.LastInsertId(); idErr == nil {
		record.ID = id
	}
	record.CreatedAt = time.Unix(0, createdNano).UTC()
	return record, nil
}

func memoryLedgerWhere(filter assistant.MemoryLedgerFilter, includeCursor bool) (string, []any) {
	var conditions []string
	var args []any
	if profile := strings.TrimSpace(filter.BotProfileID); profile != "" {
		conditions = append(conditions, "bot_profile_id = ?")
		args = append(args, profile)
	}
	if stage := strings.TrimSpace(filter.Stage); stage != "" {
		conditions = append(conditions, "stage = ?")
		args = append(args, stage)
	}
	if session := strings.TrimSpace(filter.Session); session != "" {
		conditions = append(conditions, "session = ?")
		args = append(args, session)
	}
	if filter.Statuses != nil && len(filter.Statuses) == 0 {
		conditions = append(conditions, "0")
	} else if len(filter.Statuses) > 0 {
		placeholders := make([]string, 0, len(filter.Statuses))
		for _, status := range filter.Statuses {
			placeholders = append(placeholders, "?")
			args = append(args, strings.TrimSpace(status))
		}
		conditions = append(conditions, "status IN ("+strings.Join(placeholders, ", ")+")")
	}
	if kind := strings.TrimSpace(filter.ChatKind); kind != "" {
		conditions = append(conditions, "chat_kind = ?")
		args = append(args, kind)
	}
	if groupID := strings.TrimSpace(filter.GroupID); groupID != "" {
		conditions = append(conditions, "group_id = ?")
		args = append(args, groupID)
	}
	if person := strings.TrimSpace(filter.Person); person != "" {
		pattern := "%" + escapeSQLiteLike(person) + "%"
		conditions = append(conditions, `(participants LIKE ? ESCAPE '\' OR memory_changes LIKE ? ESCAPE '\' OR portrait_changes LIKE ? ESCAPE '\' OR favorability_changes LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern, pattern, pattern)
	}
	if query := strings.TrimSpace(filter.Query); query != "" {
		pattern := "%" + escapeSQLiteLike(query) + "%"
		columns := []string{"session", "group_id", "trigger_reason", "participants", "memory_changes", "portrait_changes", "favorability_changes", "style_preview", "model", "summary_note", "error"}
		parts := make([]string, 0, len(columns))
		for _, col := range columns {
			parts = append(parts, col+` LIKE ? ESCAPE '\'`)
			args = append(args, pattern)
		}
		conditions = append(conditions, "("+strings.Join(parts, " OR ")+")")
	}
	if model := strings.TrimSpace(filter.Model); model != "" {
		pattern := "%" + escapeSQLiteLike(model) + "%"
		conditions = append(conditions, `model LIKE ? ESCAPE '\'`)
		args = append(args, pattern)
	}
	if !filter.Since.IsZero() {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, filter.Since.UTC().UnixNano())
	}
	if filter.ManualOnly {
		conditions = append(conditions, "manual = 1")
	}
	if filter.HasMemoryChanges {
		conditions = append(conditions, "memory_change_count > 0")
	}
	if filter.HasStyleUpdate {
		conditions = append(conditions, "style_updated = 1")
	}
	if includeCursor && filter.BeforeID > 0 {
		conditions = append(conditions, "id < ?")
		args = append(args, filter.BeforeID)
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

// ListMemoryLedger 按时间倒序列出记忆账本记录，BeforeID 向前翻页。
func (s *SQLiteStore) ListMemoryLedger(ctx context.Context, filter assistant.MemoryLedgerFilter) ([]assistant.MemoryLedgerRecord, error) {
	defer s.observeStorage(ctx, "ListMemoryLedger", "read")()
	if s == nil || s.db == nil {
		return []assistant.MemoryLedgerRecord{}, nil
	}
	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where, args := memoryLedgerWhere(filter, true)
	args = append(args, limit)
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT id, bot_profile_id, session, chat_kind, group_id, stage, manual, status, trigger_reason,
       message_count, window_start, window_end, participants,
       memory_changes, memory_change_count,
       portrait_changes, portrait_change_count,
       favorability_changes, favorability_change_count,
       mood_delta, style_updated, style_preview,
       model, input_tokens, cached_input_tokens, output_tokens, total_tokens, duration_ms,
       summary_note, error, created_at
FROM memory_ledger`+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	records := make([]assistant.MemoryLedgerRecord, 0, limit)
	for rows.Next() {
		var record assistant.MemoryLedgerRecord
		var manualInt, styleInt int
		var winStart, winEnd, createdNano int64
		var participantsRaw, memoriesRaw, portraitsRaw, favRaw string
		if err := rows.Scan(
			&record.ID, &record.BotProfileID, &record.Session, &record.ChatKind, &record.GroupID,
			&record.Stage, &manualInt, &record.Status, &record.TriggerReason,
			&record.MessageCount, &winStart, &winEnd, &participantsRaw,
			&memoriesRaw, &record.MemoryChangeCount,
			&portraitsRaw, &record.PortraitChangeCount,
			&favRaw, &record.FavorabilityChangeCount,
			&record.MoodDelta, &styleInt, &record.StylePreview,
			&record.Model, &record.InputTokens, &record.CachedInputTokens, &record.OutputTokens, &record.TotalTokens, &record.DurationMS,
			&record.SummaryNote, &record.Error, &createdNano,
		); err != nil {
			return nil, err
		}
		record.Manual = manualInt != 0
		record.StyleUpdated = styleInt != 0
		if winStart > 0 {
			record.WindowStart = time.Unix(0, winStart).UTC()
		}
		if winEnd > 0 {
			record.WindowEnd = time.Unix(0, winEnd).UTC()
		}
		record.CreatedAt = time.Unix(0, createdNano).UTC()
		_ = json.Unmarshal([]byte(participantsRaw), &record.Participants)
		if record.Participants == nil {
			record.Participants = []assistant.MemoryLedgerParticipant{}
		}
		_ = json.Unmarshal([]byte(memoriesRaw), &record.MemoryChanges)
		if record.MemoryChanges == nil {
			record.MemoryChanges = []assistant.MemoryLedgerMemoryChange{}
		}
		_ = json.Unmarshal([]byte(portraitsRaw), &record.PortraitChanges)
		if record.PortraitChanges == nil {
			record.PortraitChanges = []assistant.MemoryLedgerPortraitChange{}
		}
		_ = json.Unmarshal([]byte(favRaw), &record.FavorabilityChanges)
		if record.FavorabilityChanges == nil {
			record.FavorabilityChanges = []assistant.MemoryLedgerFavorabilityChange{}
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// SummarizeMemoryLedger 聚合当前筛选条件（不含翻页游标）的总次数、变更条数和 Token 用量。
func (s *SQLiteStore) SummarizeMemoryLedger(ctx context.Context, filter assistant.MemoryLedgerFilter) (assistant.MemoryLedgerSummary, error) {
	defer s.observeStorage(ctx, "SummarizeMemoryLedger", "read")()
	if s == nil || s.db == nil {
		return assistant.MemoryLedgerSummary{}, nil
	}
	where, args := memoryLedgerWhere(filter, false)
	var summary assistant.MemoryLedgerSummary
	err := s.eventReader().QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN stage = 'window' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN stage = 'dream' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status = 'applied' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(memory_change_count), 0),
       COALESCE(SUM(portrait_change_count), 0),
       COALESCE(SUM(favorability_change_count), 0),
       COALESCE(SUM(CASE WHEN style_updated != 0 THEN 1 ELSE 0 END), 0),
       COALESCE(SUM(input_tokens), 0),
       COALESCE(SUM(cached_input_tokens), 0),
       COALESCE(SUM(output_tokens), 0),
       COALESCE(SUM(total_tokens), 0)
FROM memory_ledger`+where, args...).Scan(
		&summary.TotalRuns, &summary.WindowRuns, &summary.DreamRuns,
		&summary.AppliedRuns, &summary.FailedRuns,
		&summary.MemoryChanges, &summary.PortraitChanges, &summary.FavorabilityChanges, &summary.StyleUpdates,
		&summary.InputTokens, &summary.CachedInputTokens, &summary.OutputTokens, &summary.TotalTokens,
	)
	if err != nil {
		return assistant.MemoryLedgerSummary{}, err
	}
	return summary, nil
}

// LatestDream 查询某机器人下某会话最近一次成功或无变更的做梦：完成时间用于自动
// 做梦冷却，window_end 是那次整理到的最后一条消息，下一次从这里往后接着整理。
func (s *SQLiteStore) LatestDream(ctx context.Context, botProfileID, session string) (assistant.DreamCursor, bool, error) {
	defer s.observeStorage(ctx, "LatestDream", "read")()
	if s == nil || s.db == nil {
		return assistant.DreamCursor{}, false, nil
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return assistant.DreamCursor{}, false, nil
	}
	var createdNano, windowEndNano int64
	err := s.eventReader().QueryRowContext(ctx, `
SELECT created_at, window_end
FROM memory_ledger
WHERE bot_profile_id = ? AND session = ? AND stage = 'dream' AND status != 'failed'
ORDER BY created_at DESC, id DESC
LIMIT 1`,
		strings.TrimSpace(botProfileID), session).Scan(&createdNano, &windowEndNano)
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.DreamCursor{}, false, nil
	}
	if err != nil {
		return assistant.DreamCursor{}, false, err
	}
	if createdNano <= 0 {
		return assistant.DreamCursor{}, false, nil
	}
	cursor := assistant.DreamCursor{At: time.Unix(0, createdNano).UTC()}
	if windowEndNano > 0 {
		cursor.WindowEnd = time.Unix(0, windowEndNano).UTC()
	}
	return cursor, true, nil
}

// PruneMemoryLedger 按截止时间分批清理过期的记忆账本记录。
func (s *SQLiteStore) PruneMemoryLedger(ctx context.Context, cutoff time.Time) (int64, error) {
	defer s.observeStorage(ctx, "PruneMemoryLedger", "write")()
	if s == nil || s.db == nil || cutoff.IsZero() {
		return 0, nil
	}
	const batchSize = 500
	var total int64
	cutoffNano := cutoff.UTC().UnixNano()
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		res, err := s.db.ExecContext(ctx, `
DELETE FROM memory_ledger
WHERE id IN (SELECT id FROM memory_ledger WHERE created_at < ? ORDER BY created_at LIMIT ?)`,
			cutoffNano, batchSize)
		if err != nil {
			return total, err
		}
		deleted, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += deleted
		if deleted < batchSize {
			return total, nil
		}
	}
}

// ListDreamCursors 返回每个会话最近一次没失败的做梦（时间和整理到的位置）。
func (s *SQLiteStore) ListDreamCursors(ctx context.Context) ([]assistant.SessionDreamCursor, error) {
	defer s.observeStorage(ctx, "ListDreamCursors", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	// SQLite 里只有一个 MAX 的聚合查询，其余裸列取自 MAX 所在的那一行。
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT bot_profile_id, session, MAX(created_at), window_end
FROM memory_ledger
WHERE stage = 'dream' AND status != 'failed' AND session != ''
GROUP BY bot_profile_id, session`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []assistant.SessionDreamCursor
	for rows.Next() {
		var profileID, session string
		var createdNano, windowEndNano int64
		if err := rows.Scan(&profileID, &session, &createdNano, &windowEndNano); err != nil {
			return nil, err
		}
		if createdNano <= 0 {
			continue
		}
		item := assistant.SessionDreamCursor{ProfileID: profileID, Session: session}
		item.At = time.Unix(0, createdNano).UTC()
		if windowEndNano > 0 {
			item.WindowEnd = time.Unix(0, windowEndNano).UTC()
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
