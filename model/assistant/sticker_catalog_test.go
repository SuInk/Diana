// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStickerShortIDRoundTrip(t *testing.T) {
	hash := imageBytesSHA256([]byte("diana-happy-sticker"))
	shortID := stickerShortID(hash)
	if !strings.HasPrefix(shortID, "s_") || len(shortID) != 7 {
		t.Fatalf("unexpected shortID %q", shortID)
	}
	if stickerShortID(strings.ToUpper(hash)) != shortID {
		t.Fatal("short ID should not depend on hash letter case")
	}
	parsed, ok := parseStickerShortID(" " + strings.ToUpper(shortID) + " ")
	if !ok || parsed != shortID {
		t.Fatalf("parseStickerShortID(%q) = (%q, %v), want (%q, true)", shortID, parsed, ok, shortID)
	}
	for _, invalid := range []string{"", "开心 得意", "s_1234", "s_123456", "s_12-45", "st_1037a0c9", "u_k3f9a"} {
		if _, ok := parseStickerShortID(invalid); ok {
			t.Fatalf("expected %q to fail short ID parsing", invalid)
		}
	}
	if stickerShortID("not-a-hash") != "" {
		t.Fatal("invalid hash should not get a short ID")
	}
}

// collidingStickerBodies 找两段内容不同、短 ID 相同的图片字节（5 位 base36 按生日悖论约几千次就撞）。
func collidingStickerBodies(t *testing.T) ([]byte, []byte) {
	t.Helper()
	seen := map[string][]byte{}
	for i := 0; i < 1_000_000; i++ {
		body := []byte(fmt.Sprintf("sticker-collision-%d", i))
		id := stickerShortID(imageBytesSHA256(body))
		if prev, ok := seen[id]; ok {
			return prev, body
		}
		seen[id] = body
	}
	t.Fatal("no short ID collision found")
	return nil, nil
}

func TestPrepareByShortIDPrefersShownStickerOnCollision(t *testing.T) {
	hiddenBody, shownBody := collidingStickerBodies(t)
	dir := t.TempDir()
	hiddenPath, shownPath := filepath.Join(dir, "hidden.webp"), filepath.Join(dir, "shown.webp")
	for path, body := range map[string][]byte{hiddenPath: hiddenBody, shownPath: shownBody} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hiddenHash, shownHash := imageBytesSHA256(hiddenBody), imageBytesSHA256(shownBody)
	event := MessageEvent{ProfileID: "tg-bot", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100777", UserID: "user-1", SelfID: "bot-999", MessageID: "40"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: hiddenPath, ContentSHA256: hiddenHash, Tagged: true, Tags: []string{"无语"}},
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: shownPath, ContentSHA256: shownHash, Tagged: true, Tags: []string{"憋笑"}},
		},
	}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, BotAccount: "bot-999", AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return nil, os.ErrInvalid
	})
	rt.SetMessageHistoryStore(store)
	// 只有 shown 那张以群友贴纸的形式出现在近期消息里，模型看到的短 ID 指的是它。
	rt.history[sessionKey(event)] = append(rt.history[sessionKey(event)], MessageEvent{
		ProfileID: "tg-bot", Kind: EventKindGroup, GroupID: event.GroupID, UserID: "user-1", MessageID: "39",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"sub_type": "1", "summary": "[憋笑]", imageContentSHA256Key: shownHash}}},
	})
	cand, err := newDianaStickerTool(rt, event, nil).prepareByShortID(context.Background(), stickerShortID(shownHash))
	if err != nil || cand == nil || cand.Hash != shownHash {
		t.Fatalf("expected the shown sticker on a short ID collision, got cand=%#v err=%v", cand, err)
	}
}

func TestStickerCatalogPromptFreezesAndSkipsMissingFiles(t *testing.T) {
	dir := t.TempDir()
	happyPath := filepath.Join(dir, "happy.webp")
	if err := os.WriteFile(happyPath, []byte("happy-webp"), 0o600); err != nil {
		t.Fatal(err)
	}
	happyHash := imageBytesSHA256([]byte("happy-webp"))
	missingHash := imageBytesSHA256([]byte("missing-webp"))
	event := MessageEvent{
		ProfileID: "tg-bot",
		Platform:  PlatformTelegram,
		Kind:      EventKindGroup,
		GroupID:   "-100777",
		UserID:    "42",
		MessageID: "10",
	}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{
				Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
				Path: happyPath, ContentSHA256: happyHash, Tagged: true,
				Tags: []string{"开心", "得意"}, Gist: "叉腰大笑",
			},
			{
				Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
				Path: filepath.Join(dir, "gone.webp"), ContentSHA256: missingHash, Tagged: true,
				Tags: []string{"无语"}, Gist: "不存在的文件",
			},
		},
	}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	rt.SetMessageHistoryStore(store)

	first := rt.stickerCatalogPrompt(event, cfg)
	if !strings.Contains(first, stickerShortID(happyHash)) || !strings.Contains(first, "开心/得意") {
		t.Fatalf("catalog missing valid sticker: %s", first)
	}
	if strings.Contains(first, "叉腰大笑") {
		t.Fatalf("catalog should list only ID and tags, not the picture description: %s", first)
	}
	if strings.Contains(first, stickerShortID(missingHash)) {
		t.Fatalf("catalog should skip missing local file: %s", first)
	}

	// 改底层资产库后，缓存期内应保持冻结不变以保前缀缓存。
	store.assets = nil
	second := rt.stickerCatalogPrompt(event, cfg)
	if second != first {
		t.Fatalf("expected cached catalog to stay frozen, got %q != %q", second, first)
	}
}

