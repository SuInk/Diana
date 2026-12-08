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
		{"diana mention marker", filler + ` <diana-at id="10002"/>`},
		{"cq at", filler + " [CQ:at,qq=10002]"},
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
