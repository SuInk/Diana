// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestDianaChatHistoryToolRecentKeepsNewestEventsWhenMemoryExceedsLimit(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	for index := 1; index <= 6; index++ {
		runtime.remember(chatHistoryTextEvent(int64(index), "alice", "Alice", fmt.Sprintf("message-%d", index), fmt.Sprintf("消息 %d", index)))
	}

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "recent", "limit": 3},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if got := historyLineIDs(result); strings.Join(got, ",") != "message-4,message-5,message-6" {
		t.Fatalf("recent message ids = %q", got)
	}
}

func TestDianaChatHistoryToolSearchDefersNearbyAnswerToAround(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	base := time.Date(2026, 8, 22, 12, 46, 45, 0, time.Local).Unix()
	for _, event := range []MessageEvent{
		chatHistoryTextEvent(base, "owner", "主人", "praise", "这酒店洗衣服务真不错，我一放门口就知道我要洗衣服"),
		chatHistoryTextEvent(base+12, "owner", "主人", "comparison", "全季都没这服务"),
		chatHistoryTextEvent(base+31, "friend", "群友", "question", "什么酒店"),
		chatHistoryTextEvent(base+275, "owner", "主人", "answer", "维也纳"),
	} {
		runtime.remember(event)
	}

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "search", "query": "酒店", "all_time": true},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	ids := historyLineIDs(result)
	if len(ids) != 2 || !slices.Contains(ids, "praise") {
		t.Fatalf("search messages = %q", result.Messages)
	}
	raw, err = newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(context.Background(), map[string]any{"operation": "around", "message_id": "praise", "before": 0, "after": 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if lines := historyLines(result); len(lines) != 4 || !strings.HasSuffix(lines[3], ": 维也纳") {
		t.Fatalf("expanded answer = %q", result.Messages)
	}
}

func TestMergeMessageHistoryKeepsChronologicalNewestWindow(t *testing.T) {
	event := func(at int64, id string) MessageEvent {
		return chatHistoryTextEvent(at, "alice", "Alice", id, id)
	}
	tests := []struct {
		name   string
		memory []MessageEvent
		stored []MessageEvent
		limit  int
		want   string
	}{
		{
			name:   "memory exceeds limit and stored overlaps newest",
			memory: []MessageEvent{event(1, "m1"), event(2, "m2"), event(3, "m3"), event(4, "m4"), event(5, "m5"), event(6, "m6")},
			stored: []MessageEvent{event(4, "m4"), event(5, "m5"), event(6, "m6")},
			limit:  3,
			want:   "m4,m5,m6",
		},
		{
			name:   "stored only",
			stored: []MessageEvent{event(1, "s1"), event(2, "s2"), event(3, "s3")},
			limit:  2,
			want:   "s2,s3",
		},
		{
			name:   "partial overlap",
			memory: []MessageEvent{event(2, "shared"), event(4, "memory-new")},
			stored: []MessageEvent{event(1, "stored-old"), event(2, "shared"), event(3, "stored-new")},
			limit:  3,
			want:   "shared,stored-new,memory-new",
		},
		{
			name:   "no overlap",
			memory: []MessageEvent{event(4, "memory-new")},
			stored: []MessageEvent{event(1, "stored-old"), event(3, "stored-new")},
			limit:  2,
			want:   "stored-new,memory-new",
		},
		{
			name:   "equal timestamps remain stable",
			memory: []MessageEvent{event(10, "memory-a"), event(10, "memory-b")},
			stored: []MessageEvent{event(10, "stored-a"), event(10, "stored-b")},
			limit:  3,
			want:   "stored-b,memory-a,memory-b",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := mergeMessageHistory(test.memory, test.stored, test.limit)
			if ids := strings.Join(historyMessageIDs(got), ","); ids != test.want {
				t.Fatalf("message ids = %q, want %q", ids, test.want)
			}
		})
	}
}

func historyMessageIDs(events []MessageEvent) []string {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.MessageID)
	}
	return ids
}

func TestDianaChatHistoryToolReadsAroundQuotedMessageBeyondShortContext(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 3}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	for _, event := range []MessageEvent{
		{
			Kind:       EventKindGroup,
			Time:       100,
			GroupID:    "group-1",
			UserID:     "milk",
			SenderName: "Alice",
			MessageID:  "settings-image",
			Segments:   []MessageSegment{{Type: "image", Data: map[string]string{"cached_file": "/tmp/settings.png"}}},
		},
		chatHistoryTextEvent(101, "alice", "Alice", "settings-text", "项目版本可以在设置页查看"),
		chatHistoryTextEvent(102, "bob", "Bob", "quoted", "这个也能查啊"),
		chatHistoryTextEvent(103, "alice", "Alice", "after", "可以"),
	} {
		runtime.remember(event)
	}
	for index := 0; index < 8; index++ {
		runtime.remember(chatHistoryTextEvent(int64(110+index), "other", "其他人", fmt.Sprintf("filler-%d", index), "后续聊天"))
	}
	if history := runtime.contextHistory(MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}); semanticHistoryContainsMessage(history, "quoted") {
		t.Fatal("quoted message unexpectedly remained in short context")
	}

	tool := newDianaChatHistoryTool(runtime, MessageEvent{
		Kind:    EventKindGroup,
		Time:    200,
		GroupID: "group-1",
		UserID:  "owner",
		Quoted: &QuotedMessage{
			MessageID:  "quoted",
			SenderName: "Bob",
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "这个也能查啊"}}},
		},
	})
	raw, err := tool.Run(context.Background(), map[string]any{"operation": "around", "before": 3, "after": 1})
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	lines, ids := historyLines(result), historyLineIDs(result)
	if result.AnchorMessageID != "quoted" || len(lines) != 4 {
		t.Fatalf("result = %#v", result)
	}
	if ids[0] != "settings-image" || !strings.Contains(lines[0], "图片1") || ids[1] != "settings-text" || !strings.HasSuffix(lines[1], ": 项目版本可以在设置页查看") || ids[2] != "quoted" {
		t.Fatalf("messages = %q", result.Messages)
	}
}

