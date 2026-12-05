// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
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

func TestChatGatewayPrimaryExposesOnlyThreeToolsAndPrivateSilentRule(t *testing.T) {
	rt := NewRuntime(BotConfig{
		Name:         "Diana",
		BotAccount:   "bot",
		OwnerID:      "owner",
		AgentEnabled: true,
	}, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "owner", MessageID: "m1"}
	reg, err := rt.newReplyAgentRegistry(context.Background(), rt.effectiveConfigForEvent(event), event, RelationshipPolicy{Owner: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	gwTool := newDianaChatGatewayTool(rt, context.Background(), rt.effectiveConfigForEvent(event), event, agent.Config{}, reg, nil)
	primaryReg, _ := buildChatGatewayPrimaryRegistry(reg, gwTool)
	names := primaryReg.Names()
	if len(names) != 2 {
		t.Fatalf("expected primary registry to hold only search + use_tool (+ send via runner = 3 total), got %#v", names)
	}
	if _, ok := primaryReg.Get(agent.SearchFamilyName); !ok {
		t.Fatalf("primary registry missing %q: %#v", agent.SearchFamilyName, names)
	}
	if _, ok := primaryReg.Get(chatGatewayToolName); !ok {
		t.Fatalf("primary registry missing %q: %#v", chatGatewayToolName, names)
	}

	privHead, _ := rt.chatGatewaySystemPromptParts(event, nil, rt.effectiveConfigForEvent(event), RelationshipPolicy{Owner: true})
	if !strings.Contains(privHead, "always reply to direct questions") {
		t.Fatalf("private chat prompt should discourage silent drops on direct questions: %q", privHead)
	}
}

func TestRecallToolConcurrentFourWayRecall(t *testing.T) {
	cfg := BotConfig{
		ID:                      "bot-1",
		BotAccount:              "bot",
		OwnerID:                 "u-winter",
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
		UserID:           "u-winter",
		SenderName:       "Winter",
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
			Entity:          "Winter",
			SubjectUserID:   "u-winter",
			SubjectName:     "Winter",
			Content:         "Winter 最近在调整作息，通常 22:30 睡 05:00 起",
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
	userStore.profiles["u-winter"] = UserMemoryProfile{
		UserID:      "u-winter",
		DisplayName: "Winter",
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
		UserID:           "u-winter",
		SenderName:       "Winter",
		MessageID:        "q-1",
	}

	// 4. Notebook
	nbStore := newMemoryNotebookStore()
	_, _, _ = nbStore.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: notebookScopeKeys(curEvent)[0],
		Kind:     NotebookKindTerm,
		Term:     "早睡作息",
		Meaning:  "指 Winter 的 22:30 打卡睡觉计划",
	})
	rt.SetNotebookStore(nbStore)
	raw, err := newDianaRecallTool(rt, curEvent).Run(context.Background(), map[string]any{
		"query": "作息",
		"user":  "u-winter",
	})
	if err != nil {
		t.Fatal(err)
	}
	var res dianaRecallResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal recall result: %v (%s)", err, raw)
	}
	if !res.OK {
		t.Fatalf("recall not ok: %s", raw)
	}
	if len(res.Memories) == 0 || len(res.Profiles) == 0 || len(res.Notebook) == 0 {
		t.Fatalf("expected memories/profiles/notebook hits, got: %s", raw)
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
