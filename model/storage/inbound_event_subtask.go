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

// SaveInboundEventSubtask 落库或更新一条子任务记录。
//
// started_at 只在第一次写入时确定：后续的进度和完成更新不能把开始时间往后推，
// 否则事件页上的耗时会随着最后一次更新不断缩短。
func (s *SQLiteStore) SaveInboundEventSubtask(ctx context.Context, item assistant.InboundEventSubtask) error {
	if s == nil || s.db == nil {
		return nil
	}
	eventID := strings.TrimSpace(item.EventID)
	taskID := strings.TrimSpace(item.TaskID)
	if eventID == "" || taskID == "" {
		return nil
	}
	var finishedAt any
	if item.FinishedAt != nil && !item.FinishedAt.IsZero() {
		finishedAt = item.FinishedAt.Unix()
	}
	updatedAt := item.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}
	startedAt := item.StartedAt
	if startedAt.IsZero() {
		startedAt = updatedAt
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO inbound_event_subtasks
  (event_id, task_id, kind, name, request, phase, completed, total, detail, error, started_at, updated_at, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(event_id, task_id) DO UPDATE SET
  kind = excluded.kind,
  name = excluded.name,
  request = CASE WHEN TRIM(COALESCE(excluded.request, '')) = '' THEN inbound_event_subtasks.request ELSE excluded.request END,
  phase = excluded.phase,
  completed = excluded.completed,
  total = excluded.total,
  detail = CASE WHEN TRIM(COALESCE(excluded.detail, '')) = '' THEN inbound_event_subtasks.detail ELSE excluded.detail END,
  error = CASE WHEN TRIM(COALESCE(excluded.error, '')) = '' THEN inbound_event_subtasks.error ELSE excluded.error END,
  updated_at = excluded.updated_at,
  finished_at = COALESCE(excluded.finished_at, inbound_event_subtasks.finished_at)
`,
		eventID, taskID, strings.TrimSpace(item.Kind), strings.TrimSpace(item.Name), strings.TrimSpace(item.Request), strings.TrimSpace(item.Phase),
		item.Completed, item.Total, strings.TrimSpace(item.Detail), strings.TrimSpace(item.Error),
		startedAt.Unix(), updatedAt.Unix(), finishedAt,
	)
	if err != nil {
		return fmt.Errorf("save inbound event subtask: %w", err)
	}
	return nil
}

// LoadInboundEventSubtasks 按事件 ID 批量取子任务，返回值按事件分组。
// 事件列表一次要展示几十条，逐条查会把列表接口拖成 N+1。
func (s *SQLiteStore) LoadInboundEventSubtasks(ctx context.Context, eventIDs []string) (map[string][]assistant.InboundEventSubtask, error) {
	if s == nil || s.db == nil || len(eventIDs) == 0 {
		return nil, nil
	}
	placeholders := make([]string, 0, len(eventIDs))
	args := make([]any, 0, len(eventIDs))
	for _, id := range eventIDs {
		if id = strings.TrimSpace(id); id != "" {
			placeholders = append(placeholders, "?")
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT `+inboundEventSubtaskColumns+`
FROM inbound_event_subtasks
WHERE event_id IN (`+strings.Join(placeholders, ",")+`)
ORDER BY started_at ASC, task_id ASC
`, args...)
	if err != nil {
		return nil, fmt.Errorf("load inbound event subtasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string][]assistant.InboundEventSubtask)
	for rows.Next() {
		item, err := scanInboundEventSubtask(rows)
		if err != nil {
			return nil, err
		}
		out[item.EventID] = append(out[item.EventID], item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbound event subtasks: %w", err)
	}
	return out, nil
}

// InterruptUnfinishedInboundEventSubtasks 在进程启动、接上能续跑的后台任务之后，把
// 上一次运行留下的其余未完成子任务收尾成「已中断」。生图、OCR 这类任务只活在进程里，
// 重启后不会再有人更新这些行；不收尾的话它们会一直挂在事件页的「处理中」里。keep 是
// 已经接着跑起来的任务号，它们沿用原来那一行，不能动。
func (s *SQLiteStore) InterruptUnfinishedInboundEventSubtasks(ctx context.Context, at time.Time, keep []string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	query := `
UPDATE inbound_event_subtasks
SET phase = 'interrupted',
    error = CASE WHEN TRIM(COALESCE(error, '')) = '' THEN '服务重启，任务没有跑完' ELSE error END,
    updated_at = ?,
    finished_at = ?
WHERE finished_at IS NULL`
	args := []any{at.Unix(), at.Unix()}
	placeholders := make([]string, 0, len(keep))
	for _, id := range keep {
		if id = strings.TrimSpace(id); id != "" {
			placeholders = append(placeholders, "?")
			args = append(args, id)
		}
	}
	if len(placeholders) > 0 {
		query += ` AND task_id NOT IN (` + strings.Join(placeholders, ",") + `)`
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("interrupt unfinished inbound event subtasks: %w", err)
	}
	return result.RowsAffected()
}

const inboundEventSubtaskColumns = `event_id, task_id, kind, name, COALESCE(request, ''), phase, completed, total,
       COALESCE(detail, ''), COALESCE(error, ''), started_at, updated_at, finished_at,
       COALESCE(tokens, 0), COALESCE(progress, '')`

type subtaskScanner interface {
	Scan(dest ...any) error
}

func scanInboundEventSubtask(row subtaskScanner) (assistant.InboundEventSubtask, error) {
	var item assistant.InboundEventSubtask
	var startedAt, updatedAt int64
	var finishedAt sql.NullInt64
	var progress string
	if err := row.Scan(
		&item.EventID, &item.TaskID, &item.Kind, &item.Name, &item.Request, &item.Phase,
		&item.Completed, &item.Total, &item.Detail, &item.Error,
		&startedAt, &updatedAt, &finishedAt, &item.Tokens, &progress,
	); err != nil {
		return assistant.InboundEventSubtask{}, fmt.Errorf("scan inbound event subtask: %w", err)
	}
	item.StartedAt = time.Unix(startedAt, 0)
	item.UpdatedAt = time.Unix(updatedAt, 0)
	if finishedAt.Valid {
		finished := time.Unix(finishedAt.Int64, 0)
		item.FinishedAt = &finished
	}
	if progress != "" {
		_ = json.Unmarshal([]byte(progress), &item.Progress)
	}
	return item, nil
}

// SaveInboundEventSubtaskProgress 记下后台任务自己的 token 消耗和逐轮进展。和生命周期
// 分开写：生命周期由任务调度那边落，进展和消耗只有后台任务自己知道。行还没写出来时
// 什么也不做，等下一次更新再补上。
func (s *SQLiteStore) SaveInboundEventSubtaskProgress(ctx context.Context, eventID, taskID string, tokens int64, progress []string) error {
	if s == nil || s.db == nil {
		return nil
	}
	eventID, taskID = strings.TrimSpace(eventID), strings.TrimSpace(taskID)
	if eventID == "" || taskID == "" {
		return nil
	}
	var encoded any
	if len(progress) > 0 {
		raw, err := json.Marshal(progress)
		if err != nil {
			return err
		}
		encoded = string(raw)
	}
	if _, err := s.db.ExecContext(ctx, `
UPDATE inbound_event_subtasks
SET tokens = MAX(COALESCE(tokens, 0), ?), progress = COALESCE(?, progress)
WHERE event_id = ? AND task_id = ?
`, tokens, encoded, eventID, taskID); err != nil {
		return fmt.Errorf("save inbound event subtask progress: %w", err)
	}
	return nil
}

// ErrInboundEventSubtaskNotFound 是要找的后台任务记录不存在。
var ErrInboundEventSubtaskNotFound = errors.New("后台任务记录不存在")

// LoadInboundEventSubtask 取一条后台任务记录，重试时要用它的种类、标题和代码。
func (s *SQLiteStore) LoadInboundEventSubtask(ctx context.Context, eventID, taskID string) (assistant.InboundEventSubtask, error) {
	if s == nil || s.db == nil {
		return assistant.InboundEventSubtask{}, ErrInboundEventSubtaskNotFound
	}
	item, err := scanInboundEventSubtask(s.eventReader().QueryRowContext(ctx, `
SELECT `+inboundEventSubtaskColumns+`
FROM inbound_event_subtasks
WHERE event_id = ? AND task_id = ?
`, strings.TrimSpace(eventID), strings.TrimSpace(taskID)))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.InboundEventSubtask{}, ErrInboundEventSubtaskNotFound
		}
		return assistant.InboundEventSubtask{}, err
	}
	return item, nil
}

// LoadInboundEventMessage 读回入站事件原样的消息，重试后台任务要拿它找回会话和发起人。
// 过了保留期、正文被压缩掉的旧消息返回错误。
func (s *SQLiteStore) LoadInboundEventMessage(ctx context.Context, eventID string) (assistant.MessageEvent, error) {
	var payload string
	if err := s.eventReader().QueryRowContext(ctx, `SELECT COALESCE(payload, '') FROM inbound_events WHERE id = ?`, strings.TrimSpace(eventID)).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.MessageEvent{}, fmt.Errorf("消息 %s 不存在", eventID)
		}
		return assistant.MessageEvent{}, err
	}
	var event assistant.MessageEvent
	if err := json.Unmarshal([]byte(payload), &event); err != nil || (strings.TrimSpace(event.UserID) == "" && strings.TrimSpace(event.GroupID) == "") {
		return assistant.MessageEvent{}, errors.New("这条消息的原文已过保留期，没法再找回会话")
	}
	return event, nil
}
