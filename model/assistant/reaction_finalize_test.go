// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type reactionFinalizeLLMProvider struct {
	capturingLLMProvider
	reaction       string
	reactionTarget string
	emptyText      bool
	sawReaction    bool
	sawTarget      bool
}

func (p *reactionFinalizeLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	resp, err := p.capturingLLMProvider.Generate(ctx, req)
	if err != nil {
		return resp, err
	}
	for _, tool := range req.Tools {
		if tool.Name != "send" {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		_, p.sawReaction = properties[reactionFinalizeFieldName]
		_, p.sawTarget = properties[reactionTargetFinalizeFieldName]
		args := map[string]any{"text": p.reply}
		if p.emptyText {
			args["text"] = ""
		}
		if p.reaction != "" {
			args[reactionFinalizeFieldName] = p.reaction
		}
		if p.reactionTarget != "" {
			args[reactionTargetFinalizeFieldName] = p.reactionTarget
		}
		resp.ToolCalls = []llm.ToolCall{{ID: "finalize", Name: tool.Name, Arguments: args}}
		resp.Text = ""
	}
	return resp, nil
}

func TestNormalizeReactionEmojis(t *testing.T) {
	tgCases := map[string]string{
		"👍":    "👍",
		"😂":    "🤣",
		"🤦":    "🤯",
		"✨":    "🤩",
		"❤️":   "❤",
		"❤":    "❤",
		"❤️‍🔥": "❤‍🔥",
		"✍️":   "✍",
		"☃️":   "☃",
		"🤷‍♂️": "🤷‍♂",
		"🤷‍♀️": "🤷‍♀",
		"🔥":    "🔥",
	}
	for raw, want := range tgCases {
		got, ok := normalizeTelegramReactionEmoji(raw)
		if !ok || got != want {
			t.Fatalf("normalizeTelegramReactionEmoji(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	if _, ok := normalizeTelegramReactionEmoji("not-an-emoji"); ok {
		t.Fatal("expected invalid Telegram emoji to be rejected")
	}

	obCases := map[string]string{
		"👍":   "76",
		"👎":   "123",
		"😂":   "264",
		"🤣":   "264",
		"🔥":   "128293",
		"🤯":   "424",
		"😱":   "128560",
		"🫡":   "282",
		"🙏":   "297",
		"✨":   "10024",
		"😡":   "326",
		"264": "264",
		"424": "424",
		"问号":  "10068",
		"捂脸":  "264",
		"紧张":  "128560",
		"辣眼睛": "265",
		"续标识": "424",
		"赞":   "76",
		"NO":  "123",
		"大哭":  "128557",
		"拥抱":  "49",
		"爱心":  "66",
	}
	for raw, want := range obCases {
		got, ok := normalizeOneBotReactionEmojiID(raw)
		if !ok || got != want {
			t.Fatalf("normalizeOneBotReactionEmojiID(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	if _, ok := normalizeOneBotReactionEmojiID("👀"); ok {
		t.Fatal("expected 👀 not to map to QQ 269")
	}
	if _, ok := normalizeOneBotReactionEmojiID("not-an-emoji"); ok {
		t.Fatal("expected invalid OneBot emoji to be rejected")
	}

	qqFields := reactionFinalizeFields(PlatformOneBotV11)
	if len(qqFields) == 0 || !strings.Contains(qqFields[0].Description, "QQ 表情回应") {
		t.Fatalf("expected OneBot reaction finalize field description, got %#v", qqFields)
	}
	reactDesc := newDianaReactionTool(nil, MessageEvent{Platform: PlatformOneBotV11}).Description()
	for _, want := range []string{"10068问号", "265辣眼睛", "424续标识", "123NO"} {
		if !strings.Contains(reactDesc, want) {
			t.Fatalf("expected OneBot react tool to include %q, got %q", want, reactDesc)
		}
	}
	tgFields := reactionFinalizeFields(PlatformTelegram)
	if !strings.Contains(tgFields[0].Description, "Telegram 支持的 reaction emoji") {
		t.Fatalf("expected Telegram finalize field to mention Telegram reaction emoji, got %q", tgFields[0].Description)
	}
}

func TestReplyFinalizeTelegramReactionOnlySilentDelivery(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &reactionFinalizeLLMProvider{
		reaction:  "😂",
		emptyText: true,
	}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		ProfileID:  "tg-bot",
		Platform:   PlatformTelegram,
		Kind:       EventKindGroup,
		GroupID:    "-100123456",
		UserID:     "42",
		MessageID:  "9001",
		RawMessage: "笑死我了这什么操作",
	}
	_, err := rt.replyTo(context.Background(), event, event.RawMessage)
	var silent *modelSilentFinishError
	if !errors.As(err, &silent) {
		t.Fatalf("expected silent finish error for reaction-only reply, got %v", err)
	}
	if !provider.sawReaction || !provider.sawTarget {
		t.Fatalf("expected send tool to offer reaction fields, got reaction=%v target=%v", provider.sawReaction, provider.sawTarget)
	}
	if len(channel.sentSnapshot()) != 0 {
		t.Fatalf("expected no text message for reaction-only delivery, got %#v", channel.sentSnapshot())
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")
	if len(calls) != 1 {
		t.Fatalf("expected 1 setMessageReaction call, got %d (%#v)", len(calls), calls)
	}
	if calls[0].params["chat_id"] != "-100123456" || calls[0].params["message_id"] != int64(9001) {
		t.Fatalf("unexpected setMessageReaction target: %#v", calls[0].params)
	}
	reactions, _ := calls[0].params["reaction"].([]map[string]any)
	if len(reactions) != 1 || reactions[0]["emoji"] != "🤣" {
		t.Fatalf("expected alias 😂 normalized to 🤣, got %#v", calls[0].params["reaction"])
	}
}

func TestReplyFinalizeOneBotReactionWithTextAndTarget(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &reactionFinalizeLLMProvider{
		capturingLLMProvider: capturingLLMProvider{reply: "这个确实太强了"},
		reaction:             "🔥",
		reactionTarget:       "8800",
	}
	cfg := BotConfig{ID: "qq-bot", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		ProfileID:  "qq-bot",
		Platform:   PlatformOneBotV11,
		Kind:       EventKindGroup,
		GroupID:    "555666",
		UserID:     "10001",
		MessageID:  "8801",
		RawMessage: "快看我发的项目",
		Quoted:     &QuotedMessage{MessageID: "8800", SenderName: "Alice", RawMessage: "开源了"},
	}
	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatalf("replyTo failed: %v", err)
	}
	if len(channel.sentSnapshot()) != 1 || channel.sentSnapshot()[0].Text != "这个确实太强了" {
		t.Fatalf("expected text reply sent, got %#v", channel.sentSnapshot())
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "set_msg_emoji_like")
	if len(calls) != 1 {
		t.Fatalf("expected 1 set_msg_emoji_like call, got %d (%#v)", len(calls), calls)
	}
	if calls[0].params["emoji_id"] != "128293" || calls[0].params["set"] != true {
		t.Fatalf("unexpected set_msg_emoji_like params: %#v", calls[0].params)
	}
}

func TestSendFinalizeReactionRejectsForeignTargetAndRateLimits(t *testing.T) {
	channel := &recordingChannel{}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		ProfileID: "tg-bot",
		Platform:  PlatformTelegram,
		Kind:      EventKindGroup,
		GroupID:   "-100999",
		UserID:    "7",
		MessageID: "100",
	}
	// 不在本会话的消息 ID 不能贴表情。
	rt.sendFinalizeReaction(context.Background(), event, "🔥", "99999")
	if len(recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")) != 0 {
		t.Fatal("expected foreign message_id to be rejected")
	}

	// 同一条消息同一表情去重。
	rt.sendFinalizeReaction(context.Background(), event, "👍", "100")
	rt.sendFinalizeReaction(context.Background(), event, "👍", "100")
	if got := len(recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")); got != 1 {
		t.Fatalf("expected dedupe to allow only 1 call, got %d", got)
	}

	// 同一会话 10 分钟内最多 reactionSessionLimit(6) 次。
	emojis := []string{"❤️", "🔥", "🤣", "👏", "🎉", "🤯", "👀"}
	for _, emoji := range emojis {
		rt.sendFinalizeReaction(context.Background(), event, emoji, "100")
	}
	if got := len(recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")); got != reactionSessionLimit {
		t.Fatalf("expected session rate limit %d, got %d", reactionSessionLimit, got)
	}
}

type midTurnReactLLMProvider struct {
	step            int
	sawReactTool    bool
	sawStickerTool  bool
	reactedBeforeT2 bool
	channel         *recordingChannel
}

func (p *midTurnReactLLMProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.step++
	for _, tool := range req.Tools {
		if tool.Name == dianaReactionToolName {
			p.sawReactTool = true
		}
		if tool.Name == dianaStickerToolName {
			p.sawStickerTool = true
		}
	}
	if p.step == 1 {
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{{
				ID:        "mid-react-1",
				Name:      dianaReactionToolName,
				Arguments: map[string]any{"emoji": "👀"},
			}},
		}, nil
	}
	// 第二步进入前，第一步中途调用的 react 必须已经真正发到平台。
	if len(recordedCallsByAction(p.channel.callsSnapshot(), "setMessageReaction")) == 1 {
		p.reactedBeforeT2 = true
	}
	return &llm.GenerateResponse{
		ToolCalls: []llm.ToolCall{{
			ID:   "final-send",
			Name: "send",
			// 即使收尾又填了同一个表情，也要靠共享去重账本拦住，不会发两次。
			Arguments: map[string]any{"text": "刚拉下来帮你看完了", "reaction": "👀"},
		}},
	}, nil
}

func TestMidTurnReactionToolDeliversBeforeFinalize(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &midTurnReactLLMProvider{channel: channel}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		ProfileID:  "tg-bot",
		Platform:   PlatformTelegram,
		Kind:       EventKindGroup,
		GroupID:    "-100555",
		UserID:     "member-42",
		MessageID:  "7001",
		RawMessage: "帮我看看这个仓库",
	}
	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatalf("replyTo failed: %v", err)
	}
	if !provider.sawReactTool || !provider.sawStickerTool {
		t.Fatalf("expected react and sticker as resident core tools for group member, got react=%v sticker=%v", provider.sawReactTool, provider.sawStickerTool)
	}
	if !provider.reactedBeforeT2 {
		t.Fatal("expected mid-turn react tool to deliver setMessageReaction before turn 2")
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")
	if len(calls) != 1 {
		t.Fatalf("expected deduped 1 setMessageReaction call across mid-turn + finalize, got %d", len(calls))
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].Text != "刚拉下来帮你看完了" {
		t.Fatalf("expected final text reply after mid-turn react, got %#v", sent)
	}
}

type concurrentSendLLMProvider struct {
	step            int
	channel         *recordingChannel
	sawSentBeforeT2 bool
}

func (p *concurrentSendLLMProvider) Generate(_ context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.step++
	if p.step == 1 {
		return &llm.GenerateResponse{
			ToolCalls: []llm.ToolCall{
				{ID: "mid-send", Name: "send", Arguments: map[string]any{"text": "等我拉下来跑一下", "reaction": "👀"}},
				{ID: "mid-react-2", Name: dianaReactionToolName, Arguments: map[string]any{"emoji": "🔥"}},
			},
		}, nil
	}
	if len(p.channel.sentSnapshot()) == 1 && len(recordedCallsByAction(p.channel.callsSnapshot(), "setMessageReaction")) == 2 {
		p.sawSentBeforeT2 = true
	}
	return &llm.GenerateResponse{
		ToolCalls: []llm.ToolCall{{
			ID:        "final-send",
			Name:      "send",
			Arguments: map[string]any{"text": "跑完了，一切正常"},
		}},
	}, nil
}

func TestConcurrentSendMidTurnDeliversTextAndReactionBeforeFinalize(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	provider := &concurrentSendLLMProvider{channel: channel}
	cfg := BotConfig{ID: "tg-bot", Platform: PlatformTelegram, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		ProfileID:  "tg-bot",
		Platform:   PlatformTelegram,
		Kind:       EventKindGroup,
		GroupID:    "-100556",
		UserID:     "member-42",
		MessageID:  "7002",
		RawMessage: "帮我跑下测试",
	}
	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatalf("replyTo failed: %v", err)
	}
	if !provider.sawSentBeforeT2 {
		t.Fatalf("expected mid-turn concurrent send text+reaction before turn 2; sent=%#v calls=%#v", channel.sentSnapshot(), channel.callsSnapshot())
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 || sent[0].Text != "等我拉下来跑一下" || sent[1].Text != "跑完了，一切正常" {
		t.Fatalf("unexpected sent messages: %#v", sent)
	}
}
