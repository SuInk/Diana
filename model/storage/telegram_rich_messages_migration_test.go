// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 升级前存下的 false（旧默认值被归一化写进去的）统一改成开启；迁移只做一次，
// 之后主人再关掉，重开库也不会被改回来。
func TestMigrateTelegramRichMessagesDefaultOn(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tg-rich.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟升级前的库：去掉标记，存一份显式关闭和一份没写的配置。
	if _, err := store.db.Exec(`DELETE FROM app_state WHERE key = ?`, telegramRichMessagesDefaultOnMigrationKey); err != nil {
		t.Fatal(err)
	}
	off := false
	set := assistant.ProfileSet{Profiles: []assistant.BotConfig{
		{ID: "a", Platform: assistant.PlatformTelegram, TelegramRichMessages: &off},
		{ID: "b", Platform: assistant.PlatformTelegram},
	}}
	if err := store.SaveBotProfiles(ctx, set); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := store.LoadBotProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range got.Profiles {
		if profile.TelegramRichMessages == nil || !*profile.TelegramRichMessages {
			t.Fatalf("profile %s not migrated to on", profile.ID)
		}
	}

	// 迁移后主人手动关掉，重开库保持关闭。
	got.Profiles[0].TelegramRichMessages = &off
	if err := store.SaveBotProfiles(ctx, got); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	again, _, err := store.LoadBotProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again.Profiles[0].TelegramRichMessages == nil || *again.Profiles[0].TelegramRichMessages {
		t.Fatal("explicit opt-out after migration was overwritten")
	}
}
