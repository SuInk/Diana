// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import "context"

// Telegram Rich Messages 由默认关闭改为默认开启。之前的版本归一化时把 false 显式写进了
// 机器人配置，和主人手动关掉的分不出来，只改默认值的话已有机器人一个都不会变。所以升级时
// 统一改成开启一次，用 app_state 里的标记记住做过了：之后主人再关掉就不会被改回来。
// 新库也照样写标记，以后第一次保存配置不受影响。
//
// 一次性迁移，2026-12 加入，按约定保留 6 个月。
const telegramRichMessagesDefaultOnMigrationKey = "storage.bot_profiles.telegram_rich_messages_default_on"

func (s *SQLiteStore) migrateTelegramRichMessagesDefaultOn() error {
	if s == nil || s.db == nil {
		return nil
	}
	ctx := context.Background()
	var migrated bool
	if ok, err := s.loadJSON(ctx, telegramRichMessagesDefaultOnMigrationKey, &migrated); err != nil {
		return err
	} else if ok && migrated {
		return nil
	}
	set, ok, err := s.LoadBotProfiles(ctx)
	if err != nil {
		return err
	}
	if ok && len(set.Profiles) > 0 {
		changed := false
		for i := range set.Profiles {
			if current := set.Profiles[i].TelegramRichMessages; current == nil || !*current {
				on := true
				set.Profiles[i].TelegramRichMessages = &on
				changed = true
			}
		}
		if changed {
			if err := s.SaveBotProfiles(ctx, set); err != nil {
				return err
			}
		}
	}
	return s.saveJSON(ctx, telegramRichMessagesDefaultOnMigrationKey, true)
}
