// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import "testing"

// 手动设置的能力优先；清单里没有这个模型、或者没标输入模态时按收不了图处理。
func TestModelAcceptsImageInput(t *testing.T) {
	cfg := ProviderConfig{Models: []ModelInfo{
		{ID: "vendor/vision", InputModalities: []string{"text", "image"}},
		{ID: "text-only", InputModalities: []string{"text"}},
		{ID: "unlabeled"},
		{ID: "overridden", InputModalities: []string{"text", "image"}, CapabilitiesOverride: &ModelCapabilities{InputModalities: []string{"text"}}},
		{ID: "granted", CapabilitiesOverride: &ModelCapabilities{InputModalities: []string{"text", "image"}}},
	}}
	for model, want := range map[string]bool{
		"vendor/vision": true,
		"vision":        true,
		"text-only":     false,
		"unlabeled":     false,
		"missing":       false,
		"overridden":    false,
		"granted":       true,
	} {
		if got := cfg.ModelAcceptsImageInput(model); got != want {
			t.Errorf("ModelAcceptsImageInput(%q) = %v, want %v", model, got, want)
		}
	}
}
