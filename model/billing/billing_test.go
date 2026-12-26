// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package billing

import (
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func fixedLookup(prices map[string]llm.ModelPrice) LookupFunc {
	return func(model string) (llm.ModelPrice, string, bool) {
		price, ok := prices[model]
		return price, "openai", ok
	}
}

// 未缓存输入、缓存命中、输出各按各的价算；单价是美元/百万 token，记账是微美元。
func TestCostSplitsCachedInput(t *testing.T) {
	rate := Rate{Source: SourceModelsDev, Input: 2, Output: 8, CacheRead: 0.5, Multiplier: 1}
	cost, _ := rate.Cost(Usage{Input: 1000, CachedInput: 400, Output: 100})
	// 600×2 + 400×0.5 + 100×8 = 1200 + 200 + 800
	if cost != 2200 {
		t.Fatalf("cost = %d, want 2200", cost)
	}
}

// 目录没给缓存价时缓存命中按普通输入价算，不能白送。
func TestCostWithoutCachePriceChargesInputRate(t *testing.T) {
	cost, _ := Rate{Source: SourceOverride, Input: 3, Output: 15}.Cost(Usage{Input: 1000, CachedInput: 1000})
	if cost != 3000 {
		t.Fatalf("cost = %d, want 3000", cost)
	}
}

// 倍率只乘目录价；覆盖价是实际成交价，不再打折。
func TestMultiplierOnlyAppliesToCatalogPrice(t *testing.T) {
	pricer := Pricer{
		Settings: Settings{Multiplier: 0.5, Overrides: []PriceOverride{{Model: "Custom-Model", Input: 1, Output: 1}}},
		Lookup:   fixedLookup(map[string]llm.ModelPrice{"gpt-x": {Input: 2, Output: 2}}),
	}
	rate, ok := pricer.RateFor("", "gpt-x")
	if !ok || rate.Source != SourceModelsDev {
		t.Fatalf("rate = %#v ok=%v", rate, ok)
	}
	if cost, _ := rate.Cost(Usage{Input: 1000}); cost != 1000 {
		t.Fatalf("目录价打五折后 cost = %d, want 1000", cost)
	}
	override, ok := pricer.RateFor("", "custom-model")
	if !ok || override.Source != SourceOverride {
		t.Fatalf("覆盖价不分大小写匹配：%#v ok=%v", override, ok)
	}
	if cost, _ := override.Cost(Usage{Input: 1000}); cost != 1000 {
		t.Fatalf("覆盖价不该乘倍率，cost = %d", cost)
	}
}

// 覆盖价优先于目录价。
func TestOverrideWinsOverCatalog(t *testing.T) {
	pricer := Pricer{
		Settings: Settings{Overrides: []PriceOverride{{Model: "gpt-x", Input: 9, Output: 9, PerCall: 0.01}}},
		Lookup:   fixedLookup(map[string]llm.ModelPrice{"gpt-x": {Input: 2, Output: 2}}),
	}
	rate, _ := pricer.RateFor("", "gpt-x")
	cost, applied := rate.Cost(Usage{Input: 1000})
	if applied.Source != SourceOverride || cost != 9000+10000 {
		t.Fatalf("cost = %d applied = %#v", cost, applied)
	}
}

// 查不到价返回未定价，而不是 0 元。
func TestUnknownModelIsUnpriced(t *testing.T) {
	if _, ok := (Pricer{Lookup: fixedLookup(nil)}).RateFor("", "mystery"); ok {
		t.Fatal("未知模型应当未定价")
	}
}

// 输入超过 20 万 token 时整次调用换到长上下文那一档，记下的单价也是那一档。
func TestLongContextTier(t *testing.T) {
	pricer := Pricer{Lookup: fixedLookup(map[string]llm.ModelPrice{"g": {Input: 1, Output: 2, Over200K: &llm.ModelPriceTier{Input: 2, Output: 4}}})}
	rate, _ := pricer.RateFor("", "g")
	short, _ := rate.Cost(Usage{Input: 200_000})
	if short != 200_000 {
		t.Fatalf("short = %d", short)
	}
	long, applied := rate.Cost(Usage{Input: 200_001, Output: 10})
	if long != 400_002+40 || applied.Input != 2 {
		t.Fatalf("long = %d applied = %#v", long, applied)
	}
}

func TestNormalizeFillsDefaultsAndValidates(t *testing.T) {
	settings, err := Settings{}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Currency != CurrencyCNY || settings.CNYPerUSD != DefaultCNYPerUSD || settings.Multiplier != 1 {
		t.Fatalf("defaults = %#v", settings)
	}
	cases := map[string]Settings{
		"币种":     {Currency: "EUR"},
		"重复":     {Overrides: []PriceOverride{{Model: "a", Input: 1}, {Model: "A", Input: 2}}},
		"负价":     {Overrides: []PriceOverride{{Model: "a", Input: -1}}},
		"空模型名":   {Overrides: []PriceOverride{{Input: 1}}},
		"倍率":     {Multiplier: -1},
		"汇率":     {CNYPerUSD: 5000},
		"供应商倍率":  {ProviderMultipliers: map[string]float64{"relay": 101}},
		"供应商负倍率": {ProviderMultipliers: map[string]float64{"relay": -0.1}},
		"供应商空ID": {ProviderMultipliers: map[string]float64{" ": 0.5}},
	}
	for name, input := range cases {
		if _, err := input.Normalize(); err == nil {
			t.Errorf("%s: 应当校验失败", name)
		}
	}
}

// 生效顺序：按模型的覆盖价 > 该供应商的倍率 > 默认倍率。没列出的供应商和直连调用
// （供应商为空）用默认倍率；供应商单独设 0 表示免费，不当成没填。
func TestProviderMultiplierPrecedence(t *testing.T) {
	pricer := Pricer{
		Settings: Settings{
			Multiplier:          0.8,
			ProviderMultipliers: map[string]float64{"relay": 0.5, "free": 0},
			Overrides:           []PriceOverride{{Model: "fixed", Input: 3}},
		},
		Lookup: fixedLookup(map[string]llm.ModelPrice{"gpt-x": {Input: 2}, "fixed": {Input: 2}}),
	}
	usage := Usage{Input: 1_000_000}
	cases := []struct {
		provider, model string
		want            int64
		own             bool
	}{
		{"relay", "gpt-x", 1_000_000, true},
		{" relay ", "gpt-x", 1_000_000, true},
		{"official", "gpt-x", 1_600_000, false},
		{"", "gpt-x", 1_600_000, false},
		{"free", "gpt-x", 0, true},
		{"relay", "fixed", 3_000_000, false},
	}
	for _, tc := range cases {
		charge := pricer.Charge(tc.provider, tc.model, usage)
		if charge.Rate == nil || charge.CostMicros != tc.want || charge.Rate.ProviderMultiplier != tc.own {
			t.Errorf("%q/%s: charge = %#v rate = %#v, want %d own=%v", tc.provider, tc.model, charge, charge.Rate, tc.want, tc.own)
		}
	}
}

// 没有供应商倍率的老配置：所有供应商都按默认倍率，和以前一模一样；默认倍率没填按 1。
func TestLegacySettingsUseGlobalMultiplier(t *testing.T) {
	lookup := fixedLookup(map[string]llm.ModelPrice{"gpt-x": {Input: 2}})
	for _, settings := range []Settings{{Multiplier: 0.5}, {}} {
		want := int64(2_000_000)
		if settings.Multiplier != 0 {
			want = int64(2_000_000 * settings.Multiplier)
		}
		for _, provider := range []string{"", "relay"} {
			if charge := (Pricer{Settings: settings, Lookup: lookup}).Charge(provider, "gpt-x", Usage{Input: 1_000_000}); charge.CostMicros != want {
				t.Errorf("multiplier=%v provider=%q cost = %d, want %d", settings.Multiplier, provider, charge.CostMicros, want)
			}
		}
	}
	normalized, err := Settings{}.Normalize()
	if err != nil || normalized.ProviderMultipliers == nil || len(normalized.ProviderMultipliers) != 0 {
		t.Fatalf("normalized = %#v err = %v", normalized, err)
	}
}

// 记账顺序：覆盖价 > 包月套餐 > 目录价。套餐调用不计花费，按开放平台价给参考值，
// 不乘目录价倍率；对应模型查不到价时只记套餐、不折算。
func TestChargePrecedenceAndPlanReference(t *testing.T) {
	pricer := Pricer{
		Settings: Settings{Multiplier: 0.5, Overrides: []PriceOverride{{Model: "glm-5.3", Input: 1}}},
		Lookup:   fixedLookup(map[string]llm.ModelPrice{"k3": {Input: 100, Output: 100}, "glm-5.3": {Input: 100}}),
		Plan: func(providerID, model string) (llm.PlanModel, bool) {
			if providerID != "kimi" {
				return llm.PlanModel{}, false
			}
			canonical := map[string]string{"k3": "moonshotai/kimi-k3", "glm-5.3": "zhipuai/glm-5.3"}[model]
			return llm.PlanModel{Provider: "kimi-code-plan-cn", Canonical: canonical}, true
		},
		Reference: func(canonical string) (llm.ModelPrice, string, bool) {
			return llm.ModelPrice{Input: 3, Output: 15, CacheRead: 0.3}, "moonshotai", canonical == "moonshotai/kimi-k3"
		},
	}
	usage := Usage{Input: 1000, CachedInput: 400, Output: 100}

	plan := pricer.Charge("kimi", "k3", usage)
	// 600×3 + 400×0.3 + 100×15 = 3420，不乘 0.5。
	if plan.CostParts != (CostParts{CachedMicros: 120, UncachedMicros: 1800, OutputMicros: 1500}) {
		t.Fatalf("plan split = %#v", plan.CostParts)
	}
	if plan.Plan != "kimi-code-plan-cn" || plan.CostMicros != 0 || plan.Unpriced || plan.Reference == nil || plan.ReferenceMicros != 3420 || plan.Reference.Source != SourcePlanReference {
		t.Fatalf("plan = %#v", plan)
	}
	// 覆盖价优先于套餐：填了就是实际成交价。
	if override := pricer.Charge("kimi", "glm-5.3", usage); override.Plan != "" || override.Rate == nil || override.CostMicros != 1000 {
		t.Fatalf("override = %#v", override)
	}
	// 别的供应商调同名模型照目录价算。
	if catalog := pricer.Charge("relay", "k3", usage); catalog.Plan != "" || catalog.CostMicros != (100*1000+100*100)/2 {
		t.Fatalf("catalog = %#v", catalog)
	}
	unrated := Pricer{Plan: pricer.Plan, Reference: pricer.Reference}.Charge("kimi", "kimi-for-coding", usage)
	if unrated.Plan == "" || unrated.Reference != nil || unrated.Unpriced {
		t.Fatalf("unrated = %#v", unrated)
	}
	var row DailyRow
	row.AddCharge(plan, 1)
	row.AddCharge(unrated, 2)
	row.AddCharge(Charge{Unpriced: true}, 1)
	if row.PlanCalls != 3 || row.PlanReferenceMicros != 3420 || row.PlanUnratedCalls != 2 || row.UnpricedCalls != 1 || row.CostMicros != 0 {
		t.Fatalf("row = %#v", row)
	}
}

// 合计重算：按次价乘次数，长上下文分档按平均每次的输入判断。
func TestChargeCallsUsesPerCallAverage(t *testing.T) {
	pricer := Pricer{
		Settings: Settings{Overrides: []PriceOverride{{Model: "per-call", Input: 1, PerCall: 0.01}}},
		Lookup: fixedLookup(map[string]llm.ModelPrice{
			"tiered": {Input: 1, Over200K: &llm.ModelPriceTier{Input: 2}},
		}),
	}
	if got := pricer.ChargeCalls("", "per-call", Usage{Input: 1000}, 3); got.CostMicros != 1000+30_000 || got.PerCallMicros != 30_000 || got.UncachedMicros != 1000 {
		t.Fatalf("per-call = %d", got.CostMicros)
	}
	// 两次各 15 万：合计 30 万超线，但每次都没超，按低档。
	if got := pricer.ChargeCalls("", "tiered", Usage{Input: 300_000}, 2); got.CostMicros != 300_000 {
		t.Fatalf("tier low = %d", got.CostMicros)
	}
	if got := pricer.ChargeCalls("", "tiered", Usage{Input: 500_000}, 2); got.CostMicros != 1_000_000 {
		t.Fatalf("tier high = %d", got.CostMicros)
	}
}

func TestChargeBreakdownKeepsBilledTotal(t *testing.T) {
	pricer := Pricer{Settings: Settings{Multiplier: 0.5}, Lookup: fixedLookup(map[string]llm.ModelPrice{
		"m": {Input: 2, CacheRead: 0.5, Output: 8, Over200K: &llm.ModelPriceTier{Input: 4, CacheRead: 1, Output: 16}},
	})}
	for _, tc := range []struct {
		usage Usage
		parts CostParts
	}{
		{Usage{Input: 1000, CachedInput: 400, Output: 100}, CostParts{CachedMicros: 100, UncachedMicros: 600, OutputMicros: 400}},
		{Usage{Input: 200001, CachedInput: 10, Output: 2}, CostParts{CachedMicros: 5, UncachedMicros: 399982, OutputMicros: 16}},
		{Usage{Input: 1, CachedInput: 2, Output: 1}, CostParts{OutputMicros: 4}},
	} {
		charge := pricer.Charge("", "m", tc.usage)
		if charge.CostParts != tc.parts || charge.CachedMicros+charge.UncachedMicros+charge.OutputMicros+charge.PerCallMicros != charge.CostMicros {
			t.Fatalf("usage=%#v charge=%#v", tc.usage, charge)
		}
	}
}
