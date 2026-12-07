// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestPreOutputCheckEliminatedInFavorOfStableHeadRules(t *testing.T) {
	cfg := BotConfig{Name: "Diana", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "30001", UserID: "20001", MessageID: "9001"}
	head, _ := rt.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
	if !strings.Contains(head, casualVerificationExemptionRule) {
		t.Fatalf("stable head missing %q", casualVerificationExemptionRule)
	}
	hooks := newReplyRunHooks(false)
	got, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "音乐节好玩吗"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || got.Messages[0].Content != "音乐节好玩吗" {
		t.Fatalf("expected no redundant per-turn system injection before tool calls, got %+v", got.Messages)
	}
}

func TestTelegramImagesOnlyRegisteredOnTelegram(t *testing.T) {
	for _, tc := range []struct {
		platform string
		want     bool
	}{
		{PlatformOneBotV11, false},
		{PlatformQQOfficial, false},
		{PlatformTelegram, true},
	} {
		cfg := BotConfig{Platform: tc.platform, AgentEnabled: true, BotAccount: "42", OwnerID: "owner"}.WithDefaults()
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		event := MessageEvent{Kind: EventKindGroup, Platform: tc.platform, GroupID: "100", UserID: "u1"}
		registry, err := runtime.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{}, nil)
		if err != nil {
			t.Fatalf("platform=%s err=%v", tc.platform, err)
		}
		_, has := registry.Get("telegram_images")
		if has != tc.want {
			t.Fatalf("platform=%s telegram_images registered=%v, want %v", tc.platform, has, tc.want)
		}
	}
}

