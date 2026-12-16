// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

type stickerHistoryStore struct {
	events map[string][]MessageEvent
}

type stickerAssetTestStore struct {
	stickerHistoryStore
	assets []StickerAsset
	query  StickerHistoryQuery
	mu     sync.Mutex
	sent   []string
	tagged map[string][]string
}

func (s *stickerAssetTestStore) RecordStickerSent(_ context.Context, session, hash string, _ int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, session+"/"+hash)
	return nil
}

func (s *stickerAssetTestStore) SaveStickerTags(_ context.Context, record StickerTagRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tagged == nil {
		s.tagged = map[string][]string{}
	}
	s.tagged[record.ContentSHA256] = record.Tags
	return nil
}

func (s *stickerAssetTestStore) taggedSnapshot(hash string) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tags, ok := s.tagged[hash]
	return tags, ok
}

func (s *stickerAssetTestStore) ListStickerAssets(_ context.Context, query StickerHistoryQuery) ([]StickerAsset, error) {
	s.query = query
	return append([]StickerAsset(nil), s.assets...), nil
}

func (s *stickerHistoryStore) AppendMessageEvent(_ context.Context, session string, event MessageEvent) error {
	s.events[session] = append(s.events[session], event)
	return nil
}

func (s *stickerHistoryStore) ListRecentMessageEvents(_ context.Context, session string, limit int) ([]MessageEvent, error) {
	events := append([]MessageEvent(nil), s.events[session]...)
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

func (s *stickerHistoryStore) ListRecentStickerEvents(_ context.Context, query StickerHistoryQuery) ([]MessageEvent, error) {
	if !query.ShareGroups && !query.SharePrivate {
		return s.ListRecentMessageEvents(context.Background(), query.Session, query.Limit)
	}
	var events []MessageEvent
	for session, sessionEvents := range s.events {
		for _, event := range sessionEvents {
			if session == query.Session || (query.ShareGroups && event.Kind == EventKindGroup) || (query.SharePrivate && event.Kind == EventKindPrivate) {
				events = append(events, event)
			}
		}
	}
	return events, nil
}

func TestDefaultPluginManagerIncludesStickerSender(t *testing.T) {
	state, ok := NewDefaultPluginManager().Get(stickerPluginID)
	if !ok || !state.Enabled || !state.Manifest.BuiltIn || state.Manifest.Version != "0.2.12" {
		t.Fatalf("sticker plugin state=%#v ok=%v", state, ok)
	}
	if len(state.Manifest.Settings) != 15 {
		t.Fatalf("settings=%#v", state.Manifest.Settings)
	}
}

func TestStickerSegmentLabelUsesPlatformMetadata(t *testing.T) {
	if label, ok := StickerSegmentLabel(MessageSegment{Type: "image", Data: map[string]string{"sub_type": "1"}}); !ok || label != "动画表情" {
		t.Fatalf("subtype sticker label=%q ok=%v", label, ok)
	}
	if label, ok := StickerSegmentLabel(MessageSegment{Type: "image", Data: map[string]string{"summary": "[投降]"}}); !ok || label != "投降" {
		t.Fatalf("named sticker label=%q ok=%v", label, ok)
	}
	if _, ok := StickerSegmentLabel(MessageSegment{Type: "image", Data: map[string]string{"sub_type": "0", "summary": "[图片]"}}); ok {
		t.Fatal("ordinary image was classified as a sticker")
	}
}

func TestStickerToolUsesDurableAssetStoreAndBoundCandidate(t *testing.T) {
	body := []byte("durable-sticker")
	path := filepath.Join(t.TempDir(), "durable.gif")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	hash := imageBytesSHA256(body)
	event := MessageEvent{
		Kind: EventKindPrivate, ContextNamespace: "bot-a", ProfileID: "profile-a",
		UserID: "user", MessageID: "request",
	}
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{{
		Session: sessionKey(event), ContextNamespace: "bot-a", ProfileID: "profile-a",
		Kind: EventKindPrivate, UserID: "user", MessageID: "source", EventTime: 1,
		Summary: "投降", Path: path, ContentSHA256: hash,
	}}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(runtime, event, SettingValues{
		stickerSettingHistoryLimit: 100, stickerSettingSearchResults: 3,
		stickerSettingCrossGroup: true, stickerSettingCrossPrivate: true,
	})

	output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "认输"})
	if err != nil {
		t.Fatal(err)
	}
	var search stickerToolResult
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Candidates) != 1 || !store.query.ShareGroups || !store.query.SharePrivate || store.query.Session != sessionKey(event) {
		t.Fatalf("search=%#v query=%#v", search, store.query)
	}
	if search.Candidates[0].MessageID != "" {
		t.Fatalf("source message id leaked: %#v", search.Candidates[0])
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID}); err != nil {
		t.Fatal(err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 || sentStickerPath(sent[0]) != path {
		t.Fatalf("sent=%#v", sent)
	}
}

func TestStickerToolKeepsCandidatesForSemanticSelectionWithoutLiteralMatch(t *testing.T) {
	dir := t.TempDir()
	comfortPath := filepath.Join(dir, "comfort.gif")
	confusedPath := filepath.Join(dir, "confused.gif")
	for _, path := range []string{comfortPath, confusedPath} {
		if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{sessionKey(event): {
		{Kind: EventKindGroup, GroupID: "group-1", MessageID: "comfort", Time: 1, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[抱抱]", "cached_file": comfortPath}}}},
		{Kind: EventKindGroup, GroupID: "group-1", MessageID: "confused", Time: 2, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[问号]", "cached_file": confusedPath}}}},
	}}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingSearchResults: 8})

	output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "她今天很难过，安慰一下"})
	if err != nil {
		t.Fatal(err)
	}
	var result stickerToolResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Candidates) != 2 || result.Candidates[0].Matched || !strings.Contains(result.Message, "随机候选") {
		t.Fatalf("semantic candidates=%#v", result)
	}

	output, err = tool.Run(context.Background(), map[string]any{"operation": "send", "query": "她今天很难过，安慰一下"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, `"action":"not_sent"`) || !strings.Contains(output, "sticker_id") {
		t.Fatalf("semantic direct send should require search selection: %s", output)
	}
}

