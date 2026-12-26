// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/SuInk/diana/model/assistant"
	"github.com/gin-gonic/gin"
)

type memoryOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func (h *BotHandler) memoryOptions(c *gin.Context, profile string) ([]memoryOption, []memoryOption, bool) {
	set, ok := h.loadPersonaSet(c)
	if !ok {
		return nil, nil, false
	}
	profiles, personas := []memoryOption{}, []memoryOption{}
	seen := map[string]bool{}
	add := func(text, label string) {
		id := assistant.MemoryPersonaID(text)
		if !seen[id] {
			personas = append(personas, memoryOption{id, label})
			seen[id] = true
		}
	}
	for _, p := range withBuiltinPersonas(set.Personas) {
		add(p.SystemPrompt, p.Name)
	}
	for _, bot := range h.profiles.Profiles().Profiles {
		label := bot.Name
		if label == "" {
			label = bot.ID
		}
		profiles = append(profiles, memoryOption{bot.ID, label})
		if bot.ID == profile || (profile == "" && len(profiles) == 1) {
			profile = bot.ID
			add(bot.SystemPrompt, "当前机器人的自定义人设")
		}
	}
	for _, g := range h.groupConfigs.Groups().Groups {
		if g.BotProfileID == profile && strings.TrimSpace(g.SystemPrompt) != "" {
			add(g.SystemPrompt, "群 "+g.GroupID+" 的自定义人设")
		}
	}
	return profiles, personas, true
}

func (h *BotHandler) manageMemories(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(503, gin.H{"error": "未配置记忆存储"})
		return
	}
	ctx := c.Request.Context()
	profile := botProfileScope(c)
	id := strings.TrimSpace(c.Param("memory"))
	if c.Request.Method == http.MethodGet {
		profiles, personas, ok := h.memoryOptions(c, profile)
		if !ok {
			return
		}
		if profile == "" && len(profiles) > 0 {
			profile = profiles[0].Value
		}
		type row struct {
			assistant.StructuredMemoryItem
			assistant.MemoryAddress
			Legacy bool `json:"legacy,omitempty"`
		}
		items := []row{}
		if profile != "" {
			offset, _ := strconv.Atoi(c.Query("offset"))
			list, err := h.sqlite.ManagedMemories(ctx, profile, c.Query("scope"), c.Query("q"), "", offset)
			if err != nil {
				h.writeError(c, 500, "memory_list", err, profile, nil)
				return
			}
			for _, m := range list {
				items = append(items, row{m, assistant.MemoryAddressOf(m), !strings.HasPrefix(m.ScopeKey, "@memory/")})
			}
		}
		c.JSON(200, gin.H{"profiles": profiles, "profile": profile, "personas": personas, "items": items[:min(50, len(items))], "more": len(items) > 50})
		return
	}
	if profile == "" {
		c.JSON(400, gin.H{"error": "请选择机器人"})
		return
	}
	w := assistant.ManualMemoryWrite{ProfileID: profile, ID: id}
	if id != "" {
		list, err := h.sqlite.ManagedMemories(ctx, profile, "", "", id, 0)
		if err != nil {
			h.writeError(c, 500, "memory_read", err, id, nil)
			return
		}
		if len(list) != 1 {
			c.JSON(409, gin.H{"error": assistant.ErrMemoryRevision.Error()})
			return
		}
		old := list[0]
		if c.Request.Method == http.MethodDelete {
			removed, err := h.sqlite.ForgetStructuredMemory(ctx, id)
			if err != nil {
				h.writeError(c, 500, "memory_delete", err, id, nil)
				return
			}
			if !removed {
				c.JSON(409, gin.H{"error": assistant.ErrMemoryRevision.Error()})
				return
			}
			recordRequestOperation(c, h.logs, "memory_delete", "长期记忆已删除", id, map[string]any{"bot_profile_id": profile})
			c.JSON(200, gin.H{"ok": true})
			return
		}
		w.SubjectUserID = old.SubjectUserID
		if strings.HasPrefix(old.ScopeKey, "@memory/") {
			w.Address = assistant.MemoryAddressOf(old)
		}
	}
	h.writeMemory(c, w, true)
}
