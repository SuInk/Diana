// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestSplitStickerStandard(t *testing.T) {
	for _, tc := range []struct {
		in, rest   string
		fit, found bool
	}{
		{"猫咪偷笑 分类：动物 标签：嘻嘻、偷笑 合标准：否：实拍拉伸太糊", "猫咪偷笑 分类：动物 标签：嘻嘻、偷笑", false, true},
		{"少女偷笑 合标准：是 分类：二次元 标签：嘻嘻", "少女偷笑 分类：二次元 标签：嘻嘻", true, true},
		{"少女偷笑 分类：二次元 标签：嘻嘻 合标准：“是”。", "少女偷笑 分类：二次元 标签：嘻嘻", true, true},
		{"少女偷笑 标签：嘻嘻", "少女偷笑 标签：嘻嘻", false, false},
	} {
		rest, fit, _, found := splitStickerStandard(tc.in)
		if rest != tc.rest || fit != tc.fit || found != tc.found {
			t.Errorf("%q → %q fit=%v found=%v", tc.in, rest, fit, found)
		}
	}
}

type stickerPersonaTestStore struct {
	stickerAssetTestStore
	verdictMu sync.Mutex
	verdicts  map[string]bool
}

func (s *stickerPersonaTestStore) StickerPersonaFit(_ context.Context, _ string, hashes []string) (map[string]bool, error) {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	out := map[string]bool{}
	for _, hash := range hashes {
		if fit, ok := s.verdicts[hash]; ok {
			out[hash] = fit
		}
	}
	return out, nil
}

func (s *stickerPersonaTestStore) SaveStickerPersonaFit(_ context.Context, _ string, hash string, fit bool, _ string) error {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	s.verdicts[hash] = fit
	return nil
}

func (s *stickerPersonaTestStore) verdictSnapshot(hash string) (fit, ok bool) {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	fit, ok = s.verdicts[hash]
	return fit, ok
}

// stickerStandardVision 是假的识图模型：回一份固定标注，开了筛选时按 verdict 带上判定；
// 记下看了几次图、最后一次的要求。请求里没带图就报错。
type stickerStandardVision struct {
	mu          sync.Mutex
	calls       int
	verdict     string
	instruction string
}

func (v *stickerStandardVision) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	last := req.Messages[len(req.Messages)-1]
	withImage := false
	for _, part := range last.Parts {
		withImage = withImage || (part.Type == llm.ContentPartImageURL && strings.HasPrefix(part.ImageURL, "data:image/png"))
	}
	if !withImage {
		return nil, errors.New("annotation request carries no image")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	v.instruction = last.Content
	text := "猫咪咧嘴笑\n分类：动物\n标签：嘻嘻、偷笑"
	if strings.Contains(last.Content, "合标准：") {
		text += "\n合标准：" + v.verdict
	}
	return &llm.GenerateResponse{Text: text}, nil
}

func (v *stickerStandardVision) snapshot() (int, string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.calls, v.instruction
}

func writeStickerPersonaFixture(t *testing.T, dir, name string) (string, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i, b := range []byte(name) {
		img.Set(i%2, (i/2)%2, color.RGBA{R: b, G: byte(i), B: 0x80, A: 0xff})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	body := buf.Bytes()
	path := filepath.Join(dir, name+".png")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body)
}

func stickerCandidateHashes(candidates []stickerCandidate) map[string]bool {
	out := map[string]bool{}
	for _, candidate := range candidates {
		out[candidate.Hash] = true
	}
	return out
}

// 2026-12-10 一个热闹的群里，同一张表情包 5 分钟发了三次：以前只拦最近 10 条消息里自己发过的，
// 一分钟就滑出去了。现在本会话 3 小时内发过的不进候选、不进目录，按短 ID 也发不出去。
func TestStickerSentWithinWindowIsNotOfferedAgain(t *testing.T) {
	dir := t.TempDir()
	justPath, justHash := writeStickerPersonaFixture(t, dir, "just")
	earlierPath, earlierHash := writeStickerPersonaFixture(t, dir, "earlier")
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10086", UserID: "u", SelfID: "100200", MessageID: "m"}
	now := time.Now().Unix()
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: justPath, ContentSHA256: justHash, Tagged: true, Tags: []string{"嘻嘻"}, Gist: "咧嘴偷笑", LastSentAt: now - 30*60, SentCount: 4},
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: earlierPath, ContentSHA256: earlierHash, Tagged: true, Tags: []string{"嘻嘻"}, Gist: "捂嘴偷笑", LastSentAt: now - 4*3600, SentCount: 1},
	}}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, BotAccount: "100200", AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	rt.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(rt, event, nil)

	candidates, err := tool.candidates(context.Background(), "嘻嘻")
	if err != nil {
		t.Fatal(err)
	}
	if got := stickerCandidateHashes(candidates); got[justHash] || !got[earlierHash] {
		t.Fatalf("candidates = %v, want only the sticker sent 4 hours ago", got)
	}
	catalog := rt.stickerCatalogPrompt(event, cfg)
	if strings.Contains(catalog, stickerShortID(justHash)) || !strings.Contains(catalog, stickerShortID(earlierHash)) {
		t.Fatalf("catalog should skip the sticker sent half an hour ago:\n%s", catalog)
	}
	if candidate, err := tool.prepareBestMatch(context.Background(), stickerShortID(justHash)); err != nil || candidate != nil {
		t.Fatalf("short ID of a just-sent sticker must not send: %#v %v", candidate, err)
	}
}

