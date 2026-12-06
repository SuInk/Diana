// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type chatGatewayScriptCall struct {
	purpose string
	req     llm.GenerateRequest
}

type chatGatewayScriptProvider struct {
	mu      sync.Mutex
	handler func(ctx context.Context, callIndex int, purpose string, req llm.GenerateRequest) (*llm.GenerateResponse, error)
	calls   []chatGatewayScriptCall
}

func (p *chatGatewayScriptProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	idx := len(p.calls)
	purpose := llmUsagePurposeFromContext(ctx)
	p.calls = append(p.calls, chatGatewayScriptCall{purpose: purpose, req: req})
	handler := p.handler
	p.mu.Unlock()
	return handler(ctx, idx, purpose, req)
}

type chatGatewayStubTool struct {
	name   string
	output string
	called int
	mu     sync.Mutex
}

func (t *chatGatewayStubTool) Name() string        { return t.name }
func (t *chatGatewayStubTool) Description() string { return "stub backend tool for testing" }
func (t *chatGatewayStubTool) Run(_ context.Context, _ map[string]any) (string, error) {
	t.mu.Lock()
	t.called++
	t.mu.Unlock()
	return t.output, nil
}

func TestChatGatewayPurposeAndActivation(t *testing.T) {
	if !chatGatewayActive(context.Background()) {
		t.Fatal("chatGatewayActive should be true for normal chat replies")
	}
	if chatGatewayActive(withLLMUsagePurpose(context.Background(), PurposeSubtask)) {
		t.Fatal("chatGatewayActive should be false for subtask runs")
	}
}

