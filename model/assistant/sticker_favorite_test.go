// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStickerFavoritesOnlyKeepsImportedAssets(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) (string, string) {
		path := dir + "/" + name
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path, imageBytesSHA256(body)
	}
	chatPath, chatHash := write("chat.gif", []byte("chat"))
	favPath, favHash := write("fav.gif", []byte("fav"))
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot", GroupID: "g", UserID: "u", MessageID: "request"}
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g", MessageID: "m1", EventTime: 2, Summary: "开心", Path: chatPath, ContentSHA256: chatHash},
		// 同一张图在本会话和收藏里各有一条：会话那条排在前面，也不能把收藏那条去重掉。
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g", MessageID: "m2", EventTime: 3, Summary: "开心", Path: favPath, ContentSHA256: favHash},
		{Session: StickerImportSession("bot"), Kind: StickerImportKind, EventTime: 1, Summary: "开心", Path: favPath, ContentSHA256: favHash},
	}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)

	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingFavoritesOnly: true})
	candidates, err := tool.candidates(context.Background(), "开心")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Hash != favHash || !candidates[0].Imported {
		t.Fatalf("candidates = %#v", candidates)
	}
	if store.query.ShareGroups || store.query.SharePrivate {
		t.Fatalf("只发收藏时不该读别的会话: %#v", store.query)
	}

	tool = newDianaStickerTool(runtime, event, SettingValues{})
	candidates, err = tool.candidates(context.Background(), "开心")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("默认应照常用聊天收录的图: %#v", candidates)
	}
}

type stickerFavoriteTestStore struct {
	*memoryMessageHistoryStore
	saved map[string]StickerFavorite
}

func (s *stickerFavoriteTestStore) FavoriteStickerAsset(_ context.Context, profileID string, favorite StickerFavorite) (bool, error) {
	key := profileID + "/" + favorite.Hash
	if _, ok := s.saved[key]; ok {
		return false, nil
	}
	s.saved[key] = favorite
	return true, nil
}

func stickerFavoriteTestPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStickerFavoriteCommandSavesQuotedImage(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", t.TempDir())
	store := &stickerFavoriteTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), saved: map[string]StickerFavorite{}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	body := stickerFavoriteTestPNG(t)
	hash := imageBytesSHA256(body)
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot", GroupID: "20001", UserID: "10001", Quoted: &QuotedMessage{
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[好耶]", "url": "base64://" + base64.StdEncoding.EncodeToString(body)}}},
	}}

	reply := runOwnerStickerFavorite(context.Background(), runtime, event)
	if !strings.Contains(reply, "已收藏 1 张") {
		t.Fatalf("reply = %q", reply)
	}
	saved, ok := store.saved["bot/"+hash]
	if !ok || saved.Summary != "好耶" || saved.MIME != "image/png" {
		t.Fatalf("saved = %#v", store.saved)
	}
	if got, err := os.ReadFile(saved.Path); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("原图没落盘: %v", err)
	}
	if reply := runOwnerStickerFavorite(context.Background(), runtime, event); !strings.Contains(reply, "已经在收藏里") {
		t.Fatalf("second reply = %q", reply)
	}
	event.Quoted = nil
	if reply := runOwnerStickerFavorite(context.Background(), runtime, event); !strings.Contains(reply, "请回复要收藏的") {
		t.Fatalf("no quote reply = %q", reply)
	}
}

func TestStickerFavoriteToolChecksOwner(t *testing.T) {
	store := &stickerFavoriteTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), saved: map[string]StickerFavorite{}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := &dianaStickerFavoriteTool{runtime: runtime, event: MessageEvent{Kind: EventKindGroup, ProfileID: "bot", GroupID: "20001", UserID: "30001"}}
	if _, err := tool.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "主人") {
		t.Fatalf("non-owner err = %v", err)
	}
}

