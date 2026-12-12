// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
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

// syncAutoModels 逐个同步打开了自动同步的提供商。拉清单在锁外进行，写回时重新读
// 最新配置集，只改这一套的模型列表；期间凭据或地址被改过就放弃这次结果。
func (h *LLMConfigHandler) syncAutoModels(ctx context.Context, now time.Time) {
	for _, profile := range h.store.Profiles().Profiles {
		if !profile.Config.AutoSyncModels {
			continue
		}
		if err := h.syncProfileModels(ctx, profile, now); err != nil {
			log.Printf("llm model auto sync %s: %v", profile.ID, err)
			recordError(ctx, h.logs, "llm_models_auto_sync", err, profile.ID, llmLogMetadata(profile.Config, profile.ID))
		}
	}
}

func (h *LLMConfigHandler) syncProfileModels(ctx context.Context, profile llm.Profile, now time.Time) error {
	cfg := profile.Config
	listCtx, cancel := context.WithTimeout(ctx, llmModelAutoSyncTimeout)
	models, err := h.listModels(listCtx, cfg)
	cancel()
	if err != nil {
		return err
	}
	// 空清单多半是上游临时故障，照单全收会把整张列表清掉。
	if len(models) == 0 {
		return fmt.Errorf("provider returned no models")
	}

	set := h.store.Profiles()
	for i := range set.Profiles {
		current := set.Profiles[i].Config
		if set.Profiles[i].ID != profile.ID {
			continue
		}
		if !current.AutoSyncModels || current.Provider != cfg.Provider || current.APIKey != cfg.APIKey ||
			strings.TrimSpace(current.BaseURL) != strings.TrimSpace(cfg.BaseURL) {
			return nil
		}
		current.Models = keepMissingModels(llm.SyncModelList(models, current.Models), current.Models)
		current.ModelsSyncedAt = now
		set.Profiles[i].Config = current
		if err := h.store.SaveProfiles(set); err != nil {
			return err
		}
		recordOperation(ctx, h.logs, "llm_models_auto_sync", "模型列表已自动同步", profile.ID, map[string]any{
			"provider": string(cfg.Provider),
			"count":    len(current.Models),
		})
		return nil
	}
	return nil
}

// keepMissingModels 把上游这次没返回的模型补回去：后台同步只加不删。中转站偶尔少
// 返回几个模型，早期手填的 ID 也没有 custom 标记，静默删掉可能拿走机器人正在用的
// 模型；真要清理下架模型，到编辑页手动同步，那里删了还能在保存前反悔。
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
