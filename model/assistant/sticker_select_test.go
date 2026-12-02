// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func writeSolidPNGSticker(t *testing.T, name string, fill color.RGBA) (string, string) {
	t.Helper()
	canvas := image.NewNRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			canvas.SetNRGBA(x, y, color.NRGBA(fill))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(buf.Bytes())
}

func writeAnimatedGIFSticker(t *testing.T, name string) (string, string) {
	t.Helper()
	palette := color.Palette{color.White, color.RGBA{R: 220, G: 60, B: 90, A: 255}, color.RGBA{R: 50, G: 120, B: 220, A: 255}}
	frame1 := image.NewPaletted(image.Rect(0, 0, 64, 64), palette)
	frame2 := image.NewPaletted(image.Rect(0, 0, 64, 64), palette)
	for y := 8; y < 56; y++ {
		for x := 8; x < 56; x++ {
			frame1.SetColorIndex(x, y, 1)
			frame2.SetColorIndex(x, y, 2)
		}
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*image.Paletted{frame1, frame2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(buf.Bytes())
}

type stickerVisualSelectTestProvider struct {
	mu           sync.Mutex
	reply        string
	stickerQuery string
	order        string
	pickResponse string
	refuseVision bool
	selectReqs   []llm.GenerateRequest
}

func (p *stickerVisualSelectTestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if len(req.Tools) > 0 {
		for _, tool := range req.Tools {
			if tool.Name != "send" {
				continue
			}
			args := map[string]any{"text": p.reply, stickerFinalizeFieldName: p.stickerQuery}
			if p.order != "" {
				args[stickerOrderFieldName] = p.order
			}
			return &llm.GenerateResponse{
				Model:     "test-chat",
				ToolCalls: []llm.ToolCall{{ID: "send-1", Name: "send", Arguments: args}},
			}, nil
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.selectReqs = append(p.selectReqs, req)
	hasImages := false
	for _, msg := range req.Messages {
		for _, part := range msg.Parts {
			if part.Type == llm.ContentPartImageURL && strings.HasPrefix(part.ImageURL, "data:image/") {
				hasImages = true
			}
		}
	}
	if hasImages && p.refuseVision {
		return &llm.GenerateResponse{Model: "text-only-gateway", Text: "抱歉，我没有收到任何图片，无法查看画面。"}, nil
	}
	return &llm.GenerateResponse{Model: "test-vision", Text: p.pickResponse}, nil
}

func TestReplyFinalizeStickerVisualPickSelectsMatchingCandidate(t *testing.T) {
	withFastSendTiming(t)
	wrongPath, wrongHash := writeSolidPNGSticker(t, "enjoy_pat.png", color.RGBA{R: 240, G: 180, B: 180, A: 255})
	rightPath, rightHash := writeAnimatedGIFSticker(t, "tsundere_glare.gif")

	provider := &stickerVisualSelectTestProvider{
		reply:        "本来是盯着谴责你的，怎么还上手摸上了",
		stickerQuery: "摸头",
		pickResponse: `{"pick":2}`,
	}
	channel := &recordingChannel{}
	rt := NewRuntime(BotConfig{
		ID:                "test-bot",
		SystemPrompt:      "你是傲娇的猫耳少女嘉然。",
		AgentEnabled:      true,
		StickerReplyOrder: StickerReplyOrderBefore,
	}.WithDefaults(), channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	logs := &captureAppLogs{}
	rt.SetAppLogWriter(logs)
	event := MessageEvent{ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001", MessageID: "msg-select", RawMessage: "猫猫可爱 摸头"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{
				Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001",
				MessageID: "a1", EventTime: 20, Summary: "摸头", Path: wrongPath, ContentSHA256: wrongHash,
				Gist: "猫咪眯眼享受摸头，像在说摸得好舒服再摸一下", Tags: []string{"摸头", "享受", "撒娇"}, Tagged: true, Category: "动物", CategoryKnown: true,
			},
			{
				Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001",
				MessageID: "a2", EventTime: 10, Summary: "动画表情", Path: rightPath, ContentSHA256: rightHash,
				Gist: "猫耳少女鼓脸斜瞪抗议被摸头", Tags: []string{"摸头", "抗议", "斜瞪"}, Tagged: true, Category: "二次元", CategoryKnown: true,
			},
		},
	}
	rt.SetMessageHistoryStore(store)

	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 || sentStickerPath(sent[0]) != rightPath || !strings.Contains(sent[1].Text, "怎么还上手摸上了") {
		t.Fatalf("sent = %#v", sent)
	}
	provider.mu.Lock()
	reqs := append([]llm.GenerateRequest(nil), provider.selectReqs...)
	provider.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("select requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.ReasoningEffortFallback != stickerSelectReasoningEffort {
		t.Fatalf("ReasoningEffortFallback = %q, want %q", req.ReasoningEffortFallback, stickerSelectReasoningEffort)
	}
	imageParts := 0
	var promptText strings.Builder
	for _, msg := range req.Messages {
		promptText.WriteString(msg.Content)
		promptText.WriteString("\n")
		for _, part := range msg.Parts {
			if part.Type == llm.ContentPartImageURL && strings.HasPrefix(part.ImageURL, "data:image/jpeg;base64,") {
				imageParts++
			}
		}
	}
	if imageParts != 2 {
		t.Fatalf("attached candidate images = %d, want 2", imageParts)
	}
	for _, want := range []string{"猫猫可爱 摸头", "本来是盯着谴责你的", "候选 1：", "候选 2："} {
		if !strings.Contains(promptText.String(), want) {
			t.Fatalf("select prompt missing %q:\n%s", want, promptText.String())
		}
	}
	foundSelectUsage := false
	for _, entry := range usageEntriesFor(logs, "msg-select") {
		if entry["purpose"] == PurposeStickerSelect {
			foundSelectUsage = true
		}
	}
	if !foundSelectUsage {
		t.Fatalf("missing %s usage log: %#v", PurposeStickerSelect, usageEntriesFor(logs, "msg-select"))
	}
}

func TestReplyFinalizeStickerVisualPickDeclinesWhenNoneFit(t *testing.T) {
	withFastSendTiming(t)
	badPath, badHash := writeSolidPNGSticker(t, "so_sad.png", color.RGBA{R: 180, G: 200, B: 240, A: 255})

	provider := &stickerVisualSelectTestProvider{
		reply:        "散是满天星",
		stickerQuery: "安慰 摸摸头",
		pickResponse: `{"pick":0}`,
	}
	channel := &recordingChannel{}
	rt := NewRuntime(BotConfig{
		ID:           "test-bot",
		AgentEnabled: true,
	}.WithDefaults(), channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{ProfileID: "test-bot", Kind: EventKindGroup, GroupID: "g1", UserID: "10001", MessageID: "msg-decline", RawMessage: "cn#99 毕业啦"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{{
			Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindGroup, GroupID: "g1",
			MessageID: "a1", EventTime: 10, Summary: "好惨哦", Path: badPath, ContentSHA256: badHash,
			Gist: "小人摸哭泣小鱼配文好惨哦，幸灾乐祸", Tags: []string{"安慰", "摸摸头", "好惨哦"}, Tagged: true, Category: "其他", CategoryKnown: true,
		}},
	}
	rt.SetMessageHistoryStore(store)

	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sentStickerPath(sent[0]) != "" || sent[0].Text != "散是满天星" {
		t.Fatalf("declined sticker should leave text intact without image: %#v", sent)
	}
}

func TestReplyFinalizeStickerTextOnlyFallbackWhenVisionRefused(t *testing.T) {
	withFastSendTiming(t)
	goodPath, goodHash := writeSolidPNGSticker(t, "pat.png", color.RGBA{R: 200, G: 230, B: 200, A: 255})

	provider := &stickerVisualSelectTestProvider{
		reply:        "摸摸头，快睡吧",
		stickerQuery: "摸头 晚安",
		pickResponse: `{"pick":1}`,
		refuseVision: true,
	}
	channel := &recordingChannel{}
	rt := NewRuntime(BotConfig{
		ID:           "test-bot",
		AgentEnabled: true,
	}.WithDefaults(), channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001", MessageID: "msg-fallback", RawMessage: "好累"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{{
			Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001",
			MessageID: "a1", EventTime: 10, Summary: "摸头", Path: goodPath, ContentSHA256: goodHash,
			Gist: "温柔摸摸头哄睡", Tags: []string{"摸头", "晚安", "安抚"}, Tagged: true, Category: "二次元", CategoryKnown: true,
		}},
	}
	rt.SetMessageHistoryStore(store)

	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 || sentStickerPath(sent[0]) != goodPath {
		t.Fatalf("text-only fallback should pick matching sticker: %#v", sent)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.selectReqs) < 2 {
		t.Fatalf("expected vision attempt + text fallback >= 2 calls, got %d", len(provider.selectReqs))
	}
}

func TestStickerToolSearchAttachesPreviewImagesWhenVisionEnabled(t *testing.T) {
	pngPath, pngHash := writeSolidPNGSticker(t, "wave.png", color.RGBA{R: 120, G: 180, B: 240, A: 128})
	gifPath, gifHash := writeAnimatedGIFSticker(t, "nod.gif")
	event := MessageEvent{Kind: EventKindPrivate, UserID: "u1", MessageID: "m1"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{Session: sessionKey(event), Kind: EventKindPrivate, UserID: "u1", MessageID: "s1", EventTime: 2, Summary: "招手", Path: pngPath, ContentSHA256: pngHash, Gist: "开心招手", Tags: []string{"招手"}, Tagged: true, CategoryKnown: true},
			{Session: sessionKey(event), Kind: EventKindPrivate, UserID: "u1", MessageID: "s2", EventTime: 1, Summary: "点头", Path: gifPath, ContentSHA256: gifHash, Gist: "连连点头", Tags: []string{"招手", "点头"}, Tagged: true, CategoryKnown: true},
		},
	}

	rtVision := NewRuntime(BotConfig{}.WithDefaults(), &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rtVision.SetMessageHistoryStore(store)
	toolVision := newDianaStickerTool(rtVision, event, SettingValues{stickerSettingSearchResults: 4})
	var _ agent.ToolResultPartsTool = toolVision

	out, err := toolVision.Run(context.Background(), map[string]any{"operation": "search", "query": "招手"})
	if err != nil {
		t.Fatal(err)
	}
	var res stickerToolResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	parts := toolVision.ToolResultParts(out)
	if len(parts) != 2 || res.Candidates[0].PreviewImage != 1 || res.Candidates[1].PreviewImage != 2 {
		t.Fatalf("parts=%d candidates=%#v", len(parts), res.Candidates)
	}
	if !strings.Contains(res.Message, "preview_image") {
		t.Fatalf("message missing preview_image hint: %s", res.Message)
	}

	// 关闭识图输入时不附带图片段。
	rtOff := NewRuntime(BotConfig{ImageInputMode: ImageInputModeOff}.WithDefaults(), &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rtOff.SetMessageHistoryStore(store)
	toolOff := newDianaStickerTool(rtOff, event, SettingValues{stickerSettingSearchResults: 4})
	outOff, err := toolOff.Run(context.Background(), map[string]any{"operation": "search", "query": "招手"})
	if err != nil {
		t.Fatal(err)
	}
	if got := toolOff.ToolResultParts(outOff); len(got) != 0 {
		t.Fatalf("ImageInputModeOff should not attach preview parts: %#v", got)
	}
}

func TestRankStickerCandidatesMultiTermSynergy(t *testing.T) {
	candidates := []stickerCandidate{
		{ID: "single-rare", Summary: "动画表情", Tags: []string{"撒娇", "号啕大哭"}, EventTime: 30},
		{ID: "multi-hit", Summary: "动画表情", Tags: []string{"撒娇", "催睡", "晚安"}, EventTime: 10},
		{ID: "common-a", Summary: "动画表情", Tags: []string{"催睡"}, EventTime: 5},
		{ID: "common-b", Summary: "动画表情", Tags: []string{"催睡"}, EventTime: 4},
	}
	rankStickerCandidates(candidates, "撒娇 催睡", 100)
	if candidates[0].ID != "multi-hit" {
		t.Fatalf("multi-term hit should outrank single rare tag: %v", stickerCandidateScores(candidates))
	}
}

func TestReplyFinalizeStickerShortIDVisualVerifyReplacesMismatch(t *testing.T) {
	withFastSendTiming(t)
	snotPath, snotHash := writeSolidPNGSticker(t, "snot_ignore.png", color.RGBA{R: 150, G: 170, B: 220, A: 255})
	warmPath, warmHash := writeSolidPNGSticker(t, "tuck_in.png", color.RGBA{R: 250, G: 210, B: 170, A: 255})

	provider := &stickerVisualSelectTestProvider{
		reply:        "晚晚\n裹好被子，睡个好觉",
		stickerQuery: stickerShortID(snotHash),
		pickResponse: `{"pick":2}`,
	}
	channel := &recordingChannel{}
	rt := NewRuntime(BotConfig{
		ID:           "test-bot",
		AgentEnabled: true,
	}.WithDefaults(), channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001", MessageID: "msg-short", RawMessage: "晚晚"}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{
			{
				Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001",
				MessageID: "a1", EventTime: 20, Summary: "动画表情", Path: snotPath, ContentSHA256: snotHash,
				Gist: "毛绒玩偶挂着鼻涕泡装睡，表达我困了不想理人", Tags: []string{"睡觉", "晚安", "装睡"}, Tagged: true, Category: "二次元", CategoryKnown: true,
			},
			{
				Session: sessionKey(event), ProfileID: "test-bot", Kind: EventKindPrivate, UserID: "10001",
				MessageID: "a2", EventTime: 10, Summary: "晚安", Path: warmPath, ContentSHA256: warmHash,
				Gist: "温柔盖被子道晚安祝好梦", Tags: []string{"晚安", "盖被子", "好梦"}, Tagged: true, Category: "二次元", CategoryKnown: true,
			},
		},
	}
	rt.SetMessageHistoryStore(store)

	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) < 2 || sentStickerPath(sent[0]) != warmPath {
		t.Fatalf("short ID visual verify should replace mismatched sticker with warm goodnight: %#v", sent)
	}
}

func TestStickerCatalogBriefLineKeepsSubtext(t *testing.T) {
	hash := strings.Repeat("a", 64)
	gist := `Q版毛绒玩偶角色闭眼熟睡，嘴边挂着鼻涕泡，配"zzz"和星星符号。发送者用它表达"我困了""先睡了""不想理了"的躺平潜台词，常见于装睡逃避话题`
	line := stickerBriefLine(hash, []string{"睡觉", "困了", "晚安", "装睡"}, gist, "动画表情")
	if !strings.Contains(line, "不想理了") || !strings.Contains(line, "装睡") {
		t.Fatalf("brief line truncated critical subtext: %q", line)
	}
}

func TestLiveMikuStickerVisualSelectReplay(t *testing.T) {
	casesPath := strings.TrimSpace(os.Getenv("DIANA_MIKU_STICKER_CASES_FILE"))
	metaPath := strings.TrimSpace(os.Getenv("DIANA_MIKU_STICKER_META_FILE"))
	if casesPath == "" || metaPath == "" {
		t.Skip("set DIANA_MIKU_STICKER_CASES_FILE and DIANA_MIKU_STICKER_META_FILE to run live miku sticker replay")
	}
	client := liveLLMClient(t)

	var libBundle struct {
		Assets []struct {
			Session   string   `json:"session"`
			ProfileID string   `json:"profile_id"`
			Kind      string   `json:"kind"`
			GroupID   string   `json:"group_id"`
			UserID    string   `json:"user_id"`
			MessageID string   `json:"message_id"`
			EventTime int64    `json:"event_time"`
			Summary   string   `json:"summary"`
			MIME      string   `json:"mime"`
			Hash      string   `json:"hash"`
			Gist      string   `json:"gist"`
			Tags      []string `json:"tags"`
			Category  string   `json:"category"`
			Tagged    bool     `json:"tagged"`
		} `json:"assets"`
		FilesB64 map[string]string `json:"files_b64"`
	}
	rawBundle, err := os.ReadFile(casesPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawBundle, &libBundle); err != nil {
		t.Fatal(err)
	}

	type traceCase struct {
		Needle       string `json:"needle"`
		Trace        string `json:"trace"`
		Model        string `json:"model"`
		StickerQuery string `json:"sticker_query"`
		StickerOrder string `json:"sticker_order"`
		ReplyText    string `json:"reply_text"`
		UserText     string `json:"user_text"`
		Persona      string `json:"persona"`
	}
	var traceMap map[string]traceCase
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawMeta, &traceMap); err != nil {
		t.Fatal(err)
	}

	imgDir := t.TempDir()
	localPathByHash := map[string]string{}
	for hash, b64 := range libBundle.FilesB64 {
		data, decErr := base64.StdEncoding.DecodeString(b64)
		if decErr != nil {
			continue
		}
		p := filepath.Join(imgDir, hash)
		if err := os.WriteFile(p, data, 0o600); err == nil {
			localPathByHash[hash] = p
		}
	}

	var assets []StickerAsset
	for _, a := range libBundle.Assets {
		path := localPathByHash[a.Hash]
		if path == "" {
			continue
		}
		assets = append(assets, StickerAsset{
			Session: a.Session, ProfileID: a.ProfileID, Kind: EventKind(a.Kind),
			GroupID: a.GroupID, UserID: a.UserID, MessageID: a.MessageID, EventTime: a.EventTime,
			Summary: a.Summary, Path: path, MIME: a.MIME, ContentSHA256: a.Hash,
			Gist: a.Gist, Description: a.Gist, Tags: a.Tags, Tagged: a.Tagged,
			Category: a.Category, CategoryKnown: a.Category != "",
		})
	}

	extraKeywordProbes := map[string]string{
		"别摇啦":   "晕乎 催睡 熬夜 撒娇",
		"冤枉啊":   "冤枉 解释 委屈 无语",
		"散是满天星": "安慰 摸摸头 感慨",
		"裹好被子":  "晚安 睡觉 被窝 好梦",
	}

	for _, key := range []string{"散是满天星", "裹好被子", "别摇啦", "冤枉啊"} {
		tc, ok := traceMap[key]
		if !ok {
			continue
		}
		cfg := BotConfig{
			ID:                "c9f10ccd-439e-4361-b656-52b735654288",
			Name:              "嘉然",
			Platform:          PlatformOneBotV11,
			SystemPrompt:      tc.Persona,
			AgentEnabled:      true,
			StickerReplyOrder: StickerReplyOrderBefore,
		}.WithDefaults()
		rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return client, nil
		})
		store := &stickerAssetTestStore{
			stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
			assets:              assets,
		}
		rt.SetMessageHistoryStore(stickerSearchOnlyStore{store})
		event := MessageEvent{
			ProfileID: cfg.ID, Platform: PlatformOneBotV11,
			Kind: EventKindPrivate, UserID: "10001", MessageID: "replay-" + key,
		}
		tool := newDianaStickerTool(rt, event, SettingValues{
			stickerSettingCrossGroup: true, stickerSettingCrossPrivate: true,
		})

		// 1) Replay the exact production short-ID pick with our new visual verification!
		startShort := time.Now()
		gotShort, errShort := tool.prepareBestMatchWithContext(context.Background(), tc.StickerQuery, stickerSelectContext{
			UserText:  tc.UserText,
			ReplyText: strings.ReplaceAll(tc.ReplyText, "<diana-message/>", "\n"),
			Before:    true,
			Active:    true,
		})
		durShort := time.Since(startShort)
		shortDesc := "<SKIPPED (pick=0)>"
		if gotShort != nil {
			shortDesc = gotShort.Hash[:8] + " [" + gotShort.Summary + "] tags=" + strings.Join(gotShort.Tags, "/") + " gist=" + truncateRunes(gotShort.Description, 70)
		}
		t.Logf("[%s | short_id=%s] dur=%s err=%v => %s", key, tc.StickerQuery, durShort.Round(time.Millisecond), errShort, shortDesc)

		// 2) Replay keyword search on the full library with visual selection!
		if kw := extraKeywordProbes[key]; kw != "" {
			startKW := time.Now()
			gotKW, errKW := tool.prepareBestMatchWithContext(context.Background(), kw, stickerSelectContext{
				UserText:  tc.UserText,
				ReplyText: strings.ReplaceAll(tc.ReplyText, "<diana-message/>", "\n"),
				Before:    true,
				Active:    true,
			})
			durKW := time.Since(startKW)
			kwDesc := "<SKIPPED (pick=0)>"
			if gotKW != nil {
				kwDesc = gotKW.Hash[:8] + " [" + gotKW.Summary + "] tags=" + strings.Join(gotKW.Tags, "/") + " gist=" + truncateRunes(gotKW.Description, 70)
			}
			t.Logf("[%s | keywords=%q] dur=%s err=%v => %s", key, kw, durKW.Round(time.Millisecond), errKW, kwDesc)
		}
	}
}
