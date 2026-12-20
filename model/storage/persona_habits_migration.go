// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"

	"github.com/SuInk/diana/model/assistant"
)

// 主聊天里几条说话习惯（怎么用表情包、不回别人的表情包、不认识先查、记忆自然用、不加
// 客服式结尾）从代码规则挪进了 SOUL.md。内置人设已经写上；存量的机器人人设、分群人设
// 和人设库里的条目是升级前抄下来的，不补就等于这几条凭空消失。升级时按特征片段补一次
// 缺的，用 app_state 标记记住做过了：之后主人删掉哪条就是真想删，不会被补回来。
//
// 一次性迁移，2026-12 加入，按约定保留 6 个月。
const personaHabitsMigrationKey = "storage.personas.moved_chat_habits"

// 第二批：不用 emoji、括号旁白、篇幅、画自己时的形象从主聊天 <rules> 挪进 SOUL.md。
// 单独一个标记，主人删过第一批的条目不会因为这次迁移被补回来。
//
// 一次性迁移，2026-12 加入，按约定保留 6 个月。
const personaReplyRulesMigrationKey = "storage.personas.moved_reply_rules"

func (s *SQLiteStore) migratePersonaHabits() error {
	return s.migratePersonaLines(personaHabitsMigrationKey, assistant.WithMovedPersonaHabits)
}

// 机器人自己的人设按它在 WebUI 里覆盖过的措辞补；分群人设和人设库条目不属于某个
// 机器人的覆盖，用内置措辞。
func (s *SQLiteStore) migratePersonaReplyRules() error {
	return s.migratePersonaLinesFor(personaReplyRulesMigrationKey, assistant.WithMovedReplyRulesFor, assistant.WithMovedReplyRules)
}

func (s *SQLiteStore) migratePersonaLines(key string, with func(string) string) error {
	return s.migratePersonaLinesFor(key, func(text string, _ *assistant.BotConfig) string { return with(text) }, with)
}

// migratePersonaLinesFor 给存量的机器人人设、分群人设和人设库条目各跑一次，用 key 记住做过了。
func (s *SQLiteStore) migratePersonaLinesFor(key string, withProfile func(string, *assistant.BotConfig) string, with func(string) string) error {
	if s == nil || s.db == nil {
		return nil
	}
	ctx := context.Background()
	var migrated bool
	if ok, err := s.loadJSON(ctx, key, &migrated); err != nil {
		return err
	} else if ok && migrated {
		return nil
	}
	patch := func(text *string) bool {
		next := with(*text)
		if next == *text {
			return false
		}
		*text = next
		return true
	}

	profiles, ok, err := s.LoadBotProfiles(ctx)
	if err != nil {
		return err
	}
	if ok {
		changed := false
		for i := range profiles.Profiles {
			profile := &profiles.Profiles[i]
			if next := withProfile(profile.SystemPrompt, profile); next != profile.SystemPrompt {
				profile.SystemPrompt = next
				changed = true
			}
		}
		if changed {
			if err := s.SaveBotProfiles(ctx, profiles); err != nil {
				return err
			}
		}
	}

	groups, ok, err := s.LoadBotGroupConfigs(ctx)
	if err != nil {
		return err
	}
	if ok {
		changed := false
		for i := range groups.Groups {
			changed = patch(&groups.Groups[i].SystemPrompt) || changed
		}
		if changed {
			if err := s.SaveBotGroupConfigs(ctx, groups); err != nil {
				return err
			}
		}
	}

	personas, ok, err := s.LoadBotPersonas(ctx)
	if err != nil {
		return err
	}
	if ok {
		changed := false
		for i := range personas.Personas {
			changed = patch(&personas.Personas[i].SystemPrompt) || changed
		}
		if changed {
			if err := s.SaveBotPersonas(ctx, personas); err != nil {
				return err
			}
		}
	}
	return s.saveJSON(ctx, key, true)
}
