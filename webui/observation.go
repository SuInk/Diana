// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/llm"
	"github.com/gin-gonic/gin"
)

// Deliberately exclude tools, provider credentials, media and continuation state.
type replayDraft struct {
	ProfileID       string   `json:"profile_id"`
	Model           string   `json:"model"`
	Temperature     *float64 `json:"temperature"`
	MaxOutputTokens int64    `json:"max_output_tokens"`
	Messages        []struct {
		Role    llm.Role `json:"role"`
		Content string   `json:"content"`
	} `json:"messages"`
}

func replayModelAllowed(profile llm.Profile, model string) bool {
	switch profile.Group {
	case "speech", llm.GroupImage, llm.GroupEmbedding, llm.GroupTTS, llm.GroupSTT, llm.GroupVideo:
		return false
	}
	for _, item := range profile.Config.Models {
		if item.ID != model {
			continue
		}
		output := item.OutputModalities
		if item.CapabilitiesOverride != nil {
			output = item.CapabilitiesOverride.OutputModalities
		}
		return !item.Disabled && (len(output) == 0 || slices.Contains(output, "text"))
	}
	return profile.Config.Model == model
}

func (h *LLMConfigHandler) replay(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
	var draft replayDraft
	if c.ShouldBindJSON(&draft) != nil || draft.ProfileID == "" || draft.Model == "" || len(draft.Messages) == 0 ||
		draft.Temperature != nil && (*draft.Temperature < 0 || *draft.Temperature > 2) || draft.MaxOutputTokens < 0 || draft.MaxOutputTokens > 1048576 {
		writeError(c, 400, errors.New("请检查草稿内容、温度和输出上限"))
		return
	}
	var cfg llm.ProviderConfig
	for _, profile := range h.store.Profiles().Profiles {
		if profile.ID == draft.ProfileID && replayModelAllowed(profile, draft.Model) {
			cfg = profile.Config
			cfg.RequestLimitID = profile.ID
			cfg.Model = draft.Model
			break
		}
	}
	if cfg.Model == "" {
		writeError(c, 400, errors.New("请选择已启用的文本模型"))
		return
	}
	req := llm.GenerateRequest{Model: draft.Model, Temperature: draft.Temperature, MaxOutputTokens: draft.MaxOutputTokens}
	for _, m := range draft.Messages {
		if (m.Role != llm.RoleSystem && m.Role != llm.RoleUser && m.Role != llm.RoleAssistant) || strings.TrimSpace(m.Content) == "" {
			writeError(c, 400, errors.New("请检查消息角色并移除空消息"))
			return
		}
		req.Messages = append(req.Messages, llm.Message{Role: m.Role, Content: m.Content})
	}
	client, err := h.newClient(cfg)
	if err != nil {
		writeError(c, 400, h.providerTestError(draft.ProfileID, err))
		return
	}
	started := time.Now()
	resp, err := client.Generate(c.Request.Context(), req)
	duration := time.Since(started)
	if err != nil || resp == nil {
		writeError(c, 502, h.providerTestError(draft.ProfileID, err))
		return
	}
	model := firstNonEmpty(resp.Model, cfg.Model)
	recordLLMUsage(c, h.logs, cfg.Provider, model, resp.Usage, "webui_replay", duration)
	c.JSON(200, gin.H{"text": resp.Text, "model": model, "usage": resp.Usage, "duration_ms": duration.Milliseconds()})
}

type chatSimulationScope struct {
	Platform  string `json:"platform"`
	ProfileID string `json:"profile_id"`
	GroupID   string `json:"group_id"`
}

// 配置作用域仅用于读设置，模拟消息的接收方始终是虚拟账号。
func (h *BotHandler) simulationConfig(scope chatSimulationScope, kind string) (assistant.BotConfig, bool, error) {
	cfg := assistant.DefaultBotConfig()
	if scope.ProfileID != "" {
		var ok bool
		cfg, ok = h.profiles.Profiles().ConfigForProfile(scope.ProfileID)
		if !ok {
			return assistant.BotConfig{}, false, errors.New("机器人配置不存在，请重新选择")
		}
	} else if scope.GroupID != "" {
		return assistant.BotConfig{}, false, errors.New("请先选择机器人")
	}
	cfg.Platform = assistant.NormalizePlatformID(firstNonEmpty(scope.Platform, cfg.Platform))
	if err := assistant.ValidatePlatform(cfg.Platform); err != nil {
		return assistant.BotConfig{}, false, err
	}
	if kind == "group" && scope.GroupID != "" {
		if group, found := h.groupConfigs.ConfigForGroup(cfg.ID, scope.GroupID); found {
			return cfg.WithGroupOverrides(scope.GroupID, group), true, nil
		}
	}
	return cfg, false, nil
}

func (h *BotHandler) chatSimulationContext(c *gin.Context) {
	var input struct {
		chatSimulationScope
		Kind string `json:"kind"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if c.ShouldBindJSON(&input) != nil || (input.Kind != "group" && input.Kind != "private") {
		writeError(c, 400, errors.New("请检查模拟会话类型"))
		return
	}
	cfg, group, err := h.simulationConfig(input.chatSimulationScope, input.Kind)
	if err != nil {
		writeError(c, 400, err)
		return
	}
	prompt, role := assistant.SimulationPrompt(cfg, input.Kind == "private")
	c.JSON(200, gin.H{
		"platform": cfg.Platform, "name": cfg.Name, "group_applied": group, "prompt": prompt,
		"model": firstNonEmpty(role.ModelID, role.Model), "provider_profile_id": firstNonEmpty(role.ProviderID, role.ProfileID),
	})
}

func (h *BotHandler) chatSimulation(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	var req struct {
		chatSimulationScope
		assistant.SimulationRequest
	}
	if c.ShouldBindJSON(&req) != nil {
		writeError(c, 400, errors.New("请检查模拟消息内容和长度"))
		return
	}
	cfg, _, err := h.simulationConfig(req.chatSimulationScope, req.Kind)
	if err != nil {
		writeError(c, 400, err)
		return
	}
	result, err := assistant.PreviewChatReply(c.Request.Context(), cfg, req.SimulationRequest)
	if err != nil {
		writeError(c, 400, err)
		return
	}
	c.JSON(200, result)
}
