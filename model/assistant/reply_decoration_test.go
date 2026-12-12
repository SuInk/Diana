// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 归一化要吃掉大小写和空白，没写或写错都按 on 处理。
func TestNormalizeReplyDecorationMode(t *testing.T) {
	// 没写和写错都按 auto，和 DefaultBotConfig 的默认值一致：同一份没填的配置
	// 不该在两条路径上得到两种行为。
	cases := map[ReplyDecorationMode]ReplyDecorationMode{
		"":         ReplyDecorationAuto,
		"on":       ReplyDecorationOn,
		"off":      ReplyDecorationOff,
		" AUTO ":   ReplyDecorationAuto,
		"nonsense": ReplyDecorationAuto,
	}
	for input, want := range cases {
		if got := normalizeReplyDecorationMode(input); got != want {
			t.Fatalf("normalizeReplyDecorationMode(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestSendAutoModeLeavesReferenceAndMentionToModel 验证 auto 档运行时不再自动补装饰件。
func TestSendAutoModeLeavesReferenceAndMentionToModel(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{
		ReplyReferenceMode: ReplyDecorationAuto,
		MentionUserMode:    ReplyDecorationAuto,
	}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "1244393238"}

	if err := runtime.send(context.Background(), event, "你好"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 {
		t.Fatalf("sent = %#v", channel.sent)
	}
	if channel.sent[0].ReplyMessageID != "" || channel.sent[0].MentionUserID != "" {
		t.Fatalf("auto mode still decorated the reply: %#v", channel.sent[0])
	}
}

func TestSendAutoModeReferencesOriginalAfterConversationMovesOn(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{ReplyReferenceMode: ReplyDecorationAuto}, channel, NewPluginManager(), nil, nil, nil, nil)
	trigger := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "trigger", RawMessage: "帮我看一下"}
	runtime.remember(trigger)
	for index := 0; index < autoReplyReferenceBacklogMessages; index++ {
		runtime.remember(MessageEvent{
			Kind:       EventKindGroup,
			GroupID:    trigger.GroupID,
			UserID:     "other",
			MessageID:  fmt.Sprintf("newer-%d", index),
			RawMessage: "后续群消息",
		})
	}

	if err := runtime.send(context.Background(), trigger, "处理好了"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != trigger.MessageID {
		t.Fatalf("backlogged auto reply did not reference its trigger: %#v", channel.sent)
	}
}

func TestSendReferenceOffWinsEvenWhenConversationMovesOn(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{ReplyReferenceMode: ReplyDecorationOff}, channel, NewPluginManager(), nil, nil, nil, nil)
	trigger := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "trigger", RawMessage: "帮我看一下"}
	runtime.remember(trigger)
	for index := 0; index < autoReplyReferenceBacklogMessages; index++ {
		runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: trigger.GroupID, UserID: "other", MessageID: fmt.Sprintf("newer-%d", index), RawMessage: "后续群消息"})
	}

	if err := runtime.send(context.Background(), trigger, "处理好了"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != "" {
		t.Fatalf("reply reference off was ignored: %#v", channel.sent)
	}
}

// TestSendAutoModeKeepsModelWrittenReplyMarker 验证 auto 档下模型自己写的引用标记仍然生效。
func TestSendAutoModeKeepsModelWrittenReplyMarker(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{
		ReplyReferenceMode: ReplyDecorationAuto,
		MentionUserMode:    ReplyDecorationAuto,
	}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "1244393238"}

	if err := runtime.send(context.Background(), event, replyMarkerFor("1244393238")+" 你好"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 {
		t.Fatalf("sent = %#v", channel.sent)
	}
	if channel.sent[0].ReplyMessageID != "1244393238" {
		t.Fatalf("model written reply marker was dropped: %#v", channel.sent[0])
	}
	if strings.Contains(channel.sent[0].Text, replyMarkerPrefix) {
		t.Fatalf("reply marker leaked into the message text: %#v", channel.sent[0])
	}
}

