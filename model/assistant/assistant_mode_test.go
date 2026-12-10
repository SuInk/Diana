package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestAssistantModeDoesNotInjectSilencePolicy(t *testing.T) {
	r := NewRuntime(BotConfig{ResponseMode: ResponseModeAssistant}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	prompt := r.systemPrompt(MessageEvent{Kind: EventKindPrivate, UserID: "u"}, nil)
	if strings.Contains(prompt, "无论是否被直接请求") || strings.Contains(prompt, "运行时会静默处理且不累计拒答") {
		t.Fatal("assistant mode must not force direct replies to be silent")
	}
}

func TestAssistantModeCanChatAtLowDesire(t *testing.T) {
	settings := BotConfig{ResponseMode: ResponseModeAssistant}.WithDefaults().chatInSettings()
	active := BotConfig{ResponseMode: ResponseModeActive}.WithDefaults().chatInSettings()
	if settings.Participation.replyLevel() != ChatInLevelLow || settings.Participation.Desire >= active.Participation.Desire {
		t.Fatalf("assistant=%#v active=%#v", settings, active)
	}
}

func TestAssistantModeRoutesPublicHelpAndGroupOverride(t *testing.T) {
	provider := &capturingLLMProvider{reply: `{"relevance":{"directed":true,"reason":"在找机器人解决编译错误"},"chat_in":{"score":0.1,"reason":"不是闲聊"}}`}
	r := NewRuntime(BotConfig{BotAccount: "42", ResponseMode: ResponseModeSuperActive, ProactiveReplyChance: 0.05, ProactiveReplyThreshold: 0.99}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"help-group": {GroupID: "help-group", ResponseMode: ResponseModeAssistant},
	}})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "help-group", UserID: "u", MessageID: "help", RawMessage: "这个编译错误怎么解决"}
	settings := r.effectiveConfigForEvent(event).chatInSettings()
	if settings.Participation.Desire != 25 {
		t.Fatalf("group override = %#v", settings)
	}
	routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
	if !allowed || !routed.proactiveReply || routed.chatInReply {
		t.Fatalf("public help blocked: %s", routed.routingReason)
	}
	if !strings.Contains(provider.requestSnapshot().Messages[0].Content, "闲聊档位：low") {
		t.Fatal("routing request missing assistant policy")
	}
}
