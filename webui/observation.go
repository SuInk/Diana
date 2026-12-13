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

func oneBotSandbox(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	var req assistant.OneBotSandboxRequest
	if c.ShouldBindJSON(&req) != nil {
		writeError(c, 400, errors.New("请检查沙盒消息内容和长度"))
		return
	}
	result, err := assistant.PreviewOneBotReply(c.Request.Context(), req)
	if err != nil {
		writeError(c, 400, err)
		return
	}
	c.JSON(200, result)
}
