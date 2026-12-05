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
		ID:                         "onebot-diana",
		Platform:                   PlatformOneBotV11,
		Enabled:                    true,
		BotAccount:                 "10000",
		OwnerID:                    "10001",
		AdminIDs:                   []string{"10002"},
		StatusCommandMemberEnabled: botEnabled,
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
	rt := NewRuntime(cfg, &recordingChannel{}, NewPluginManager(), llmStore, nil, nil, nil)
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	store := &testWritableGroupConfigStore{}
	if _, err := store.SaveGroupConfig(GroupConfig{
		GroupID:                    "20000",
		Enabled:                    true,
		EnabledSet:                 true,
		StatusCommandMemberEnabled: groupEnabled,
	}, cfg); err != nil {
		t.Fatal(err)
	}
	rt.SetGroupConfigStore(store)
	return rt
}

var slashStatusMessageSeq int

func runGroupSlashStatus(t *testing.T, rt *Runtime, userID string) string {
	t.Helper()
	slashStatusMessageSeq++
	ev := MessageEvent{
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
			{Type: "text", Data: map[string]string{"text": " /status"}},
		},
	}
	reply, handled := rt.handleSlashControlCommand(context.Background(), ev, "")
	if !handled {
		t.Fatalf("/status from %s not handled", userID)
	}
	return reply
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

	for _, manager := range []string{"10001", "10002"} {
		full := runGroupSlashStatus(t, rt, manager)
		for _, want := range []string{"当前模型：公司内部key / k3", "活跃回复协程："} {
			if !strings.Contains(full, want) {
				t.Fatalf("manager %s /status missing %q:\n%s", manager, want, full)
			}
		}
	}
}

func TestSlashStatusMemberToggle(t *testing.T) {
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
			if !tt.allow && member != "权限不足：此操作仅限主人或管理员。" {
				t.Fatalf("disabled member reply = %q", member)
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
