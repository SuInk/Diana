// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"sort"
	"strings"
)

// 全局和相同人设的记忆可在群聊、私聊读取。群公共事实和摘要仍只进入群聊。
func (r *Runtime) crossPlatformMemorySources(event MessageEvent, cfg BotConfig) (profiles, groupPrefixes []string) {
	if (event.Kind != EventKindGroup && event.Kind != EventKindPrivate) || !boolValue(cfg.CrossPlatformMemoryEnabled, false) {
		return nil, nil
	}
	// Without isolated namespaces there is no reliable provenance for old
	// memories. Do not guess which platform an unnamespaced group belongs to.
	id := strings.TrimSpace(event.ProfileID)
	if id == "" || strings.TrimSpace(event.ContextNamespace) != id {
		return nil, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	platform := NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform))
	for sourceID, source := range r.profileConfigs {
		if sourceID == "" || sourceID == id || !source.Enabled ||
			NormalizePlatformID(source.Platform) == platform ||
			!boolValue(source.CrossPlatformMemoryEnabled, false) {
			continue
		}
		profiles = append(profiles, sourceID)
	}
	sort.Strings(profiles)
	if event.Kind == EventKindGroup {
		for _, id := range profiles {
			groupPrefixes = append(groupPrefixes, id+":group:")
		}
	}
	return profiles, groupPrefixes
}

// 来源由范围键确定。即使当前发言者是本机管理员，也不授予来源机器人的写权限。
func sharedMemoryOrigin(item StructuredMemoryItem, namespace string) string {
	if !strings.HasPrefix(item.ScopeKey, "@memory/") || strings.HasPrefix(item.ScopeKey, MemoryScopePrefix(strings.TrimSpace(namespace))) {
		return ""
	}
	switch MemoryAddressOf(item).Scope {
	case "global":
		return "其他平台全局记忆"
	case "persona":
		return "其他平台同人设记忆"
	}
	return ""
}
