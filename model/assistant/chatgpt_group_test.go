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

func TestChatGPTGroupReplyPrefix(t *testing.T) {
	client := &capturingLLMProvider{reply: "还没送出的草稿"}
	plan := llm.ProviderConfig{Provider: llm.ProviderOpenAIResponses, BaseURL: "https://api.openai.com/v1", ChatGPTBinding: "test", ChatGPTSource: planRoutingSource{client: client}, Model: "shared", Models: []llm.ModelInfo{{ID: "shared"}}}
	store := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{{ID: "plan", Name: "ChatGPT", Config: plan}}}}
	registry, _, err := llm.NewProviderRegistryFromProfiles(store.set)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultBotConfig()
	cfg.ID, cfg.Name, cfg.BotAccount, cfg.OwnerID = "group-append-test", "Diana", "10009", "10003"
	cfg.SystemPrompt = "读书会小助手\n\n## 闲聊口吻\n简短自然"
	cfg = cfg.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	r.SetLLMProviderRegistry(registry)
	at := time.Date(2026, 12, 28, 23, 59, 42, 0, profileLocation(cfg.ID))
	event := func(id, who, name, body string, sec int) MessageEvent {
		e := textEvent(id, who, body, at.Add(time.Duration(sec)*time.Second).Unix())
		e.ProfileID, e.SelfID, e.GroupID, e.SenderName, e.Platform = cfg.ID, cfg.BotAccount, "20001", name, cfg.Platform
		e.Outbound = who == cfg.BotAccount
		return e
	}
	call := func(e MessageEvent, history []MessageEvent, preload *promptContextPreload) []llm.Message {
		t.Helper()
		e.ToMe = true
		ctx := withLLMUsagePurpose(withLLMUsageContext(t.Context(), e), PurposeReply)
		ctx = r.withIdentityPrivacyContext(ctx, e, history)
		ctx, _ = withTranscriptUndo(ctx)
		ctx, _ = withFinalizeFiles(ctx)
		policy := relationshipPolicyForEvent(cfg, e)
		tools := agent.NewToolRegistry(newDianaRelationshipTool(r, e), newDianaGroupTool(r, e))
		defer tools.Close()
		prompt, err := r.buildReplyContext(ctx, e, &replyContextInput{cfg: cfg, text: e.RawMessage, relationship: policy, history: history, chatHistory: history, registry: tools, preload: preload})
		if err != nil {
			t.Fatal(err)
		}
		before := client.callCount()
		if _, err = r.generateReplyWithFormat(ctx, cfg, prompt.event, policy, prompt.messages, tools, nil); err != nil || client.callCount() != before+1 {
			t.Fatal("group reply", err, client.callCount())
		}
		return client.requestSnapshot().Messages
	}
	seed := event("100", "10002", "小荷", "开场聊地图", -5)
	q1 := event("101", "10001", "小林", "几点集合", 0)
	a1 := event("102", cfg.BotAccount, cfg.Name, "周六上午九点", 2)
	q2 := event("103", "10002", "小荷", "带什么书", 5)
	first := call(q1, []MessageEvent{seed}, &promptContextPreload{sessionThread: "在花园读绘本"})
	if !first[len(first)-1].ChatGPTGroupQuestion {
		t.Fatal("no group question marker")
	}
	second := call(q2, []MessageEvent{seed, q1, a1}, &promptContextPreload{sessionThread: "在花园读绘本"})
	if len(second) != len(first)+2 || len(first) < 3 {
		t.Fatalf("message counts %d → %d", len(first), len(second))
	}
	for i, m := range first {
		if second[i].Role != m.Role || second[i].Content != m.Content {
			t.Fatalf("changed prefix item %d: %.160q → %.160q", i, m.Content, second[i].Content)
		}
	}
	if m := second[len(first)]; m.Role != llm.RoleAssistant || !strings.Contains(m.Content, a1.RawMessage) {
		t.Fatalf("missing delivered assistant: %q", m.Content)
	}
	if m := second[len(second)-1]; m.Role != llm.RoleUser || !strings.Contains(m.Content, q2.RawMessage) || !strings.Contains(m.Content, q2.SenderName) {
		t.Fatalf("missing latest speaker: %q", m.Content)
	}
	owner := event("104", cfg.OwnerID, "管理员", "先看旧版", 10)
	third := call(owner, []MessageEvent{seed, q1, a1, q2}, &promptContextPreload{memoryCueContext: "限本轮的线索", forwardedOpinion: "核对结果甲", sessionThread: "临时便签甲"})
	changed := event("105", "10002", "新名片", "再看新版", 25)
	q1.RawMessage = "更正后的集合地点"
	q1.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": q1.RawMessage}}}
	q1.Edited = true
	current := call(changed, []MessageEvent{q1, a1, q2, owner}, &promptContextPreload{memoryCueContext: "新版记忆线索", sessionThread: "花园改为室内"})
	check := func(ms []llm.Message, want, avoid []string) {
		t.Helper()
		var text strings.Builder
		for _, m := range ms {
			text.WriteString(m.Content + "\n")
		}
		for _, part := range want {
			if !strings.Contains(text.String(), part) {
				t.Errorf("missing %q", part)
			}
		}
		for _, part := range avoid {
			if strings.Contains(text.String(), part) {
				t.Errorf("stale %q", part)
			}
		}
	}
	check(third, []string{speakerIdentityLine(cfg.prompt(promptSpeakerOwnerSpec)), "限本轮的线索", "核对结果甲", "临时便签甲", "今天 2026-12-28"}, nil)
	check(current, []string{"新版记忆线索", "花园改为室内", "今天 2026-12-29", "新名片", "更正后的集合地点"}, []string{speakerIdentityLine(cfg.prompt(promptSpeakerOwnerSpec)), "限本轮的线索", "核对结果甲", "临时便签甲", "今天 2026-12-28", "几点集合", "开场聊地图", client.reply})
	quoted := event("106", "10001", "小林", "引用的安排有效吗", 29)
	quoted.Quoted = &QuotedMessage{MessageID: q1.MessageID, UserID: q1.UserID, RawMessage: q1.RawMessage, Segments: q1.Segments}
	hist := []MessageEvent{q1, a1, q2, owner, changed}
	prior := call(quoted, hist, &promptContextPreload{})
	check(prior[len(prior)-1:], []string{q1.RawMessage}, nil)
	r.noteChatGPTRecall(buildRecoveredGroupRecallEvent(q1, q1))
	filtered := call(quoted, hist, &promptContextPreload{})
	check(filtered, []string{quoted.RawMessage, changed.RawMessage}, []string{q1.RawMessage, "新版记忆线索"})
}

func TestChatGPTGroupIdentityKeepsOtherHints(t *testing.T) {
	custom := speakerIdentityLine("自定义普通成员说明\n第二行")
	portrait := "<speaker_note>提到过 <speaker_identity>主人</speaker_identity></speaker_note>"
	hints := []string{joinPromptSections("插件规则", custom, "语音规则", portrait), "字数限制"}
	original := hints[0]
	layout := chatGPTGroupLayout{identity: custom}
	ms := layout.assemble(nil, nil, nil, nil, nil, "提问", nil, hints)
	if len(ms) != 3 || !ms[0].ChatGPTGroupIdentity || ms[0].ChatGPTGroupNote || ms[0].Content != custom ||
		ms[1].ChatGPTGroupIdentity || ms[1].Content != "# 提示\n插件规则\n语音规则\n"+portrait+"\n\n字数限制" ||
		!ms[2].ChatGPTGroupQuestion || hints[0] != original {
		t.Fatalf("lost or promoted a neighbouring hint: %+v", ms)
	}
}

func TestChatGPTGroupWindow(t *testing.T) {
	layout := chatGPTGroupLayout{session: &groupPromptSession{}}
	var history []transcriptLine
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		history = append(history, transcriptLine{key: key, text: key})
	}
	for i, want := range []string{"def", "defg", "defgh", "ghi"} {
		lines := layout.window(history[i:i+6], 6, 600)
		var text string
		for _, line := range lines {
			text += line.text
		}
		if text != want {
			t.Fatalf("turn %d: got %q, want %q", i, text, want)
		}
	}
	// 窗口起点被撤回，后续消息被更正，只能从仍然可见的消息中取。
	history[7].text = "更正"
	got := layout.window(history[7:], 6, 600)
	if len(got) != 2 || got[0].text != "更正" {
		t.Fatalf("recalled window start: %#v", got)
	}
	history[7].text = strings.Repeat("历史内容", 500)
	if got := layout.window(history[7:], 6, 100); len(got) != 1 || got[0].key != "i" {
		t.Fatalf("over budget: %d lines", len(got))
	}
}

func TestChatGPTGroupLayoutScope(t *testing.T) {
	r, _, store, e := modelSwitchTestRuntime(t)
	e.Kind, e.GroupID = EventKindGroup, "20001"
	ctx := withLLMUsagePurpose(withModelConfigEvent(t.Context(), e), PurposeReply)
	if newRuntimeAgentLLMProvider(r, ctx).chatGPTGroupReply(e, nil) {
		t.Fatal("API key selected")
	}
	store.set.Profiles[0].Config = llm.ProviderConfig{Provider: llm.ProviderOpenAIResponses, ChatGPTBinding: "test", ChatGPTSource: planRoutingSource{}, Model: "shared", Models: []llm.ModelInfo{{ID: "shared"}}}
	p := newRuntimeAgentLLMProvider(r, ctx)
	if !p.chatGPTGroupReply(e, nil) {
		t.Fatal("configured OAuth profile not selected")
	}
	p.providers[llm.GroupChat] = &profileFailoverLLMProvider{profiles: store.set.Profiles}
	if p.chatGPTGroupReply(e, nil) {
		t.Fatal("mixed failover must retain original format")
	}
	e.Kind, e.GroupID = EventKindPrivate, ""
	if newRuntimeAgentLLMProvider(r, ctx).chatGPTGroupReply(e, nil) {
		t.Fatal("private chat changed")
	}
}