func TestStickerToolAddsAndCachesVisionDescriptionForSearchCandidate(t *testing.T) {
	imagePath, hash := writeRecallImageFixture(t)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "request"}
	store := newRecallImageTestStore()
	store.timeline = []MessageEvent{{
		Kind: EventKindGroup, GroupID: "group-1", MessageID: "sticker", Time: 1,
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"summary": "[动画表情]", "cached_file": imagePath, imageContentSHA256Key: hash,
		}}},
	}}
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingSearchResults: 3})

	search := func() stickerToolResult {
		output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "看看系统情况"})
		if err != nil {
			t.Fatal(err)
		}
		var result stickerToolResult
		if err := json.Unmarshal([]byte(output), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := search()
	if len(first.Candidates) != 1 || !strings.Contains(first.Candidates[0].Description, "命中率为 63%") {
		t.Fatalf("vision candidate=%#v", first)
	}
	if provider.callCount() != 1 || store.saves != 1 {
		t.Fatalf("vision calls=%d saves=%d", provider.callCount(), store.saves)
	}
	second := search()
	if len(second.Candidates) != 1 || second.Candidates[0].Description == "" || provider.callCount() != 1 {
		t.Fatalf("cached candidate=%#v calls=%d", second, provider.callCount())
	}
	// 给表情包写简介的那次视觉调用要记在触发搜索的这条消息名下；测试替身不报用量，
	// 也要留下这次调用。命中缓存的第二次搜索不调模型，不能多记。
	usage := usageEntriesFor(logs, "request")
	if len(usage) != 1 || usage[0]["purpose"] != "sticker_description" || usage[0]["usage_missing"] != true {
		t.Fatalf("sticker description usage = %#v", usage)
	}
}

// 事件记录里要能看到机器人发的是哪张表情包，而不只是「发了 1 张图片」。
func TestStickerToolSendRecordsWhichStickerWasSent(t *testing.T) {
	dir := t.TempDir()
	stickerPath := filepath.Join(dir, "sticker.gif")
	body := []byte("sticker-image")
	if err := os.WriteFile(stickerPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{
		sessionKey(event): {{Kind: EventKindGroup, GroupID: "group-1", MessageID: "sticker", Time: 2, Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"summary": "[无语]", "cached_file": stickerPath, imageContentSHA256Key: imageBytesSHA256(body),
		}}}}},
	}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8, stickerSettingIncludeGeneric: true})

	ctx := withOutboundTurn(context.Background(), "turn-1")
	output, err := tool.Run(ctx, map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	var search stickerToolResult
	if err := json.Unmarshal([]byte(output), &search); err != nil || len(search.Candidates) != 1 {
		t.Fatalf("search=%s err=%v", output, err)
	}
	if _, err := tool.Run(ctx, map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID}); err != nil {
		t.Fatal(err)
	}
	delivery := outboundTurnFromContext(ctx).delivery()
	if delivery.Images != 1 || len(delivery.Media) != 1 {
		t.Fatalf("delivery = %#v", delivery)
	}
	if media := delivery.Media[0]; media.Kind != "image" || media.Source != stickerPath || media.Label != "[无语]" {
		t.Fatalf("media = %#v", media)
	}
}