// 条数参数不设上限：要多少给多少，超出单次结果上限的部分由分页处理。
func TestDianaChatHistoryToolHasNoCountCaps(t *testing.T) {
	if got := chatHistoryNonNegative(map[string]any{"before": 999}, "before", 4); got != 999 {
		t.Fatalf("before = %d", got)
	}
	if got := chatHistoryNonNegative(map[string]any{"before": 0}, "before", 4); got != 0 {
		t.Fatalf("before 0 = %d", got)
	}
	if got := chatHistoryCount(map[string]any{"limit": 999}, "limit", defaultChatHistoryRecentLimit); got != 999 {
		t.Fatalf("limit = %d", got)
	}
	if got := chatHistoryCount(map[string]any{}, "limit", defaultChatHistoryRecentLimit); got != defaultChatHistoryRecentLimit {
		t.Fatalf("default limit = %d", got)
	}
	if !chatHistoryBool(map[string]any{"all_time": "true"}, "all_time") {
		t.Fatal("all_time string should be accepted")
	}
}

func TestDianaChatHistoryToolReturnsCachedMainAndQuotedImageDescriptions(t *testing.T) {
	mainHash := strings.Repeat("a", 64)
	quotedHash := strings.Repeat("b", 64)
	store := newRecallImageTestStore()
	store.descriptions[mainHash] = ImageDescriptionRecord{ContentSHA256: mainHash, Description: "主消息中的仪表盘截图"}
	store.descriptions[quotedHash] = ImageDescriptionRecord{ContentSHA256: quotedHash, Description: "引用消息中的报错截图"}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "group-1",
		UserID:    "user-1",
		MessageID: "image-history",
		Segments:  []MessageSegment{{Type: "image", Data: map[string]string{imageContentSHA256Key: mainHash}}},
		Quoted: &QuotedMessage{
			MessageID: "quoted-image",
			Segments:  []MessageSegment{{Type: "image", Data: map[string]string{imageContentSHA256Key: quotedHash}}},
		},
	}
	items := newDianaChatHistoryTool(runtime, event).items(context.Background(), []MessageEvent{event})
	if len(items) != 1 || items[0].ImageCount != 1 || items[0].QuotedImageCount != 1 {
		t.Fatalf("history image counts = %#v", items)
	}
	if len(items[0].ImageDescriptions) != 1 || !strings.Contains(items[0].ImageDescriptions[0], "仪表盘") {
		t.Fatalf("main descriptions = %#v", items[0].ImageDescriptions)
	}
	if len(items[0].QuotedImageDescriptions) != 1 || !strings.Contains(items[0].QuotedImageDescriptions[0], "报错") {
		t.Fatalf("quoted descriptions = %#v", items[0].QuotedImageDescriptions)
	}
}

