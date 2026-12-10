package assistant

import (
	"context"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestTelegramBotSemanticMentionDecision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		want  bool
	}{
		{"implicit mention", `{"mentions_self":true}`, true},
		{"unrelated", `{"mentions_self":false}`, false},
		{"missing decision", `{}`, false},
		{"invalid decision", `not json`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &capturingLLMProvider{reply: tc.reply}
			r := NewRuntime(BotConfig{BotAccount: "8888", GroupTriggers: []string{"Diana"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "g", UserID: "42", SenderIsBot: true}
			if !r.requiresTelegramBotMentionJudgment(event) {
				t.Fatal("bot semantic gate must default on")
			}
			if got := r.telegramBotMessageMentionsSelf(context.Background(), event, "Diana 你刚才那个建议能展开说说吗"); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// 线上一天 1153 次「别的 Bot 有没有在叫我」判断全部是否定。没叫名字、机器人上一句也不是
// 对它说的，直接判否，不占模型调用。
func TestTelegramBotMentionJudgmentSkipsModelWithoutStructuralHint(t *testing.T) {
	provider := &capturingLLMProvider{reply: `{"mentions_self":true}`}
	r := NewRuntime(BotConfig{BotAccount: "8888", GroupTriggers: []string{"Diana"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "g", UserID: "42", SenderIsBot: true}
	if r.telegramBotMessageMentionsSelf(context.Background(), event, "今日自动播报：天气晴") {
		t.Fatal("bot message without any hint was treated as addressing the bot")
	}
	if len(provider.requestSnapshot().Messages) != 0 {
		t.Fatal("model was called without a structural hint")
	}
}

func TestTelegramBotSemanticGateScope(t *testing.T) {
	for _, tc := range []struct {
		name     string
		event    MessageEvent
		disabled bool
		want     bool
	}{
		{"bot group", MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, SenderIsBot: true}, false, true},
		{"human", MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup}, false, false},
		{"private", MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, SenderIsBot: true}, false, false},
		// QQ 成员资料标了 is_robot 的账号同样要判，见 runtime_inbound.go。
		{"qq robot", MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, SenderIsBot: true}, false, true},
		{"disabled", MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, SenderIsBot: true}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := BotConfig{}
			if tc.disabled {
				cfg.TelegramSuppressBotMessages = boolPointer(false)
			}
			r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			if got := r.requiresTelegramBotMentionJudgment(tc.event); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// 被标记成机器人的账号明确 @ 了本机时，不再交给语义判定：判据就在 event 上。
// 线上那条以「@Diana（90001）」开头的群消息被判成「没提到你」整条丢掉，
// 走的正是这条路径，而且白花了一次模型调用。
func TestMarkedBotExplicitMentionSkipsJudgment(t *testing.T) {
	cfg := BotConfig{BotAccount: "90001", MarkedBotIDs: []string{"30003"}}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		t.Fatal("显式 @ 不该再问模型")
		return nil, nil
	})
	base := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20004",
		UserID: "30003", SelfID: "90001", MessageID: "m1",
	}

	atSelf := base
	atSelf.Segments = []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "90001"}},
		{Type: "text", Data: map[string]string{"text": " 这玩意好吃吗"}},
	}
	if runtime.requiresTelegramBotMentionJudgment(atSelf) {
		t.Fatal("被标记的账号明确 @ 本机时不该再走语义判定")
	}

	replyToSelf := base
	replyToSelf.Quoted = &QuotedMessage{MessageID: "bot-1", UserID: "90001"}
	if runtime.requiresTelegramBotMentionJudgment(replyToSelf) {
		t.Fatal("被标记的账号回复本机时不该再走语义判定")
	}

	// Telegram 没有 at 段，被点名记在 MentionTargets 里，同样应算显式 @ 本机。
	tgAtSelf := MessageEvent{
		Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100200",
		UserID: "30003", SelfID: "90001", MessageID: "m-tg-at", SenderIsBot: true,
		MentionTargets: []MessageMention{{UserID: "90001", Username: "diana_bot", Target: "self"}},
		Segments:       []MessageSegment{{Type: "text", Data: map[string]string{"text": "@diana_bot 在吗"}}},
	}
	if !eventExplicitlyMentionsBot(tgAtSelf, cfg) || runtime.requiresTelegramBotMentionJudgment(tgAtSelf) {
		t.Fatal("Telegram MentionTargets 指向本机时应按显式 @ 直接放行")
	}
}

