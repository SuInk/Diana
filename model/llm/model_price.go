// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log"
	"sort"
	"strings"
	"sync"
)

// ModelPrice 是每百万 token 的美元单价，取自随版本打包的 models.dev 快照。
// CacheRead 为 0 表示目录没给缓存价，计费时按普通输入价算。
type ModelPrice struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
	// Over200K 是输入超过 20 万 token 时整次调用改用的那一档（Gemini、Claude 长上下文）。
	Over200K *ModelPriceTier `json:"context_over_200k,omitempty"`
	// ApproximatedBy 非空表示目录里没有这个模型名，是去掉思考档位后缀后按这个 ID
	// 近似查到的价。
	ApproximatedBy string `json:"approximated_by,omitempty"`
}

// ModelPriceTier 是分段价里的一档。
type ModelPriceTier struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

// firstPartyPriceProviders 是查价时优先采信的原厂服务商：同一个模型 ID 在
// models.dev 里常被几十家中转、云平台重复登记，各家标价不同，原厂价才是大家默认的
// 「这个模型多少钱」。中转加价或打折由使用者在费用页用倍率或单模型覆盖表达。
var firstPartyPriceProviders = []string{
	"openai", "anthropic", "google", "deepseek", "xai", "mistral", "moonshotai", "zhipuai", "zai",
	"alibaba", "minimax", "xiaomi", "stepfun", "cohere", "openrouter",
}

type priceCandidate struct {
	provider string
	price    ModelPrice
}

type modelPriceIndex struct {
	once sync.Once
	byID map[string][]priceCandidate
}

var sharedModelPriceIndex modelPriceIndex

// LookupModelPrice 按模型 ID 查 models.dev 的单价，返回采信的服务商。ID 不分大小写；
// 带「厂商/」前缀的（OpenRouter 风格）查不到时去掉前缀再查一次。
func LookupModelPrice(model string) (ModelPrice, string, bool) {
	return sharedModelPriceIndex.lookup(modelsDevSnapshot, model)
}

func (x *modelPriceIndex) lookup(source []byte, model string) (ModelPrice, string, bool) {
	x.once.Do(func() { x.byID = decodeModelPriceIndex(source) })
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return ModelPrice{}, "", false
	}
	candidates := x.byID[key]
	if len(candidates) == 0 {
		if slash := strings.LastIndex(key, "/"); slash >= 0 {
			key = key[slash+1:]
			candidates = x.byID[key]
		}
	}
	approximated := ""
	for base := key; len(candidates) == 0; {
		trimmed, ok := trimReasoningSuffix(base)
		if !ok {
			return ModelPrice{}, "", false
		}
		base = trimmed
		candidates, approximated = x.byID[base], base
	}
	chosen := pickPriceCandidate(candidates)
	price := chosen.price
	price.ApproximatedBy = approximated
	return price, chosen.provider, true
}

// reasoningSuffixes 是中转站常把思考档位拼进模型名的后缀（gemini-3.8-flash-high、
// claude-opus-5-5-low）。档位只改请求参数、不改单价，去掉后按原型号近似定价。
// 不含 max：qwen3-max 这类是独立型号；也不含 priority 这类服务等级，那一档实际更贵。
var reasoningSuffixes = []string{"-none", "-minimal", "-low", "-medium", "-high", "-xhigh", "-thinking"}

func trimReasoningSuffix(id string) (string, bool) {
	for _, suffix := range reasoningSuffixes {
		if base, ok := strings.CutSuffix(id, suffix); ok && base != "" {
			return base, true
		}
	}
	return id, false
}

// pickPriceCandidate 先按原厂顺序挑；都不是原厂时取各家标价里出现次数最多的那个
// （中转大多照抄原厂价），票数相同按服务商 ID 字母序，保证同一份快照结果固定。
func pickPriceCandidate(candidates []priceCandidate) priceCandidate {
	for _, provider := range firstPartyPriceProviders {
		for _, candidate := range candidates {
			if candidate.provider == provider {
				return candidate
			}
		}
	}
	type vote struct {
		count int
		first priceCandidate
	}
	votes := map[ModelPrice]*vote{}
	for _, candidate := range candidates {
		key := candidate.price
		key.Over200K = nil
		if votes[key] == nil {
			votes[key] = &vote{first: candidate}
		} else if candidate.provider < votes[key].first.provider {
			votes[key].first = candidate
		}
		votes[key].count++
	}
	var best *vote
	for _, v := range votes {
		if best == nil || v.count > best.count || v.count == best.count && v.first.provider < best.first.provider {
			best = v
		}
	}
	return best.first
}

func decodeModelPriceIndex(source []byte) map[string][]priceCandidate {
	if len(source) == 0 {
		return nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(source))
	if err != nil {
		log.Printf("llm: bundled models.dev prices unreadable: %v", err)
		return nil
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		log.Printf("llm: bundled models.dev prices unreadable: %v", err)
		return nil
	}
	index, err := decodeModelPrices(body)
	if err != nil {
		log.Printf("llm: bundled models.dev prices unreadable: %v", err)
	}
	return index
}

func decodeModelPrices(body []byte) (map[string][]priceCandidate, error) {
	var payload map[string]struct {
		Models map[string]struct {
			Cost *ModelPrice `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	index := map[string][]priceCandidate{}
	providers := make([]string, 0, len(payload))
	for provider := range payload {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	for _, provider := range providers {
		for id, model := range payload[provider].Models {
			// 没标价或标成全 0 的不收：0 元会被当成「免费」静默记账，宁可显示未定价。
			if model.Cost == nil || model.Cost.Input <= 0 && model.Cost.Output <= 0 {
				continue
			}
			key := strings.ToLower(id)
			index[key] = append(index[key], priceCandidate{provider: provider, price: *model.Cost})
		}
	}
	return index, nil
}
