// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestMemoryCueTermsIgnoreShortASCIIAndBotName(t *testing.T) {
	terms := memoryCueDistinctTerms("牢美的NA↓SA↑这么厉害？Diana快看", "Diana", "嘉然", "diana")
	for _, forbidden := range []string{"na", "sa", "diana", "嘉然"} {
		for _, got := range terms {
			if got == forbidden {
				t.Fatalf("unexpected noise term %q in %#v", forbidden, terms)
			}
		}
	}
	if hit := memoryCueDirectTermHit(StructuredMemoryItem{Content: "Diana 在群里发消息"}, []string{"diana", "na"}); hit == "na" {
		t.Fatalf("short substring 'na' should not match inside 'Diana'")
	}
	if hit := memoryCueDirectTermHit(StructuredMemoryItem{Content: "application crash"}, []string{"cat"}); hit != "" {
		t.Fatalf("ASCII term 'cat' should respect word boundary, got %q", hit)
	}
	if hit := memoryCueDirectTermHit(StructuredMemoryItem{Content: "my cat is cute"}, []string{"cat"}); hit != "cat" {
		t.Fatalf("expected word-boundary hit 'cat', got %q", hit)
	}
}

func TestBrowserRenderableURLSkipsQQMediaDownload(t *testing.T) {
	for _, blocked := range []string{
		"https://multimedia.nt.qq.com.cn/download?appid=1407&fileid=abc&spec=0",
		"https://gchat.qpic.cn/gchatpic_new/123/456-0/0",
		"https://c2cpicdw.qpic.cn/offpic_new/123/456/0",
	} {
		if browserRenderableURL(blocked) {
			t.Fatalf("expected IM media URL %q to be skipped", blocked)
		}
	}
	if !browserRenderableURL("https://github.com/SuInk/diana") {
		t.Fatal("normal webpage URL should remain renderable")
	}
}

func TestLoadedDataURLMarksQuotedSourceImagesAttached(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "sleep.png")
	// 1x1 transparent PNG
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	ready, loadedSources, complete := loadLLMImageURLsWithSources(context.Background(), []string{imgPath})
	if !complete || len(ready) != 1 || len(loadedSources) != 1 || loadedSources[0] != imgPath {
		t.Fatalf("ready=%d sources=%#v complete=%v", len(ready), loadedSources, complete)
	}
	event := MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "g1",
		UserID:    "u1",
		MessageID: "m2",
		Quoted: &QuotedMessage{
			MessageID: "m1",
			UserID:    "u2",
			Segments: []MessageSegment{{
				Type: "image",
				Data: map[string]string{"cached_file": imgPath},
			}},
		},
	}
	rt := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if ref := rt.agentCurrentHistoricalImageReference(context.Background(), event, appendUniqueStrings(loadedSources, ready...)); ref != "" {
		t.Fatalf("already-attached quoted image should not emit unattached warning, got: %q", ref)
	}
}

func TestChatGatewayPrivateSilentRule(t *testing.T) {
	rt := NewRuntime(BotConfig{
		Name:         "Diana",
		BotAccount:   "bot",
		OwnerID:      "owner",
		AgentEnabled: true,
	}, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "owner", MessageID: "m1"}
	privHead, _ := rt.chatGatewaySystemPromptParts(event, nil, rt.effectiveConfigForEvent(event), RelationshipPolicy{Owner: true})
	if !strings.Contains(privHead, "直接问你的问题一定要回") {
		t.Fatalf("private chat prompt should discourage silent drops on direct questions: %q", privHead)
	}
}

