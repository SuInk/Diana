// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/llm"
	"github.com/SuInk/diana/model/storage"
	"github.com/gin-gonic/gin"
)

// 费用页的接口：设置（币种、倍率、覆盖价、预算）、总览、价格表和历史回填。
// 金额一律以微美元整数下发，币种换算交给前端，免得两边各算一遍对不上。

type billingBackfiller interface {
	BackfillBillingDaily(ctx context.Context, pricer billing.Pricer, since, until time.Time) (storage.BackfillResult, error)
}

type billingHourlyReader interface {
	BillingHourly(ctx context.Context, pricer billing.Pricer, profileID string, since, until time.Time) ([]storage.BillingLogBucket, error)
}

type billingSettingsInvalidator interface {
	InvalidateBillingSettings()
}

// billingPlanResolver 由运行时实现：按供应商配置档的 API 地址认包月套餐。
type billingPlanResolver interface {
	BillingPlanFor(providerID, model string) (llm.PlanModel, bool)
}

// billingPricer 是带套餐识别的定价器；运行时不在（测试、未启动）时不认套餐。
func (h *BotHandler) billingPricer(settings billing.Settings) billing.Pricer {
	pricer := billing.Pricer{Settings: settings}
	if resolver, ok := h.runtime.(billingPlanResolver); ok {
		pricer.Plan = resolver.BillingPlanFor
	}
	return pricer
}

func (h *BotHandler) registerBillingRoutes(router gin.IRouter, base string) {
	router.GET(base+"/billing/settings", h.billingSettings)
	router.PUT(base+"/billing/settings", h.saveBillingSettings)
	router.GET(base+"/billing/overview", h.billingOverview)
	router.GET(base+"/billing/prices", h.billingPrices)
	router.POST(base+"/billing/backfill", h.billingBackfill)
}

func (h *BotHandler) billingStore(c *gin.Context) (billing.Store, bool) {
	store, ok := h.logs.(billing.Store)
	if !ok || store == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "计费存储不可用"})
		return nil, false
	}
	return store, true
}

func (h *BotHandler) billingSettings(c *gin.Context) {
	store, ok := h.billingStore(c)
	if !ok {
		return
	}
	settings, err := store.BillingSettings(c.Request.Context())
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_settings", err, "", nil)
		return
	}
	c.JSON(http.StatusOK, settings)
}

func (h *BotHandler) saveBillingSettings(c *gin.Context) {
	store, ok := h.billingStore(c)
	if !ok {
		return
	}
	var request billing.Settings
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "计费设置格式不对"})
		return
	}
	normalized, err := request.Normalize()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := store.SaveBillingSettings(c.Request.Context(), normalized); err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_settings_save", err, "", nil)
		return
	}
	if invalidator, ok := h.runtime.(billingSettingsInvalidator); ok {
		invalidator.InvalidateBillingSettings()
	}
	c.JSON(http.StatusOK, normalized)
}

type billingAmount struct {
	billing.CostParts
	// TotalMicros 是费用页统一显示的花费：按量花费 CostMicros 加上套餐调用按开放平台价
	// 折算的 PlanReferenceMicros。账本里两者分开存，这里只在汇总时相加。
	TotalMicros       int64 `json:"total_micros"`
	CostMicros        int64 `json:"cost_micros"`
	Calls             int64 `json:"calls"`
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	UnpricedCalls     int64 `json:"unpriced_calls"`
	// 包月套餐的调用不计入 CostMicros，按开放平台价折算的值单独给，并计入 TotalMicros。
	PlanCalls           int64 `json:"plan_calls"`
	PlanReferenceMicros int64 `json:"plan_reference_micros"`
	PlanUnratedCalls    int64 `json:"plan_unrated_calls"`
}

func (a *billingAmount) add(row billing.DailyRow) {
	a.CostParts.Add(row.CostParts)
	a.PlanCalls += row.PlanCalls
	a.PlanReferenceMicros += row.PlanReferenceMicros
	a.PlanUnratedCalls += row.PlanUnratedCalls
	a.CostMicros += row.CostMicros
	a.Calls += row.Calls
	a.InputTokens += row.InputTokens
	a.OutputTokens += row.OutputTokens
	a.CachedInputTokens += row.CachedInputTokens
	a.UnpricedCalls += row.UnpricedCalls
	a.TotalMicros = a.CostMicros + a.PlanReferenceMicros
}

type billingDay struct {
	Day string `json:"day"`
	billingAmount
}

type billingHour struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	billingAmount
}