func TestReplyToFinalizeFieldOnlyOfferedInGroupAutoMode(t *testing.T) {
	groupEvent := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "1244393238"}
	for _, mode := range []ReplyDecorationMode{ReplyDecorationOn, ReplyDecorationOff} {
		decided := BotConfig{ReplyReferenceMode: mode, MentionUserMode: mode}.WithDefaults()
		if offersReplyToFinalizeField(decided, groupEvent) {
			t.Fatalf("mode %s should not expose send.reply_to field", mode)
		}
	}
	autoCfg := BotConfig{}.WithDefaults()
	if !offersReplyToFinalizeField(autoCfg, groupEvent) {
		t.Fatal("default auto group config must expose send.reply_to field")
	}
	if offersReplyToFinalizeField(autoCfg, MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "1244393238"}) {
		t.Fatal("private chat should not expose send.reply_to field")
	}
}

func TestSendAutoModeAppliesFinalizeReplyToWithPrivacyAndQQOfficial(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{
		ReplyReferenceMode: ReplyDecorationAuto,
		MentionUserMode:    ReplyDecorationAuto,
	}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "1244393238"}
	scope := newIdentityPrivacyScopeWithSalt("test-salt")
	scope.known = &runtime.identityAliases
	alias := scope.registerMessageID(event.MessageID)

	ctx, holder := withFinalizeReplyTo(withIdentityPrivacyScope(context.Background(), scope))
	holder.set("message_id=" + alias)
	if err := runtime.send(ctx, event, "第一句\n\n<diana-message/>\n\n第二句"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) < 1 || channel.sent[0].ReplyMessageID != event.MessageID {
		t.Fatalf("expected send.reply_to alias to restore to %q, got %#v", event.MessageID, channel.sent)
	}

	channel.sent = nil
	qqEvent := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindGroup, GroupID: "g-qq", UserID: "member-1", MessageID: qqOfficialProbeID}
	qqCtx, qqHolder := withFinalizeReplyTo(context.Background())
	qqHolder.set(qqOfficialProbeID)
	if err := runtime.send(qqCtx, qqEvent, "收到"); err != nil {
		t.Fatalf("qq send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != qqOfficialProbeID {
		t.Fatalf("qq official send.reply_to dropped: %#v", channel.sent)
	}
}

func TestTurnCarryOverNoteAnchorsPendingEarlierMessage(t *testing.T) {
	cfg := BotConfig{ReplyReferenceMode: ReplyDecorationAuto}
	current := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u1", MessageID: "222", Time: 10000,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "以及pr合并"}}}}
	earlier := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "u1", MessageID: "111", Time: 9995,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "commit提交也不用每次都推"}}}}

	prompt := turnCarryOverNote(cfg, current, []MessageEvent{earlier, current})
	if !strings.Contains(prompt, "你还没有回复") || !strings.Contains(prompt, "commit提交也不用每次都推") {
		t.Fatalf("连发未回时应点出上一条:%s", prompt)
	}
	if strings.Contains(prompt, replyMarkerFor("111")+"") {
		t.Fatalf("不该建议写 <diana-quote> 标记:%s", prompt)
	}

	botReply := MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "bot", MessageID: "150", Time: 9997, Outbound: true,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "收到"}}}}
	prompt = turnCarryOverNote(cfg, current, []MessageEvent{earlier, botReply, current})
	if strings.Contains(prompt, "你还没有回复") {
		t.Fatalf("已回复过的不该再提示承接:%s", prompt)
	}

	stale := earlier
	stale.Time = current.Time - int64(pendingEarlierMessageWindow/time.Second) - 1
	prompt = turnCarryOverNote(cfg, current, []MessageEvent{stale, current})
	if strings.Contains(prompt, "你还没有回复") {
		t.Fatalf("超出连发窗口不该提示:%s", prompt)
	}

	other := earlier
	other.UserID = "u2"
	prompt = turnCarryOverNote(cfg, current, []MessageEvent{other, current})
	if strings.Contains(prompt, "你还没有回复") {
		t.Fatalf("他人消息不该触发承接提示:%s", prompt)
	}
}

