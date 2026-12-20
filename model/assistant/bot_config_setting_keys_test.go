// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestBotConfigSchemaMovesSettingsIntoFields(t *testing.T) {
	schema := (&dianaBotConfigTool{}).InputSchema()
	props := schema["properties"].(map[string]any)
	for _, key := range []string{"desire_level", "proactive_mode", "welcome_enabled", "behavior", "group_settings"} {
		if _, ok := props[key]; ok {
			t.Fatalf("%s should be written inside fields, not listed in the schema", key)
		}
	}
	for _, key := range []string{"operation", "fields", "list_fields", "plugin_settings", "clear_group_overrides"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema lost %s", key)
		}
	}
	raw, _ := json.Marshal(schema)
	if n := len([]rune(string(raw))); n > 3000 {
		t.Fatalf("bot_config schema still %d runes", n)
	}
}

func TestLiftBotConfigSettingKeys(t *testing.T) {
	input := map[string]any{"operation": "update", "fields": map[string]any{
		"desire_level": "low", "reply_line_split_enabled": false, "group_settings": map[string]any{"enabled": true}, "persona_name": "x",
	}}
	out, err := liftBotConfigSettingKeys(input)
	if err != nil {
		t.Fatal(err)
	}
	if out["desire_level"] != "low" || out["group_settings"] == nil {
		t.Fatalf("setting keys not lifted: %v", out)
	}
	if behavior, _ := out["behavior"].(map[string]any); behavior["reply_line_split_enabled"] != false {
		t.Fatalf("flat behavior key not collected: %v", out)
	}
	if fields, _ := out["fields"].(map[string]any); len(fields) != 1 || fields["persona_name"] != "x" {
		t.Fatalf("other config keys should stay in fields: %v", out)
	}
	if _, ok := input["desire_level"]; ok {
		t.Fatal("caller input mutated")
	}
	if _, err := liftBotConfigSettingKeys(map[string]any{"desire_level": "off", "fields": map[string]any{"desire_level": "low"}}); err == nil {
		t.Fatal("same key in fields and top level should be rejected")
	}
	only, _ := liftBotConfigSettingKeys(map[string]any{"fields": map[string]any{"rule_chance": 10}})
	if _, ok := only["fields"]; ok {
		t.Fatalf("empty fields should be dropped: %v", only)
	}
}

func TestBotConfigUpdateThroughFieldsMatchesTopLevel(t *testing.T) {
	base := BotConfig{ID: "a", OwnerID: "owner", Participation: &ParticipationPreferences{Desire: 75, ChatLevel: "always"}}
	r := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{base}})
	r.SetGroupConfigStore(&testWritableGroupConfigStore{})
	event := MessageEvent{ProfileID: "a", Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "g", UserID: "owner"}
	tool := newDianaBotConfigTool(r, event)
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "update", "fields": map[string]any{"desire_level": "off"}}); err != nil {
		t.Fatal(err)
	}
	if got := r.effectiveConfigForEvent(event).participationPreferences(); got.TriggerMode != triggerModeMention || got.Desire != 0 {
		t.Fatalf("fields desire_level=off not applied like the top-level form: %+v", got)
	}
	_, err := tool.Run(context.Background(), map[string]any{"operation": "update"})
	if err == nil || !strings.Contains(err.Error(), "fields") {
		t.Fatalf("empty update should point at fields: %v", err)
	}
	raw, err := tool.Run(context.Background(), map[string]any{"operation": "get", "list_fields": true})
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		SettingKeys map[string]any `json:"setting_keys"`
	}
	if err := json.Unmarshal([]byte(raw), &view); err != nil || view.SettingKeys["desire_level"] == nil || view.SettingKeys["behavior"] == nil {
		t.Fatalf("list_fields should explain the setting keys: %v %s", err, raw)
	}
}
