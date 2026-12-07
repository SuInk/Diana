// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/tidwall/sjson"
)

// 单个模型的手动设置：最大输入、最大输出、可选思考档位、思考怎么发、每档自定义
// 请求体。它们都只按完整模型 ID 匹配（和 ContextWindowOverride 一样），不能把不同
// 命名空间下的同名模型当成一项。没设时一律沿用提供商级设置和按模型名的自动规则。

// ReasoningMode 是思考参数的发送方式。空值是自动：按协议和模型名折算
// （reasoning_params.go、openai_compatible.go 里的 DeepSeek 分支）。
const (
	// ReasoningModeEffort 只发档位：Chat 是 reasoning_effort，Responses 是 reasoning.effort。
	ReasoningModeEffort = "reasoning_effort"
	// ReasoningModeThinkingType 发 thinking: {type: enabled|disabled}（GLM、Kimi 等）。
	ReasoningModeThinkingType = "thinking_type"
	// ReasoningModeEnableThinking 发 enable_thinking: true|false（Qwen、硅基流动等）。
	ReasoningModeEnableThinking = "enable_thinking"
	// ReasoningModeAnthropicAdaptive 发 adaptive 思考 + output_config.effort。
	ReasoningModeAnthropicAdaptive = "anthropic_adaptive"
	// ReasoningModeAnthropicBudget 发 thinking.budget_tokens（Claude 4.5 及更早）。
	ReasoningModeAnthropicBudget = "anthropic_budget"
	// ReasoningModeAnthropicEffort 只发 output_config.effort（思考关不掉的模型）。
	ReasoningModeAnthropicEffort = "anthropic_effort"
	// ReasoningModeCustomOnly 不发任何内置字段，只合并每档自定义 JSON。
	ReasoningModeCustomOnly = "custom_only"
)

var (
	openAIReasoningModes    = []string{ReasoningModeEffort, ReasoningModeThinkingType, ReasoningModeEnableThinking, ReasoningModeCustomOnly}
	anthropicReasoningModes = []string{ReasoningModeAnthropicAdaptive, ReasoningModeAnthropicBudget, ReasoningModeAnthropicEffort, ReasoningModeCustomOnly}
	geminiReasoningModes    = []string{ReasoningModeCustomOnly}
)

// reasoningModesFor 列出每种协议可选的发送方式；不在表里的取值按自动处理。
func reasoningModesFor(provider Provider) []string {
	switch {
	case provider.IsOpenAICompatible():
		return openAIReasoningModes
	case provider == ProviderAnthropic:
		return anthropicReasoningModes
	case provider == ProviderGemini:
		return geminiReasoningModes
	}
	return nil
}

func knownReasoningMode(mode string) bool {
	return slices.Contains(openAIReasoningModes, mode) || slices.Contains(anthropicReasoningModes, mode)
}

// normalizeModelOverrides 规整单个模型的手动设置。档位按从低到高排好，认不出的
// 档位丢掉；自定义 JSON 的档位键小写，空串丢掉。
func normalizeModelOverrides(model ModelInfo) ModelInfo {
	model.ReasoningMode = strings.ToLower(strings.TrimSpace(model.ReasoningMode))
	efforts := make([]string, 0, len(model.ReasoningEffortsOverride))
	for _, effort := range model.ReasoningEffortsOverride {
		efforts = append(efforts, normalizeReasoningEffort(effort))
	}
	model.ReasoningEffortsOverride = knownReasoningEfforts(efforts)
	if len(model.ReasoningEffortsOverride) == 0 {
		model.ReasoningEffortsOverride = nil
	}
	if len(model.ReasoningParams) > 0 {
		params := make(map[string]json.RawMessage, len(model.ReasoningParams))
		for effort, raw := range model.ReasoningParams {
			trimmed := strings.TrimSpace(string(raw))
			if trimmed == "" || trimmed == "null" || trimmed == "{}" {
				continue
			}
			params[normalizeReasoningEffort(effort)] = json.RawMessage(trimmed)
		}
		model.ReasoningParams = params
	}
	if len(model.ReasoningParams) == 0 {
		model.ReasoningParams = nil
	}
	return model
}