// 发给桥的表情包会换成十分钟就过期的分享地址；事件记录得留本地路径，否则 WebUI
// 过一会儿就既认不回文件、也拉不到桥视角的主机名，表情包显示成「图片不可用」。
func TestStickerToolSendRecordsLocalPathInsteadOfShareURL(t *testing.T) {
	dir := t.TempDir()
	stickerPath := filepath.Join(dir, "sticker.gif")
	body := []byte("sticker-image")
	if err := os.WriteFile(stickerPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{
		sessionKey(event): {{Kind: EventKindGroup, GroupID: "group-1", MessageID: "sticker", Time: 2, Segments: []MessageSegment{{Type: "image", Data: map[string]string{
			"summary": "[无语]", "cached_file": stickerPath, imageContentSHA256Key: imageBytesSHA256(body),
		}}}}},
	}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	runtime.SetLocalMediaSharer(NewLocalMediaStore("http://host.docker.internal:18080/media/resolver"))
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8, stickerSettingIncludeGeneric: true})

	ctx := withOutboundTurn(context.Background(), "turn-1")
	output, err := tool.Run(ctx, map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	var search stickerToolResult
	if err := json.Unmarshal([]byte(output), &search); err != nil || len(search.Candidates) != 1 {
		t.Fatalf("search=%s err=%v", output, err)
	}
	if _, err := tool.Run(ctx, map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(fmt.Sprint(sent[0].ImageURLs, sent[0].Segments), "http://host.docker.internal:18080/media/resolver/") {
		t.Fatalf("桥收到的应是分享地址: %#v", sent)
	}
	delivery := outboundTurnFromContext(ctx).delivery()
	if len(delivery.Media) != 1 {
		t.Fatalf("delivery = %#v", delivery)
	}
	if media := delivery.Media[0]; media.Source != stickerPath || media.Label != "[无语]" {
		t.Fatalf("media = %#v", media)
	}
}

// 内联图片（生图常见的 data URI）不往事件表里塞，只标出来；超出上限的只计数。
func TestOutboundTurnRecordsImageSourcesWithinLimit(t *testing.T) {
	turn := &outboundTurn{id: "t"}
	turn.recordSentMessage(OutgoingMessage{
		ImageURLs:   []string{"data:image/png;base64,AAAA", "/tmp/a.png"},
		ImageLabels: []string{"生成的图"},
		Segments:    []MessageSegment{{Type: "image", Data: map[string]string{"file": "https://example.com/b.png", "summary": "[b]"}}},
	})
	media := turn.delivery().Media
	if len(media) != 3 || !media[0].Inline || media[0].Source != "" || media[0].Label != "生成的图" {
		t.Fatalf("media = %#v", media)
	}
	if media[1].Source != "/tmp/a.png" || media[2].Source != "https://example.com/b.png" || media[2].Label != "[b]" {
		t.Fatalf("media = %#v", media)
	}
	many := make([]string, maxOutboundMediaPerTurn+5)
	for index := range many {
		many[index] = "/tmp/x.png"
	}
	turn.recordSentMessage(OutgoingMessage{ImageURLs: many})
	if got := turn.delivery(); len(got.Media) != maxOutboundMediaPerTurn || got.Images != 3+len(many) {
		t.Fatalf("media = %d images = %d", len(got.Media), got.Images)
	}
}

func TestStickerToolSearchesThenSendsOnlyCurrentConversationSticker(t *testing.T) {
	dir := t.TempDir()
	currentPath := filepath.Join(dir, "current.gif")
	otherPath := filepath.Join(dir, "other.gif")
	privatePath := filepath.Join(dir, "private.gif")
	normalPath := filepath.Join(dir, "normal.png")
	contents := map[string][]byte{
		currentPath: []byte("current-image"), otherPath: []byte("other-image"),
		privatePath: []byte("private-image"), normalPath: []byte("normal-image"),
	}
	for path, body := range contents {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	currentHash := imageBytesSHA256(contents[currentPath])
	otherHash := imageBytesSHA256(contents[otherPath])
	privateHash := imageBytesSHA256(contents[privatePath])
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{
		sessionKey(event): {
			{Kind: EventKindGroup, GroupID: "group-1", MessageID: "normal", Time: 1, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[图片]", "cached_file": normalPath}}}},
			{Kind: EventKindGroup, GroupID: "group-1", MessageID: "sticker", Time: 2, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]", "cached_file": currentPath, imageContentSHA256Key: currentHash}}}},
		},
		"group:group-2": {
			{Kind: EventKindGroup, GroupID: "group-2", MessageID: "private", Time: 3, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]", "cached_file": otherPath, imageContentSHA256Key: otherHash}}}},
		},
		"private:other-user": {
			{Kind: EventKindPrivate, UserID: "other-user", MessageID: "private-chat", Time: 4, Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]", "cached_file": privatePath, imageContentSHA256Key: privateHash}}}},
		},
	}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	// 两个共享开关都关掉时只认当前会话的表情包。
	tool := newDianaStickerTool(runtime, event, SettingValues{
		stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8, stickerSettingIncludeGeneric: true,
		stickerSettingCrossGroup: false, stickerSettingCrossPrivate: false,
	})

	output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	var search stickerToolResult
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Candidates) != 1 || search.Candidates[0].Name != "无语" || search.Candidates[0].MessageID == "private" {
		t.Fatalf("search=%#v", search)
	}
	if len(channel.sentSnapshot()) != 0 {
		t.Fatal("search unexpectedly sent a sticker")
	}

	output, err = tool.Run(context.Background(), map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	var sent stickerToolResult
	if err := json.Unmarshal([]byte(output), &sent); err != nil {
		t.Fatal(err)
	}
	messages := channel.sentSnapshot()
	if !sent.OK || sent.Action != "sent" || len(messages) != 1 || sentStickerPath(messages[0]) != currentPath {
		t.Fatalf("sent=%#v messages=%#v", sent, messages)
	}

	output, err = tool.Run(context.Background(), map[string]any{"operation": "send", "sticker_id": stickerShortID(otherHash)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, `"action":"not_sent"`) || len(channel.sentSnapshot()) != 1 {
		t.Fatalf("foreign sticker was not rejected: %s", output)
	}

	crossGroupTool := newDianaStickerTool(runtime, event, SettingValues{
		stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8,
		stickerSettingIncludeGeneric: true, stickerSettingCrossGroup: true, stickerSettingCrossPrivate: false,
	})
	output, err = crossGroupTool.Run(context.Background(), map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Candidates) != 2 || search.Candidates[0].Scope == search.Candidates[1].Scope {
		t.Fatalf("cross-group search=%#v", search)
	}

	crossPrivateTool := newDianaStickerTool(runtime, event, SettingValues{
		stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8,
		stickerSettingIncludeGeneric: true, stickerSettingCrossGroup: false, stickerSettingCrossPrivate: true,
	})
	output, err = crossPrivateTool.Run(context.Background(), map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Candidates) != 2 || search.Candidates[0].Scope == search.Candidates[1].Scope {
		t.Fatalf("cross-private search=%#v", search)
	}

	// 没配过共享开关时默认跨群、跨私聊都能搜到。
	defaultTool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingHistoryLimit: 1000, stickerSettingSearchResults: 8, stickerSettingIncludeGeneric: true})
	output, err = defaultTool.Run(context.Background(), map[string]any{"operation": "search", "query": "无语"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	scopes := map[string]bool{}
	for _, candidate := range search.Candidates {
		scopes[candidate.Scope] = true
	}
	if len(search.Candidates) != 3 || !scopes["current_conversation"] || !scopes["shared_group"] || !scopes["shared_private"] {
		t.Fatalf("default search=%#v", search)
	}
}

func TestStickerToolCanExcludeGenericAnimatedCandidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "generic.gif")
	if err := os.WriteFile(path, []byte("gif"), 0o600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{sessionKey(event): {
		{Kind: EventKindPrivate, UserID: "user", MessageID: "generic", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[动画表情]", "cached_file": path}}}},
	}}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingIncludeGeneric: false})
	output, err := tool.Run(context.Background(), map[string]any{"operation": "search"})
	if err != nil {
		t.Fatal(err)
	}
	var result stickerToolResult
	if err := json.Unmarshal([]byte(output), &result); err != nil || len(result.Candidates) != 0 {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// 关键词检索：多个词任一命中就算，名称和标签命中比简介命中分高；一个都不沾的不算命中。
func TestRankStickerCandidatesMatchesAnyKeywordAndPrefersTags(t *testing.T) {
	candidates := []stickerCandidate{
		{ID: "recent", Summary: "动画表情", Description: "一只猫坐着", EventTime: 30},
		{ID: "tagged", Summary: "动画表情", Tags: []string{"安慰", "抱抱"}, EventTime: 10},
		{ID: "described", Summary: "动画表情", Description: "小熊伸手摸头", EventTime: 20},
	}
	rankStickerCandidates(candidates, "安慰 摸头 心疼", 100)
	if candidates[0].ID != "tagged" || candidates[1].ID != "described" || candidates[2].Score != 0 {
		t.Fatalf("ranking = %#v", candidates)
	}
	if candidates[0].Score <= candidates[1].Score || candidates[1].Score <= 0 {
		t.Fatalf("scores = %v %v", candidates[0].Score, candidates[1].Score)
	}
}

// 发过的表情包降低再被选中的欲望（思路照 vector_meme）：本会话最近 10 次发过的大幅降权，
// 被更新的发送挤出窗口后恢复；10 分钟内刚发的再降一截；累计发得多的持续小幅降权。
func TestRankStickerCandidatesPenalizesRepeats(t *testing.T) {
	now := int64(1_000_000)
	base := func() []stickerCandidate {
		return []stickerCandidate{
			{ID: "sent", Summary: "无语", EventTime: 20, LastSentAt: now - 3600},
			{ID: "fresh", Summary: "无语", EventTime: 10},
		}
	}
	candidates := base()
	rankStickerCandidates(candidates, "无语", now)
	if candidates[0].ID != "fresh" || !candidates[1].RecentlySent || candidates[1].Score >= candidates[0].Score*0.4 {
		t.Fatalf("recent window: %v", stickerCandidateScores(candidates))
	}

	// 之后又发了 10 张别的，它被挤出最近窗口，只剩累计次数的轻微降权。
	candidates = base()
	for index := 0; index < stickerRecentSendCount; index++ {
		candidates = append(candidates, stickerCandidate{ID: fmt.Sprintf("other-%d", index), Summary: "别的", LastSentAt: now - int64(60*(index+1))})
	}
	candidates[0].SentCount = 1
	rankStickerCandidates(candidates, "无语", now)
	if candidates[0].ID != "fresh" || candidates[1].ID != "sent" || candidates[1].RecentlySent {
		t.Fatalf("after window: %v", stickerCandidateScores(candidates))
	}
	if ratio := candidates[1].Score / candidates[0].Score; ratio < 0.94 || ratio > 0.96 {
		t.Fatalf("one past send should cost ~5%%, ratio=%.3f", ratio)
	}

	// 累计发了很多次：降权到底是 70%。
	if got := stickerRepeatFactor(stickerCandidate{SentCount: 20}, now); got != stickerUsagePenaltyFloor {
		t.Fatalf("usage floor = %v", got)
	}
	// 10 分钟内刚发过：最近发过 0.35 × 刚发过 0.5。
	if got := stickerRepeatFactor(stickerCandidate{RecentlySent: true, LastSentAt: now - 60}, now); math.Abs(got-stickerRecentSendFactor*stickerJustSentFactor) > 1e-9 {
		t.Fatalf("just sent factor = %v", got)
	}
	// 刚在别的群发过：降到一半；过一个半衰期回到 75%；一天后几乎不影响。
	for _, step := range []struct {
		age  int64
		want float64
	}{{0, 0.5}, {stickerElsewhereHalfLifeSecs, 0.75}, {24 * 3600, 1 - 0.5/16}} {
		if got := stickerRepeatFactor(stickerCandidate{ElsewhereLastSentAt: now - step.age}, now); math.Abs(got-step.want) > 1e-9 {
			t.Fatalf("elsewhere age=%d factor=%v want %v", step.age, got, step.want)
		}
	}
	// 本会话发得更晚时只按本会话算，不再叠别处的。
	if got := stickerRepeatFactor(stickerCandidate{LastSentAt: now - 3600, ElsewhereLastSentAt: now - 7200}, now); got != 1 {
		t.Fatalf("elsewhere older than local send = %v", got)
	}
}

// 命中的排在前面；不够时随机补位，没发过的先补，发过的其次，最近发过的最后。
func TestSelectStickerCandidatesFillsUnusedBeforeUsed(t *testing.T) {
	candidates := []stickerCandidate{
		{ID: "hit", Score: 10},
		{ID: "recent", RecentlySent: true, LastSentAt: 90},
		{ID: "used", SentCount: 3, LastSentAt: 10},
		{ID: "a"}, {ID: "b"},
	}
	first := func(int) int { return 0 }
	picked, matched := selectStickerCandidates(candidates, 4, 100, first)
	if matched != 1 || strings.Join(stickerCandidateIDs(picked), ",") != "hit,a,b,used" {
		t.Fatalf("picked = %v matched=%d", stickerCandidateIDs(picked), matched)
	}
	picked, _ = selectStickerCandidates(candidates, 5, 100, first)
	if picked[4].ID != "recent" {
		t.Fatalf("picked = %v", stickerCandidateIDs(picked))
	}
}

func stickerCandidateScores(candidates []stickerCandidate) []string {
	out := make([]string, len(candidates))
	for index, candidate := range candidates {
		out[index] = fmt.Sprintf("%s=%.2f", candidate.ID, candidate.Score)
	}
	return out
}

// 命中太多时在前几名里加权抽，不是永远同一批；分数最高的仍然排在返回列表前面。
func TestSelectStickerCandidatesSamplesAmongTopMatches(t *testing.T) {
	var candidates []stickerCandidate
	for index := 0; index < 10; index++ {
		candidates = append(candidates, stickerCandidate{ID: string(rune('a' + index)), Score: float64(100 - index)})
	}
	last := func(n int) int { return n - 1 }
	picked, matched := selectStickerCandidates(candidates, 2, 0, last)
	if matched != 2 || len(picked) != 2 {
		t.Fatalf("picked = %#v", picked)
	}
	for _, candidate := range picked {
		if candidate.Score < 97 {
			t.Fatalf("picked outside top pool: %#v", picked)
		}
	}
	if picked[0].Score < picked[1].Score {
		t.Fatalf("picked not ordered: %#v", picked)
	}
}

func TestParseStickerAnnotation(t *testing.T) {
	gist, tags, category := parseStickerAnnotation("猫猫翻白眼，表示对离谱发言很无语。 分类：动物 标签：无语、翻白眼、离谱，猫猫。")
	if gist != "猫猫翻白眼，表示对离谱发言很无语。" || strings.Join(tags, "|") != "无语|翻白眼|离谱|猫猫" || category != "动物" {
		t.Fatalf("gist=%q tags=%q category=%q", gist, tags, category)
	}
	// 分类写在标签后面、用了近义说法也认。
	gist, tags, category = parseStickerAnnotation("少女捂脸害羞。 标签：害羞、捂脸 分类：动漫角色")
	if gist != "少女捂脸害羞。" || strings.Join(tags, "|") != "害羞|捂脸" || category != "二次元" {
		t.Fatalf("gist=%q tags=%q category=%q", gist, tags, category)
	}
	gist, tags, category = parseStickerAnnotation("只有简介没有标签")
	if gist != "只有简介没有标签" || tags != nil || category != "" {
		t.Fatalf("gist=%q tags=%q category=%q", gist, tags, category)
	}
}

// 资产库带出的标签交给 Agent；发送后记下这次发送；已有通用描述但没标注过的，后台补标签。
func TestStickerToolUsesAssetTagsRecordsSendAndTagsInBackground(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) (string, string) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path, imageBytesSHA256(body)
	}
	taggedPath, taggedHash := write("tagged.gif", []byte("tagged"))
	plainPath, plainHash := writeRecallImageFixture(t)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "request"}
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}, assets: []StickerAsset{
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g", MessageID: "m1", EventTime: 1,
			Summary: "动画表情", Path: taggedPath, ContentSHA256: taggedHash, Tagged: true, Gist: "摸摸头安慰", Tags: []string{"安慰", "摸头"}},
		{Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g", MessageID: "m2", EventTime: 2,
			Summary: "动画表情", Path: plainPath, ContentSHA256: plainHash, Description: "一张系统面板截图"},
	}}
	provider := &recallImageVisionProvider{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	tool := newDianaStickerTool(runtime, event, SettingValues{stickerSettingSearchResults: 8})

	output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "安慰 心疼"})
	if err != nil {
		t.Fatal(err)
	}
	var search stickerToolResult
	if err := json.Unmarshal([]byte(output), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Candidates) != 2 || !search.Candidates[0].Matched || search.Candidates[0].Description != "摸摸头安慰" ||
		strings.Join(search.Candidates[0].Tags, "|") != "安慰|摸头" || search.Candidates[1].Matched {
		t.Fatalf("search = %s", output)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	sent := append([]string(nil), store.sent...)
	store.mu.Unlock()
	if len(sent) != 1 || sent[0] != sessionKey(event)+"/"+taggedHash {
		t.Fatalf("sent = %#v", sent)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := store.taggedSnapshot(plainHash); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("untagged candidate was not tagged in background")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := store.taggedSnapshot(taggedHash); ok {
		t.Fatal("already tagged candidate was tagged again")
	}
}

type stickerPruneTestStore struct {
	stickerHistoryStore
	mu       sync.Mutex
	sessions []string
	capacity int
	// profiles/profileCapacity 记下按机器人总上限修剪的调用。
	profiles        []string
	profileCapacity int
}

func (s *stickerPruneTestStore) PruneStickerAssets(_ context.Context, session string, capacity int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = append(s.sessions, session)
	s.capacity = capacity
	return 0, nil
}

func (s *stickerPruneTestStore) PruneProfileStickerAssets(_ context.Context, profileID string, capacity int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.profiles = append(s.profiles, profileID)
	s.profileCapacity = capacity
	return 0, nil
}

// 收到带表情包的消息落库后按插件上限修剪这个会话的表情包库；纯文字消息不触发。
func TestPersistMessageEventPrunesStickerLibrary(t *testing.T) {
	store := &stickerPruneTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	text := MessageEvent{Kind: EventKindGroup, GroupID: "g", MessageID: "t", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "hi"}}}}
	runtime.persistMessageEvent(text)
	sticker := MessageEvent{Kind: EventKindGroup, GroupID: "g", MessageID: "s", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]"}}}}
	runtime.persistMessageEvent(sticker)
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.sessions) != 1 || store.sessions[0] != sessionKey(sticker) || store.capacity != stickerDefaultLibraryCapacity {
		t.Fatalf("prune calls = %#v capacity=%d", store.sessions, store.capacity)
	}
	if len(store.profiles) != 1 || store.profiles[0] != sticker.ProfileID || store.profileCapacity != stickerDefaultProfileCapacity {
		t.Fatalf("profile prune calls = %#v capacity=%d", store.profiles, store.profileCapacity)
	}
}