// 按标准筛默认关：标注不带标准、不补标，以前判过不合的也照常给。
func TestStickerStandardFilterOffKeepsEverything(t *testing.T) {
	dir := t.TempDir()
	path, hash := writeStickerPersonaFixture(t, dir, "crude")
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10087", UserID: "u", MessageID: "m"}
	store := &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: path, ContentSHA256: hash, Tagged: true, Category: "动物", CategoryKnown: true, Tags: []string{"嘻嘻"}, Gist: "猫咪咧嘴笑"},
		}},
		verdicts: map[string]bool{hash: false},
	}
	vision := &stickerStandardVision{verdict: "否：太糊"}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return vision, nil })
	rt.SetMessageHistoryStore(store)

	if catalog := rt.stickerCatalogPrompt(event, cfg); !strings.Contains(catalog, stickerShortID(hash)) {
		t.Fatalf("filter off: catalog should keep the sticker:\n%s", catalog)
	}
	candidates, err := newDianaStickerTool(rt, event, nil).candidates(context.Background(), "嘻嘻")
	if err != nil || !stickerCandidateHashes(candidates)[hash] {
		t.Fatalf("filter off: candidates = %v err=%v", stickerCandidateHashes(candidates), err)
	}
	if _, err := rt.describeStickerImage(context.Background(), event, path, hash); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	calls, instruction := vision.snapshot()
	if calls != 1 || strings.Contains(instruction, "合标准") {
		t.Fatalf("filter off: annotation must not carry the standard and nothing is backfilled, calls=%d instruction=%q", calls, instruction)
	}
}

