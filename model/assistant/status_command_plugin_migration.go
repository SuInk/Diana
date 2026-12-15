// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "maps"

// legacyStatusCommandPluginID 是并进会话指令之前的状态查询插件。它的开关和设置（可用范围、
// 触发词、冷却时间）在读取时搬到会话指令名下，设置键原样沿用。
//
// 升级兼容代码，2026-12 加入，保留到 2027-06。
const legacyStatusCommandPluginID = "official.status-command"

// foldLegacyStatusCommandStates 把旧状态查询插件的持久化状态并进会话指令。没有旧记录时原样
// 返回；有时返回新的 map，不改调用方的。
//
// 开关取「两边任一开着就开」：合并后关掉插件会连 /new、/stop 一起关，只因为当初关了
// #diana 就让机器人丢掉会话指令，比多出一张仅管理员能叫的状态卡更难察觉。
// 插件状态整体落盘时不再写旧 ID，所以这里只会在升级后第一次保存之前生效。
func foldLegacyStatusCommandStates(states map[string]PersistedPluginState) map[string]PersistedPluginState {
	legacy, ok := states[legacyStatusCommandPluginID]
	if !ok {
		return states
	}
	out := maps.Clone(states)
	delete(out, legacyStatusCommandPluginID)
	current, ok := out[sessionCommandsPluginID]
	if !ok {
		out[sessionCommandsPluginID] = legacy
		return out
	}
	merged := current
	merged.Installed = current.Installed || legacy.Installed
	if len(current.ProfileEnabled) > 0 || len(legacy.ProfileEnabled) > 0 {
		merged.ProfileEnabled = map[string]bool{}
		for profile := range current.ProfileEnabled {
			merged.ProfileEnabled[profile] = legacyProfileEnabled(current, profile) || legacyProfileEnabled(legacy, profile)
		}
		for profile := range legacy.ProfileEnabled {
			merged.ProfileEnabled[profile] = legacyProfileEnabled(current, profile) || legacyProfileEnabled(legacy, profile)
		}
	}
	if current.Enabled != nil && legacy.Enabled != nil {
		enabled := *current.Enabled || *legacy.Enabled
		merged.Enabled = &enabled
	} else if current.Enabled != nil && !*current.Enabled {
		// 旧的状态查询没存过全局开关，按默认开启算。
		merged.Enabled = nil
	}
	merged.Settings = mergeLegacySettings(legacy.Settings, current.Settings)
	if len(current.ProfileSettings) > 0 || len(legacy.ProfileSettings) > 0 {
		merged.ProfileSettings = map[string]map[string]any{}
		for profile, values := range legacy.ProfileSettings {
			merged.ProfileSettings[profile] = mergeLegacySettings(values, nil)
		}
		for profile, values := range current.ProfileSettings {
			merged.ProfileSettings[profile] = mergeLegacySettings(merged.ProfileSettings[profile], values)
		}
	}
	out[sessionCommandsPluginID] = merged
	return out
}

// legacyProfileEnabled 按插件管理器的规则算一台机器人有没有开这个插件：逐台开关优先，
// 升级前的全局开关次之，都没有时按内置插件默认开启。
func legacyProfileEnabled(state PersistedPluginState, profile string) bool {
	if enabled, ok := state.ProfileEnabled[profile]; ok {
		return enabled
	}
	if state.Enabled != nil && !state.ProfileConfigMigrated {
		return *state.Enabled
	}
	return true
}

// mergeLegacySettings 以旧设置为底，叠上当前设置：两边都有的键以当前为准。
func mergeLegacySettings(legacy, current map[string]any) map[string]any {
	if len(legacy) == 0 && len(current) == 0 {
		return current
	}
	out := make(map[string]any, len(legacy)+len(current))
	maps.Copy(out, legacy)
	maps.Copy(out, current)
	return out
}

// foldLegacyStatusCommandGroup 把群配置里旧状态查询插件的开关和设置并进会话指令。
//
// 群配置由 WebUI 整份回写，旧键可能一直留在存储里，所以这里每次读取都会跑：群里已经单独
// 设过会话指令的开关就以它为准，不然在群里关掉会话指令后，残留的旧开关会把它又打开。
func foldLegacyStatusCommandGroup(overrides map[string]bool, settings PluginSettingOverrides) (map[string]bool, PluginSettingOverrides) {
	if legacy, ok := overrides[legacyStatusCommandPluginID]; ok {
		overrides = maps.Clone(overrides)
		delete(overrides, legacyStatusCommandPluginID)
		if _, set := overrides[sessionCommandsPluginID]; !set && legacy {
			// 群里单独关掉 #diana 不搬：那会连带关掉这个群的 /new、/stop。
			overrides[sessionCommandsPluginID] = true
		}
	}
	if legacy, ok := settings[legacyStatusCommandPluginID]; ok {
		settings = maps.Clone(settings)
		delete(settings, legacyStatusCommandPluginID)
		settings[sessionCommandsPluginID] = mergeLegacySettings(legacy, settings[sessionCommandsPluginID])
	}
	return overrides, settings
}
