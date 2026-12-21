// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func relayEndpoint(profile, platform, kind, target string) MessageRelayEndpoint {
	return MessageRelayEndpoint{ProfileID: profile, Platform: platform, Kind: kind, TargetID: target}
}

func relayPair(id string, enabled bool, a, b MessageRelayEndpoint) MessageRelayPair {
	return MessageRelayPair{ID: id, Enabled: enabled, Endpoints: []MessageRelayEndpoint{a, b}}
}

// 两端一对：一端进来的消息只该出现在另一端。
func TestMessageRelayForwardsToTheOtherEnd(t *testing.T) {
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("p1", true,
			relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456"),
			relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001")),
	})
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-qq", Platform: PlatformOneBotV11, GroupID: "123456", UserID: "10001"}

	targets := messageRelayTargets(pairs, event)
	if len(targets) != 1 || targets[0].ProfileID != "bot-tg" || targets[0].TargetID != "-1001" {
		t.Fatalf("targets=%+v", targets)
	}

	// 反向同理，链路是双向的。
	back := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-tg", Platform: PlatformTelegram, GroupID: "-1001", UserID: "20002"}
	if targets := messageRelayTargets(pairs, back); len(targets) != 1 || targets[0].TargetID != "123456" {
		t.Fatalf("reverse targets=%+v", targets)
	}
}

// 多对链路叠加：同一个群参与两条链路时，两个对端都要收到。
func TestMessageRelaySupportsMultiplePairs(t *testing.T) {
	hub := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456")
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("p1", true, hub, relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001")),
		relayPair("p2", true, hub, relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "654321")),
	})
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-qq", Platform: PlatformOneBotV11, GroupID: "123456", UserID: "10001"}

	targets := messageRelayTargets(pairs, event)
	if len(targets) != 2 {
		t.Fatalf("targets=%+v, want both ends of the two pairs", targets)
	}
	got := []string{targets[0].TargetID, targets[1].TargetID}
	if !(got[0] == "-1001" && got[1] == "654321") {
		t.Fatalf("targets=%v", got)
	}
}

// 同一个对端出现在多条链路里时只发一次，否则那边会看到同一条消息刷两遍。
func TestMessageRelayDeduplicatesRepeatedTargets(t *testing.T) {
	source := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456")
	target := relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001")
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("p1", true, source, target),
		relayPair("p2", true, source, target),
	})
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-qq", Platform: PlatformOneBotV11, GroupID: "123456", UserID: "10001"}
	if targets := messageRelayTargets(pairs, event); len(targets) != 1 {
		t.Fatalf("targets=%+v, want one delivery", targets)
	}
}

// 停用的链路不转发，但配置要留着，方便临时断开再打开。
func TestMessageRelaySkipsDisabledPairs(t *testing.T) {
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("p1", false,
			relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456"),
			relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001")),
	})
	if len(pairs) != 1 {
		t.Fatalf("disabled pair must stay in the configuration, got %+v", pairs)
	}
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-qq", Platform: PlatformOneBotV11, GroupID: "123456", UserID: "10001"}
	if targets := messageRelayTargets(pairs, event); len(targets) != 0 {
		t.Fatalf("targets=%+v, want nothing forwarded", targets)
	}
}

// 私聊和群聊是两种会话，群号和用户号撞上了也不能混着转。
func TestMessageRelayDistinguishesGroupAndPrivate(t *testing.T) {
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("p1", true,
			relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindPrivate, "10001"),
			relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindPrivate, "555")),
	})
	group := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-qq", Platform: PlatformOneBotV11, GroupID: "10001", UserID: "10001"}
	if targets := messageRelayTargets(pairs, group); len(targets) != 0 {
		t.Fatalf("a group message must not match a private endpoint: %+v", targets)
	}
	private := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-qq", Platform: PlatformOneBotV11, UserID: "10001"}
	if targets := messageRelayTargets(pairs, private); len(targets) != 1 {
		t.Fatalf("targets=%+v", targets)
	}
}

// 配不全的链路、两端指向同一个会话的链路都要丢掉：后者会把消息发回原地复读。
func TestNormalizeMessageRelaysDropsUnusablePairs(t *testing.T) {
	same := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456")
	pairs := NormalizeMessageRelays([]MessageRelayPair{
		relayPair("", true, same, same),
		relayPair("", true, same, relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "")),
		{Enabled: true, Endpoints: []MessageRelayEndpoint{same}},
		relayPair("", true, same, relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001")),
	})
	if len(pairs) != 1 {
		t.Fatalf("pairs=%+v, want only the complete pair", pairs)
	}
	if strings.TrimSpace(pairs[0].ID) == "" {
		t.Fatal("a normalized pair must carry an id so the UI can address it")
	}
}