func stickerLimitTestTool(t *testing.T, runtime *Runtime, event MessageEvent, settings SettingValues) (*dianaStickerTool, func() string) {
	t.Helper()
	tool := newDianaStickerTool(runtime, event, settings)
	sendOne := func() string {
		output, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "无语"})
		if err != nil {
			t.Fatal(err)
		}
		var search stickerToolResult
		if err := json.Unmarshal([]byte(output), &search); err != nil {
			t.Fatal(err)
		}
		if search.Action == "limited" {
			return output
		}
		if len(search.Candidates) == 0 {
			t.Fatalf("search = %s", output)
		}
		output, err = tool.Run(context.Background(), map[string]any{"operation": "send", "sticker_id": search.Candidates[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		return output
	}
	return tool, sendOne
}

// 发送频率上限：一轮默认只发一张；同一会话一小时内到了上限，新的一轮连搜索都直接返回，
// 不再读库、不调识图；别的会话不受影响。
func TestStickerToolEnforcesTurnAndHourlySendLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sticker.gif")
	body := []byte("limit-sticker")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	segment := func() []MessageSegment {
		return []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]", "cached_file": path, imageContentSHA256Key: imageBytesSHA256(body)}}}
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u", MessageID: "request"}
	other := MessageEvent{Kind: EventKindGroup, GroupID: "g2", UserID: "u", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{
		sessionKey(event): {{Kind: EventKindGroup, GroupID: "g1", MessageID: "s", Time: 1, Segments: segment()}},
		sessionKey(other): {{Kind: EventKindGroup, GroupID: "g2", MessageID: "s", Time: 1, Segments: segment()}},
	}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	settings := SettingValues{stickerSettingHourlyLimit: 2}

	_, sendOne := stickerLimitTestTool(t, runtime, event, settings)
	if output := sendOne(); !strings.Contains(output, `"action":"sent"`) {
		t.Fatalf("first send = %s", output)
	}
	if output := sendOne(); !strings.Contains(output, `"action":"limited"`) || !strings.Contains(output, "单轮上限") {
		t.Fatalf("second send in same turn = %s", output)
	}
	_, nextTurn := stickerLimitTestTool(t, runtime, event, settings)
	if output := nextTurn(); !strings.Contains(output, `"action":"sent"`) {
		t.Fatalf("next turn send = %s", output)
	}
	_, thirdTurn := stickerLimitTestTool(t, runtime, event, settings)
	if output := thirdTurn(); !strings.Contains(output, `"action":"limited"`) || !strings.Contains(output, "最近一小时已发 2 张") {
		t.Fatalf("hourly limit = %s", output)
	}
	_, otherTurn := stickerLimitTestTool(t, runtime, other, settings)
	if output := otherTurn(); !strings.Contains(output, `"action":"sent"`) {
		t.Fatalf("other conversation = %s", output)
	}
	if sent := channel.sentSnapshot(); len(sent) != 3 {
		t.Fatalf("sent = %d", len(sent))
	}

	// 填 0 不限每小时张数。
	_, unlimited := stickerLimitTestTool(t, runtime, event, SettingValues{stickerSettingHourlyLimit: 0})
	if output := unlimited(); !strings.Contains(output, `"action":"sent"`) {
		t.Fatalf("unlimited = %s", output)
	}
}

// 占了名额但没发出去要退回，过了一小时的旧记录不再占名额。
func TestStickerSendLimiterReleasesAndExpires(t *testing.T) {
	var limiter stickerSendLimiter
	now := time.Unix(100000, 0)
	release, ok := limiter.reserve("s", now, 1)
	if !ok {
		t.Fatal("first reserve refused")
	}
	if _, ok := limiter.reserve("s", now, 1); ok {
		t.Fatal("reserve over limit accepted")
	}
	if full, wait := limiter.full("s", now.Add(10*time.Minute), 1); !full || wait != 50*time.Minute {
		t.Fatalf("full=%v wait=%v", full, wait)
	}
	release()
	if _, ok := limiter.reserve("s", now, 1); !ok {
		t.Fatal("released slot not reusable")
	}
	if full, _ := limiter.full("s", now.Add(stickerSendRateWindow), 1); full {
		t.Fatal("expired send still counted")
	}
}

// 表情包工具是按需加载的，目录每行只留 120 字：什么时候该发必须写在最前面，被截掉就等于没写。
func TestStickerCatalogLineKeepsWhenToUse(t *testing.T) {
	registry := agent.NewToolRegistry()
	registry.Register(newDianaStickerTool(nil, MessageEvent{}, nil))
	line := registry.SystemPromptCatalog()
	for _, want := range []string{"接梗", "安慰", "被要表情包时必用"} {
		if !strings.Contains(line, want) {
			t.Fatalf("catalog line lost %q: %s", want, line)
		}
	}
}

// 什么时候配表情包写在 send 的 sticker 字段说明里（每步都带完整定义），系统提示词
// 不再另写一段；auto 顺序的那句仍随工具注入。
func TestStickerUsageLivesInFinalizeField(t *testing.T) {
	desc := stickerFinalizeField().Description
	for _, want := range []string{"像群友一样", "配不配由你按聊天判断", "发完不解释"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("sticker 字段说明缺 %q：%s", want, desc)
		}
	}
	runtime := NewRuntime(BotConfig{StickerReplyOrder: StickerReplyOrderAuto}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "1"}
	registry := agent.NewToolRegistry()
	registry.Register(newDianaStickerTool(runtime, event, nil))
	head, _ := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, registry)
	if !strings.Contains(head, promptStickerInvite) || strings.Contains(head, "表情包发出去就算说完了") {
		t.Fatal("系统提示词里只留一句表情包邀请，用法在 sticker 字段说明里")
	}
	if !strings.Contains(head, stickerReplyOrderPrompt(StickerReplyOrderAuto)) {
		t.Fatal("auto 顺序规则应随表情包工具注入")
	}
	bare, _ := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, agent.NewToolRegistry())
	if strings.Contains(bare, "sticker_order") {
		t.Fatal("sticker order rule injected without the tool")
	}
}

