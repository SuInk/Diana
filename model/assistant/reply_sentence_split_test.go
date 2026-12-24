package assistant

import (
	"strings"
	"testing"
)

func TestChatSentenceFallback(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	ev := MessageEvent{Kind: EventKindGroup, Platform: cfg.Platform}
	const line = "都给我什么呀，锅嘛？那我可不收，退货！"
	for _, tc := range []struct{ input, want string }{
		{line, "都给我什么呀，锅嘛？|那我可不收，退货！"},
		{replyMarkerFor("123") + line, replyMarkerFor("123") + "都给我什么呀，锅嘛？|那我可不收，退货！"},
		{"你确定吗？！这可是最后一个了", "你确定吗？！|这可是最后一个了"},
		{"他说「真的要去吗？我再想想」然后回去了", "他说「真的要去吗？我再想想」然后回去了"},
		{"看这行（真的有用吗？我还没试过）就知道了", "看这行（真的有用吗？我还没试过）就知道了"},
		{"看这里 https://example.org/test?q=为什么要去", "看这里 https://example.org/test?q=为什么要去"},
		{"去吗？去！", "去吗？去！"},
		{line + notificationSplitMarker + "还有一件事", line + "|还有一件事"},
		{line + "\n明天再说", line + "|明天再说"},
		{"1. " + line, "1. " + line},
		{replySingleMarker + line, line},
	} {
		if got := strings.Join(splitEventChatReply(tc.input, cfg, ev), "|"); got != tc.want {
			t.Errorf("input %q => %q want %q", tc.input, got, tc.want)
		}
	}
	for _, other := range []MessageEvent{{Kind: EventKindGroup, Platform: PlatformTelegram}, {Kind: EventKindPrivate, voiceCall: true}, {Kind: EventKindGroup, webChat: true}} {
		if got := splitEventChatReply(line, cfg, other); len(got) != 1 {
			t.Errorf("unexpected split %q", got)
		}
	}
	cfg.ReplyMaxBubbles = 1
	if got := splitEventChatReply(line, cfg, ev); len(got) != 1 {
		t.Fatalf("limit: %q", got)
	}
	cfg.ReplyMaxBubbles = 5
	cfg.NaturalReplySplitEnabled = boolPointer(false)
	if got := splitEventChatReply(line, cfg, ev); len(got) != 1 {
		t.Fatalf("disabled: %q", got)
	}
}

func TestChatProseProtectsEmbeddedText(t *testing.T) {
	for _, text := range []string{
		"他说「问问大家（周六来吗？周日来吗？）再定」就走了",
		"改成 `if ok { send(“收到啦！今天就到”) }` 就行",
		"详细说明在 https://example.org/info?q=how，链接里的参数请保留原样",
		"[CQ:at,qq=10001] [CQ:at,qq=10002] 明天记得带上雨伞",
		"这里是 $a + b = c$，下面再解释为什么可以直接把这两个数字相加",
		"这里是 a + b = c，下面再解释为什么可以直接把这两个数字相加",
	} {
		if got := splitChatProse(text, 4, false); len(got) != 1 || got[0] != text {
			t.Errorf("changed embedded text: %q", got)
		}
	}
	const sentence = "我先把放在门口的快递送到二楼。"
	text := strings.Repeat(sentence, 6)
	for _, limit := range []int{1, 2, 3} {
		got := splitChatProse(text, limit, false)
		if len(got) != limit || strings.Join(got, "") != text {
			t.Errorf("limit=%d: %q", limit, got)
		}
	}
}

func TestChatLongPlainLine(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	ev := MessageEvent{Kind: EventKindPrivate}
	for _, sep := range []string{"，", " "} {
		text := strings.Join([]string{"早上我去楼下的早餐店买了些包子", "刚好碰到昨天跟你提到的那个同事", "他还问你周末有没有时间一起吃饭"}, sep)
		got := splitEventChatReply(text, cfg, ev)
		if len(got) != 2 || strings.Join(got, sep) != text {
			t.Errorf("long line %q", got)
		}
	}
}

func TestChatFallbackDeliveryMatchesPreview(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, BotAccount: "42", SendChunkIntervalMS: 1}.WithDefaults()
	channel := &recordingChannel{}
	r := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup, GroupID: "100", UserID: "123", SelfID: "42", MessageID: "321"}
	raw := "这是你订的包裹吗？我帮你放在门口了！"
	preview := replyPreviewChunks(cfg, ev, raw, replyControlIntent{})
	prepared, err := r.prepareGeneratedReply(t.Context(), cfg, chatGatewayNormalizeReply(raw), ev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.sendGeneratedReplyWithMessageIDs(t.Context(), ev, prepared); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 || len(preview) != 2 || sent[0].Text != preview[0] || sent[1].Text != preview[1] {
		t.Fatalf("preview=%q sent=%+v", preview, sent)
	}
}

func TestChatPauseThresholds(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	ev := MessageEvent{Kind: EventKindGroup}
	for _, sep := range []string{"，", " "} {
		for _, tc := range []struct {
			left, right string
			want        int
		}{
			{strings.Repeat("甲", 14), strings.Repeat("乙", 14), 1},
			{strings.Repeat("甲", 14), strings.Repeat("乙", 15), 2},
			{strings.Repeat("甲", 9), strings.Repeat("乙", 30), 1},
			{strings.Repeat("甲", 30), strings.Repeat("乙", 9) + "～", 1},
			{strings.Repeat("甲", 30), strings.Repeat("乙", 10), 2},
		} {
			text := tc.left + sep + tc.right
			if got := splitEventChatReply(text, cfg, ev); len(got) != tc.want || strings.Join(got, sep) != text {
				t.Errorf("input %q => %q, want %d", text, got, tc.want)
			}
		}
	}
	const name = "不是explorer哦，叫Argus"
	const detail = "Rust+GPUI写的任务管理器，10.9k星了"
	if got := splitEventChatReply(name+"，"+detail, cfg, ev); len(got) != 2 || got[0] != name || got[1] != detail {
		t.Fatalf("short name isolated: %q", got)
	}
}

func TestLongChatLinesAfterExplicitSplit(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, MaxReplyChars: 48}.WithDefaults()
	ev := MessageEvent{Kind: EventKindGroup, Platform: cfg.Platform}
	const a = "我可以给你重新画一张同样风格的插画"
	const b = "但是配色这个……你先说清楚要什么样的再说，嗯？"
	const line = a + "，" + b
	const split = a + "|" + b
	for _, tc := range []struct {
		limit       int
		input, want string
	}{
		{3, "我先看一下" + notificationSplitMarker + line, "我先看一下|" + split},
		{2, "我先看一下" + notificationSplitMarker + line, "我先看一下|" + line},
		{4, line + notificationSplitMarker + line, split + "|" + split},
		{3, line + notificationSplitMarker + line, split + "|" + line},
		{3, line + notificationSplitMarker + "早上\n晚上", line + "|早上|晚上"},
		{4, "好的" + notificationSplitMarker + "1. " + line, "好的|1. " + line},
		{4, "好的" + notificationSplitMarker + replyMarkerFor("23") + line, "好的|" + replyMarkerFor("23") + split},
	} {
		cfg.ReplyMaxBubbles = tc.limit
		if got := strings.Join(splitEventChatReply(tc.input, cfg, ev), "|"); got != tc.want {
			t.Errorf("limit=%d: got %q want %q", tc.limit, got, tc.want)
		}
	}
}
