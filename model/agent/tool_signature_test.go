// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestSchemaSignatureRendersCompactTypeScript(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		want   string
	}{
		{"required first then optional, both sorted", `{"type":"object","properties":{"urls":{"type":"array","items":{"type":"string"}},"url":{"type":"string"},"find":{"type":"string"}},"required":["url"]}`, "(url: string, find?: string, urls?: string[])"},
		{"enum and integer", `{"type":"object","properties":{"action":{"type":"string","enum":["view","send"]},"count":{"type":"integer","minimum":1}},"required":["action"]}`, `(action: "view" | "send", count?: number)`},
		{"nested object and array of objects", `{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"n":{"type":"number"}},"required":["id"]}},"opts":{"type":"object","properties":{"deep":{"type":"boolean"}}}}}`, "(items?: { id: string; n?: number }[], opts?: { deep?: boolean })"},
		{"anyOf union in array", `{"type":"object","properties":{"v":{"type":"array","items":{"anyOf":[{"type":"string"},{"type":"number"}]}}}}`, "(v?: (string | number)[])"},
		{"union of objects in array is parenthesized", `{"type":"object","properties":{"v":{"type":"array","items":{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}]}}}}`, "(v?: ({ a?: string } | { b?: string })[])"},
		{"union inside one object is not", `{"type":"object","properties":{"v":{"type":"array","items":{"type":"object","properties":{"k":{"enum":["x","y"]}}}}}}`, `(v?: { k?: "x" | "y" }[])`},
		{"type list and const", `{"type":"object","properties":{"a":{"type":["string","null"]},"b":{"const":3}}}`, "(a?: string | null, b?: 3)"},
		{"quoted key", `{"type":"object","properties":{"x-y":{"type":"string"}}}`, `("x-y"?: string)`},
		{"no fields", `{"type":"object","properties":{},"additionalProperties":false}`, "()"},
		{"free form", `{"type":"object","additionalProperties":true}`, "(" + catalogSignatureFreeForm + ")"},
		{"unknown stays unknown", `{"type":"object","properties":{"a":{"format":"weird"}}}`, "(a?: unknown)"},
	}
	for _, tc := range cases {
		got, err := signatureFromJSON([]byte(tc.schema))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestSchemaSignatureFallsBackWhenTooLong(t *testing.T) {
	properties := map[string]any{}
	for i := 0; i < 60; i++ {
		properties["field_number_"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26))] = map[string]any{"type": "string"}
	}
	got := schemaSignature(map[string]any{"type": "object", "properties": properties})
	if got != "("+catalogSignatureOverflow+")" {
		t.Fatalf("got %s", got)
	}
}

func TestSchemaSignatureDepthLimit(t *testing.T) {
	leaf := map[string]any{"type": "object", "properties": map[string]any{"z": map[string]any{"type": "string"}}}
	l3 := map[string]any{"type": "object", "properties": map[string]any{"c": leaf}}
	l2 := map[string]any{"type": "object", "properties": map[string]any{"b": l3}}
	got := schemaSignature(map[string]any{"type": "object", "properties": map[string]any{"a": l2}})
	if got != "(a?: { b?: { c?: object } })" {
		t.Fatalf("got %s", got)
	}
}

// 目录行一眼能看出怎么填：名字、签名、说明。
func TestDeferredCatalogLineCarriesSignature(t *testing.T) {
	tool := &schemaTool{name: "remote_image", description: "看图或发图", schema: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"view", "send"}},
			"url":    map[string]any{"type": "string"},
		},
	}}
	if got := deferredCatalogLine(tool); got != `- remote_image(action: "view" | "send", url?: string): 看图或发图`+"\n" {
		t.Fatalf("line = %q", got)
	}
}

type schemaTool struct {
	name, description string
	schema, outSchema map[string]any
}

func (t *schemaTool) Name() string                 { return t.name }
func (t *schemaTool) Description() string          { return t.description }
func (t *schemaTool) InputSchema() map[string]any  { return t.schema }
func (t *schemaTool) OutputSchema() map[string]any { return t.outSchema }
func (t *schemaTool) Run(_ context.Context, _ map[string]any) (string, error) {
	return "", nil
}

