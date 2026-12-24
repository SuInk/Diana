// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type pokeFallbackChannel struct {
	*recordingChannel
	failing map[string]bool
}

func (c *pokeFallbackChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	response, _ := c.recordingChannel.CallAPI(ctx, action, params)
	if c.failing[action] {
		return nil, errors.New("unsupported action")
	}
	return response, nil
}

func pokeTestRuntime(channel Channel) *Runtime {
	return NewRuntime(BotConfig{BotAccount: "10000", Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, nil)
}

func TestPokeToolPokesSenderInGroupAndPrivate(t *testing.T) {
	channel := &recordingChannel{}
	runtime := pokeTestRuntime(channel)
	group := MessageEvent{Kind: EventKindGroup, UserID: "555", GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := newDianaPokeTool(runtime, group).Run(context.Background(), map[string]any{}); err != nil {
		t.Fatal(err)
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "group_poke")
	if len(calls) != 1 || stringFromAny(calls[0].params["group_id"]) != "123" || stringFromAny(calls[0].params["user_id"]) != "555" {
		t.Fatalf("group_poke calls = %#v", calls)
	}
	private := MessageEvent{Kind: EventKindPrivate, UserID: "666", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := newDianaPokeTool(runtime, private).Run(context.Background(), map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if calls := recordedCallsByAction(channel.callsSnapshot(), "friend_poke"); len(calls) != 1 || stringFromAny(calls[0].params["user_id"]) != "666" {
		t.Fatalf("friend_poke calls = %#v", calls)
	}
}

func TestPokeToolOnlyTargetsPeopleInTheConversation(t *testing.T) {
	channel := &recordingChannel{}
	runtime := pokeTestRuntime(channel)
	event := MessageEvent{
		Kind: EventKindGroup, UserID: "555", GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11,
		Segments: []MessageSegment{{Type: "at", Data: map[string]string{"qq": "777"}}},
		Quoted:   &QuotedMessage{UserID: "888"},
	}
	tool := newDianaPokeTool(runtime, event)
	for _, allowed := range []string{"777", "888"} {
		if _, err := tool.Run(context.Background(), map[string]any{"user_id": allowed}); err != nil {
			t.Fatalf("poke %s: %v", allowed, err)
		}
	}
	for _, denied := range []string{"999", "10000"} {
		if _, err := tool.Run(context.Background(), map[string]any{"user_id": denied}); err == nil {
			t.Fatalf("poke %s should be rejected", denied)
		}
	}
}

func TestPokeSendRespectsPersonCooldownAndSessionLimit(t *testing.T) {
	channel := &recordingChannel{}
	runtime := pokeTestRuntime(channel)
	event := MessageEvent{Kind: EventKindGroup, UserID: "1", GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := runtime.sendPoke(context.Background(), event, "1", pokeSceneChat); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.sendPoke(context.Background(), event, "1", pokeSceneChat); !errors.Is(err, errPokeRateLimited) {
		t.Fatalf("same person within cooldown err = %v", err)
	}
	for _, target := range []string{"2", "3"} {
		if _, err := runtime.sendPoke(context.Background(), event, target, pokeSceneChat); err != nil {
			t.Fatalf("poke %s: %v", target, err)
		}
	}
	if _, err := runtime.sendPoke(context.Background(), event, "4", pokeSceneChat); !errors.Is(err, errPokeRateLimited) {
		t.Fatalf("session limit not enforced: %v", err)
	}
	if got := len(recordedCallsByAction(channel.callsSnapshot(), "group_poke")); got != pokeSendSessionLimit {
		t.Fatalf("group_poke calls = %d, want %d", got, pokeSendSessionLimit)
	}
}

func TestPokeFallsBackToSendPoke(t *testing.T) {
	channel := &pokeFallbackChannel{recordingChannel: &recordingChannel{}, failing: map[string]bool{"friend_poke": true}}
	runtime := pokeTestRuntime(channel)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "666", SelfID: "10000", Platform: PlatformOneBotV11}
	action, err := runtime.sendPoke(context.Background(), event, "666", pokeSceneBack)
	if err != nil || action != "send_poke" {
		t.Fatalf("action = %q err = %v", action, err)
	}
}

func TestPokeToolDocumentsTargetAndRateLimit(t *testing.T) {
	description := newDianaPokeTool(nil, MessageEvent{}).Description()
	for _, want := range []string{"当前发送者", "user_id", "不要重试"} {
		if !strings.Contains(description, want) {
			t.Fatalf("missing %q in %q", want, description)
		}
	}
	for _, want := range []string{"social", "poke", "user_id", "<silent"} {
		if !strings.Contains(pokeResponseOptions, want) {
			t.Fatalf("missing %q in %q", want, pokeResponseOptions)
		}
	}
}

// 主人在私聊里带 group_id 让机器人去那个群戳人：发到目标群，不受「当前消息里出现过」的限制；
// 别人这样带 group_id 直接拒绝。
func TestPokeToolOwnerTargetsAnotherGroup(t *testing.T) {
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000", Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, nil)
	private := MessageEvent{Kind: EventKindPrivate, UserID: "10001", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := newDianaPokeTool(runtime, private).Run(context.Background(), map[string]any{"group_id": "100200301", "user_id": "100200555"}); err != nil {
		t.Fatal(err)
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "group_poke")
	if len(calls) != 1 || stringFromAny(calls[0].params["group_id"]) != "100200301" || stringFromAny(calls[0].params["user_id"]) != "100200555" {
		t.Fatalf("group_poke calls = %#v", calls)
	}
	stranger := MessageEvent{Kind: EventKindPrivate, UserID: "100200999", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := newDianaPokeTool(runtime, stranger).Run(context.Background(), map[string]any{"group_id": "100200301", "user_id": "100200555"}); err == nil || !strings.Contains(err.Error(), "只有机器人主人能用") {
		t.Fatalf("non-owner err = %v", err)
	}
}