// 开了按标准筛：标注顺带按标准判，不另开调用；旧图照常给、拿给模型看时在后台补标；
// 判过不合的之后不进目录和候选，按短 ID 也发不出去；判过的不再补标。
func TestStickerStandardFilterJudgesWithAnnotation(t *testing.T) {
	dir := t.TempDir()
	crudePath, crudeHash := writeStickerPersonaFixture(t, dir, "crude")
	cutePath, cuteHash := writeStickerPersonaFixture(t, dir, "cute")
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10088", UserID: "u", MessageID: "m"}
	store := &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: crudePath, ContentSHA256: crudeHash, Tagged: true, Category: "动物", CategoryKnown: true, Tags: []string{"嘻嘻", "偷笑"}, Gist: "猫咪咧嘴傻笑"},
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: cutePath, ContentSHA256: cuteHash, Tagged: true, Category: "二次元", CategoryKnown: true, Tags: []string{"偷笑", "嘻嘻"}, Gist: "Q 版小猫捂嘴偷笑"},
		}},
		verdicts: map[string]bool{cuteHash: true},
	}
	vision := &stickerStandardVision{verdict: "否：实拍拉伸太糊"}
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(stickerPluginID, map[string]any{stickerSettingStandardFilter: true}); err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	cfg.PromptOverrides = PromptOverrides{promptStickerStandardSpec.Key: "要可爱、画面干净的，不要实拍糊图。"}
	rt := NewRuntime(cfg, &recordingChannel{}, plugins, nil, nil, nil, func() (LLMProvider, error) { return vision, nil })
	rt.SetMessageHistoryStore(store)

	catalog := rt.stickerCatalogPrompt(event, cfg)
	if !strings.Contains(catalog, stickerShortID(crudeHash)) || !strings.Contains(catalog, stickerShortID(cuteHash)) {
		t.Fatalf("unjudged stickers are listed as usual:\n%s", catalog)
	}
	// 后台补标依次：看图、存判定并作废目录缓存、存标签。等到标签落库，前面两步就都做完了。
	waitForCondition(t, 30*time.Second, func() bool {
		_, saved := store.taggedSnapshot(crudeHash)
		return saved
	})
	if fit, ok := store.verdictSnapshot(crudeHash); !ok || fit {
		t.Fatalf("crude sticker verdict = %v judged=%v", fit, ok)
	}
	calls, instruction := vision.snapshot()
	if calls != 1 || !strings.Contains(instruction, "要可爱、画面干净的，不要实拍糊图。") {
		t.Fatalf("only the unjudged sticker is re-annotated, with the edited standard: calls=%d instruction=%q", calls, instruction)
	}
	if tags, ok := store.taggedSnapshot(crudeHash); !ok || strings.Contains(strings.Join(tags, ""), "合标准") {
		t.Fatalf("re-annotation tags = %v saved=%v, the verdict must not leak into tags", tags, ok)
	}

	_, settings, _ := rt.pluginWithSettingsForEvent(stickerPluginID, event)
	tool := newDianaStickerTool(rt, event, settings)
	candidates, err := tool.candidates(context.Background(), "嘻嘻 偷笑")
	if err != nil {
		t.Fatal(err)
	}
	if got := stickerCandidateHashes(candidates); got[crudeHash] || !got[cuteHash] {
		t.Fatalf("candidates = %v, want the unfit sticker dropped", got)
	}
	if candidate, err := tool.prepareBestMatch(context.Background(), stickerShortID(crudeHash)); err != nil || candidate != nil {
		t.Fatalf("unfit sticker must not send by short ID: %#v %v", candidate, err)
	}
	// 上面已等到作废缓存之后；目录重建和作废交错时也不会把过时目录写回缓存。
	if catalog = rt.stickerCatalogPrompt(event, cfg); strings.Contains(catalog, stickerShortID(crudeHash)) {
		t.Fatalf("unfit sticker must leave the catalog:\n%s", catalog)
	}
	time.Sleep(50 * time.Millisecond)
	if again, _ := vision.snapshot(); again != calls {
		t.Fatalf("judged stickers were re-annotated: %d → %d", calls, again)
	}
}

// verdictMidRebuildStore 在第一次读判定、交出结果之后，跑一次 onFirstRead：模拟目录
// 重建刚读完判定，后台补标就判出不合、作废了缓存。
type verdictMidRebuildStore struct {
	*stickerPersonaTestStore
	once        sync.Once
	onFirstRead func()
}

func (s *verdictMidRebuildStore) StickerPersonaFit(ctx context.Context, key string, hashes []string) (map[string]bool, error) {
	verdicts, err := s.stickerPersonaTestStore.StickerPersonaFit(ctx, key, hashes)
	s.once.Do(s.onFirstRead)
	return verdicts, err
}

// 目录重建不持锁：读完判定到写回缓存之间，后台判出不合并作废了缓存，重建出来的这份
// 还列着那张图，不能写回缓存，否则它顶着不合的图再挂几个小时（CI 上偶发失败的根因）。
func TestStickerCatalogRebuildDoesNotCacheOverInvalidation(t *testing.T) {
	dir := t.TempDir()
	crudePath, crudeHash := writeStickerPersonaFixture(t, dir, "crude")
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10090", UserID: "u", MessageID: "m"}
	store := &verdictMidRebuildStore{stickerPersonaTestStore: &stickerPersonaTestStore{
		stickerAssetTestStore: stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: crudePath, ContentSHA256: crudeHash, Tagged: true, Category: "动物", CategoryKnown: true, Tags: []string{"嘻嘻"}, Gist: "猫咪咧嘴笑"},
		}},
		verdicts: map[string]bool{},
	}}
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(stickerPluginID, map[string]any{stickerSettingStandardFilter: true}); err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	vision := &stickerStandardVision{verdict: "否：太糊"}
	rt := NewRuntime(cfg, &recordingChannel{}, plugins, nil, nil, nil, func() (LLMProvider, error) { return vision, nil })
	rt.SetMessageHistoryStore(store)
	store.onFirstRead = func() { rt.saveStickerStandardVerdict(cfg, crudeHash, false, "太糊") }

	// 这一次读到的判定已经过时，照用不怪它。
	if catalog := rt.stickerCatalogPrompt(event, cfg); !strings.Contains(catalog, stickerShortID(crudeHash)) {
		t.Fatalf("the rebuild that read verdicts before the save still lists the sticker:\n%s", catalog)
	}
	if catalog := rt.stickerCatalogPrompt(event, cfg); strings.Contains(catalog, stickerShortID(crudeHash)) {
		t.Fatalf("a catalog rebuilt across an invalidation was cached:\n%s", catalog)
	}
}

