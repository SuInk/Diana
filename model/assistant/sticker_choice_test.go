// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func writeStickerChoiceFixture(t *testing.T, dir, name string) (string, string) {
	t.Helper()
	body := []byte(name + "-bytes")
	path := filepath.Join(dir, name+".webp")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body)
}

// 线上：模型写 <sticker>蓝发 小女孩 睡觉</sticker>，正文说「群友刚发的就是这张」，抽中的却是另一张。
// 关键词定稿先打回一次，把命中的已标注候选和画面给模型挑；没标注的（画面可能只看过第一帧）
// 不给。只打回一次，不能再续或者写的是短 ID 时直接放行。
func TestStickerKeywordChoiceOffersTaggedCandidatesOnce(t *testing.T) {
	dir := t.TempDir()
	blueHat, blueHatHash := writeStickerChoiceFixture(t, dir, "blue-hat")
	blueBed, blueBedHash := writeStickerChoiceFixture(t, dir, "blue-bed")
	event := MessageEvent{ProfileID: "qq-bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20001", UserID: "u1", SelfID: "bot-1", MessageID: "m1"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: blueHat, ContentSHA256: blueHatHash, Tagged: true, CategoryKnown: true, Tags: []string{"浅蓝发女孩", "惊讶"}, Gist: "浅蓝发小女孩戴着深色帽子，瞪眼张嘴"},
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: blueBed, ContentSHA256: blueBedHash, Description: "蓝发小女孩侧卧睡觉"},
		},
	}
	cfg := BotConfig{ID: "qq-bot", Platform: PlatformOneBotV11, BotAccount: "bot-1", AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return nil, os.ErrInvalid })
	rt.SetMessageHistoryStore(store)

	_, settings, _ := rt.pluginWithSettingsForEvent(stickerPluginID, event)
	tool := newDianaStickerTool(rt, event, settings)
	hook := tool.stickerKeywordChoice()
	if hook == nil {
		t.Fatal("group chat should get the sticker choice hook")
	}
	ctx := context.Background()
	text := "<sticker>蓝发 小女孩 睡觉</sticker>\n正好 群友刚才发的就是这张"
	if decision, err := hook(ctx, agent.FinishCandidate{Text: text, CanContinue: false}); err != nil || decision.Feedback != "" {
		t.Fatalf("forced finalization must pass through: %#v %v", decision, err)
	}
	if decision, err := hook(ctx, agent.FinishCandidate{Text: "<sticker>" + stickerShortID(blueHatHash) + "</sticker>好耶", CanContinue: true}); err != nil || decision.Feedback != "" {
		t.Fatalf("short ID needs no choice: %#v %v", decision, err)
	}
	decision, err := hook(ctx, agent.FinishCandidate{Text: text, CanContinue: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(decision.Feedback, stickerShortID(blueHatHash)) || !strings.Contains(decision.Feedback, "瞪眼张嘴") {
		t.Fatalf("feedback should list the tagged candidate with its picture:\n%s", decision.Feedback)
	}
	id := stickerShortID(blueHatHash)
	if clean, got := parseStickerMarkup("<"+id+"></"+id+">", stickerShortIDs(tool.shownStickerHashes())); clean != "" || got.query != id {
		t.Fatalf("failed to recover ID offered by search: %q %+v", clean, got)
	}
	if strings.Contains(decision.Feedback, stickerShortID(blueBedHash)) {
		t.Fatalf("untagged candidate must not be offered:\n%s", decision.Feedback)
	}
	if decision, err := hook(ctx, agent.FinishCandidate{Text: text, CanContinue: true}); err != nil || decision.Feedback != "" {
		t.Fatalf("choice is offered only once per run: %#v %v", decision, err)
	}
}

func TestStickerKeywordChoiceSkipsQQOfficialPrivateStreams(t *testing.T) {
	rt := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if newDianaStickerTool(rt, MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate}, nil).stickerKeywordChoice() != nil {
		t.Fatal("QQ official private replies stream committed frames and must not be rewritten")
	}
}

func writeGIFFixture(t *testing.T, dir, name string, frames int) (string, string) {
	t.Helper()
	animation := &gif.GIF{}
	palette := color.Palette{color.Black, color.White}
	for i := 0; i < frames; i++ {
		frame := image.NewPaletted(image.Rect(0, 0, 4, 4), palette)
		frame.SetColorIndex(i%4, 0, 1)
		animation.Image = append(animation.Image, frame)
		animation.Delay = append(animation.Delay, 10)
	}
	var body bytes.Buffer
	if err := gif.EncodeAll(&body, animation); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".gif")
	if err := os.WriteFile(path, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body.Bytes())
}

// 动图的聊天摘要以前只按第一帧生成一次，重做多帧标注时不跟着改；现在重做标注会顺手覆盖
// 动图的描述。静态图的描述（往往更详细）不动。
func TestStickerReannotationRefreshesAnimatedDescriptionOnly(t *testing.T) {
	rt, store, _ := newStickerTagQueueRuntime(t, NewPluginManager())
	dir := t.TempDir()
	animated, animatedHash := writeGIFFixture(t, dir, "shake", 3)
	still, stillHash := writeGIFFixture(t, dir, "still", 1)
	ctx := context.Background()
	for _, hash := range []string{animatedHash, stillHash} {
		if err := store.SaveImageDescription(ctx, ImageDescriptionRecord{ContentSHA256: hash, Description: "蓝发人物侧卧在床上睡觉"}); err != nil {
			t.Fatal(err)
		}
	}
	if !animatedGIFFile(animated) || animatedGIFFile(still) {
		t.Fatal("animated GIF detection is wrong")
	}
	rt.saveStickerReannotation(stickerCandidate{Hash: animatedHash, Path: animated}, "蓝发少女趴在床上摇晃", []string{"被玩坏"}, "二次元")
	rt.saveStickerReannotation(stickerCandidate{Hash: stillHash, Path: still}, "蓝发少女趴着", []string{"趴着"}, "二次元")

	if record, _, _ := store.GetImageDescription(ctx, animatedHash); record.Description != "蓝发少女趴在床上摇晃" {
		t.Fatalf("animated description = %q", record.Description)
	}
	if record, _, _ := store.GetImageDescription(ctx, stillHash); record.Description != "蓝发人物侧卧在床上睡觉" {
		t.Fatalf("still description should stay: %q", record.Description)
	}
	if record, ok := store.tagRecord(animatedHash); !ok || record.Version != StickerAnnotationVersion {
		t.Fatalf("tags not saved: %#v", record)
	}
}