func TestStickerFavoritesOnlyIncludesJudgedFitStickers(t *testing.T) {
	dir := t.TempDir()
	fitPath, fitHash := writeStickerPersonaFixture(t, dir, "fit")
	unfitPath, unfitHash := writeStickerPersonaFixture(t, dir, "unfit")
	freshPath, freshHash := writeStickerPersonaFixture(t, dir, "fresh")
	event := MessageEvent{ProfileID: "bot", Kind: EventKindGroup, GroupID: "g1", UserID: "u", MessageID: "m"}
	store := &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
			// 合标准的图在别的群收的：自动收藏要跨会话读。
			{Session: "bot:group:g2", Kind: EventKindGroup, GroupID: "g2", Summary: "开心", Path: fitPath, ContentSHA256: fitHash},
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g1", Summary: "开心", Path: unfitPath, ContentSHA256: unfitHash},
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g1", Summary: "开心", Path: freshPath, ContentSHA256: freshHash},
		}},
		verdicts: map[string]bool{fitHash: true, unfitHash: false},
	}
	runtime := NewRuntime(BotConfig{ID: "bot"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)

	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingFavoritesOnly: true, stickerSettingStandardFilter: true})
	candidates, err := tool.candidates(context.Background(), "开心")
	if err != nil {
		t.Fatal(err)
	}
	if got := stickerCandidateHashes(candidates); len(got) != 1 || !got[fitHash] {
		t.Fatalf("candidates = %v, want only the judged-fit sticker (unjudged waits for the sweep)", got)
	}
	if !store.query.ShareGroups {
		t.Fatalf("auto favorites must read shared scopes: %#v", store.query)
	}
}

// stickerSweepTestStore 在补判测试的存储上加「列出没判过的」。
type stickerSweepTestStore struct {
	*stickerPersonaTestStore
}

func (s stickerSweepTestStore) ListUnjudgedStickerAssets(_ context.Context, profileID, _ string, limit int) ([]StickerStandardSubject, error) {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	var out []StickerStandardSubject
	for _, asset := range s.assets {
		if _, judged := s.verdicts[asset.ContentSHA256]; judged || asset.ProfileID != profileID || len(out) >= limit {
			continue
		}
		out = append(out, StickerStandardSubject{Hash: asset.ContentSHA256, Path: asset.Path})
	}
	return out, nil
}

func TestStickerStandardSweepJudgesWholeLibrary(t *testing.T) {
	dir := t.TempDir()
	firstPath, firstHash := writeStickerPersonaFixture(t, dir, "first")
	secondPath, secondHash := writeStickerPersonaFixture(t, dir, "second")
	goneHash := imageBytesSHA256([]byte("gone"))
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10088", UserID: "u", MessageID: "m"}
	persona := &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
			{ProfileID: "bot", Path: firstPath, ContentSHA256: firstHash},
			{ProfileID: "bot", Path: secondPath, ContentSHA256: secondHash},
			// 文件已经被清掉的旧图：记成不合标准，不再排在补判队列里。
			{ProfileID: "bot", Path: dir + "/gone.png", ContentSHA256: goneHash},
			// 别的机器人的图不归这一份补判。
			{ProfileID: "other", Path: firstPath, ContentSHA256: imageBytesSHA256([]byte("other"))},
		}},
		verdicts: map[string]bool{},
	}
	vision := &stickerStandardVision{verdict: "否：截图不是表情包"}
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(stickerPluginID, map[string]any{stickerSettingStandardFilter: true}); err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, plugins, nil, nil, nil, func() (LLMProvider, error) { return vision, nil })
	rt.SetMessageHistoryStore(stickerSweepTestStore{persona})
	_, settings, _ := rt.pluginWithSettingsForEvent(stickerPluginID, event)

	rt.startStickerStandardSweep(event, settings)
	rt.startStickerStandardSweep(event, settings) // 已经在跑，不另起一份。
	waitForCondition(t, 30*time.Second, func() bool {
		_, first := persona.verdictSnapshot(firstHash)
		_, second := persona.verdictSnapshot(secondHash)
		_, gone := persona.verdictSnapshot(goneHash)
		return first && second && gone
	})
	for _, hash := range []string{firstHash, secondHash, goneHash} {
		if fit, _ := persona.verdictSnapshot(hash); fit {
			t.Fatalf("verdict for %s should be unfit", hash)
		}
	}
	if calls, _ := vision.snapshot(); calls != 2 {
		t.Fatalf("vision calls = %d, want one per readable unjudged sticker", calls)
	}
	if _, judged := persona.verdictSnapshot(imageBytesSHA256([]byte("other"))); judged {
		t.Fatal("another bot's sticker was judged")
	}
}