func TestChatGatewayNormalizeReply(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain text unchanged",
			in:   "  晚上好呀  ",
			want: "晚上好呀",
		},
		{
			name: "chatluna message tags split into bubbles",
			in:   "<message>诶……这个嘛</message><message>这我就不知道了（）</message>",
			want: "诶……这个嘛" + notificationSplitMarker + "这我就不知道了（）",
		},
		{
			name: "blank lines split into bubbles for plain text",
			in:   "？\n\n发什么癫呢",
			want: "？" + notificationSplitMarker + "发什么癫呢",
		},
		{
			name: "trailing silent tag after blank line is dropped",
			in:   "这边跑命令的沙箱坏掉了\n\n<silent reason=\"无需多说\"/>",
			want: "这边跑命令的沙箱坏掉了",
		},
		{
			name: "silent paragraph with a reason after blank line is dropped",
			in:   "先说一句\n\n<silent/>图还在画，等出图",
			want: "先说一句",
		},
		{
			name: "plain text before message tags becomes its own bubbles",
			in:   "Anthropic 和 OpenAI 发了联合声明\n\n翻译过来就是「联合声明」<message>两家对头突然联手，还挺少见的</message>",
			want: "Anthropic 和 OpenAI 发了联合声明" + notificationSplitMarker + "翻译过来就是「联合声明」" + notificationSplitMarker + "两家对头突然联手，还挺少见的",
		},
		{
			name: "message tag quoted in inline code beside prose stays literal",
			in:   "要分条就写 `<message>一句</message>` 这样",
			want: "要分条就写 `<message>一句</message>` 这样",
		},
		{
			name: "silent tag between bubbles is dropped",
			in:   "先说一句\n\n<silent/>\n\n再说一句",
			want: "先说一句" + notificationSplitMarker + "再说一句",
		},
		{
			name: "code block blank lines stay intact",
			in:   "```go\nfunc a() {}\n\nfunc b() {}\n```",
			want: "```go\nfunc a() {}\n\nfunc b() {}\n```",
		},
		{
			name: "empty message tags collapse to empty",
			in:   "<message>   </message>",
			want: "",
		},
		{
			name: "legacy send tags split into bubbles",
			in:   "<send>好感度是分账的</send>\n<send>每个群单独记</send>",
			want: "好感度是分账的" + notificationSplitMarker + "每个群单独记",
		},
		{
			name: "nested send tags stripped cleanly",
			in:   "<send>至于那个<send>标签是我手滑了</send>",
			want: "至于那个标签是我手滑了",
		},
		{
			name: "stray closing send tag stripped outside code",
			in:   "来啦来啦</send>",
			want: "来啦来啦",
		},
		{
			name: "inline backtick send tag preserved",
			in:   "代码里写了 `<send>` 和 `</send>` 标签",
			want: "代码里写了 `<send>` 和 `</send>` 标签",
		},
		{
			name: "send wrapper around silent collapses to empty",
			in:   "<send><silent/></send>",
			want: "",
		},
		{
			name: "leading silent with a trailing reason stays silent",
			in:   "<silent/>图还在画，等出图",
			want: "",
		},
		{
			name: "leading silent after reply tag stays silent",
			in:   `<reply id="12345"/><silent/>不跟我说话`,
			want: "",
		},
		{
			name: "silent tag in the middle is stripped and the rest is sent",
			in:   "好的，图画好了<silent/>",
			want: "好的，图画好了",
		},
		{
			name: "silent tag inside inline code preserved",
			in:   "静默就输出 `<silent/>` 这个标记",
			want: "静默就输出 `<silent/>` 这个标记",
		},
		{
			name: "reply tag on single plain text",
			in:   `<reply id="12345"/>收到啦`,
			want: `<diana-quote id="12345"/>收到啦`,
		},
		{
			name: "leading reply tag before multiple message tags",
			in:   `<reply id="12345"/><message>第一句</message><message>第二句</message>`,
			want: `<diana-quote id="12345"/>第一句` + notificationSplitMarker + "第二句",
		},
		{
			name: "per-message reply tags preserved on each bubble",
			in:   `<message><reply id="111"/>回第一条</message><message><reply id="222"/>回第二条</message>`,
			want: `<diana-quote id="111"/>回第一条` + notificationSplitMarker + `<diana-quote id="222"/>回第二条`,
		},
		{
			name: "leading reply tag with blank-line split attaches to first bubble",
			in:   "<reply id=\"12345\"/>第一句\n\n第二句",
			want: `<diana-quote id="12345"/>第一句` + notificationSplitMarker + "第二句",
		},
		{
			name: "bare reply tag without body collapses to empty",
			in:   `<reply id="12345"/>   `,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chatGatewayNormalizeReply(tc.in); got != tc.want {
				t.Fatalf("chatGatewayNormalizeReply(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestChatGatewaySystemPromptSlimAndStableHead(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Name = "迷路哭"
	cfg.SystemPrompt = "你是迷路哭，QQ群里的普通群友。"
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	eventA := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", SenderName: "甲"}
	eventB := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2002", SenderName: "乙"}
	headA, _ := rt.chatGatewaySystemPromptParts(eventA, nil, cfg, RelationshipPolicy{})
	headB, _ := rt.chatGatewaySystemPromptParts(eventB, nil, cfg, RelationshipPolicy{Owner: true})

	if headA != headB {
		t.Fatalf("chat gateway head should stay byte-identical across speakers for prefix cache:\nA=%q\nB=%q", headA, headB)
	}
	if !strings.Contains(headA, "你是迷路哭") {
		t.Fatalf("head missing persona: %q", headA)
	}
	if !strings.Contains(headA, "tools_execute") {
		t.Fatalf("head missing on-demand tool guidance: %q", headA)
	}
	for _, wantHint := range []string{"<rules>", "</rules>", "natural conversational prose", "Never guess unfamiliar names", "Apply recalled memory and history naturally", "send(...)", "never call a tool just to send a regular chat reply", `<reply id="MSG_ID"/>`, `<silent reason="..."/>`} {
		if !strings.Contains(headA, wantHint) {
			t.Fatalf("chat gateway head missing %q: %q", wantHint, headA)
		}
	}
	// 「拿不准的名字/梗先 recall、看不懂的图先 image」写在 search 族成员说明里，不在 <rules>。
	if strings.Contains(headA, `search(action="recall")`) {
		t.Fatalf("search routing should live in the search tool description, not <rules>: %q", headA)
	}
	for _, member := range assistantSearchToolFamily().Members {
		if member.Action == "recall" && !strings.Contains(member.Summary, "别凭读音") {
			t.Fatalf("recall summary should say when to use it: %q", member.Summary)
		}
		if member.Action == "image" && !strings.Contains(member.Summary, "界面碎字") {
			t.Fatalf("image summary should say when to use it: %q", member.Summary)
		}
	}
	_, tailA := rt.chatGatewaySystemPromptParts(eventA, nil, cfg, RelationshipPolicy{})
	// 「没调工具不许说已设好」放在紧挨当前消息的 tail：放进 head 的 <rules> 在回放里几乎不起作用。
	if !strings.Contains(tailA, "本轮必须有工具结果确认") || strings.Contains(headA, "本轮必须有工具结果确认") {
		t.Fatalf("claim reminder must live in the tail only: head=%q tail=%q", headA, tailA)
	}
	if strings.Contains(tailA, "【当前心情】") {
		t.Fatalf("chat gateway tail should not inject mood instruction block: %q", tailA)
	}
	offCfg := cfg
	offCfg.ReplyReferenceMode = ReplyDecorationOff
	headOff, _ := rt.chatGatewaySystemPromptParts(eventA, nil, offCfg, RelationshipPolicy{})
	if strings.Contains(headOff, `<reply id="MSG_ID"/>`) {
		t.Fatalf("reply_reference_mode=off should not advertise <reply id=.../>: %q", headOff)
	}
	for _, bloat := range []string{"内置 Agent", "【可用贴纸目录】", "<tool_guidelines>"} {
		if strings.Contains(headA, bloat) {
			t.Fatalf("chat gateway head should not contain %q", bloat)
		}
	}
}

func TestChatGatewayCasualReplySingleTurnPlainText(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Name = "迷路哭"
	cfg.SystemPrompt = "你是迷路哭，说话简短自然。"
	cfg.ReplySplitRules = []string{}

	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, _ int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			for _, tool := range req.Tools {
				if tool.Name == "use_tool" {
					t.Fatalf("primary chat still exposes use_tool: %#v", req.Tools)
				}
			}
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleSystem && strings.Contains(msg.Content, "内置 Agent") {
					t.Fatalf("unexpected built-in agent system prompt injected: %q", msg.Content)
				}
			}
			return &llm.GenerateResponse{
				Text:  "<think>打个招呼</think><message>在呢</message><message>怎么啦</message>",
				Model: "test-chat",
			}, nil
		},
	}
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", SenderName: "小明", MessageID: "m1", ToMe: true}
	head, _ := rt.chatGatewaySystemPromptParts(event, nil, cfg, RelationshipPolicy{})
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "在吗", Priority: llm.MessagePriorityCurrent},
	}
	reply, err := rt.generateReply(context.Background(), cfg, event, RelationshipPolicy{}, messages, agent.NewToolRegistry())
	if err != nil {
		t.Fatalf("generateReply failed: %v", err)
	}
	want := "在呢" + notificationSplitMarker + "怎么啦"
	if reply != want {
		t.Fatalf("reply = %q, want %q", reply, want)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(provider.calls))
	}
}