// validateModelOverrides 校验单个模型的手动设置。
func validateModelOverrides(info ModelInfo) error {
	if info.MaxInputTokensOverride < 0 {
		return fmt.Errorf("llm: model %q max_input_tokens_override must be greater than or equal to 0", info.ID)
	}
	if info.MaxOutputTokensOverride < 0 {
		return fmt.Errorf("llm: model %q max_output_tokens_override must be greater than or equal to 0", info.ID)
	}
	window := info.ContextWindowOverride
	if window > 0 && info.MaxInputTokensOverride > window {
		return fmt.Errorf("llm: model %q max_input_tokens_override cannot exceed context_window_override", info.ID)
	}
	if window > 0 && info.MaxOutputTokensOverride >= window {
		return fmt.Errorf("llm: model %q max_output_tokens_override must be smaller than context_window_override", info.ID)
	}
	if info.ReasoningMode != "" && !knownReasoningMode(info.ReasoningMode) {
		return fmt.Errorf("llm: model %q has unsupported reasoning_mode %q", info.ID, info.ReasoningMode)
	}
	for effort, raw := range info.ReasoningParams {
		if !slices.Contains(reasoningEffortOrder, effort) {
			return fmt.Errorf("llm: model %q reasoning_params has unsupported effort %q", info.ID, effort)
		}
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil || object == nil {
			return fmt.Errorf("llm: model %q reasoning_params[%s] must be a JSON object", info.ID, effort)
		}
	}
	return nil
}

// modelOverride 按完整 ID 找到模型的手动设置。
func (cfg ProviderConfig) modelOverride(model string) (ModelInfo, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = strings.TrimSpace(cfg.Model)
	}
	for _, info := range cfg.Models {
		if strings.TrimSpace(info.ID) == model {
			return info, true
		}
	}
	return ModelInfo{}, false
}

// ModelMaxInputTokens 返回这个模型手动设置的最大输入，0 表示没设。它只收紧单次
// 请求里输入能占的预算，不放大窗口。
func (cfg ProviderConfig) ModelMaxInputTokens(model string) int64 {
	info, _ := cfg.modelOverride(model)
	return info.MaxInputTokensOverride
}

// maxOutputTokensFor 返回这个模型的输出上限：单个模型的设置优先于提供商统一设置。
func (cfg ProviderConfig) maxOutputTokensFor(model string) int64 {
	if info, ok := cfg.modelOverride(model); ok && info.MaxOutputTokensOverride > 0 {
		return info.MaxOutputTokensOverride
	}
	return cfg.MaxOutputTokens
}

// reasoningPlan 是一次请求的思考参数怎么发。
type reasoningPlan struct {
	// mode 是生效的发送方式，空串表示自动（各协议按模型名折算）。
	mode string
	// patch 合并进请求体：先是发送方式生成的字段，再叠上这一档的自定义 JSON。
	// 对象逐层合并，值为 null 的键从请求体里删掉。
	patch map[string]any
}

// auto 报告是否沿用协议原有的按模型名折算。
func (p reasoningPlan) auto() bool { return p.mode == "" }

