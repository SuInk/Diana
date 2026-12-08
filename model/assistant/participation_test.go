package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParticipationRoundTripAndGroupInheritance(t *testing.T) {
	p := &ParticipationPreferences{Desire: 83, Social: 91, Followup: 42, Restraint: 19, Information: 0, CooldownSeconds: 45}
	cfg := BotConfig{Participation: p}.WithDefaults()
	data, err := json.Marshal(PayloadFromConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	var payload ConfigPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	restored := ConfigFromPayload(payload, cfg).WithDefaults()
	if got := restored.participationPreferences(); got != *p {
		t.Fatalf("round trip: %+v", got)
	}
	restored.Participation.Desire = 1
	if p.Desire != 83 {
		t.Fatal("configuration aliases caller memory")
	}
	r := NewRuntime(cfg, nil, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"custom":  {GroupID: "custom", Participation: &ParticipationPreferences{Desire: 0, Social: 81}},
		"preset":  {GroupID: "preset", ResponseMode: ResponseModeSuperActive},
		"inherit": {GroupID: "inherit"},
	}})
	if got := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "inherit"}).participationPreferences(); got != *p {
		t.Fatalf("inheritance: %+v", got)
	}
	if got := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "custom"}).participationPreferences(); got.Desire != 0 || got.Social != 81 {
		t.Fatalf("group override: %+v", got)
	}
	if got := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "preset"}).participationPreferences(); got.Desire != 100 {
		t.Fatalf("legacy group preset overridden by bot custom: %+v", got)
	}
}

func TestParticipationIndependentCooldownDefaults(t *testing.T) {
	for _, level := range ChatInLevels() {
		if got := (BotConfig{ChatInLevel: level}).participationPreferences().CooldownSeconds; got != 30 {
			t.Fatalf("level=%s cooldown=%d", level, got)
		}
	}
	for _, tc := range []struct {
		input string
		want  int
	}{
		{`{"desire":100}`, 30},
		{`{"desire":100,"cooldown_seconds":0}`, 0},
		{`{"desire":100,"cooldown_seconds":45}`, 45},
	} {
		var preferences ParticipationPreferences
		if err := json.Unmarshal([]byte(tc.input), &preferences); err != nil {
			t.Fatal(err)
		}
		if preferences.CooldownSeconds != tc.want {
			t.Fatalf("input=%s cooldown=%d want=%d", tc.input, preferences.CooldownSeconds, tc.want)
		}
		data, err := json.Marshal(PayloadFromConfig(BotConfig{Participation: &preferences}))
		if err != nil {
			t.Fatal(err)
		}
		var payload ConfigPayload
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		cfg := ConfigFromPayload(payload, BotConfig{}).WithDefaults()
		if got := cfg.participationPreferences().CooldownSeconds; got != tc.want {
			t.Fatalf("round trip cooldown=%d want=%d", got, tc.want)
		}
	}
}

func TestParticipationIsSoleIntentGate(t *testing.T) {
	cfg := BotConfig{ChatInLevel: ChatInLevelMax, ProactiveReplyChance: .01, ChatInThreshold: 1, ChatInCooldownSeconds: 600}.WithDefaults()
	settings := cfg.chatInSettings()
	decision := proactiveReplyDecision{ShouldReply: true, Category: "chat_in", Scores: testParticipationScores(30, 80), Confidence: .01, Substantive: false}
	if !decision.allows(.99, settings) || settings.Chance != 1 || settings.Participation.CooldownSeconds != 600 {
		t.Fatal("legacy gate still active")
	}
	decision.ShouldReply = false
	if decision.allows(0, settings) {
		t.Fatal("model silence overridden")
	}
	prompt := proactiveReplyRouterPromptForChatIn("旧规则：没有新信息不能发言", "", settings, false)
	if strings.Contains(prompt, "旧规则") || !strings.Contains(prompt, "闲聊档位：always") {
		t.Fatal(prompt)
	}
	if got := copyParticipation(&ParticipationPreferences{Desire: -1, Social: 101}); got.Desire != 0 || got.Social != 100 {
		t.Fatal(got)
	}
}

