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

// 被戳走主聊天：人设、发言者身份和最近聊天都和平常回复一样。12-07 生产里主人戳
// 机器人，旧的旁路提示词只带昵称，模型回「怎么啦 Winter」，没认出是主人。
func TestHandlePokeNoticeGoesThroughMainChat(t *testing.T) {
	for _, tc := range []struct {
		userID string
		owner  bool
	}{{"10005", true}, {"10006", false}} {
		channel := &recordingChannel{}
		provider := &capturingLLMProvider{reply: "干嘛戳我呀"}
		runtime := NewRuntime(BotConfig{
			BotAccount:       "10000",
			OwnerID:          "10005",
			PokeReplyEnabled: boolPointer(true),
			SystemPrompt:     "你是猫娘",
		}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		poke := pokeTestEvent()
		poke.UserID = tc.userID
		if err := runtime.handleNotice(context.Background(), poke); err != nil {
			t.Fatal(err)
		}
		if sent := waitForSentText(t, channel, "干嘛戳我呀"); sent.GroupID != "20002" {
			t.Fatalf("sent = %#v", sent)
		}
		var prompt strings.Builder
		for _, message := range provider.requestSnapshot().Messages {
			prompt.WriteString(message.Content + "\n")
		}
		text := prompt.String()
		for _, want := range []string{"你是猫娘", pokeCurrentMessageText} {
			if !strings.Contains(text, want) {
				t.Fatalf("user %s main chat prompt missing %q:\n%s", tc.userID, want, text)
			}
		}
		if got := strings.Contains(text, currentSpeakerIdentityMarker+promptSpeakerOwner); got != tc.owner {
			t.Fatalf("user %s owner marker = %v, want %v:\n%s", tc.userID, got, tc.owner, text)
		}

		// 冷却期内的第二次戳只进历史，不再触发回复。
		calls := provider.callCount()
		if err := runtime.handleNotice(context.Background(), poke); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if provider.callCount() != calls {
			t.Fatalf("user %s cooldown poke reached the model", tc.userID)
		}
	}
}

func TestHandlePokeNoticeGates(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: "嗯？"}
	factory := func() (LLMProvider, error) { return provider, nil }

	// 开关默认关：一言不发。
	off := NewRuntime(BotConfig{BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, factory)
	if err := off.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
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
	time.Sleep(50 * time.Millisecond)
	if len(channel.sentSnapshot()) != 0 || provider.callCount() != 0 {
		t.Fatalf("gated pokes replied: %#v", channel.sentSnapshot())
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
