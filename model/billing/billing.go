// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package billing 把模型调用的 token 用量折算成钱，供费用统计使用。
//
// 口径：
//
//   - 金额一律按美元记，单位是微美元（1e-6 USD）的整数。上游价目表都是美元；人民币
//     只是界面上按汇率换算的显示方式，汇率改了历史金额不跟着变。
//   - 单价是每百万 token 的美元价。优先用费用页里手动填的覆盖价，其次是随版本打包的
//     models.dev 原厂价；都查不到记为「未定价」，不记成 0——0 会被当成免费调用。
//   - 每次调用记账时把当时用的单价一起存下来，事后改价不改写历史。
package billing

import (
	"fmt"
	"math"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// MicrosPerUSD 是一美元合多少记账单位。
const MicrosPerUSD = 1_000_000

const (
	CurrencyUSD = "USD"
	CurrencyCNY = "CNY"
)

// DefaultCNYPerUSD 是没填汇率时的人民币换算率，只影响显示。
const DefaultCNYPerUSD = 7.2

// 价格来源。
const (
	SourceOverride  = "override"
	SourceModelsDev = "models.dev"
)

// Settings 是整个实例共用的计费设置。价格按模型算，与机器人无关，所以不分机器人存。
type Settings struct {
	// Currency 是界面显示用的币种：USD 或 CNY。
	Currency string `json:"currency"`
	// CNYPerUSD 是人民币显示时的汇率。
	CNYPerUSD float64 `json:"cny_per_usd"`
	// Multiplier 乘在 models.dev 查到的原厂价上，表达中转站的折扣或加价，比如 0.5
	// 表示按原厂价五折。手动覆盖价是实际成交价，不再乘倍率。
	Multiplier float64         `json:"multiplier"`
	Overrides  []PriceOverride `json:"overrides"`
}

// PriceOverride 是手动填的单价，Model 与调用记录里的实际模型名比对，不分大小写。
type PriceOverride struct {
	Model     string  `json:"model"`
	Input     float64 `json:"input"`
	Output    float64 `json:"output"`
	CacheRead float64 `json:"cache_read,omitempty"`
	// PerCall 是按次计费的价格（美元/次），与 token 价相加，适合按次收费的中转或生图。
	PerCall float64 `json:"per_call,omitempty"`
	Note    string  `json:"note,omitempty"`
}

// DefaultSettings 是什么都没配时的设置。
func DefaultSettings() Settings {
	return Settings{Currency: CurrencyUSD, CNYPerUSD: DefaultCNYPerUSD, Multiplier: 1, Overrides: []PriceOverride{}}
}

const (
	maxOverrides  = 500
	maxUnitPrice  = 10_000 // 美元/百万 token，再高多半是单位填错了
	maxMultiplier = 100
)

// Normalize 补默认值、去空白，并校验每一项；返回的设置可以直接保存。
func (s Settings) Normalize() (Settings, error) {
	out := s
	out.Currency = strings.ToUpper(strings.TrimSpace(out.Currency))
	if out.Currency == "" {
		out.Currency = CurrencyUSD
	}
	if out.Currency != CurrencyUSD && out.Currency != CurrencyCNY {
		return s, fmt.Errorf("币种只支持 USD 或 CNY")
	}
	if out.CNYPerUSD == 0 {
		out.CNYPerUSD = DefaultCNYPerUSD
	}
	if !finite(out.CNYPerUSD) || out.CNYPerUSD < 0.01 || out.CNYPerUSD > 1000 {
		return s, fmt.Errorf("汇率需在 0.01 到 1000 之间")
	}
	if out.Multiplier == 0 {
		out.Multiplier = 1
	}
	if !finite(out.Multiplier) || out.Multiplier < 0 || out.Multiplier > maxMultiplier {
		return s, fmt.Errorf("价格倍率需在 0 到 %d 之间", maxMultiplier)
	}
	if len(out.Overrides) > maxOverrides {
		return s, fmt.Errorf("覆盖价最多 %d 条", maxOverrides)
	}
	seen := map[string]bool{}
	overrides := make([]PriceOverride, 0, len(out.Overrides))
	for _, item := range out.Overrides {
		item.Model = strings.TrimSpace(item.Model)
		item.Note = strings.TrimSpace(item.Note)
		if item.Model == "" {
			return s, fmt.Errorf("覆盖价缺少模型名")
		}
		key := strings.ToLower(item.Model)
		if seen[key] {
			return s, fmt.Errorf("模型 %s 的覆盖价重复了", item.Model)
		}
		seen[key] = true
		for _, value := range []float64{item.Input, item.Output, item.CacheRead} {
			if !finite(value) || value < 0 || value > maxUnitPrice {
				return s, fmt.Errorf("模型 %s 的单价需在 0 到 %d 美元/百万 token 之间", item.Model, maxUnitPrice)
			}
		}
		if !finite(item.PerCall) || item.PerCall < 0 || item.PerCall > 100 {
			return s, fmt.Errorf("模型 %s 的按次价需在 0 到 100 美元之间", item.Model)
		}
		overrides = append(overrides, item)
	}
	out.Overrides = overrides
	return out, nil
}

// Rate 是一次调用实际采用的单价，随调用记录一起保存。
type Rate struct {
	Source string `json:"source"`
	// Provider 是 models.dev 里采信的服务商；覆盖价为空。
	Provider  string  `json:"provider,omitempty"`
	Input     float64 `json:"input"`
	Output    float64 `json:"output"`
	CacheRead float64 `json:"cache_read,omitempty"`
	PerCall   float64 `json:"per_call,omitempty"`
	// Multiplier 只对 models.dev 价生效，记下来方便复核。
	Multiplier float64 `json:"multiplier,omitempty"`
	// over200K 是长上下文那一档，不随记录保存：保存的是实际用到的那一档。
	over200K *llm.ModelPriceTier
}

// LookupFunc 按模型名查目录价，测试里可以换掉。
type LookupFunc func(model string) (llm.ModelPrice, string, bool)

// Pricer 按设置给模型定价。零值可用，查的是内置 models.dev 快照。
type Pricer struct {
	Settings Settings
	Lookup   LookupFunc
}

// RateFor 返回模型的单价；ok 为 false 表示未定价。
func (p Pricer) RateFor(model string) (Rate, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return Rate{}, false
	}
	for _, item := range p.Settings.Overrides {
		if strings.EqualFold(item.Model, model) {
			return Rate{Source: SourceOverride, Input: item.Input, Output: item.Output, CacheRead: item.CacheRead, PerCall: item.PerCall}, true
		}
	}
	lookup := p.Lookup
	if lookup == nil {
		lookup = llm.LookupModelPrice
	}
	price, provider, ok := lookup(model)
	if !ok {
		return Rate{}, false
	}
	multiplier := p.Settings.Multiplier
	if multiplier == 0 {
		multiplier = 1
	}
	return Rate{
		Source: SourceModelsDev, Provider: provider, Multiplier: multiplier,
		Input: price.Input, Output: price.Output, CacheRead: price.CacheRead, over200K: price.Over200K,
	}, true
}

