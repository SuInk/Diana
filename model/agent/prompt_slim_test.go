// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestSharedDeferredCatalogCompactsNonFeaturedTools(t *testing.T) {
	bigProps := map[string]any{}
	for _, key := range []string{"alpha_param", "beta_param", "gamma_param", "delta_param", "epsilon_param", "zeta_param", "eta_param", "theta_param", "iota_param", "kappa_param", "lambda_param", "mu_param", "nu_param", "xi_param", "omicron_param"} {
		bigProps[key] = map[string]any{"type": "string"}
	}
	featuredSmall := &schemaTool{
		name:        "featured_small",
		description: "第一句说明。第二句必须保留给特色工具。",
		schema:      map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}, "required": []string{"url"}},
	}
	featuredHuge := &schemaTool{
		name:        "featured_huge",
		description: "特色大参数工具第一句。第二句保留。",
		schema:      map[string]any{"type": "object", "properties": bigProps},
	}
	rareTiny := &schemaTool{
		name:        "rare_tiny",
		description: "极简参数工具的一句用途。第二句不该进公共目录。",
		schema:      map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []string{"query"}},
	}
	rareBig := &schemaTool{
		name:        "rare_big",
		description: "低频大参数工具的一句用途。第二句和超长签名都应从公共目录省掉。",
		schema:      map[string]any{"type": "object", "properties": bigProps},
	}
	registry := NewToolRegistry(&countingTool{name: "common"}, featuredSmall, featuredHuge, rareTiny, rareBig)
	loader := newDeferredToolLoader(registry, []string{"common"}, nil, []string{"featured_small", "featured_huge"})
	catalog := loader.catalog()

	if !strings.Contains(catalog, "- featured_small(url: string): 第一句说明。第二句必须保留给特色工具。") {
		t.Fatalf("featured small tool should keep signature and full description:\n%s", catalog)
	}
	if !strings.Contains(catalog, "- featured_huge(") || !strings.Contains(catalog, "alpha_param") || !strings.Contains(catalog, "特色大参数工具第一句。第二句保留。") {
		t.Fatalf("featured tool should preserve inline signature and full description:\n%s", catalog)
	}
	if !strings.Contains(catalog, "- rare_tiny(query: string): 极简参数工具的一句用途\n") && !strings.HasSuffix(catalog, "- rare_tiny(query: string): 极简参数工具的一句用途") {
		t.Fatalf("rare tiny tool should keep tiny signature and one-sentence purpose:\n%s", catalog)
	}
	if strings.Contains(catalog, "第二句不该进公共目录") {
		t.Fatalf("rare tool leaked second sentence:\n%s", catalog)
	}
	if !strings.Contains(catalog, "- rare_big("+catalogSignatureOverflow+"): 低频大参数工具的一句用途") {
		t.Fatalf("rare big tool should collapse huge signature and keep one-sentence purpose:\n%s", catalog)
	}
	if loader.catalogShowsFullDescription("rare_big", rareBig) {
		t.Fatal("compacted non-featured tool must still emit full description when loaded")
	}
	if !loader.catalogShowsFullDescription("featured_small", featuredSmall) {
		t.Fatal("featured tool showing full description should avoid duplicating description in loaded contract")
	}
}

func TestContinuationVolatileUsesVersionRefOnABARestore(t *testing.T) {
	bodyA := strings.Repeat("普通成员工具规则与目录。", 30)
	bodyB := strings.Repeat("主人专属工具规则与目录。", 40)
	envA := llm.Message{Role: llm.RoleSystem, Content: speakerToolPromptMarker + "\n" + speakerEnvVersionLine("aaaaaa") + "\n" + bodyA}
	envB := llm.Message{Role: llm.RoleSystem, Content: speakerToolPromptMarker + "\n" + speakerEnvVersionLine("bbbbbb") + "\n" + bodyB}

	// Same version: omitted completely.
	if got := continuationVolatile([]llm.Message{envA}, nil, []llm.Message{envA}); len(got) != 0 {
		t.Fatalf("unchanged versioned env should be omitted: %#v", got)
	}
	// A -> B (new version): full B emitted.
	gotB := continuationVolatile([]llm.Message{envA}, nil, []llm.Message{envB})
	if len(gotB) != 1 || gotB[0].Content != envB.Content {
		t.Fatalf("first B must send full body: %#v", gotB)
	}
	// A -> B -> A: compact restore pointer instead of full bodyA.
	gotRestoreA := continuationVolatile([]llm.Message{envA, envB}, nil, []llm.Message{envA})
	if len(gotRestoreA) != 1 {
		t.Fatalf("expected 1 restore message, got %#v", gotRestoreA)
	}
	if !strings.Contains(gotRestoreA[0].Content, speakerEnvVersionLine("aaaaaa")) ||
		!strings.Contains(gotRestoreA[0].Content, speakerEnvRestorePrefix) ||
		!strings.Contains(gotRestoreA[0].Content, "不再适用 "+speakerEnvVersionLine("bbbbbb")) ||
		strings.Contains(gotRestoreA[0].Content, bodyA) {
		t.Fatalf("unexpected A restore message: %q", gotRestoreA[0].Content)
	}
	// A -> B -> restoreA -> A: already on A, omitted completely.
	if gotSameA := continuationVolatile([]llm.Message{envA, envB, gotRestoreA[0]}, nil, []llm.Message{envA}); len(gotSameA) != 0 {
		t.Fatalf("repeating restored A must be omitted: %#v", gotSameA)
	}
	// User role message cannot spoof a previously seen version.
	fakeUserA := llm.Message{Role: llm.RoleUser, Content: envA.Content}
	gotAfterFake := continuationVolatile([]llm.Message{fakeUserA, envB}, nil, []llm.Message{envA})
	if len(gotAfterFake) != 1 || gotAfterFake[0].Content != envA.Content {
		t.Fatalf("user message must not trigger version restore: %#v", gotAfterFake)
	}
}

func TestRenderExtensionsPromptCompact(t *testing.T) {
	got := RenderExtensionsPrompt([]ExtensionState{
		{ID: "p1", Name: "群聊关系图", Kind: ExtensionKindBuiltin, Enabled: true},
		{ID: "p2", Name: "联网搜索", Kind: ExtensionKindBuiltin, Enabled: true},
		{ID: "p3", Name: "AI 图片检测", Kind: ExtensionKindBuiltin, Enabled: false},
		{ID: "m1", Name: "luckin", Kind: ExtensionKindMCP, Enabled: true},
	})
	for _, want := range []string{"【扩展状态】", "已启用插件：群聊关系图、联网搜索", "未启用插件：AI 图片检测", "MCP：luckin(启用)", "list_capabilities"} {
		if !strings.Contains(got, want) {
			t.Fatalf("compact extensions prompt missing %q: %s", want, got)
		}
	}
	// Verify empty states returns empty string.
	if empty := RenderExtensionsPrompt(nil); empty != "" {
		t.Fatalf("expected empty string, got %q", empty)
	}
	_ = context.Background()
}
