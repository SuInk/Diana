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

type chatGPTRecallStore struct {
	*recallPersistenceStore
	loads int
}

func (s *chatGPTRecallStore) ListGroupRecallEvents(ctx context.Context, groupID string) ([]MessageEvent, error) {
	s.loads++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.recallPersistenceStore.ListGroupRecallEvents(ctx, groupID)
}

func TestChatGPTRecallHistory(t *testing.T) {
	ctx := t.Context()
	cfg := BotConfig{ID: "club", Platform: PlatformOneBotV11, BotAccount: "10000"}.WithDefaults()
	store := &chatGPTRecallStore{recallPersistenceStore: newRecallPersistenceStore()}
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(store)
	event := func(id, user, body string, at int64) MessageEvent {
		e := textEvent(id, user, body, at)
		e.Platform, e.ProfileID, e.SelfID, e.GroupID = cfg.Platform, cfg.ID, cfg.BotAccount, "20001"
		e.Outbound = user == cfg.BotAccount
		return e
	}
	old := event("1", "20002", "旧地点", 10)
	quote := event("2", "20003", "引用旧消息", 11)
	quote.Quoted = &QuotedMessage{MessageID: old.MessageID, RawMessage: old.RawMessage}
	keep := event("3", "20002", "手写的 #1 <quote id=\"1\"/>", 12)
	first := event("4", cfg.BotAccount, "第一段", 13)
	second := event("5", cfg.BotAccount, "第二段", 14)
	current := event("6", "20002", "新地点", 15)
	otherBot := buildRecoveredGroupRecallEvent(keep, keep)
	otherBot.SelfID = "10001"
	otherSession := buildRecoveredGroupRecallEvent(keep, keep)
	otherSession.ContextNamespace = "other"
	store.events[sessionKey(current)] = []MessageEvent{
		buildRecoveredGroupRecallEvent(old, old), otherBot, otherSession, buildRecoveredGroupRecallEvent(current, current),
	}
	history, _ := r.stableGroupHistory(ctx, current, cfg, []MessageEvent{old, quote, keep, first, second}, true, nil)
	history = sanitizeChatGatewayHistoryMessages(history, nil, false)
	trigger := llm.Message{Role: llm.RoleUser, SourceKey: messageHistoryDedupeKey(current), Content: current.RawMessage, Priority: llm.MessagePriorityCurrent}
	messages := append(history, trigger)
	if store.loads != 0 {
		t.Fatal("normal group assembly loaded recall records")
	}
	got := r.withoutChatGPTRecalls(ctx, current, messages)
	if len(got) != 3 || !strings.Contains(got[0].Content, "手写") || got[1].Role != llm.RoleAssistant ||
		!strings.Contains(got[1].Content, first.RawMessage) || !strings.Contains(got[1].Content, second.RawMessage) || got[2].Content != trigger.Content {
		t.Fatalf("wrong persisted recall scope, quote or merged pair: %+v", got)
	}
	notice := buildRecoveredGroupRecallEvent(second, second)
	notice.OperatorID = cfg.BotAccount
	if err := r.HandleEvent(ctx, notice); err != nil {
		t.Fatal(err)
	}
	got = r.withoutChatGPTRecalls(ctx, current, messages)
	if len(got) != 2 || !strings.Contains(got[0].Content, "手写") || got[1].Content != trigger.Content || store.loads != 1 {
		t.Fatalf("live recall missed or reloaded archive: %+v, reads=%d", got, store.loads)
	}
	if len(messages) != 5 || !strings.Contains(messages[0].Content, old.RawMessage) {
		t.Fatal("filter changed shared history")
	}
}

func TestChatGPTRecallWithoutPlatformNotice(t *testing.T) {
	e := recallTestEvent()
	ch := newModerationTestChannel("member")
	tool, r, _ := platformToolFor(t, BotConfig{BotAccount: e.SelfID, Platform: e.Platform}, ch, e)
	seedRecallHistory(r, e)
	if _, err := tool.Run(t.Context(), map[string]any{"operation": "recall"}); err != nil {
		t.Fatal(err)
	}
	history := []llm.Message{{HistorySourceIDs: []string{"out-1"}, Content: "第一条回复"}, {HistorySourceIDs: []string{"out-2"}, Content: "说错了的那条"}}
	got := r.withoutChatGPTRecalls(t.Context(), e, history)
	if len(got) != 1 || got[0].Content != "第一条回复" {
		t.Fatalf("successful deletion without notice: %v", got)
	}
	if result := r.runSlashCompact(e); !strings.Contains(result, "已压缩") {
		t.Fatal(result)
	}
	history = append(history, llm.Message{Role: llm.RoleUser, Priority: llm.MessagePrioritySummary, Content: "<earlier_summary>说错了的那条</earlier_summary>"}, llm.Message{Role: llm.RoleUser, Priority: llm.MessagePrioritySummary, Transient: true, Content: "新的便签"})
	got = r.withoutChatGPTRecalls(t.Context(), e, history)
	if len(got) != 2 || got[0].Content != "第一条回复" || got[1].Content != "新的便签" {
		t.Fatalf("compaction restored deleted content or lost thread: %v", got)
	}
	e.GroupID = "456"
	if got := r.withoutChatGPTRecalls(t.Context(), e, history); len(got) != len(history) {
		t.Fatal("other group affected by recall")
	}
}

func TestChatGPTRecallSupplement(t *testing.T) {
	e := textEvent("1", "10001", "补充问题", 100)
	e.Quoted = &QuotedMessage{MessageID: "2", RawMessage: "被撤回的旧内容"}
	candidates := []proactiveReplyCandidate{{Event: e, Text: e.RawMessage}}
	filtered := replyRequestContexts(withoutSupplementQuotes(candidates))
	if filtered[0].Quoted != nil || filtered[0].Text != e.RawMessage || candidates[0].Event.Quoted == nil {
		t.Fatal("lost supplement or modified source")
	}
	if ids := appendReferenceIDs(nil, e); len(ids) != 1 || ids[0] != "2" {
		t.Fatalf("unexpected sources: %v", ids)
	}
}

func TestChatGPTRecallLookupFailure(t *testing.T) {
	store := &chatGPTRecallStore{recallPersistenceStore: newRecallPersistenceStore()}
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(store)
	e := MessageEvent{Kind: EventKindGroup, GroupID: "20001"}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "规则"},
		{Role: llm.RoleUser, Content: "历史", HistorySourceIDs: []string{"local-source"}},
		{Role: llm.RoleUser, Content: "当前"},
	}
	data, err := json.Marshal(messages)
	if err != nil || strings.Contains(string(data), "local-source") {
		t.Fatalf("leaked source metadata: %s, %v", data, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := r.withoutChatGPTRecalls(ctx, e, messages); len(got) != 2 || got[0].Content != "规则" || got[1].Content != "当前" {
		t.Fatalf("unverified history was sent: %+v", got)
	}
	if got := r.withoutChatGPTRecalls(t.Context(), e, messages); len(got) != 3 || store.loads != 2 {
		t.Fatalf("failed lookup was cached: %+v, reads=%d", got, store.loads)
	}
}