// Usage 是一次调用的 token 用量。CachedInput 包含在 Input 里。
type Usage struct {
	Input       int64
	Output      int64
	CachedInput int64
}

// longContextThreshold 是分段价的切换点：输入超过它整次调用按高一档算。
const longContextThreshold = 200_000

// Cost 按单价折算一次调用的费用（微美元），返回实际用到的单价。
func (r Rate) Cost(usage Usage) (int64, Rate) {
	applied := r
	if r.over200K != nil && usage.Input > longContextThreshold {
		applied.Input, applied.Output = r.over200K.Input, r.over200K.Output
		applied.CacheRead = r.over200K.CacheRead
	}
	applied.over200K = nil
	input, output, cached := max(usage.Input, 0), max(usage.Output, 0), max(usage.CachedInput, 0)
	cached = min(cached, input)
	cacheRate := applied.CacheRead
	if cacheRate <= 0 {
		cacheRate = applied.Input
	}
	// 单价是美元/百万 token，记账单位是微美元，两个一百万正好约掉。
	micros := float64(input-cached)*applied.Input + float64(cached)*cacheRate + float64(output)*applied.Output
	micros += applied.PerCall * MicrosPerUSD
	if applied.Source == SourceModelsDev && applied.Multiplier > 0 {
		micros *= applied.Multiplier
	}
	return int64(math.Round(micros)), applied
}

// MicrosToUSD 把记账单位换成美元。
func MicrosToUSD(micros int64) float64 { return float64(micros) / MicrosPerUSD }

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }
