// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

// 状态查询并进会话指令：原来存在旧 ID 下的设置照样生效，任一边开着就开。
func TestRestoreFoldsLegacyStatusCommandState(t *testing.T) {
	manager := NewPluginManager(NewSessionCommandsPlugin())
	manager.Restore(map[string]PersistedPluginState{
		legacyStatusCommandPluginID: {
			Installed:       true,
			ProfileEnabled:  map[string]bool{"qq": false, "tg": true},
			Settings:        map[string]any{commandAudienceSettingKey: CommandAudienceAll, statusCommandPhraseSetting: "#小D"},
			ProfileSettings: map[string]map[string]any{"qq": {statusCommandCooldownSetting: 30}},
		},
		sessionCommandsPluginID: {
			Installed:      true,
			ProfileEnabled: map[string]bool{"qq": true, "tg": false, "wx": false},
		},
	})
	overrides := func(profile string) bool {
		return manager.EnabledWithOverrides(sessionCommandsPluginID, manager.ProfileOverrides(profile))
	}
	if !overrides("qq") || !overrides("tg") {
		t.Fatal("任一边开着，合并后应当开着")
	}
	// wx 上关了会话指令，但状态查询没存过开关、按默认开着。
	if !overrides("wx") {
		t.Fatal("只关了会话指令、状态查询默认开着时，合并后应当开着")
	}
	snapshot := manager.Snapshot()
	if _, ok := snapshot[legacyStatusCommandPluginID]; ok {
		t.Fatal("快照里不该再有旧 ID")
	}
	saved := snapshot[sessionCommandsPluginID]
	if saved.Settings[commandAudienceSettingKey] != CommandAudienceAll || saved.Settings[statusCommandPhraseSetting] != "#小D" {
		t.Fatalf("旧设置没有搬过来：%v", saved.Settings)
	}
	if got := saved.ProfileSettings["qq"][statusCommandCooldownSetting]; got == nil {
		t.Fatalf("旧的逐台设置没有搬过来：%v", saved.ProfileSettings)
	}
}

// 群里单独设过会话指令的开关以它为准，残留的旧开关不能把它又打开。
func TestGroupConfigFoldsLegacyStatusCommandOverrides(t *testing.T) {
	cfg := GroupConfig{
		PluginOverrides:        map[string]bool{legacyStatusCommandPluginID: true},
		PluginSettingOverrides: PluginSettingOverrides{legacyStatusCommandPluginID: {statusCommandCooldownSetting: 0}},
	}.WithDefaults("g", BotConfig{})
	if enabled, ok := cfg.PluginOverrides[sessionCommandsPluginID]; !ok || !enabled {
		t.Fatalf("群里强开的状态查询应当搬成会话指令：%v", cfg.PluginOverrides)
	}
	if _, ok := cfg.PluginOverrides[legacyStatusCommandPluginID]; ok {
		t.Fatal("旧 ID 应当摘掉")
	}
	if cfg.PluginSettingOverrides[sessionCommandsPluginID][statusCommandCooldownSetting] != 0 {
		t.Fatalf("群设置没有搬过来：%v", cfg.PluginSettingOverrides)
	}

	cfg = GroupConfig{PluginOverrides: map[string]bool{legacyStatusCommandPluginID: true, sessionCommandsPluginID: false}}.WithDefaults("g", BotConfig{})
	if cfg.PluginOverrides[sessionCommandsPluginID] {
		t.Fatal("群里关掉的会话指令不能被旧开关打开")
	}
	cfg = GroupConfig{PluginOverrides: map[string]bool{legacyStatusCommandPluginID: false}}.WithDefaults("g", BotConfig{})
	if _, ok := cfg.PluginOverrides[sessionCommandsPluginID]; ok {
		t.Fatal("群里关掉 #diana 不该连带关掉会话指令")
	}
}
