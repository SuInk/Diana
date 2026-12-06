// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 多帧识图之前的动图描述：有多帧标注的换成标注简介，没有的删掉等重新识别；
// 之后更新的动图描述和静态图描述都不动，修复只跑一次。
func TestRepairAnimatedStickerDescriptions(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	hash := func(c string) string { return strings.Repeat(c, 64) }
	tagged, untagged, fresh, still := hash("a"), hash("b"), hash("c"), hash("d")
	old := animatedStickerStoryboardSince - 1000
	for _, row := range []struct {
		hash, mime  string
		description string
		updated     int64
	}{
		{tagged, "image/gif", "蓝发人物侧卧睡觉", old},
		{untagged, "image/gif", "第一帧像在挥手", old},
		{fresh, "image/gif", "多帧看过的描述", animatedStickerStoryboardSince + 1000},
		{still, "image/png", "静态图描述", old},
	} {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO image_descriptions (content_sha256, description, source_session, source_message_id, source, version, created_at, updated_at) VALUES (?, ?, '', '', 'vision', 'recall-image-v1', ?, ?)`, row.hash, row.description, row.updated, row.updated); err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `INSERT INTO sticker_assets (session, content_sha256, kind, event_time, segment_index, cached_file, cached_mime, updated_at) VALUES ('s', ?, 'group', 1, 0, '/tmp/x', ?, '2026-01-01')`, row.hash, row.mime); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveStickerTags(ctx, assistant.StickerTagRecord{ContentSHA256: tagged, Gist: "蓝发少女趴在床上摇晃", Version: assistant.StickerAnnotationVersion}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveStickerTags(ctx, assistant.StickerTagRecord{ContentSHA256: untagged, Gist: "旧版只看第一帧的标注"}); err != nil {
		t.Fatal(err)
	}

	rewritten, deleted, err := store.RepairAnimatedStickerDescriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rewritten != 1 || deleted != 1 {
		t.Fatalf("rewritten=%d deleted=%d, want 1/1", rewritten, deleted)
	}
	if record, ok, _ := store.GetImageDescription(ctx, tagged); !ok || record.Description != "蓝发少女趴在床上摇晃" {
		t.Fatalf("tagged gif = %#v ok=%v", record, ok)
	}
	if _, ok, _ := store.GetImageDescription(ctx, untagged); ok {
		t.Fatal("stale gif description without frames annotation should be deleted")
	}
	for c, want := range map[string]string{fresh: "多帧看过的描述", still: "静态图描述"} {
		if record, ok, _ := store.GetImageDescription(ctx, c); !ok || record.Description != want {
			t.Fatalf("%s… changed: %#v", c[:4], record)
		}
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE image_descriptions SET updated_at = ? WHERE content_sha256 = ?`, old, fresh); err != nil {
		t.Fatal(err)
	}
	if rewritten, deleted, err := store.RepairAnimatedStickerDescriptions(ctx); err != nil || rewritten+deleted != 0 {
		t.Fatalf("repair must run once: %d/%d %v", rewritten, deleted, err)
	}
}
