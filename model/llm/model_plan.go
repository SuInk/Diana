// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import "strings"

// PlanModel 是包月套餐（编程套餐、Token 套餐）里的一个模型。这类服务按月收费，
// models.dev 不给单次单价；Canonical 是它对应的开放平台模型（如 moonshotai/kimi-k3），
// 费用页拿那边的按量价折算一个参考值，看套餐值不值。
type PlanModel struct {
	// Provider 是 models.dev 里的套餐服务商 ID，如 kimi-code-plan-cn。
	Provider  string `json:"provider"`
	Canonical string `json:"canonical,omitempty"`
}

// LookupPlanModel 判断这套配置调这个模型是不是走包月套餐：按配置的 API 地址认出
// models.dev 里的服务商（同主机时路径对得上的优先，智谱开放平台和编程套餐就这样区分），
// 第一家登记了这个模型的说了算——它是套餐服务商且没给这个模型标价，就算套餐调用。
// 只看模型名分不出来：glm-5.3 在开放平台按量计价，在编程套餐里同名却是包月的。
func LookupPlanModel(cfg ProviderConfig, model string) (PlanModel, bool) {
	data := sharedModelsDevCatalog.load()
	return sharedModelsDevCatalog.lookupPlanModel(cfg, model, func(provider, model string) bool {
		return data.prices.provided(data.source, provider, model)
	})
}

func (c *ModelsDevCatalog) lookupPlanModel(cfg ProviderConfig, model string, priced func(provider, model string) bool) (PlanModel, bool) {
	model = strings.TrimSpace(model)
	if c == nil || model == "" {
		return PlanModel{}, false
	}
	catalog, apis := c.data()
	for _, provider := range modelsDevProviderIDs(cfg, apis) {
		info, ok := catalogModel(catalog[provider], model)
		if !ok {
			continue
		}
		if !isPlanProvider(provider) || priced(provider, info.ID) {
			return PlanModel{}, false
		}
		return PlanModel{Provider: provider, Canonical: strings.TrimSpace(info.CanonicalModelID)}, true
	}
	return PlanModel{}, false
}

func catalogModel(models map[string]ModelInfo, id string) (ModelInfo, bool) {
	if info, ok := models[id]; ok {
		return info, true
	}
	for key, info := range models {
		if strings.EqualFold(key, id) {
			return info, true
		}
	}
	return ModelInfo{}, false
}

// isPlanProvider 认 models.dev 里套餐服务商的命名：kimi-code-plan-cn、zai-coding-plan、
// alibaba-token-plan、stepfun-step-plan……都带一段独立的 plan。
func isPlanProvider(provider string) bool {
	for _, part := range strings.Split(strings.ToLower(provider), "-") {
		if part == "plan" {
			return true
		}
	}
	return false
}

// LookupCanonicalPrice 查套餐模型对应开放平台模型的按量价。canonical 形如
// 「服务商/模型」，先取那家服务商自己的标价；那家没标价时退回按模型 ID 查原厂价。
// 不能直接拿整串去查：「moonshotai/kimi-k3」这个 ID 在 OpenRouter 也登记着，价不一样。
func LookupCanonicalPrice(canonical string) (ModelPrice, string, bool) {
	data := sharedModelsDevCatalog.load()
	return data.prices.lookupCanonical(data.source, canonical)
}

func (x *modelPriceIndex) lookupCanonical(source []byte, canonical string) (ModelPrice, string, bool) {
	canonical = strings.ToLower(strings.TrimSpace(canonical))
	provider, id, ok := strings.Cut(canonical, "/")
	if !ok || provider == "" || id == "" {
		return x.lookup(source, canonical)
	}
	x.once.Do(func() { x.byID = decodeModelPriceIndex(source) })
	for _, candidate := range x.byID[id] {
		if candidate.provider == provider {
			return candidate.price, candidate.provider, true
		}
	}
	return x.lookup(source, id)
}

// provided 说 models.dev 里这家服务商有没有给这个模型标价。
func (x *modelPriceIndex) provided(source []byte, provider, model string) bool {
	x.once.Do(func() { x.byID = decodeModelPriceIndex(source) })
	for _, candidate := range x.byID[strings.ToLower(model)] {
		if candidate.provider == provider {
			return true
		}
	}
	return false
}
