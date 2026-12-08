// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/SuInk/diana/model/callbridge"
)

// 生产里接通推送到 Diana 时就长这样：私聊、没有 raw_message 也没有 segments。
func TestIsCallConnectPush(t *testing.T) {
	push := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "10001", MessageID: "324184671"}
	if !isCallConnectPush(push) {
		t.Fatal("empty private message should be taken as the connect push")
	}
	for name, event := range map[string]MessageEvent{
		"text":     {Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "10001", RawMessage: "在吗"},
		"segments": {Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "10001", Segments: []MessageSegment{{Type: "image"}}},
		"group":    {Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "1", UserID: "10001"},
		"telegram": {Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "10001"},
		"edited":   {Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "10001", Edited: true},
		"no user":  {Platform: PlatformOneBotV11, Kind: EventKindPrivate},
	} {
		if isCallConnectPush(event) {
			t.Fatalf("%s: must not be taken as the connect push", name)
		}
	}
}

// 没有电话在接或在打时，空私聊不是电话推送，照常进聊天。
func TestNotePeerPushOnlyDuringCall(t *testing.T) {
	calls := newBridgeCallSet(NewCallPlugin(), nil)
	if calls.notePeerPush("bot", "10001", time.Now()) {
		t.Fatal("swallowed an empty message while no call was going on")
	}
	calls.answered["c1"] = bridgeCallTarget{profileID: "bot", ownerID: "10001", answeredAt: time.Now()}
	if !calls.notePeerPush("bot", "10001", time.Now()) {
		t.Fatal("connect push during a call should be kept out of chat")
	}
}

func TestCallPeerFromPush(t *testing.T) {
	answered := time.Now()
	target := bridgeCallTarget{profileID: "bot", ownerID: "10001", answeredAt: answered}
	cases := []struct {
		name   string
		pushes []bridgeCallPeerPush
		agent  string
		want   string
	}{
		// 线上那次：SnowLuma 日志切了文件，agent 读不到，推送里有。
		{"push only", []bridgeCallPeerPush{{"bot", "10001", answered.Add(time.Second)}}, "", "10001"},
		{"agent only", nil, "10001", "10001"},
		{"both agree", []bridgeCallPeerPush{{"bot", "10001", answered}}, "10001", "10001"},
		{"disagree", []bridgeCallPeerPush{{"bot", "10002", answered}}, "10001", ""},
		{"two pushes", []bridgeCallPeerPush{{"bot", "10001", answered}, {"bot", "10002", answered}}, "", ""},
		{"stale push", []bridgeCallPeerPush{{"bot", "10001", answered.Add(-time.Minute)}}, "", ""},
		{"other bot", []bridgeCallPeerPush{{"other", "10001", answered}}, "", ""},
		{"nothing", nil, "", ""},
	}
	for _, tc := range cases {
		calls := newBridgeCallSet(NewCallPlugin(), nil)
		calls.pushWait = 0
		calls.peerPushes = tc.pushes
		if got := calls.callPeer(context.Background(), target, tc.agent); got != tc.want {
			t.Fatalf("%s: peer = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// agent 先报接通、推送随后才到：等推送，不急着挂。
func TestCallPeerWaitsForLatePush(t *testing.T) {
	calls := newBridgeCallSet(NewCallPlugin(), nil)
	target := bridgeCallTarget{profileID: "bot", ownerID: "10001", answeredAt: time.Now()}
	calls.answered["c1"] = target
	go func() {
		time.Sleep(150 * time.Millisecond)
		calls.notePeerPush("bot", "10001", time.Now())
	}()
	if got := calls.callPeer(context.Background(), target, ""); got != "10001" {
		t.Fatalf("peer = %q, want the late push", got)
	}
}

// 推送说是别人打来的：agent 没读到账号也照样挂，不当成主人。
func TestCallPluginHangsUpWhenPushIsNotOwner(t *testing.T) {
	link, got := fakeBridgeCallAgent(t)
	calls := newBridgeCallSet(NewCallPlugin(), link)
	calls.answered["c1"] = bridgeCallTarget{profileID: "bot", ownerID: "10001", answeredAt: time.Now()}
	calls.notePeerPush("bot", "10002", time.Now())
	calls.connected(context.Background(), callbridge.Message{Type: callbridge.TypeConnected, Call: "c1"})
	expectBridgeCallMessage(t, got, callbridge.Message{Type: callbridge.TypeHangup, Call: "c1"})
}

// 推送说是主人：agent 没读到账号也不挂。
func TestCallPluginKeepsOwnerCallFromPush(t *testing.T) {
	link, got := fakeBridgeCallAgent(t)
	calls := newBridgeCallSet(NewCallPlugin(), link)
	calls.answered["c1"] = bridgeCallTarget{profileID: "bot", ownerID: "10001", answeredAt: time.Now()}
	calls.notePeerPush("bot", "10001", time.Now())
	calls.connected(context.Background(), callbridge.Message{Type: callbridge.TypeConnected, Call: "c1"})
	expectNoBridgeCallMessage(t, got)
}
