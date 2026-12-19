// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// typingAfterSend 报告「send:text」之后有没有出现过输入状态刷新。
func typingAfterSend(channel *typingLifecycleChannel, text string) bool {
	sent := false
	for _, event := range channel.snapshot() {
		if event == "send:"+text {
			sent = true
			continue
		}
		if sent && event == "typing" {
			return true
		}
	}
	return false
}

// 12-15 生产：群聊里模型把「好嘞，这就给雨夹雪安排上」写在 image 调用旁边，这句中途
// 发出后输入状态一直暂停，第二次模型调用的那几秒群里什么动静都没有。
func TestMidTurnSendResumesTyping(t *testing.T) {
	channel := &typingLifecycleChannel{}
	cfg := BotConfig{}.WithDefaults()
	cfg.BotAccount = "42"
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, GroupID: "900", UserID: "30004", MessageID: "g-typing"}
	indicator := newLifecycleTypingIndicator(t, channel)
	ctx, _ := withImageAnnouncementSink(withTypingIndicator(t.Context(), indicator))
	ctx, _ = withFinalizeReaction(ctx, false)
	waitForCondition(t, time.Second, func() bool { return typingLifecycleCount(channel) > 0 })

	midSend := rt.makeMidTurnSendFunc(ctx, cfg, event, true, nil)
	if _, err := midSend(ctx, agent.MidTurnSendInput{Text: "好嘞，这就给你安排上"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool { return typingAfterSend(channel, "好嘞，这就给你安排上") })
}

// 后台任务运行期间不显示「正在输入」，和雨夹雪一样只在为会话生成回复时亮。
func TestPluginTaskDoesNotShowTypingWhileRunning(t *testing.T) {
	channel := &typingLifecycleChannel{}
	cfg := BotConfig{}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, GroupID: "901", UserID: "30005", MessageID: "g-image"}
	task := PluginTask{
		Kind: "image", Name: "图片生成", Key: "typing-image",
		Run: func(context.Context, PluginTaskServices) (PluginTaskResult, error) {
			time.Sleep(100 * time.Millisecond)
			return PluginTaskResult{Messages: []OutgoingMessage{{Text: "成图"}}}, nil
		},
	}
	reservation := rt.reservePluginTasksForTurn(context.Background(), event, []PluginTask{task})
	if len(reservation.reserved) != 1 {
		t.Fatalf("reservation = %#v", reservation)
	}
	rt.startPluginTaskReservation(reservation)
	waitForCondition(t, 2*time.Second, func() bool {
		return strings.Contains(strings.Join(channel.snapshot(), "|"), "send:成图")
	})
	if n := typingLifecycleCount(channel); n != 0 {
		t.Fatalf("typing shown %d times while the background task ran: %v", n, channel.snapshot())
	}
}

// 后台任务的收尾回合是主会话在生成回复：期间显示「正在输入」，回合结束就停。
func TestBackgroundHandoffShowsTypingOnlyWhileGenerating(t *testing.T) {
	channel := &typingLifecycleChannel{}
	cfg := BotConfig{}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	// OneBot 私聊续刷间隔最短，停没停得住看得最快。
	snapshot := backgroundAgentState{Event: MessageEvent{Kind: EventKindPrivate, Platform: PlatformOneBotV11, UserID: "30006", MessageID: "p-handoff"}}
	handoff := func(context.Context, backgroundAgentState, string, string) (string, error) {
		waitForCondition(t, time.Second, func() bool { return typingLifecycleCount(channel) > 0 })
		return "跑完了", nil
	}
	if reply := rt.deliverBackgroundHandoff(t.Context(), snapshot, "completed", "结果", handoff); reply != "跑完了" {
		t.Fatalf("reply = %q", reply)
	}
	after := typingLifecycleCount(channel)
	time.Sleep(3 * oneBotTypingRenewInterval)
	if n := typingLifecycleCount(channel); n != after {
		t.Fatalf("typing kept renewing after the handoff returned: %d -> %d", after, n)
	}
}
