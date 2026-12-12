// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"log"
	"slices"
	"strings"
	"sync"
)

var (
	reasoningEffortOrder           = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	loggedReasoningEffortAdjustSet sync.Map
)

func knownReasoningEfforts(values []string) []string {
	var out []string
	for _, effort := range reasoningEffortOrder {
		if slices.Contains(values, effort) {
			out = append(out, effort)
		}
	}
	return out
}

// ReasoningEfforts uses provider-specific metadata first. For private gateways,
// prefer the canonical publisher, otherwise require catalog entries to agree.
// Unknown/ambiguous models remain unrestricted; never infer limits from a prefix.
func (c *ModelsDevCatalog) ReasoningEfforts(cfg ProviderConfig, model string) []string {
	data := c.load()
	catalog := data.providers
	for _, provider := range modelsDevProviderIDs(cfg, data.apis) {
		if info, ok := catalog[provider][model]; ok && len(info.ReasoningEfforts) > 0 {
			return slices.Clone(info.ReasoningEfforts)
		}
	}
	data.reasoningOnce.Do(func() {
		data.reasoningIndex = map[string][]string{}
		data.canonicalReasoningIndex = map[string][]string{}
		for provider, models := range catalog {
			for id, info := range models {
				if len(info.ReasoningEfforts) == 0 {
					continue
				}
				canonicalProvider, canonicalID, _ := strings.Cut(info.CanonicalModelID, "/")
				if canonicalProvider == provider && canonicalID == id {
					data.canonicalReasoningIndex[id] = slices.Clone(info.ReasoningEfforts)
					data.canonicalReasoningIndex[info.CanonicalModelID] = slices.Clone(info.ReasoningEfforts)
				}
				for _, key := range []string{id, bareModelName(id)} {
					previous, exists := data.reasoningIndex[key]
					if !exists {
						data.reasoningIndex[key] = slices.Clone(info.ReasoningEfforts)
					} else if !slices.Equal(previous, info.ReasoningEfforts) {
						data.reasoningIndex[key] = nil
					}
				}
			}
		}
	})
	// 网关常给模型加前缀（devin/gpt-6-sol），去掉前缀后同样先认官方发布方。
	for _, key := range []string{model, bareModelName(model)} {
		if efforts := data.canonicalReasoningIndex[key]; len(efforts) > 0 {
			return slices.Clone(efforts)
		}
	}
	if efforts, exists := data.reasoningIndex[model]; exists {
		return slices.Clone(efforts)
	}
	return slices.Clone(data.reasoningIndex[bareModelName(model)])
}

func (cfg ProviderConfig) SupportedReasoningEfforts(model string) []string {
	// 用户给这个模型手动选了档位，就只认这些，任何协议都一样。
	if info, ok := cfg.modelOverride(model); ok && len(info.ReasoningEffortsOverride) > 0 {
		return slices.Clone(info.ReasoningEffortsOverride)
	}
	return cfg.CatalogReasoningEfforts(model)
}

// CatalogReasoningEfforts 是不看手动设置时的档位：models.dev 优先，再退到上游
// 模型清单。「编辑模型」靠它显示目录档位，手动设过档位后也能看到原值。
func (cfg ProviderConfig) CatalogReasoningEfforts(model string) []string {
	// These are wire effort values, not Gemini budgets or Anthropic thinking modes.
	if !cfg.Provider.IsOpenAICompatible() || isDeepSeekTarget(cfg, model) {
		return nil
	}
	if efforts := SharedModelsDevCatalog().ReasoningEfforts(cfg, model); len(efforts) > 0 {
		return efforts
	}
	for _, info := range cfg.Models {
		// 手动设过档位时，前端会把 reasoning_efforts 也写成手动值，不能当目录用。
		if info.ID == model && len(info.ReasoningEffortsOverride) == 0 {
			return knownReasoningEfforts(info.ReasoningEfforts)
		}
	}
	return nil
}

// ResolveReasoningEffort preserves the saved preference and clamps only this
// request, after selecting its actual model (including failover candidates).
func (cfg ProviderConfig) ResolveReasoningEffort(model, requested string) string {
	index := slices.Index(reasoningEffortOrder, requested)
	if index < 0 { // Empty means upstream default; invalid values remain validation errors.
		return requested
	}
	supported := cfg.SupportedReasoningEfforts(model)
	if len(supported) == 0 || slices.Contains(supported, requested) {
		return requested
	}
	effective := supported[len(supported)-1]
	for _, effort := range reasoningEffortOrder[index:] {
		if slices.Contains(supported, effort) {
			effective = effort
			break
		}
	}
	if _, loaded := loggedReasoningEffortAdjustSet.LoadOrStore(model+"\x00"+requested+"\x00"+effective, struct{}{}); !loaded {
		log.Printf("llm: reasoning effort adjusted model=%q requested=%q effective=%q", model, requested, effective)
	}
	return effective
}

// EnrichReasoningModels also decorates old saved lists on read, without requiring
// a new /models request or changing user configuration or context limits.
func EnrichReasoningModels(cfg ProviderConfig, models []ModelInfo) []ModelInfo {
	out := slices.Clone(models)
	for i := range out {
		out[i].ReasoningEfforts = cfg.SupportedReasoningEfforts(out[i].ID)
		out[i].CatalogReasoningEfforts = cfg.CatalogReasoningEfforts(out[i].ID)
	}
	return out
}
