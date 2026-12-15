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

// 后台画图期间接着显示「正在输入」，成图发出之前停掉。
func TestImageTaskShowsTypingUntilResultSent(t *testing.T) {
	channel := &typingLifecycleChannel{}
	cfg := BotConfig{}.WithDefaults()
	rt := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, GroupID: "901", UserID: "30005", MessageID: "g-image"}
	task := PluginTask{
		Kind: "image", Name: "图片生成", Key: "typing-image",
		Run: func(context.Context, PluginTaskServices) (PluginTaskResult, error) {
			waitForCondition(t, time.Second, func() bool { return typingLifecycleCount(channel) > 0 })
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
	time.Sleep(50 * time.Millisecond)
	if typingAfterSend(channel, "成图") {
		t.Fatalf("typing continued after the image was sent: %v", channel.snapshot())
	}
}
