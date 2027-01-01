// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestChatGPTGroupMemoryProvenance(t *testing.T) {
	cfg := BotConfig{ID: "club", Name: "Diana", Platform: PlatformOneBotV11, BotAccount: "10009"}.WithDefaults()
	e := textEvent("103", "10001", "模型车的配色", 123)
	e.Platform, e.ProfileID, e.SelfID, e.GroupID, e.ContextNamespace = cfg.Platform, cfg.ID, cfg.BotAccount, "20001", cfg.ID
	session := sessionKey(e)
	fact := StructuredMemoryItem{
		ID: "fact", Kind: MemoryKindFact, Entity: "模型车", Content: "车轮是蓝色的。",
		ScopeKey: session, Visibility: MemoryVisibilitySession, Importance: 0.9,
		SourceSession: session, SourceGroupID: e.GroupID, SourceMessageID: "101",
	}
	thread := StructuredMemoryItem{
		ID: "thread", Kind: MemoryKindThread, Content: "下一步涂车窗。", ScopeKey: session,
		SourceSession: session, SourceGroupID: e.GroupID, SourceMessageID: "thread:102",
	}
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetStructuredMemoryStore(&testStructuredMemoryStore{items: []StructuredMemoryItem{fact, thread}})
	ctx := t.Context()
	assemble := func() []llm.Message {
		t.Helper()
		in := &replyContextInput{cfg: cfg, text: e.RawMessage, preload: r.startPromptContextPreload(ctx, e, e.RawMessage, nil, false)}
		prompt, err := r.buildReplyContext(ctx, e, in)
		if err != nil {
			t.Fatal(err)
		}
		return prompt.messages
	}
	recall := func(id string) {
		source := e
		source.MessageID = id
		r.noteChatGPTRecall(buildRecoveredGroupRecallEvent(source, source))
	}
	text := func(messages []llm.Message) string {
		var b strings.Builder
		for _, m := range messages {
			b.WriteString(m.Content)
		}
		return b.String()
	}

	// 同一事实同时出现在常驻索引与本轮线索中。第二次组装会命中本机的索引缓存。
	before := text(assemble())
	if strings.Count(before, fact.Content) != 2 || !strings.Contains(before, thread.Content) {
		t.Fatalf("missing index, cue or thread before recall: %q", before)
	}
	recall("101")
	input := assemble()
	after := text(r.withoutChatGPTRecalls(ctx, e, input))
	if strings.Contains(after, fact.Content) || !strings.Contains(after, thread.Content) {
		t.Fatalf("wrong memory after fact recall: %q", after)
	}
	recall("102")
	after = text(r.withoutChatGPTRecalls(ctx, e, input))
	if strings.Contains(after, thread.Content) || !strings.Contains(after, e.RawMessage) ||
		strings.Count(text(input), fact.Content) != 2 || !strings.Contains(text(input), thread.Content) {
		t.Fatal("thread recall missed, removed the current question, or changed the shared input")
	}

	// 允许读取的其他会话记忆与已撤回消息同号，正文也提到该号，仍不属于本群。
	fact.SubjectUserID, fact.Visibility = e.UserID, MemoryVisibilityUser
	fact.Content = "车窗示例见 #101"
	for _, other := range []struct{ session, group string }{{"other:group:20001", "20001"}, {"club:group:20002", "20002"}} {
		fact.SourceSession, fact.SourceGroupID, fact.ScopeKey = other.session, other.group, other.session
		r.SetStructuredMemoryStore(&testStructuredMemoryStore{items: []StructuredMemoryItem{fact}})
		if !strings.Contains(text(r.withoutChatGPTRecalls(ctx, e, assemble())), fact.Content) {
			t.Errorf("unrelated memory removed for %q", other.session)
		}
	}
}
