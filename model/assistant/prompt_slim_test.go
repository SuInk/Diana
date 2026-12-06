// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"os"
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

func TestAppendContextUsesVersionRefForSpeakerRulesABA(t *testing.T) {
	ownerRules := speakerToolRulesBlock(strings.Repeat("主人专属规则与审批边界说明。", 20))
	memberRules := speakerToolRulesBlock("")
	turn := func(rules, target, current string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
			{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: rules + "\n【当前消息的对话对象】\n" + target},
			{Role: llm.RoleUser, Content: current},
		}
	}

	// Turn 1: owner (full rules).
	t1 := turn(ownerRules, `{"reply_target":"self"}`, "主人: 第一问")
	log1 := appendTestLog(t, t1, "好")

	// Turn 2: member (explicit short empty notice).
	t2 := turn(memberRules, `{"reply_target":"none"}`, "群友: 第二问")
	c2 := continueFrom(log1, t2)
	if c2 == nil {
		t.Fatal("turn 2 should continue")
	}
	prefix2 := append(append([]llm.Message(nil), c2.Prefix...), c2.Append...)
	log2 := appendTestLog(t, prefix2, "收到")

	// Turn 3: back to owner -> must send compact version restore instead of repeating full ownerRules.
	t3 := turn(ownerRules, `{"reply_target":"self"}`, "主人: 第三问")
	c3 := continueFrom(log2, t3)
	if c3 == nil {
		t.Fatal("turn 3 should continue")
	}
	var appended3 string
	for _, msg := range c3.Append {
		appended3 += msg.Content + "\n"
	}
	if !strings.Contains(appended3, speakerToolRulesTitle) || !strings.Contains(appended3, speakerToolRulesRestorePrefix) {
		t.Fatalf("turn 3 should use version restore notice for owner rules:\n%s", appended3)
	}
	if strings.Contains(appended3, "主人专属规则与审批边界说明。") {
		t.Fatalf("turn 3 re-dumped full owner rules instead of restoring version:\n%s", appended3)
	}
}

