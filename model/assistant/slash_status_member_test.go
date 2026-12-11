// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func newSlashStatusMemberRuntime(t *testing.T, botEnabled, groupEnabled *bool) *Runtime {
	t.Helper()
	cfg := BotConfig{
		ID:                    "onebot-diana",
		Platform:              PlatformOneBotV11,
		Enabled:               true,
		BotAccount:            "10000",
		OwnerID:               "10001",
		AdminIDs:              []string{"10002"},
		MemberCommandsEnabled: botEnabled,
		ModelRoles: map[string]ModelRole{
			llm.GroupChat: {ProfileID: "secret-prof", Model: "k3"},
		},
	}
	llmStore := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{{
		ID:    "secret-prof",
		Name:  "公司内部key",
		Group: "kimi",
		Config: llm.ProviderConfig{
			Provider:            llm.ProviderOpenAICompatible,
			Model:               "k3",
			ContextWindowTokens: 128000,
			MaxContextTokens:    128000,
		},
	}}}}
	rt := NewRuntime(cfg, &recordingChannel{}, newCommandPluginManager(NewPlatformInterfacePlugin()), llmStore, nil, nil, nil)
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	// 这里测的是成员指令开关和裁剪版，状态查询的可用范围先放开给所有人。
	openStatusCommandsToAll(t, rt.plugins)
	store := &testWritableGroupConfigStore{}
	if _, err := store.SaveGroupConfig(GroupConfig{
		GroupID:               "20000",
		Enabled:               true,
		EnabledSet:            true,
		MemberCommandsEnabled: groupEnabled,
	}, cfg); err != nil {
		t.Fatal(err)
	}
	rt.SetGroupConfigStore(store)
	return rt
}

var slashStatusMessageSeq int

func groupSlashEvent(userID, command string) MessageEvent {
	slashStatusMessageSeq++
	return MessageEvent{
		Kind:      EventKindGroup,
		Platform:  PlatformOneBotV11,
		ProfileID: "onebot-diana",
		SelfID:    "10000",
		GroupID:   "20000",
		UserID:    userID,
		MessageID: fmt.Sprintf("status-member-%d", slashStatusMessageSeq),
		Time:      time.Now().Unix(),
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10000"}},
			{Type: "text", Data: map[string]string{"text": " " + command}},
		},
	}
}

func runGroupSlash(t *testing.T, rt *Runtime, userID, command string) string {
	t.Helper()
	reply, handled := rt.handleSlashControlCommand(context.Background(), groupSlashEvent(userID, command), "")
	if !handled {
		t.Fatalf("%s from %s not handled", command, userID)
	}
	return reply
}

func runGroupSlashStatus(t *testing.T, rt *Runtime, userID string) string {
	t.Helper()
	return runGroupSlash(t, rt, userID, "/status")
}

func TestSlashStatusMemberSeesRedactedStatus(t *testing.T) {
	rt := newSlashStatusMemberRuntime(t, nil, nil)

	member := runGroupSlashStatus(t, rt, "30000")
	for _, want := range []string{"Diana 状态", "当前模型：k3（本会话尚无请求）", "上下文占用：", "本会话上下文消息："} {
		if !strings.Contains(member, want) {
			t.Fatalf("member /status missing %q:\n%s", want, member)
		}
	}
	for _, hidden := range []string{"公司内部key", "活跃回复协程", "权限不足"} {
		if strings.Contains(member, hidden) {
			t.Fatalf("member /status must not contain %q:\n%s", hidden, member)
		}
	}
	// 开关开着时，其它管理指令对普通成员照旧回权限不足。
	if denied := runGroupSlash(t, rt, "30000", "/new"); denied != "权限不足：此操作仅限主人或管理员。" {
		t.Fatalf("member /new reply = %q", denied)
	}

	for _, manager := range []string{"10001", "10002"} {
		full := runGroupSlashStatus(t, rt, manager)
		for _, want := range []string{"当前模型：公司内部key / k3", "活跃回复协程："} {
			if !strings.Contains(full, want) {
				t.Fatalf("manager %s /status missing %q:\n%s", manager, want, full)
			}
		}
	}
}

