// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// seqIDChannel 每次发送回一个不同的消息 ID：同一个 ID 会被历史当成同一条去重。
type seqIDChannel struct{ *friendRosterChannel }

func (c *seqIDChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	if err := c.Send(ctx, msg); err != nil {
		return nil, err
	}
	return map[string]any{"message_id": int64(1000 + len(c.sentSnapshot()))}, nil
}

func outboundHistoryMultiRuntime() (*Runtime, map[string]*seqIDChannel) {
	channels := map[string]*seqIDChannel{
		"bot-qq": {newFriendRosterChannel("10001")},
		"bot-tg": {newFriendRosterChannel()},
	}
	channels["bot-qq"].groups = []string{"100200"}
	runtime := NewRuntime(BotConfig{}, NewMultiChannel([]ChannelBinding{
		{ProfileID: "bot-qq", Platform: PlatformOneBotV11, Channel: channels["bot-qq"]},
		{ProfileID: "bot-tg", Platform: PlatformTelegram, Channel: channels["bot-tg"]},
	}), NewPluginManager(), nil, nil, nil, nil)
	open := PrivateAdmission{Mode: PrivateAdmissionAll}
	runtime.SetProfiles(ProfileSet{Profiles: []BotConfig{
		{ID: "bot-qq", Enabled: true, Platform: PlatformOneBotV11, BotAccount: "10000", OwnerID: "10001", PrivateAdmission: open},
		{ID: "bot-tg", Enabled: true, Platform: PlatformTelegram, BotAccount: "30000", PrivateAdmission: open},
	}})
	return runtime, channels
}

// 主动通知和控制台测试消息的事件没带命名空间，多机器人时也要记进那台机器人的会话。
func TestOutboundWithoutNamespaceRemembersUnderBotSession(t *testing.T) {
	runtime, _ := outboundHistoryMultiRuntime()
	ctx := context.Background()
	notice := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-qq", Platform: PlatformOneBotV11, SelfID: "10000", UserID: "10001"}
	if err := runtime.sendSubscriberNotice(ctx, notice, "我想用零花钱买猫条"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.SendGroupMessage(ctx, "100200", "测试消息"); err != nil {
		t.Fatal(err)
	}
	for session, want := range map[string]string{"bot-qq:private:10001": "猫条", "bot-qq:group:100200": "测试消息"} {
		if history := runtime.history[session]; len(history) != 1 || !strings.Contains(history[0].RawMessage, want) {
			t.Fatalf("%s 历史 = %#v；全部 = %#v", session, history, runtime.history)
		}
	}
	if len(runtime.history) != 2 {
		t.Fatalf("记到了别的会话：%#v", runtime.history)
	}
}

// 主人让 Diana 发到另一个平台的机器人那边：正文、图片、文件都要进目标会话的历史。
func TestCrossPlatformSendRemembersInTargetHistory(t *testing.T) {
	runtime, _ := outboundHistoryMultiRuntime()
	source := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-qq", ContextNamespace: "bot-qq", Platform: PlatformOneBotV11,
		SelfID: "10000", UserID: "10001", MessageID: "9001", Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{"file_id": "x", "url": "https://example.test/c.png"}},
			{Type: "record", Data: map[string]string{"url": "https://example.test/v.amr", "file": "https://example.test/v.amr"}},
			{Type: "file", Data: map[string]string{"url": "https://example.test/a.zip", "file": "https://example.test/a.zip", "name": "a.zip"}},
		}}
	_, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), map[string]any{
		"profile_id": "bot-tg", "group_id": "-100200", "message": "转给大家看", "forward_media": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	history := runtime.history["bot-tg:group:-100200"]
	types := map[string]bool{}
	for _, item := range history {
		for _, segment := range item.Segments {
			types[segment.Type] = true
		}
	}
	if len(history) != 4 || !types["text"] || !types["image"] || !types["record"] || !types["file"] {
		t.Fatalf("目标会话历史 = %#v", history)
	}
}