func TestToolSignatureRendersOutputSchemaAndGracefulFallback(t *testing.T) {
	tool := &schemaTool{
		name:        "lookup",
		description: "查条目",
		schema: map[string]any{
			"type": "object", "required": []string{"q"},
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
		outSchema: map[string]any{
			"type": "object", "required": []string{"total"},
			"properties": map[string]any{
				"total": map[string]any{"type": "integer"},
				"items": map[string]any{"type": "array", "items": map[string]any{"type": "object", "required": []string{"url"}, "properties": map[string]any{"url": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"}}}},
			},
		},
	}
	wantFull := "(q: string) => { total: number; items?: { url: string; title?: string }[] }"
	if got := toolSignature(tool); got != wantFull {
		t.Fatalf("full signature = %q, want %q", got, wantFull)
	}
	// 非特色低频公共目录预算只有 80 字：输入参数保留内联，超预算的返回类型省略而不是误标「参数多」。
	if got := toolSignatureLimit(tool, 30); got != "(q: string)" {
		t.Fatalf("compact signature = %q, want (q: string)", got)
	}

	// 内置只读检索工具的返回签名必须落在 catalogOutputSignatureMaxRunes 之内，不能因超长被静默丢弃。
	ws := &WebSearchTool{}
	if out := toolOutputSignature(ws); !strings.Contains(out, "results?:") || !strings.Contains(out, "url: string") {
		t.Fatalf("web_search output signature missing fields: %q", out)
	}
	br := NewBrowserRenderTool(PageRendererFunc(func(context.Context, string) (RenderedPage, error) { return RenderedPage{}, nil }))
	if out := toolOutputSignature(br); !strings.Contains(out, "links?: string[]") || !strings.Contains(out, "pages:") {
		t.Fatalf("browser_render output signature missing single/batch union: %q", out)
	}
}

func TestCoreToolReturnSignatureSurfacedWithCodeModeAndDeferredSearch(t *testing.T) {
	ws := &WebSearchTool{}
	br := NewBrowserRenderTool(PageRendererFunc(func(context.Context, string) (RenderedPage, error) { return RenderedPage{}, nil }))
	cm, err := newCodeModeTool()
	if err != nil {
		t.Fatal(err)
	}
	customOut := &schemaTool{
		name: "mcp__demo__stats", description: "统计",
		schema:    map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}},
		outSchema: map[string]any{"type": "object", "required": []string{"count"}, "properties": map[string]any{"count": map[string]any{"type": "integer"}}},
	}
	registry := NewToolRegistry(ws, br, cm, customOut)
	runner, err := NewRunner(&scriptedClient{}, Config{
		CoreTools:     []string{WebSearchToolName, CodeModeToolName},
		FeaturedTools: []string{"browser_render"},
	}, registry)
	if err != nil {
		t.Fatal(err)
	}
	runner.loader = newDeferredToolLoader(registry, runner.cfg.CoreTools, nil, runner.cfg.FeaturedTools)
	system := runner.systemPrompt()
	if !strings.Contains(system, "常驻工具返回：web_search => {") {
		t.Fatalf("system prompt missing core tool output signature:\n%s", system)
	}
	if !strings.Contains(system, "- browser_render(") || !strings.Contains(system, ") => { url: string;") {
		t.Fatalf("deferred catalog missing browser_render output signature:\n%s", system)
	}
	loaded, err := runner.loader.Run(context.Background(), map[string]any{"names": []any{"mcp__demo__stats"}})
	if err != nil || !strings.Contains(loaded, `"outputSchema":{"properties":{"count":{"type":"integer"}}`) {
		t.Fatalf("tool_search missing outputSchema: %s (err=%v)", loaded, err)
	}
}

// 临时核对：DIANA_SIGNATURE_DUMP 指向一份 {name: {name, description, inputSchema}} 的
// JSON（从生产调试记录里扒的契约），打印每个工具的签名和长度，用来定 catalogSignatureMaxRunes。
func TestDumpSignaturesFromContracts(t *testing.T) {
	path := os.Getenv("DIANA_SIGNATURE_DUMP")
	if path == "" {
		t.Skip("set DIANA_SIGNATURE_DUMP to a contracts JSON file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var contracts map[string]struct {
		InputSchema map[string]any `json:"inputSchema"`
	}
	if err := json.Unmarshal(raw, &contracts); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(contracts))
	for name := range contracts {
		names = append(names, name)
	}
	sort.Strings(names)
	total := 0
	var out strings.Builder
	for _, name := range names {
		signature := schemaSignature(contracts[name].InputSchema)
		full := schemaSignatureLimit(contracts[name].InputSchema, 1<<20)
		total += len([]rune(signature))
		out.WriteString(strconv.Itoa(len([]rune(signature))) + "\t" + strconv.Itoa(len([]rune(full))) + "\t" + name + signature + "\n")
		if signature != full {
			out.WriteString("\t\t" + name + full + "\n")
		}
	}
	out.WriteString("total signature runes: " + strconv.Itoa(total) + " over " + strconv.Itoa(len(names)) + " tools\n")
	t.Log(out.String())
	if target := os.Getenv("DIANA_SIGNATURE_DUMP_OUT"); target != "" {
		if err := os.WriteFile(target, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