func TestChatGatewaySilentDirective(t *testing.T) {
	cfg := DefaultBotConfig()
	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, _ int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
			return &llm.GenerateResponse{Text: "<silent/>", Model: "test-chat"}, nil
		},
	}
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", MessageID: "m2"}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "你是迷路哭", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "哈哈哈", Priority: llm.MessagePriorityCurrent},
	}
	_, err := rt.generateReply(context.Background(), cfg, event, RelationshipPolicy{}, messages, agent.NewToolRegistry())
	var silentErr *modelSilentFinishError
	if !errors.As(err, &silentErr) {
		t.Fatalf("err = %v, want *modelSilentFinishError", err)
	}
}

func TestChatGatewayCallsDeferredToolDirectly(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.Name = "迷路哭"
	cfg.SystemPrompt = "你是迷路哭。"
	cfg.NaturalReplySplitEnabled = boolPointer(false)
	cfg.ReplySplitRules = []string{}

	stub := &chatGatewayStubTool{
		name:   "demo_lookup",
		output: "Go 1.24 默认启用 SwissTable map 实现。",
	}
	fullRegistry := agent.NewToolRegistry(stub)

	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, callIdx int, purpose string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			if purpose != PurposeReply {
				t.Fatalf("unexpected purpose %q: tools run inside the primary loop, no worker model", purpose)
			}
			if callIdx == 0 {
				// 按需工具不在工具定义里，只在目录里出现。
				for _, td := range req.Tools {
					if td.Name == "demo_lookup" {
						t.Fatalf("deferred tool exposed as a definition: %#v", req.Tools)
					}
				}
				if !requestMessagesContain(req.Messages, "- demo_lookup") {
					t.Fatal("on-demand catalog missing demo_lookup")
				}
				return &llm.GenerateResponse{
					Model: "test-chat",
					ToolCalls: []llm.ToolCall{{
						ID:        "exec-1",
						Name:      agent.ToolsExecuteToolName,
						Arguments: map[string]any{"name": "demo_lookup", "input": map[string]any{}},
					}},
				}, nil
			}
			return &llm.GenerateResponse{
				Model: "test-chat",
				Text:  "查到了，Go 1.24 默认换成 SwissTable 了",
			}, nil
		},
	}

	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", SenderName: "小明", MessageID: "m3", ToMe: true}
	ctx := withReplyToolTrace(context.Background())
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "你是迷路哭", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "Go 1.24 的 map 改成啥了", Priority: llm.MessagePriorityCurrent},
	}
	reply, err := rt.generateReply(ctx, cfg, event, RelationshipPolicy{}, messages, fullRegistry)
	if err != nil {
		t.Fatalf("generateReply failed: %v", err)
	}
	if !strings.Contains(reply, "SwissTable") {
		t.Fatalf("reply = %q, want SwissTable", reply)
	}
	if stub.called != 1 {
		t.Fatalf("deferred tool called = %d, want 1", stub.called)
	}
	if len(replyToolTraceFromContext(ctx).take()) == 0 {
		t.Fatal("expected reply tool trace to capture the tools_execute exchange")
	}
	if len(provider.calls) != 2 {
		t.Fatalf("model calls = %d, want 2 (tool step + reply)", len(provider.calls))
	}
}

