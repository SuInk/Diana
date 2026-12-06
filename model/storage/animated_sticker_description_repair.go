// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// 动图表情包的图片描述（聊天里的「表情包N摘要」）按哈希只生成一次。动图改成多帧分镜识图
// 之前生成的那批只看了第一帧，之后表情包标签按多帧重做了，描述却一直没动：线上一张趴在床上
// 摇晃的 GIF 在标签里写对了，聊天摘要还是「侧卧睡觉」，群友说「并非睡觉」它也不信。
// 这里一次性修掉存量：有多帧标注的直接换成标注简介；没有的删掉描述，下次出现时按多帧重新识别。
// 之后重做标注会顺手覆盖描述，见 assistant.Runtime.saveStickerReannotation。
const animatedStickerDescriptionRepairKey = "storage.image_descriptions.animated_sticker_repaired.v1"

// animatedStickerStoryboardSince 是动图改按多帧分镜识图的那次提交时间（2026-09-28，1ec1a613），
// 早于它更新的动图描述都只看了第一帧。
const animatedStickerStoryboardSince int64 = 1790526756

// RepairAnimatedStickerDescriptions 修正多帧识图之前留下的动图表情包描述，返回改写行数和删除行数。
// 只跑一次，完成标记写进 app_state。
func (s *SQLiteStore) RepairAnimatedStickerDescriptions(ctx context.Context) (int, int, error) {
	if s == nil || s.db == nil {
		return 0, 0, nil
	}
	var repaired bool
	if found, err := s.loadJSON(ctx, animatedStickerDescriptionRepairKey, &repaired); err != nil {
		return 0, 0, err
	} else if found && repaired {
		return 0, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	stale := `SELECT DISTINCT d.content_sha256 FROM image_descriptions d
JOIN sticker_assets a ON a.content_sha256 = d.content_sha256
WHERE a.cached_mime = 'image/gif' AND d.updated_at < ?`
	result, err := tx.ExecContext(ctx, `
UPDATE image_descriptions
SET description = (SELECT TRIM(t.gist) FROM sticker_tags t WHERE t.content_sha256 = image_descriptions.content_sha256),
    updated_at = ?
WHERE content_sha256 IN (`+stale+`)
  AND EXISTS (SELECT 1 FROM sticker_tags t WHERE t.content_sha256 = image_descriptions.content_sha256
              AND t.version = ? AND TRIM(t.gist) <> '')`,
		time.Now().Unix(), animatedStickerStoryboardSince, assistant.StickerAnnotationVersion)
	if err != nil {
		return 0, 0, fmt.Errorf("rewrite animated sticker descriptions: %w", err)
	}
	rewritten, _ := result.RowsAffected()
	// 上一步改写过的 updated_at 已经是现在，这里只剩没有多帧标注的。
	result, err = tx.ExecContext(ctx, `DELETE FROM image_descriptions WHERE content_sha256 IN (`+stale+`)`, animatedStickerStoryboardSince)
	if err != nil {
		return 0, 0, fmt.Errorf("delete stale animated sticker descriptions: %w", err)
	}
	deleted, _ := result.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	if err := s.saveJSON(ctx, animatedStickerDescriptionRepairKey, true); err != nil {
		return int(rewritten), int(deleted), err
	}
	return int(rewritten), int(deleted), nil
}
