// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/SuInk/diana/internal/chatgpt"
	"github.com/SuInk/diana/model/llm"
	"github.com/gin-gonic/gin"
)

const planProvider = "@chatgpt-plan"

func localPlanRequest(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	for _, key := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP"} {
		if r.Header.Get(key) != "" {
			return false
		}
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Host != r.Host || (origin.Scheme != "http" && origin.Scheme != "https") {
		return false
	}
	return origin.Hostname() == "localhost" || net.ParseIP(origin.Hostname()).IsLoopback()
}

func (h *BotHandler) localPlan(c *gin.Context) (*chatgpt.Session, string, bool) {
	cookie, _ := c.Cookie(authCookieName)
	if cookie == "" || !localPlanRequest(c.Request) {
		writeError(c, 403, errors.New("请在运行 Diana 的电脑上通过本机地址登录控制台"))
		return nil, "", false
	}
	if h.plan == nil {
		writeError(c, 503, errors.New("本机凭据目录不可用"))
		return nil, "", false
	}
	return h.plan, hashToken("chatgpt:" + cookie), true
}

func (h *BotHandler) planAction(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	s, owner, ok := h.localPlan(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var err error
	var result any = gin.H{}
	switch c.Param("action") {
	case "enable", "disable":
		var body struct {
			Model   string `json:"model"`
			Default bool   `json:"default"`
		}
		if h.planStore == nil || c.ShouldBindJSON(&body) != nil {
			writeError(c, 400, errors.New("无法读取机器人模型设置"))
			return
		}
		enable := c.Param("action") == "enable"
		_, err = s.ConfigureBots(ctx, owner, body.Model, enable, func(cfg llm.ProviderConfig) error {
			return savePlanProvider(h.planStore, cfg, body.Default)
		})
	case "login":
		var link string
		link, err = s.Start(owner)
		result = gin.H{"url": link}
	case "cancel":
		s.Cancel(owner)
	case "logout":
		err = s.Logout(ctx)
	case "status", "reload":
		result, err = s.Status(ctx, owner, c.Param("action") == "reload")
	default:
		c.Status(404)
		return
	}
	if err != nil {
		writeError(c, 400, err)
		return
	}
	c.JSON(200, result)
}

func newPlanSession(path string) *chatgpt.Session {
	dir, err := os.UserConfigDir()
	if err != nil || path == "" {
		return nil
	}
	key := sha256.Sum256([]byte(path))
	return chatgpt.New(filepath.Join(dir, "Diana", fmt.Sprintf("chatgpt-%x.json", key[:16])))
}

// SetPlanStore shares the same refresh lock between the console and bots.
func (h *BotHandler) SetPlanStore(store *PersistentLLMProfileStore) {
	h.planStore = store
	h.plan = store.plan
}

func savePlanProvider(store LLMProfileStore, cfg llm.ProviderConfig, primary bool) error {
	set := store.Profiles()
	var id string
	for _, p := range set.Profiles {
		if p.Config.ChatGPTBinding != "" {
			id = p.ID
			break
		}
	}
	// Retain the ID referenced by a fresh installation's empty seed profile.
	if persistent, ok := store.(*PersistentLLMProfileStore); ok && primary && id == "" && len(set.Profiles) == 1 {
		p := set.Profiles[0]
		emptySeed := p.ID == persistent.SeedProfileID() && p.Config.Provider == llm.ProviderOpenAICompatible &&
			p.Config.BaseURL == "" && p.Config.APIKey == "" && len(p.Config.Models) == 0 &&
			p.Config.Model == llm.DefaultModel(p.Config.Provider) && llm.NormalizeProfileGroup(p.Group) == llm.GroupChat
		if emptySeed {
			id = p.ID
		}
	}
	set = upsertProfileSet(set, llmConfigPayload{ID: id, Name: "ChatGPT OAuth", Group: llm.GroupChat}, cfg)
	if primary {
		for _, p := range set.Profiles {
			if p.Config.ChatGPTBinding != "" {
				set = set.Reorder([]string{p.ID})
				break
			}
		}
	}
	return store.SaveProfiles(set)
}