type billingSlice struct {
	Key       string `json:"key"`
	ProfileID string `json:"profile_id,omitempty"`
	Platform  string `json:"platform,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	// Name 是供应商的名字，取区间里最后一次记账时的叫法（改过名的以新名为准）。
	Name string `json:"name,omitempty"`
	billingAmount
}

type billingOverview struct {
	Settings billing.Settings `json:"settings"`
	// From、To 是统计区间，两端都含，服务器本地日期。
	From   string        `json:"from"`
	To     string        `json:"to"`
	Today  billingAmount `json:"today"`
	Month  billingAmount `json:"month"`
	Window billingAmount `json:"window"`
	Daily  []billingDay  `json:"daily"`
	// 近 24 小时按实际经过的时间分段，跨午夜或夏令时仍然是 24 根柱子。
	Hourly    []billingHour  `json:"hourly,omitempty"`
	ByModel   []billingSlice `json:"by_model"`
	ByGroup   []billingSlice `json:"by_group"`
	ByPurpose []billingSlice `json:"by_purpose"`
	ByProfile []billingSlice `json:"by_profile"`
	// ByProvider 按答出调用的供应商（配置档）分；key 为空表示没记到供应商的调用。
	ByProvider []billingSlice `json:"by_provider"`
}

// maxBillingRangeDays 是一次统计最多跨的天数：按日汇总表很小，两年也只是几万行。
const maxBillingRangeDays = 731

func billingDaysParam(c *gin.Context) (int, bool) {
	days := 30
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxBillingRangeDays {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days 必须在 1 到 731 之间"})
			return 0, false
		}
		days = value
	}
	return days, true
}

// billingRangeParam 读统计区间。hours=24 表示从请求时间倒推 24 小时。
// 日期查询的 from/to 两端都含，保留旧接口不传参数时的近 30 天行为。
func billingRangeParam(c *gin.Context, now time.Time) (time.Time, time.Time, bool) {
	if hours := c.Query("hours"); hours != "" {
		if hours != "24" || c.Query("from") != "" || c.Query("to") != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "hours 仅支持 24，不能和日期范围同时使用"})
			return time.Time{}, time.Time{}, false
		}
		return now.Add(-24 * time.Hour), now, true
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	parse := func(key string, fallback time.Time) (time.Time, bool) {
		raw := strings.TrimSpace(c.Query(key))
		if raw == "" {
			return fallback, true
		}
		day, err := time.ParseInLocation(billing.DayLayout, raw, now.Location())
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": key + " 必须是 YYYY-MM-DD 格式的日期"})
			return time.Time{}, false
		}
		return day, true
	}
	to, ok := parse("to", today)
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	from, ok := parse("from", to.AddDate(0, 0, -29))
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	if from.After(to) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "开始日期不能晚于结束日期"})
		return time.Time{}, time.Time{}, false
	}
	if to.Sub(from) >= maxBillingRangeDays*24*time.Hour {
		c.JSON(http.StatusBadRequest, gin.H{"error": "统计区间最多 731 天"})
		return time.Time{}, time.Time{}, false
	}
	return from, to, true
}

func (h *BotHandler) billingOverview(c *gin.Context) {
	store, ok := h.billingStore(c)
	if !ok {
		return
	}
	now := time.Now().Local()
	rolling := c.Query("hours") == "24"
	fromDay, toDay, ok := billingRangeParam(c, now)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	settings, err := store.BillingSettings(ctx)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_overview", err, "", nil)
		return
	}
	today := now.Format(billing.DayLayout)
	windowStart, windowEnd := fromDay.Format(billing.DayLayout), toDay.Format(billing.DayLayout)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format(billing.DayLayout)
	// 今日和本月始终读日账本，滚动 24 小时的区间合计和排行另从调用日志读取。
	rows, err := store.BillingDaily(ctx, billing.SpendFilter{ProfileID: botProfileScope(c)}, min(windowStart, monthStart), max(windowEnd, today))
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_overview", err, "", nil)
		return
	}
	out := billingOverview{Settings: settings, From: windowStart, To: windowEnd, Daily: []billingDay{}}
	models, groups, purposes, profiles, providers := map[string]*billingSlice{}, map[string]*billingSlice{}, map[string]*billingSlice{}, map[string]*billingSlice{}, map[string]*billingSlice{}
	slice := func(target map[string]*billingSlice, key string, build func() billingSlice) *billingSlice {
		if target[key] == nil {
			item := build()
			item.Key = key
			target[key] = &item
		}
		return target[key]
	}
	addToWindow := func(row billing.DailyRow) {
		out.Window.add(row)
		slice(models, row.Model, func() billingSlice { return billingSlice{} }).add(row)
		purpose := row.Purpose
		if purpose == "" {
			purpose = "unlabeled"
		}
		slice(purposes, purpose, func() billingSlice { return billingSlice{} }).add(row)
		// 行按时间升序，后来的名字覆盖先前的。
		provider := slice(providers, row.ProviderID, func() billingSlice { return billingSlice{} })
		provider.add(row)
		if row.ProviderName != "" {
			provider.Name = row.ProviderName
		}
		slice(profiles, row.ProfileID, func() billingSlice { return billingSlice{ProfileID: row.ProfileID, Platform: row.Platform} }).add(row)
		if row.GroupID != "" {
			key := row.ProfileID + "\x00" + row.GroupID
			slice(groups, key, func() billingSlice {
				return billingSlice{ProfileID: row.ProfileID, Platform: row.Platform, GroupID: row.GroupID}
			}).add(row)
		}
	}
	daily := map[string]*billingDay{}
	if !rolling {
		for day := fromDay; !day.After(toDay); day = day.AddDate(0, 0, 1) {
			out.Daily = append(out.Daily, billingDay{Day: day.Format(billing.DayLayout)})
		}
		for index := range out.Daily {
			daily[out.Daily[index].Day] = &out.Daily[index]
		}
	}
	for _, row := range rows {
		if row.Day >= monthStart && row.Day <= today {
			out.Month.add(row)
		}
		if row.Day == today {
			out.Today.add(row)
		}
		if day := daily[row.Day]; day != nil {
			day.add(row)
			addToWindow(row)
		}
	}
	if rolling {
		reader, ok := store.(billingHourlyReader)
		if !ok {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "计费存储不支持按小时统计"})
			return
		}
		hourly, err := reader.BillingHourly(ctx, h.billingPricer(settings), botProfileScope(c), fromDay, toDay)
		if err != nil {
			h.writeError(c, http.StatusInternalServerError, "billing_hourly", err, "", nil)
			return
		}
		for start := fromDay; start.Before(toDay); start = start.Add(time.Hour) {
			out.Hourly = append(out.Hourly, billingHour{Start: start, End: start.Add(time.Hour)})
		}
		for _, row := range hourly {
			index := int(row.Start.Sub(fromDay) / time.Hour)
			out.Hourly[index].add(row.DailyRow)
			addToWindow(row.DailyRow)
		}
	}
	out.ByModel, out.ByGroup, out.ByPurpose, out.ByProfile = sortedBillingSlices(models), sortedBillingSlices(groups), sortedBillingSlices(purposes), sortedBillingSlices(profiles)
	out.ByProvider = sortedBillingSlices(providers)
	c.JSON(http.StatusOK, out)
}

func sortedBillingSlices(items map[string]*billingSlice) []billingSlice {
	out := make([]billingSlice, 0, len(items))
	for _, item := range items {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalMicros != out[j].TotalMicros {
			return out[i].TotalMicros > out[j].TotalMicros
		}
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// billingPriceRow 是价格表的一行。倍率按供应商分，所以同一模型经几个供应商调用过就
// 拆成几行，各自算单价；没调用过的模型（只有覆盖价或现查的）一行，供应商为空。
type billingPriceRow struct {
	Model string `json:"model"`
	// ProviderID 是答出调用的供应商（配置档）ID，ProviderName 是区间里最后一次记账时
	// 它的名字；直连或没调用过时为空。
	ProviderID   string `json:"provider_id,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	// Calls 和 CostMicros 是近 90 天的用量，按它排序，常用模型排在前面。
	Calls         int64 `json:"calls"`
	CostMicros    int64 `json:"cost_micros"`
	UnpricedCalls int64 `json:"unpriced_calls"`
	PlanCalls     int64 `json:"plan_calls"`
	// PlanReferenceMicros 是套餐调用按开放平台价的折算值，费用页与 CostMicros 合起来显示。
	PlanReferenceMicros int64 `json:"plan_reference_micros,omitempty"`
	// Plan 非空表示近 90 天有调用走了包月套餐；Reference 是对应开放平台模型的按量价，
	// 只作参考。
	Plan          *llm.PlanModel         `json:"plan,omitempty"`
	Reference     *llm.ModelPrice        `json:"reference,omitempty"`
	ReferenceFrom string                 `json:"reference_provider,omitempty"`
	Priced        bool                   `json:"priced"`
	Rate          *billing.Rate          `json:"rate,omitempty"`
	Catalog       *llm.ModelPrice        `json:"catalog,omitempty"`
	CatalogFrom   string                 `json:"catalog_provider,omitempty"`
	Override      *billing.PriceOverride `json:"override,omitempty"`
}

