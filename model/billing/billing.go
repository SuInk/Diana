// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package billing 把模型调用的 token 用量折算成钱，供费用统计使用。
//
// 口径：
//
//   - 金额一律按美元记，单位是微美元（1e-6 USD）的整数。上游价目表都是美元；人民币
//     只是界面上按汇率换算的显示方式，汇率改了历史金额不跟着变。
//   - 单价是每百万 token 的美元价。优先用费用页里手动填的覆盖价，其次是随版本打包的
//     models.dev 原厂价（乘答出调用的供应商的倍率，没单独设就用默认倍率）；都查不到
//     记为「未定价」，不记成 0——0 会被当成免费调用。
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
	CurrencyUSD     = "USD"
	CurrencyCNY     = "CNY"
	defaultCurrency = CurrencyCNY
)

// DefaultCNYPerUSD 是没填汇率时的人民币换算率，只影响显示。
const DefaultCNYPerUSD = 7.2

// 价格来源。
const (
	SourceOverride  = "override"
	SourceModelsDev = "models.dev"
	// SourcePlanReference 是包月套餐调用的按量折算参考价：取开放平台同款模型的
	// models.dev 原厂价，不乘倍率。账本里不计入按量花费，费用页汇总时并入统一显示的花费。
	SourcePlanReference = "plan-reference"
)

// Settings 是整个实例共用的计费设置。价格按模型算，与机器人无关，所以不分机器人存。
type Settings struct {
	// Currency 是界面显示用的币种：USD 或 CNY。
	Currency string `json:"currency"`
	// CNYPerUSD 是人民币显示时的汇率。
	CNYPerUSD float64 `json:"cny_per_usd"`
	// Multiplier 是默认倍率，乘在 models.dev 查到的原厂价上，表达中转站的折扣或加价，
	// 比如 0.5 表示按原厂价五折。手动覆盖价是实际成交价，不再乘倍率。
	Multiplier float64 `json:"multiplier"`
	// ProviderMultipliers 按供应商（配置档 ID）单独设的倍率，没列出的供应商用默认倍率。
	// 不同中转站折扣不同，同一模型走哪家就按哪家的倍率算。
	ProviderMultipliers map[string]float64 `json:"provider_multipliers"`
	Overrides           []PriceOverride    `json:"overrides"`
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
	return Settings{Currency: defaultCurrency, CNYPerUSD: DefaultCNYPerUSD, Multiplier: 1, ProviderMultipliers: map[string]float64{}, Overrides: []PriceOverride{}}
}

const (
	maxOverrides  = 500
	maxProviders  = 500
	maxUnitPrice  = 10_000 // 美元/百万 token，再高多半是单位填错了
	maxMultiplier = 100
)

