// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// newCommandPluginManager 装上提供 /status、/new 等指令和 #diana 的插件。这两个插件不带
// Agent 工具，不改变提示词；要 /recall、/remove 的测试自己把对应插件传进来。
func newCommandPluginManager(extra ...Plugin) *PluginManager {
	return NewPluginManager(append([]Plugin{NewSessionCommandsPlugin(), NewStatusCommandPlugin()}, extra...)...)
}

func newChatCommandRuntime(t *testing.T) *Runtime {
	t.Helper()
	cfg := BotConfig{
		ID:         "onebot-commands",
		Platform:   PlatformOneBotV11,
		Enabled:    true,
		BotAccount: trailingMentionBotID,
		OwnerID:    trailingMentionOwnerID,
	}
	manager := NewPluginManager(NewSessionCommandsPlugin(), NewStatusCommandPlugin(), NewPlatformInterfacePlugin(), NewStickerPlugin())
	rt := NewRuntime(cfg, &recordingChannel{}, manager, nil, nil, nil, nil)
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	store := &testWritableGroupConfigStore{}
	if _, err := store.SaveGroupConfig(GroupConfig{GroupID: trailingMentionGroupID, Enabled: true, EnabledSet: true}, cfg); err != nil {
		t.Fatal(err)
	}
	rt.SetGroupConfigStore(store)
	return rt
}

func ownerCommandEvent(text string) MessageEvent {
	ev := trailingMentionEvent(trailingMentionOwnerID, atSeg(trailingMentionBotID), textSeg(" "+text))
	ev.ProfileID = "onebot-commands"
	return ev
}

// 内置插件声明的指令都要有实现，斜杠指令名也不能撞车：撞了只有一个插件能接到。
func TestBuiltInPluginCommandsAreUniqueAndImplemented(t *testing.T) {
	manager := NewDefaultPluginManager()
	seen := map[string]string{}
	for name := range coreSlashCommands {
		seen[PluginCommandSlash+":"+name] = "core"
	}
	for _, state := range manager.List() {
		if len(state.Manifest.Commands) == 0 {
			continue
		}
		plugin := manager.catalog[state.Manifest.ID]
		if _, ok := plugin.(ChatCommandPlugin); !ok {
			t.Fatalf("%s 声明了指令却没有实现 ChatCommandPlugin", state.Manifest.ID)
		}
		for _, spec := range state.Manifest.Commands {
			if spec.Kind != PluginCommandSlash && spec.Kind != PluginCommandPhrase {
				t.Fatalf("%s 的指令 %q 类型 %q 不认识", state.Manifest.ID, spec.Name, spec.Kind)
			}
			if spec.Kind == PluginCommandSlash && (spec.Name != strings.ToLower(spec.Name) || strings.HasPrefix(spec.Name, "/")) {
				t.Fatalf("%s 的斜杠指令名 %q 要小写且不带斜杠", state.Manifest.ID, spec.Name)
			}
			if strings.TrimSpace(spec.Usage) == "" || strings.TrimSpace(spec.Description) == "" {
				t.Fatalf("%s 的指令 %q 缺用法或说明", state.Manifest.ID, spec.Name)
			}
			key := spec.Kind + ":" + spec.Name
			if owner, dup := seen[key]; dup {
				t.Fatalf("指令 %q 同时由 %s 和 %s 提供", spec.Name, owner, state.Manifest.ID)
			}
			seen[key] = state.Manifest.ID
		}
	}
	for _, want := range []string{"status", "new", "stop", "compact", "box", "task", "model", "recall", "remove"} {
		if _, ok := seen[PluginCommandSlash+":"+want]; !ok {
			t.Fatalf("默认插件里没有提供 /%s", want)
		}
	}
	if _, ok := seen[PluginCommandPhrase+":"+statusCommandTrigger]; !ok {
		t.Fatal("默认插件里没有提供 #diana")
	}
	// 查状态的两条指令在同一个插件里，一个开关管两条。
	if seen[PluginCommandSlash+":status"] != statusCommandPluginID || seen[PluginCommandPhrase+":"+statusCommandTrigger] != statusCommandPluginID {
		t.Fatalf("/status 和 #diana 应当都由状态查询插件提供：%v", seen)
	}
}