// chat 带 query 搜索时顺带给出相关的长期记忆、人物画像和笔记本（以前是单独的 recall）。
func TestHistorySearchAttachesRelatedMemoryProfileNotebook(t *testing.T) {
	cfg := BotConfig{
		ID:                      "bot-1",
		BotAccount:              "bot",
		OwnerID:                 "u-autumn",
		CrossGroupMemoryEnabled: boolPointer(true),
	}
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	// 1. Cross-group chat history
	histStore := newSemanticTimelineStore()
	rt.SetMessageHistoryStore(histStore)
	rt.remember(MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "g-other",
		UserID:           "u-autumn",
		SenderName:       "Autumn",
		MessageID:        "h-1",
		Time:             time.Now().Add(-time.Hour).Unix(),
		Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": "我最近一般晚上十点半睡觉早上五点起"}}},
	})

	// 2. Structured memory
	memStore := &testStructuredMemoryStore{
		items: []StructuredMemoryItem{{
			ID:              "m-sleep",
			ScopeKey:        "bot-1:group:g-other",
			Kind:            MemoryKindFact,
			Entity:          "Autumn",
			SubjectUserID:   "u-autumn",
			SubjectName:     "Autumn",
			Content:         "Autumn 最近在调整作息，通常 22:30 睡 05:00 起",
			Visibility:      MemoryVisibilityUser,
			Importance:      0.9,
			Confidence:      0.9,
			SourceSession:   "bot-1:group:g-other",
			SourceGroupID:   "g-other",
			SourceEventTime: time.Now(),
			Status:          MemoryStatusActive,
		}},
	}
	rt.SetStructuredMemoryStore(memStore)

	// 3. User portrait
	userStore := newMemoryUserMemoryStore()
	userStore.profiles["u-autumn"] = UserMemoryProfile{
		UserID:      "u-autumn",
		DisplayName: "Autumn",
		Portrait: []UserPortraitTrait{
			{Field: PortraitFieldResidence, Label: "居住地", Value: "上海"},
		},
	}
	rt.SetUserMemoryStore(userStore)

	curEvent := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "g-cur",
		UserID:           "u-autumn",
		SenderName:       "Autumn",
		MessageID:        "q-1",
	}

	// 4. Notebook
	nbStore := newMemoryNotebookStore()
	_, _, _ = nbStore.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: notebookScopeKeys(curEvent)[0],
		Kind:     NotebookKindTerm,
		Term:     "早睡作息",
		Meaning:  "指 Autumn 的 22:30 打卡睡觉计划",
	})
	rt.SetNotebookStore(nbStore)
	raw, err := newDianaChatHistoryTool(rt, curEvent).Run(context.Background(), map[string]any{
		"query":          "作息",
		"sender_user_id": "u-autumn",
	})
	if err != nil {
		t.Fatal(err)
	}
	var res dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal history result: %v (%s)", err, raw)
	}
	if res.Related == nil || len(res.Related.Memories) == 0 || len(res.Related.Profiles) == 0 || len(res.Related.Notebook) == 0 {
		t.Fatalf("expected related memories/profiles/notebook hits, got: %s", raw)
	}

	// 翻页（带 cursor）不再重复附带。
	paged, err := newDianaChatHistoryTool(rt, curEvent).Run(context.Background(), map[string]any{
		"query": "作息", "sender_user_id": "u-autumn", "cursor": "bogus",
	})
	if err == nil && strings.Contains(paged, `"related"`) {
		t.Fatalf("paged search should not repeat related: %s", paged)
	}
}

type fakeGeminiGroundingProvider struct {
	mu           sync.Mutex
	calls        int
	sawGrounding []bool
	failGrounded bool
}

func (p *fakeGeminiGroundingProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	p.sawGrounding = append(p.sawGrounding, req.WebSearchGrounding)
	fail := p.failGrounded && req.WebSearchGrounding
	p.mu.Unlock()
	if fail {
		return nil, context.DeadlineExceeded
	}
	return &llm.GenerateResponse{
		Provider: llm.ProviderGemini,
		Model:    req.Model,
		Text:     "这大概率是华为运动健康（Huawei Health）的睡眠详情页。",
		GroundingSources: []llm.GroundingSource{
			{Title: "Huawei Health Sleep Tracking", URL: "https://consumer.huawei.com/health"},
		},
	}, nil
}

func TestImageSearchToolSelectsGeminiGroundingAndCaches(t *testing.T) {
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")
	imgPath := filepath.Join(t.TempDir(), "app.png")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	fake := &fakeGeminiGroundingProvider{}
	llmStore := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{
				ID:   "gemini-official",
				Name: "gemini官方",
				Config: llm.ProviderConfig{
					Provider: llm.ProviderGemini,
					APIKey:   "test-key",
					Model:    "gemini-decision-1", // must skip decision model!
					Models: []llm.ModelInfo{
						{ID: "gemini-embedding-2"},
						{ID: "gemini-3-pro-image"},
						{ID: "gemini-2.5-flash"},
					},
				},
			},
		},
	}}
	rt := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), llmStore, nil, nil, nil)
	rt.SetLLMProviderConfigFactory(func(cfg llm.ProviderConfig) (LLMProvider, error) {
		if cfg.Model != "gemini-2.5-flash" {
			t.Fatalf("selected unexpected Gemini model %q, want gemini-2.5-flash", cfg.Model)
		}
		return fake, nil
	})
	recStore := newFakeImageRecognitionStore()
	rt.SetMessageHistoryStore(recStore)

	ev := MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "g1",
		UserID:    "u1",
		MessageID: "m-img",
		Segments:  []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": imgPath}}},
	}
	tool := newDianaImageSearchTool(rt, ev)
	raw1, err := tool.Run(context.Background(), map[string]any{"question": "这是什么软件"})
	if err != nil {
		t.Fatal(err)
	}
	var res1 dianaImageSearchResult
	if err := json.Unmarshal([]byte(raw1), &res1); err != nil {
		t.Fatal(err)
	}
	if !res1.OK || !strings.Contains(res1.Answer, "华为运动健康") || len(res1.Sources) != 1 || res1.Backend != "gemini_grounding:gemini-2.5-flash" {
		t.Fatalf("unexpected image search result: %#v", res1)
	}
	if len(fake.sawGrounding) != 1 || !fake.sawGrounding[0] {
		t.Fatalf("expected WebSearchGrounding=true, got %#v", fake.sawGrounding)
	}

	// Second call with same image + question hits cache without calling LLM again.
	raw2, err := tool.Run(context.Background(), map[string]any{"question": "这是什么软件"})
	if err != nil {
		t.Fatal(err)
	}
	var res2 dianaImageSearchResult
	if err := json.Unmarshal([]byte(raw2), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.Cached || fake.calls != 1 {
		t.Fatalf("expected cache hit on second call, cached=%v calls=%d", res2.Cached, fake.calls)
	}
}

