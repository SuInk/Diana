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
	rate, ok := pricer.RateFor("gpt-x")
	if !ok || rate.Source != SourceModelsDev {
		t.Fatalf("rate = %#v ok=%v", rate, ok)
	}
	if cost, _ := rate.Cost(Usage{Input: 1000}); cost != 1000 {
		t.Fatalf("目录价打五折后 cost = %d, want 1000", cost)
	}
	override, ok := pricer.RateFor("custom-model")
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
	rate, _ := pricer.RateFor("gpt-x")
	cost, applied := rate.Cost(Usage{Input: 1000})
	if applied.Source != SourceOverride || cost != 9000+10000 {
		t.Fatalf("cost = %d applied = %#v", cost, applied)
	}
}

// 查不到价返回未定价，而不是 0 元。
func TestUnknownModelIsUnpriced(t *testing.T) {
	if _, ok := (Pricer{Lookup: fixedLookup(nil)}).RateFor("mystery"); ok {
		t.Fatal("未知模型应当未定价")
	}
}

// 输入超过 20 万 token 时整次调用换到长上下文那一档，记下的单价也是那一档。
func TestLongContextTier(t *testing.T) {
	pricer := Pricer{Lookup: fixedLookup(map[string]llm.ModelPrice{"g": {Input: 1, Output: 2, Over200K: &llm.ModelPriceTier{Input: 2, Output: 4}}})}
	rate, _ := pricer.RateFor("g")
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
	if settings.Currency != CurrencyUSD || settings.CNYPerUSD != DefaultCNYPerUSD || settings.Multiplier != 1 {
		t.Fatalf("defaults = %#v", settings)
	}
	cases := map[string]Settings{
		"币种":   {Currency: "EUR"},
		"重复":   {Overrides: []PriceOverride{{Model: "a", Input: 1}, {Model: "A", Input: 2}}},
		"负价":   {Overrides: []PriceOverride{{Model: "a", Input: -1}}},
		"空模型名": {Overrides: []PriceOverride{{Input: 1}}},
		"倍率":   {Multiplier: -1},
		"汇率":   {CNYPerUSD: 5000},
	}
	for name, input := range cases {
		if _, err := input.Normalize(); err == nil {
			t.Errorf("%s: 应当校验失败", name)
		}
	}
}