// billingPrices 列出近 90 天用过的模型（按供应商拆行）和所有覆盖价，各自的生效单价
// 和目录参考价。带 model 参数时额外查这个模型（供添加覆盖价时看参考价）。
func (h *BotHandler) billingPrices(c *gin.Context) {
	store, ok := h.billingStore(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	settings, err := store.BillingSettings(ctx)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_prices", err, "", nil)
		return
	}
	now := time.Now().Local()
	rows, err := store.BillingDaily(ctx, billing.SpendFilter{}, now.AddDate(0, 0, -89).Format(billing.DayLayout), now.Format(billing.DayLayout))
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_prices", err, "", nil)
		return
	}
	byKey := map[string]*billingPriceRow{}
	// rowsByModel 记每个模型（小写）拆出的行，覆盖价按模型生效，要挂到它的每一行上。
	rowsByModel := map[string][]string{}
	order := []string{}
	add := func(model, providerID string) *billingPriceRow {
		model = strings.TrimSpace(model)
		modelKey := strings.ToLower(model)
		if modelKey == "" {
			return nil
		}
		key := modelKey + "\x00" + providerID
		if byKey[key] == nil {
			byKey[key] = &billingPriceRow{Model: model, ProviderID: providerID}
			order = append(order, key)
			rowsByModel[modelKey] = append(rowsByModel[modelKey], key)
		}
		return byKey[key]
	}
	for _, row := range rows {
		if item := add(row.Model, strings.TrimSpace(row.ProviderID)); item != nil {
			item.Calls += row.Calls
			item.CostMicros += row.CostMicros
			item.UnpricedCalls += row.UnpricedCalls
			item.PlanCalls += row.PlanCalls
			item.PlanReferenceMicros += row.PlanReferenceMicros
			// 行按时间升序，后来的名字覆盖先前的。
			if row.ProviderName != "" {
				item.ProviderName = row.ProviderName
			}
		}
	}
	for index := range settings.Overrides {
		override := settings.Overrides[index]
		modelKey := strings.ToLower(strings.TrimSpace(override.Model))
		if len(rowsByModel[modelKey]) == 0 {
			add(override.Model, "")
		}
		for _, key := range rowsByModel[modelKey] {
			byKey[key].Override = &override
		}
	}
	if query := strings.TrimSpace(c.Query("model")); len(rowsByModel[strings.ToLower(query)]) == 0 {
		add(query, "")
	}
	pricer := h.billingPricer(settings)
	out := make([]billingPriceRow, 0, len(order))
	for _, key := range order {
		item := byKey[key]
		if pricer.Plan != nil {
			if plan, ok := pricer.Plan(item.ProviderID, item.Model); ok {
				item.Plan = &plan
				if price, provider, ok := llm.LookupCanonicalPrice(plan.Canonical); ok && plan.Canonical != "" {
					item.Reference, item.ReferenceFrom = &price, provider
				}
			}
		}
		if rate, ok := pricer.RateFor(item.ProviderID, item.Model); ok {
			item.Priced, item.Rate = true, &rate
		}
		if price, provider, ok := llm.LookupModelPrice(item.Model); ok {
			item.Catalog, item.CatalogFrom = &price, provider
		}
		out = append(out, *item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		if left, right := strings.ToLower(out[i].Model), strings.ToLower(out[j].Model); left != right {
			return left < right
		}
		return out[i].ProviderID < out[j].ProviderID
	})
	c.JSON(http.StatusOK, gin.H{"settings": settings, "models": out})
}

func (h *BotHandler) billingBackfill(c *gin.Context) {
	store, ok := h.billingStore(c)
	if !ok {
		return
	}
	backfiller, ok := h.logs.(billingBackfiller)
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "计费存储不支持回填"})
		return
	}
	days, ok := billingDaysParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	settings, err := store.BillingSettings(ctx)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_backfill", err, "", nil)
		return
	}
	now := time.Now().Local()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(days - 1))
	result, err := backfiller.BackfillBillingDaily(ctx, h.billingPricer(settings), since, now)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "billing_backfill", err, "", nil)
		return
	}
	if invalidator, ok := h.runtime.(billingSettingsInvalidator); ok {
		invalidator.InvalidateBillingSettings()
	}
	c.JSON(http.StatusOK, result)
}
