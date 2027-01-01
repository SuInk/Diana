// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestChatGPTGroupNoteAfterRecall(t *testing.T) {
	client := &capturingLLMProvider{reply: "未发送的草稿"}
	plan := llm.ProviderConfig{
		Provider: llm.ProviderOpenAIResponses, BaseURL: "https://api.openai.com/v1",
		ChatGPTBinding: "test", ChatGPTSource: planRoutingSource{client: client},
		Model: "shared", Models: []llm.ModelInfo{{ID: "shared"}},
	}
	store := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{{ID: "plan", Name: "ChatGPT", Config: plan}}}}
	providers, _, err := llm.NewProviderRegistryFromProfiles(store.set)
	if err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{ID: "club", Platform: PlatformOneBotV11, BotAccount: "10009", Name: "Diana"}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	r.SetLLMProviderRegistry(providers)
	start := time.Now().Unix() - 60
	message := func(id, user, text string, offset int64) MessageEvent {
		e := textEvent(id, user, text, start+offset)
		e.ProfileID, e.SelfID, e.Platform, e.GroupID = cfg.ID, cfg.BotAccount, cfg.Platform, "20001"
		return e
	}
	earlier := message("100", "10001", "上月的蓝色门牌", -86400)
	recent := message("101", "10002", "临时改到红茶馆", 1)
	keep := message("102", "10003", "请带绘本", 2)
	r.remember(recent)
	r.remember(keep)

	call := func(e MessageEvent, cue string) string {
		t.Helper()
		e.ToMe = true
		e.Quoted = &QuotedMessage{MessageID: recent.MessageID, UserID: recent.UserID, RawMessage: recent.RawMessage, Segments: recent.Segments}
		r.remember(e)
		history := r.promptContextHistory(e, cfg)
		ctx := withLLMUsagePurpose(withLLMUsageContext(t.Context(), e), PurposeReply)
		ctx = r.withIdentityPrivacyContext(ctx, e, history)
		ctx, _ = withTranscriptUndo(ctx)
		ctx, _ = withFinalizeFiles(ctx)
		tools := agent.NewToolRegistry(newDianaRelationshipTool(r, e), newDianaGroupTool(r, e))
		defer tools.Close()
		policy := relationshipPolicyForEvent(cfg, e)
		// 即使检索仍返回旧原文，撤回后的当轮资料也不能再带上它。
		prompt, err := r.buildReplyContext(ctx, e, &replyContextInput{
			cfg: cfg, text: e.RawMessage, relationship: policy, registry: tools,
			history: history, chatHistory: activeGroupHistory(e, history),
			preload: &promptContextPreload{earlierHistory: []MessageEvent{earlier}, memoryCueContext: cue},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.generateReplyWithFormat(ctx, cfg, prompt.event, policy, prompt.messages, tools, nil); err != nil {
			t.Fatal(err)
		}
		req := client.requestSnapshot()
		var note strings.Builder
		for _, m := range req.Messages {
			if m.ChatGPTGroupNote {
				note.WriteString(m.Content)
			}
		}
		if !strings.Contains(note.String(), cue) || strings.Contains(note.String(), e.RawMessage) {
			t.Fatalf("current cue or question in wrong place: %q", note.String())
		}
		return requestText(req)
	}

	before := call(message("103", "10004", "确认一下地点", 3), "小麦的折叠椅")
	for _, item := range []MessageEvent{earlier, recent} {
		if !strings.Contains(before, item.RawMessage) {
			t.Fatalf("missing original %q before recall", item.RawMessage)
		}
		if err := r.HandleEvent(t.Context(), buildRecoveredGroupRecallEvent(item, item)); err != nil {
			t.Fatal(err)
		}
	}
	next := message("104", "10005", "最新安排是什么", 5)
	after := call(next, "小禾的投票箱")
	for _, stale := range []string{earlier.RawMessage, recent.RawMessage, "小麦的折叠椅", client.reply} {
		if strings.Contains(after, stale) {
			t.Errorf("withdrawn or stale content returned: %q", stale)
		}
	}
	if !strings.Contains(after, keep.RawMessage) || !strings.Contains(after, next.RawMessage) {
		t.Fatal("unrelated history or the new question was lost")
	}
}
