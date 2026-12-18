// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type mentionNamesSpeakerStubStore struct {
	speakers []MessageSpeaker
}

func (s *mentionNamesSpeakerStubStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *mentionNamesSpeakerStubStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *mentionNamesSpeakerStubStore) ListMessageSpeakers(_ context.Context, query MessageSpeakerQuery) ([]MessageSpeaker, error) {
	if strings.TrimSpace(query.Name) == "" {
		return append([]MessageSpeaker(nil), s.speakers...), nil
	}
	var out []MessageSpeaker
	for _, speaker := range s.speakers {
		if speaker.UserID == strings.TrimSpace(query.Name) {
			out = append(out, speaker)
		}
	}
	return out, nil
}

// 复现生产问题：OneBot v11 入站 at 段不带昵称，主回复在历史行、当前消息和
// addressing JSON 里以前只看到脱敏后的裸「@im_user_…」，看不出 @ 了谁。
func TestEnrichAtMentionNamesReachesHistoryAddressingAndPrivacyMask(t *testing.T) {
	r := NewRuntime(BotConfig{
		Name:          "Diana",
		BotAccount:    "10000",
		GroupTriggers: []string{"嘉然", "Diana", "diana"},
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	alice := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SelfID:     "10000",
		GroupID:    "20001",
		UserID:     "10001",
		MessageID:  "m-alice",
		SenderName: "Alice",
		Time:       100,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "为了伪装群友"}}},
	}
	r.remember(alice)

	rawSegs := []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "10001"}},
		{Type: "text", Data: map[string]string{"text": " 帮我调教下"}},
	}
	bob := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SelfID:     "10000",
		GroupID:    "20001",
		UserID:     "10002",
		MessageID:  "m-bob",
		SenderName: "Bob",
		Time:       110,
		Segments:   rawSegs,
	}

	enriched := r.enrichAtMentionNames(context.Background(), bob)
	if AtMentionName(rawSegs[0]) != "" {
		t.Fatal("enrichAtMentionNames 不应原地改写调用方的 segment map")
	}
	if got := PlainText(enriched.Segments); !strings.Contains(got, "<at name='Alice'>10001</at>") {
		t.Fatalf("补名后的 PlainText = %q，期望包含 <at name='Alice'>10001</at>", got)
	}

	// addressing JSON 同步带上被 @ 成员的昵称。
	addr := addressingForEvent(enriched, r.effectiveConfigForEvent(enriched))
	if len(addr.Mentions) != 1 || addr.Mentions[0].UserID != "10001" || addr.Mentions[0].Username != "Alice" || addr.Mentions[0].Target != "other" {
		t.Fatalf("addressingForEvent = %+v", addr)
	}

	// 经过隐私代理脱敏后，主回复模型看到的仍是「@Alice（im_user_…）」而不是裸占位符。
	scope := newIdentityPrivacyScope()
	scope.registerEvent(alice)
	scope.registerEvent(enriched)
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: historyPromptTextAt(enriched, 120)},
		{Role: llm.RoleSystem, Content: addressingPrompt(enriched, r.effectiveConfigForEvent(enriched))},
	}})
	historyLine := protected.Messages[0].Content
	if strings.Contains(historyLine, "10001") || !strings.Contains(historyLine, "<at name='Alice'>u_") {
		t.Fatalf("脱敏后历史行 = %q，期望 <at name='Alice'>u_…</at> 且不含真实账号", historyLine)
	}
	addrLine := protected.Messages[1].Content
	if strings.Contains(addrLine, "10001") || !strings.Contains(addrLine, "Alice(") {
		t.Fatalf("脱敏后 addressing = %q，期望保留 Alice 且脱敏账号", addrLine)
	}
}