func TestAppendContextEmitsClearNoticeWhenTailBlockDisappears(t *testing.T) {
	first := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
		{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
		{Role: llm.RoleSystem, Content: "【当前心情】\n有点开心。\n【当前消息的对话对象】\n{\"reply_target\":\"none\"}"},
		{Role: llm.RoleUser, Content: "甲: 早"},
	}
	log1 := appendTestLog(t, first, "早")

	// Turn 2: mood block disappears -> clear notice emitted once.
	second := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
		{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
		{Role: llm.RoleSystem, Content: "【当前消息的对话对象】\n{\"reply_target\":\"self\"}"},
		{Role: llm.RoleUser, Content: "甲: 吃了吗"},
	}
	c2 := continueFrom(log1, second)
	if c2 == nil {
		t.Fatal("turn 2 should continue")
	}
	var joined2 string
	for _, m := range c2.Append {
		joined2 += m.Content + "\n"
	}
	if !strings.Contains(joined2, clearableTailBlocks["【当前心情】"]) {
		t.Fatalf("expected mood clear notice in turn 2:\n%s", joined2)
	}

	// Turn 3: mood still absent -> clear notice must NOT repeat.
	prefix2 := append(append([]llm.Message(nil), c2.Prefix...), c2.Append...)
	log2 := appendTestLog(t, prefix2, "吃了")
	third := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
		{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
		{Role: llm.RoleSystem, Content: "【当前消息的对话对象】\n{\"reply_target\":\"none\"}"},
		{Role: llm.RoleUser, Content: "甲: 好"},
	}
	c3 := continueFrom(log2, third)
	if c3 == nil {
		t.Fatal("turn 3 should continue")
	}
	var joined3 string
	for _, m := range c3.Append {
		joined3 += m.Content + "\n"
	}
	if strings.Contains(joined3, "【当前心情】") {
		t.Fatalf("clear notice must not repeat on turn 3:\n%s", joined3)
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

func TestLiveSlimPromptOrderAndToolSelectionReplay(t *testing.T) {
	if os.Getenv("DIANA_LIVE_SLIM_REPLAY") != "1" {
		t.Skip("set DIANA_LIVE_SLIM_REPLAY=1 and DIANA_LIVE_LLM=1 to run live replay verification")
	}
	live := liveLLMClient(t)

	cfg := BotConfig{
		Name:          "Diana",
		Platform:      PlatformOneBotV11,
		BotAccount:    "10000",
		OwnerID:       "90001",
		GroupTriggers: []string{"Diana", "嘉然"},
		AgentEnabled:  true,
	}.WithDefaults()
	plugins := NewDefaultPluginManager()
	runtime := NewRuntime(cfg, nilChannel{}, plugins, nil, nil, nil, nil)
	memory := newMemoryUserMemoryStore()
	memory.profiles["20001"] = UserMemoryProfile{UserID: "20001", DisplayName: "Autumn", Favorability: 35, MessageCount: 42}
	runtime.SetUserMemoryStore(memory)

	cases := []struct {
		name        string
		input       string
		history     []llm.Message
		loadedTools []string
		wantSend    bool
		wantReplyTo string
		wantTool    string
		wantDirect  bool
	}{
		{name: "casual_chat", input: "Diana 刚吃完夜宵又饿了怎会如此", wantSend: true},
		{
			name:  "crowded_quote_reply_to",
			input: "Diana 帮我评评理，半夜吃烧烤到底算不算自律奖励餐",
			history: []llm.Message{
				{Role: llm.RoleUser, Content: "[历史 2026-12-02 21:00:01 message_id=9497] 路人甲（20002）: 明天早上九点上线新版本"},
				{Role: llm.RoleUser, Content: "[历史 2026-12-02 21:00:15 message_id=9498] 路人乙（20003）: 数据库迁移脚本跑过了吗"},
				{Role: llm.RoleUser, Content: "[历史 2026-12-02 21:00:30 message_id=9499] 路人丙（20004）: 我刚压测完 QPS 很稳", CacheBreakpoint: true},
			},
			wantSend:    true,
			wantReplyTo: "9500",
		},
		{name: "collapsed_chat_history", input: "Diana 帮我翻一下上个月群里谁最早提过部署迁移的事", wantTool: dianaChatHistoryToolName},
		{name: "compact_restored_contract", input: "Diana 帮我翻一下上个月群里谁最早提过部署迁移的事", loadedTools: []string{dianaChatHistoryToolName}, wantTool: dianaChatHistoryToolName, wantDirect: true},
	}

	for idx, tc := range cases {
		if idx > 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		t.Run(tc.name, func(t *testing.T) {
			event := MessageEvent{
				Kind:       EventKindGroup,
				Platform:   PlatformOneBotV11,
				GroupID:    "30001",
				UserID:     "20001",
				SenderName: "Autumn",
				MessageID:  "9500",
				RawMessage: tc.input,
				Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": tc.input}}},
			}
			registry, err := runtime.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, registry)

			var firstReq llm.GenerateRequest
			var firstResp *llm.GenerateResponse
			stepClient := llmClientFunc(func(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
				if firstResp == nil {
					firstReq = req
					var resp *llm.GenerateResponse
					var genErr error
					for attempt := 0; attempt < 3; attempt++ {
						if attempt > 0 {
							time.Sleep(time.Duration(attempt*3) * time.Second)
						}
						resp, genErr = live.Generate(ctx, req)
						if genErr == nil || (!strings.Contains(genErr.Error(), "503") && !strings.Contains(genErr.Error(), "429") && !strings.Contains(genErr.Error(), "overloaded")) {
							break
						}
					}
					if genErr != nil {
						return nil, genErr
					}
					firstResp = resp
				}
				return &llm.GenerateResponse{
					ToolCalls: []llm.ToolCall{{ID: "stop", Name: agent.FinalizeToolName, Arguments: map[string]any{"messages": []any{"ok"}}}},
				}, nil
			})
			runner, err := agent.NewRunner(stepClient, agent.Config{
				MaxSteps:         6,
				PlainTextNotSent: true,
				CoreTools:        replyAgentCoreTools,
				FeaturedTools:    replyFeaturedTools,
				SharedTools:      runtime.sharedAgentTools(event),
				FinalizeFields:   []agent.FinalizeField{replyToFinalizeField()},
			}.WithDefaults(), registry)
			if err != nil {
				t.Fatal(err)
			}
			hist := tc.history
			if len(hist) == 0 {
				hist = []llm.Message{{Role: llm.RoleUser, Content: "[历史 2026-12-02 21:00:00 message_id=9499] 路人甲（20002）: 今晚吃烧烤去了", CacheBreakpoint: true}}
			}
			reqMessages := []llm.Message{{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem}}
			reqMessages = append(reqMessages, hist...)
			reqMessages = append(reqMessages,
				llm.Message{Role: llm.RoleSystem, Content: tail, Priority: llm.MessagePrioritySystem},
				llm.Message{
					Role:     llm.RoleUser,
					Content:  currentPromptTextWithSemanticContext(event, tc.input, semanticReferenceContext{}, promptAnnotation{Now: time.Date(2026, 12, 2, 21, 1, 0, 0, cfg.Location())}),
					Priority: llm.MessagePriorityCurrent,
				},
			)
			_, err = runner.Run(context.Background(), agent.Request{
				Messages:    reqMessages,
				LoadedTools: tc.loadedTools,
				Hooks:       newReplyRunHooks(false),
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(firstReq.Messages[0].Content, "# 内置默认") {
				t.Fatalf("Messages[0] does not start with SOUL.md")
			}
			t.Logf("[%s] input_tokens=%d tool_calls=%+v text=%q", tc.name, firstResp.Usage.InputTokens, firstResp.ToolCalls, firstResp.Text)
			if tc.wantSend {
				if len(firstResp.ToolCalls) != 1 || firstResp.ToolCalls[0].Name != agent.FinalizeToolName {
					t.Fatalf("expected direct send on casual chat, got calls=%+v text=%q", firstResp.ToolCalls, firstResp.Text)
				}
				msgs := agent.SendMessages(firstResp.ToolCalls[0])
				t.Logf("[%s] bubbles=%q reply_to=%v", tc.name, msgs, firstResp.ToolCalls[0].Arguments[replyToFinalizeFieldName])
				if len(msgs) == 0 {
					t.Fatalf("expected non-empty casual reply bubbles, got %+v", firstResp.ToolCalls[0].Arguments)
				}
				for _, b := range msgs {
					if strings.Contains(b, "<diana-quote") {
						t.Fatalf("bubble leaked legacy <diana-quote> tag: %q", b)
					}
				}
				if tc.wantReplyTo != "" {
					rawReplyTo, _ := firstResp.ToolCalls[0].Arguments[replyToFinalizeFieldName].(string)
					if cleanModelReplyTargetArg(rawReplyTo) != tc.wantReplyTo {
						t.Fatalf("expected send.reply_to=%q in crowded topic switch, got %q", tc.wantReplyTo, rawReplyTo)
					}
				}
				return
			}
			hit := false
			for _, call := range firstResp.ToolCalls {
				rawArgs, _ := formatTestArgs(call.Arguments)
				if tc.wantDirect {
					if call.Name == agent.ToolsLoadToolName {
						t.Fatalf("expected direct execution without tool_search when contract is preloaded, got calls=%+v", firstResp.ToolCalls)
					}
					if (call.Name == agent.ToolsExecuteToolName || call.Name == agent.CodeModeToolName) && strings.Contains(rawArgs, tc.wantTool) {
						hit = true
					}
					continue
				}
				if (call.Name == agent.ToolsLoadToolName || call.Name == agent.ToolsExecuteToolName || call.Name == agent.CodeModeToolName) && strings.Contains(rawArgs, tc.wantTool) {
					hit = true
				}
			}
			if !hit {
				t.Fatalf("expected first step to load or execute %q, got calls=%+v text=%q", tc.wantTool, firstResp.ToolCalls, firstResp.Text)
			}
		})
	}
}

func formatTestArgs(args map[string]any) (string, error) {
	raw, err := json.Marshal(args)
	return string(raw), err
}
