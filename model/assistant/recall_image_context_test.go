// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type recallImageTestStore struct {
	mu           sync.Mutex
	descriptions map[string]ImageDescriptionRecord
	timeline     []MessageEvent
	saves        int
}

func newRecallImageTestStore() *recallImageTestStore {
	return &recallImageTestStore{descriptions: map[string]ImageDescriptionRecord{}}
}

func (s *recallImageTestStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *recallImageTestStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return append([]MessageEvent(nil), s.timeline...), nil
}

func (s *recallImageTestStore) ListMessageEventsBetween(context.Context, string, int64, int64) ([]MessageEvent, error) {
	return append([]MessageEvent(nil), s.timeline...), nil
}

func (s *recallImageTestStore) GetImageDescription(_ context.Context, hash string) (ImageDescriptionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.descriptions[hash]
	return record, ok, nil
}

func (s *recallImageTestStore) SaveImageDescription(_ context.Context, record ImageDescriptionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.descriptions[record.ContentSHA256] = record
	s.saves++
	return nil
}

type recallImageVisionProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *recallImageVisionProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if len(req.Messages) != 2 || len(req.Messages[1].Parts) != 2 || req.Messages[1].Parts[1].Type != llm.ContentPartImageURL {
		return nil, context.Canceled
	}
	return &llm.GenerateResponse{Text: "一张系统监控截图，请求命中率为 63%，并显示上游流量统计。"}, nil
}

func (p *recallImageVisionProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestBuildRecallPluginResponseUsesCachedDescriptionAndAttachesOnlyMissingImages(t *testing.T) {
	recalls := []MessageEvent{
		{
			Kind:      EventKindNotice,
			SubType:   "group_recall",
			GroupID:   "group-1",
			MessageID: "image-described",
			Segments: []MessageSegment{{Type: "image", Data: map[string]string{
				imageContentSHA256Key:     strings.Repeat("a", 64),
				recallImageDescriptionKey: "一张已经识别过的版本信息截图。",
				"url":                     "https://example.com/described.png",
			}}},
		},
		{
			Kind:      EventKindNotice,
			SubType:   "group_recall",
			GroupID:   "group-1",
			MessageID: "image-missing",
			Segments: []MessageSegment{{Type: "image", Data: map[string]string{
				imageContentSHA256Key: strings.Repeat("b", 64),
				"url":                 "https://example.com/missing.png",
			}}},
		},
	}
	resp := buildRecallPluginResponse(recalls, 1_800_000_000, true)
	if len(resp.ContextImageURLs) != 1 || resp.ContextImageURLs[0] != "https://example.com/missing.png" {
		t.Fatalf("context images = %#v", resp.ContextImageURLs)
	}
	for _, want := range []string{"图片1内容描述=一张已经识别过的版本信息截图。", "请查看多模态附件1后客观描述"} {
		if !strings.Contains(resp.Context, want) {
			t.Fatalf("context missing %q: %s", want, resp.Context)
		}
	}
}

func TestRecallImageDescriptionUsesPersistentCacheWithoutLLM(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	store.descriptions[hash] = ImageDescriptionRecord{ContentSHA256: hash, Description: "缓存中的图片描述", Source: "vision"}
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)

	got := runtime.enrichRecallImageDescriptions(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}, []MessageEvent{recallImageEvent("source-1", imagePath)})
	if got[0].Segments[0].Data[recallImageDescriptionKey] != "缓存中的图片描述" {
		t.Fatalf("description = %#v", got[0].Segments[0].Data)
	}
	if provider.callCount() != 0 {
		t.Fatalf("vision calls = %d, want 0", provider.callCount())
	}
}

