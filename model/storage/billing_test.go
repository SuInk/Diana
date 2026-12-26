// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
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
		{Day: "2026-12-01", ProfileID: "qq", GroupID: "200", Model: "m", Calls: 1, InputTokens: 10, CostMicros: 100, CostParts: billing.CostParts{CachedMicros: 10, UncachedMicros: 50, OutputMicros: 40}},
		{Day: "2026-12-01", ProfileID: "qq", GroupID: "200", Model: "m", Calls: 1, InputTokens: 5, CostMicros: 50, CostParts: billing.CostParts{CachedMicros: 5, UncachedMicros: 25, PerCallMicros: 20}},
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
	if len(all) != 3 || all[0].Calls != 2 || all[0].InputTokens != 15 || all[0].CostMicros != 150 || all[0].CostParts != (billing.CostParts{CachedMicros: 15, UncachedMicros: 75, OutputMicros: 40, PerCallMicros: 20}) {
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
	if err != nil || settings.Currency != billing.CurrencyCNY || settings.Multiplier != 1 {
		t.Fatalf("default = %#v %v", settings, err)
	}
	want := billing.Settings{Currency: "usd", CNYPerUSD: 7.1, Multiplier: 0.8,
		Overrides: []billing.PriceOverride{{Model: "m", Input: 1, Output: 2}}}
	if err := store.SaveBillingSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := store.BillingSettings(ctx)
	if err != nil || got.Currency != billing.CurrencyUSD || got.CNYPerUSD != want.CNYPerUSD || got.Multiplier != 0.8 || len(got.Overrides) != 1 {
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
		if _, err := store.BackfillBillingDaily(ctx, pricer, since, until); err != nil {
			t.Fatal(err)
		}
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

// 套餐调用：补日志时认出套餐（日志里记了 cost_plan 的照用），整行未定价的旧行重算成
// 套餐或覆盖价；部分未定价的行拆不开，不动。反复补齐结果不变。
func TestBackfillBillingDailyPlanAndReprice(t *testing.T) {
	store := newBillingTestStore(t)
	ctx := context.Background()
	day1 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	entries := []applog.Entry{
		{Action: "llm_usage", CreatedAt: day1, Metadata: map[string]any{"profile_id": "qq", "model": "k3", "provider_id": "kimi", "input_tokens": 1000, "output_tokens": 100}},
		{Action: "llm_usage", CreatedAt: day1, Metadata: map[string]any{"profile_id": "qq", "model": "k3", "provider_id": "kimi", "input_tokens": 1, "cost_plan": "kimi-code-plan-cn", "plan_reference_micros": 7}},
	}
	for _, entry := range entries {
		entry.Kind, entry.Level, entry.Message = applog.KindOperation, applog.LevelInfo, "x"
		if err := store.AppendLog(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	day := day2.Format(billing.DayLayout)
	old := []billing.DailyRow{
		// 上线当天按旧规则记成了未定价的套餐调用。
		{Day: day, ProfileID: "qq", Model: "k3", ProviderID: "kimi", Calls: 2, InputTokens: 2000, OutputTokens: 200, UnpricedCalls: 2},
		// 之后才填了覆盖价的模型。
		{Day: day, ProfileID: "qq", Model: "custom", Calls: 1, InputTokens: 1000, UnpricedCalls: 1},
		// 只有一部分未定价：拆不开，不动。
		{Day: day, ProfileID: "qq", Model: "custom", Purpose: "reply", Calls: 2, InputTokens: 1000, CostMicros: 9, UnpricedCalls: 1},
		// 仍然查不到价的保持未定价。
		{Day: day, ProfileID: "qq", Model: "mystery", Calls: 1, InputTokens: 10, UnpricedCalls: 1},
	}
	for _, row := range old {
		if err := store.AddBillingDaily(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	pricer := billing.Pricer{
		Settings: billing.Settings{Overrides: []billing.PriceOverride{{Model: "custom", Input: 1, PerCall: 0.001}}},
		Lookup:   func(string) (llm.ModelPrice, string, bool) { return llm.ModelPrice{}, "", false },
		Plan: func(providerID, model string) (llm.PlanModel, bool) {
			if providerID == "kimi" && model == "k3" {
				return llm.PlanModel{Provider: "kimi-code-plan-cn", Canonical: "moonshotai/kimi-k3"}, true
			}
			return llm.PlanModel{}, false
		},
		Reference: func(canonical string) (llm.ModelPrice, string, bool) {
			return llm.ModelPrice{Input: 3, Output: 15}, "moonshotai", canonical == "moonshotai/kimi-k3"
		},
	}
	since, until := day1.Add(-12*time.Hour), day2.Add(12*time.Hour)
	first, err := store.BackfillBillingDaily(ctx, pricer, since, until)
	if err != nil || first.FilledDays != 1 || first.RepricedRows != 2 {
		t.Fatalf("first = %#v %v", first, err)
	}
	second, err := store.BackfillBillingDaily(ctx, pricer, since, until)
	if err != nil || second.FilledDays != 0 || second.RepricedRows != 0 {
		t.Fatalf("second = %#v %v", second, err)
	}
	rows, err := store.BillingDaily(ctx, billing.SpendFilter{}, day1.Format(billing.DayLayout), day)
	if err != nil {
		t.Fatal(err)
	}
	find := func(day, model, purpose string) billing.DailyRow {
		for _, row := range rows {
			if row.Day == day && row.Model == model && row.Purpose == purpose {
				return row
			}
		}
		t.Fatalf("missing %s %s %q in %#v", day, model, purpose, rows)
		return billing.DailyRow{}
	}
	// 日志补的一天：一条按现规则认成套餐（1000×3+100×15=4500），一条照日志里的 7。
	if got := find(day1.Format(billing.DayLayout), "k3", ""); got.PlanCalls != 2 || got.PlanReferenceMicros != 4500+7 || got.CostMicros != 0 || got.UnpricedCalls != 0 {
		t.Fatalf("day1 k3 = %#v", got)
	}
	// 重算：2000×3+200×15=9000。
	if got := find(day, "k3", ""); got.PlanCalls != 2 || got.PlanReferenceMicros != 9000 || got.UnpricedCalls != 0 || got.CostMicros != 0 {
		t.Fatalf("day2 k3 = %#v", got)
	}
	// 覆盖价：1000×1 + 按次 0.001 美元 = 2000。
	if got := find(day, "custom", ""); got.CostMicros != 2000 || got.UnpricedCalls != 0 {
		t.Fatalf("custom = %#v", got)
	}
	if got := find(day, "custom", "reply"); got.CostMicros != 9 || got.UnpricedCalls != 1 {
		t.Fatalf("partial row should stay = %#v", got)
	}
	if got := find(day, "mystery", ""); got.UnpricedCalls != 1 {
		t.Fatalf("mystery = %#v", got)
	}
}

// v0.9.19 建的汇总表没有套餐三列，打开时补上，旧数据保留。
func TestBillingSchemaAddsPlanColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE llm_cost_daily (
  day TEXT NOT NULL, profile_id TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '', group_id TEXT NOT NULL DEFAULT '',
  purpose TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', provider_id TEXT NOT NULL DEFAULT '', provider_name TEXT NOT NULL DEFAULT '',
  calls INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
  cached_input_tokens INTEGER NOT NULL DEFAULT 0, cost_micros INTEGER NOT NULL DEFAULT 0, unpriced_calls INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL, PRIMARY KEY (day, profile_id, platform, group_id, purpose, model, provider_id));
INSERT INTO llm_cost_daily (day, model, calls, cost_micros, updated_at) VALUES ('2026-12-01', 'old', 3, 11, 0);`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.AddBillingDaily(ctx, billing.DailyRow{Day: "2026-12-01", Model: "k3", Calls: 1, PlanCalls: 1, PlanReferenceMicros: 5}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.BillingDaily(ctx, billing.SpendFilter{}, "2026-12-01", "2026-12-01")
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %#v %v", rows, err)
	}
	for _, row := range rows {
		if row.Model == "old" && (row.Calls != 3 || row.CostMicros != 11 || row.PlanCalls != 0) || row.Model == "k3" && row.PlanReferenceMicros != 5 {
			t.Fatalf("row = %#v", row)
		}
	}
}

func TestBillingHourlyUsesExactWindow(t *testing.T) {
	store := newBillingTestStore(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 23, 35, 27, 123000000, time.Local)
	end := start.Add(24 * time.Hour)
	for _, at := range []time.Time{
		start.Add(-time.Nanosecond), start, start.Add(time.Hour - time.Nanosecond),
		start.Add(time.Hour), end.Add(-time.Nanosecond), end,
	} {
		if err := store.AppendLog(ctx, applog.Entry{
			Action: "llm_usage", CreatedAt: at, Kind: applog.KindOperation, Level: applog.LevelInfo, Message: "x",
			Metadata: map[string]any{"profile_id": "a", "input_tokens": 100, "cached_input_tokens": 60, "cost_micros": 8},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.BillingHourly(ctx, billing.Pricer{}, "", start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || !rows[0].Start.Equal(start) || rows[0].Calls != 2 || rows[0].CachedInputTokens != 120 || rows[0].CostMicros != 16 ||
		!rows[1].Start.Equal(start.Add(time.Hour)) || rows[1].Calls != 1 || !rows[2].Start.Equal(end.Add(-time.Hour)) || rows[2].Calls != 1 {
		t.Fatalf("hourly=%#v", rows)
	}
	daily, err := store.BillingDaily(ctx, billing.SpendFilter{}, start.Format(billing.DayLayout), end.Format(billing.DayLayout))
	if err != nil || len(daily) != 0 {
		t.Fatalf("daily=%#v err=%v", daily, err)
	}
}