func TestDianaChatHistoryToolCrossGroupSearchRequiresOptInAndKeepsNamespace(t *testing.T) {
	disabled := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &capturingHistorySearchStore{}
	disabled.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, Time: 200, GroupID: "current", UserID: "owner", ContextNamespace: "bot-a"}
	_, err := newDianaChatHistoryTool(disabled, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "长期记忆", "scope": "all", "all_time": true,
	})
	if err == nil || store.calls != 0 {
		t.Fatalf("disabled cross-group search err=%v calls=%d", err, store.calls)
	}

	enabled := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	enabled.SetMessageHistoryStore(store)
	raw, err := newDianaChatHistoryTool(enabled, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "长期记忆", "scope": "all", "all_time": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.calls != 1 || !store.query.CrossSession || store.query.SessionPrefix != "bot-a:group:" || store.query.FromTime != 0 {
		t.Fatalf("captured query = %#v calls=%d", store.query, store.calls)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if len(historyLines(result)) != 1 || !strings.Contains(result.Messages, "[群 other] ") {
		t.Fatalf("result = %#v", result)
	}
}

func TestRuntimeAgentCanQueryHistoryAroundCurrentQuote(t *testing.T) {
	const answer = "这里的“这个”指项目版本也可以在设置页查看。"
	provider := &privacyAwareTestProvider{}
	provider.generate = func(call int, req llm.GenerateRequest) (string, error) {
		switch call {
		case 1:
			hasSearch := false
			for _, tool := range req.Tools {
				hasSearch = hasSearch || tool.Name == "search"
			}
			if !hasSearch {
				return "", fmt.Errorf("search family tool missing from primary prompt")
			}
			return `tool_calls:[{"id":"c1","name":"search","arguments":{"action":"chat","operation":"around","before":3,"after":1}}]`, nil
		case 2:
			if !requestMessagesContain(req.Messages, "项目版本可以在设置页查看") {
				return "", fmt.Errorf("history tool result missing from Agent follow-up")
			}
			return answer, nil
		default:
			return "", fmt.Errorf("unexpected LLM call %d", call)
		}
	}
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{
		BotAccount:              "10000",
		ContextSummaryThreshold: 3,
		AgentEnabled:            true,
	}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	for _, event := range []MessageEvent{
		chatHistoryTextEvent(100, "alice", "Alice", "context", "项目版本可以在设置页查看"),
		chatHistoryTextEvent(101, "bob", "Bob", "quoted", "这个也能查啊"),
	} {
		runtime.remember(event)
	}
	for index := 0; index < 8; index++ {
		runtime.remember(chatHistoryTextEvent(int64(110+index), "other", "其他人", fmt.Sprintf("filler-%d", index), "后续聊天"))
	}
	event := MessageEvent{
		Kind:       EventKindGroup,
		Time:       200,
		SelfID:     "10000",
		GroupID:    "group-1",
		UserID:     "owner",
		SenderName: "TestOwner",
		MessageID:  "question",
		RawMessage: "Diana，这里说的这个是什么",
		Segments:   []MessageSegment{{Type: "reply", Data: map[string]string{"id": "quoted"}}, {Type: "text", Data: map[string]string{"text": "Diana，这里说的这个是什么"}}},
		Quoted: &QuotedMessage{
			MessageID:  "quoted",
			UserID:     "bob",
			SenderName: "Bob",
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "这个也能查啊"}}},
		},
		ToMe: true,
	}
	reply, err := runtime.replyTo(context.Background(), event, event.RawMessage)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSuffix(reply, "。") != strings.TrimSuffix(answer, "。") || len(provider.requests) != 2 {
		t.Fatalf("reply = %q requests = %d", reply, len(provider.requests))
	}
}

func chatHistoryTextEvent(eventTime int64, userID, sender, messageID, text string) MessageEvent {
	return MessageEvent{
		Kind:       EventKindGroup,
		Time:       eventTime,
		GroupID:    "group-1",
		UserID:     userID,
		SenderName: sender,
		MessageID:  messageID,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

type capturingHistorySearchStore struct {
	calls int
	query MessageHistorySearchQuery
	empty bool
}

func (s *capturingHistorySearchStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *capturingHistorySearchStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *capturingHistorySearchStore) SearchMessageEvents(_ context.Context, query MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.calls++
	s.query = query
	if s.empty {
		return nil, 0, nil
	}
	event := chatHistoryTextEvent(100, "alice", "Alice", "old", "长期记忆")
	event.GroupID = "other"
	return []MessageEvent{event}, 1, nil
}

// 「总结昨天 12 点到 17 点」这类请求没有关键词可检索，需要按时间段整段列出。
func TestDianaChatHistoryToolRangeListsWholeWindow(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	noon := time.Date(2026, 8, 19, 12, 0, 0, 0, time.Local).Unix()
	runtime.remember(chatHistoryTextEvent(noon-3600, "alice", "Alice", "before", "窗口之前"))
	runtime.remember(chatHistoryTextEvent(noon+600, "alice", "Alice", "inside-1", "窗口内第一条"))
	runtime.remember(chatHistoryTextEvent(noon+7200, "bob", "Bob", "inside-2", "窗口内第二条"))
	runtime.remember(chatHistoryTextEvent(noon+7*3600, "bob", "Bob", "after", "窗口之后"))

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "range", "from_time": "2026-08-19 12:00", "through_time": "2026-08-19 17:00"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	// 默认 newest，和 tg_messages 默认 desc 一样最新的在前。
	if got := strings.Join(historyLineIDs(result), ","); got != "inside-2,inside-1" {
		t.Fatalf("range message ids = %q", got)
	}
	if result.Total != 2 || result.Limited {
		t.Fatalf("total = %d limited = %v", result.Total, result.Limited)
	}
	if !strings.Contains(result.Window, "2026-08-19 12:00:00") || !strings.Contains(result.Window, "2026-08-19 17:00:00") {
		t.Fatalf("window = %q", result.Window)
	}
}

// 时间段没读完时要给出续读起点，别让模型只拿前一批就下结论。
func TestDianaChatHistoryToolRangePagesWithNextFromTime(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	base := time.Date(2026, 8, 19, 12, 0, 0, 0, time.Local).Unix()
	for index := 1; index <= 5; index++ {
		runtime.remember(chatHistoryTextEvent(base+int64(index)*60, "alice", "Alice", fmt.Sprintf("m%d", index), fmt.Sprintf("消息 %d", index)))
	}

	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"})
	raw, err := tool.Run(context.Background(), map[string]any{
		"operation": "range", "from_time": base, "through_time": base + 3600, "limit": 2, "order": "oldest",
	})
	if err != nil {
		t.Fatal(err)
	}
	var first dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &first); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(historyLineIDs(first), ","); got != "m1,m2" {
		t.Fatalf("first page = %q", got)
	}
	if !first.Limited || first.Total != 5 || first.NextFromTime != base+120+1 {
		t.Fatalf("paging info = %+v", first)
	}

	raw, err = tool.Run(context.Background(), map[string]any{
		"operation": "range", "from_time": first.NextFromTime, "through_time": base + 3600, "limit": 2, "order": "oldest",
	})
	if err != nil {
		t.Fatal(err)
	}
	var second dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &second); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(historyLineIDs(second), ","); got != "m3,m4" {
		t.Fatalf("second page = %q", got)
	}
}

