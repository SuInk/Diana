// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/llm"
)

func newBillingTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// 同一天同一维度的调用累加进一行；汇总按机器人、群过滤，日期两端都含。
func TestBillingDailyAccumulatesAndFilters(t *testing.T) {
	store := newBillingTestStore(t)
	ctx := context.Background()
	rows := []billing.DailyRow{
		{Day: "2026-12-01", ProfileID: "qq", GroupID: "200", Model: "m", Calls: 1, InputTokens: 10, CostMicros: 100},
		{Day: "2026-12-01", ProfileID: "qq", GroupID: "200", Model: "m", Calls: 1, InputTokens: 5, CostMicros: 50},
		{Day: "2026-12-02", ProfileID: "qq", GroupID: "201", Model: "m", Calls: 1, CostMicros: 7},
		{Day: "2026-12-03", ProfileID: "tg", Model: "m", Calls: 1, CostMicros: 1000, UnpricedCalls: 1},
	}
	for _, row := range rows {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	all, err := store.BillingDaily(ctx, billing.SpendFilter{}, "2026-12-01", "2026-12-03")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Calls != 2 || all[0].InputTokens != 15 || all[0].CostMicros != 150 {
		t.Fatalf("rows = %#v", all)
	}
	checks := []struct {
		filter   billing.SpendFilter
		from, to string
		want     int64
	}{
		{billing.SpendFilter{}, "2026-12-01", "2026-12-03", 1157},
		{billing.SpendFilter{ProfileID: "qq"}, "2026-12-01", "2026-12-03", 157},
		{billing.SpendFilter{GroupID: "200"}, "2026-12-01", "2026-12-03", 150},
		{billing.SpendFilter{}, "2026-12-02", "2026-12-02", 7},
	}
	for _, check := range checks {
		rows, err := store.BillingDaily(ctx, check.filter, check.from, check.to)
		var got int64
		for _, row := range rows {
			got += row.CostMicros
		}
		if err != nil || got != check.want {
			t.Errorf("%#v %s..%s = %d (%v), want %d", check.filter, check.from, check.to, got, err, check.want)
		}
	}
	// 同一维度换了供应商分开记；同一供应商改名后，汇总行的名字跟着更新。
	for _, row := range []billing.DailyRow{
		{Day: "2026-12-05", Model: "m", ProviderID: "p1", ProviderName: "旧名", Calls: 1},
		{Day: "2026-12-05", Model: "m", ProviderID: "p1", ProviderName: "新名", Calls: 1},
		{Day: "2026-12-05", Model: "m", ProviderID: "p2", ProviderName: "备用", Calls: 1},
	} {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	providers, err := store.BillingDaily(ctx, billing.SpendFilter{}, "2026-12-05", "2026-12-05")
	if err != nil || len(providers) != 2 || providers[0].ProviderName != "新名" || providers[0].Calls != 2 || providers[1].ProviderID != "p2" {
		t.Fatalf("providers = %#v %v", providers, err)
	}
	if err := store.AddBillingDaily(ctx, billing.DailyRow{Day: "12/01"}); err == nil {
		t.Fatal("非法日期应当拒绝")
	}
}

// 设置存进去再读出来一致；没存过读默认值；不合法的拒绝保存。
func TestBillingSettingsRoundTrip(t *testing.T) {
	store := newBillingTestStore(t)
	ctx := context.Background()
	settings, err := store.BillingSettings(ctx)
	if err != nil || settings.Currency != billing.CurrencyUSD || settings.Multiplier != 1 {
		t.Fatalf("default = %#v %v", settings, err)
	}
	want := billing.Settings{Currency: "cny", CNYPerUSD: 7.1, Multiplier: 0.8,
		Overrides: []billing.PriceOverride{{Model: "m", Input: 1, Output: 2}}}
	if err := store.SaveBillingSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := store.BillingSettings(ctx)
	if err != nil || got.Currency != billing.CurrencyCNY || got.Multiplier != 0.8 || len(got.Overrides) != 1 {
		t.Fatalf("got = %#v %v", got, err)
	}
	if err := store.SaveBillingSettings(ctx, billing.Settings{Currency: "EUR"}); err == nil {
		t.Fatal("不支持的币种应当拒绝")
	}
}

// 回填只补汇总表里没有的日子，已有日子不动，反复回填不重复计数；日志里已经带金额的
// 直接用，不带的按现价折算，查不到价的记未定价。
func TestBackfillBillingDailyFillsOnlyMissingDays(t *testing.T) {
	store := newBillingTestStore(t)
	ctx := context.Background()
	day1 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	logs := []applog.Entry{
		{Action: "llm_usage", CreatedAt: day1, Metadata: map[string]any{"profile_id": "qq", "group_id": "200", "session_kind": "group", "model": "priced", "input_tokens": 1000, "output_tokens": 0, "provider_id": "p1", "provider_name": "中转"}},
		{Action: "llm_usage", CreatedAt: day1, Metadata: map[string]any{"profile_id": "qq", "group_id": "300", "session_kind": "private", "model": "mystery", "input_tokens": 10}},
		{Action: "llm_usage", CreatedAt: day1, Metadata: map[string]any{"profile_id": "qq", "model": "priced", "input_tokens": 1, "cost_micros": 42}},
		{Action: "llm_usage", CreatedAt: day2, Metadata: map[string]any{"profile_id": "qq", "model": "priced", "input_tokens": 1000}},
	}
	for _, entry := range logs {
		entry.Kind, entry.Level, entry.Message = applog.KindOperation, applog.LevelInfo, "x"
		if err := store.AppendLog(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	// 第二天已经有实时记的账，回填不该碰。
	if err := store.AddBillingDaily(ctx, billing.DailyRow{Day: day2.Format(billing.DayLayout), ProfileID: "qq", Model: "priced", Calls: 1, CostMicros: 5}); err != nil {
		t.Fatal(err)
	}
	pricer := billing.Pricer{Lookup: func(model string) (llm.ModelPrice, string, bool) {
		if model == "priced" {
			return llm.ModelPrice{Input: 2, Output: 2}, "openai", true
		}
		return llm.ModelPrice{}, "", false
	}}
	since, until := day1.Add(-12*time.Hour), day2.Add(12*time.Hour)
	for range 2 {
		filled, err := store.BackfillBillingDaily(ctx, pricer, since, until)
		if err != nil {
			t.Fatal(err)
		}
		_ = filled
	}
	rows, err := store.BillingDaily(ctx, billing.SpendFilter{}, day1.Format(billing.DayLayout), day2.Format(billing.DayLayout))
	if err != nil {
		t.Fatal(err)
	}
	var day1Cost, day1Unpriced, day1Calls, day2Cost int64
	privateGroup, providerKept := false, false
	for _, row := range rows {
		if row.Day == day1.Format(billing.DayLayout) {
			day1Cost += row.CostMicros
			day1Unpriced += row.UnpricedCalls
			day1Calls += row.Calls
			if row.ProviderID == "p1" && row.ProviderName == "中转" && row.CostMicros == 2000 {
				providerKept = true
			}
			if row.GroupID == "300" {
				privateGroup = true
			}
		} else {
			day2Cost += row.CostMicros
		}
	}
	if day1Cost != 2000+42 || day1Unpriced != 1 || day1Calls != 3 || day2Cost != 5 || privateGroup || !providerKept {
		t.Fatalf("day1 cost=%d unpriced=%d calls=%d day2=%d privateGroup=%v rows=%#v", day1Cost, day1Unpriced, day1Calls, day2Cost, privateGroup, rows)
	}
}
