// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	trailingMentionBotID   = "100200001"
	trailingMentionOwnerID = "100200002"
	trailingMentionGroupID = "100200100"
	trailingMentionMember  = "100200003"
	trailingMentionOtherID = "100200009"
)

var trailingMentionSeq atomic.Int32

func newTrailingMentionRuntime(t *testing.T, llmCalls *atomic.Int32) *Runtime {
	t.Helper()
	cfg := BotConfig{
		ID:         "onebot-trailing",
		Platform:   PlatformOneBotV11,
		Enabled:    true,
		BotAccount: trailingMentionBotID,
		OwnerID:    trailingMentionOwnerID,
	}
	rt := NewRuntime(cfg, &recordingChannel{}, newCommandPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		if llmCalls != nil {
			llmCalls.Add(1)
		}
		return &capturingLLMProvider{reply: "不应该调用"}, nil
	})
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	// 这组用例以群成员身份发指令，状态查询默认仅主人，先放开给所有人。
	openStatusCommandsToAll(t, rt.plugins)
	store := &testWritableGroupConfigStore{}
	if _, err := store.SaveGroupConfig(GroupConfig{GroupID: trailingMentionGroupID, Enabled: true, EnabledSet: true}, cfg); err != nil {
		t.Fatal(err)
	}
	rt.SetGroupConfigStore(store)
	return rt
}

func trailingMentionEvent(userID string, segments ...MessageSegment) MessageEvent {
	return MessageEvent{
		Kind:      EventKindGroup,
		Platform:  PlatformOneBotV11,
		ProfileID: "onebot-trailing",
		SelfID:    trailingMentionBotID,
		GroupID:   trailingMentionGroupID,
		UserID:    userID,
		MessageID: fmt.Sprintf("trailing-mention-%d", trailingMentionSeq.Add(1)),
		Time:      time.Now().Unix(),
		Segments:  segments,
	}
}

func textSeg(text string) MessageSegment {
	return MessageSegment{Type: "text", Data: map[string]string{"text": text}}
}

func atSeg(qq string) MessageSegment {
	return MessageSegment{Type: "at", Data: map[string]string{"qq": qq}}
}