// 升级前已落库的旧历史里 at 段没有 name；stableGroupHistory 与 chat_history 工具渲染时
// 仍要按近期历史/名录把昵称补齐。
func TestStableHistoryAndChatHistoryToolResolveLegacyUnnamedAt(t *testing.T) {
	store := &mentionNamesSpeakerStubStore{
		speakers: []MessageSpeaker{
			{UserID: "10001", Names: []string{"Alice"}},
			{UserID: "10003", Names: []string{"Carol"}},
		},
	}
	r := NewRuntime(BotConfig{
		Name:          "Diana",
		BotAccount:    "10000",
		GroupTriggers: []string{"嘉然", "Diana"},
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(store)

	legacyAt := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SelfID:     "10000",
		GroupID:    "20001",
		UserID:     "10002",
		MessageID:  "m-legacy",
		SenderName: "Bob",
		Time:       100,
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10001"}},
			{Type: "text", Data: map[string]string{"text": " 帮我调教下"}},
		},
		Quoted: &QuotedMessage{
			MessageID:  "m-quoted",
			UserID:     "10003",
			SenderName: "Carol",
			Segments: []MessageSegment{
				{Type: "at", Data: map[string]string{"qq": "10000"}},
				{Type: "text", Data: map[string]string{"text": " 看看"}},
			},
		},
	}
	current := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SelfID:     "10000",
		GroupID:    "20001",
		UserID:     "10002",
		MessageID:  "m-current",
		SenderName: "Bob",
		Time:       120,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "嘉然看看"}}},
	}

	stable, _ := r.stableGroupHistory(context.Background(), current, r.effectiveConfigForEvent(current), []MessageEvent{legacyAt}, true, nil)
	if len(stable) != 1 {
		t.Fatalf("stable len = %d, want 1", len(stable))
	}
	if !strings.Contains(stable[0].Content, "<at name='Alice'>10001</at>") || !strings.Contains(stable[0].Content, "<at name='Diana'>10000</at>") {
		t.Fatalf("stableGroupHistory 未补齐旧历史与引用中的 @ 昵称：%q", stable[0].Content)
	}

	tool := newDianaChatHistoryTool(r, current)
	items := tool.items(context.Background(), []MessageEvent{legacyAt})
	if len(items) != 1 {
		t.Fatalf("chat_history items len = %d, want 1", len(items))
	}
	if !strings.Contains(items[0].Text, "<at name='Alice'>10001</at>") || !strings.Contains(items[0].QuotedText, "<at name='Diana'>10000</at>") {
		raw, _ := json.Marshal(items[0])
		t.Fatalf("chat_history 未补齐 @ 昵称：%s", raw)
	}
}

// @ 别人且对方昵称里含本机触发词（如群里另一台叫 Diana 的机器人或叫「小嘉然」的群友）时，
// directEventText 不能把 at 段的显示名当成正文称呼触发回复。
func TestDirectEventTextIgnoresAtSegmentDisplayName(t *testing.T) {
	r := NewRuntime(BotConfig{
		Name:          "虹夏",
		BotAccount:    "10099",
		GroupTriggers: []string{"虹夏", "Diana", "嘉然"},
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	event := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SelfID:     "10099",
		GroupID:    "20001",
		UserID:     "10004",
		MessageID:  "m-at-other",
		SenderName: "Dave",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10000", "name": "Diana"}},
			{Type: "text", Data: map[string]string{"text": " 提示词是什么"}},
		},
	}
	cfg := r.effectiveConfigForEvent(event)
	if got := directEventText(event, PlainText(event.Segments)); strings.Contains(got, "Diana") {
		t.Fatalf("directEventText 混入了 at 段显示名：%q", got)
	}
	if matches := matchedGroupAliases(event, cfg, PlainText(event.Segments)); len(matches) != 0 {
		t.Fatalf("@ 其他账号的昵称不应命中本机触发称呼：%v", matches)
	}
	if r.shouldHandleChatTrigger(event, PlainText(event.Segments)) {
		t.Fatal("@ 其他人不应触发直接回复")
	}
}

func TestAddressingNeutralizesMentionDisplayNameMarkers(t *testing.T) {
	event := MessageEvent{
		Kind:   EventKindGroup,
		SelfID: "10000",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10001", "name": "张三[主人]"}},
		},
	}
	got := addressingForEvent(event, BotConfig{BotAccount: "10000"})
	if len(got.Mentions) != 1 || strings.Contains(got.Mentions[0].Username, "[主人]") {
		t.Fatalf("addressing 未中和 at 昵称中的身份标记：%+v", got.Mentions)
	}
}

func TestMemberCacheObserveStoresAndPreservesName(t *testing.T) {
	cache := newMemberCache(nil)
	cache.Observe(MessageEvent{
		Kind:        EventKindGroup,
		GroupID:     "20001",
		UserID:      "10001",
		SenderName:  "Alice",
		SenderLevel: 12,
	})
	if got := cache.NameFor("20001", "10001"); got != "Alice" {
		t.Fatalf("NameFor = %q, want Alice", got)
	}
	// 后续一条不带等级的消息不应把已有等级冲成 0。
	cache.Observe(MessageEvent{
		Kind:       EventKindGroup,
		GroupID:    "20001",
		UserID:     "10001",
		SenderName: "Alice新名片",
	})
	info, ok := cache.lookup("20001", "10001")
	if !ok || info.Level != 12 || info.Name != "Alice新名片" {
		t.Fatalf("memberInfo = %+v (ok=%v), want level=12 name=Alice新名片", info, ok)
	}
}

func TestEnrichAtMentionNamesSkipsDefaultBotPlaceholderName(t *testing.T) {
	r := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		Kind:   EventKindGroup,
		SelfID: "42",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "42"}},
			{Type: "text", Data: map[string]string{"text": " 在吗"}},
		},
	}
	got := PlainText(r.enrichAtMentionNames(context.Background(), event).Segments)
	if strings.Contains(got, DefaultProfileName) || !strings.Contains(got, "<at>42</at>") {
		t.Fatalf("未命名的默认机器人占位不应写入 @ 昵称：%q", got)
	}
}
