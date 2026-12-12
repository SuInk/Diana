// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"time"
)

// 仅旧库有评估日志，继续按既定日志保留天数清理，不再创建表或记录评估。
func (s *SQLiteStore) PruneRelationshipEvaluations(ctx context.Context, createdBefore time.Time) (int64, error) {
	if s == nil || s.db == nil || createdBefore.IsZero() {
		return 0, nil
	}
	if exists, err := s.hasTable("relationship_evaluations"); err != nil || !exists {
		return 0, err
	}
	cutoff := createdBefore.UTC().UnixNano()
	var deleted int64
	for {
		result, err := s.db.ExecContext(ctx, `DELETE FROM relationship_evaluations WHERE id IN (
SELECT id FROM relationship_evaluations WHERE created_at < ? ORDER BY created_at LIMIT 500)`, cutoff)
		if err != nil {
			return deleted, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += count
		if count < 500 {
			return deleted, nil
		}
	}
}
