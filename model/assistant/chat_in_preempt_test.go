// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"
)

func chatInPreemptEvent(group, user, message string, chatIn bool) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, GroupID: group, UserID: user, MessageID: message, proactiveReply: chatIn, chatInReply: chatIn}
}

func chatInReplyCtx(start time.Time, turnID string) context.Context {
	return withReplyTurnStart(withOutboundTurn(context.Background(), turnID), start)
}

// 生产上那次：两个人隔两秒说话，两轮主动接话并行生成，后发出的那条和前一条几乎一样。
func TestChatInDroppedWhenOwnReplySentDuringTurn(t *testing.T) {
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	start := time.Now()
	first := chatInPreemptEvent("10001", "u1", "m1", true)
	second := chatInPreemptEvent("10001", "u2", "m2", true)
	// 两轮都在第一条发出之前开始：第二轮开始得稍晚，但仍早于第一条发出。
	firstCtx := chatInReplyCtx(start.Add(-2*time.Second), "turn-1")
	secondCtx := chatInReplyCtx(start.Add(-time.Second), "turn-2")

	if _, err := runtime.sendOutgoingWithResult(firstCtx, first, OutgoingMessage{GroupID: "10001", Text: "十八个月的小猫要被画成老太太"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.sendOutgoingWithResult(secondCtx, second, OutgoingMessage{GroupID: "10001", Text: "十八个月的猫要画成老奶奶"}); !errors.Is(err, errChatInPreemptedByOwnReply) {
		t.Fatalf("second chat-in err = %v, want preempted", err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sent))
	}
	// 第一轮自己分条发的第二句不被自己的第一句拦住。
	if _, err := runtime.sendOutgoingWithResult(firstCtx, first, OutgoingMessage{GroupID: "10001", Text: "第二句"}); err != nil {
		t.Fatalf("follow-up part of the same turn was blocked: %v", err)
	}
}

func TestChatInPreemptOnlyAffectsUnaddressedSameGroupReplies(t *testing.T) {
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	start := time.Now()
	if _, err := runtime.sendOutgoingWithResult(chatInReplyCtx(start, "turn-0"), chatInPreemptEvent("10001", "u1", "m1", true), OutgoingMessage{GroupID: "10001", Text: "先发的"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		event      MessageEvent
		startAfter bool
	}{
		{"directed reply", chatInPreemptEvent("10001", "u2", "m2", false), false},
		{"other group", chatInPreemptEvent("10002", "u2", "m3", true), false},
		// 开始时间取在上面几条都发完之后（含同群的那条被叫到的回复）。
		{"turn started after own reply", chatInPreemptEvent("10001", "u3", "m4", true), true},
	}
	for index, tc := range cases {
		turnStart := start
		if tc.startAfter {
			turnStart = time.Now().Add(time.Second)
		}
		msg := OutgoingMessage{GroupID: tc.event.GroupID, Text: tc.name}
		if _, err := runtime.sendOutgoingWithResult(chatInReplyCtx(turnStart, "turn-"+tc.event.MessageID), tc.event, msg); err != nil {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
		if sent := channel.sentSnapshot(); len(sent) != index+2 {
			t.Fatalf("%s: sent %d messages", tc.name, len(sent))
		}
	}
}

// 11-17 线上那次：同群里被直接追问的回复先发出去，另一个人的主动接话照样发。
func TestChatInNotDroppedByDirectedReplyDuringTurn(t *testing.T) {
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	chatInCtx := chatInReplyCtx(time.Now().Add(-time.Second), "turn-chat-in")
	directed := chatInPreemptEvent("10001", "u1", "m1", false)
	if _, err := runtime.sendOutgoingWithResult(chatInReplyCtx(time.Now(), "turn-directed"), directed, OutgoingMessage{GroupID: "10001", Text: "C++20 主要就模块、协程和 ranges"}); err != nil {
		t.Fatal(err)
	}
	chatIn := chatInPreemptEvent("10001", "u2", "m2", true)
	if _, err := runtime.sendOutgoingWithResult(chatInCtx, chatIn, OutgoingMessage{GroupID: "10001", Text: "这仨都是同一个模型的变体"}); err != nil {
		t.Fatalf("chat-in after a directed reply err = %v, want sent", err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 2 {
		t.Fatalf("sent %d messages, want 2", len(sent))
	}
}

func TestChatInPreemptOutcomeDescribed(t *testing.T) {
	decision, reason, handled := DescribeEventOutcome("superseded_proactive_own_reply")
	if decision != "not_replied" || reason != chatInPreemptedReason || handled {
		t.Fatalf("decision=%s reason=%s handled=%v", decision, reason, handled)
	}
}

// 12-21 线上那次：第二轮排队等第一轮发完才开始，开始时间晚于第一条发出，发送前那道拦不住。
func TestChatInDroppedWhenOwnReplySentWhileQueued(t *testing.T) {
	addressed := chatInPreemptEvent("10001", "u2", "m2", true)
	addressed.routingDirected = true
	for _, tc := range []struct {
		name  string
		event MessageEvent
		sent  bool
		want  bool
	}{
		{"排队时插过话", chatInPreemptEvent("10001", "u2", "m2", true), true, true},
		{"排队时没说话", chatInPreemptEvent("10001", "u2", "m2", true), false, false},
		{"直接回复", chatInPreemptEvent("10001", "u2", "m2", false), true, false},
		{"在跟机器人说话", addressed, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
			first := chatInPreemptEvent("10001", "u1", "m1", true)
			// 排队前说过的话不算。
			runtime.groupOwnSends.note(first, time.Now().Add(-time.Minute))
			firstCtx, release, err := runtime.acquireSessionTurn(context.Background(), first)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.chatInPreemptedInQueue(firstCtx, first) {
				t.Fatal("没排过队的不该作废")
			}
			got := make(chan bool, 1)
			go func() {
				ctx, done, err := runtime.acquireSessionTurn(context.Background(), tc.event)
				defer done()
				got <- err == nil && runtime.chatInPreemptedInQueue(ctx, tc.event)
			}()
			waitForCondition(t, 2*time.Second, func() bool {
				runtime.turnGateMu.Lock()
				defer runtime.turnGateMu.Unlock()
				return len(runtime.sessionTurnGateLocked(sessionTurnKey(tc.event)).waiters) == 1
			})
			if tc.sent {
				runtime.groupOwnSends.note(first, time.Now().Add(time.Millisecond))
			}
			release()
			if preempted := <-got; preempted != tc.want {
				t.Fatalf("作废 = %v, want %v", preempted, tc.want)
			}
		})
	}
}