func TestChatGatewaySanitizesLegacySendTagsInHistory(t *testing.T) {
	legacyCall := llm.Message{
		Role:      llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{ID: llm.HistoryToolCallIDPrefix + "old-1", Name: "web_search", Arguments: map[string]any{"query": "test"}}},
	}
	legacyResult := llm.Message{
		Role:       llm.RoleTool,
		ToolCallID: llm.HistoryToolCallIDPrefix + "old-1",
		ToolName:   "web_search",
		Content:    "old result",
	}
	gwCall := llm.Message{
		Role:      llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{ID: llm.HistoryToolCallIDPrefix + "gw-1", Name: agent.ToolsExecuteToolName, Arguments: map[string]any{"name": "relationship", "input": map[string]any{}}}},
	}
	gwResult := llm.Message{
		Role:       llm.RoleTool,
		ToolCallID: llm.HistoryToolCallIDPrefix + "gw-1",
		ToolName:   agent.ToolsExecuteToolName,
		Content:    "好感度 50",
	}
	historySendCall := llm.Message{
		Role:      llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{ID: llm.HistoryReplyCallIDPrefix + "r1", Name: "send", Arguments: map[string]any{"text": "<send>干嘛</send>\n<send>手滑了</send>"}}},
	}
	historySendResult := llm.Message{
		Role:            llm.RoleTool,
		ToolCallID:      llm.HistoryReplyCallIDPrefix + "r1",
		ToolName:        "send",
		Content:         "已发送",
		CacheBreakpoint: true,
	}
	in := []llm.Message{
		{Role: llm.RoleSystem, Content: "你是嘉然"},
		{Role: llm.RoleUser, Content: "你刚才怎么发了 `<send>` 出来"},
		legacyCall,
		legacyResult,
		gwCall,
		gwResult,
		historySendCall,
		historySendResult,
		{Role: llm.RoleUser, Content: "现在呢"},
	}
	out := sanitizeChatGatewayHistoryMessages(in, map[string]bool{agent.ToolsExecuteToolName: true}, false)
	if len(out) != 6 {
		t.Fatalf("expected legacy web_search pair and history send tool result removed, got len=%d: %#v", len(out), out)
	}
	if out[1].Content != in[1].Content {
		t.Fatalf("user message should remain untouched, got %q", out[1].Content)
	}
	if out[2].ToolCalls[0].Name != agent.ToolsExecuteToolName || out[3].ToolName != agent.ToolsExecuteToolName {
		t.Fatalf("expected tools_execute history messages preserved, got %#v / %#v", out[2], out[3])
	}
	if len(out[4].ToolCalls) != 0 {
		t.Fatalf("history send tool call should be flattened to plain assistant text, got %#v", out[4].ToolCalls)
	}
	if !out[4].CacheBreakpoint {
		t.Fatalf("expected CacheBreakpoint from dropped history send result to propagate to assistant message")
	}
	if strings.Contains(out[4].Content, "<send") || strings.Contains(out[4].Content, "</send") {
		t.Fatalf("assistant history still contains send tags: %q", out[4].Content)
	}
	if out[4].Content != "干嘛\n手滑了" {
		t.Fatalf("sanitized assistant history = %q, want %q", out[4].Content, "干嘛\n手滑了")
	}
}

