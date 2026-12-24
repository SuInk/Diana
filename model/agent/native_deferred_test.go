// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// nativeDeferredRegistry 带一个定义很长的单独工具 rare 和一个工具族 page，都够格收进目录。
func nativeDeferredRegistry(t *testing.T) (*ToolRegistry, *familyTestTool, familyTestTools) {
	t.Helper()
	registry, tools := familyTestRegistry()
	params := map[string]any{"target": toolStringParam("目标")}
	for i := range 40 {
		params[fmt.Sprintf("option_%02d", i)] = toolStringParam(strings.Repeat("很少用到的选项说明", 12))
	}
	rare := &familyTestTool{name: "rare", description: "管理少用的东西。后面是很长的补充说明。", schema: toolObjectSchema([]string{"target"}, params)}
	codeMode, err := newCodeModeTool()
	if err != nil {
		t.Fatal(err)
	}
	registry.Register(rare)
	registry.Register(codeMode)
	return registry, rare, tools
}

func nativeDeferredConfig(names ...string) Config {
	return Config{PlainTextReplyMode: true, PlainTextAllowSendTool: true, ProtocolRepairLimit: 8, DeferredTools: names}
}

func definitionNames(definitions []llm.ToolDefinition) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

// 名单里的工具换成目录里的一行，其余定义一个字不变；目录里工具族按动作列全。
func TestNativeDeferredToolsMoveOnlyListedToolsToCatalog(t *testing.T) {
	registry, _, _ := nativeDeferredRegistry(t)
	runner, err := NewRunner(&dispatchTestClient{}, nativeDeferredConfig("rare", "page", "not_registered"), registry)
	if err != nil {
		t.Fatal(err)
	}
	got := runner.ToolDefinitions()
	if names := definitionNames(got); !reflect.DeepEqual(names, []string{codeModeToolName, "common", ToolsLoadToolName, ToolsExecuteToolName, finalizeToolName}) {
		t.Fatalf("definitions = %v", names)
	}
	for _, full := range registry.Definitions() {
		for _, definition := range got {
			if definition.Name == full.Name && !reflect.DeepEqual(definition, full) {
				t.Fatalf("%s must keep its full definition", full.Name)
			}
		}
	}
	prompt := runner.ResidentFootprint().SystemPrompt
	for _, want := range []string{nativeCatalogHeader, "- rare: 管理少用的东西", "- page", "tabs_close：关闭标签页"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("catalog lacks %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"很长的补充说明", "not_registered", "- common", catalogSignatureOverflow} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("catalog must not contain %q:\n%s", unwanted, prompt)
		}
	}
}

// 能省下的定义太少时不值得多出目录和两个入口，照旧全部直接声明。
func TestNativeDeferredToolsSkipSmallSavings(t *testing.T) {
	registry, _ := familyTestRegistry()
	runner, err := NewRunner(&dispatchTestClient{}, nativeDeferredConfig("page"), registry)
	if err != nil {
		t.Fatal(err)
	}
	if names := definitionNames(runner.ToolDefinitions()); !reflect.DeepEqual(names, []string{"common", "page", finalizeToolName}) {
		t.Fatalf("definitions = %v", names)
	}
	if prompt := runner.ResidentFootprint().SystemPrompt; strings.Contains(prompt, "<tools_catalog>") {
		t.Fatalf("unexpected catalog: %s", prompt)
	}
}

