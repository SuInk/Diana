package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestPluginProfileSwitchIsolationAndRestore(t *testing.T) {
	m := NewDefaultPluginManager()
	id := sessionCommandsPluginID
	if _, err := m.SetEnabledForProfile(id, "qq-a", false); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"qq-a", "qq-b", "tg", ""} {
		if got := m.EnabledWithOverrides(id, m.ProfileOverrides(profile)); got != (profile != "qq-a") {
			t.Fatalf("profile %q enabled = %v", profile, got)
		}
	}
	data, err := json.Marshal(m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]PersistedPluginState
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	restored := NewDefaultPluginManager()
	restored.Restore(saved)
	saved[id].ProfileEnabled["qq-a"] = true
	if restored.EnabledWithOverrides(id, restored.ProfileOverrides("qq-a")) || !restored.Enabled(id) {
		t.Fatal("restore lost isolation or retained a mutable input map")
	}
	snapshot := restored.Snapshot()
	if _, err := restored.SetEnabledForProfile(id, "qq-a", true); err != nil {
		t.Fatal(err)
	}
	if snapshot[id].ProfileEnabled["qq-a"] {
		t.Fatal("updating profile mutated a persistence snapshot")
	}
	if _, err := restored.SetEnabledForProfile(messageHistoryPluginID, "qq-a", false); !errors.Is(err, ErrInternalPluginDisable) {
		t.Fatalf("internal plugin disable: %v", err)
	}
}

func TestRuntimePluginSwitchUsesEventProfileAndGroupOverride(t *testing.T) {
	m := NewDefaultPluginManager()
	r := NewRuntime(BotConfig{ID: "qq-a"}, nilChannel{}, m, nil, nil, nil, nil)
	// Enabled 要显式写：零值是「停用」，而停用的档案现在所有插件一律按停用算。
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{
		{ID: "qq-a", Platform: PlatformOneBotV11, Enabled: true},
		{ID: "qq-b", Platform: PlatformOneBotV11, Enabled: true},
		{ID: "tg", Platform: PlatformTelegram, Enabled: true},
	}})
	openStatusCommandsToAll(t, m)
	if _, err := m.SetEnabledForProfile(sessionCommandsPluginID, "qq-a", false); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"qq-a", "qq-b", "tg", ""} {
		for _, kind := range []EventKind{EventKindPrivate, EventKindGroup} {
			event := MessageEvent{ProfileID: profile, Kind: kind, GroupID: "same-group"}
			_, _, enabled := r.pluginWithSettingsForEvent(sessionCommandsPluginID, event)
			// 多台机器人时，没带机器人 ID 的事件不继承任何一台的插件开关。
			if enabled != (profile != "qq-a") {
				t.Fatalf("profile %q kind %q enabled = %v", profile, kind, enabled)
			}
			if got := r.phraseCommandActive(event, "#diana"); got != enabled {
				t.Fatalf("profile %q direct trigger = %v", profile, got)
			}
			if _, handled := r.replyPhraseCommand(context.Background(), event, "#diana"); handled != enabled {
				t.Fatalf("profile %q dispatch handled=%v", profile, handled)
			}
		}
	}
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"same-group": {GroupID: "same-group", PluginOverrides: map[string]bool{sessionCommandsPluginID: true}},
	}})
	_, _, enabled := r.pluginWithSettingsForEvent(sessionCommandsPluginID, MessageEvent{ProfileID: "qq-a", Kind: EventKindGroup, GroupID: "same-group"})
	if !enabled {
		t.Fatal("group override must take precedence over the profile")
	}
}

func TestPluginProfileSwitchFiltersAgentTools(t *testing.T) {
	m := NewPluginManager(&echoAgentToolPlugin{tool: &echoAgentTool{}})
	r := NewRuntime(BotConfig{ID: "qq"}, nilChannel{}, m, nil, nil, nil, nil)
	if _, err := m.SetEnabledForProfile("test.echo-tool", "qq", false); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"qq", "tg"} {
		tools, err := m.AgentToolsWithOverrides(r.pluginOverridesForEvent(MessageEvent{ProfileID: profile}))
		if err != nil || (len(tools) > 0) != (profile == "tg") {
			t.Fatalf("profile %q tools=%v err=%v", profile, tools, err)
		}
	}
}