func TestChatGatewayReplyTagEndToEndDelivery(t *testing.T) {
	t.Run("multi-bubble per-message reply tags", func(t *testing.T) {
		cfg := DefaultBotConfig()
		cfg.Platform = PlatformOneBotV11
		cfg.Name = "嘉然"
		cfg.BotAccount = "10000"
		cfg.Enabled = true
		cfg.ReplyReferenceMode = ReplyDecorationAuto
		cfg.NaturalReplySplitEnabled = boolPointer(true)
		cfg.ReplySplitRules = []string{}

		channel := &recordingChannel{}
		provider := &chatGatewayScriptProvider{
			handler: func(_ context.Context, _ int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				return &llm.GenerateResponse{
					Model: "k3",
					Text:  `<reply id="10001"/><message>回前一条</message><message><reply id="10002"/>顺便回后一条</message>`,
				}, nil
			},
		}
		rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})

		m1 := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10002", MessageID: "10001", RawMessage: "前一条", Time: 100}
		m2 := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10003", MessageID: "10002", RawMessage: "后一条", Time: 101, ToMe: true}
		rt.remember(m1)
		rt.remember(m2)

		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "你是嘉然", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "后一条", Priority: llm.MessagePriorityCurrent},
		}
		reply, err := rt.generateReply(context.Background(), cfg, m2, RelationshipPolicy{}, messages, agent.NewToolRegistry())
		if err != nil {
			t.Fatalf("generateReply failed: %v", err)
		}
		if _, err := rt.sendDecorated(context.Background(), m2, reply, outboundDecoration{}); err != nil {
			t.Fatalf("sendDecorated failed: %v", err)
		}
		sent := channel.sentSnapshot()
		if len(sent) != 2 {
			t.Fatalf("expected 2 bubbles sent, got %d: %+v", len(sent), sent)
		}
		if sent[0].ReplyMessageID != "10001" || sent[0].Text != "回前一条" {
			t.Fatalf("bubble 0 = {ReplyMessageID:%q Text:%q}, want {10001 回前一条}", sent[0].ReplyMessageID, sent[0].Text)
		}
		if sent[1].ReplyMessageID != "10002" || sent[1].Text != "顺便回后一条" {
			t.Fatalf("bubble 1 = {ReplyMessageID:%q Text:%q}, want {10002 顺便回后一条}", sent[1].ReplyMessageID, sent[1].Text)
		}
	})

	t.Run("single-message mode still honors reply tag", func(t *testing.T) {
		cfg := DefaultBotConfig()
		cfg.Platform = PlatformOneBotV11
		cfg.Name = "嘉然"
		cfg.BotAccount = "10000"
		cfg.Enabled = true
		cfg.ReplyReferenceMode = ReplyDecorationAuto
		cfg.NaturalReplySplitEnabled = boolPointer(false)
		cfg.ReplySplitRules = []string{}

		channel := &recordingChannel{}
		provider := &chatGatewayScriptProvider{
			handler: func(_ context.Context, _ int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				return &llm.GenerateResponse{
					Model: "k3",
					Text:  `<reply id="10001"/>来啦来啦`,
				}, nil
			},
		}
		rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})

		m1 := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10002", MessageID: "10001", RawMessage: "出来", Time: 100, ToMe: true}
		rt.remember(m1)

		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "你是嘉然", Priority: llm.MessagePrioritySystem},
			{Role: llm.RoleUser, Content: "出来", Priority: llm.MessagePriorityCurrent},
		}
		reply, err := rt.generateReply(context.Background(), cfg, m1, RelationshipPolicy{}, messages, agent.NewToolRegistry())
		if err != nil {
			t.Fatalf("generateReply failed: %v", err)
		}
		if _, err := rt.sendDecorated(context.Background(), m1, reply, outboundDecoration{}); err != nil {
			t.Fatalf("sendDecorated failed: %v", err)
		}
		sent := channel.sentSnapshot()
		if len(sent) != 1 || sent[0].ReplyMessageID != "10001" || sent[0].Text != "来啦来啦" {
			t.Fatalf("unexpected single-message delivery: %+v", sent)
		}
	})
}

func TestChatGatewayCoreToolsAndCatalogInTwoTurns(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.Name = "嘉然"
	cfg.NaturalReplySplitEnabled = boolPointer(false)
	cfg.ReplySplitRules = []string{}

	relTool := &chatGatewayStubTool{name: "relationship", output: "当前好感度 66"}
	histTool := &chatGatewayStubTool{name: dianaChatHistoryToolName, output: "昨天大家聊了部署"}
	memTool := &chatGatewayStubTool{name: "memory", output: "理发师是 7 号"}
	rareTool := &chatGatewayStubTool{name: "demo_rare_action", output: "rare"}
	fullRegistry := agent.NewToolRegistry(relTool, histTool, memTool, rareTool)

	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, callIdx int, purpose string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			if purpose != PurposeReply {
				t.Fatalf("unexpected purpose %q", purpose)
			}
			// 主模型常驻 chat_history（没注册 search 族时的退回）+ send + 按需目录的两个入口，其余进目录。
			names := map[string]bool{}
			for _, td := range req.Tools {
				names[td.Name] = true
			}
			for _, want := range []string{agent.FinalizeToolName, dianaChatHistoryToolName, agent.ToolsExecuteToolName, agent.ToolsLoadToolName} {
				if !names[want] {
					t.Fatalf("expected direct tool %q in primary tools: %#v", want, names)
				}
			}
			for _, hidden := range []string{"relationship", "memory", "demo_rare_action"} {
				if names[hidden] {
					t.Fatalf("unexpected non-core tool %q exposed directly: %#v", hidden, names)
				}
			}
			if callIdx == 0 {
				return &llm.GenerateResponse{
					Model: "k3",
					ToolCalls: []llm.ToolCall{{
						ID:        "hist-1",
						Name:      dianaChatHistoryToolName,
						Arguments: map[string]any{"query": "部署"},
					}},
				}, nil
			}
			return &llm.GenerateResponse{
				Model: "k3",
				Text:  "刚翻了下，昨天聊了部署",
			}, nil
		},
	}

	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10002", MessageID: "m-hist", ToMe: true}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "你是嘉然", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "昨天聊啥了", Priority: llm.MessagePriorityCurrent},
	}
	reply, err := rt.generateReply(context.Background(), cfg, event, RelationshipPolicy{}, messages, fullRegistry)
	if err != nil {
		t.Fatalf("generateReply failed: %v", err)
	}
	if !strings.Contains(reply, "部署") {
		t.Fatalf("reply = %q, want 部署", reply)
	}
	if histTool.called != 1 {
		t.Fatalf("chat_history called = %d, want 1", histTool.called)
	}
	if len(provider.calls) != 2 {
		t.Fatalf("expected exactly 2 primary LLM turns, got %d", len(provider.calls))
	}
}