// sentStickerPath 取出一条发送里的表情包文件：QQ 上是带 sub_type=1 的图片消息段，其他平台是普通图片。
func sentStickerPath(message OutgoingMessage) string {
	for _, segment := range message.Segments {
		if segment.Type == "image" && segment.Data["sub_type"] == "1" {
			return segment.Data["file"]
		}
	}
	if len(message.ImageURLs) == 1 {
		return message.ImageURLs[0]
	}
	return ""
}

// QQ 上按表情包形式发（小尺寸、能添加到表情），不是大图；其他平台照旧发图片。
func TestStickerOutgoingMessageUsesQQStickerForm(t *testing.T) {
	candidate := stickerCandidate{Path: "/cache/a.gif", Summary: "无语"}
	qq := stickerOutgoingMessage(PlatformOneBotV11, "", candidate)
	if len(qq.ImageURLs) != 0 || len(qq.Segments) != 1 || qq.Segments[0].Data["sub_type"] != "1" || qq.Segments[0].Data["summary"] != "[无语]" || qq.Segments[0].Data["file"] != "/cache/a.gif" {
		t.Fatalf("qq = %#v", qq)
	}
	if segments := buildOutgoingSegments(qq); len(segments) != 1 || segments[0]["type"] != "image" {
		t.Fatalf("onebot segments = %#v", segments)
	}
	generic := stickerOutgoingMessage(PlatformTelegram, "", stickerCandidate{Path: "/cache/a.gif"})
	if len(generic.Segments) != 0 || len(generic.ImageURLs) != 1 || generic.ImageLabels[0] != "表情包" {
		t.Fatalf("telegram = %#v", generic)
	}
}