// 订阅推送和聊天回复对 @ 的诉求相反：聊天里每句都 @ 很烦人，所以有 auto/off；
// 但提醒和订阅是过了很久之后主动找某个人，正文是模板或后台任务生成的，没有模型
// 帮它写 @，被那个开关连坐的结果就是订阅者在群里永远收不到点名。
func TestSubscriberNoticeMentionsIgnoringChatMentionMode(t *testing.T) {
	withFastSendTiming(t)
	for _, mode := range []ReplyDecorationMode{ReplyDecorationAuto, ReplyDecorationOff, ReplyDecorationOn} {
		channel := &scriptedChannel{}
		runtime := NewRuntime(BotConfig{
			ReplyReferenceMode: mode,
			MentionUserMode:    mode,
		}, channel, NewPluginManager(), nil, nil, nil, nil)
		event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001"}

		if err := runtime.sendSubscriberNotice(context.Background(), event, "提醒你：该喝水了"); err != nil {
			t.Fatalf("mode %q: %v", mode, err)
		}
		if len(channel.sent) != 1 {
			t.Fatalf("mode %q sent = %#v", mode, channel.sent)
		}
		if channel.sent[0].MentionUserID != "10001" {
			t.Fatalf("mode %q did not mention the subscriber: %#v", mode, channel.sent[0])
		}
		// 触发它的那条消息可能是几天前的，引用没有意义。
		if channel.sent[0].ReplyMessageID != "" {
			t.Fatalf("mode %q attached a reply reference: %#v", mode, channel.sent[0])
		}
	}
}

// 私聊本来就只有他一个人，@ 没有意义，也不该冒出一个 at 段。
func TestSubscriberNoticeDoesNotMentionInPrivateChat(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{MentionUserMode: ReplyDecorationOn}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001"}

	if err := runtime.sendSubscriberNotice(context.Background(), event, "提醒你：该喝水了"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].MentionUserID != "" {
		t.Fatalf("private notice = %#v", channel.sent)
	}
}

// 仓库订阅走的是另一条投递函数（通知卡片不按人设分条），@ 也要跟上。
func TestRepositoryNotificationMentionsSubscriber(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{MentionUserMode: ReplyDecorationOff}, channel, NewPluginManager(), nil, nil, nil, nil)

	group := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001"}
	if err := runtime.sendNotification(context.Background(), group, "仓库有新动态"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].MentionUserID != "10001" {
		t.Fatalf("repository notice = %#v", channel.sent)
	}

	// 纯群目标（没记订阅人）没有可 @ 的对象，就老实不 @。
	channel.sent = nil
	anonymous := MessageEvent{Kind: EventKindGroup, GroupID: "123456"}
	if err := runtime.sendNotification(context.Background(), anonymous, "仓库有新动态"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].MentionUserID != "" {
		t.Fatalf("anonymous group notice = %#v", channel.sent)
	}
}

// 普通聊天回复不受这次改动影响：off 就是一条都不 @。
func TestChatReplyStillFollowsMentionMode(t *testing.T) {
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{MentionUserMode: ReplyDecorationOff}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "42"}

	if err := runtime.send(context.Background(), event, "你好"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].MentionUserID != "" {
		t.Fatalf("chat reply = %#v", channel.sent)
	}
}

// 两段关于 @ 的提示词不能各说各的。
func TestMentionPromptAgreesWithDecorationMode(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		Kind: EventKindGroup, SelfID: "42", GroupID: "123456", UserID: "10001",
		MessageID: "m1", ToMe: true,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}},
	}
	// 规则在稳定头部（replyMentionRules），尾部只带本轮的候选名单。
	if !strings.Contains(runtime.replyMentionPrompt(BotConfig{}, event, nil), "【可提及成员候选】") {
		t.Fatal("tail lost the mention candidates")
	}

	cases := []struct {
		mode   ReplyDecorationMode
		want   string
		reject string
	}{
		{mode: ReplyDecorationOn, want: "不需要你自己写 @", reject: "发送层不会自动 @ 任何人"},
		{mode: ReplyDecorationAuto, want: "send.reply_to", reject: "不需要你自己写 @"},
		{mode: ReplyDecorationOff, want: "需要点名时自己写", reject: "不需要你自己写 @"},
	}
	for _, tc := range cases {
		cfg := BotConfig{BotAccount: "42", MentionUserMode: tc.mode, ReplyReferenceMode: tc.mode}.WithDefaults()
		prompt := replyMentionRules(cfg)
		if prompt == "" {
			t.Fatalf("mode %s: 提及规则不该为空", tc.mode)
		}
		if !strings.Contains(prompt, tc.want) {
			t.Fatalf("mode %s 缺少 %q：%s", tc.mode, tc.want, prompt)
		}
		if strings.Contains(prompt, tc.reject) {
			t.Fatalf("mode %s 不该出现 %q：%s", tc.mode, tc.reject, prompt)
		}
	}
}

