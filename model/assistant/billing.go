// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/llm"
)

// 费用统计接在用量记账后面：每次调用按单价折算成钱，写进调用日志的元数据和按日
// 汇总表。只统计，不拦截任何调用。

// billingSettingsTTL 是计费设置的缓存时长。控制台保存时会主动作废缓存，这里只兜住
// 别的进程改了库的情况。
const billingSettingsTTL = 30 * time.Second

type billingState struct {
	mu         sync.Mutex
	settings   billing.Settings
	settingsAt time.Time
	loaded     bool
}

func (r *Runtime) billingStore() billing.Store {
	store, _ := r.appLogWriter().(billing.Store)
	return store
}

// InvalidateBillingSettings 让下一次记账重新读计费设置，控制台保存后调用。
func (r *Runtime) InvalidateBillingSettings() {
	if r == nil {
		return
	}
	r.billing.mu.Lock()
	r.billing.loaded = false
	r.billing.mu.Unlock()
}

func (r *Runtime) billingSettings(ctx context.Context, store billing.Store) billing.Settings {
	now := time.Now()
	r.billing.mu.Lock()
	if r.billing.loaded && now.Sub(r.billing.settingsAt) < billingSettingsTTL {
		settings := r.billing.settings
		r.billing.mu.Unlock()
		return settings
	}
	r.billing.mu.Unlock()
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	settings, err := store.BillingSettings(readCtx)
	cancel()
	if err != nil {
		// 读不到设置按默认价算：少了覆盖价，总比整笔不记强。
		settings = billing.DefaultSettings()
	}
	r.billing.mu.Lock()
	r.billing.settings, r.billing.settingsAt, r.billing.loaded = settings, now, err == nil
	r.billing.mu.Unlock()
	return settings
}

// BillingPlanFor 判断某个供应商（配置档 ID）调这个模型是不是走包月套餐，按配置档的
// API 地址认。没记到供应商的直连调用按当前配置认。
func (r *Runtime) BillingPlanFor(providerID, model string) (llm.PlanModel, bool) {
	if r == nil || r.llmStore == nil {
		return llm.PlanModel{}, false
	}
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return llm.LookupPlanModel(r.llmStore.Current(), model)
	}
	for _, profile := range r.llmStore.Profiles().Profiles {
		if profile.ID == providerID {
			return llm.LookupPlanModel(profile.Config, model)
		}
	}
	return llm.PlanModel{}, false
}

func metadataText(metadata map[string]any, key string) string {
	text, _ := metadata[key].(string)
	return strings.TrimSpace(text)
}

// billUsage 折算一次调用的费用，写进日志元数据和按日汇总表。
func (r *Runtime) billUsage(ctx context.Context, event MessageEvent, model string, usage billing.Usage, purpose string, metadata map[string]any) {
	store := r.billingStore()
	if store == nil {
		return
	}
	settings := r.billingSettings(ctx, store)
	charge := billing.Pricer{Settings: settings, Plan: r.BillingPlanFor}.Charge(metadataText(metadata, "provider_id"), model, usage)
	row := billing.DailyRow{
		Day:       time.Now().Format(billing.DayLayout),
		ProfileID: strings.TrimSpace(r.eventProfileID(event)), Platform: r.currentPlatform(event), GroupID: strings.TrimSpace(event.GroupID),
		Purpose: strings.TrimSpace(purpose), Model: strings.TrimSpace(model), Calls: 1,
		ProviderID: metadataText(metadata, "provider_id"), ProviderName: metadataText(metadata, "provider_name"),
		InputTokens: usage.Input, OutputTokens: usage.Output, CachedInputTokens: usage.CachedInput,
	}
	if event.Kind != EventKindGroup {
		row.GroupID = ""
	}
	row.AddCharge(charge, 1)
	switch {
	case charge.Plan != "":
		metadata["cost_plan"] = charge.Plan
		if charge.Reference != nil {
			metadata["plan_reference_micros"] = charge.ReferenceMicros
			metadata["plan_reference_price"] = *charge.Reference
		}
	case charge.Unpriced:
		metadata["cost_unpriced"] = true
	default:
		metadata["cost_micros"] = charge.CostMicros
		metadata["price"] = *charge.Rate
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := store.AddBillingDaily(writeCtx, row); err != nil {
		log.Printf("diana billing: record daily cost failed: %v", err)
	}
}
