// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
	"github.com/gin-gonic/gin"
)

const (
	// llmModelAutoSyncInterval 是两次后台同步的间隔。上游上新模型以天计，几小时一次
	// 足够跟上，又不至于让聚合站的模型列表接口被频繁拉取。
	llmModelAutoSyncInterval = 6 * time.Hour
	// llmModelAutoSyncStartDelay 让启动时的第一次同步避开初始化高峰。
	llmModelAutoSyncStartDelay = time.Minute
	// llmModelAutoSyncTimeout 是单个提供商拉清单的上限；后台任务不急，比界面宽松。
	llmModelAutoSyncTimeout = 30 * time.Second
)

// RunModelAutoSync 在后台定时刷新打开了「自动同步模型」的提供商，直到 ctx 结束。
func (h *LLMConfigHandler) RunModelAutoSync(ctx context.Context) {
	timer := time.NewTimer(llmModelAutoSyncStartDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		h.syncAutoModels(ctx, time.Now())
		timer.Reset(llmModelAutoSyncInterval)
	}
}

// syncAutoModels 逐个同步打开了自动同步的提供商。
func (h *LLMConfigHandler) syncAutoModels(ctx context.Context, now time.Time) {
	for _, profile := range h.store.Profiles().Profiles {
		if !profile.Config.AutoSyncModels {
			continue
		}
		if _, err := h.refreshProfileModels(ctx, profile, now, modelRefreshOptions{auto: true}); err != nil && !errors.Is(err, errProfileChangedDuringRefresh) {
			log.Printf("llm model auto sync %s: %v", profile.ID, err)
			recordError(ctx, h.logs, "llm_models_auto_sync", err, profile.ID, llmLogMetadata(profile.Config, profile.ID))
		}
	}
}

// errProfileChangedDuringRefresh 表示拉清单期间这套配置的地址、密钥或开关被改过，
// 拉到的清单不再对应它，这次结果作废。
var errProfileChangedDuringRefresh = errors.New("提供商配置在刷新期间被修改，请重试")

// modelRefreshOptions 区分三种用法。auto 是后台自动同步；preview 是列表上一键刷新的
// 第一步，只算出会新加哪些模型、不落库；add 非空时是用户在弹窗里确认后的第二步，
// 只加进确认过的这些模型，期间上游新冒出来的不会偷偷带进来。
type modelRefreshOptions struct {
	auto    bool
	preview bool
	add     map[string]bool
}

// refreshProfileModels 从上游拉一次模型清单并写回，后台自动同步和列表上的一键刷新
// 共用。规则只加不删（见 keepMissingModels）：已有模型更新上游信息，新模型加进来。
// 拉清单在锁外进行，写回时重新读最新配置集，只改这一套的模型列表。返回新增的模型。
func (h *LLMConfigHandler) refreshProfileModels(ctx context.Context, profile llm.Profile, now time.Time, opts modelRefreshOptions) ([]llm.ModelInfo, error) {
	cfg := profile.Config
	listCtx, cancel := context.WithTimeout(ctx, llmModelAutoSyncTimeout)
	models, err := h.listModels(listCtx, cfg)
	cancel()
	if err != nil {
		return nil, err
	}
	// 空清单多半是上游临时故障，不当成「上游没有模型」。
	if len(models) == 0 {
		return nil, fmt.Errorf("provider returned no models")
	}

	set := h.store.Profiles()
	for i := range set.Profiles {
		current := set.Profiles[i].Config
		if set.Profiles[i].ID != profile.ID {
			continue
		}
		if opts.auto && !current.AutoSyncModels || current.Provider != cfg.Provider || current.APIKey != cfg.APIKey ||
			strings.TrimSpace(current.BaseURL) != strings.TrimSpace(cfg.BaseURL) {
			return nil, errProfileChangedDuringRefresh
		}
		existing := make(map[string]bool, len(current.Models))
		for _, model := range current.Models {
			existing[model.ID] = true
		}
		if opts.add != nil {
			allowed := models[:0:0]
			for _, model := range models {
				if existing[model.ID] || opts.add[model.ID] {
					allowed = append(allowed, model)
				}
			}
			models = allowed
		}
		merged := keepMissingModels(llm.SyncModelList(models, current.Models), current.Models)
		added := []llm.ModelInfo{}
		for _, model := range merged {
			if !existing[model.ID] {
				added = append(added, model)
			}
		}
		if opts.preview {
			return added, nil
		}
		current.Models = merged
		current.ModelsSyncedAt = now
		set.Profiles[i].Config = current
		if err := h.store.SaveProfiles(set); err != nil {
			return nil, err
		}
		action, message := "llm_models_refresh", "模型列表已刷新"
		if opts.auto {
			action, message = "llm_models_auto_sync", "模型列表已自动同步"
		}
		recordOperation(ctx, h.logs, action, message, profile.ID, map[string]any{
			"provider": string(cfg.Provider),
			"count":    len(current.Models),
			"added":    len(added),
		})
		return added, nil
	}
	return nil, errProfileChangedDuringRefresh
}

// refreshModels 是提供商列表上的「刷新模型列表」按钮，分两步：preview 为真时只拉
// 上游清单、返回会新加的模型给弹窗确认；确认后带上 add（确认的模型 ID）再调一次才
// 落库。取消就什么都不改。
func (h *LLMConfigHandler) refreshModels(c *gin.Context) {
	var payload struct {
		ID      string   `json:"id"`
		Preview bool     `json:"preview"`
		Add     []string `json:"add"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		h.writeError(c, 400, "llm_models_refresh", err, "", nil)
		return
	}
	id := strings.TrimSpace(payload.ID)
	opts := modelRefreshOptions{preview: payload.Preview}
	if !payload.Preview {
		opts.add = make(map[string]bool, len(payload.Add))
		for _, model := range payload.Add {
			opts.add[strings.TrimSpace(model)] = true
		}
	}
	for _, profile := range h.store.Profiles().Profiles {
		if profile.ID != id {
			continue
		}
		added, err := h.refreshProfileModels(c.Request.Context(), profile, time.Now(), opts)
		if err != nil {
			status := statusUpstreamFailed
			if errors.Is(err, errProfileChangedDuringRefresh) {
				status = http.StatusConflict
			}
			h.writeError(c, status, "llm_models_refresh", err, id, llmLogMetadata(profile.Config, id))
			return
		}
		c.JSON(200, llmModelsRefreshPayload{llmConfigPayload: h.profileSetPayload(h.store.Profiles()), AddedModels: llm.EnrichReasoningModels(profile.Config, added)})
		return
	}
	h.writeError(c, 404, "llm_models_refresh", fmt.Errorf("profile %q not found", id), id, nil)
}

type llmModelsRefreshPayload struct {
	llmConfigPayload
	// AddedModels 是会新加（preview）或已新加的模型，弹窗逐个列出名字和能力。
	AddedModels []llm.ModelInfo `json:"added_models"`
}

// keepMissingModels 把上游这次没返回的模型补回去：后台同步只加不删。中转站偶尔少
// 返回几个模型，早期手填的 ID 也没有 custom 标记，静默删掉可能拿走机器人正在用的
// 模型；真要清理下架模型，到编辑页点「同步模型列表」，那里删了还能在保存前反悔。
func keepMissingModels(merged, stored []llm.ModelInfo) []llm.ModelInfo {
	seen := make(map[string]bool, len(merged))
	for _, model := range merged {
		seen[model.ID] = true
	}
	for _, model := range stored {
		if !seen[model.ID] {
			seen[model.ID] = true
			merged = append(merged, model)
		}
	}
	return merged
}
