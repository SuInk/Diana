// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestParticipationDecisionSpecRendersParsableRatings(t *testing.T) {
	spec := participationDecisionSpec(nil, 0)
	if err := spec.Validate(); err != nil {
		t.Fatalf("spec is invalid: %v", err)
	}
	raw, err := spec.RenderDecisionAnswers(map[string]llm.DecisionAnswer{
		"relevance":     {Kind: llm.DecisionNoul, Noul: 0.88},
		"chat_in":       {Kind: llm.DecisionScore, Score: 3, Confidence: 0.64},
		"expects_reply": {Kind: llm.DecisionNoul, Noul: 0.20},
	})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	ratings, err := parseParticipationRatings(raw)
	if err != nil {
		t.Fatalf("the rendered ratings did not parse: %v (%s)", err, raw)
	}
	if ratings.Relevance.Directed == nil || !*ratings.Relevance.Directed {
		t.Fatalf("expected directed=true, got %s", raw)
	}
	if ratings.Relevance.mustReply() {
		t.Fatalf("expected expects_reply=false, got %s", raw)
	}
	// 第四档就是 0.50 那个锚点。
	if ratings.ChatIn.Score == nil || *ratings.ChatIn.Score != 0.5 {
		t.Fatalf("expected the 0.50 anchor, got %s", raw)
	}
}

// Jev 对叫停消息稳定把绝大部分概率压在最低档，但总有一点散到别档，加权档位落在
// 0.05 左右；插值成 0.01 的话 ratingsAllow 认不出叫停，always 档照样接话。
func TestParticipationDecisionStopSnapsToZero(t *testing.T) {
	raw, err := participationDecisionSpec(nil, 0).RenderDecisionAnswers(map[string]llm.DecisionAnswer{
		"relevance":     {Kind: llm.DecisionNoul, Noul: 0.12},
		"chat_in":       {Kind: llm.DecisionScore, Score: 0.05, Confidence: 0.95},
		"expects_reply": {Kind: llm.DecisionNoul, Noul: 0.10},
	})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	ratings, err := parseParticipationRatings(raw)
	if err != nil {
		t.Fatalf("the rendered ratings did not parse: %v (%s)", err, raw)
	}
	if *ratings.ChatIn.Score != 0 {
		t.Fatalf("expected the stop level to render as 0, got %s", raw)
	}
	p := ParticipationPreferences{ChatLevel: "always"}
	if allowed, _ := p.ratingsAllow(ratings); allowed {
		t.Fatalf("always still chimed in after a stop: %s", raw)
	}
}

func TestParticipationWillingnessReachesBothModels(t *testing.T) {
	if len(participationChatInLevels) != len(participationChatInLevelValues) {
		t.Fatalf("levels and their values drifted apart: %d vs %d", len(participationChatInLevels), len(participationChatInLevelValues))
	}
	// 主人写的「什么情况下愿意接话」和换算那句，评分模型和判断模型都得读到，
	// 否则换了绑定的模型，同一个群的接话口味就变了。
	custom := PromptOverrides{promptParticipationWillingnessSpec.Key: "愿意接：\n- 有人聊猫\n不接：\n- 其他一切"}
	for name, text := range map[string]string{
		"评分提示词": participationScorePromptWith(custom),
		"判断模型":  participationDecisionSpec(custom, 0).Questions[1].Instructions,
	} {
		for _, want := range []string{"有人聊猫", participationWillingnessScale} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s 缺少 %q", name, want)
			}
		}
	}
	if !strings.Contains(participationScorePrompt, participationRelevanceTrue) {
		t.Fatal("the score prompt no longer carries the relevance criteria")
	}
}

func TestForeignCommandRuleReachesEveryRouter(t *testing.T) {
	const custom = "未点名本机的外部指令必须静默；普通群聊继续判断。"
	overrides := PromptOverrides{
		promptParticipationForeignCommandSpec.Key: custom,
	}
	for name, text := range map[string]string{
		"评分模型":    participationScorePromptWith(overrides),
		"判断模型相关度": participationDecisionSpec(overrides, 0).Questions[0].Instructions,
		"判断模型闲聊":  participationDecisionSpec(overrides, 0).Questions[1].Instructions,
	} {
		if !strings.Contains(text, custom) {
			t.Fatalf("%s 没有收到外部指令规则：%s", name, text)
		}
	}
}

// 路由请求必须带着题目表：绑对话模型时它是死重量，绑判断模型时它是唯一的契约来源。
func TestProactiveReplyRouteCarriesTheDecisionSpec(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"relevance":{"directed":false,"reason":"只是附和"},"chat_in":{"score":0.05,"reason":"只是附和"},"burst_1":{"directed":false,"reason":"只是附和"}}`,
	}}
	runtime := NewRuntime(BotConfig{
		BotAccount:              "42",
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	candidates := []proactiveReplyCandidate{
		{Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "message-1", SenderName: "Alice"}, Text: "有人知道这个报错吗"},
		{Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-2", MessageID: "message-2", SenderName: "Bob"}, Text: "我先去吃饭了"},
	}
	runtime.routeProactiveReplyBatch(context.Background(), candidates)
	if len(provider.requests) != 1 {
		t.Fatalf("router calls = %d, want 1", len(provider.requests))
	}
	spec := provider.requests[0].Decision
	if spec == nil {
		t.Fatal("the route request carried no decision spec")
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("spec is invalid: %v", err)
	}
	keys := map[string]bool{}
	for _, question := range spec.Questions {
		keys[question.Key] = true
	}
	// 当前配置走的是评分契约，请求里带的就该是评分那两道题。
	for _, want := range []string{"relevance", "chat_in"} {
		if !keys[want] {
			t.Fatalf("decision spec is missing %q: %v", want, keys)
		}
	}
}

func TestParticipationChatInLevelsAreEditable(t *testing.T) {
	levels, values := participationChatInLevelsFor(nil)
	if strings.Join(levels, "\n") != promptParticipationChatInLevelsSpec.Default || len(values) != len(participationChatInLevelValues) {
		t.Fatalf("default levels drifted from the registered prompt: %v %v", levels, values)
	}
	custom := PromptOverrides{promptParticipationChatInLevelsSpec.Key: "0.00 叫停\n\n0.40 普通闲聊\n0.90 有人聊猫"}
	spec := participationDecisionSpec(custom, 0)
	if err := spec.Validate(); err != nil {
		t.Fatalf("spec is invalid: %v", err)
	}
	chatIn := spec.Questions[1]
	if len(chatIn.Levels) != 3 || chatIn.Levels[2] != "0.90 有人聊猫" || chatIn.LevelValues[1] != 0.4 {
		t.Fatalf("custom levels were not used: %v %v", chatIn.Levels, chatIn.LevelValues)
	}
	for name, text := range map[string]string{
		"没写分数":  "叫停\n0.90 有人聊猫",
		"分数倒着排": "0.50 普通\n0.10 私聊",
		"超出上限":  "0.00 叫停\n0.95 有人聊猫",
		"只有一档":  "0.90 有人聊猫",
		"没有叫停档": "0.10 私聊\n0.90 有人聊猫",
	} {
		levels, _ := participationChatInLevelsFor(PromptOverrides{promptParticipationChatInLevelsSpec.Key: text})
		if len(levels) != len(participationChatInLevels) {
			t.Fatalf("%s: expected the default levels, got %v", name, levels)
		}
	}
}