// 没点名本机的普通发言仍旧要判：这条闸是用来挡机器人噪音的，不能顺手拆掉。
func TestMarkedBotOrdinaryMessageStillNeedsJudgment(t *testing.T) {
	cfg := BotConfig{BotAccount: "90001", MarkedBotIDs: []string{"30003"}}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	plain := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20004",
		UserID: "30003", SelfID: "90001", MessageID: "m2",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "今天天气不错"}}},
	}
	if !runtime.requiresTelegramBotMentionJudgment(plain) {
		t.Fatal("被标记的账号普通发言仍应走语义判定")
	}
	// @ 的是别人，也不算点名本机。
	atOther := plain
	atOther.Segments = []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "999"}},
		{Type: "text", Data: map[string]string{"text": " 你怎么看"}},
	}
	if !runtime.requiresTelegramBotMentionJudgment(atOther) {
		t.Fatal("@ 别人时仍应走语义判定")
	}
	// 引用的是别人的消息，同样不算。
	quoteOther := plain
	quoteOther.Quoted = &QuotedMessage{MessageID: "x", UserID: "999"}
	if !runtime.requiresTelegramBotMentionJudgment(quoteOther) {
		t.Fatal("引用别人时仍应走语义判定")
	}
}

type markedBotGateCaptureProvider struct {
	keys     []string
	purposes []string
}

func (p *markedBotGateCaptureProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.keys = append(p.keys, req.PromptCacheKey)
	p.purposes = append(p.purposes, llmUsagePurposeFromContext(ctx))
	return &llm.GenerateResponse{Text: `{"needs_reply":false,"mentions_self":false}`}, nil
}

func TestMarkedBotGateCallsTagPurposeAndSharePrefixCache(t *testing.T) {
	if !isSharedPrefixPromptCachePurpose(PurposeMarkedBotPrivate) || !isSharedPrefixPromptCachePurpose(PurposeMarkedBotMention) {
		t.Fatal("marked bot gate purposes must use shared prefix prompt cache routing")
	}
	if ModelBindingGroupOf(PurposeMarkedBotPrivate) == "" || ModelBindingGroupOf(PurposeMarkedBotMention) == "" {
		t.Fatal("marked bot gate purposes must be registered in llmPurposeGroup")
	}

	provider := &markedBotGateCaptureProvider{}
	r := NewRuntime(BotConfig{BotAccount: "8888", GroupTriggers: []string{"Diana"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})

	g1 := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "1001", UserID: "42", MessageID: "m1"}
	g2 := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "1002", UserID: "42", MessageID: "m2"}
	if r.telegramBotMessageMentionsSelf(context.Background(), g1, "Diana 看看这个") {
		t.Fatal("unexpected true for g1")
	}
	if r.telegramBotMessageMentionsSelf(context.Background(), g2, "Diana 看看那个") {
		t.Fatal("unexpected true for g2")
	}
	p1 := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "42", MessageID: "p1"}
	if r.markedBotPrivateMessageNeedsReply(context.Background(), p1, "收到") {
		t.Fatal("unexpected true for p1")
	}

	if len(provider.purposes) != 3 || provider.purposes[0] != PurposeMarkedBotMention || provider.purposes[1] != PurposeMarkedBotMention || provider.purposes[2] != PurposeMarkedBotPrivate {
		t.Fatalf("purposes = %#v, want [%s %s %s]", provider.purposes, PurposeMarkedBotMention, PurposeMarkedBotMention, PurposeMarkedBotPrivate)
	}
	if provider.keys[0] == "" || provider.keys[0] != provider.keys[1] {
		t.Fatalf("different groups with same marked_bot_mention prompt must share one cache routing key: %q vs %q", provider.keys[0], provider.keys[1])
	}
	if provider.keys[2] == "" || provider.keys[2] == provider.keys[0] {
		t.Fatalf("marked_bot_private must get its own non-empty shared routing key: %q vs %q", provider.keys[2], provider.keys[0])
	}
}
