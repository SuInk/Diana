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

// 接进正在跑那一轮的消息的待定状态（见 model/assistant/session_steer_settle.go）。
// 复用连发交接的 handoff_state / handoff_at 两列，但状态值另起（steer_pending /
// steer_final），连发交接的巡检和撤销只认 pending，两边互不误伤。不写 superseded_by：
// 那一列是发送闸门拦截被并走消息的依据，撤销后重新排队的这条要能自己发出去。
var _ assistant.InboundSteerStore = (*SQLiteStore)(nil)

const (
	inboundSteerPending = "steer_pending"
	inboundSteerFinal   = "steer_final"
	// 和 assistant 包里的 inboundOutcomeSteeredPending / inboundOutcomeSteeredIntoTurn 同值。
	assistantOutcomeSteeredPending  = "steered_into_turn_pending"
	assistantOutcomeSteeredIntoTurn = "steered_into_turn"
)

func (s *SQLiteStore) CompleteInboundSteer(ctx context.Context, id string, leaseOwner string) error {
	defer s.observeStorage(ctx, "CompleteInboundSteer", "write")()
	if s == nil || s.db == nil {
		return fmt.Errorf("complete inbound steer: sqlite store is not configured")
	}
	id, leaseOwner = strings.TrimSpace(id), strings.TrimSpace(leaseOwner)
	if id == "" || leaseOwner == "" {
		return fmt.Errorf("complete inbound steer: id and lease owner are required")
	}
	now := time.Now().UTC().UnixNano()
	result, err := s.db.ExecContext(ctx, `
UPDATE inbound_events
SET status = ?, outcome = ?, last_error = NULL,
    handoff_state = ?, handoff_at = ?,
    lease_owner = NULL, lease_until = NULL,
    completed_at = ?, updated_at = ?
WHERE id = ? AND status = ? AND lease_owner = ?
`, inboundStatusDone, assistantOutcomeSteeredPending, inboundSteerPending, now, now, now, id, inboundStatusProcessing, leaseOwner)
	if err != nil {
		return fmt.Errorf("complete inbound steer %q: %w", id, err)
	}
	return requireInboundLeaseUpdate(result, "complete steer", id)
}

func (s *SQLiteStore) FinalizeInboundSteer(ctx context.Context, id string) error {
	defer s.observeStorage(ctx, "FinalizeInboundSteer", "write")()
	if s == nil || s.db == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	now := time.Now().UTC().UnixNano()
	_, err := s.db.ExecContext(ctx, `
UPDATE inbound_events
SET handoff_state = ?,
    outcome = CASE WHEN status = ? AND outcome = ? THEN ? ELSE outcome END,
    updated_at = ?
WHERE id = ? AND handoff_state = ?
`, inboundSteerFinal, inboundStatusDone, assistantOutcomeSteeredPending, assistantOutcomeSteeredIntoTurn, now, strings.TrimSpace(id), inboundSteerPending)
	if err != nil {
		return fmt.Errorf("finalize inbound steer: %w", err)
	}
	return nil
}

// ReleaseInboundSteer 撤销待定：那一行回到队列，立即可领、优先级提到直接触发那一档。
func (s *SQLiteStore) ReleaseInboundSteer(ctx context.Context, id string) (bool, error) {
	defer s.observeStorage(ctx, "ReleaseInboundSteer", "write")()
	if s == nil || s.db == nil || strings.TrimSpace(id) == "" {
		return false, nil
	}
	now := time.Now().UTC().UnixNano()
	steered := `(status = '` + inboundStatusDone + `' AND outcome = '` + assistantOutcomeSteeredPending + `')`
	var requeued int
	err := s.db.QueryRowContext(ctx, `
UPDATE inbound_events
SET handoff_state = NULL, handoff_at = NULL,
    status = CASE WHEN `+steered+` THEN ? ELSE status END,
    priority = CASE WHEN `+steered+` AND priority < ? THEN ? ELSE priority END,
    available_at = CASE WHEN `+steered+` THEN ? ELSE available_at END,
    outcome = CASE WHEN `+steered+` THEN NULL ELSE outcome END,
    completed_at = CASE WHEN `+steered+` THEN NULL ELSE completed_at END,
    updated_at = ?
WHERE id = ? AND handoff_state = ?
RETURNING CASE WHEN status = '`+inboundStatusPending+`' AND completed_at IS NULL AND outcome IS NULL THEN 1 ELSE 0 END
`, inboundStatusPending, assistant.InboundPriorityTriggered, assistant.InboundPriorityTriggered, now, now, strings.TrimSpace(id), inboundSteerPending).Scan(&requeued)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, fmt.Errorf("release inbound steer: %w", err)
	}
	return requeued == 1, nil
}

func (s *SQLiteStore) ListPendingInboundSteers(ctx context.Context, limit int) ([]assistant.InboundHandoffRef, error) {
	defer s.observeStorage(ctx, "ListPendingInboundSteers", "read")()
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, payload
FROM inbound_events
WHERE handoff_state = ?
ORDER BY handoff_at ASC
LIMIT ?
`, inboundSteerPending, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending inbound steers: %w", err)
	}
	defer rows.Close()
	var refs []assistant.InboundHandoffRef
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, fmt.Errorf("scan pending inbound steer: %w", err)
		}
		ref := assistant.InboundHandoffRef{ID: id}
		// 解析不了的照样放回：撤销只按 ID，事件只用来打日志。
		_ = json.Unmarshal([]byte(payload), &ref.Event)
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}
