// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"reflect"
	"testing"
)

// 自动同步和手动同步同一套规则：上游下架的普通模型移除，带本地设置的保留，
// 上游仍有的模型更新上游信息但沿用本地设置。
func TestSyncModelListKeepsLocalSettings(t *testing.T) {
	override := &ModelCapabilities{InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"}}
	stored := []ModelInfo{
		{ID: "kept", Name: "old name", Disabled: true},
		{ID: "gone"},
		{ID: "manual", Custom: true},
		{ID: "gone-disabled", Disabled: true},
		{ID: "gone-window", ContextWindowOverride: 200000},
		{ID: "vision", CapabilitiesOverride: override},
	}
	synced := []ModelInfo{
		{ID: "kept", Name: "new name"},
		{ID: "vision", MaxOutputTokens: 8192},
		{ID: "fresh"},
		{ID: "fresh"},
		{ID: ""},
	}

	got := SyncModelList(synced, stored)
	var ids []string
	for _, model := range got {
		ids = append(ids, model.ID)
	}
	want := []string{"kept", "vision", "fresh", "manual", "gone-disabled", "gone-window"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if got[0].Name != "new name" || !got[0].Disabled {
		t.Fatalf("kept = %+v, want upstream name with local disabled flag", got[0])
	}
	if got[1].MaxOutputTokens != 8192 || got[1].CapabilitiesOverride != override {
		t.Fatalf("vision = %+v, want upstream limits with local override", got[1])
	}
}
