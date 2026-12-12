// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (s *stickerTagQueueStore) GetStickerGist(_ context.Context, hash string) (string, bool, error) {
	record, ok := s.tagRecord(hash)
	if !ok || strings.TrimSpace(record.Gist) == "" {
		return "", false, nil
	}
	return strings.TrimSpace(record.Gist), true, nil
}

func (s *stickerTagQueueStore) setDescription(hash, description string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.descriptions[hash] = ImageDescriptionRecord{ContentSHA256: hash, Description: description, Source: "vision", Version: recallImageDescriptionVersion}
}

func (s *stickerTagQueueStore) description(hash string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.descriptions[hash].Description
}

// 通用识图给表情包写的是画面细节，一张两三百字。
var longStickerDescription = "这是一张Q版动漫风格的贴纸插画。" + strings.Repeat("画中主角是一位猫耳长发的小女孩，脸颊带有粉色腮红，整体带一圈黑色描边。", 6)

// 别人发的表情包在聊天记录里优先写标注简介；没标注过的照旧给通用描述全文；
// 普通图片的描述照旧给全文。
func TestHistoryStickerPrefersGistOverGenericDescription(t *testing.T) {
	runtime, store, _ := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	ctx := context.Background()
	taggedHash, untaggedHash, imageHash := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	tagged, _ := stickerQueueEvent(t, "tagged", map[string]string{"sub_type": "telegram_sticker", "summary": "💖", imageContentSHA256Key: taggedHash})
	untagged, _ := stickerQueueEvent(t, "untagged", map[string]string{"sub_type": "telegram_sticker", "summary": "😴", imageContentSHA256Key: untaggedHash})
	image, _ := stickerQueueEvent(t, "image", map[string]string{imageContentSHA256Key: imageHash})
	store.setDescription(taggedHash, longStickerDescription)
	store.setDescription(untaggedHash, longStickerDescription)
	store.setDescription(imageHash, longStickerDescription)
	store.tags[taggedHash] = StickerTagRecord{ContentSHA256: taggedHash, Gist: "迷迷糊糊地道早安，慵懒可爱"}

	if got := runtime.historyImageCachedSegmentDescriptions(ctx, tagged.Segments); len(got) != 1 || got[0] != "<sticker>迷迷糊糊地道早安，慵懒可爱</sticker>" {
		t.Fatalf("tagged sticker = %q", got)
	}
	if got := runtime.historyImageCachedSegmentDescriptions(ctx, untagged.Segments); len(got) != 1 || got[0] != "<sticker>"+compactRecallImageDescription(longStickerDescription)+"</sticker>" {
		t.Fatalf("untagged sticker should keep the full generic description: %q", got)
	}
	if got := runtime.historyImageCachedSegmentDescriptions(ctx, image.Segments); len(got) != 1 || !strings.Contains(got[0], longStickerDescription) {
		t.Fatalf("ordinary image should keep the full description: %q", got)
	}
}

// 早有通用描述、没标注过的表情包，后台识图补一次表情包标注，通用描述不动；
// 已经标注过的不再调模型，表情包插件关掉时也不补。
func TestHistoryImageDescriptionBackfillsStickerGist(t *testing.T) {
	runtime, store, provider := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	event, hash := stickerQueueEvent(t, "old-sticker", map[string]string{"sub_type": "1", "summary": "[动画表情]"})
	store.setDescription(hash, longStickerDescription)

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 2*time.Second, func() bool { _, ok := store.tagRecord(hash); return ok })

	if record, _ := store.tagRecord(hash); record.Gist != "摊手表示无所谓，带点阴阳怪气。" || strings.Join(record.Tags, "、") != "无所谓、摊手、阴阳怪气" {
		t.Fatalf("backfilled tags = %#v", record)
	}
	if got := store.description(hash); got != longStickerDescription {
		t.Fatalf("generic description changed to %q", got)
	}
	if systems := provider.snapshot(); len(systems) != 1 || !strings.Contains(systems[0], promptStickerSystemSpec.Default) {
		t.Fatalf("vision calls=%q, want one sticker annotation", systems)
	}

	again, againStore, againProvider := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	againStore.setDescription(hash, longStickerDescription)
	againStore.tags[hash] = StickerTagRecord{ContentSHA256: hash, Gist: "早就标过"}
	if err := again.describeHistoryImageJob(context.Background(), &historyImageDescJob{hash: hash, source: event.Segments[0].Data["cached_file"], event: event, indexEvent: event, sticker: true}); err != nil {
		t.Fatal(err)
	}
	if systems := againProvider.snapshot(); len(systems) != 0 {
		t.Fatalf("tagged sticker should not call vision again: %q", systems)
	}

	disabled := NewDefaultPluginManager()
	if _, err := disabled.SetEnabledForProfile(stickerPluginID, "qq", false); err != nil {
		t.Fatal(err)
	}
	off, offStore, offProvider := newStickerTagQueueRuntime(t, disabled)
	offStore.setDescription(hash, longStickerDescription)
	if err := off.describeHistoryImageJob(context.Background(), &historyImageDescJob{hash: hash, source: event.Segments[0].Data["cached_file"], event: event, indexEvent: event, sticker: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := offStore.tagRecord(hash); ok || len(offProvider.snapshot()) != 0 {
		t.Fatalf("sticker plugin disabled should not annotate: calls=%q", offProvider.snapshot())
	}
}