// 默认开启：升级上来的机器人 /status 这些指令照旧能用。
func TestSessionCommandsPluginDefaultsToEnabled(t *testing.T) {
	manager := NewDefaultPluginManager()
	manager.Restore(map[string]PersistedPluginState{})
	state, ok := pluginStateByID(manager.List(), sessionCommandsPluginID)
	if !ok || !state.Installed || !state.Enabled || state.Manifest.DefaultDisabled {
		t.Fatalf("会话指令插件应当默认装好并开启：%+v", state)
	}
}

// 插件关掉后它的指令就不存在：不执行、也不当成「没点名本机的指令」静默吞掉，
// 消息照常当普通聊天走；/help 里也不再列出来。
func TestDisabledPluginRemovesItsCommands(t *testing.T) {
	rt := newChatCommandRuntime(t)
	help := func() string {
		reply, handled := rt.handleSlashControlCommand(context.Background(), ownerCommandEvent("/help"), "")
		if !handled {
			t.Fatal("/help 应当始终由核心处理")
		}
		return reply
	}
	before := help()
	for _, want := range []string{"/status", "/new", "/recall", "/remove", "#diana", "/bind"} {
		if !strings.Contains(before, want) {
			t.Fatalf("/help 缺少 %s：\n%s", want, before)
		}
	}

	if _, err := rt.plugins.SetEnabledForProfile(sessionCommandsPluginID, "onebot-commands", false); err != nil {
		t.Fatal(err)
	}
	newSession := ownerCommandEvent("/new")
	if rt.isSlashControlCommand(newSession, "") || rt.isIgnoredSlashCommand(newSession, "") {
		t.Fatal("会话指令插件关掉后 /new 应当当普通消息处理")
	}
	if reply, handled := rt.handleSlashControlCommand(context.Background(), newSession, ""); handled {
		t.Fatalf("插件关掉后 /new 不该被接管：%q", reply)
	}
	after := help()
	for _, gone := range []string{"/new", "/compact", "/model"} {
		if strings.Contains(after, gone) {
			t.Fatalf("插件关掉后 /help 还列着 %s：\n%s", gone, after)
		}
	}
	// /status 和 #diana 在状态查询插件里，不跟着会话指令走。
	for _, kept := range []string{"/status", "#diana", "/recall"} {
		if !strings.Contains(after, kept) {
			t.Fatalf("别的插件的指令 %s 不受影响：\n%s", kept, after)
		}
	}

	if _, err := rt.plugins.SetEnabledForProfile(statusCommandPluginID, "onebot-commands", false); err != nil {
		t.Fatal(err)
	}
	if rt.isSlashControlCommand(ownerCommandEvent("/status"), "") {
		t.Fatal("状态查询插件关掉后 /status 应当当普通消息处理")
	}
	phrase := ownerCommandEvent("#diana")
	if rt.phraseCommandActive(phrase, "#diana") {
		t.Fatal("状态查询插件关掉后 #diana 应当当普通消息处理")
	}

	if _, err := rt.plugins.SetEnabledForProfile(platformInterfacePluginID, "onebot-commands", false); err != nil {
		t.Fatal(err)
	}
	if rt.isSlashControlCommand(ownerCommandEvent("/recall"), "") {
		t.Fatal("平台接口插件关掉后 /recall 应当当普通消息处理")
	}
}

// 普通成员发仅限管理的指令回权限不足，权限检查由核心按清单统一做。
func TestPluginCommandAccessFromManifest(t *testing.T) {
	rt := newChatCommandRuntime(t)
	member := trailingMentionEvent(trailingMentionMember, atSeg(trailingMentionBotID), textSeg(" /new"))
	member.ProfileID = "onebot-commands"
	reply, handled := rt.handleSlashControlCommand(context.Background(), member, "")
	if !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("member /new reply=%q handled=%v", reply, handled)
	}
	member = trailingMentionEvent(trailingMentionMember, atSeg(trailingMentionBotID), textSeg(" /status"))
	member.ProfileID = "onebot-commands"
	// /status 的可用范围由插件设置决定：默认仅主人和管理员，放开后群成员也能用。
	reply, handled = rt.handleSlashControlCommand(context.Background(), member, "")
	if !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("default member /status reply=%q handled=%v", reply, handled)
	}
	openStatusCommandsToAll(t, rt.plugins)
	member.MessageID += "-again"
	reply, handled = rt.handleSlashControlCommand(context.Background(), member, "")
	if !handled || !strings.Contains(reply, "Diana 状态") {
		t.Fatalf("member /status reply=%q handled=%v", reply, handled)
	}
}