// 不带关键词按时段读时要照 order=newest 从末尾往前读、按游标接着往前翻。生产
// 2026-11-18「总结这周」按天传 newest，这里却写死从旧到新，每天只拿到零点后几分钟。
func TestDianaChatHistoryToolRangeHonorsNewestOrder(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(newSemanticTimelineStore())
	base := time.Date(2026, 8, 19, 0, 0, 0, 0, time.Local).Unix()
	for index := 1; index <= 5; index++ {
		runtime.remember(chatHistoryTextEvent(base+int64(index)*3600, "alice", "Alice", fmt.Sprintf("m%d", index), fmt.Sprintf("消息 %d", index)))
	}
	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"})
	input := map[string]any{"from_time": "2026-08-19 00:00:00", "through_time": "2026-08-19 23:59:59", "order": "newest", "limit": 2}
	var pages []string
	for range 5 {
		raw, err := tool.Run(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		page := decodeHistoryPage(t, raw)
		if page.Order != "newest" || page.NextFromTime != 0 {
			t.Fatalf("page = %+v", page)
		}
		pages = append(pages, strings.Join(historyLineIDs(page), ","))
		if !page.HasMore {
			break
		}
		input["cursor"] = page.NextCursor
	}
	if got := strings.Join(pages, "|"); got != "m5,m4|m3,m2|m1" {
		t.Fatalf("pages = %q", got)
	}
	// 游标绑定排序：换了 order 的续读要报错，不能悄悄换方向。
	input["order"] = "oldest"
	if _, err := tool.Run(context.Background(), input); err == nil {
		t.Fatal("cursor reused with a different order")
	}
}

// 抽样概览已删掉：总结一整段时用 range 逐条读，条数不设上限，装得下就一次给全。
func TestDianaChatHistoryToolRangeReadsWholeLargeWindow(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(newSemanticTimelineStore())
	base := time.Date(2026, 8, 31, 0, 0, 0, 0, time.Local).Unix()
	for index := 0; index < 120; index++ {
		runtime.remember(chatHistoryTextEvent(base+int64(index)*600, "alice", "Alice", fmt.Sprintf("m%d", index), fmt.Sprintf("第 %d 段发生的事", index)))
	}
	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"})
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "overview"}); err == nil {
		t.Fatal("overview 抽样已删除，应当报错")
	}
	input := map[string]any{"operation": "range", "from_time": base, "through_time": base + 119*600, "limit": 500}
	seen := map[string]bool{}
	for page := 0; page < 10; page++ {
		raw, err := tool.Run(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		var result dianaChatHistoryResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		for _, id := range historyLineIDs(result) {
			if seen[id] {
				t.Fatalf("duplicate %s", id)
			}
			seen[id] = true
		}
		if !result.HasMore {
			break
		}
		if result.NextCursor == "" || result.PageWindow == "" || !strings.Contains(result.Message, "单次结果上限") {
			t.Fatalf("page without continuation: %+v", result)
		}
		input["cursor"] = result.NextCursor
	}
	if len(seen) != 120 {
		t.Fatalf("read %d of 120", len(seen))
	}
}

// 时间段真的没消息时要说清是「没记录」，而不是让模型以为工具坏了或去编内容。
func TestDianaChatHistoryToolRangeReportsEmptyWindow(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(newSemanticTimelineStore())
	runtime.remember(chatHistoryTextEvent(time.Date(2026, 8, 19, 20, 0, 0, 0, time.Local).Unix(), "alice", "Alice", "night", "晚上的消息"))

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "range", "from_time": "2026-08-19 12:00", "through_time": "2026-08-19 17:00"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.Total != 0 || result.Messages != "" {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Message, "没有消息") {
		t.Fatalf("message = %q", result.Message)
	}
}