// 经 tools_execute、直接点名、在 codemode 里调都能执行；参数不对时不执行，交回完整定义；
// tool_search 取得到定义。每一步的工具声明都一样。
func TestNativeDeferredToolsExecuteAndRepair(t *testing.T) {
	registry, rare, tools := nativeDeferredRegistry(t)
	call := func(id, name string, args map[string]any) *llm.GenerateResponse {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		call("c1", ToolsExecuteToolName, map[string]any{"name": "rare", "input": map[string]any{"goal": "x"}}),
		call("c2", ToolsExecuteToolName, map[string]any{"name": "rare", "input": map[string]any{"target": "a"}}),
		call("c3", "page", map[string]any{"action": "open", "url": "https://example.com"}),
		call("c4", ToolsLoadToolName, map[string]any{"names": []any{"rare"}}),
		call("c5", codeModeToolName, map[string]any{"code": `return await tools.rare({target: "b"});`}),
		{Text: "好了"},
	}}
	runner, err := NewRunner(client, nativeDeferredConfig("rare", "page"), registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "试试"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rare.inputs) != 2 || rare.inputs[0]["target"] != "a" || rare.inputs[1]["target"] != "b" {
		t.Fatalf("rare inputs = %#v", rare.inputs)
	}
	if len(tools.open.inputs) != 1 {
		t.Fatalf("a direct call to a catalogued family must run once: %#v", tools.open.inputs)
	}
	if first := result.Steps[0]; !strings.Contains(first.Error, "没有执行") || !strings.Contains(first.Error, "option_39") {
		t.Fatalf("a bad call must return the full contract: %+v", first)
	}
	loaded := false
	for _, step := range result.Steps {
		loaded = loaded || step.Tool == ToolsLoadToolName && strings.Contains(step.Output, "option_39")
	}
	if !loaded {
		t.Fatalf("tool_search must return the contract: %+v", result.Steps)
	}
	want, _ := json.Marshal(client.requests[0].Tools)
	for i, request := range client.requests {
		if got, _ := json.Marshal(request.Tools); string(got) != string(want) {
			t.Fatalf("step %d changed the declared tools", i)
		}
	}
}

// 群友和主人的声明、目录逐字相同；群友调目录里主人的工具只会得到「没有权限」，
// tool_search 也不给定义。
func TestNativeDeferredCatalogIsSharedWithoutGrantingTools(t *testing.T) {
	full, _, _ := nativeDeferredRegistry(t)
	member, memberRare, memberTools := nativeDeferredRegistry(t)
	member.Retain(map[string]bool{"common": true, "page_open": true, codeModeToolName: true})
	member.DeclareFrom(full)
	cfg := nativeDeferredConfig("rare", "page")
	owner, err := NewRunner(&dispatchTestClient{}, cfg, full)
	if err != nil {
		t.Fatal(err)
	}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "rare", "input": map[string]any{"target": "a"}}}}},
		{ToolCalls: []llm.ToolCall{{ID: "c2", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "page", "input": map[string]any{"action": "click", "selector": "#a"}}}}},
		{ToolCalls: []llm.ToolCall{{ID: "c3", Name: ToolsLoadToolName, Arguments: map[string]any{"names": []any{"rare"}}}}},
		{ToolCalls: []llm.ToolCall{{ID: "c4", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "page", "input": map[string]any{"action": "open", "url": "https://example.com"}}}}},
		{Text: "好了"},
	}}
	runner, err := NewRunner(client, cfg, member)
	if err != nil {
		t.Fatal(err)
	}
	ownerDefs, _ := json.Marshal(owner.ToolDefinitions())
	memberDefs, _ := json.Marshal(runner.ToolDefinitions())
	if string(ownerDefs) != string(memberDefs) || owner.ResidentFootprint().SystemPrompt != runner.ResidentFootprint().SystemPrompt {
		t.Fatal("declared tools and catalog must not depend on the speaker")
	}
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "试试"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(memberRare.inputs)+len(memberTools.click.inputs) != 0 {
		t.Fatalf("member ran owner tools: %#v %#v", memberRare.inputs, memberTools.click.inputs)
	}
	if len(memberTools.open.inputs) != 1 {
		t.Fatalf("the member's own action must run once: %#v", memberTools.open.inputs)
	}
	for i := range 2 {
		if !strings.Contains(result.Steps[i].Error, "没有权限") {
			t.Fatalf("step %d must be denied: %+v", i, result.Steps[i])
		}
	}
	if raw, _ := json.Marshal(result.Steps[2]); strings.Contains(string(raw), "option_39") {
		t.Fatalf("tool_search must not hand out a denied tool: %s", raw)
	}
}

// 运行中途才注册的工具不在开头写好的目录里，直接声明，免得模型看不到它。
func TestNativeDeferredToolRegisteredMidRunIsDeclared(t *testing.T) {
	registry, _, _ := nativeDeferredRegistry(t)
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "common", Arguments: map[string]any{}}}},
		{Text: "好了"},
	}}
	client.hook = func(request int) {
		if request == 1 {
			registry.Register(&familyTestTool{name: "late", description: "后来才有。", schema: toolObjectSchema(nil, map[string]any{})})
		}
	}
	runner, err := NewRunner(client, nativeDeferredConfig("rare", "late"), registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "试试"}}}); err != nil {
		t.Fatal(err)
	}
	if names := definitionNames(client.requests[1].Tools); !strings.Contains(strings.Join(names, " "), "late") {
		t.Fatalf("a tool registered mid-run must be declared: %v", names)
	}
}

