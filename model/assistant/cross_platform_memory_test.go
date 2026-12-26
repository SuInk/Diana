// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestCrossPlatformMemoryConfigRoundTrip(t *testing.T) {
	if boolValue(DefaultBotConfig().CrossPlatformMemoryEnabled, true) {
		t.Fatal("cross-platform sharing must be opt-in")
	}
	for _, enabled := range []bool{false, true} {
		cfg := DefaultBotConfig()
		cfg.CrossPlatformMemoryEnabled = boolPointer(enabled)
		payload := PayloadFromConfig(cfg)
		restored := ConfigFromPayload(payload, DefaultBotConfig()).WithDefaults()
		if boolValue(restored.CrossPlatformMemoryEnabled, !enabled) != enabled {
			t.Fatalf("cross-platform flag lost on save: %v", enabled)
		}
	}
}

func TestCrossPlatformMemoryRequiresMutualOptIn(t *testing.T) {
	profile := func(id, platform string, enabled bool) BotConfig {
		cfg := DefaultBotConfig()
		cfg.ID, cfg.Platform, cfg.Enabled = id, platform, true
		cfg.CrossPlatformMemoryEnabled = boolPointer(enabled)
		return cfg
	}
	target := profile("qq", PlatformOneBotV11, true)
	source := profile("tg", PlatformTelegram, true)
	other := profile("off", PlatformTelegram, false)
	samePlatform := profile("qq2", PlatformOneBotV11, true)
	r := NewRuntime(target, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	set := ProfileSet{Profiles: []BotConfig{target, source, other, samePlatform}}
	r.SetProfiles(set)
	event := MessageEvent{Kind: EventKindGroup, Platform: target.Platform, ProfileID: target.ID, ContextNamespace: target.ID, GroupID: "1", UserID: "123"}
	if profiles, got := r.crossPlatformMemorySources(event, target); !reflect.DeepEqual(got, []string{"tg:group:"}) || !reflect.DeepEqual(profiles, []string{"tg"}) {
		t.Fatalf("eligible namespaces=%v", got)
	}
	for _, test := range []string{"target-off", "source-off", "source-disabled", "private", "unisolated"} {
		t.Run(test, func(t *testing.T) {
			cfg, sourceCfg, next := target, source, event
			switch test {
			case "target-off":
				cfg.CrossPlatformMemoryEnabled = boolPointer(false)
			case "source-off":
				sourceCfg.CrossPlatformMemoryEnabled = boolPointer(false)
			case "source-disabled":
				sourceCfg.Enabled = false
			case "private":
				next.Kind = EventKindPrivate
			case "unisolated":
				next.ContextNamespace = ""
			}
			r.SetProfiles(ProfileSet{Profiles: []BotConfig{target, sourceCfg}})
			profiles, got := r.crossPlatformMemorySources(next, cfg)
			if len(got) != 0 || (test == "private" && !reflect.DeepEqual(profiles, []string{"tg"})) || (test != "private" && len(profiles) != 0) {
				t.Fatalf("unexpected sharing: %v %v", profiles, got)
			}
		})
	}
}

func TestCrossPlatformMemoryUsesEffectivePersona(t *testing.T) {
	qq := DefaultBotConfig()
	qq.ID, qq.Platform, qq.Enabled, qq.SystemPrompt = "qq", PlatformOneBotV11, true, "默认正文"
	qq.CrossPlatformMemoryEnabled = boolPointer(true)
	tg := qq
	tg.ID, tg.Platform = "tg", PlatformTelegram
	r := NewRuntime(qq, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qq, tg}})
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{"44": {SystemPrompt: "群内正文"}}})
	e := MessageEvent{Kind: EventKindPrivate, ProfileID: "qq", ContextNamespace: "qq", Platform: qq.Platform, UserID: "11"}
	query := func() StructuredMemoryQuery { return r.memoryQueryForEvent(context.Background(), e, "", 8) }
	q := query()
	if q.PersonaID != MemoryPersonaID(qq.SystemPrompt) || !reflect.DeepEqual(q.CrossPlatformProfiles, []string{"tg"}) || len(q.CrossPlatformGroupPrefixes) > 0 {
		t.Fatal(q)
	}
	e.Kind, e.GroupID = EventKindGroup, "44"
	q = query()
	if q.PersonaID != MemoryPersonaID("群内正文") || !reflect.DeepEqual(q.CrossPlatformProfiles, []string{"tg"}) || !reflect.DeepEqual(q.CrossPlatformGroupPrefixes, []string{"tg:group:"}) {
		t.Fatal(q)
	}
	tg.CrossPlatformMemoryEnabled = boolPointer(false)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qq, tg}})
	if q = query(); len(q.CrossPlatformProfiles) > 0 || len(q.CrossPlatformGroupPrefixes) > 0 {
		t.Fatal(q)
	}
}

func TestCrossPlatformMemoryToolIsReadOnly(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID, cfg.OwnerID = "qq", "11"
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &writableMemoryStore{}
	r.SetStructuredMemoryStore(store)
	ctx := context.Background()
	tool := &dianaMemoryTool{runtime: r, event: MessageEvent{Kind: EventKindPrivate, UserID: "11", ProfileID: "qq", ContextNamespace: "qq"}}
	for _, address := range []MemoryAddress{{Scope: "global"}, {Scope: "persona", Target: "builtin:default"}} {
		key := address.Key("tg")
		store.items = []StructuredMemoryItem{{ID: "m", ScopeKey: key, SourceSession: key, Topic: "时间", Content: "周五", Kind: MemoryKindFact, Status: MemoryStatusActive, Evidence: "不转发原话", SourceMessageID: "source-message"}}
		raw, err := tool.Run(ctx, map[string]any{"operation": "read", "id": "m"})
		if err != nil || !strings.Contains(raw, "只读") || strings.Contains(raw, "不转发原话") || strings.Contains(raw, "source-message") {
			t.Fatal(raw, err)
		}
		for _, op := range []string{"update", "forget"} {
			_, err := tool.Run(ctx, map[string]any{"operation": op, "id": "m", "content": "周六", "reason": "改期"})
			if err == nil || !strings.Contains(err.Error(), "只读") || len(store.writes) > 0 || len(store.forgotten) > 0 {
				t.Fatal(op, err)
			}
		}
		store.items[0].ScopeKey = address.Key("qq")
		if err := tool.authorizeMemoryChange(ctx, store.items[0], "qq:private:11"); err != nil {
			t.Fatal(err)
		}
	}
}