// Normalize 补默认值、去空白，并校验每一项；返回的设置可以直接保存。
func (s Settings) Normalize() (Settings, error) {
	out := s
	out.Currency = strings.ToUpper(strings.TrimSpace(out.Currency))
	if out.Currency == "" {
		out.Currency = defaultCurrency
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
	if len(out.ProviderMultipliers) > maxProviders {
		return s, fmt.Errorf("供应商倍率最多 %d 条", maxProviders)
	}
	providers := make(map[string]float64, len(out.ProviderMultipliers))
	for id, value := range out.ProviderMultipliers {
		id = strings.TrimSpace(id)
		if id == "" {
			return s, fmt.Errorf("供应商倍率缺少供应商 ID")
		}
		// 与默认倍率不同，这里 0 是明确填的值（免费渠道），不当成没填。
		if !finite(value) || value < 0 || value > maxMultiplier {
			return s, fmt.Errorf("供应商 %s 的倍率需在 0 到 %d 之间", id, maxMultiplier)
		}
		providers[id] = value
	}
	out.ProviderMultipliers = providers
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
	// Multiplier 只对 models.dev 价生效，记下来方便复核；是供应商单独设的倍率时
	// ProviderMultiplier 为 true。
	Multiplier         float64 `json:"multiplier,omitempty"`
	ProviderMultiplier bool    `json:"provider_multiplier,omitempty"`
	// ApproximatedBy 非空表示目录里没有原名，是去掉思考档位后缀按这个型号近似的价。
	ApproximatedBy string `json:"approximated_by,omitempty"`
	// over200K 是长上下文那一档，不随记录保存：保存的是实际用到的那一档。
	over200K *llm.ModelPriceTier
}

// LookupFunc 按模型名查目录价，测试里可以换掉。
type LookupFunc func(model string) (llm.ModelPrice, string, bool)

// PlanFunc 判断某个供应商（配置档 ID）调这个模型是不是走包月套餐。
type PlanFunc func(providerID, model string) (llm.PlanModel, bool)

// Pricer 按设置给模型定价。零值可用，查的是内置 models.dev 快照。
type Pricer struct {
	Settings Settings
	Lookup   LookupFunc
	// Plan 为空时不识别包月套餐，查不到价的一律算未定价。
	Plan PlanFunc
	// Reference 查套餐模型对应开放平台模型的按量价，为空时用内置快照。
	Reference LookupFunc
}

// MultiplierFor 返回某个供应商（配置档 ID）生效的倍率和它是不是单独设的；没单独设
// 或 providerID 为空时用默认倍率。
func (s Settings) MultiplierFor(providerID string) (float64, bool) {
	if value, ok := s.ProviderMultipliers[strings.TrimSpace(providerID)]; ok {
		return value, true
	}
	if s.Multiplier == 0 {
		return 1, false
	}
	return s.Multiplier, false
}

// RateFor 返回经 providerID 这个供应商调用模型时的单价；ok 为 false 表示未定价。
// 手动覆盖价按模型生效，与供应商无关；目录价乘该供应商的倍率。
func (p Pricer) RateFor(providerID, model string) (Rate, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return Rate{}, false
	}
	if rate, ok := p.overrideRate(model); ok {
		return rate, true
	}
	lookup := p.Lookup
	if lookup == nil {
		lookup = llm.LookupModelPrice
	}
	price, provider, ok := lookup(model)
	if !ok {
		return Rate{}, false
	}
	multiplier, own := p.Settings.MultiplierFor(providerID)
	return Rate{
		Source: SourceModelsDev, Provider: provider, Multiplier: multiplier, ProviderMultiplier: own, ApproximatedBy: price.ApproximatedBy,
		Input: price.Input, Output: price.Output, CacheRead: price.CacheRead, over200K: price.Over200K,
	}, true
}

func (p Pricer) overrideRate(model string) (Rate, bool) {
	for _, item := range p.Settings.Overrides {
		if strings.EqualFold(item.Model, model) {
			return Rate{Source: SourceOverride, Input: item.Input, Output: item.Output, CacheRead: item.CacheRead, PerCall: item.PerCall}, true
		}
	}
	return Rate{}, false
}

// Charge 是一次调用的记账结果，三选一：有单价（Rate 非空）、包月套餐（Plan 非空）、
// 未定价（Unpriced）。
type Charge struct {
	CostParts
	CostMicros int64
	Rate       *Rate
	Unpriced   bool
	// Plan 是套餐服务商 ID。套餐调用不计入 CostMicros，只在 Reference 非空时给一个按量
	// 折算值 ReferenceMicros（费用页把它并入统一显示的花费）；Reference 为空表示对应的
	// 开放平台模型也查不到价。
	Plan            string
	ReferenceMicros int64
	Reference       *Rate
}

// Charge 给一次调用记账。手动覆盖价优先——填了就是实际成交价，套餐也照它算；其次认
// 包月套餐；最后才查 models.dev 目录价。套餐要先于目录价判断，否则 glm-5.3 这种开放
// 平台也卖的模型会被按量计价。
func (p Pricer) Charge(providerID, model string, usage Usage) Charge {
	return p.ChargeCalls(providerID, model, usage, 1)
}