func TestChatGatewayCleanContextFormats(t *testing.T) {
	groupEvent := MessageEvent{
		Kind:       EventKindGroup,
		GroupID:    "20001",
		UserID:     "10002",
		SenderName: "小明",
		MessageID:  "9001",
		Time:       1764911760,
	}
	gotGroup := chatGatewayCurrentMessageText(groupEvent, "中午吃啥", semanticReferenceContext{}, promptAnnotation{})
	if strings.Contains(gotGroup, "【当前需要回复的消息】") || strings.Contains(gotGroup, "【当前发言者】") {
		t.Fatalf("chat gateway current message should not contain ticket boilerplate: %q", gotGroup)
	}
	if !strings.Contains(gotGroup, "#9001") || !strings.Contains(gotGroup, "小明（10002）: 中午吃啥") {
		t.Fatalf("unexpected clean group message format: %q", gotGroup)
	}

	privateEvent := MessageEvent{
		Kind:      EventKindPrivate,
		UserID:    "10002",
		MessageID: "9002",
		Time:      1764911760,
	}
	gotPrivate := chatGatewayCurrentMessageText(privateEvent, "在吗", semanticReferenceContext{}, promptAnnotation{})
	if !strings.Contains(gotPrivate, "#9002") || !strings.HasSuffix(gotPrivate, "] 在吗") {
		t.Fatalf("unexpected clean private message format: %q", gotPrivate)
	}

	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.OwnerID = "10001"
	ownerEvent := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10001"}
	hint := chatGatewayOwnerHint(cfg, ownerEvent, nil)
	if hint != "<owner>\nuser_id=10001\n</owner>" {
		t.Fatalf("chatGatewayOwnerHint = %q, want %q", hint, "<owner>\nuser_id=10001\n</owner>")
	}
	strangerEvent := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10009"}
	if got := chatGatewayOwnerHint(cfg, strangerEvent, nil); got != "" {
		t.Fatalf("expected empty owner hint when owner absent, got %q", got)
	}
}

func TestChatGatewayPrimarySendToolSupportsMidTurnAndFinalizeFields(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.Name = "嘉然"
	cfg.BotAccount = "10000"
	cfg.Enabled = true
	cfg.ReplyReferenceMode = ReplyDecorationAuto
	cfg.NaturalReplySplitEnabled = boolPointer(false)
	cfg.ReplySplitRules = []string{}

	channel := &recordingChannel{}
	histTool := &chatGatewayStubTool{name: dianaChatHistoryToolName, output: "昨天聊了部署"}
	fullRegistry := agent.NewToolRegistry(histTool)

	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, callIdx int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
			if callIdx == 0 {
				return &llm.GenerateResponse{
					Model: "k3",
					ToolCalls: []llm.ToolCall{
						{ID: "mid-1", Name: agent.FinalizeToolName, Arguments: map[string]any{"messages": []any{"等下我翻下记录"}}},
						{ID: "hist-1", Name: dianaChatHistoryToolName, Arguments: map[string]any{"query": "部署"}},
					},
				}, nil
			}
			return &llm.GenerateResponse{
				Model: "k3",
				ToolCalls: []llm.ToolCall{{
					ID:   "fin-1",
					Name: agent.FinalizeToolName,
					Arguments: map[string]any{
						"messages": []any{"查到了，昨天聊了部署"},
						"reaction": "赞",
						"reply_to": "10001",
					},
				}},
			}, nil
		},
	}

	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10002", MessageID: "10001", RawMessage: "昨天聊啥了", ToMe: true}
	rt.remember(event)

	ctx, reactionSlot := withFinalizeReaction(context.Background(), false)
	ctx, replyToSlot := withFinalizeReplyTo(ctx)
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "昨天聊啥了", Priority: llm.MessagePriorityCurrent},
	}
	reply, err := rt.generateReply(ctx, cfg, event, RelationshipPolicy{}, messages, fullRegistry)
	if err != nil {
		t.Fatalf("generateReply failed: %v", err)
	}
	if !strings.Contains(reply, "部署") {
		t.Fatalf("final reply = %q, want 部署", reply)
	}
	sentMid := channel.sentSnapshot()
	if len(sentMid) != 1 || sentMid[0].Text != "等下我翻下记录" {
		t.Fatalf("expected 1 mid-turn message delivered immediately, got %+v", sentMid)
	}
	if reaction, _ := reactionSlot.take(); reaction != "赞" {
		t.Fatalf("reaction = %q, want 赞", reaction)
	}
	if replyTo := replyToSlot.take(); replyTo != "10001" {
		t.Fatalf("replyTo = %q, want 10001", replyTo)
	}
}

