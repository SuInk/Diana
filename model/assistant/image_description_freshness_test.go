// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeAnimatedGIFFile(t *testing.T, frames int) (string, string) {
	t.Helper()
	body := syntheticGIF(t, frames)
	path := filepath.Join(t.TempDir(), "sticker.png") // 平台给的扩展名常常不对，按文件头认
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body)
}

// 分镜之前写下的 GIF 描述只看了第一帧，读缓存时当作没有；静态图和分镜之后写的照常用。
func TestLoadImageDescriptionDropsPreStoryboardGIF(t *testing.T) {
	gifPath, _ := writeAnimatedGIFFile(t, 4)
	pngPath, _ := writeRecallImageFixture(t)
	before, after := GIFStoryboardSince-86400, GIFStoryboardSince+86400
	cases := []struct {
		name      string
		updatedAt int64
		segment   MessageSegment
		want      bool
	}{
		{"old gif by cached mime", before, MessageSegment{Type: "image", Data: map[string]string{"cached_mime": "image/gif"}}, false},
		{"old gif sniffed from file", before, MessageSegment{Type: "image", Data: map[string]string{"cached_file": gifPath}}, false},
		{"old static image", before, MessageSegment{Type: "image", Data: map[string]string{"cached_file": pngPath, "cached_mime": "image/png"}}, true},
		{"gif described after storyboard", after, MessageSegment{Type: "image", Data: map[string]string{"cached_mime": "image/gif"}}, true},
		{"unknown timestamp", 0, MessageSegment{Type: "image", Data: map[string]string{"cached_mime": "image/gif"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newRecallImageTestStore()
			store.descriptions["hash"] = ImageDescriptionRecord{ContentSHA256: "hash", Description: "一张方形二次元人物表情图", UpdatedAt: tc.updatedAt}
			record, found, err := loadImageDescription(context.Background(), store, "hash", func() bool { return imageSegmentIsGIF(tc.segment) })
			if err != nil || found != tc.want || (found && record.Description == "") {
				t.Fatalf("found=%v record=%#v err=%v, want found=%v", found, record, err, tc.want)
			}
		})
	}
}

func TestImageSourceIsGIFReadsHeaderOnly(t *testing.T) {
	gifPath, _ := writeAnimatedGIFFile(t, 2)
	pngPath, _ := writeRecallImageFixture(t)
	gifDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(syntheticGIF(t, 2))
	for source, want := range map[string]bool{
		gifPath:                          true,
		"file://" + gifPath:              true,
		pngPath:                          false,
		gifDataURL:                       true,
		"https://example.invalid/a.gif":  false,
		filepath.Join(t.TempDir(), "no"): false,
	} {
		if got := imageSourceIsGIF(source); got != want {
			t.Fatalf("imageSourceIsGIF(%q)=%v, want %v", source, got, want)
		}
	}
}

// 聊天上下文里的「表情包N摘要」不再拿第一帧的旧描述，改成待识别，后台按分镜重写后再用。
func TestHistoryImageLinesSkipPreStoryboardGIFDescription(t *testing.T) {
	runtime, store, _ := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	runtime.historyImageDescBackoff = time.Hour
	gifPath, hash := writeAnimatedGIFFile(t, 4)
	store.descriptions[hash] = ImageDescriptionRecord{ContentSHA256: hash, Description: "一张方形二次元人物表情图", UpdatedAt: GIFStoryboardSince - 86400}
	segment := MessageSegment{Type: "image", Data: map[string]string{"cached_file": gifPath, "cached_mime": "image/gif", imageContentSHA256Key: hash}}

	lines := strings.Join(runtime.historyImageSegmentDescriptions(context.Background(), []MessageSegment{segment}, 0), "\n")
	if strings.Contains(lines, "方形二次元") {
		t.Fatalf("history lines reused the first-frame description: %q", lines)
	}
}

// 后台队列遇到分镜之前的 GIF 描述要重新识别、覆盖写回，而不是当作已有描述跳过。
func TestHistoryImageDescriptionRedescribesPreStoryboardGIF(t *testing.T) {
	runtime, store, provider := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	gifPath, hash := writeAnimatedGIFFile(t, 4)
	stale := "一张方形二次元人物表情图"
	store.descriptions[hash] = ImageDescriptionRecord{ContentSHA256: hash, Description: stale, UpdatedAt: GIFStoryboardSince - 86400}
	event := MessageEvent{
		Kind: EventKindGroup, ProfileID: "qq", GroupID: "12345", UserID: "23456", MessageID: "gif", Time: time.Now().Unix(),
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": gifPath, imageContentSHA256Key: hash, "sub_type": "1", "summary": "[动画表情]"}}},
	}

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 2*time.Second, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.descriptions[hash].Description != stale
	})
	if calls := provider.snapshot(); len(calls) != 1 {
		t.Fatalf("vision calls=%d, want one re-description", len(calls))
	}
}

// 静态图的旧描述照旧命中，不为它多花一次识图。
func TestHistoryImageDescriptionKeepsOldStaticDescription(t *testing.T) {
	runtime, store, provider := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	event, hash := stickerQueueEvent(t, "png", map[string]string{"sub_type": "0", "summary": "[图片]"})
	store.descriptions[hash] = ImageDescriptionRecord{ContentSHA256: hash, Description: "监控截图", UpdatedAt: GIFStoryboardSince - 86400}

	done := runtime.enqueueHistoryImageDescriptionsWithPolicy(event, true, true)
	for _, ch := range done {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("description job did not finish")
		}
	}
	if calls := provider.snapshot(); len(calls) != 0 {
		t.Fatalf("vision calls=%d, want the cached static description reused", len(calls))
	}
}