// 没有 query 的 search 不该报错让模型以为记录是空的，直接按时间段列出来。
func TestDianaChatHistoryToolSearchWithoutQueryFallsBackToRange(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(newSemanticTimelineStore())
	noon := time.Date(2026, 8, 19, 12, 0, 0, 0, time.Local).Unix()
	runtime.remember(chatHistoryTextEvent(noon+600, "alice", "Alice", "inside", "窗口内"))

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "search", "from_time": "2026-08-19 12:00", "through_time": "2026-08-19 17:00"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Action != "range" || len(historyLines(result)) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestChatHistoryTimeValueParsesLocalStringsAndUnixSeconds(t *testing.T) {
	wantNoon := time.Date(2026, 8, 19, 12, 30, 0, 0, time.Local).Unix()
	tests := []struct {
		raw      any
		want     int64
		dateOnly bool
	}{
		{"2026-08-19 12:30", wantNoon, false},
		{"2026-08-19T12:30", wantNoon, false},
		{"2026-08-19 12:30:00", wantNoon, false},
		{"2026-08-19", time.Date(2026, 8, 19, 0, 0, 0, 0, time.Local).Unix(), true},
		{float64(1755600000), 1755600000, false},
		{"1755600000", 1755600000, false},
	}
	for _, test := range tests {
		value, dateOnly, ok := chatHistoryTimeValue(map[string]any{"from_time": test.raw}, "from_time", time.Local)
		if !ok || value != test.want || dateOnly != test.dateOnly {
			t.Fatalf("%v -> (%d, %v, %v), want (%d, %v, true)", test.raw, value, dateOnly, ok, test.want, test.dateOnly)
		}
	}
	if _, _, ok := chatHistoryTimeValue(map[string]any{"from_time": "昨天"}, "from_time", time.Local); ok {
		t.Fatal("unparsable time should not be accepted")
	}
}

// 只给日期的 through_time 要覆盖整天，否则「到昨天」会被截在零点。
func TestDianaChatHistoryToolRangeTreatsDateOnlyThroughAsWholeDay(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(newSemanticTimelineStore())
	runtime.remember(chatHistoryTextEvent(time.Date(2026, 8, 19, 22, 0, 0, 0, time.Local).Unix(), "alice", "Alice", "late", "深夜消息"))

	raw, err := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"}).Run(
		context.Background(),
		map[string]any{"operation": "range", "from_time": "2026-08-19", "through_time": "2026-08-19"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if len(historyLines(result)) != 1 {
		t.Fatalf("date-only window missed the message: %+v", result)
	}
}

func privateCrossGroupSearch(t *testing.T, cfg BotConfig, event MessageEvent) (*capturingHistorySearchStore, error) {
	t.Helper()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &capturingHistorySearchStore{}
	runtime.SetMessageHistoryStore(store)
	_, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "长期记忆", "scope": "all", "all_time": true,
	})
	return store, err
}

// 主人私聊机器人时可以跨群检索。以前私聊一律拒绝，不管开关开没开。
func TestCrossGroupSearchAllowsOwnerInPrivateChat(t *testing.T) {
	store, err := privateCrossGroupSearch(t,
		BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)},
		MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: "owner", ContextNamespace: "bot-a"},
	)
	if err != nil {
		t.Fatalf("主人私聊应当能跨群检索：%v", err)
	}
	// 私聊发起也只能搜同一机器人命名空间下的群，不能碰到别人的私聊。
	if store.calls != 1 || !store.query.CrossSession || store.query.SessionPrefix != "bot-a:group:" {
		t.Fatalf("captured query = %#v calls=%d", store.query, store.calls)
	}
}

// 陌生人私聊不能跨群：检索范围是机器人所在的全部群，放开就能翻自己不在的群。
func TestCrossGroupSearchRejectsNonOwnerInPrivateChat(t *testing.T) {
	store, err := privateCrossGroupSearch(t,
		BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)},
		MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: "stranger", ContextNamespace: "bot-a"},
	)
	if err == nil || store.calls != 0 {
		t.Fatalf("非主人私聊不该跨群检索：err=%v calls=%d", err, store.calls)
	}
	if !strings.Contains(err.Error(), "只有机器人主人") {
		t.Fatalf("err = %v", err)
	}
}

// 旧报错把「没开」和「不是群聊」并成一句，主人开了开关，机器人还说没开。两个原因要分开报。
func TestCrossGroupSearchErrorNamesActualReason(t *testing.T) {
	_, err := privateCrossGroupSearch(t,
		BotConfig{OwnerID: "owner"},
		MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: "owner", ContextNamespace: "bot-a"},
	)
	if err == nil || !strings.Contains(err.Error(), "未开启") {
		t.Fatalf("开关关着时应当说没开：%v", err)
	}
	_, err = privateCrossGroupSearch(t,
		BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)},
		MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: "stranger", ContextNamespace: "bot-a"},
	)
	if err == nil || strings.Contains(err.Error(), "未开启") {
		t.Fatalf("开关开着、只是身份不够时，不能说成没开：%v", err)
	}
}

// 线上现象：Telegram 机器人的主人填的是用户名 @owneruser，私聊里发来的是数字 ID。
// 主人判定要按用户名认出来，否则主人自己也会被挡。
func TestCrossGroupSearchRecognizesTelegramUsernameOwner(t *testing.T) {
	store, err := privateCrossGroupSearch(t,
		BotConfig{Platform: PlatformTelegram, OwnerID: "owneruser", CrossGroupMemoryEnabled: boolPointer(true)},
		MessageEvent{
			Kind: EventKindPrivate, Platform: PlatformTelegram, Time: 200,
			UserID: "70001", SenderUsername: "owneruser", ContextNamespace: "bot-tg",
		},
	)
	if err != nil {
		t.Fatalf("用户名主人私聊应当能跨群检索：%v", err)
	}
	if store.calls != 1 || store.query.SessionPrefix != "bot-tg:group:" {
		t.Fatalf("captured query = %#v calls=%d", store.query, store.calls)
	}
}