func TestChatGatewayCompactSystemPromptAndPrivacyNotices(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.Name = "Diana"
	cfg.BotAccount = "10000"
	cfg.GroupTriggers = []string{"嘉然", "然然"}
	cfg.Enabled = true
	cfg.LLMIdentityMaskingEnabled = boolPointer(true)
	cfg.LLMSecretMaskingEnabled = boolPointer(true)
	cfg.ReplyReferenceMode = ReplyDecorationAuto

	rt := NewRuntime(cfg, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10002", MessageID: "10001", RawMessage: "hi", ToMe: true}

	head, _ := rt.chatGatewaySystemPromptParts(event, nil, cfg, RelationshipPolicy{})
	if strings.Contains(head, "chat_history for past messages") || strings.Contains(head, "history_media for past images") {
		t.Fatalf("chat gateway head should not duplicate tool catalog: %q", head)
	}
	for _, want := range []string{"send(...)", `<reply id="MSG_ID"/>`, `<silent reason="..."/>`, "tools_execute"} {
		if !strings.Contains(head, want) {
			t.Fatalf("chat gateway head missing %q: %q", want, head)
		}
	}

	var captured llm.GenerateRequest
	captureProvider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, _ int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			captured = req
			return &llm.GenerateResponse{Model: "k3", Text: "ok"}, nil
		},
	}
	ctx := rt.withIdentityPrivacyContext(context.Background(), event, nil)
	run := func(provider LLMProvider) (string, error) {
		resp, err := provider.Generate(ctx, llm.GenerateRequest{
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem},
				{Role: llm.RoleUser, Content: "hello", Priority: llm.MessagePriorityCurrent},
			},
		})
		if err != nil {
			return "", err
		}
		return resp.Text, nil
	}
	wrapped := rt.withLLMSecretPrivacyRun(ctx, rt.withLLMIdentityPrivacyRun(ctx, run))
	if _, err := wrapped(captureProvider); err != nil {
		t.Fatalf("wrapped privacy run failed: %v", err)
	}
	sysMsg := captured.Messages[0].Content
	if !strings.Contains(sysMsg, "Privacy proxy:") || !strings.Contains(sysMsg, "ID proxy:") {
		t.Fatalf("expected compact English privacy notices in chat gateway mode, got: %q", sysMsg)
	}
	if strings.Contains(sysMsg, "【敏感信息隐私代理】") || strings.Contains(sysMsg, "【会话标识隐私代理】") {
		t.Fatalf("chat gateway mode should not inject verbose Chinese privacy notices: %q", sysMsg)
	}
}

func TestChatGatewayRejectsTruncatedMarkupReply(t *testing.T) {
	for _, raw := range []string{`<reply id="m_`, `<diana-quote id="m_abc`, `<message`, `<send`, `<silent`} {
		if !isChatGatewayTruncatedMarkupOnly(raw) {
			t.Fatalf("isChatGatewayTruncatedMarkupOnly(%q) = false, want true", raw)
		}
		if got := chatGatewayNormalizeReply(raw); got != "" {
			t.Fatalf("chatGatewayNormalizeReply(%q) = %q, want empty", raw, got)
		}
	}
	for _, valid := range []string{`<reply id="m_123"/>你好`, `<silent/>`, `你好呀`} {
		if isChatGatewayTruncatedMarkupOnly(valid) {
			t.Fatalf("isChatGatewayTruncatedMarkupOnly(%q) = true, want false", valid)
		}
	}

	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.Name = "嘉然"
	cfg.BotAccount = "10000"
	cfg.Enabled = true
	cfg.ReplyReferenceMode = ReplyDecorationAuto

	provider := &chatGatewayScriptProvider{
		handler: func(_ context.Context, _ int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
			return &llm.GenerateResponse{Model: "k3", Text: `<reply id="m_`}, nil
		},
	}
	rt := NewRuntime(cfg, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10002", MessageID: "10001", RawMessage: "hi", ToMe: true}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "You are Diana.", Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "hi", Priority: llm.MessagePriorityCurrent},
	}
	reply, err := rt.generateReply(context.Background(), cfg, event, RelationshipPolicy{}, messages, agent.NewToolRegistry())
	if err == nil || reply != "" {
		t.Fatalf("expected truncated markup error and empty reply, got reply=%q err=%v", reply, err)
	}
	var silentErr *modelSilentFinishError
	if errors.As(err, &silentErr) {
		t.Fatalf("truncated markup error should not be misclassified as silent finish: %v", err)
	}
}

// 主聊天不设工具调用次数上限：上限一用满，收尾提示写「工具预算已耗尽」，模型就跟群友说
// 「这轮工具预算用完了」并半途停下。上游配置里带了步数也一样清零。
func TestPrepareChatGatewayRunHasNoToolBudget(t *testing.T) {
	runCfg, _ := prepareChatGatewayRun(nil, agent.Config{MaxSteps: 5}, agent.NewToolRegistry(), false)
	if runCfg.MaxSteps != 0 {
		t.Fatalf("chat gateway MaxSteps = %d, want 0 (unlimited)", runCfg.MaxSteps)
	}
}

