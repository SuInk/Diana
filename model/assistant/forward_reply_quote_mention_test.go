// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// 长回复里带了 @ 或引用就不收进合并转发卡片：卡片挂不了引用，节点里的 @ 也不会通知到人。
// 2026-12-08 生产上一条 @ 了 32 个人的回复超过长度阈值进了卡片，谁都没被提醒到。
func TestLongReplyWithMentionOrQuoteSkipsForwardCard(t *testing.T) {
	filler := strings.Repeat("长回复内容", 5)
	cases := []struct {
		name  string
		reply string
	}{
		{"at tag", filler + " <at name='小明'>10002</at> <at>10003</at>"},
		{"internal mention", filler + " " + mentionMarkerFor("10002")},
		{"leading quote", replyMarkerFor("555") + filler},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withFastSendTiming(t)
			channel := &scriptedChannel{}
			runtime := NewRuntime(BotConfig{BotAccount: "999", DirectReplyChunkSize: 10, ForwardReplyThreshold: 12, SendChunkIntervalMS: 1}, channel, NewPluginManager(), nil, nil, nil, nil)
			event := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001"}
			if err := runtime.send(context.Background(), event, tc.reply); err != nil {
				t.Fatalf("send() error = %v", err)
			}
			if len(channel.apiCalls) != 0 {
				t.Fatalf("reply with a mention or quote went into a forward card: %#v", channel.apiCalls)
			}
			if len(channel.sent) == 0 {
				t.Fatal("expected ordinary chunked sends")
			}
		})
	}
}

// 发送层自己要挂的引用和 @ 同样不能被卡片吞掉；没有任何装饰时长回复照旧进卡片。
func TestReplyWantsQuoteOrMentionFollowsDecoration(t *testing.T) {
	rt := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "1", UserID: "2"}
	plain := strings.Repeat("字", 300)

	on := BotConfig{ReplyReferenceMode: ReplyDecorationOn, MentionUserMode: ReplyDecorationOn}
	if !rt.replyWantsQuoteOrMention(context.Background(), group, on, plain, outboundDecoration{ReplyToCurrent: true}) {
		t.Fatal("on-mode reference to the current message must keep the reply out of the card")
	}
	if !rt.replyWantsQuoteOrMention(context.Background(), group, on, plain, outboundDecoration{MentionUserID: "2"}) {
		t.Fatal("on-mode @ of the sender must keep the reply out of the card")
	}
	if !rt.replyWantsQuoteOrMention(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "2"}, BotConfig{}, plain, outboundDecoration{ReplyMessageID: "9"}) {
		t.Fatal("an explicit reply anchor must keep the reply out of the card")
	}

	auto := BotConfig{ReplyReferenceMode: ReplyDecorationAuto, MentionUserMode: ReplyDecorationAuto}
	if rt.replyWantsQuoteOrMention(context.Background(), group, auto, plain, outboundDecoration{ReplyToCurrent: true, MentionUserID: "2"}) {
		t.Fatal("auto mode adds nothing by itself, so a plain long reply may still use the card")
	}
	ctx, holder := withFinalizeReplyTo(context.Background())
	holder.set("m1")
	if !rt.replyWantsQuoteOrMention(ctx, group, auto, plain, outboundDecoration{}) {
		t.Fatal("a quote the model picked at finalize must keep the reply out of the card")
	}
	if holder.take() != "m1" {
		t.Fatal("checking must not consume the pending quote")
	}

	// 原文转发里碰巧出现的标记只是字面文字。
	if rt.replyWantsQuoteOrMention(context.Background(), group, BotConfig{}, plain+"<at>10002</at>", outboundDecoration{LiteralText: true}) {
		t.Fatal("literal text must not count as a mention")
	}
	// 代码里的 <at> 也是字面文字。
	if replyCarriesQuoteOrMention(plain + "`<at>10002</at>`") {
		t.Fatal("an <at> tag inside inline code is not a mention")
	}
}

// 极简主聊天要教模型怎么自己 @ 人，否则它会去 capabilities 里反复找写法。
func TestChatGatewayGroupHeadTeachesHowToMention(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", Platform: PlatformOneBotV11}
	head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
	if !strings.Contains(head, "To @ someone yourself, write <at>USER_ID</at>") {
		t.Fatalf("group head does not say how to @ someone: %q", head)
	}
	private := MessageEvent{Kind: EventKindPrivate, UserID: "2001", Platform: PlatformOneBotV11}
	head, _ = rt.chatGatewaySystemPromptParts(private, nil, cfg, RelationshipPolicy{})
	if strings.Contains(head, "To @ someone yourself") {
		t.Fatalf("private head should not teach group mentions: %q", head)
	}
}

