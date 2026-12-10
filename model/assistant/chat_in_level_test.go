// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLegacyNaturalInterjectionMigratesToMaxReplyDesire(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.NaturalInterjectionEnabled = boolPointer(true)
	settings := cfg.chatInSettings()
	if settings.Participation.Desire != 100 || settings.Participation.CooldownSeconds != 30 {
		t.Fatalf("legacy natural interjection settings = %#v", settings)
	}
}

func TestNaturalInterjectionCanBeConfiguredPerGroup(t *testing.T) {
	runtime := NewRuntime(BotConfig{NaturalInterjectionEnabled: boolPointer(false)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"natural": {GroupID: "natural", NaturalInterjectionEnabled: boolPointer(true)},
		"quiet":   {GroupID: "quiet", NaturalInterjectionEnabled: boolPointer(false)},
	}})
	if settings := runtime.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "natural"}).chatInSettings(); settings.Participation.Desire != 100 || settings.Participation.CooldownSeconds != 30 {
		t.Fatalf("natural group settings = %#v", settings)
	}
	if settings := runtime.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "quiet"}).chatInSettings(); settings.Participation.Desire == 100 {
		t.Fatalf("quiet group settings = %#v", settings)
	}
}

func TestChatInGenerationDeclineStaysSilent(t *testing.T) {
	provider := &refusalLLMProvider{replies: []string{"这句没有实质内容。" + replyRefusalMarker}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20002", RawMessage: "普通群聊", chatInReply: true}

	reply, err := runtime.replyTo(context.Background(), event, event.RawMessage)
	if !errors.Is(err, errChatInReplyDeclined) || reply != "" {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("declined chat-in sent messages: %#v", channel.sent)
	}
	if _, active := runtime.activeReplySuppression(event, time.Now()); active {
		t.Fatal("a silent chat-in decline must not activate user suppression")
	}
}

func TestChatInSurvivesConfigPayloadRoundTrip(t *testing.T) {
	// WebUI 存一次配置就会走这条来回转换；漏字段会静默把开关和档位重置成默认值。
	cfg := BotConfig{
		ChatInEnabled:              boolPointer(false),
		ChatInLevel:                ChatInLevelHigh,
		ChatInThreshold:            0.77,
		ChatInChance:               0.42,
		ChatInCooldownSeconds:      90,
		NaturalInterjectionEnabled: boolPointer(true),
	}
	got := ConfigFromPayload(PayloadFromConfig(cfg), BotConfig{})
	if got.ChatInEnabled == nil || *got.ChatInEnabled {
		t.Fatalf("chat-in switch lost in round trip: %#v", got.ChatInEnabled)
	}
	if got.ChatInLevel != ChatInLevelHigh {
		t.Fatalf("chat-in level = %q, want %q", got.ChatInLevel, ChatInLevelHigh)
	}
	if got.ChatInThreshold != 0.77 || got.ChatInChance != 0.42 || got.ChatInCooldownSeconds != 90 {
		t.Fatalf("chat-in overrides lost in round trip: %#v", got)
	}
	if got.NaturalInterjectionEnabled == nil || !*got.NaturalInterjectionEnabled {
		t.Fatalf("natural interjection switch lost in round trip: %#v", got.NaturalInterjectionEnabled)
	}
}

func TestChatInCooldownBlocksRepeatedInterjections(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001"}

	if !runtime.chatInCooldownAllows(event, time.Minute) {
		t.Fatal("first interjection should be allowed")
	}
	runtime.markChatInReplied(event)
	if runtime.chatInCooldownAllows(event, time.Minute) {
		t.Fatal("second interjection should be blocked by the cooldown")
	}
	// 冷却为 0 表示不限频。
	if !runtime.chatInCooldownAllows(event, 0) {
		t.Fatal("zero cooldown should never block")
	}
	// 冷却按群隔离，别的群不受影响。
	other := MessageEvent{Kind: EventKindGroup, GroupID: "456", UserID: "10001"}
	if !runtime.chatInCooldownAllows(other, time.Minute) {
		t.Fatal("cooldown must not leak across groups")
	}
}

func TestChatInReplyPromptOnlyAppearsForInterjections(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001", SenderName: "小明"}
	normal := runtime.systemPrompt(event, nil)
	event.chatInReply = true
	chatIn := runtime.systemPrompt(event, nil)
	if normal != chatIn {
		t.Fatalf("chat-in reply should not inject dynamic per-turn prompt differences:\nnormal=%q\nchatIn=%q", normal, chatIn)
	}
}

func TestChatInOffIsNotResurrectedByNaturalInterjection(t *testing.T) {
	settings := BotConfig{
		ResponseMode:               ResponseModeCustom,
		ChatInLevel:                ChatInLevelOff,
		NaturalInterjectionEnabled: boolPointer(true),
	}.chatInSettings()
	if settings.Participation.Desire != 0 {
		t.Fatalf("chat-in off was reopened by natural mode: %#v", settings)
	}
	// 其余档位的旧开关迁移成极高回复欲望，但仍保留频率限制。
	on := BotConfig{
		ResponseMode:               ResponseModeCustom,
		ChatInLevel:                ChatInLevelLow,
		NaturalInterjectionEnabled: boolPointer(true),
	}.chatInSettings()
	if on.Participation.Desire != 100 || on.Participation.CooldownSeconds != 30 {
		t.Fatalf("legacy natural mode did not migrate to max desire: %#v", on)
	}
}

func TestResponseModePresetClearsChatInFineTuning(t *testing.T) {
	preset := BotConfig{
		ResponseMode:          ResponseModeStandard,
		ChatInThreshold:       0.6,
		ChatInChance:          0.9,
		ChatInCooldownSeconds: 5,
	}.WithDefaults()
	if preset.ChatInLevel != ChatInLevelLow {
		t.Fatalf("preset level = %q", preset.ChatInLevel)
	}
	if preset.ChatInThreshold != 0 || preset.ChatInChance != 0 || preset.ChatInCooldownSeconds != 5 {
		t.Fatalf("preset kept stale fine-tuning: %#v", preset)
	}
	if settings := preset.chatInSettings(); settings.Participation.Desire != 25 {
		t.Fatalf("effective desire = %d, want the level preset", settings.Participation.Desire)
	}
	// 自定义模式下这三项仍然是用户说了算。
	custom := BotConfig{
		ResponseMode:          ResponseModeCustom,
		ChatInLevel:           ChatInLevelLow,
		ChatInThreshold:       0.6,
		ChatInChance:          0.9,
		ChatInCooldownSeconds: 5,
	}.WithDefaults()
	if custom.ChatInThreshold != 0.6 || custom.ChatInChance != 0.9 || custom.ChatInCooldownSeconds != 5 {
		t.Fatalf("custom mode lost fine-tuning: %#v", custom)
	}
}

func TestChatInCooldownIsNotConsumedByRoutingAlone(t *testing.T) {
	provider := &refusalLLMProvider{replies: []string{"端口被占了。"}}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "9", MessageID: "m-1", RawMessage: "这个报错什么意思", chatInReply: true}
	// 路由放行之后回复仍可能被质量审核或发送失败挡下来，那时冷却不该被吃掉。
	if !runtime.chatInCooldownAllows(event, time.Minute) {
		t.Fatal("cooldown was already consumed before any reply was sent")
	}
	if _, err := runtime.replyAndRecord(context.Background(), event, event.RawMessage, "replied_proactive"); err != nil {
		t.Fatalf("replyAndRecord: %v", err)
	}
	if runtime.chatInCooldownAllows(event, time.Minute) {
		t.Fatal("cooldown was not started after the interjection was delivered")
	}
}

// TestSocialReplyEnabledFlowsFromGroupConfig 群级开关要真的生效。GroupConfig 里
// 存了却没拷回生效配置，就是又一个「填了不生效」的输入框。
func TestSocialReplyEnabledFlowsFromGroupConfig(t *testing.T) {
	base := BotConfig{ResponseMode: ResponseModeStandard}.WithDefaults()
	runtime := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"social": {GroupID: "social", SocialReplyEnabled: boolPointer(true)},
		"quiet":  {GroupID: "quiet", SocialReplyEnabled: boolPointer(false)},
	}})

	social := runtime.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "social"})
	if !boolValue(social.SocialReplyEnabled, false) {
		t.Fatal("群级打开的社交性回应没有生效")
	}
	quiet := runtime.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "quiet"})
	if boolValue(quiet.SocialReplyEnabled, false) {
		t.Fatal("群级关掉的社交性回应没有生效")
	}
}