// ChargeCalls 给同一供应商、同一模型的 calls 次调用合计记账，usage 是这些调用的合计。
// 长上下文分档按平均每次的输入判断，按次价乘次数；单次调用时与 Charge 完全一致。
func (p Pricer) ChargeCalls(providerID, model string, usage Usage, calls int64) Charge {
	model = strings.TrimSpace(model)
	calls = max(calls, 1)
	if rate, ok := p.overrideRate(model); ok && model != "" {
		cost, applied := rate.costCalls(usage, calls)
		return Charge{CostMicros: cost, Rate: &applied, CostParts: applied.SplitCost(usage, cost)}
	}
	if p.Plan != nil && model != "" {
		if plan, ok := p.Plan(strings.TrimSpace(providerID), model); ok {
			charge := Charge{Plan: plan.Provider}
			if rate, ok := p.referenceRate(plan.Canonical); ok {
				charge.ReferenceMicros, rate = rate.costCalls(usage, calls)
				charge.Reference = &rate
				charge.CostParts = rate.SplitCost(usage, charge.ReferenceMicros)
			}
			return charge
		}
	}
	rate, ok := p.RateFor(providerID, model)
	if !ok {
		return Charge{Unpriced: true}
	}
	cost, applied := rate.costCalls(usage, calls)
	return Charge{CostMicros: cost, Rate: &applied, CostParts: applied.SplitCost(usage, cost)}
}

func (r Rate) costCalls(usage Usage, calls int64) (int64, Rate) {
	if calls <= 1 {
		return r.Cost(usage)
	}
	if r.over200K != nil && usage.Input/calls <= longContextThreshold {
		r.over200K = nil
	}
	perCall := r.PerCall
	r.PerCall = 0
	// 平均输入超过分档线时合计必然也超过，Cost 会换到高一档；按次价单独乘次数。
	cost, applied := r.Cost(usage)
	applied.PerCall = perCall
	return cost + int64(math.Round(perCall*MicrosPerUSD*float64(calls))), applied
}

func (p Pricer) referenceRate(canonical string) (Rate, bool) {
	if strings.TrimSpace(canonical) == "" {
		return Rate{}, false
	}
	lookup := p.Reference
	if lookup == nil {
		lookup = llm.LookupCanonicalPrice
	}
	price, provider, ok := lookup(canonical)
	if !ok {
		return Rate{}, false
	}
	return Rate{
		Source: SourcePlanReference, Provider: provider,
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
	// 默认倍率的 0 是没填（按 1 算）；供应商单独设的 0 是免费渠道。
	if applied.Source == SourceModelsDev && (applied.Multiplier > 0 || applied.ProviderMultiplier) {
		micros *= applied.Multiplier
	}
	return int64(math.Round(micros)), applied
}

// CostParts 拆分实际记账金额（含套餐折算），没有历史单价的部分留在总额里。
type CostParts struct {
	CachedMicros   int64 `json:"cached_micros"`
	UncachedMicros int64 `json:"uncached_micros"`
	OutputMicros   int64 `json:"output_micros"`
	PerCallMicros  int64 `json:"per_call_micros"`
}

func (p *CostParts) Add(other CostParts) {
	p.CachedMicros += other.CachedMicros
	p.UncachedMicros += other.UncachedMicros
	p.OutputMicros += other.OutputMicros
	p.PerCallMicros += other.PerCallMicros
}

// SplitCost 使用记账时已选定的价格档位。累计取整再相减，保证各段之和等于原账单，
// 按次价包含多次调用时也直接取账单扣除 Token 费用后的余数。
func (r Rate) SplitCost(usage Usage, total int64) CostParts {
	if total <= 0 {
		return CostParts{}
	}
	r.PerCall = 0
	cached := min(max(usage.CachedInput, 0), max(usage.Input, 0))
	hit, _ := r.Cost(Usage{Input: cached, CachedInput: cached})
	input, _ := r.Cost(Usage{Input: usage.Input, CachedInput: cached})
	tokens, _ := r.Cost(usage)
	if hit < 0 || hit > input || input > tokens || tokens > total {
		return CostParts{}
	}
	return CostParts{CachedMicros: hit, UncachedMicros: input - hit, OutputMicros: tokens - input, PerCallMicros: total - tokens}
}

// MicrosToUSD 把记账单位换成美元。
func MicrosToUSD(micros int64) float64 { return float64(micros) / MicrosPerUSD }

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }
