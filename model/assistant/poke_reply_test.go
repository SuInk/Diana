// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func pokeEnvelope(t *testing.T) oneBotEnvelope {
	t.Helper()
	raw := []byte(`{
		"post_type": "notice",
		"notice_type": "notify",
		"sub_type": "poke",
		"group_id": 20002,
		"user_id": 10005,
		"target_id": 10000,
		"self_id": 10000,
		"time": 1700000000
	}`)
	var envelope oneBotEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestMessageEventFromEnvelopeParsesPoke(t *testing.T) {
	event := messageEventFromEnvelope(pokeEnvelope(t))
	if event.Kind != EventKindNotice || event.SubType != "poke" {
		t.Fatalf("event = %#v", event)
	}
	if event.UserID != "10005" || event.TargetID != "10000" || event.GroupID != "20002" {
		t.Fatalf("ids = %#v", event)
	}
}

func pokeTestEvent() MessageEvent {
	return MessageEvent{
		Kind:     EventKindNotice,
		SubType:  "poke",
		SelfID:   "10000",
		UserID:   "10005",
		TargetID: "10000",
		GroupID:  "20002",
	}
}

func TestHandlePokeNoticeRepliesInPersona(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: `{"action":"both","text":"干嘛戳我呀"}`}
	runtime := NewRuntime(BotConfig{
		BotAccount:       "10000",
		PokeReplyEnabled: boolPointer(true),
		SystemPrompt:     "你是猫娘",
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})

	if err := runtime.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].Text != "干嘛戳我呀" || channel.sent[0].GroupID != "20002" {
		t.Fatalf("sent = %#v", channel.sent)
	}
	// 选了「戳回去再说一句」：先戳回去，再发文字。
	if calls := recordedCallsByAction(channel.callsSnapshot(), "group_poke"); len(calls) != 1 || stringFromAny(calls[0].params["user_id"]) != "10005" {
		t.Fatalf("poke back calls = %#v", calls)
	}
	// 旁路生成要带上人设。
	request := provider.requestSnapshot()
	if len(request.Messages) < 2 || request.Messages[0].Role != "system" {
		t.Fatalf("messages = %#v", request.Messages)
	}

	// 冷却期内的第二次戳直接忽略。
	if err := runtime.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 {
		t.Fatalf("cooldown ignored: %#v", channel.sent)
	}
}

func TestHandlePokeNoticeGates(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: `{"action":"text","text":"嗯？"}`}
	factory := func() (LLMProvider, error) { return provider, nil }

	// 开关默认关：一言不发。
	off := NewRuntime(BotConfig{BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, factory)
	if err := off.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("disabled poke replied: %#v", channel.sent)
	}

	// 戳的不是机器人：不掺和别人互戳。
	on := NewRuntime(BotConfig{BotAccount: "10000", PokeReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, factory)
	other := pokeTestEvent()
	other.TargetID = "10006"
	if err := on.handleNotice(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	// 机器人戳自己（有实现会回环）：同样忽略。
	self := pokeTestEvent()
	self.UserID = "10000"
	if err := on.handleNotice(context.Background(), self); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("gated pokes replied: %#v", channel.sent)
	}

	// 模型不可用：沉默而不是报错刷屏。
	silent := NewRuntime(BotConfig{BotAccount: "10000", PokeReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	if err := silent.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("llm-less poke replied: %#v", channel.sent)
	}
}

func TestClaimPokeReplyCooldown(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	if !runtime.claimPokeReply("bot", "10005", now) {
		t.Fatal("first claim rejected")
	}
	if runtime.claimPokeReply("bot", "10005", now.Add(pokeReplyCooldown/2)) {
		t.Fatal("cooldown not enforced")
	}
	// 不同的人互不影响，冷却过了再戳能回。
	if !runtime.claimPokeReply("bot", "10006", now) {
		t.Fatal("other user blocked")
	}
	if !runtime.claimPokeReply("bot", "10005", now.Add(pokeReplyCooldown+time.Second)) {
		t.Fatal("expired cooldown still blocking")
	}
}

func TestHandlePokeNoticeCanChooseToPokeBackOnlyOrIgnore(t *testing.T) {
	for _, tc := range []struct {
		reply     string
		wantPokes int
		wantSent  int
	}{
		{reply: `{"action":"poke"}`, wantPokes: 1, wantSent: 0},
		{reply: `{"action":"none"}`, wantPokes: 0, wantSent: 0},
	} {
		channel := &recordingChannel{}
		provider := &capturingLLMProvider{reply: tc.reply}
		runtime := NewRuntime(BotConfig{BotAccount: "10000", PokeReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		if err := runtime.handleNotice(context.Background(), pokeTestEvent()); err != nil {
			t.Fatal(err)
		}
		if got := len(recordedCallsByAction(channel.callsSnapshot(), "group_poke")); got != tc.wantPokes {
			t.Fatalf("%s pokes = %d", tc.reply, got)
		}
		if len(channel.sent) != tc.wantSent {
			t.Fatalf("%s sent = %#v", tc.reply, channel.sent)
		}
	}
}

func TestPokeReactionIncludesAgeTagsStatusAndPersonaDigest(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: `{"action":"poke","text":""}`}
	runtime := NewRuntime(BotConfig{
		BotAccount:       "10000",
		Name:             "Diana",
		PokeReplyEnabled: boolPointer(true),
		SystemPrompt:     "# Diana\n\n## 怎么说话\n不带呀啦尾词，十来二十字短句。",
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	now := int64(1700000200)
	runtime.remember(MessageEvent{
		Kind: EventKindGroup, GroupID: "20002", UserID: "10005", SenderName: "群友", SelfID: "10000", MessageID: "m1", Time: now - 125,
		RawMessage: "羡慕情头", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "羡慕情头"}}},
	})
	poke := pokeTestEvent()
	poke.Time = now
	if err := runtime.handleNotice(context.Background(), poke); err != nil {
		t.Fatal(err)
	}
	req := provider.requestSnapshot()
	if len(req.Messages) != 2 {
		t.Fatalf("messages = %#v", req.Messages)
	}
	sys := req.Messages[0].Content
	usr := req.Messages[1].Content
	if !strings.Contains(sys, "<instructions>") || !strings.Contains(sys, "Diana") {
		t.Fatalf("withUserFacingPersona missing XML instructions or name: %s", sys)
	}
	for _, want := range []string{"[2分钟前] 群友：羡慕情头", "<system-reminder>", "人设口吻（Diana）：", "SOUL.md"} {
		if !strings.Contains(usr, want) {
			t.Fatalf("poke instruction missing %q:\n%s", want, usr)
		}
	}
	if strings.Contains(usr, "<status>") {
		t.Fatalf("poke instruction should not include <status> block:\n%s", usr)
	}
	if strings.Contains(usr, "结合最近聊天说点具体的") {
		t.Fatalf("poke instruction still coerces forced topic narration: %s", usr)
	}
}
