package assistant

import (
	"context"
	"fmt"
	"testing"
)

// 语义判断没有闲聊冷却：刚插过话也照常按评分放行。
func TestSuperActiveRoutingHasNoChatCooldown(t *testing.T) {
	for _, category := range []string{"chat_in", "needs_response", "bot_related"} {
		t.Run(category, func(t *testing.T) {
			provider := &capturingLLMProvider{reply: fmt.Sprintf(`{"should_reply":true,"confidence":0.78,"category":%q,"scores":{"relevance":{"score":80,"reason":"接话"},"substance":{"score":80,"reason":"有内容"}},"target_message_id":"msg","directed_at_bot":true,"substantive":false}`, category)}
			r := NewRuntime(BotConfig{BotAccount: "42", ResponseMode: ResponseModeSuperActive, ProactiveReplyChance: 0.05, ProactiveReplyThreshold: 0.99}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			event := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u", MessageID: "msg", RawMessage: "今天心情不错"}
			r.markChatInReplied(event)
			for i := 0; i < 10; i++ {
				routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
				if !allowed || !routed.proactiveReply {
					t.Fatalf("route rejected: %s", routed.routingReason)
				}
			}
		})
	}
}

func TestSuperActiveIntentAllowsSubstantiveRepliesAndQuestions(t *testing.T) {
	cfg := BotConfig{ResponseMode: ResponseModeSuperActive}.WithDefaults()
	settings := cfg.chatInSettings()
	if !settings.Enabled || settings.Natural || settings.Chance != 1 || settings.Participation.CooldownSeconds != 30 {
		t.Fatalf("settings = %#v", settings)
	}
	for _, category := range []string{"chat_in", "needs_response", "bot_related"} {
		d := proactiveReplyDecision{ShouldReply: true, Scores: testParticipationScores(80, 80), Confidence: 0.78, Category: category, DirectedAtBot: true}
		if !d.allows(0.9, settings) {
			t.Fatalf("super active rejected %s", category)
		}
		d.ShouldReply = false
		if d.allows(0.9, settings) {
			t.Fatalf("super active overrode silence for %s", category)
		}
	}
	for _, d := range []proactiveReplyDecision{
		{ShouldReply: true, Confidence: 0.9, Category: "none"},
		{ShouldReply: true, Confidence: 0.9, Category: "bot_related"},
		{ShouldReply: true, Confidence: -0.1, Category: "chat_in"},
		{ShouldReply: true, Confidence: 1.1, Category: "chat_in"},
	} {
		if d.allows(0.9, settings) {
			t.Fatalf("invalid decision passed: %#v", d)
		}
	}
	standard := BotConfig{ResponseMode: ResponseModeStandard}.WithDefaults()
	if !(proactiveReplyDecision{ShouldReply: true, Confidence: 0.78, Category: "needs_response"}).allows(0.9, standard.chatInSettings()) {
		t.Fatal("legacy threshold must not override model intent")
	}
}

func TestSuperActiveGroupOverride(t *testing.T) {
	r := NewRuntime(BotConfig{ResponseMode: ResponseModeSuperActive}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"quiet": {GroupID: "quiet", ResponseMode: ResponseModeQuiet},
		"super": {GroupID: "super", ResponseMode: ResponseModeSuperActive},
	}})
	for _, group := range []string{"quiet", "super", "inherit"} {
		settings := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: group}).chatInSettings()
		if (settings.Participation.Desire == 100) != (group != "quiet") {
			t.Fatalf("group %s settings = %#v", group, settings)
		}
	}
}
