// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

// ModalityImage 是模型清单 input_modalities 里「能收图」那一项。
const ModalityImage = "image"

// ModelAcceptsImageInput 报告这套配置下 model 能不能直接收图。
//
// 手动设置过能力的以手动为准；没设置的看同步下来的模型清单（同步时已用 models.dev
// 补过模态）。清单里查不到这个模型、或者没标输入模态时返回 false：不按模型名猜，
// 宁可多走一次描述，也不把图发给收不了图的模型。
func (cfg ProviderConfig) ModelAcceptsImageInput(model string) bool {
	info, ok := cfg.ModelInfoFor(model)
	if !ok {
		return false
	}
	if info.CapabilitiesOverride != nil {
		return containsModality(info.CapabilitiesOverride.InputModalities, ModalityImage)
	}
	return containsModality(info.InputModalities, ModalityImage)
}