func TestMemberSlashCommandsToggle(t *testing.T) {
	enabled, disabled := true, false
	tests := []struct {
		name  string
		bot   *bool
		group *bool
		allow bool
	}{
		{name: "default on", allow: true},
		{name: "bot off", bot: &disabled, allow: false},
		{name: "group off overrides bot on", bot: &enabled, group: &disabled, allow: false},
		{name: "group on overrides bot off", bot: &disabled, group: &enabled, allow: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newSlashStatusMemberRuntime(t, tt.bot, tt.group)
			member := runGroupSlashStatus(t, rt, "30000")
			if got := strings.Contains(member, "Diana 状态"); got != tt.allow {
				t.Fatalf("member allowed=%v, want %v:\n%s", got, tt.allow, member)
			}
			if !tt.allow {
				// 关掉后普通成员的任何指令都当没看见，连权限不足也不回。
				for _, command := range []string{"/status", "/new", "/help", "/recall"} {
					if reply := runGroupSlash(t, rt, "30000", command); reply != "" {
						t.Fatalf("member %s should be silently ignored, got %q", command, reply)
					}
				}
			}
			// 开关只管普通成员：主人和管理员始终能看完整版。
			for _, manager := range []string{"10001", "10002"} {
				if full := runGroupSlashStatus(t, rt, manager); !strings.Contains(full, "活跃回复协程：") {
					t.Fatalf("manager %s should always see full /status:\n%s", manager, full)
				}
			}
		})
	}
}

// 走完整入站链路：关掉后普通成员的指令不回复、不进上下文，像没看见一样。
func TestMemberSlashCommandsDisabledIgnoredThroughHandleEvent(t *testing.T) {
	disabled := false
	rt := newSlashStatusMemberRuntime(t, &disabled, nil)
	channel := rt.channel.(*recordingChannel)
	ev := groupSlashEvent("30000", "/status")
	if !rt.isIgnoredSlashCommand(ev, "") {
		t.Fatal("member /status should be ignored when member slash commands are disabled")
	}
	if err := rt.HandleEvent(context.Background(), ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("ignored member command must not reply, sent=%+v", sent)
	}
	if history := rt.contextHistory(ev); len(history) != 0 {
		t.Fatalf("ignored member command must not enter context, history=%+v", history)
	}
	if rt.isIgnoredSlashCommand(groupSlashEvent("10002", "/status"), "") {
		t.Fatal("admin /status must not be ignored")
	}
}

// #diana 口令跟着同一个开关走：关掉后对普通成员按插件关闭算，主人和管理员照旧能用。
func TestMemberCommandsDisabledTurnsOffStatusPhraseForMembers(t *testing.T) {
	disabled := false
	for _, tt := range []struct {
		name       string
		bot        *bool
		memberSees bool
	}{
		{name: "default on", memberSees: true},
		{name: "off", bot: &disabled, memberSees: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt := newSlashStatusMemberRuntime(t, tt.bot, nil)
			phrase := func(userID string) MessageEvent {
				ev := groupSlashEvent(userID, "#diana")
				ev.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "#diana"}}}
				return ev
			}
			if got := rt.phraseCommandActive(phrase("30000"), "#diana"); got != tt.memberSees {
				t.Fatalf("member #diana active=%v, want %v", got, tt.memberSees)
			}
			if got := rt.shouldHandlePlugin(phrase("30000"), "#diana"); got != tt.memberSees {
				t.Fatalf("member #diana wakes bot=%v, want %v", got, tt.memberSees)
			}
			if reply, handled := rt.replyPhraseCommand(context.Background(), phrase("30000"), "#diana"); handled != tt.memberSees || (handled && !strings.Contains(reply, "Diana 状态")) {
				t.Fatalf("member #diana reply=%q handled=%v", reply, handled)
			}
			for _, manager := range []string{"10001", "10002"} {
				if !rt.phraseCommandActive(phrase(manager), "#diana") {
					t.Fatalf("manager %s should always be able to use #diana", manager)
				}
			}
		})
	}
}