// 交给模型的聊天记录里，内部的 @ 和引用标记换成 chatluna 的 <at>、<quote>；代码里的不动。
func TestHistoryChatlunaTags(t *testing.T) {
	in := `[12-08 20:22:16 #m1] Diana（9）: <diana-quote id="m_01q3d"/>好呀 <diana-at id="10002"/> 你看 @小红（10003） ` + "`<diana-at id=\"1\"/>`"
	want := "[12-08 20:22:16 #m1] Diana（9）: <quote id='m_01q3d'/>好呀 <at>10002</at> 你看 <at name='小红'>10003</at> `<diana-at id=\"1\"/>`"
	if got := historyChatlunaTags(in); got != want {
		t.Fatalf("historyChatlunaTags = %q, want %q", got, want)
	}
}

// 回复里 chatluna 的 <message quote="ID"> 挂到那条气泡开头；照抄历史的 <quote id/> 同样认。
func TestChatGatewayNormalizeReplyReadsChatlunaQuote(t *testing.T) {
	cases := map[string]string{
		`<message quote="123456">好呀</message><message>再说一句</message>`: replyMarkerFor("123456") + "好呀" + notificationSplitMarker + "再说一句",
		`<message>先说</message><message quote='m_abc'>接你这句</message>`:  "先说" + notificationSplitMarker + replyMarkerFor("m_abc") + "接你这句",
		`<quote id='123456'/>好呀`: replyMarkerFor("123456") + "好呀",
	}
	for in, want := range cases {
		if got := chatGatewayNormalizeReply(in); got != want {
			t.Errorf("chatGatewayNormalizeReply(%q) = %q, want %q", in, got, want)
		}
	}
}

// <at>ID</at> 是唯一教给模型的 @ 写法：对方不在近期发言名单里也照样 @，三个平台都一样。
func TestOutgoingAtTagMentionsMembersOutsideRecentHistory(t *testing.T) {
	r := &Runtime{}
	for platform, id := range map[string]string{
		PlatformOneBotV11:  "100200999",
		PlatformTelegram:   "100200999",
		PlatformQQOfficial: "7F1E0000000000000000000000000001",
	} {
		event := MessageEvent{Platform: platform, Kind: EventKindGroup, GroupID: "g", UserID: "100200301"}
		got := r.normalizeOutgoingMentions(event, OutgoingMessage{Text: "<at name='路人'>" + id + "</at> 你好"}).Text
		if want := mentionMarkerFor(id) + " 你好"; got != want {
			t.Errorf("%s: got %q, want %q", platform, got, want)
		}
	}
	// 没还原的别名不能当账号发出去。
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "g", UserID: "100200301"}
	if got := r.normalizeOutgoingMentions(event, OutgoingMessage{Text: "<at name='路人'>u_abcde</at> 你好"}).Text; got != "路人 你好" {
		t.Fatalf("unrestored alias became a mention: %q", got)
	}
}

// 新写法里的真实账号和消息 ID 也要登记成别名，不能以真号发给上游。
func TestIdentityPrivacyDiscoversChatlunaTags(t *testing.T) {
	scope := newIdentityPrivacyScope()
	scope.discoverStructuredIDs(`<quote id='-1699499505'/>好 <at>3083158904</at> <message quote="1710373242">嗯</message>`)
	for _, realID := range []string{"-1699499505", "3083158904", "1710373242"} {
		if _, ok := scope.realToAlias[realID]; !ok {
			t.Errorf("%s was not registered for aliasing", realID)
		}
	}
}

// 主聊天规则里引用只教 chatluna 写法。
func TestChatGatewayHeadTeachesChatlunaQuote(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	cfg.ReplyReferenceMode = ReplyDecorationAuto
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", Platform: PlatformOneBotV11}
	head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
	for _, want := range []string{`<message quote="MSG_ID">`, "<quote id='MSG_ID'/>"} {
		if !strings.Contains(head, want) {
			t.Errorf("head missing %q", want)
		}
	}
	for _, old := range []string{"<reply id=", "<diana-quote", "<diana-at", "CQ"} {
		if strings.Contains(head, old) {
			t.Errorf("head still teaches %q", old)
		}
	}
}

// 成员目录给模型的 mention 字段也是 <at>，和聊天记录一致。
func TestGroupMemberToolMentionUsesAtTag(t *testing.T) {
	item := groupMemberToolItem(OneBotGroupMemberInfo{UserID: "10002", MembershipVerified: true})
	if item.Mention != "<at>10002</at>" {
		t.Fatalf("mention = %q", item.Mention)
	}
	if got := stripAccountIDMarkup("<at>10002</at>"); got != "10002" {
		t.Fatalf("stripAccountIDMarkup = %q", got)
	}
}