// 识图挑 Gemini 时先用机器人自己配的视觉、对话模型，都没有才扫其他 Gemini 配置。
// 对话那一档在 model_roles 里的键是 chat，以前按 default 找，配了也用不上。
func TestImageSearchPrefersConfiguredGeminiRoles(t *testing.T) {
	gemini := func(id, model string) llm.Profile {
		return llm.Profile{ID: id, Name: id, Config: llm.ProviderConfig{Provider: llm.ProviderGemini, APIKey: "test-key", Model: model}}
	}
	store := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{
		gemini("other", "gemini-other"), gemini("chat", "gemini-chat"), gemini("vision", "gemini-vision"),
	}}}
	chat := ModelRole{ProfileID: "chat", Model: "gemini-chat"}
	vision := ModelRole{ProfileID: "vision", Model: "gemini-vision"}
	disabled := func(role ModelRole, fallbacks ...ModelRole) ModelRole {
		role.Disabled, role.Fallbacks = true, fallbacks
		return role
	}
	for name, tc := range map[string]struct {
		roles map[string]ModelRole
		want  string
	}{
		"没配角色时扫第一个 Gemini": {nil, "gemini-other"},
		"用对话模型":            {map[string]ModelRole{"chat": chat}, "gemini-chat"},
		"视觉模型优先于对话模型":      {map[string]ModelRole{"chat": chat, "vision": vision}, "gemini-vision"},
		"停用的视觉模型跳过":        {map[string]ModelRole{"chat": chat, "vision": disabled(vision)}, "gemini-chat"},
		"停用的对话主模型换后备":      {map[string]ModelRole{"chat": disabled(chat, vision)}, "gemini-vision"},
	} {
		t.Run(name, func(t *testing.T) {
			rt := NewRuntime(BotConfig{BotAccount: "10000", ModelRoles: tc.roles}, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
			rt.SetLLMProviderConfigFactory(func(llm.ProviderConfig) (LLMProvider, error) { return &fakeGeminiGroundingProvider{}, nil })
			_, model, ok := newDianaImageSearchTool(rt, MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "22222"}).selectGeminiGroundingClient()
			if !ok || model != tc.want {
				t.Fatalf("选中 %q（ok=%v），应为 %q", model, ok, tc.want)
			}
		})
	}
}

func TestMemoryCueFiltersNoiseStopTermsAndFieldNameLabel(t *testing.T) {
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	store := &testStructuredMemoryStore{
		items: []StructuredMemoryItem{
			{
				ID:              "m-noise-1",
				ScopeKey:        "bot-1:group:20001",
				Kind:            MemoryKindFact,
				Entity:          "网站",
				Content:         "土耳其区订阅不能直接用国内卡支付，存在的网站限制较多。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.8,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now.Add(-time.Hour),
			},
			{
				ID:              "m-real-1",
				ScopeKey:        "bot-1:group:20001",
				Kind:            MemoryKindFact,
				Entity:          "华为运动健康",
				Content:         "华为运动健康 iOS 版睡眠页带深睡/浅睡/REM 柱状图与夜间录音。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.8,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now.Add(-30 * time.Minute),
			},
		},
	}
	cfg := BotConfig{
		ID:                      "bot-1",
		OwnerID:                 "10001",
		BotAccount:              "10000",
		CrossGroupMemoryEnabled: boolPointer(true),
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetStructuredMemoryStore(store)

	ev := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindPrivate,
		UserID:           "10001",
		SelfID:           "10000",
	}

	// 「不能」「在的」「网站」这类虚词与泛词不应触发任何记忆线索。
	if cue := rt.memoryCueContext(context.Background(), ev, "这个网站我现在在的群里不能打开"); cue != "" {
		t.Fatalf("noise terms should not trigger memory cue, got %q", cue)
	}

	// 真实实体命中时应以实体名作标签，不得把内部字段名「实体」泄漏到提示词。
	cue := rt.memoryCueContext(context.Background(), ev, "华为运动健康怎么看睡眠")
	if !strings.Contains(cue, "华为运动健康") {
		t.Fatalf("expected real entity hit, got %q", cue)
	}
	if strings.Contains(cue, "- 实体（") {
		t.Fatalf("internal field label leaked into cue: %q", cue)
	}
}

