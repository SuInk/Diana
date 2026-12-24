// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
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
		"🔥":   "128293",
		"🤯":   "424",
		"😱":   "128560",
		"🫡":   "282",
		"🙏":   "297",
		"✨":   "10024",
		"😡":   "326",
		"265": "265",
		"424": "424",
		"问号":  "10068",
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
	// 表里没有的单个 emoji 按自己的码点贴，👀 不能变成 QQ 269（暗中观察）。
	for raw, want := range map[string]string{
		"㊗️": "12951", "㊗": "12951", "㊙️": "12953", "👀": "128064", "💀": "128128", "🧧": "129511",
		"👍🏻": "76", "👋🏽": "128075",
	} {
		if got, ok := normalizeOneBotReactionEmojiID(raw); !ok || got != want {
			t.Fatalf("normalizeOneBotReactionEmojiID(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}
	// 几个码点拼成的、不是 emoji 的都不能贴。
	for _, raw := range []string{"not-an-emoji", "🇨🇳", "👨‍👩‍👧", "🎉🎉", "1️⃣", "好", "🏻", ""} {
		if got, ok := normalizeOneBotReactionEmojiID(raw); ok {
			t.Fatalf("normalizeOneBotReactionEmojiID(%q) = %q, want rejected", raw, got)
		}
	}

	qqFields := reactionFinalizeFields(PlatformOneBotV11)
	if len(qqFields) == 0 || !strings.Contains(qqFields[0].Description, "QQ 表情回应") {
		t.Fatalf("expected OneBot reaction finalize field description, got %#v", qqFields)
	}
	reactTool := newDianaReactionTool(nil, MessageEvent{Platform: PlatformOneBotV11})
	reactDesc := reactTool.Description()
	for _, want := range []string{"10068问号", "265辣眼睛", "424续标识", "123NO"} {
		if !strings.Contains(reactDesc, want) {
			t.Fatalf("expected OneBot react tool to include %q, got %q", want, reactDesc)
		}
	}
	props := reactTool.InputSchema()["properties"].(map[string]any)
	emojiDesc := props["emoji"].(map[string]any)["description"].(string)
	for _, desc := range []string{reactDesc, emojiDesc} {
		if strings.Contains(desc, "264") || strings.Contains(desc, "捂脸") {
			t.Errorf("QQ 表情推荐里仍有捂脸：%s", desc)
		}
	}
	tgFields := reactionFinalizeFields(PlatformTelegram)
	if !strings.Contains(tgFields[0].Description, "Telegram 支持的 reaction emoji") {
		t.Fatalf("expected Telegram finalize field to mention Telegram reaction emoji, got %q", tgFields[0].Description)
	}
}

func TestOneBotReactionSkipsFacepalm(t *testing.T) {
	for _, raw := range []string{"264", " 0264 ", "捂脸", "🤦", "🤦‍♂️", "🤦‍♀️", "😂", "🤣", "😆"} {
		if id, ok := normalizeOneBotReactionEmojiID(raw); ok || id != "" {
			t.Errorf("捂脸别名 %q 不应发出或改贴其他表情，得到 %q", raw, id)
		}
	}

	channel := &recordingChannel{}
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "1001", UserID: "42", MessageID: "12"}
	ctx := context.Background()
	if _, err := newDianaReactionTool(rt, event).Run(ctx, map[string]any{"emoji": "264"}); err != nil {
		t.Fatal(err)
	}
	rt.sendFinalizeReaction(ctx, event, "😂", "")
	rt.sendFinalizeReaction(ctx, event, "辣眼睛", "")
	calls := recordedCallsByAction(channel.callsSnapshot(), "set_msg_emoji_like")
	if len(calls) != 1 || calls[0].params["emoji_id"] != "265" {
		t.Fatalf("应只贴辣眼睛，实际调用：%#v", calls)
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

func TestSendFinalizeReactionRejectsForeignTargetAndDedupes(t *testing.T) {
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

	// 会话里贴表情不限次数：以前 10 分钟限 6 次，让机器人给一串消息点 🍌 时第 7 条起全被跳过。
	emojis := []string{"❤️", "🔥", "🤣", "👏", "🎉", "🤯", "👀"}
	for _, emoji := range emojis {
		rt.sendFinalizeReaction(context.Background(), event, emoji, "100")
	}
	if got := len(recordedCallsByAction(channel.callsSnapshot(), "setMessageReaction")); got != 1+len(emojis) {
		t.Fatalf("expected every distinct reaction to be sent, got %d", got)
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
				{ID: "mid-search", Name: agent.SearchFamilyName, Arguments: map[string]any{"action": "chat", "operation": "recent", "limit": 1}},
			},
		}, nil
	}
	if len(p.channel.sentSnapshot()) == 1 && len(recordedCallsByAction(p.channel.callsSnapshot(), "setMessageReaction")) == 1 {
		p.sawSentBeforeT2 = true
	}
	return &llm.GenerateResponse{
		Text: "跑完了，一切正常",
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