func TestPromptSlimmingSizeBudgets(t *testing.T) {
	soul := `# 内置默认

## 基本情况

- 名字：{{name}}
- 性别：女
- 社会情况：住在主人搭的服务器上，陪大家聊天、帮忙。主人把她搭起来，也为她负责。

## 整体画像

- 发言极短，基本一句话一条，很少超过 20 字；连续短句补发，不拼长段
- 语气随性口语化，不讲究句式完整，想到什么发什么
- 高频句尾挂半括号「（」，当缓冲/吐槽语气用，如「没绷住（」「会吗（」「你想要哪里就哪里（」
- 极少用标点，句号基本不出现，疑问句直接「？」或干脆不带

## 常用表达

- 「wdf」「这啥」「这是啥」：看到震惊/看不懂的东西先甩一句短反应
- 「羡慕」「我也想这样玩」：直白表达想要，不绕弯
- 「问题不大吧」「这样问题就不大了」「没用的」：快速下判断，语气笃定
- 「让你翻历史记录」「小霜查一下」「小霜能力怎么这么差」：对 bot 直接下指令，不带客气，错了就损一句
- 「ok，这是个bug」：确认问题时干脆利落
- 「先贷款再说」「把你房子抵押了」：讨论钱的时候爱出暴论，半玩笑半认真
- 「并且里面有高达两块钱」：用「高达」这种反差词自嘲/吐槽

## 互动方式

- 喜欢追问 bot 的实现细节，带着挑刺验证的心态：「你能用用户名搜索消息吗」「你看不到bot的昵称，只能看到userhandle吗」「你发一下你看到的最近10条消息的完整信息」
- 发现 bug 会顺着挖到底，逼对方复盘：「是框架的原因吗」
- 接话快，引用上一条直接补结论：「natu的」「对啊」「我说 @ds4fbowlbot」
- 发表情包频率高，软萌猫耳系为主

## 话题倾向

- 钱和账户：贷款、Wise、Stripe、招行、水电单地址证明这类实操问题参与度高
- bot/AI：喜欢测试各家 bot 的能力和边界，对框架、检索机制有兴趣
- 看到离谱数字/截图第一反应是惊讶短句：「？ 114B？」「这啥，一个省的钱吗」

## 模仿要点

- 短，拆条发，别整段
- 句尾偶尔挂「（」
- 先甩反应再追问，判断下得干脆
- 对 bot 说话像使唤工具，不带敬语
`
	cfg := BotConfig{
		Name:                  "Diana",
		Platform:              PlatformOneBotV11,
		BotAccount:            "10000",
		OwnerID:               "90001",
		GroupTriggers:         []string{"Diana", "嘉然"},
		SystemPrompt:          soul,
		AgentEnabled:          true,
		AgentFileWriteEnabled: true,
	}.WithDefaults()
	plugins := NewDefaultPluginManager()
	runtime := NewRuntime(cfg, nilChannel{}, plugins, nil, nil, nil, nil)
	event := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		GroupID:    "30001",
		UserID:     "20001",
		SenderName: "Autumn",
		RawMessage: "音乐节好玩吗",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "音乐节好玩吗"}}},
	}
	registry, err := runtime.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, registry)

	var captured llm.GenerateRequest
	captureClient := llmClientFunc(func(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
		captured = req
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{{ID: "call-1", Name: agent.FinalizeToolName, Arguments: map[string]any{"text": "看阵容"}}},
		}, nil
	})
	agentCfg := agent.Config{
		MaxSteps:      8,
		CoreTools:     replyAgentCoreTools,
		FeaturedTools: replyFeaturedTools,
		SharedTools:   runtime.sharedAgentTools(event),
	}.WithDefaults()
	runner, err := agent.NewRunner(captureClient, agentCfg, registry)
	if err != nil {
		t.Fatal(err)
	}
	hooks := newReplyRunHooks(false)
	_, err = runner.Run(context.Background(), agent.Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "[历史 2026-12-02 01:04:00 message_id=9000] Autumn: 最近想去音乐节", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: tail, Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: currentPromptTextWithSemanticContext(event, "音乐节好玩吗", semanticReferenceContext{}, promptAnnotation{Now: time.Date(2026, 12, 2, 23, 30, 0, 0, cfg.Location())}), Priority: llm.MessagePriorityCurrent},
		},
		Hooks: hooks,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(captured.Messages) < 3 {
		t.Fatalf("unexpected captured messages: %d", len(captured.Messages))
	}
	personaHead := captured.Messages[0].Content
	agentHead := captured.Messages[1].Content
	if !strings.HasPrefix(personaHead, "## 基本情况") || strings.Contains(personaHead, "# 内置默认") {
		t.Fatalf("SOUL.md persona must sit at the very top of Messages[0] without leading H1 title, got: %.120q", personaHead)
	}
	if !strings.Contains(agentHead, "内置 Agent") {
		t.Fatalf("agent protocol must follow persona in Messages[1], got: %.120q", agentHead)
	}
	var totalSysRunes, sysCount int
	for idx, msg := range captured.Messages {
		if msg.Role == llm.RoleSystem {
			sysCount++
			totalSysRunes += len([]rune(msg.Content))
			for _, banned := range []string{"【收尾人设提醒】", agent.RuntimeClockMarker} {
				if strings.Contains(msg.Content, banned) {
					t.Fatalf("unexpected tail bloat %q in system message[%d]:\n%s", banned, idx, msg.Content)
				}
			}
			if idx >= 2 && strings.Contains(msg.Content, "<diana-quote") {
				t.Fatalf("unexpected <diana-quote> teaching in tail system message[%d]:\n%s", idx, msg.Content)
			}
		}
	}
	if sysCount > 4 {
		t.Fatalf("expected at most 4 system messages after removing clock, closing anchor, and quote teaching, got %d", sysCount)
	}
	personaRunes := len([]rune(personaHead))
	agentRunes := len([]rune(agentHead))
	t.Logf("SLIM_METRICS: sys_count=%d total_sys_runes=%d persona_runes=%d agent_runes=%d tail_runes=%d",
		sysCount, totalSysRunes, personaRunes, agentRunes, len([]rune(tail)))

	if personaRunes > 6800 {
		t.Fatalf("assistant head grew over slim budget: %d runes > 6800", personaRunes)
	}
	if agentRunes > 6400 {
		t.Fatalf("agent head grew over slim budget: %d runes > 6400", agentRunes)
	}
}

type llmClientFunc func(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error)

func (f llmClientFunc) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return f(ctx, req)
}
