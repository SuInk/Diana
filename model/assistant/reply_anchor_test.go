package assistant

import (
	"context"
	"strings"
	"testing"
)

// 同一个人接着说的话接进这一轮后，回复引用挂在最晚那条上，不再挂在最早的触发消息上
// （生产 2026-11-03：「我听到了」之后连发四条点评，回复讲点评，引用的却是「我听到了」）。
func replyAnchorTestRuntime(mode ReplyDecorationMode) (*Runtime, *recordingChannel) {
	channel := &recordingChannel{}
	p := &burstReplyProvider{}
	r := NewRuntime(BotConfig{BotAccount: "42", ReplyReferenceMode: mode}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
	return r, channel
}

// steeredReplyTurn 让 root 拿到回复权、开着接入口，模拟这一轮正在跑。
func steeredReplyTurn(t *testing.T, r *Runtime, root MessageEvent) context.Context {
	t.Helper()
	ctx, release, err := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-"+root.MessageID), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	r.noteSessionTurnSender(ctx, root)
	return ctx
}

func mergedReplyTurn(t *testing.T, r *Runtime) (context.Context, MessageEvent, MessageEvent) {
	t.Helper()
	root := directedGroupMessage("10001", "user", "我听到了")
	root.Time = 100
	ctx := steeredReplyTurn(t, r, root)
	follow := directedGroupMessage("10005", "user", "opus 那版最难听")
	follow.Time = 110
	if !r.steerIntoRunningTurn(follow, follow.RawMessage, true) {
		t.Fatal("follow-up not steered in")
	}
	return ctx, root, follow
}

func TestReplyReferenceOnQuotesLatestMergedFollowUp(t *testing.T) {
	withFastSendTiming(t)
	r, channel := replyAnchorTestRuntime(ReplyDecorationOn)
	ctx, root, follow := mergedReplyTurn(t, r)

	if err := r.send(ctx, root, "opus 这波编曲翻车了"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != follow.MessageID {
		t.Fatalf("reply did not quote the latest merged message: %#v", channel.sent)
	}
}

func TestReplyReferenceSkipsRecalledFollowUp(t *testing.T) {
	withFastSendTiming(t)
	r, channel := replyAnchorTestRuntime(ReplyDecorationOn)
	ctx, root, follow := mergedReplyTurn(t, r)
	r.noteRecalledInbound(follow)

	if err := r.send(ctx, root, "收到"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != root.MessageID {
		t.Fatalf("recalled follow-up should fall back to the trigger: %#v", channel.sent)
	}
}

// auto 档通过消息头 message_id + send.reply_to 暴露触发消息和同轮补充消息 ID，不再在尾部发 <diana-quote> 候选清单。
func TestReplyToFieldAndMessageHeadersOfferMergedMessages(t *testing.T) {
	r, channel := replyAnchorTestRuntime(ReplyDecorationAuto)
	ctx, root, follow := mergedReplyTurn(t, r)
	root.replyQuoteCandidates = r.replyQuoteCandidates(ctx, root)

	cfg := r.effectiveConfigForEvent(root)
	if !offersReplyToFinalizeField(cfg, root) {
		t.Fatal("auto group reply should offer send.reply_to field")
	}
	cur := currentPromptText(root, root.RawMessage)
	sup := proactiveTurnPromptTextAt(follow, follow.RawMessage, follow.Time, cfg.PromptOverrides)
	if !strings.Contains(cur, "【message_id="+root.MessageID+"】") || !strings.Contains(sup, "【message_id="+follow.MessageID+"】") {
		t.Fatalf("expected message_id tags on both root and supplement:\ncur=%s\nsup=%s", cur, sup)
	}

	withFastSendTiming(t)
	sendCtx, holder := withFinalizeReplyTo(ctx)
	holder.set(follow.MessageID)
	if err := r.send(sendCtx, root, "opus 这波编曲翻车了"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != follow.MessageID {
		t.Fatalf("send.reply_to for merged follow-up was dropped: %#v", channel.sent)
	}
}

// 模型照候选写了补充那条的 ID：它就在这一轮里，不必等历史落库也算数。
func TestModelMarkerForMergedFollowUpIsKept(t *testing.T) {
	withFastSendTiming(t)
	r, channel := replyAnchorTestRuntime(ReplyDecorationAuto)
	ctx, root, follow := mergedReplyTurn(t, r)

	if err := r.send(ctx, root, replyMarkerFor(follow.MessageID)+"opus 这波编曲翻车了"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != follow.MessageID {
		t.Fatalf("model marker for the merged follow-up was dropped: %#v", channel.sent)
	}
}

// 补的是一张贴纸：那只是个反应，不进引用候选，on 档自动引用也不挂在它上面
// （生产 2026-11-12：「欲火焚身」之后甩了张贴纸，回复「这还差不多」挂在了贴纸下面）。
// 现在带图的消息本来就不接进这一轮。
func TestReplyQuoteCandidatesSkipStickerOnlyFollowUp(t *testing.T) {
	r, _ := replyAnchorTestRuntime(ReplyDecorationAuto)
	ctx, root, follow := mergedReplyTurn(t, r)
	sticker := MessageEvent{
		Kind: EventKindGroup, GroupID: root.GroupID, UserID: root.UserID, MessageID: "10007", Time: 120,
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file_id": "s1", "sub_type": "telegram_sticker", "summary": "😆"}}},
	}
	if r.steerIntoRunningTurn(sticker, "", false) {
		t.Fatal("a sticker carries media and must not be steered in")
	}
	candidates := r.replyQuoteCandidates(ctx, root)
	if len(candidates) != 2 || candidates[0].MessageID != root.MessageID || candidates[1].MessageID != follow.MessageID {
		t.Fatalf("candidates = %#v, want trigger and worded follow-up only", candidates)
	}
	if got := r.replyAnchorEvent(ctx, root).MessageID; got != follow.MessageID {
		t.Fatalf("anchor = %q, want the latest worded follow-up %q", got, follow.MessageID)
	}
}

// 生产 2026-12-06：「@Diana 你先获取头像再那个」之后，同一人 12 秒内对别人说「哦你们
// 一个学校的」，按快速追发并进这一轮。回复讲的是头像，引用该挂在 @ 机器人那条上。
func TestReplyAnchorPrefersMessageAddressedToBot(t *testing.T) {
	withFastSendTiming(t)
	r, channel := replyAnchorTestRuntime(ReplyDecorationOn)
	root := directedGroupMessage("20001", "user", "你先获取头像再那个")
	root.Time = 100
	ctx := steeredReplyTurn(t, r, root)
	aside := MessageEvent{
		Kind: EventKindGroup, GroupID: root.GroupID, UserID: root.UserID, MessageID: "20002", Time: 112,
		RawMessage: "哦你们一个学校的",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "哦你们一个学校的"}}},
	}
	if !r.steerIntoRunningTurn(aside, aside.RawMessage, false) {
		t.Fatal("aside from the same sender not steered in")
	}
	if got := r.replyAnchorEvent(ctx, root).MessageID; got != root.MessageID {
		t.Fatalf("anchor = %q, want the message addressed to the bot %q", got, root.MessageID)
	}
	if err := r.send(ctx, root, "已经拿到头像了，正在重新合成"); err != nil {
		t.Fatalf("send() error = %v", err)
	}
	if len(channel.sent) != 1 || channel.sent[0].ReplyMessageID != root.MessageID {
		t.Fatalf("reply should quote the request addressed to the bot: %#v", channel.sent)
	}
}

// 几条都没找机器人（主动接话后连发点评）时，仍挂最晚一条。
func TestReplyAnchorKeepsLatestWhenNoneAddressBot(t *testing.T) {
	r, _ := replyAnchorTestRuntime(ReplyDecorationOn)
	plain := func(id, text string, at int64) MessageEvent {
		return MessageEvent{
			Kind: EventKindGroup, GroupID: "123456", UserID: "user", MessageID: id, Time: at, RawMessage: text,
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
		}
	}
	root := plain("30001", "我听到了", 100)
	ctx := steeredReplyTurn(t, r, root)
	follow := plain("30002", "感觉就 opus 最难听", 110)
	if !r.steerIntoRunningTurn(follow, follow.RawMessage, false) {
		t.Fatal("follow-up from the same sender not steered in")
	}
	if got := r.replyAnchorEvent(ctx, root).MessageID; got != follow.MessageID {
		t.Fatalf("anchor = %q, want latest %q", got, follow.MessageID)
	}
}