// 「发送层会取消自动引用和 @」这句只有真的加了才成立。
func TestMentionPromptDropsSendLayerClausesWhenNothingIsAdded(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		Kind: EventKindGroup, SelfID: "42", GroupID: "123456", UserID: "10001",
		MessageID: "m1", ToMe: true,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}},
	}
	if !strings.Contains(runtime.replyMentionPrompt(BotConfig{}, event, nil), "【可提及成员候选】") {
		t.Fatal("tail lost the mention candidates")
	}
	quiet := BotConfig{BotAccount: "42", MentionUserMode: ReplyDecorationAuto, ReplyReferenceMode: ReplyDecorationAuto}.WithDefaults()
	prompt := replyMentionRules(quiet)
	for _, unwanted := range []string{"会取消对触发者的自动引用", "自动避免把触发者误当成回应对象"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("auto 档不该承诺发送层的动作 %q：%s", unwanted, prompt)
		}
	}
	mixed := BotConfig{BotAccount: "42", MentionUserMode: ReplyDecorationAuto, ReplyReferenceMode: ReplyDecorationOn}.WithDefaults()
	if !strings.Contains(replyMentionRules(mixed), "会取消对触发者的自动引用") {
		t.Fatal("引用仍为 on 时应当保留取消说明")
	}
}

func TestQQOfficialReplyDropsLeadingSenderMention(t *testing.T) {
	event := MessageEvent{
		Platform: PlatformQQOfficial, Kind: EventKindGroup,
		GroupID: "g-qq", UserID: "member-1", MessageID: qqOfficialProbeID,
	}
	withFastSendTiming(t)
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{Platform: PlatformQQOfficial, ReplyReferenceMode: ReplyDecorationAuto, MentionUserMode: ReplyDecorationAuto},
		channel, NewPluginManager(), nil, nil, nil, nil)
	if err := runtime.send(context.Background(), event, mentionMarkerFor("member-1")+" 有这个可能"); err != nil {
		t.Fatal(err)
	}
	if len(channel.sent) != 1 || channel.sent[0].Text != "有这个可能" {
		t.Fatalf("开头对发送者的 @ 没去掉：%#v", channel.sent)
	}
}

func TestQQOfficialDropLeadingSenderMentionKeepsOthers(t *testing.T) {
	sender := mentionMarkerFor("member-1")
	other := mentionMarkerFor("member-2")
	quote := replyMarkerFor(qqOfficialProbeID)
	for _, tc := range []struct{ in, want string }{
		{sender + " 有这个可能", "有这个可能"},
		{quote + sender + "有这个可能", quote + "有这个可能"},
		{other + " 你看看", other + " 你看看"},
		{"刚才 " + sender + " 说的对", "刚才 " + sender + " 说的对"},
		{sender, sender},
	} {
		if got := qqOfficialDropLeadingSenderMention(tc.in, "member-1"); got != tc.want {
			t.Fatalf("%q -> %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOptionalChatInExcludesDirectedTurns(t *testing.T) {
	cfg := BotConfig{BotAccount: "42", GroupTriggers: []string{"小茶"}}
	base := MessageEvent{Kind: EventKindGroup, chatInReply: true, proactiveReply: true, RawMessage: "我试过了"}
	if !optionalChatIn(base, cfg, []proactiveReplyCandidate{{Event: MessageEvent{RawMessage: "刚试的"}}}) {
		t.Fatal("普通补发不改变旁听状态")
	}
	for _, change := range []func(*MessageEvent){
		func(e *MessageEvent) { e.Kind = EventKindPrivate },
		func(e *MessageEvent) { e.chatInReply = false },
		func(e *MessageEvent) { e.routingDirected = true },
		func(e *MessageEvent) { e.ToMe = true },
		func(e *MessageEvent) { e.Quoted = &QuotedMessage{UserID: "42"} },
		func(e *MessageEvent) { e.RawMessage = "小茶，你呢" },
		func(e *MessageEvent) { e.carryOver = []MessageEvent{{ToMe: true}} },
		func(e *MessageEvent) { e.burstTargets = []proactiveReplyCandidate{{Text: "你怎么看"}} },
	} {
		event := base
		change(&event)
		if optionalChatIn(event, cfg, nil) {
			t.Fatalf("不应按旁听处理 %+v", event)
		}
	}
	follow := directedGroupMessage("ask", "23", "能看看吗")
	if optionalChatIn(base, cfg, []proactiveReplyCandidate{{Event: follow}}) {
		t.Fatal("补发时点名了机器人")
	}
}
