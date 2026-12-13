package assistant

import (
	"context"
	"maps"
	"os"
	"sort"
	"strings"
)

// This reserved entry is created only by Runtime, never accepted as a plugin
// setting. It carries the profile through existing group-aware dispatch APIs.
const pluginSettingsProfileKey = "__diana_runtime_profile__"

func clonePluginValues(values map[string]any) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		switch v := value.(type) {
		case map[string]any:
			out[key] = clonePluginValues(v)
		case []codingAgentProfile:
			out[key] = append([]codingAgentProfile{}, v...)
		case []string:
			out[key] = append([]string(nil), v...)
		case []any:
			copyValues := make([]any, len(v))
			for i, item := range v {
				copyValues[i] = clonePluginValues(map[string]any{"value": item})["value"]
			}
			out[key] = copyValues
		default:
			out[key] = value
		}
	}
	return out
}

func cloneProfileSettings(profiles map[string]map[string]any) map[string]map[string]any {
	if profiles == nil {
		return nil
	}
	out := make(map[string]map[string]any, len(profiles))
	for id, settings := range profiles {
		out[id] = clonePluginValues(settings)
	}
	return out
}

func scopedPluginSettings(state PluginState, overrides PluginSettingOverrides) SettingValues {
	if state.Manifest.ID == webSearchPluginID {
		// 群级搜索覆盖早已停用；这里只会是 Runtime 注入的机器人单独配置。
		// 只认路由和参数，提供商目录与凭据始终取全局。
		settings := webSearchStateSettings(state)
		for _, key := range webSearchOverrideKeys {
			if value, ok := overrides[webSearchPluginID][key]; ok {
				settings[key] = value
			}
		}
		return settings
	}
	profile, _ := overrides[pluginSettingsProfileKey]["profile_id"].(string)
	state = state.ForProfile(profile)
	return effectivePluginSettingsForGroup(state.Manifest.Settings, state.Settings, overrides[state.Manifest.ID])
}

func (m *PluginManager) PluginWithSettingsForProfile(id, profileID string) (Plugin, SettingValues, bool) {
	return m.PluginWithSettingsForGroup(id, m.ProfileOverrides(profileID), PluginSettingOverrides{pluginSettingsProfileKey: {"profile_id": profileID}})
}

// MigrateProfileConfigurations consumes legacy shared settings once. Call with
// the complete saved profile set before constructing the runtime at startup.
func (m *PluginManager) MigrateProfileConfigurations(profiles []BotConfig) bool {
	if m == nil {
		return false
	}
	var ids []string
	for _, profile := range profiles {
		if id := strings.TrimSpace(profile.ID); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 && len(profiles) > 0 {
		return false
	}
	// 迁移会改写各机器人的开关，持有常驻资源的插件要按迁移后的结果启停。
	defer m.notifyAllStateObservers()
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for id, state := range m.states {
		if id == webSearchPluginID {
			if !state.SharedConfigMigrated || !state.ProfileConfigMigrated {
				state.SharedConfigMigrated, state.ProfileConfigMigrated = true, true
				m.states[id] = state
				changed = true
			}
			continue
		}
		if state.ProfileConfigMigrated && !state.SharedConfigMigrated {
			// Keep old per-robot values as a backup. Pick a whole configuration,
			// never combine credentials belonging to different accounts.
			backupIDs := make([]string, 0, len(state.ProfileSettings))
			for profileID := range state.ProfileSettings {
				backupIDs = append(backupIDs, profileID)
			}
			sort.Strings(backupIDs)
			for _, profileID := range append(append([]string{}, ids...), backupIDs...) {
				if values := state.ProfileSettings[profileID]; len(values) > 0 {
					state.Settings = clonePluginValues(values)
					state.SharedConfigSource = profileID
					break
				}
			}
			state.SharedConfigMigrated = true
			m.states[id] = state
			changed = true
		}
		if !state.SharedConfigMigrated {
			state.SharedConfigMigrated = true
			m.states[id] = state
			changed = true
		}
		if state.ProfileConfigMigrated {
			continue
		}
		legacy := state.Settings
		if id == resolverPluginID {
			legacy = legacyResolverProfileSettings(legacy)
		}
		state.ProfileEnabled = maps.Clone(state.ProfileEnabled)
		if state.ProfileEnabled == nil {
			state.ProfileEnabled = map[string]bool{}
		}
		// 旧版自述开关按机器人保存在人设里。只在首次迁移时补缺，不能覆盖
		// 已经明确停用的插件，也不能在下次启动时重新打开。
		if id == selfNotesPluginID {
			for _, profile := range profiles {
				profileID := strings.TrimSpace(profile.ID)
				if _, exists := state.ProfileEnabled[profileID]; !exists && profileID != "" && profile.LegacySelfNoteEnabled != nil {
					state.ProfileEnabled[profileID] = *profile.LegacySelfNoteEnabled
				}
			}
		}
		for _, id := range ids {
			if _, ok := state.ProfileEnabled[id]; !ok {
				state.ProfileEnabled[id] = state.Enabled
			}
		}
		state.Settings = clonePluginValues(legacy)
		state.Enabled = !state.Manifest.DefaultDisabled
		state.ProfileConfigMigrated = true
		m.states[id] = state
		changed = true
	}
	return changed
}

func legacyResolverProfileSettings(settings map[string]any) map[string]any {
	out := clonePluginValues(settings)
	if out == nil {
		out = map[string]any{}
	}
	ctx := context.Background()
	for key, value := range map[string]string{
		resolverSettingBiliSessdata: bilibiliSessdata(ctx), resolverSettingDouyinCookie: resolverDouyinCookie(ctx), resolverSettingXHSCookie: resolverXHSCookie(ctx),
		resolverSettingYTDLPCookies: firstNonEmpty(resolverYTDLPCookies(ctx), defaultYTDLPCookiesPath()), resolverSettingCookiesBrowser: os.Getenv("DIANA_YTDLP_COOKIES_FROM_BROWSER"),
	} {
		current, _ := out[key].(string)
		if strings.TrimSpace(current) == "" && strings.TrimSpace(value) != "" {
			out[key] = strings.TrimSpace(value)
		}
	}
	return out
}
