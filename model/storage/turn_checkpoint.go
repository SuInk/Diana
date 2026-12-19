// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// turnCheckpointRetention 之外的检查点不再有用：入站事件的回放窗口只有 24 小时。
const turnCheckpointRetention = 48 * time.Hour

// LoadTurnCheckpoint 读一条入站事件在途轮次的检查点，见 assistant/turn_checkpoint.go。
func (s *SQLiteStore) LoadTurnCheckpoint(ctx context.Context, inboundEventID string) ([]byte, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, nil
	}
	inboundEventID = strings.TrimSpace(inboundEventID)
	if inboundEventID == "" {
		return nil, false, nil
	}
	var payload []byte
	err := s.eventReader().QueryRowContext(ctx, `SELECT payload FROM inbound_turn_checkpoints WHERE inbound_event_id = ?`, inboundEventID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load turn checkpoint %q: %w", inboundEventID, err)
	}
	return payload, true, nil
}

// SaveTurnCheckpoint 覆盖写一条检查点，顺手删掉过了保留期的旧检查点（进程被强杀、
// 事件再没被领起来时留下的）。
func (s *SQLiteStore) SaveTurnCheckpoint(ctx context.Context, inboundEventID string, payload []byte) error {
	if s == nil || s.db == nil {
		return nil
	}
	inboundEventID = strings.TrimSpace(inboundEventID)
	if inboundEventID == "" {
		return nil
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save turn checkpoint %q: %w", inboundEventID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO inbound_turn_checkpoints (inbound_event_id, payload, updated_at) VALUES (?, ?, ?)
ON CONFLICT(inbound_event_id) DO UPDATE SET payload = excluded.payload, updated_at = excluded.updated_at
`, inboundEventID, payload, now.UnixNano()); err != nil {
		return fmt.Errorf("save turn checkpoint %q: %w", inboundEventID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM inbound_turn_checkpoints WHERE updated_at < ?`, now.Add(-turnCheckpointRetention).UnixNano()); err != nil {
		return fmt.Errorf("prune turn checkpoints: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save turn checkpoint %q: %w", inboundEventID, err)
	}
	return nil
}

// DeleteTurnCheckpoint 在入站事件不再需要续跑时删掉检查点。
func (s *SQLiteStore) DeleteTurnCheckpoint(ctx context.Context, inboundEventID string) error {
	if s == nil || s.db == nil {
		return nil
	}
	inboundEventID = strings.TrimSpace(inboundEventID)
	if inboundEventID == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM inbound_turn_checkpoints WHERE inbound_event_id = ?`, inboundEventID); err != nil {
		return fmt.Errorf("delete turn checkpoint %q: %w", inboundEventID, err)
	}
	return nil
}