// 按表情包形式发的图片消息段也要把本地路径换成分享地址：接入端跑在容器里读不到宿主机文件。
// cached_file 会在组装 OneBot 消息时盖掉 file，所以不能留。Telegram 同进程上传，保持原路径。
func TestResolveOutgoingLocalImagesSharesStickerSegments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.gif")
	if err := os.WriteFile(path, []byte("gif"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetLocalMediaSharer(&recordingLocalMediaSharer{url: "http://host.docker.internal:18080/media/token"})
	msg := stickerOutgoingMessage(PlatformOneBotV11, "", stickerCandidate{Path: path, Summary: "无语"})
	msg.Platform = PlatformOneBotV11
	resolved := rt.resolveOutgoingLocalImages(msg)
	data := resolved.Segments[0].Data
	if data["file"] != "http://host.docker.internal:18080/media/token" || data["cached_file"] != "" || data["sub_type"] != "1" {
		t.Fatalf("resolved = %#v", data)
	}
	if msg.Segments[0].Data["file"] != path {
		t.Fatal("caller's message was mutated")
	}
	built := buildOutgoingSegments(resolved)
	if file := built[0]["data"].(map[string]string)["file"]; file != "http://host.docker.internal:18080/media/token" {
		t.Fatalf("onebot file = %q", file)
	}
	msg.Platform = PlatformTelegram
	if got := rt.resolveOutgoingLocalImages(msg); got.Segments[0].Data["file"] != path {
		t.Fatalf("telegram path changed: %#v", got.Segments[0].Data)
	}
}

// 默认不限每小时张数：没配过设置的会话，连续多轮都能发（每轮仍然最多一张）。
func TestStickerHourlyLimitDefaultsToUnlimited(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.gif")
	body := []byte("default-unlimited")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g-unlimited", UserID: "u", MessageID: "request"}
	store := &stickerHistoryStore{events: map[string][]MessageEvent{sessionKey(event): {{
		Kind: EventKindGroup, GroupID: "g-unlimited", MessageID: "s", Time: 1,
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"summary": "[无语]", "cached_file": path, imageContentSHA256Key: imageBytesSHA256(body)}}},
	}}}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	for turn := 0; turn < 15; turn++ {
		_, sendOne := stickerLimitTestTool(t, runtime, event, nil)
		if output := sendOne(); !strings.Contains(output, `"action":"sent"`) {
			t.Fatalf("turn %d: %s", turn+1, output)
		}
	}
}