// 「/status @机器人」：@ 写在指令后面也算点名本机，并且不算进参数；后置 @ 指向别人时
// 仍按没点名本机静默忽略，多机器人群里单独 /cmd 不抢答的规则不变。
func TestSlashCommandTrailingMentionAddressesSelf(t *testing.T) {
	rt := newTrailingMentionRuntime(t, nil)
	tests := []struct {
		name      string
		event     MessageEvent
		addressed bool
		args      string
	}{
		{name: "trailing self at", event: trailingMentionEvent(trailingMentionMember, textSeg("/status "), atSeg(trailingMentionBotID)), addressed: true},
		{name: "trailing self at without space", event: trailingMentionEvent(trailingMentionMember, textSeg("/status"), atSeg(trailingMentionBotID)), addressed: true},
		{name: "leading self at still works", event: trailingMentionEvent(trailingMentionMember, atSeg(trailingMentionBotID), textSeg(" /status")), addressed: true},
		{name: "args keep text around trailing self at", event: trailingMentionEvent(trailingMentionOwnerID, textSeg("/task cancel all "), atSeg(trailingMentionBotID)), addressed: true, args: "cancel all"},
		{name: "trailing other at", event: trailingMentionEvent(trailingMentionMember, textSeg("/status "), atSeg(trailingMentionOtherID))},
		{name: "bare command in group", event: trailingMentionEvent(trailingMentionMember, textSeg("/status"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, addressed, registered := rt.inspectSlashControlCommand(tt.event, "")
			if !registered {
				t.Fatalf("command not recognised: %+v", tt.event.Segments)
			}
			if addressed != tt.addressed {
				t.Fatalf("addressedSelf = %v, want %v", addressed, tt.addressed)
			}
			if tt.addressed && parsed.args != tt.args {
				t.Fatalf("args = %q, want %q", parsed.args, tt.args)
			}
			if ignored := rt.isIgnoredSlashCommand(tt.event, ""); ignored == tt.addressed {
				t.Fatalf("isIgnoredSlashCommand = %v, want %v", ignored, !tt.addressed)
			}
		})
	}
}

// Telegram 这类平台的 @ 写在正文里，没有单独的 at 段。
func TestSlashCommandTrailingUsernameMention(t *testing.T) {
	rt := newTrailingMentionRuntime(t, nil)
	event := func(text string) MessageEvent {
		ev := trailingMentionEvent(trailingMentionMember, textSeg(text))
		ev.SelfUsername = "diana_test_bot"
		return ev
	}
	if parsed, addressed, _ := rt.inspectSlashControlCommand(event("/status @diana_test_bot"), ""); !addressed || parsed.args != "" {
		t.Fatalf("/status @self: addressed=%v args=%q", addressed, parsed.args)
	}
	if parsed, addressed, _ := rt.inspectSlashControlCommand(event("/task cancel all @Diana_Test_Bot"), ""); !addressed || parsed.args != "cancel all" {
		t.Fatalf("/task … @self: addressed=%v args=%q", addressed, parsed.args)
	}
	if !rt.isIgnoredSlashCommand(event("/status @other_test_bot"), "") {
		t.Fatal("/status @other_bot must stay ignored")
	}
}

// 走完整入站链路：「/status @机器人」直接回状态，不经过模型。
func TestSlashStatusTrailingMentionRepliesThroughHandleEvent(t *testing.T) {
	var llmCalls atomic.Int32
	rt := newTrailingMentionRuntime(t, &llmCalls)
	channel := rt.channel.(*recordingChannel)
	ev := trailingMentionEvent(trailingMentionMember, textSeg("/status "), atSeg(trailingMentionBotID))
	if err := rt.HandleEvent(context.Background(), ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	waitForCondition(t, time.Second, func() bool { return len(channel.sentSnapshot()) > 0 })
	sent := channel.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "Diana 状态") || strings.Contains(sent[0].Text, "用法") {
		t.Fatalf("sent = %+v", sent)
	}
	if got := llmCalls.Load(); got != 0 {
		t.Fatalf("/status 不该经过模型，llm calls = %d", got)
	}
}

// #diana 同理：@ 本机写在口令前后都认，@ 别人不认。
func TestStatusPhraseAcceptsSelfMentionEitherSide(t *testing.T) {
	telegram := func(text string) MessageEvent {
		ev := trailingMentionEvent(trailingMentionMember, textSeg(text))
		ev.SelfUsername = "diana_test_bot"
		return ev
	}
	tests := []struct {
		name   string
		event  MessageEvent
		active bool
	}{
		{name: "bare", event: trailingMentionEvent(trailingMentionMember, textSeg("#diana")), active: true},
		{name: "trailing self at", event: trailingMentionEvent(trailingMentionMember, textSeg("#diana "), atSeg(trailingMentionBotID)), active: true},
		{name: "leading self at", event: trailingMentionEvent(trailingMentionMember, atSeg(trailingMentionBotID), textSeg(" #diana")), active: true},
		{name: "trailing self username", event: telegram("#diana @diana_test_bot"), active: true},
		{name: "trailing other at", event: trailingMentionEvent(trailingMentionMember, textSeg("#diana "), atSeg(trailingMentionOtherID))},
		{name: "trailing other username", event: telegram("#diana @other_test_bot")},
		{name: "phrase inside sentence", event: trailingMentionEvent(trailingMentionMember, textSeg("#diana 怎么样了 "), atSeg(trailingMentionBotID))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 每个用例一台新机器人：同一群的状态卡片有冷却。
			rt := newTrailingMentionRuntime(t, nil)
			text := PlainText(tt.event.Segments)
			if got := rt.phraseCommandActive(tt.event, text); got != tt.active {
				t.Fatalf("statusCommandActive = %v, want %v", got, tt.active)
			}
			reply, handled := rt.replyPhraseCommand(context.Background(), tt.event, rt.cleanInput(tt.event, text))
			if handled != tt.active || (handled && !strings.Contains(reply, "Diana 状态")) {
				t.Fatalf("replyStatusCommand reply=%q handled=%v", reply, handled)
			}
		})
	}
}
