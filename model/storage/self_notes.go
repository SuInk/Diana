// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import "fmt"

// 旧版自述功能已移除。保留 2026-09-21 引入的建表迁移，兼容期内不改动历史数据。
const selfNoteSchema = `
CREATE TABLE IF NOT EXISTS self_notes (
  id TEXT PRIMARY KEY,
  profile_id TEXT NOT NULL DEFAULT '',
  topic TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  source_session TEXT NOT NULL DEFAULT '',
  source_group_id TEXT NOT NULL DEFAULT '',
  source_message_id TEXT NOT NULL DEFAULT '',
  source_user_id TEXT NOT NULL DEFAULT '',
  source_user_name TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
  supersedes_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK (status IN ('active', 'superseded', 'deleted')),
  editor_user_id TEXT NOT NULL DEFAULT '',
  editor_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_self_notes_active ON self_notes(profile_id, status, created_at);
`

func (s *SQLiteStore) migrateSelfNotes() error {
	if _, err := s.db.Exec(selfNoteSchema); err != nil {
		return fmt.Errorf("create self note schema: %w", err)
	}
	return nil
}