func TestEnsureReplyImageDescriptionWaitsAndPersistsGrounding(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := recallImageEvent("current-image", imagePath)
	event.Segments[0].Data[imageContentSHA256Key] = hash

	enriched, description := runtime.ensureReplyImageDescription(context.Background(), event)
	if description == "" || !strings.Contains(description, "请求命中率为 63%") {
		t.Fatalf("description = %q", description)
	}
	if provider.callCount() != 1 || store.saves != 1 {
		t.Fatalf("vision calls=%d saves=%d", provider.callCount(), store.saves)
	}
	if enriched.Segments[0].Data[recallImageDescriptionKey] == "" {
		t.Fatalf("enriched segment = %#v", enriched.Segments[0].Data)
	}
	if record, ok, err := store.GetImageDescription(context.Background(), hash); err != nil || !ok || record.Description != description {
		t.Fatalf("cached record = %#v ok=%v err=%v", record, ok, err)
	}

	_, again := runtime.ensureReplyImageDescription(context.Background(), enriched)
	if again != description || provider.callCount() != 1 {
		t.Fatalf("cached retry description=%q calls=%d", again, provider.callCount())
	}
}

func TestRecallImageDescriptionBackfillsHistoricalSemanticReply(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	store.timeline = []MessageEvent{
		{
			Kind:      EventKindGroup,
			Time:      100,
			SelfID:    "bot",
			UserID:    "user",
			GroupID:   "group-1",
			MessageID: "old-copy",
			Segments:  []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": imagePath}}},
		},
		{
			Kind:                    EventKindGroup,
			Time:                    110,
			SelfID:                  "bot",
			UserID:                  "bot",
			GroupID:                 "group-1",
			MessageID:               "bot-answer",
			SenderName:              "Diana",
			SemanticSourceMessageID: "old-copy",
			Segments:                []MessageSegment{{Type: "text", Data: map[string]string{"text": "历史回答已经识别出这是舞萌 DX 查分图，DX Rating 为 13470。"}}},
		},
	}
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", Name: "Diana"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)

	got := runtime.enrichRecallImageDescriptions(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "group-1", Time: 120}, []MessageEvent{recallImageEvent("new-copy", imagePath)})
	if description := got[0].Segments[0].Data[recallImageDescriptionKey]; !strings.Contains(description, "DX Rating 为 13470") {
		t.Fatalf("description = %q", description)
	}
	if provider.callCount() != 0 {
		t.Fatalf("vision calls = %d, want 0", provider.callCount())
	}
	if record := store.descriptions[hash]; record.Source != "history" || record.SourceMessageID != "new-copy" {
		t.Fatalf("cached record = %#v", record)
	}
}

func TestRecallImageDescriptionCallsVisionOnceThenReusesCache(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", Time: 200}
	recall := recallImageEvent("source-1", imagePath)

	first := runtime.enrichRecallImageDescriptions(context.Background(), event, []MessageEvent{recall})
	second := runtime.enrichRecallImageDescriptions(context.Background(), event, []MessageEvent{recall})
	for _, got := range [][]MessageEvent{first, second} {
		if !strings.Contains(got[0].Segments[0].Data[recallImageDescriptionKey], "命中率为 63%") {
			t.Fatalf("description = %#v", got[0].Segments[0].Data)
		}
	}
	if provider.callCount() != 1 {
		t.Fatalf("vision calls = %d, want 1", provider.callCount())
	}
	if record := store.descriptions[hash]; record.Source != "vision" || record.Version != recallImageDescriptionVersion {
		t.Fatalf("cached record = %#v", record)
	}
}

func TestHistoryImageDescriptionRunsInBackgroundAndReusesCache(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", AutoImageDescription: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "group-1",
		UserID:    "user-1",
		MessageID: "ordinary-image",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"cached_file":         imagePath,
			imageContentSHA256Key: hash,
		}}},
	}

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 2*time.Second, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return strings.Contains(store.descriptions[hash].Description, "命中率为 63%")
	})
	runtime.enqueueHistoryImageDescriptions(event)
	time.Sleep(50 * time.Millisecond)
	if provider.callCount() != 1 {
		t.Fatalf("background vision calls = %d, want 1", provider.callCount())
	}
	lines := runtime.historyImageCachedDescriptions(context.Background(), event)
	if len(lines) != 1 || !strings.Contains(lines[0], "命中率为 63%") {
		t.Fatalf("history summary lines = %#v", lines)
	}
}