func stickerPagingTestTool(t *testing.T, count int, description string) *dianaStickerTool {
	t.Helper()
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "request"}
	store := &stickerAssetTestStore{stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}}}
	dir := t.TempDir()
	for index := range count {
		body := []byte(fmt.Sprintf("sticker-%d", index))
		path := filepath.Join(dir, fmt.Sprintf("%d.gif", index))
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		store.assets = append(store.assets, StickerAsset{
			Session: sessionKey(event), Kind: EventKindGroup, GroupID: "g", MessageID: fmt.Sprintf("m%d", index), EventTime: int64(index + 1),
			Summary: fmt.Sprintf("无语%d", index), Path: path, ContentSHA256: imageBytesSHA256(body),
			Tagged: true, CategoryKnown: true, Gist: description, Tags: []string{"无语"},
		})
	}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	return newDianaStickerTool(runtime, event, SettingValues{stickerSettingSearchResults: 8})
}

func runStickerSearch(t *testing.T, ctx context.Context, tool *dianaStickerTool, input map[string]any) stickerToolResult {
	t.Helper()
	input["operation"] = "search"
	output, err := tool.Run(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	var result stickerToolResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	return result
}

// 命中多于每页条数（插件设置）时报出全部命中数和剩余数，more=true 续读给出本轮没给过的，读完 has_more=false。
func TestStickerSearchReportsTotalAndContinuesWithMore(t *testing.T) {
	tool := stickerPagingTestTool(t, 5, "翻白眼")
	tool.settings = SettingValues{stickerSettingSearchResults: 2}
	first := runStickerSearch(t, context.Background(), tool, map[string]any{"query": "无语"})
	if len(first.Candidates) != 2 || first.TotalMatched == nil || *first.TotalMatched != 5 || first.RemainingMatched != 3 || !first.HasMore ||
		!strings.Contains(first.Message, "more=true") {
		t.Fatalf("first = %#v", first)
	}
	seen := map[string]bool{}
	for _, candidate := range first.Candidates {
		seen[candidate.ID] = true
	}
	second := runStickerSearch(t, context.Background(), tool, map[string]any{"query": "无语", "more": true})
	if len(second.Candidates) != 2 || second.RemainingMatched != 1 || !second.HasMore {
		t.Fatalf("second = %#v", second)
	}
	third := runStickerSearch(t, context.Background(), tool, map[string]any{"query": "无语", "more": true})
	if len(third.Candidates) != 1 || third.RemainingMatched != 0 || third.HasMore || *third.TotalMatched != 5 {
		t.Fatalf("third = %#v", third)
	}
	for _, candidate := range append(second.Candidates, third.Candidates...) {
		if seen[candidate.ID] {
			t.Fatalf("candidate %s returned twice", candidate.ID)
		}
		seen[candidate.ID] = true
	}
	// 本轮前几页给过的 id 仍然能发。
	for _, candidate := range first.Candidates {
		if _, ok := tool.searchedCandidate(candidate.ID); !ok {
			t.Fatalf("first page candidate %s forgotten", candidate.ID)
		}
	}
}

// 简介整段给出，不截断；装不下单次上限的候选整条留到下一页，并计入剩余数。
func TestStickerSearchKeepsFullDescriptionsAndPagesByBudget(t *testing.T) {
	description := strings.Repeat("一只猫翻着白眼看向镜头，", 40)
	tool := stickerPagingTestTool(t, 6, description)
	tool.settings = SettingValues{stickerSettingSearchResults: 6}
	ctx := agent.WithToolOutputBudget(context.Background(), 3000)
	first := runStickerSearch(t, ctx, tool, map[string]any{"query": "无语"})
	if len(first.Candidates) == 0 || len(first.Candidates) >= 6 || first.RemainingMatched != 6-len(first.Candidates) || !first.HasMore {
		t.Fatalf("first page = %d candidates remaining=%d", len(first.Candidates), first.RemainingMatched)
	}
	if first.Candidates[0].Description != description {
		t.Fatalf("description was cut: %q", first.Candidates[0].Description)
	}
	total := len(first.Candidates)
	for page := first; page.HasMore; {
		page = runStickerSearch(t, ctx, tool, map[string]any{"query": "无语", "more": true})
		if len(page.Candidates) == 0 {
			t.Fatalf("empty continuation page: %#v", page)
		}
		total += len(page.Candidates)
	}
	if total != 6 {
		t.Fatalf("read %d candidates, want 6", total)
	}
}
