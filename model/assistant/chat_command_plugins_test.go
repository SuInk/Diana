// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// newCommandPluginManager 装上提供 /status、/new 等指令和 #diana 的插件。这个插件不带
// Agent 工具，不改变提示词；要 /recall、/remove 的测试自己把对应插件传进来。
func newCommandPluginManager(extra ...Plugin) *PluginManager {
	return NewPluginManager(append([]Plugin{NewSessionCommandsPlugin()}, extra...)...)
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
	manager := NewPluginManager(NewSessionCommandsPlugin(), NewPlatformInterfacePlugin(), NewStickerPlugin())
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
	// 会话和查状态的指令在同一个插件里，一个开关管全部。
	for _, key := range []string{PluginCommandSlash + ":status", PluginCommandSlash + ":new", PluginCommandPhrase + ":" + statusCommandTrigger} {
		if seen[key] != sessionCommandsPluginID {
			t.Fatalf("%s 应当由会话指令插件提供：%v", key, seen)
		}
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
	for _, gone := range []string{"/new", "/compact", "/model", "/status", "#diana"} {
		if strings.Contains(after, gone) {
			t.Fatalf("插件关掉后 /help 还列着 %s：\n%s", gone, after)
		}
	}
	if !strings.Contains(after, "/recall") {
		t.Fatalf("别的插件的指令 /recall 不受影响：\n%s", after)
	}
	if rt.isSlashControlCommand(ownerCommandEvent("/status"), "") {
		t.Fatal("会话指令插件关掉后 /status 应当当普通消息处理")
	}
	phrase := ownerCommandEvent("#diana")
	if rt.phraseCommandActive(phrase, "#diana") {
		t.Fatal("会话指令插件关掉后 #diana 应当当普通消息处理")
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

// 平台接口、表情包发送、会话指令各有「可用范围」下拉框，默认值保持升级前的行为。会话指令
// 里查状态和管会话分两个下拉框；/model 会换模型、/box reset 会清工作区，没有下拉框，始终只给主人和管理员。
func TestPluginCommandAudienceDropdowns(t *testing.T) {
	rt := newChatCommandRuntime(t)
	member := func(text string) MessageEvent {
		ev := trailingMentionEvent(trailingMentionMember, atSeg(trailingMentionBotID), textSeg(" "+text))
		ev.ProfileID = "onebot-commands"
		return ev
	}
	allowed := func(text, name string) bool {
		binding, ok := rt.slashCommand(member(text), name)
		if !ok {
			t.Fatalf("%s 没有注册", text)
		}
		return rt.commandMemberAllowed(member(text), binding)
	}
	for _, tt := range []struct {
		plugin string
		cmds   []string
		def    bool
	}{
		{platformInterfacePluginID, []string{"recall"}, true},
		{stickerPluginID, []string{"remove"}, false},
		{sessionCommandsPluginID, []string{"status"}, false},
	} {
		for _, name := range tt.cmds {
			if got := allowed("/"+name, name); got != tt.def {
				t.Fatalf("%s /%s 默认 member allowed=%v, want %v", tt.plugin, name, got, tt.def)
			}
		}
		flipped := CommandAudienceAll
		if tt.def {
			flipped = CommandAudienceManagers
		}
		if _, err := rt.plugins.UpdateSettings(tt.plugin, map[string]any{commandAudienceSettingKey: flipped}); err != nil {
			t.Fatal(err)
		}
		for _, name := range tt.cmds {
			if got := allowed("/"+name, name); got == tt.def {
				t.Fatalf("%s 改成 %s 后 /%s member allowed=%v", tt.plugin, flipped, name, got)
			}
		}
	}
	// 放开查状态不连带放开管会话。
	sessionCmds := []string{"new", "stop", "compact", "task"}
	for _, name := range append(sessionCmds, "box", "model") {
		if allowed("/"+name, name) {
			t.Fatalf("会话指令 /%s 默认应当仅限主人和管理员", name)
		}
	}
	if _, err := rt.plugins.UpdateSettings(sessionCommandsPluginID, map[string]any{sessionCommandAudienceSetting: CommandAudienceAll}); err != nil {
		t.Fatal(err)
	}
	for _, name := range sessionCmds {
		if !allowed("/"+name, name) {
			t.Fatalf("会话管理放开给所有人后 /%s 群成员应当可用", name)
		}
	}
	for _, name := range []string{"box", "model"} {
		if allowed("/"+name, name) {
			t.Fatalf("/%s 应当始终仅限主人和管理员", name)
		}
	}
	reply, handled := rt.handleSlashControlCommand(context.Background(), member("/stop"), "")
	if !handled || strings.Contains(reply, "权限不足") {
		t.Fatalf("放开后 member /stop reply=%q handled=%v", reply, handled)
	}
	reply, handled = rt.handleSlashControlCommand(context.Background(), member("/model"), "")
	if !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("member /model reply=%q handled=%v", reply, handled)
	}
	reply, handled = rt.handleSlashControlCommand(context.Background(), member("/recall"), "")
	if !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("收回后 member /recall reply=%q handled=%v", reply, handled)
	}
}