func TestHistoryVideoFrameDescriptionRunsInBackground(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", AutoImageDescription: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "group-1",
		UserID:    "user-1",
		MessageID: "video-1",
		Segments: []MessageSegment{
			{Type: "video", Data: map[string]string{"file": "video.mp4"}},
			{Type: "image", Data: map[string]string{
				"cached_file":         imagePath,
				imageContentSHA256Key: hash,
				"source_type":         "video_frame",
			}},
		},
	}

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 2*time.Second, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return strings.Contains(store.descriptions[hash].Description, "命中率为 63%")
	})
	lines := runtime.historyImageCachedDescriptions(context.Background(), event)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "视频关键帧1摘要=") || !strings.Contains(lines[0], "命中率为 63%") {
		t.Fatalf("video frame summary lines = %#v", lines)
	}
}

func TestHistoryImageDescriptionWaitsForVisibleReplyWorker(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{AutoImageDescription: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{
		Kind:      EventKindPrivate,
		UserID:    "user-1",
		MessageID: "queued-image",
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"cached_file":         imagePath,
			imageContentSHA256Key: hash,
		}}},
	}

	runtime.incActive(1)
	runtime.enqueueHistoryImageDescriptions(event)
	time.Sleep(350 * time.Millisecond)
	if provider.callCount() != 0 {
		t.Fatalf("background description competed with active reply: calls=%d", provider.callCount())
	}
	runtime.incActive(-1)
	waitForCondition(t, 2*time.Second, func() bool { return provider.callCount() == 1 })
}

type slowVisionFastChatProvider struct {
	visionCalls   int
	visionRelease chan struct{}
	mu            sync.Mutex
	chatSawImage  bool
}

func (p *slowVisionFastChatProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if llmUsagePurposeFromContext(ctx) == "image_description_cache" {
		p.mu.Lock()
		p.visionCalls++
		p.mu.Unlock()
		<-p.visionRelease
		return &llm.GenerateResponse{Text: "慢速视觉模型后来补完的图片缓存描述"}, nil
	}
	for _, msg := range req.Messages {
		for _, part := range msg.Parts {
			if part.Type == llm.ContentPartImageURL {
				p.mu.Lock()
				p.chatSawImage = true
				p.mu.Unlock()
			}
		}
	}
	return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "s1", Name: "send", Arguments: map[string]any{"text": "我已经直接看到原图啦"}}}}, nil
}

func TestMultimodalReplySkipsDescriptionWhenOriginalAttached(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &slowVisionFastChatProvider{visionRelease: make(chan struct{})}
	close(provider.visionRelease)
	runtime := NewRuntime(BotConfig{BotAccount: "bot", AgentEnabled: true}, &recordingChannel{}, NewPluginManager(), imageInputModeTestStoreWith("text", "image"), nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{
		Kind: EventKindPrivate, SelfID: "bot", UserID: "u1", MessageID: "img-fast-reply", RawMessage: "看看这张图",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "看看这张图"}},
			{Type: "image", Data: map[string]string{"cached_file": imagePath, imageContentSHA256Key: hash}},
		},
	}
	reply, err := runtime.replyTo(context.Background(), event, "看看这张图")
	if err != nil || !strings.Contains(reply, "看到原图") {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	provider.mu.Lock()
	sawImage, visionCalls := provider.chatSawImage, provider.visionCalls
	provider.mu.Unlock()
	if !sawImage || visionCalls != 0 {
		t.Fatalf("sawImage=%v visionCalls=%d，原图附上后不该再写描述", sawImage, visionCalls)
	}
}