// reasoningPlanFor 算出 effort 档位在这个模型上怎么发。effort 为空（交给模型默认，
// 或上游拒过思考参数已经摘掉）时什么都不发，自定义 JSON 也不发。
func (cfg ProviderConfig) reasoningPlanFor(provider Provider, format APIFormat, model, effort string) reasoningPlan {
	if effort == "" {
		return reasoningPlan{}
	}
	info, _ := cfg.modelOverride(model)
	plan := reasoningPlan{}
	if slices.Contains(reasoningModesFor(provider), info.ReasoningMode) {
		plan.mode = info.ReasoningMode
	}
	enabled := effort != "none"
	switch plan.mode {
	case ReasoningModeEffort:
		if format == APIFormatChatCompletions {
			plan.patch = map[string]any{"reasoning_effort": effort}
		} else {
			plan.patch = map[string]any{"reasoning": map[string]any{"effort": effort}}
		}
	case ReasoningModeThinkingType:
		kind := "disabled"
		if enabled {
			kind = "enabled"
		}
		plan.patch = map[string]any{"thinking": map[string]any{"type": kind}}
	case ReasoningModeEnableThinking:
		plan.patch = map[string]any{"enable_thinking": enabled}
	}
	if raw, ok := info.ReasoningParams[effort]; ok {
		var custom map[string]any
		if json.Unmarshal(raw, &custom) == nil {
			if plan.patch == nil {
				plan.patch = map[string]any{}
			}
			mergeJSONObject(plan.patch, custom)
		}
	}
	return plan
}

// anthropicFamilyFor 把显式选的 Anthropic 发送方式换成对应的一代，自动时按模型名认。
func anthropicFamilyFor(mode, model string) anthropicModelFamily {
	switch mode {
	case ReasoningModeAnthropicAdaptive:
		return anthropicFamilyCurrent
	case ReasoningModeAnthropicBudget:
		return anthropicFamilyLegacy
	case ReasoningModeAnthropicEffort:
		return anthropicFamilyAlwaysThinking
	}
	return anthropicFamilyOf(model)
}

// mergeJSONObject 把 src 逐层合并进 dst：两边都是对象时递归，否则 src 覆盖。
// null 原样保留，落到请求体时表示删除这个键。
func mergeJSONObject(dst, src map[string]any) {
	for key, value := range src {
		if next, ok := value.(map[string]any); ok {
			if existing, ok := dst[key].(map[string]any); ok {
				mergeJSONObject(existing, next)
				continue
			}
		}
		dst[key] = value
	}
}

// jsonPatchOp 是请求体上的一处修改：path 是 sjson 路径，del 为真时删除这个键。
type jsonPatchOp struct {
	path  string
	value any
	del   bool
}

// flattenJSONPatch 把合并对象展开成逐个叶子的修改，好让 SDK 的 WithJSONSet 也能
// 逐层合并，而不是整个覆盖 thinking 这类已有对象。按路径排序，结果稳定。
func flattenJSONPatch(patch map[string]any) []jsonPatchOp {
	var ops []jsonPatchOp
	var walk func(prefix string, object map[string]any)
	walk = func(prefix string, object map[string]any) {
		for key, value := range object {
			path := prefix + escapeJSONPathKey(key)
			switch typed := value.(type) {
			case map[string]any:
				if len(typed) == 0 {
					ops = append(ops, jsonPatchOp{path: path, value: typed})
					continue
				}
				walk(path+".", typed)
			case nil:
				ops = append(ops, jsonPatchOp{path: path, del: true})
			default:
				ops = append(ops, jsonPatchOp{path: path, value: typed})
			}
		}
	}
	walk("", patch)
	sort.Slice(ops, func(i, j int) bool { return ops[i].path < ops[j].path })
	return ops
}

// escapeJSONPathKey 转义 sjson 路径里有特殊含义的字符。
func escapeJSONPathKey(key string) string {
	var builder strings.Builder
	for _, r := range key {
		switch r {
		case '.', '*', '?', '|', '#', '@', '!', ':', '\\':
			builder.WriteByte('\\')
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

// applyJSONPatch 把合并对象写进已经序列化好的请求体。
func applyJSONPatch(body []byte, patch map[string]any) ([]byte, error) {
	var err error
	for _, op := range flattenJSONPatch(patch) {
		if op.del {
			body, err = sjson.DeleteBytes(body, op.path)
		} else {
			body, err = sjson.SetBytes(body, op.path, op.value)
		}
		if err != nil {
			return nil, fmt.Errorf("llm: apply reasoning params at %q: %w", op.path, err)
		}
	}
	return body, nil
}
