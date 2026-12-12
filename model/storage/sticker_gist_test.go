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

// 标注过的表情包取得到简介；没标注、简介为空、哈希不合法的都算没有。
func TestGetStickerGist(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	tagged, empty, missing := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	if err := store.SaveStickerTags(ctx, assistant.StickerTagRecord{ContentSHA256: tagged, Gist: " 摊手表示无所谓 ", Tags: []string{"无所谓"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveStickerTags(ctx, assistant.StickerTagRecord{ContentSHA256: empty}); err != nil {
		t.Fatal(err)
	}

	if gist, found, err := store.GetStickerGist(ctx, strings.ToUpper(tagged)); err != nil || !found || gist != "摊手表示无所谓" {
		t.Fatalf("tagged gist=%q found=%v err=%v", gist, found, err)
	}
	for _, hash := range []string{empty, missing, "not-a-hash"} {
		if gist, found, err := store.GetStickerGist(ctx, hash); err != nil || found || gist != "" {
			t.Fatalf("%s gist=%q found=%v err=%v, want none", hash, gist, found, err)
		}
	}
}