// 主聊天 <rules> 带上当前平台的排版规则（QQ 纯文本、Telegram 富文本），群聊再写明 @ 和
// 引用标明对谁说话；这些都随机器人固定，留在稳定头部。
func TestChatGatewayRulesCarryMarkdownSupportAndMentionSemantics(t *testing.T) {
	group := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001"}
	private := MessageEvent{Kind: EventKindPrivate, UserID: "2001"}
	for _, tc := range []struct {
		platform, want, notWant string
	}{
		{PlatformOneBotV11, "(no <send> wrappers)", "Markdown"},
		{PlatformQQOfficial, "renders Markdown, so you may", "Markdown, or code blocks only when asked"},
		{PlatformTelegram, "renders Markdown, so you may", "Markdown, or code blocks only when asked"},
	} {
		cfg := DefaultBotConfig()
		cfg.Platform = tc.platform
		rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
		rules := head[strings.Index(head, "<rules>"):]
		if !strings.Contains(rules, tc.want) || strings.Contains(rules, tc.notWant) || strings.Contains(rules, "Markdown, or code blocks only when asked") {
			t.Fatalf("%s rules missing platform format: %q", tc.platform, rules)
		}
		if !strings.Contains(rules, `"@Name (USER_ID)"`) || !strings.Contains(rules, "bystander") {
			t.Fatalf("%s group rules missing @ semantics: %q", tc.platform, rules)
		}
		privateHead, _ := rt.chatGatewaySystemPromptParts(private, nil, cfg, RelationshipPolicy{})
		if strings.Contains(privateHead, "bystander") {
			t.Fatalf("private rules should not carry group @ semantics: %q", privateHead)
		}
	}
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformTelegram
	cfg.PromptInjectPlaintextRules = boolPointer(false)
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{}); strings.Contains(head, "renders Markdown") {
		t.Fatalf("关掉平台排版注入后不该再带：%q", head)
	}
}

// 生产 12-06：群友只感慨了句「astramax好强」，主聊天自己插话、搜了两次，回来写两大段
// 科普。闲聊口吻只写在稳定头部一次，不随轮次往尾部或当前消息里加东西。
func TestChatGatewayCasualChatRuleLivesInHeadOnly(t *testing.T) {
	cfg := DefaultBotConfig()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	called := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001"}
	chimeIn := called
	chimeIn.proactiveReply = true
	headCalled, tailCalled := rt.chatGatewaySystemPromptParts(called, nil, cfg, RelationshipPolicy{})
	headChimeIn, tailChimeIn := rt.chatGatewaySystemPromptParts(chimeIn, nil, cfg, RelationshipPolicy{})
	if headCalled != headChimeIn || tailCalled != tailChimeIn {
		t.Fatalf("插话与否不能改动 system 头尾：\n%q\n%q", tailCalled, tailChimeIn)
	}
	if !strings.Contains(headCalled, replyCasualChatRule) || strings.Contains(tailCalled, replyCasualChatRule) {
		t.Fatalf("闲聊口吻规则应只在头部：head=%q tail=%q", headCalled, tailCalled)
	}
}

// 触发原因照 chatluna-character 的 trigger_reason 写在当前消息后面，取值和它一致。
func TestChatGatewayCurrentMessageCarriesTriggerReason(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.BotAccount = "9000"
	cfg.GroupTriggers = []string{"Diana"}
	base := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001"}
	chatIn := base
	chatIn.proactiveReply, chatIn.chatInReply = true, true
	chatIn.activityTrigger = activityTriggerReason(0.56, 0.5)
	quoted := base
	quoted.Quoted = &QuotedMessage{MessageID: "m1", UserID: "9000"}
	for name, tc := range map[string]struct {
		event MessageEvent
		text  string
		want  string
	}{
		"插话":  {chatIn, "astramax好强", "Activity score trigger (0.560 >= 0.500)"},
		"引用":  {quoted, "真的吗", triggerReasonMention},
		"叫别名": {base, "Diana 在吗", triggerReasonNickname},
		"私聊":  {MessageEvent{Kind: EventKindPrivate, UserID: "2001"}, "在吗", triggerReasonNormal},
	} {
		reason := replyTriggerReason(tc.event, cfg, tc.text)
		if reason != tc.want {
			t.Fatalf("%s：触发原因 = %q，want %q", name, reason, tc.want)
		}
		got := chatGatewayCurrentMessageText(tc.event, tc.text, semanticReferenceContext{}, promptAnnotation{TriggerReason: reason})
		if !strings.HasSuffix(got, "# 触发原因\n"+tc.want) {
			t.Fatalf("%s：当前消息没带触发原因：%q", name, got)
		}
	}
}
