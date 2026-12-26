// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/storage"
	"github.com/gin-gonic/gin"
)

func newBillingTestRouter(t *testing.T) (*gin.Engine, *storage.SQLiteStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	handler := &BotHandler{logs: store, sqlite: store}
	router := gin.New()
	handler.registerBillingRoutes(router, "/api/assistant")
	return router, store
}

func billingRequest(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	return recorder
}

// 保存时校验并回填默认值；不合法的设置返回 400，库里的不变。
func TestBillingSettingsEndpointValidates(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ok := billingRequest(router, http.MethodPut, "/api/assistant/billing/settings", `{"currency":"CNY","overrides":[{"model":" relay-model ","input":1,"output":2}]}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", ok.Code, ok.Body.String())
	}
	bad := billingRequest(router, http.MethodPut, "/api/assistant/billing/settings", `{"overrides":[{"model":"x","input":-1}]}`)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "单价") {
		t.Fatalf("status=%d body=%s", bad.Code, bad.Body.String())
	}
	settings, err := store.BillingSettings(context.Background())
	if err != nil || settings.Currency != billing.CurrencyCNY || len(settings.Overrides) != 1 || settings.Overrides[0].Model != "relay-model" || settings.Multiplier != 1 {
		t.Fatalf("settings=%#v err=%v", settings, err)
	}
}

// 总览按区间逐日补齐空白日，今日/本月/区间各算各的；区间参数校验。
func TestBillingOverviewAggregates(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ctx := context.Background()
	now := time.Now().Local()
	today := now.Format(billing.DayLayout)
	for _, row := range []billing.DailyRow{
		{Day: today, ProfileID: "qq", GroupID: "200", Purpose: "reply", Model: "m1", ProviderID: "p1", ProviderName: "主中转", Calls: 2, CostMicros: 3_000_000},
		{Day: today, ProfileID: "qq", Purpose: "", Model: "m2", Calls: 1, UnpricedCalls: 1},
		{Day: "2020-01-15", ProfileID: "qq", Model: "old", Calls: 1, CostMicros: 7},
	} {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	get := func(query string) (billingOverview, int) {
		result := billingRequest(router, http.MethodGet, "/api/assistant/billing/overview"+query, "")
		var overview billingOverview
		_ = json.Unmarshal(result.Body.Bytes(), &overview)
		return overview, result.Code
	}
	overview, code := get("?from=" + now.AddDate(0, 0, -6).Format(billing.DayLayout) + "&to=" + today)
	if code != http.StatusOK {
		t.Fatalf("status=%d", code)
	}
	if len(overview.Daily) != 7 || overview.Daily[6].Day != today || overview.Daily[6].CostMicros != 3_000_000 {
		t.Fatalf("daily=%#v", overview.Daily)
	}
	if overview.Today.Calls != 3 || overview.Today.UnpricedCalls != 1 || overview.Month.CostMicros != 3_000_000 || overview.Window.CostMicros != 3_000_000 {
		t.Fatalf("today=%#v month=%#v window=%#v", overview.Today, overview.Month, overview.Window)
	}
	if len(overview.ByGroup) != 1 || overview.ByGroup[0].GroupID != "200" || len(overview.ByModel) != 2 || overview.ByModel[0].Key != "m1" {
		t.Fatalf("groups=%#v models=%#v", overview.ByGroup, overview.ByModel)
	}
	if len(overview.ByPurpose) != 2 || overview.ByPurpose[1].Key != "unlabeled" {
		t.Fatalf("purposes=%#v", overview.ByPurpose)
	}
	if len(overview.ByProvider) != 2 || overview.ByProvider[0].Key != "p1" || overview.ByProvider[0].Name != "主中转" || overview.ByProvider[1].Key != "" {
		t.Fatalf("providers=%#v", overview.ByProvider)
	}
	// 过去的整月：区间里只有那天的记录，今日和本月照旧按当前时间算。
	past, code := get("?from=2020-01-01&to=2020-01-31")
	if code != http.StatusOK || past.Window.CostMicros != 7 || len(past.Daily) != 31 || past.Today.CostMicros != 3_000_000 {
		t.Fatalf("past=%d %#v", code, past.Window)
	}
	// 不传参数默认近 30 天。
	if defaults, _ := get(""); len(defaults.Daily) != 30 || defaults.To != today {
		t.Fatalf("default range=%s..%s (%d)", defaults.From, defaults.To, len(defaults.Daily))
	}
	for _, query := range []string{"?from=2026-13-01", "?from=2026-02-01&to=2026-01-01", "?from=2020-01-01&to=2026-01-01"} {
		if _, code := get(query); code != http.StatusBadRequest {
			t.Fatalf("%s status=%d", query, code)
		}
	}
}

// 套餐调用按开放平台价折算的值计入统一花费 total_micros，排行也按它排；按量花费
// cost_micros 仍只含按量计费的调用。
func TestBillingOverviewFoldsPlanReferenceIntoTotal(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ctx := context.Background()
	today := time.Now().Local().Format(billing.DayLayout)
	for _, row := range []billing.DailyRow{
		{Day: today, ProfileID: "qq", Purpose: "reply", Model: "metered", ProviderID: "relay", Calls: 1, CostMicros: 1_000_000},
		{Day: today, ProfileID: "qq", Purpose: "judge", Model: "k3", ProviderID: "kimi", Calls: 4, PlanCalls: 4, PlanReferenceMicros: 2_500_000},
	} {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	result := billingRequest(router, http.MethodGet, "/api/assistant/billing/overview?from="+today+"&to="+today, "")
	var overview billingOverview
	if err := json.Unmarshal(result.Body.Bytes(), &overview); err != nil || result.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v", result.Code, err)
	}
	if overview.Window.TotalMicros != 3_500_000 || overview.Window.CostMicros != 1_000_000 || overview.Today.TotalMicros != 3_500_000 || overview.Daily[0].TotalMicros != 3_500_000 {
		t.Fatalf("window=%#v today=%#v daily=%#v", overview.Window, overview.Today, overview.Daily)
	}
	if len(overview.ByModel) != 2 || overview.ByModel[0].Key != "k3" || overview.ByModel[0].TotalMicros != 2_500_000 {
		t.Fatalf("models=%#v", overview.ByModel)
	}
	if overview.ByProvider[0].Key != "kimi" || overview.ByPurpose[0].Key != "judge" {
		t.Fatalf("providers=%#v purposes=%#v", overview.ByProvider, overview.ByPurpose)
	}
}

// 价格表列出用过的模型和覆盖价，标明来源；未定价的模型 priced 为 false。
func TestBillingPricesListsUsedAndOverriddenModels(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ctx := context.Background()
	today := time.Now().Local().Format(billing.DayLayout)
	_ = store.AddBillingDaily(ctx, billing.DailyRow{Day: today, Model: "gpt-4o", Calls: 5})
	_ = store.AddBillingDaily(ctx, billing.DailyRow{Day: today, Model: "mystery-model-xyz", Calls: 1, UnpricedCalls: 1})
	_ = store.SaveBillingSettings(ctx, billing.Settings{Overrides: []billing.PriceOverride{{Model: "my-relay", Input: 1, Output: 2}}})
	result := billingRequest(router, http.MethodGet, "/api/assistant/billing/prices", "")
	var body struct {
		Models []billingPriceRow `json:"models"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	byModel := map[string]billingPriceRow{}
	for _, row := range body.Models {
		byModel[row.Model] = row
	}
	if row := byModel["gpt-4o"]; !row.Priced || row.Rate == nil || row.Rate.Source != billing.SourceModelsDev || row.Calls != 5 {
		t.Fatalf("gpt-4o=%#v", row)
	}
	if row := byModel["mystery-model-xyz"]; row.Priced {
		t.Fatalf("mystery=%#v", row)
	}
	if row := byModel["my-relay"]; !row.Priced || row.Override == nil || row.Rate.Source != billing.SourceOverride {
		t.Fatalf("override=%#v", row)
	}
	if body.Models[0].Model != "gpt-4o" {
		t.Fatalf("按用量排序：%#v", body.Models[0])
	}
}

// 供应商倍率随设置一起保存和读回；越界返回 400，库里的不变。
func TestBillingSettingsSavesProviderMultipliers(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ok := billingRequest(router, http.MethodPut, "/api/assistant/billing/settings", `{"multiplier":0.9,"provider_multipliers":{" relay ":0.5,"free":0}}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", ok.Code, ok.Body.String())
	}
	bad := billingRequest(router, http.MethodPut, "/api/assistant/billing/settings", `{"provider_multipliers":{"relay":120}}`)
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "relay") {
		t.Fatalf("status=%d body=%s", bad.Code, bad.Body.String())
	}
	read := billingRequest(router, http.MethodGet, "/api/assistant/billing/settings", "")
	var settings billing.Settings
	if err := json.Unmarshal(read.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Multiplier != 0.9 || len(settings.ProviderMultipliers) != 2 || settings.ProviderMultipliers["relay"] != 0.5 {
		t.Fatalf("settings=%#v", settings)
	}
	if value, ok := settings.ProviderMultipliers["free"]; !ok || value != 0 {
		t.Fatalf("供应商倍率 0 要原样保留：%#v", settings.ProviderMultipliers)
	}
	stored, _ := store.BillingSettings(context.Background())
	if stored.ProviderMultipliers["relay"] != 0.5 {
		t.Fatalf("stored=%#v", stored)
	}
}

// 同一模型经不同供应商调用过就拆行，各按自己的倍率定价；覆盖价按模型挂到每一行。
func TestBillingPricesSplitsRowsByProvider(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ctx := context.Background()
	today := time.Now().Local().Format(billing.DayLayout)
	for _, row := range []billing.DailyRow{
		{Day: today, Model: "gpt-4o", ProviderID: "relay", ProviderName: "演示中转", Calls: 5},
		{Day: today, Model: "gpt-4o", ProviderID: "official", ProviderName: "演示直连", Calls: 2},
		{Day: today, Model: "my-relay", ProviderID: "relay", Calls: 1},
		{Day: today, Model: "my-relay", ProviderID: "official", Calls: 1},
	} {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.SaveBillingSettings(ctx, billing.Settings{
		Multiplier:          1,
		ProviderMultipliers: map[string]float64{"relay": 0.5},
		Overrides:           []billing.PriceOverride{{Model: "my-relay", Input: 1, Output: 2}},
	})
	result := billingRequest(router, http.MethodGet, "/api/assistant/billing/prices", "")
	var body struct {
		Models []billingPriceRow `json:"models"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	rows := map[string]billingPriceRow{}
	for _, row := range body.Models {
		rows[row.Model+"/"+row.ProviderID] = row
	}
	if len(body.Models) != 4 {
		t.Fatalf("models=%#v", body.Models)
	}
	relay, official := rows["gpt-4o/relay"], rows["gpt-4o/official"]
	if relay.Rate == nil || relay.Rate.Multiplier != 0.5 || !relay.Rate.ProviderMultiplier || relay.Calls != 5 || relay.ProviderName != "演示中转" {
		t.Fatalf("relay=%#v rate=%#v", relay, relay.Rate)
	}
	if official.Rate == nil || official.Rate.Multiplier != 1 || official.Rate.ProviderMultiplier || official.Calls != 2 {
		t.Fatalf("official=%#v rate=%#v", official, official.Rate)
	}
	for _, key := range []string{"my-relay/relay", "my-relay/official"} {
		if row := rows[key]; row.Override == nil || row.Rate == nil || row.Rate.Source != billing.SourceOverride {
			t.Fatalf("%s=%#v", key, row)
		}
	}
	if body.Models[0].Model != "gpt-4o" || body.Models[0].ProviderID != "relay" {
		t.Fatalf("按用量排序：%#v", body.Models[0])
	}
}

func TestBillingOverviewLast24Hours(t *testing.T) {
	router, store := newBillingTestRouter(t)
	ctx := context.Background()
	now := time.Now()
	for _, item := range []struct {
		profile string
		age     time.Duration
		values  map[string]any
	}{
		{"a", 23*time.Hour + 30*time.Minute, map[string]any{"cost_micros": 11, "price": billing.Rate{Input: 0.15, CacheRead: 0.05}}},
		{"a", 30 * time.Minute, map[string]any{"cost_plan": "plan", "plan_reference_micros": 17, "plan_reference_price": billing.Rate{Input: 0.25, CacheRead: 0.05}}},
		{"b", time.Hour, map[string]any{"cost_micros": 50}},
		{"a", 25 * time.Hour, map[string]any{"cost_micros": 100}},
	} {
		meta := item.values
		meta["profile_id"], meta["group_id"], meta["session_kind"] = item.profile, "200", "group"
		meta["model"], meta["provider_id"], meta["purpose"] = "m", "p", "reply"
		meta["input_tokens"], meta["cached_input_tokens"] = 100, 40
		if err := store.AppendLog(ctx, storage.AppLogEntry{Action: "llm_usage", CreatedAt: now.Add(-item.age), Metadata: meta, Message: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AddBillingDaily(ctx, billing.DailyRow{Day: now.Format(billing.DayLayout), ProfileID: "a", Calls: 7, CostMicros: 99}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/assistant/billing/overview?hours=24&profile=a"
	result := billingRequest(router, http.MethodGet, path, "")
	var overview billingOverview
	if err := json.Unmarshal(result.Body.Bytes(), &overview); err != nil || result.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v body=%s", result.Code, err, result.Body.String())
	}
	if len(overview.Daily) != 0 || len(overview.Hourly) != 24 || overview.Hourly[23].End.Sub(overview.Hourly[0].Start) != 24*time.Hour ||
		overview.Hourly[0].TotalMicros != 11 || overview.Hourly[1].Calls != 0 || overview.Hourly[23].TotalMicros != 17 {
		t.Fatalf("hourly=%#v", overview.Hourly)
	}
	if overview.Window.CachedMicros != 4 || overview.Window.UncachedMicros != 24 || overview.Hourly[0].CachedMicros != 2 || overview.Hourly[23].UncachedMicros != 15 {
		t.Fatalf("split=%#v", overview.Window)
	}
	if overview.Window.Calls != 2 || overview.Window.TotalMicros != 28 || overview.Window.CachedInputTokens != 80 || overview.Today.Calls != 7 || overview.Month.TotalMicros != 99 {
		t.Fatalf("window=%#v today=%#v month=%#v", overview.Window, overview.Today, overview.Month)
	}
	for _, items := range [][]billingSlice{overview.ByModel, overview.ByGroup, overview.ByProvider, overview.ByProfile, overview.ByPurpose} {
		if len(items) != 1 || items[0].billingAmount != overview.Window {
			t.Fatalf("items=%#v", items)
		}
	}
	for _, query := range []string{"?hours=1", "?hours=24&from=2026-12-01"} {
		if got := billingRequest(router, http.MethodGet, "/api/assistant/billing/overview"+query, ""); got.Code != http.StatusBadRequest {
			t.Fatalf("query=%s status=%d", query, got.Code)
		}
	}
}