func TestPrepareByShortIDBypassesLLMAndRespectsBotNoRepeat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "smug.webp")
	body := []byte("smug-webp-bytes")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	hash := imageBytesSHA256(body)
	shortID := stickerShortID(hash)

	event := MessageEvent{
		ProfileID: "tg-bot",
		Platform:  PlatformTelegram,
		Kind:      EventKindGroup,
		GroupID:   "-100888",
		UserID:    "user-1",
		SelfID:    "bot-999",
		MessageID: "20",
	}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{{
			Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
			Path: path, ContentSHA256: hash, Tagged: true,
			Tags: []string{"得意"}, Gist: "叉腰",
		}},
	}
	// LLM provider 返回错误：验证 prepareByShortID 零模型调用、零延迟直发。
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, BotAccount: "bot-999", AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return nil, os.ErrInvalid
	})
	rt.SetMessageHistoryStore(store)

	// 群友刚发过这张贴纸：应出现在 recentPeerStickersPrompt 里，且机器人被允许回敬同一张。
	peerMsg := MessageEvent{
		ProfileID: "tg-bot", Kind: EventKindGroup, GroupID: event.GroupID,
		UserID: "user-1", MessageID: "19",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"sub_type": "1", "summary": "[得意]", "description": "叉腰得意笑",
			imageContentSHA256Key: hash,
		}}},
	}
	rt.history[sessionKey(event)] = append(rt.history[sessionKey(event)], peerMsg)
	peerPrompt := rt.recentPeerStickersPrompt(event, cfg)
	if !strings.Contains(peerPrompt, shortID) {
		t.Fatalf("expected peer sticker %s in recentPeerStickersPrompt, got %q", shortID, peerPrompt)
	}

	tool := newDianaStickerTool(rt, event, nil)
	cand, err := tool.prepareBestMatch(context.Background(), shortID)
	if err != nil || cand == nil || cand.Hash != hash {
		t.Fatalf("expected short ID to echo peer sticker without LLM, got cand=%#v err=%v", cand, err)
	}

	// 机器人自己刚发过这张贴纸后，短期内不再重复发同一张。
	botMsg := MessageEvent{
		ProfileID: "tg-bot", Kind: EventKindGroup, GroupID: event.GroupID,
		UserID: "bot-999", SelfID: "bot-999", MessageID: "21",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"sub_type": "1", "summary": "[得意]",
			imageContentSHA256Key: hash,
		}}},
	}
	rt.history[sessionKey(event)] = append(rt.history[sessionKey(event)], botMsg)
	cand2, err2 := tool.prepareBestMatch(context.Background(), shortID)
	if err2 != nil || cand2 != nil {
		t.Fatalf("expected recent bot sticker to be suppressed, got cand=%#v err=%v", cand2, err2)
	}
}

func TestMidTurnStickerToolSendsByShortIDWithoutSearch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cheer.webp")
	body := []byte("cheer-webp-bytes")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	hash := imageBytesSHA256(body)
	shortID := stickerShortID(hash)

	event := MessageEvent{
		ProfileID: "tg-bot",
		Platform:  PlatformTelegram,
		Kind:      EventKindGroup,
		GroupID:   "-100889",
		UserID:    "user-1",
		SelfID:    "bot-999",
		MessageID: "30",
	}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{{
			Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID,
			Path: path, ContentSHA256: hash, Tagged: true,
			Tags: []string{"开心"}, Gist: "欢呼",
		}},
	}
	channel := &recordingChannel{}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, BotAccount: "bot-999", AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return nil, os.ErrInvalid
	})
	rt.SetMessageHistoryStore(store)

	tool := newDianaStickerTool(rt, event, nil)
	out, err := tool.Run(context.Background(), map[string]any{
		"operation":  "send",
		"sticker_id": shortID,
	})
	if err != nil {
		t.Fatalf("mid-turn sticker send by short ID failed: %v", err)
	}
	if !strings.Contains(out, `"action":"sent"`) {
		t.Fatalf("expected sent action, got %s", out)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 || sentStickerPath(sent[0]) != path {
		t.Fatalf("expected sticker delivered immediately mid-turn, got %#v", sent)
	}
}