// 私聊里问「记得我在群里说了什么吗」：没有关键词，只能按发言人跨群翻。
// 以前跨群必须带 query，模型只好退回去查私聊最近消息。
func TestCrossGroupSearchBySenderWithoutQuery(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &capturingHistorySearchStore{}
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: "owner", ContextNamespace: "bot-a"}
	raw, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), map[string]any{
		"operation": "search", "scope": "all", "sender_user_id": "self", "days": 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.calls != 1 || store.query.Text != "" || !store.query.CrossSession || len(store.query.SenderUserIDs) != 1 || store.query.SenderUserIDs[0] != "owner" {
		t.Fatalf("captured query = %#v calls=%d", store.query, store.calls)
	}
	var result dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Sender != "owner" || len(historyLines(result)) != 1 || !strings.Contains(result.Message, "列出该账号的发言") {
		t.Fatalf("result = %#v", result)
	}
}

type slowThenFastHistoryStore struct {
	capturingHistorySearchStore
	froms []int64
}

func (s *slowThenFastHistoryStore) SearchMessageEvents(ctx context.Context, query MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.froms = append(s.froms, query.FromTime)
	if len(s.froms) == 1 {
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	return s.capturingHistorySearchStore.SearchMessageEvents(ctx, query)
}

// 没给时间的检索查全部历史：原来默认 24 小时，几天前的消息一律 0 条，模型就回「没找到」。
// 只有显式给了 hours/days/from_time 才收窄。
func TestHistorySearchWithoutTimeSearchesAllHistory(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, Time: 1_000_000, GroupID: "g", UserID: "u"}
	for _, tc := range []struct {
		name  string
		input map[string]any
		from  int64
	}{
		{"newest", map[string]any{"operation": "search", "query": "心海"}, 0},
		{"relevance", map[string]any{"operation": "search", "query": "心海", "order": "relevance"}, 0},
		{"sender only", map[string]any{"operation": "search", "sender_user_id": "u"}, 0},
		{"explicit days", map[string]any{"operation": "search", "query": "心海", "days": 3}, 1_000_000 - 3*86400},
		{"explicit hours", map[string]any{"operation": "search", "query": "心海", "hours": 2}, 1_000_000 - 2*3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			store := &capturingHistorySearchStore{}
			runtime.SetMessageHistoryStore(store)
			if _, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), tc.input); err != nil {
				t.Fatal(err)
			}
			if store.query.FromTime != tc.from {
				t.Fatalf("from = %d, want %d", store.query.FromTime, tc.from)
			}
		})
	}
}

// 查不完就如实报错，不能偷偷缩到一天再查一次，拿近一天的结果冒充全部历史。
func TestHistorySearchDoesNotNarrowWindowAfterTimeout(t *testing.T) {
	previous := chatHistorySearchTimeout
	chatHistorySearchTimeout = 20 * time.Millisecond
	t.Cleanup(func() { chatHistorySearchTimeout = previous })
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &slowThenFastHistoryStore{}
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, Time: 1_000_000, GroupID: "g", UserID: "u"}
	_, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "Diana", "days": 7,
	})
	if err == nil {
		t.Fatal("timeout should surface as an error")
	}
	if len(store.froms) != 1 || store.froms[0] != 1_000_000-7*86400 {
		t.Fatalf("froms = %v", store.froms)
	}
}

// 主人私聊说「群里那款」时模型只翻了私聊就回「今天还没看到」。私聊范围的结果要提醒它
// 群消息得换 scope=all；没有跨群权限的人不提，免得引着去撞权限错误。
func TestPrivateHistoryResultPointsToGroupScope(t *testing.T) {
	run := func(userID string) dianaChatHistoryResult {
		t.Helper()
		runtime := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetMessageHistoryStore(&capturingHistorySearchStore{})
		event := MessageEvent{Kind: EventKindPrivate, Time: 200, UserID: userID, ContextNamespace: "bot-a"}
		raw, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), map[string]any{"operation": "recent"})
		if err != nil {
			t.Fatal(err)
		}
		var result dianaChatHistoryResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := run("owner"); !strings.Contains(result.Message, "scope=all ") {
		t.Fatalf("owner private result should point to group scope: %q", result.Message)
	}
	if result := run("stranger"); strings.Contains(result.Message, "scope=all ") {
		t.Fatalf("stranger should not be pointed at cross-group search: %q", result.Message)
	}
}

// 群成员跨群检索只能读自己也在的群。SnowLuma 查群外账号回占位资料不报错，
// 以前只比对 user_id 就放行，群里任何人都能把别的群翻出来。
func TestCrossGroupReadGuardRejectsPlaceholderMember(t *testing.T) {
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"joined|asker": true}, placeholder: true}
	runtime := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "current", UserID: "asker", Time: 200}
	guard := newCrossGroupReadGuard(context.Background(), newDianaChatHistoryTool(runtime, event))
	if !guard.allows(context.Background(), "joined") {
		t.Fatal("requester's own group should be readable")
	}
	if guard.allows(context.Background(), "elsewhere") {
		t.Fatal("placeholder member info let the requester read a group they are not in")
	}
}

