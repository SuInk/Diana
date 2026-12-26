// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

type MemoryAddress struct {
	Scope  string `json:"scope"`
	Target string `json:"target,omitempty"`
}

// 独立于旧的 group:/private:/user: 键。旧数据不自动变成近期群友可读的账号记忆。
func MemoryScopePrefix(profile string) string {
	return "@memory/" + base64.RawURLEncoding.EncodeToString([]byte(profile)) + "/"
}
func (a MemoryAddress) Key(profile string) string {
	return MemoryScopePrefix(profile) + a.Scope + "/" + a.Target
}

func (a MemoryAddress) Validate() error {
	if strings.TrimSpace(a.Target) != a.Target || len(a.Target) > 512 || strings.ContainsAny(a.Target, "\x00\r\n") {
		return errors.New("记忆目标无效")
	}
	switch a.Scope {
	case "global":
		if a.Target == "" {
			return nil
		}
	case "user", "group", "persona":
		if a.Target != "" {
			return nil
		}
	case "session":
		kind, id, _ := strings.Cut(a.Target, ":")
		if (kind == "private" || kind == "group") && strings.TrimSpace(id) != "" {
			return nil
		}
	}
	return errors.New("请指定有效的记忆范围和对象")
}

// MemoryAddressOf 也能为旧记录展示范围，不改变它的读写权限或 /new 行为。
func MemoryAddressOf(item StructuredMemoryItem) MemoryAddress {
	if tail, ok := strings.CutPrefix(item.ScopeKey, "@memory/"); ok {
		_, rest, _ := strings.Cut(tail, "/")
		scope, target, _ := strings.Cut(rest, "/")
		return MemoryAddress{scope, target}
	}
	if item.Visibility == MemoryVisibilityUser {
		return MemoryAddress{"user", item.SubjectUserID}
	}
	if item.SourceGroupID != "" {
		return MemoryAddress{"group", item.SourceGroupID}
	}
	if _, id, ok := strings.Cut(item.SourceSession, "group:"); ok {
		return MemoryAddress{"group", id}
	}
	_, id, _ := strings.Cut(item.SourceSession, "private:")
	return MemoryAddress{"session", "private:" + id}
}

// 运行时只保存套用后的 SOUL 正文。内置人设用稳定 ID，未绑定的自定义人设按正文区分。
var builtinMemoryPersonas = func() map[string]string {
	ids := map[string]string{}
	for _, p := range BuiltinPersonas() {
		ids[p.SystemPrompt] = p.ID
	}
	return ids
}()

func MemoryPersonaID(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "builtin:default"
	}
	if id := builtinMemoryPersonas[prompt]; id != "" {
		return id
	}
	sum := sha256.Sum256([]byte(prompt))
	return "soul:" + base64.RawURLEncoding.EncodeToString(sum[:16])
}

func (r *Runtime) recentMemorySpeakers(event MessageEvent) []string {
	if event.Kind != EventKindGroup || event.GroupID == "" {
		return nil
	}
	history := r.sessionHistorySnapshot(event)
	seen := map[string]bool{event.UserID: true}
	var ids []string
	for i := len(history) - 1; i >= 0 && i >= len(history)-30 && len(ids) < 8; i-- {
		m := history[i]
		if m.Outbound || m.SenderIsBot || m.UserID == "" || seen[m.UserID] || m.GroupID != event.GroupID || m.Kind != EventKindGroup {
			continue
		}
		seen[m.UserID] = true
		ids = append(ids, m.UserID)
	}
	return ids
}
