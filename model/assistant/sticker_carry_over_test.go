// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestCarryOverSkipsStickerOnlyMessages(t *testing.T) {
	wake := MessageEvent{
		Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "10001", GroupID: "20001",
		UserID: "10002", SenderName: "Alice", MessageID: "m-wake", Time: 1700000120,
		RawMessage: "[CQ:at,qq=10001]",
		Segments:   []MessageSegment{{Type: "at", Data: map[string]string{"qq": "10001"}}},
		ToMe:       true,
	}
	sticker := MessageEvent{
		Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "10001", GroupID: "20001",
		UserID: "10002", SenderName: "Alice", MessageID: "m-sticker", Time: 1700000000,
		Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{"sub_type": "1", "summary": "[动画表情]"}},
			{Type: "text", Data: map[string]string{"text": "】"}},
		},
	}
	// 纯表情包（带顺手打的标点）不算等你回答的话。
	wake.carryOver, wake.carryOverSet = []MessageEvent{sticker}, true
	if got := pendingEarlierMessagesPrompt(BotConfig{}, wake, nil); got != "" {
		t.Fatalf("纯表情包不该进连发承接：%q", got)
	}

	// 带正文的保留在上下文，群聊不强求逐条回应。
	text := sticker
	text.MessageID = "m-text"
	text.Segments = append(text.Segments, MessageSegment{Type: "text", Data: map[string]string{"text": "还是 403"}})
	wake.carryOver = []MessageEvent{sticker, text}
	got := pendingEarlierMessagesPrompt(BotConfig{}, wake, nil)
	if !strings.Contains(got, "还是 403") || !strings.Contains(got, "指代不明") || strings.Contains(got, "先明确回应") || strings.Contains(got, "m-sticker") {
		t.Fatalf("应只承接带正文的那条：%q", got)
	}

	// 普通图片不是表情包，照旧承接。
	photo := sticker
	photo.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"file": "a.jpg"}}}
	wake.carryOver = []MessageEvent{photo}
	if got := pendingEarlierMessagesPrompt(BotConfig{}, wake, nil); got == "" {
		t.Fatal("普通图片应照旧进连发承接")
	}
}

func TestHistoryImageAndStickerTags(t *testing.T) {
	event := MessageEvent{
		Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "10001", GroupID: "20001",
		UserID: "10002", SenderName: "Alice", MessageID: "m-1", Time: 1700000000,
		Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{"file": "a.jpg"}},
			{Type: "image", Data: map[string]string{"sub_type": "1", "summary": "[动画表情]"}},
		},
	}
	got := agentImageHistoryPromptTextWithDescriptions(event, event.Time, []string{
		"图片1摘要=一张报错截图",
		historyStickerLine("一只猫在叹气"),
	})
	for _, want := range []string{"<image message_id=m-1>一张报错截图</image>", "<sticker message_id=m-1>一只猫在叹气</sticker>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "【媒体") {
		t.Fatalf("只有图片和表情包时不该再写【媒体】：%q", got)
	}

	pending := agentImageHistoryPromptTextWithDescriptions(event, event.Time, []string{
		"图片1摘要=" + historyImageDescriptionPending,
		historyStickerLine(""),
	})
	entry := GroupPromptHistoryEntry{Messages: []llm.Message{{Role: llm.RoleUser, Content: pending}}}
	if !historyEntryImagePending(entry) || !strings.Contains(pending, "<sticker message_id=m-1/>") {
		t.Fatalf("待补描述的图片和表情包应被认出：%q", pending)
	}
	entry.Messages[0].Content = got
	if historyEntryImagePending(entry) {
		t.Fatalf("描述齐全时不该算待补：%q", got)
	}
}