// 照参考 bot：不写 operation，给了条件就按条件查（发送者、关键词叠加取交集），什么都不给
// 读最近消息；ids 一次读几条原文，找不到的写明。
func TestDianaChatHistoryToolCombinesFiltersWithoutOperation(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	base := time.Date(2026, 8, 22, 12, 0, 0, 0, time.Local).Unix()
	for _, event := range []MessageEvent{
		chatHistoryTextEvent(base, "alice", "Alice", "a-deploy", "今天部署了新版本"),
		chatHistoryTextEvent(base+10, "bob", "Bob", "b-deploy", "部署挂了"),
		chatHistoryTextEvent(base+20, "alice", "Alice", "a-lunch", "中午吃什么"),
		chatHistoryTextEvent(base+30, "bob", "Bob", "b-lunch", "吃面"),
	} {
		runtime.remember(event)
	}
	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1"})
	run := func(input map[string]any) dianaChatHistoryResult {
		t.Helper()
		raw, err := tool.Run(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		var result dianaChatHistoryResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	combined := run(map[string]any{"sender_user_id": "alice", "query": "部署"})
	if combined.Action != "search" || strings.Join(historyLineIDs(combined), ",") != "a-deploy" {
		t.Fatalf("发送者和关键词应当取交集：action=%s ids=%v", combined.Action, historyLineIDs(combined))
	}
	if recent := run(map[string]any{"limit": 2}); recent.Action != "recent" {
		t.Fatalf("什么条件都不给应当读最近消息：%s", recent.Action)
	}

	byID := run(map[string]any{"ids": []any{"b-lunch", "a-deploy", "missing-1", "a-deploy"}})
	if byID.Action != "ids" || strings.Join(historyLineIDs(byID), ",") != "b-lunch,a-deploy" {
		t.Fatalf("ids 应当按给定顺序返回、去重：%v", historyLineIDs(byID))
	}
	if !strings.Contains(byID.Message, "missing-1") {
		t.Fatalf("找不到的 ID 应当写明：%q", byID.Message)
	}
	if !strings.HasSuffix(historyLines(byID)[0], ": 吃面") {
		t.Fatalf("ids 应当返回原文：%q", byID.Messages)
	}
}

// 显式写了 range/recent 又带筛选条件时不能静默丢条件；按条件查也要认消息范围；
// around 在冷清的群里要放宽时间窗凑够条数。
func TestDianaChatHistoryToolHonorsFiltersAndBoundsEverywhere(t *testing.T) {
	setSideHistoryLookback(t, 3)
	runtime := NewRuntime(BotConfig{ContextSummaryThreshold: 100}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newSemanticTimelineStore()
	runtime.SetMessageHistoryStore(store)
	base := time.Now().Add(-10 * 24 * time.Hour).Unix()
	day := int64(24 * 3600)
	for _, event := range []MessageEvent{
		chatHistoryTextEvent(base, "alice", "Alice", "a-old", "上周部署过一次"),
		chatHistoryTextEvent(base+2*day, "bob", "Bob", "b-mid", "部署挂了"),
		chatHistoryTextEvent(base+4*day, "alice", "Alice", "a-new", "今天又部署了"),
		chatHistoryTextEvent(base+4*day+10, "bob", "Bob", "b-new", "吃面"),
	} {
		runtime.remember(event)
	}
	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "group-1", Time: time.Now().Unix()})
	run := func(input map[string]any) dianaChatHistoryResult {
		t.Helper()
		raw, err := tool.Run(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		var result dianaChatHistoryResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	ids := func(result dianaChatHistoryResult) string {
		return strings.Join(historyLineIDs(result), ",")
	}

	if got := run(map[string]any{"operation": "range", "sender_user_id": "alice", "days": 30}); got.Action != "search" || ids(got) != "a-new,a-old" {
		t.Fatalf("range 带发送者应当按条件查：action=%s ids=%s", got.Action, ids(got))
	}
	if got := run(map[string]any{"operation": "recent", "query": "部署"}); got.Action != "search" || ids(got) != "a-new,b-mid,a-old" {
		t.Fatalf("recent 带关键词应当按条件查：action=%s ids=%s", got.Action, ids(got))
	}
	if got := run(map[string]any{"query": "部署", "from_message_id": "b-mid"}); ids(got) != "a-new,b-mid" {
		t.Fatalf("按条件查应当认 from_message_id：ids=%s", ids(got))
	}
	if got := run(map[string]any{"query": "部署", "through_message_id": "b-mid"}); ids(got) != "b-mid,a-old" {
		t.Fatalf("按条件查应当认 through_message_id：ids=%s", ids(got))
	}
	if _, err := tool.Run(context.Background(), map[string]any{"query": "部署", "from_message_id": "missing"}); err == nil {
		t.Fatal("找不到起始消息时应当报错，不能忽略")
	}

	// 前后两条都隔了两天，固定的 6 小时窗口只能读到锚点自己。
	around := run(map[string]any{"operation": "around", "message_id": "b-mid", "before": 1, "after": 1})
	if ids(around) != "a-old,b-mid,a-new" {
		t.Fatalf("around 应当放宽时间窗凑够条数：ids=%s", ids(around))
	}
}

func TestCrossGroupMoreHintLivesInChatHistory(t *testing.T) {
	if desc := (&dianaChatHistoryTool{}).Description(); !strings.Contains(desc, "scope=all；") {
		t.Fatalf("chat_history description = %q", desc)
	}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "20001"}
	r := NewRuntime(BotConfig{CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if head, _ := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil); strings.Contains(head, "标着「跨群历史」的行") {
		t.Fatal("系统提示词里不该再另写跨群历史查更多")
	}
}

type crossGroupMembershipChannel struct {
	mu      sync.Mutex
	allowed map[string]bool
	calls   []string
	// placeholder 模拟 SnowLuma：群外账号不报错，回显 user_id 配空资料。
	placeholder bool
}

func (*crossGroupMembershipChannel) Connect(context.Context, EventHandler) error { return nil }
func (*crossGroupMembershipChannel) Send(context.Context, OutgoingMessage) error { return nil }
func (*crossGroupMembershipChannel) Status() ChannelStatus                       { return ChannelStatus{} }
func (*crossGroupMembershipChannel) Close() error                                { return nil }

func (c *crossGroupMembershipChannel) CallAPI(_ context.Context, action string, params map[string]any) (map[string]any, error) {
	if action != "get_group_member_info" {
		return nil, fmt.Errorf("unexpected action %s", action)
	}
	groupID := stringFromAny(params["group_id"])
	userID := stringFromAny(params["user_id"])
	key := groupID + "|" + userID
	c.mu.Lock()
	c.calls = append(c.calls, key)
	allowed := c.allowed[key]
	placeholder := c.placeholder
	c.mu.Unlock()
	if !allowed && placeholder {
		return map[string]any{"group_id": params["group_id"], "user_id": params["user_id"], "nickname": "", "card": "", "join_time": 0, "last_sent_time": 0, "level": "0", "role": "member"}, nil
	}
	if !allowed {
		return nil, fmt.Errorf("member not found")
	}
	return map[string]any{"group_id": groupID, "user_id": params["user_id"]}, nil
}

func (c *crossGroupMembershipChannel) callsSnapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := append([]string(nil), c.calls...)
	sort.Strings(calls)
	return calls
}

func TestDianaChatHistoryToolZeroHitCrossGroupGuidance(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, Time: 200, GroupID: "20001", UserID: "10002", ContextNamespace: "bot-a"}

	enabled := NewRuntime(BotConfig{CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	enabled.SetMessageHistoryStore(&capturingHistorySearchStore{empty: true})
	raw, err := newDianaChatHistoryTool(enabled, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "未在当前群出现的梗",
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	var got dianaChatHistoryResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if got.Scope != chatHistoryScopeMixed || strings.Contains(got.Guidance, `scope="all"`) {
		t.Fatalf("默认已检索可见群，不应提示重试 all：%+v", got)
	}

	disabled := NewRuntime(BotConfig{CrossGroupMemoryEnabled: boolPointer(false)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	disabled.SetMessageHistoryStore(&capturingHistorySearchStore{empty: true})
	rawDisabled, err := newDianaChatHistoryTool(disabled, event).Run(context.Background(), map[string]any{
		"operation": "search", "query": "未在当前群出现的梗",
	})
	if err != nil {
		t.Fatalf("disabled search failed: %v", err)
	}
	var gotDisabled dianaChatHistoryResult
	if err := json.Unmarshal([]byte(rawDisabled), &gotDisabled); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if strings.Contains(gotDisabled.Guidance, `scope="all"`) {
		t.Fatalf("should not hint scope=\"all\" when cross-group memory is disabled, got: %q", gotDisabled.Guidance)
	}
}

// scope 改名 all 后，上下文和记忆里留着的旧写法照样按跨对话处理。
func TestChatHistoryScopeAllAcceptsLegacyNames(t *testing.T) {
	for _, scope := range []string{"all", "all_groups", "cross_group", "groups"} {
		if !isChatHistoryScopeAll(scope) {
			t.Fatalf("%q should mean cross-conversation scope", scope)
		}
	}
	if isChatHistoryScopeAll("current") || isChatHistoryScopeAll("") {
		t.Fatal("current scope must not be cross-conversation")
	}
}

// 主人跨对话搜到别人的私聊时，结果要标出是和谁的私聊，免得当成当前对话去引用。
func TestChatHistoryItemsMarkOtherPrivateChats(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	current := MessageEvent{Kind: EventKindPrivate, UserID: "owner", ContextNamespace: "bot"}
	items := newDianaChatHistoryTool(runtime, current).items(context.Background(), []MessageEvent{
		{Kind: EventKindPrivate, UserID: "owner", ContextNamespace: "bot", MessageID: "mine", RawMessage: "a"},
		{Kind: EventKindPrivate, UserID: "other", ContextNamespace: "bot", MessageID: "theirs", RawMessage: "b"},
		{Kind: EventKindGroup, GroupID: "g1", UserID: "other", ContextNamespace: "bot", MessageID: "group", RawMessage: "c"},
	})
	if len(items) != 3 || items[0].PrivateChatUserID != "" || items[1].PrivateChatUserID != "other" || items[2].PrivateChatUserID != "" {
		t.Fatalf("items=%+v", items)
	}
}

func TestDropHistorySearchOperators(t *testing.T) {
	for in, want := range map[string]string{
		"nhentai OR e-hentai OR exhentai OR 链接": "nhentai e-hentai exhentai 链接",
		"deepseek | harness":                    "deepseek harness",
		"rock or roll":                          "rock or roll",
		"OR":                                    "OR",
		"本子":                                    "本子",
	} {
		if got := dropHistorySearchOperators(in); got != want {
			t.Errorf("dropHistorySearchOperators(%q) = %q, want %q", in, got, want)
		}
	}
}