// 用户自己列进常驻名单的工具不收进目录；列的是族里的成员时整族留下。没列过名单就用默认。
func TestDeferredExceptResidentKeepsUserChoices(t *testing.T) {
	registry, _, _ := nativeDeferredRegistry(t)
	names := []string{"rare", "page", "other"}
	if got := registry.DeferredExceptResident(names, nil); !reflect.DeepEqual(got, names) {
		t.Fatalf("without a list = %v", got)
	}
	root := t.TempDir()
	if err := SaveResidencyList(root, "bot-a", []string{ToolResidentID("page_click"), ToolResidentID("other")}); err != nil {
		t.Fatal(err)
	}
	overrides, err := LoadExtensionOverrides(root, "bot-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := registry.DeferredExceptResident(names, overrides); !reflect.DeepEqual(got, []string{"rare"}) {
		t.Fatalf("with a list = %v", got)
	}
}

// 拆开声明的工具族：常用动作照旧带定义，其余只在目录列名字；群友和主人看到的一样，
// 没收进目录时还是整族声明。
func TestNativeDeferredFamilyKeepsResidentActions(t *testing.T) {
	split := func(registry *ToolRegistry) {
		family, ok := registry.familyByName("page")
		if !ok {
			t.Fatal("page family missing")
		}
		family.ResidentActions = []string{"open"}
		registry.RegisterFamily(family)
	}
	full, _, _ := nativeDeferredRegistry(t)
	member, _, memberTools := nativeDeferredRegistry(t)
	split(full)
	split(member)
	member.Retain(map[string]bool{"common": true, "page_open": true, codeModeToolName: true})
	member.DeclareFrom(full)

	page := func(definitions []llm.ToolDefinition) llm.ToolDefinition {
		for _, definition := range definitions {
			if definition.Name == "page" {
				return definition
			}
		}
		t.Fatalf("page is not declared: %v", definitionNames(definitions))
		return llm.ToolDefinition{}
	}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "page", Arguments: map[string]any{"action": "open", "url": "https://example.com"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "c2", Name: ToolsExecuteToolName, Arguments: map[string]any{"name": "page", "input": map[string]any{"action": "click", "selector": "#a"}}}}},
		{Text: "好了"},
	}}
	cfg := nativeDeferredConfig("rare", "page")
	runner, err := NewRunner(client, cfg, member)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := NewRunner(&dispatchTestClient{}, cfg, full)
	if err != nil {
		t.Fatal(err)
	}
	kept := page(runner.ToolDefinitions())
	if got := definitionActions(kept); !reflect.DeepEqual(got, []string{"open"}) {
		t.Fatalf("declared actions = %v", got)
	}
	if properties := kept.Parameters["properties"].(map[string]any); properties["selector"] != nil || properties["url"] == nil {
		t.Fatalf("only the resident action's parameters may stay: %v", properties)
	}
	if !reflect.DeepEqual(kept, page(owner.ToolDefinitions())) {
		t.Fatal("the split declaration must not depend on the speaker")
	}
	prompt := runner.ResidentFootprint().SystemPrompt
	line := prompt[strings.Index(prompt, "\n- page"):]
	line, _, _ = strings.Cut(line[1:], "\n")
	if strings.Contains(line, "open") || !strings.Contains(line, "click") {
		t.Fatalf("the catalog must list only the other actions: %s", line)
	}
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "试试"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(memberTools.open.inputs) != 1 || len(memberTools.click.inputs) != 0 || !strings.Contains(result.Steps[1].Error, "没有权限") {
		t.Fatalf("permissions changed: open=%v click=%v steps=%+v", memberTools.open.inputs, memberTools.click.inputs, result.Steps)
	}
	if got := definitionActions(page(full.Definitions())); len(got) < 2 {
		t.Fatalf("outside the catalog the family stays whole: %v", got)
	}
}
