// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// goal_history 记每个 /goal 目标的完整经过，做完的也留着，记录页的「目标」一档读它。
// app_state 里的 goal_states 只存没做完的、给重启续跑用，做完就删，查不了历史。
const goalHistorySchema = `
CREATE TABLE IF NOT EXISTS goal_history (
  id TEXT PRIMARY KEY,
  profile_id TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  chat_type TEXT NOT NULL DEFAULT '',
  group_id TEXT NOT NULL DEFAULT '',
  user_id TEXT NOT NULL DEFAULT '',
  sender_name TEXT NOT NULL DEFAULT '',
  goal TEXT NOT NULL,
  phase TEXT NOT NULL,
  round INTEGER NOT NULL DEFAULT 0,
  token_budget INTEGER NOT NULL DEFAULT 0,
  tokens_used INTEGER NOT NULL DEFAULT 0,
  pending_question TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '[]',
  user_messages TEXT NOT NULL DEFAULT '[]',
  result TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_goal_history_started ON goal_history(started_at DESC);
`

func (s *SQLiteStore) migrateGoalHistory() error {
	if _, err := s.db.Exec(goalHistorySchema); err != nil {
		return fmt.Errorf("create goal history schema: %w", err)
	}
	return nil
}

// SaveGoalHistory 按 ID 整条覆盖写入。
func (s *SQLiteStore) SaveGoalHistory(ctx context.Context, goals []assistant.GoalStatus) error {
	if s == nil || s.db == nil || len(goals) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save goal history: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, goal := range goals {
		if strings.TrimSpace(goal.ID) == "" {
			continue
		}
		notes, _ := json.Marshal(nonNilStrings(goal.Notes))
		messages, _ := json.Marshal(nonNilStrings(goal.UserMessages))
		updated := goal.UpdatedAt
		if updated.IsZero() {
			updated = time.Now()
		}
		started := goal.StartedAt
		if started.IsZero() {
			started = updated
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO goal_history (id, profile_id, platform, chat_type, group_id, user_id, sender_name, goal, phase, round,
  token_budget, tokens_used, pending_question, notes, user_messages, result, started_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  goal = excluded.goal, phase = excluded.phase, round = excluded.round, token_budget = excluded.token_budget,
  tokens_used = excluded.tokens_used, pending_question = excluded.pending_question, notes = excluded.notes,
  user_messages = excluded.user_messages, result = excluded.result, updated_at = excluded.updated_at
`, goal.ID, goal.ProfileID, goal.Platform, goal.ChatType, goal.GroupID, goal.UserID, goal.SenderName, goal.Goal, goal.Phase, goal.Round,
			goal.TokenBudget, goal.TokensUsed, goal.PendingQuestion, string(notes), string(messages), goal.Result,
			started.UnixMilli(), updated.UnixMilli()); err != nil {
			return fmt.Errorf("save goal history: %w", err)
		}
	}
	return tx.Commit()
}

// ListGoalHistory 按开始时间倒序取最近的目标。
func (s *SQLiteStore) ListGoalHistory(ctx context.Context, limit int) ([]assistant.GoalStatus, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT id, profile_id, platform, chat_type, group_id, user_id, sender_name, goal, phase, round,
  token_budget, tokens_used, pending_question, notes, user_messages, result, started_at, updated_at
FROM goal_history ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list goal history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]assistant.GoalStatus, 0)
	for rows.Next() {
		var goal assistant.GoalStatus
		var notes, messages string
		var started, updated int64
		if err := rows.Scan(&goal.ID, &goal.ProfileID, &goal.Platform, &goal.ChatType, &goal.GroupID, &goal.UserID, &goal.SenderName,
			&goal.Goal, &goal.Phase, &goal.Round, &goal.TokenBudget, &goal.TokensUsed, &goal.PendingQuestion, &notes, &messages,
			&goal.Result, &started, &updated); err != nil {
			return nil, fmt.Errorf("scan goal history: %w", err)
		}
		_ = json.Unmarshal([]byte(notes), &goal.Notes)
		_ = json.Unmarshal([]byte(messages), &goal.UserMessages)
		goal.StartedAt = time.UnixMilli(started)
		goal.UpdatedAt = time.UnixMilli(updated)
		goal.PhaseLabel = assistant.GoalPhaseLabel(goal.Phase)
		goal.Finished = assistant.GoalPhaseFinished(goal.Phase)
		out = append(out, goal)
	}
	return out, rows.Err()
}

// DeleteGoalHistory 删一条目标历史。
func (s *SQLiteStore) DeleteGoalHistory(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM goal_history WHERE id = ?`, strings.TrimSpace(id)); err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("delete goal history: %w", err)
	}
	return nil
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