func TestDescribeReplyImagesBoundsWaitAndPersistsAsync(t *testing.T) {
	oldBudget := replyImageGroundingWaitBudget
	replyImageGroundingWaitBudget = 40 * time.Millisecond
	t.Cleanup(func() { replyImageGroundingWaitBudget = oldBudget })
	imagePath, hash := writeRecallImageFixture(t)
	store := newRecallImageTestStore()
	provider := &slowVisionFastChatProvider{visionRelease: make(chan struct{})}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	event := recallImageEvent("img-slow", imagePath)
	event.Segments[0].Data[imageContentSHA256Key] = hash
	started := time.Now()
	res := runtime.describeReplyImages(event)(context.Background())
	elapsed := time.Since(started)
	close(provider.visionRelease)
	if res.description != "" || elapsed > 2*time.Second {
		t.Fatalf("description=%q elapsed=%s", res.description, elapsed)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		rec, ok, _ := store.GetImageDescription(context.Background(), hash)
		return ok && strings.Contains(rec.Description, "后来补完")
	})
}

func recallImageEvent(messageID, path string) MessageEvent {
	return MessageEvent{
		Kind:      EventKindNotice,
		SubType:   "group_recall",
		GroupID:   "group-1",
		MessageID: messageID,
		Segments:  []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": path}}},
	}
}

func writeRecallImageFixture(t *testing.T) (string, string) {
	t.Helper()
	body, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body)
}

func TestReplyImageGroundingUsesOriginalWhenComplete(t *testing.T) {
	path, _ := writeRecallImageFixture(t)
	image := MessageSegment{Type: "image", Data: map[string]string{"cached_file": path}}
	missing := MessageSegment{Type: "image", Data: map[string]string{imageUnavailableKey: "true"}}
	const desc = "缓存的独立描述"
	for _, tc := range []struct {
		name            string
		segments        []MessageSegment
		quoted          *QuotedMessage
		wantDescription bool
	}{
		{"原图", []MessageSegment{image}, nil, false},
		{"缺少原图", []MessageSegment{missing}, nil, true},
		{"只有引用图片", []MessageSegment{missing}, &QuotedMessage{Segments: []MessageSegment{image}}, true},
		{"动图", []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": path, "sub_type": "1"}}}, nil, false},
		{"引用图片缺失", []MessageSegment{image}, &QuotedMessage{Segments: []MessageSegment{missing}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := MessageEvent{Kind: EventKindGroup, MessageID: "1", Segments: tc.segments, Quoted: tc.quoted}
			ctx := context.Background()
			msg, failures := llmMessageFromEventWithImagesForContextDiagnostics(ctx, event, "配文", nil)
			if len(failures) != 0 {
				t.Fatal(failures)
			}
			calls := 0
			in := replyContextInput{cfg: DefaultBotConfig(), imagesConfirmed: true, describeImages: func(context.Context) asyncImageGrounding {
				calls++
				return asyncImageGrounding{segments: event.Segments, description: desc}
			}}
			got := in.appendImageGrounding(ctx, &event, msg)
			if (calls == 1) != tc.wantDescription || (event.replyAuditImageContext == desc) != tc.wantDescription {
				t.Fatalf("识图 %d 次，审核描述 %q", calls, event.replyAuditImageContext)
			}
			if strings.Contains(got.Content, desc) != tc.wantDescription || !strings.Contains(got.Content, "配文") {
				t.Fatalf("正文 %q", got.Content)
			}
			if !tc.wantDescription && !llmMessageHasImagePart(got) {
				t.Fatal("原图被丢弃")
			}
		})
	}
}

func TestReplyImageGroundingKeepsDescriptionForPartialAttachment(t *testing.T) {
	event := MessageEvent{Segments: []MessageSegment{
		{Type: "image", Data: map[string]string{"url": "https://example.org/1.png"}},
		{Type: "image", Data: map[string]string{"url": "https://example.org/2.png"}},
	}}
	in := replyContextInput{cfg: DefaultBotConfig(), grounding: "两张图片的描述"}
	msg := llm.Message{Parts: []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: "https://example.org/1.png"}}}
	if got := in.appendImageGrounding(context.Background(), &event, msg); !strings.Contains(got.Content, in.grounding) {
		t.Fatal("仅附了一张图时丢失描述")
	}
}