// stickerEvictTestStore 记下动态收录移出了哪些图。
type stickerEvictTestStore struct {
	*stickerPersonaTestStore
	evictMu sync.Mutex
	evicted []string
}

func (s *stickerEvictTestStore) EvictStickerAsset(_ context.Context, hash, profileID string) (int, error) {
	s.evictMu.Lock()
	defer s.evictMu.Unlock()
	s.evicted = append(s.evicted, profileID+"/"+hash)
	return 1, nil
}

func (s *stickerEvictTestStore) evictedSnapshot() []string {
	s.evictMu.Lock()
	defer s.evictMu.Unlock()
	return append([]string(nil), s.evicted...)
}

func TestStickerDynamicAdmissionEvictsUnfitStickers(t *testing.T) {
	judgedUnfit := imageBytesSHA256([]byte("judged-unfit"))
	judgedFit := imageBytesSHA256([]byte("judged-fit"))
	event := MessageEvent{ProfileID: "bot", Kind: EventKindGroup, GroupID: "g1", UserID: "u", MessageID: "m"}
	store := &stickerEvictTestStore{stickerPersonaTestStore: &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}},
		verdicts:              map[string]bool{judgedUnfit: false, judgedFit: true},
	}}
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(stickerPluginID, map[string]any{stickerSettingStandardFilter: true}); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(BotConfig{ID: "bot"}.WithDefaults(), &recordingChannel{}, plugins, nil, nil, nil, nil)
	rt.SetMessageHistoryStore(store)
	_, settings, _ := rt.pluginWithSettingsForEvent(stickerPluginID, event)

	// 收到一条带两张表情包的消息：以前判过不合格的那张马上移出，合格的留着。
	event.Segments = []MessageSegment{
		{Type: "image", Data: map[string]string{"sub_type": "1", imageContentSHA256Key: judgedUnfit}},
		{Type: "image", Data: map[string]string{"sub_type": "1", imageContentSHA256Key: judgedFit}},
	}
	rt.admitStickersByStandard(context.Background(), event, settings)
	if got := store.evictedSnapshot(); len(got) != 1 || got[0] != "bot/"+judgedUnfit {
		t.Fatalf("evicted on receipt = %v", got)
	}

	// 新判出不合格：存判定的同时移出。
	fresh := imageBytesSHA256([]byte("fresh-unfit"))
	rt.saveStickerStandardVerdict(event, fresh, false, "糊")
	if got := store.evictedSnapshot(); len(got) != 2 || got[1] != "bot/"+fresh {
		t.Fatalf("evicted on verdict = %v", got)
	}
	rt.saveStickerStandardVerdict(event, imageBytesSHA256([]byte("fresh-fit")), true, "")
	if got := store.evictedSnapshot(); len(got) != 2 {
		t.Fatalf("fit sticker must stay: %v", got)
	}

	// 没开按标准筛时收录照旧，什么都不移。
	rt.admitStickersByStandard(context.Background(), event, SettingValues{})
	if got := store.evictedSnapshot(); len(got) != 2 {
		t.Fatalf("standard filter off must not evict: %v", got)
	}
}