func TestChatGatewayExposesAllRegisteredToolDefinitions(t *testing.T) {
	cfg := BotConfig{
		Name:         "Diana",
		BotAccount:   "bot",
		OwnerID:      "owner",
		AgentEnabled: true,
		Platform:     PlatformOneBotV11,
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "owner", MessageID: "m1", Platform: PlatformOneBotV11}
	reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{Owner: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	fullCfg := agent.Config{
		CoreTools:            []string{"search"},
		SharedTools:          map[string]bool{"search": true},
		FeaturedTools:        []string{"memory"},
		OwnerTools:           []agent.OwnerTool{{Name: "unavailable_owner"}},
		FinalizeFilesEnabled: true,
		FinalizeFields:       append(append(stickerFinalizeFields(StickerReplyOrderAuto), reactionFinalizeFields(PlatformOneBotV11)...), replyToFinalizeField()),
		MidTurnSend: func(context.Context, agent.MidTurnSendInput) (string, error) {
			return "ok", nil
		},
	}
	primaryCfg, _ := prepareChatGatewayRun(nil, fullCfg, reg, false)
	if primaryCfg.CoreTools != nil || primaryCfg.SharedTools != nil || primaryCfg.FeaturedTools != nil || primaryCfg.OwnerTools != nil {
		t.Fatal("primary chat must not inherit deferred tool settings or an owner catalog")
	}
	runner, err := agent.NewRunner(replyContextEchoProvider{}, primaryCfg, reg)
	if err != nil {
		t.Fatal(err)
	}
	defs := runner.ToolDefinitions()
	want := reg.Definitions()
	if len(defs) != len(want)+1 || defs[len(defs)-1].Name != agent.FinalizeToolName {
		t.Fatalf("expected %d native definitions plus send, got %d", len(want), len(defs))
	}
	for i, full := range want {
		if !reflect.DeepEqual(defs[i], full) {
			t.Errorf("missing or reduced schema for %s", full.Name)
		}
	}
	if n := llm.EstimateToolDefinitionsTokens(defs); n == 0 {
		t.Fatal("full definitions not included in token estimate")
	} else {
		t.Logf("primary tool definitions: %d tools, %d estimated tokens", len(defs), n)
	}
}

// 静默的一轮不记成上一轮：下一轮仍接着更早那一轮的问答。
func TestSilentTurnDoesNotReplacePreviousTranscriptTurn(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		"早安呀",
		"<silent/>",
	}}
	cfg := BotConfig{
		ID:           "bot-1",
		BotAccount:   "bot",
		OwnerID:      "u1",
		AgentEnabled: true,
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	baseEvent := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "g1",
		UserID:           "u1",
		SenderName:       "Alice",
		MessageID:        "m1",
		ToMe:             true,
		RawMessage:       "早安",
		Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": "早安"}}},
	}
	if _, err := rt.replyTo(context.Background(), baseEvent, "早安"); err != nil {
		t.Fatalf("first reply failed: %v", err)
	}
	key := replySessionKey(baseEvent)
	afterFirst, _, ok := rt.transcriptTurns.get(key)
	if !ok || transcriptReplies(afterFirst) != "早安呀" {
		t.Fatalf("expected previous turn after normal reply, got %+v ok=%v", afterFirst, ok)
	}

	silentEvent := baseEvent
	silentEvent.MessageID = "m2"
	silentEvent.RawMessage = "路过水一句"
	silentEvent.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "路过水一句"}}}
	_, err := rt.replyTo(context.Background(), silentEvent, "路过水一句")
	if err == nil {
		t.Fatal("expected silent finish error on second turn")
	}
	afterSilent, _, _ := rt.transcriptTurns.get(key)
	// 静默的一轮不记回复，但读过的聊天记录要接着累积，下一轮不用从更早的位置重排。
	if got := strings.Join(afterSilent.lines, "\n"); transcriptReplies(afterSilent) != "" || !strings.Contains(got, "早安呀") || strings.Count(got, "早安") != 2 {
		t.Fatalf("silent turn lost what it read: %+v", afterSilent)
	}
}