// 语义判断没有闲聊冷却：机器人刚插过话，评分本身看得到，不再另加固定秒数的硬闸。
// 冷却只留给规则和普通两种不调模型的模式，按机器人、按群各算各的。
func TestParticipationCooldownOnlyLimitsRandomModes(t *testing.T) {
	provider := &capturingLLMProvider{reply: `{"should_reply":true,"confidence":0.72,"category":"chat_in","scores":{"relevance":{"score":30,"reason":"群友间的讨论"},"substance":{"score":80,"reason":"有具体信息补充"}},"substantive":false,"target_message_id":"m","reason":"适合自然接话"}`}
	r := NewRuntime(BotConfig{Participation: &ParticipationPreferences{Desire: 100, CooldownSeconds: 30}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-a", GroupID: "g", UserID: "u", MessageID: "m", RawMessage: "茶喝完了"}
	route := func(e MessageEvent) bool {
		t.Helper()
		routed, _, _, allowed := r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: e, Text: e.RawMessage}})
		t.Logf("INPUT=%q PROFILE=%s GROUP=%s ALLOWED=%t REASON=%s", e.RawMessage, e.ProfileID, e.GroupID, allowed, routed.routingReason)
		return allowed
	}
	r.markChatInReplied(event)
	if !route(event) {
		t.Fatal("semantic chat-in must not be blocked by a cooldown")
	}

	random := NewRuntime(BotConfig{Participation: &ParticipationPreferences{TriggerMode: triggerModeRandom, RuleChance: 100, CooldownSeconds: 30}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		t.Fatal("random mode must not call the routing model")
		return nil, nil
	})
	routeRandom := func(e MessageEvent) (bool, string) {
		t.Helper()
		routed, _, _, allowed := random.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: e, Text: e.RawMessage}})
		return allowed, routed.routingReason
	}
	if allowed, reason := routeRandom(event); !allowed {
		t.Fatalf("routing alone must not start the cooldown: %s", reason)
	}
	random.markChatInReplied(event)
	if allowed, reason := routeRandom(event); allowed || !strings.Contains(reason, "随机接话冷却中") {
		t.Fatalf("random cooldown did not block: %s", reason)
	}
	other := event
	other.ProfileID = "bot-b"
	if allowed, _ := routeRandom(other); !allowed {
		t.Fatal("cooldown leaked to another robot")
	}
	other = event
	other.GroupID = "other"
	if allowed, _ := routeRandom(other); !allowed {
		t.Fatal("cooldown leaked to another group")
	}
	random.mu.Lock()
	random.chatInLastReplyAt[chatInCooldownKey(event)] = time.Now().Add(-31 * time.Second)
	random.mu.Unlock()
	if allowed, _ := routeRandom(event); !allowed {
		t.Fatal("expired cooldown still blocks")
	}
	if !random.chatInCooldownAllows(event, 0) {
		t.Fatal("zero must disable cooldown")
	}
}

// v0.8.105 线上：群友只发了一张表情包（一个空文本段 + 一个图片段，没有任何配文），
// 评分模型给出 chat_in 0.42 / answerability 0.52（理由是「能识别猫耳少女与南瓜图案
// 并进行针对性吐槽」），闲聊分支放行，机器人主动描述了这张图，还以「单凭图我认不出
// 具体是哪位角色」收尾。旧严格版路由本来有「单独图片通常不回复」的规则，改用评分后
// 没人接手，提示词里反而留着一句「图片不自动低分」给它兜底。
func TestParticipationPromptPinsBareImagesLow(t *testing.T) {
	prompt := ParticipationPreferences{Desire: 50}.prompt()
	// 纯图片与表情包压到 0.20 以下，且明确不主动回答梗图或普通截图里自带的问题。
	for _, want := range []string{
		"只有图片或表情包、没文字也没明确提问的消息",
		"chat_in 不超过 0.20",
		"一般不要对别人发的表情包回复",
		"没人问本人时不要主动回答梗图或普通截图里自带的问题",
		"机器人刚要求该发送者发图而这就是那张图",
		"随图文字明确在向全群提问求助",
		"「我能看图并吐槽两句」不是给高 chat_in 的理由",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("bare-image rule missing %q", want)
		}
	}
	// answerability 那边给玩笑、角色扮演开了豁免，纯图片不能顺着豁免溜回去：
	// 在一串玩梗中间甩一张没人问的表情包，机器人能做的仍然只是描述这张图。
	for _, want := range []string{"玩梗中途发来的纯表情包同样算", "描述一张没人问的图不是接梗"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("banter carve-out swallows the bare-image rule, missing %q", want)
		}
	}
	// 「短不等于没内容」的原意保留，但不再连带给独立图片发豁免。
	if !strings.Contains(prompt, "普通情绪和短句不自动低分，短不等于没内容") {
		t.Fatal("short-message protection lost")
	}
	for _, gone := range []string{"普通情绪、图片、表情、短句不自动低分", "图片、表情、短句不自动低分"} {
		if strings.Contains(prompt, gone) {
			t.Fatalf("blanket image protection still present: %q", gone)
		}
	}
	// 豁免句里不能再出现「图片」——否则又会和上面的纯图片规则互相打架。
	exempt := prompt[strings.Index(prompt, "普通情绪和短句"):]
	if end := strings.Index(exempt, "\n"); end >= 0 {
		exempt = exempt[:end]
	}
	if strings.Contains(exempt, "图") {
		t.Fatalf("exemption sentence still covers images: %q", exempt)
	}
}