// stickerStyleVision 对标注请求回固定标注，数一数看了几次图。
type stickerStyleVision struct {
	mu    sync.Mutex
	calls int
}

func (v *stickerStyleVision) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	v.mu.Lock()
	v.calls++
	v.mu.Unlock()
	return &llm.GenerateResponse{Text: "Q 版少女偷笑\n分类：二次元\n标签：嘻嘻、偷笑"}, nil
}

// 只勾部分画风时，别的画风不进候选和目录；没判过画风的先不给，被关键词搜到的在后台补标一次。
func TestStickerStylesSettingKeepsSelectedStyles(t *testing.T) {
	dir := t.TempDir()
	animePath, animeHash := writeStickerPersonaFixture(t, dir, "anime")
	catPath, catHash := writeStickerPersonaFixture(t, dir, "cat")
	unknownPath, unknownHash := writeRecallImageFixture(t)
	event := MessageEvent{ProfileID: "bot", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10089", UserID: "u", MessageID: "m"}
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: animePath, ContentSHA256: animeHash, Tagged: true, Category: "二次元", CategoryKnown: true, Tags: []string{"嘻嘻"}, Gist: "少女偷笑"},
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: catPath, ContentSHA256: catHash, Tagged: true, Category: "动物", CategoryKnown: true, Tags: []string{"嘻嘻"}, Gist: "实拍猫咪咧嘴笑"},
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: event.GroupID, Path: unknownPath, ContentSHA256: unknownHash, Tagged: true, Tags: []string{"嘻嘻"}, Gist: "偷笑"},
	}}
	vision := &stickerStyleVision{}
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(stickerPluginID, map[string]any{stickerSettingStyles: []any{"二次元"}}); err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{ID: "bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, &recordingChannel{}, plugins, nil, nil, nil, func() (LLMProvider, error) { return vision, nil })
	rt.SetMessageHistoryStore(store)

	catalog := rt.stickerCatalogPrompt(event, cfg)
	if !strings.Contains(catalog, stickerShortID(animeHash)) || strings.Contains(catalog, stickerShortID(catHash)) || strings.Contains(catalog, stickerShortID(unknownHash)) {
		t.Fatalf("catalog should list only the anime sticker:\n%s", catalog)
	}
	_, settings, _ := rt.pluginWithSettingsForEvent(stickerPluginID, event)
	candidates, err := newDianaStickerTool(rt, event, settings).candidates(context.Background(), "嘻嘻")
	if err != nil {
		t.Fatal(err)
	}
	if got := stickerCandidateHashes(candidates); len(got) != 1 || !got[animeHash] {
		t.Fatalf("candidates = %v, want only the anime sticker", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := store.taggedSnapshot(unknownHash); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := store.taggedSnapshot(unknownHash); !ok {
		t.Fatal("matched sticker without a style was not re-annotated in the background")
	}
	if _, ok := store.taggedSnapshot(catHash); ok {
		t.Fatal("stickers with a known style must not be re-annotated")
	}
}

// 发送的画风：没设、全选都不筛；一个都没勾和界面说法一致，全部停用。
func TestStickerStyleFilter(t *testing.T) {
	if stickerStyleFilter(nil) != nil || stickerStyleFilter(SettingValues{stickerSettingStyles: []any{"二次元", "真人", "动物", "文字", "其他"}}) != nil {
		t.Fatal("unset or all styles must not filter")
	}
	none := stickerStyleFilter(SettingValues{stickerSettingStyles: []any{}})
	if none == nil || stickerStyleAllowed(none, "二次元") {
		t.Fatal("no style checked must send nothing")
	}
	anime := stickerStyleFilter(SettingValues{stickerSettingStyles: []string{"二次元"}})
	if !stickerStyleAllowed(anime, "动漫") || stickerStyleAllowed(anime, "动物") || stickerStyleAllowed(anime, "") {
		t.Fatalf("anime only = %v", anime)
	}
}

// 标准能在控制台改，改了之后旧判定作废。
func TestStickerStandardKeyFollowsPromptOverride(t *testing.T) {
	cfg := BotConfig{ID: "bot"}.WithDefaults()
	edited := cfg
	edited.PromptOverrides = PromptOverrides{promptStickerStandardSpec.Key: "只要可爱、画面干净的。"}
	if stickerStandardKey(cfg) == stickerStandardKey(edited) {
		t.Fatal("editing the standard must invalidate cached verdicts")
	}
}