func TestBurstAndSupplementNotDuplicatedInMessages(t *testing.T) {
	var captured []llm.Message
	provider := &captureRequestProvider{
		onRequest: func(req llm.GenerateRequest) {
			captured = append([]llm.Message(nil), req.Messages...)
		},
		reply: "收到啦",
	}
	cfg := BotConfig{
		ID:           "bot-1",
		BotAccount:   "bot",
		OwnerID:      "u1",
		AgentEnabled: true,
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	now := time.Now().Unix()
	prior := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "g1",
		UserID:           "u1",
		SenderName:       "Autumn",
		MessageID:        "m-prior",
		Time:             now - 3,
		RawMessage:       "UNIQUE_BURST_PAYLOAD_XYZ",
		Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": "UNIQUE_BURST_PAYLOAD_XYZ"}}},
	}
	current := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "g1",
		UserID:           "u1",
		SenderName:       "Autumn",
		MessageID:        "m-cur",
		Time:             now,
		ToMe:             true,
		burstSplit:       true,
		backlogTurn:      []proactiveReplyCandidate{{Event: prior, Text: "UNIQUE_BURST_PAYLOAD_XYZ"}},
		RawMessage:       "帮我看看上面这条",
		Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": "帮我看看上面这条"}}},
	}
	ctx := withInboundReplyTurnContext(context.Background(), current)
	if _, err := rt.replyTo(ctx, current, "帮我看看上面这条"); err != nil {
		t.Fatalf("replyTo failed: %v", err)
	}
	occurrences := 0
	for _, msg := range captured {
		if strings.Contains(llmMessageAllText(msg), "UNIQUE_BURST_PAYLOAD_XYZ") {
			occurrences++
		}
	}
	if occurrences != 1 {
		t.Fatalf("burst payload appeared %d times in request messages, want exactly 1", occurrences)
	}
}

type captureRequestProvider struct {
	onRequest func(llm.GenerateRequest)
	reply     string
}

func (p *captureRequestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if p.onRequest != nil {
		p.onRequest(req)
	}
	return &llm.GenerateResponse{Text: p.reply}, nil
}

func TestReplyContextBlockClassifiesClockAndLongTitles(t *testing.T) {
	cases := []struct {
		content  string
		wantName string
	}{
		{agent.RuntimeClockMarker + "2026-12-05 20:26:50（时区 CST）", "当前运行时钟"},
		{"当前时间：2026-12-05 20:26:50 星期六", "当前运行时钟"},
		{memoryCuePromptPrefix + "- 华为运动健康：睡眠页", "<memory_cues>"},
		{memoryEntityIndexPromptPrefix + "- 柯蕾特：岛娘", "<entity_index>"},
		{"【较早上下文压缩摘要，仅用于理解背景，不要直接回复摘要】\n摘要内容", "【较早上下文压缩摘要】"},
		{"<same_turn_supplement>\n当前同轮补充消息，和下一条一起答\nAlice: 补一句\n</same_turn_supplement>", "<same_turn_supplement>"},
		{"<plugin_facts>\n插件事实结果，必须完整使用。\n内容\n</plugin_facts>", "<plugin_facts>"},
	}
	for _, tc := range cases {
		name, kind := replyContextBlock(2, 10, llm.Message{Role: llm.RoleUser, Content: tc.content}, 1)
		if name != tc.wantName || kind != "changing" {
			t.Fatalf("content=%q => (%q, %q), want (%q, changing)", tc.content, name, kind, tc.wantName)
		}
	}
}

type fakeImageRecognitionStore struct {
	semanticTimelineStore
	mu      sync.Mutex
	records map[string]ImageRecognitionRecord
}

func newFakeImageRecognitionStore() *fakeImageRecognitionStore {
	return &fakeImageRecognitionStore{
		semanticTimelineStore: semanticTimelineStore{events: map[string][]MessageEvent{}},
		records:               map[string]ImageRecognitionRecord{},
	}
}

func (s *fakeImageRecognitionStore) LoadImageRecognition(_ context.Context, cacheKey string) (ImageRecognitionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[cacheKey]
	return record, ok, nil
}

func (s *fakeImageRecognitionStore) SaveImageRecognition(_ context.Context, record ImageRecognitionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[record.CacheKey] = record
	return nil
}
