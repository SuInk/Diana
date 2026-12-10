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

// billUsage 折算一次调用的费用，写进日志元数据和按日汇总表。
func metadataText(metadata map[string]any, key string) string {
	text, _ := metadata[key].(string)
	return strings.TrimSpace(text)
}

func (r *Runtime) billUsage(ctx context.Context, event MessageEvent, model string, usage billing.Usage, purpose string, metadata map[string]any) {
	store := r.billingStore()
	if store == nil {
		return
	}
	settings := r.billingSettings(ctx, store)
	rate, priced := billing.Pricer{Settings: settings}.RateFor(model)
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
	if priced {
		cost, applied := rate.Cost(usage)
		row.CostMicros = cost
		metadata["cost_micros"] = cost
		metadata["price"] = applied
	} else {
		row.UnpricedCalls = 1
		metadata["cost_unpriced"] = true
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := store.AddBillingDaily(writeCtx, row); err != nil {
		log.Printf("diana billing: record daily cost failed: %v", err)
	}
}