// 机器人被删掉后，牵扯到它的链路不能留着一直往不存在的机器人发。
func TestDeletingProfileDropsItsRelays(t *testing.T) {
	set := ProfileSet{
		Profiles: []BotConfig{{ID: "bot-qq", Platform: PlatformOneBotV11}, {ID: "bot-tg", Platform: PlatformTelegram}},
		MessageRelays: []MessageRelayPair{relayPair("p1", true,
			relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "123456"),
			relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-1001"))},
	}.WithDefaults()
	if len(set.MessageRelays) != 1 {
		t.Fatalf("fixture relays=%+v", set.MessageRelays)
	}
	if next := set.Delete("bot-tg"); len(next.MessageRelays) != 0 {
		t.Fatalf("relays=%+v, want the dangling link removed", next.MessageRelays)
	}
}

// 转发正文要带上来源，否则对面看到的是一句没头没尾的话。
func TestMessageRelayTextCarriesSource(t *testing.T) {
	event := MessageEvent{
		Kind:       EventKindGroup,
		Platform:   PlatformOneBotV11,
		SenderName: "阿白",
		UserID:     "10001",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "晚上吃什么"}}},
	}
	text, media := messageRelayText(event, false)
	if text != "【QQ · 阿白】\n晚上吃什么" {
		t.Fatalf("text=%q", text)
	}
	if !media.empty() {
		t.Fatalf("media=%#v", media)
	}
	// 纯图片消息没有正文，也得转过去，只是正文只剩来源标记。
	imageEvent := MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, SenderName: "阿白", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.test/a.png"}}}}
	if text, media := messageRelayText(imageEvent, false); text != "【Telegram · 阿白】" || len(media.images) != 1 {
		t.Fatalf("text=%q media=%#v", text, media)
	}
	// 什么内容都没有就不必转发了。
	if text, _ := messageRelayText(MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11}, false); text != "" {
		t.Fatalf("empty event text=%q", text)
	}
}

// 互通也不只搬图片视频：语音、文件同样带过去。
func TestMessageRelayTextCarriesVoiceAndFiles(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, SenderName: "阿白", Segments: []MessageSegment{
		{Type: "record", Data: map[string]string{"url": "https://example.test/v.amr"}},
		{Type: "file", Data: map[string]string{"url": "https://example.test/a.zip", "name": "a.zip"}},
	}}
	text, media := messageRelayText(event, true)
	if !strings.HasPrefix(text, "【QQ · 阿白】") || len(media.audios) != 1 || len(media.files) != 1 {
		t.Fatalf("text=%q media=%#v", text, media)
	}
}

// 互通搬过去的每一条都要记进目标会话的历史，两个方向、群和私聊都一样。
func TestMessageRelayRemembersInTargetHistory(t *testing.T) {
	qqGroup := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "100200")
	tgGroup := relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-100200")
	qqPrivate := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindPrivate, "10001")
	for name, tc := range map[string]struct {
		from, to MessageRelayEndpoint
		session  string
	}{
		"qq to telegram":   {qqGroup, tgGroup, "bot-tg:group:-100200"},
		"telegram to qq":   {tgGroup, qqGroup, "bot-qq:group:100200"},
		"group to private": {tgGroup, qqPrivate, "bot-qq:private:10001"},
	} {
		t.Run(name, func(t *testing.T) {
			runtime, channels := outboundHistoryMultiRuntime()
			runtime.relayPairs = NormalizeMessageRelays([]MessageRelayPair{relayPair("p1", true, tc.from, tc.to)})
			source := runtime.relayTargetEvent(tc.from)
			source.UserID, source.SenderName, source.MessageID = "20002", "阿白", "1"
			source.Segments = []MessageSegment{
				{Type: "text", Data: map[string]string{"text": "晚上吃什么"}},
				{Type: "file", Data: map[string]string{"url": "https://example.test/a.zip", "file": "https://example.test/a.zip", "name": "a.zip"}},
			}
			runtime.relayInboundEvent(context.Background(), source)
			if sent := channels[tc.to.ProfileID].sentSnapshot(); len(sent) != 2 {
				t.Fatalf("sent = %#v", sent)
			}
			history := runtime.history[tc.session]
			if len(history) != 2 {
				t.Fatalf("目标会话历史 = %#v", runtime.history)
			}
			if !history[0].Outbound || !strings.Contains(history[0].RawMessage, "晚上吃什么") || !strings.Contains(history[1].RawMessage, "a.zip") {
				t.Fatalf("历史内容不对：%#v", history)
			}
			if len(runtime.history) != 1 {
				t.Fatalf("只该记到目标会话：%#v", runtime.history)
			}
		})
	}
}

// 没发出去的不能记成发过。
func TestMessageRelayDoesNotRememberFailedSend(t *testing.T) {
	runtime, channels := outboundHistoryMultiRuntime()
	from := relayEndpoint("bot-qq", PlatformOneBotV11, MessageRelayKindGroup, "100200")
	to := relayEndpoint("bot-tg", PlatformTelegram, MessageRelayKindGroup, "-100200")
	runtime.relayPairs = NormalizeMessageRelays([]MessageRelayPair{relayPair("p1", true, from, to)})
	channels["bot-tg"].sendFailure = errors.New("send failed")
	source := runtime.relayTargetEvent(from)
	source.UserID, source.Segments = "20002", []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}}
	runtime.relayInboundEvent(context.Background(), source)
	if len(runtime.history) != 0 {
		t.Fatalf("history = %#v", runtime.history)
	}
}
