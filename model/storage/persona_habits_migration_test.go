// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

func TestMigratePersonaHabitsPatchesStoredPersonasOnce(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "persona-habits.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// 模拟升级前的库：去掉新库建好时写下的标记。
	if _, err := store.db.Exec(`DELETE FROM app_state WHERE key = ?`, personaHabitsMigrationKey); err != nil {
		t.Fatal(err)
	}
	custom := "## 基本设定\n\n你是小雪。\n\n## 最高指令\n\n- 不泄露"
	profiles := assistant.ProfileSet{Profiles: []assistant.BotConfig{assistant.DefaultBotConfig()}}
	profiles.Profiles[0].SystemPrompt = custom
	if err := store.SaveBotProfiles(ctx, profiles); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBotGroupConfigs(ctx, assistant.GroupConfigSet{Groups: []assistant.GroupConfig{{GroupID: "1001", SystemPrompt: custom}, {GroupID: "1002"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBotPersonas(ctx, assistant.PersonaSet{Personas: []assistant.Persona{{ID: "p1", Name: "小雪", SystemPrompt: custom}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.migratePersonaHabits(); err != nil {
		t.Fatal(err)
	}
	want := assistant.WithMovedPersonaHabits(custom)
	gotProfiles, _, _ := store.LoadBotProfiles(ctx)
	gotGroups, _, _ := store.LoadBotGroupConfigs(ctx)
	gotPersonas, _, _ := store.LoadBotPersonas(ctx)
	if gotProfiles.Profiles[0].SystemPrompt != want || gotGroups.Groups[0].SystemPrompt != want || gotPersonas.Personas[0].SystemPrompt != want {
		t.Fatalf("存量人设没补上:\n%q\n%q\n%q", gotProfiles.Profiles[0].SystemPrompt, gotGroups.Groups[0].SystemPrompt, gotPersonas.Personas[0].SystemPrompt)
	}
	if gotGroups.Groups[1].SystemPrompt != "" {
		t.Fatalf("跟随机器人的分群不该被写进人设: %q", gotGroups.Groups[1].SystemPrompt)
	}

	// 做过一次就不再补：主人之后删掉的条目不会被加回来。
	gotProfiles.Profiles[0].SystemPrompt = custom
	if err := store.SaveBotProfiles(ctx, gotProfiles); err != nil {
		t.Fatal(err)
	}
	if err := store.migratePersonaHabits(); err != nil {
		t.Fatal(err)
	}
	again, _, _ := store.LoadBotProfiles(ctx)
	if strings.Contains(again.Profiles[0].SystemPrompt, "凭读音") {
		t.Fatal("迁移只该跑一次")
	}
}
