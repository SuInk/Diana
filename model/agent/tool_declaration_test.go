// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 主人和群友拿到逐字相同的声明；群友照着声明调主人的工具（直接调、用工具族的动作调、
// 在 codemode 脚本里调），一次都不会执行，得到的是「没有权限」。
func TestDeclareFromSharesDefinitionsWithoutGrantingTools(t *testing.T) {
	full, fullTools := familyTestRegistry()
	secret := &familyTestTool{name: "owner_only", description: "主人工具。", schema: toolObjectSchema(nil, map[string]any{})}
	codeMode, err := newCodeModeTool()
	if err != nil {
		t.Fatal(err)
	}
	full.Register(secret)
	full.Register(codeMode)

	member, memberTools := familyTestRegistry()
	member.Register(codeMode)
	member.Retain(map[string]bool{"common": true, "page_open": true, codeModeToolName: true})
	member.DeclareFrom(full)

	want, _ := json.Marshal(full.Definitions())
	got, _ := json.Marshal(member.Definitions())
	if string(want) != string(got) {
		t.Fatalf("definitions differ:\n%s\n%s", want, got)
	}
	if _, ok := member.Get("owner_only"); ok {
		t.Fatal("declaring a tool must not make it callable")
	}

	call := func(id, name string, args map[string]any) *llm.GenerateResponse {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		call("c1", "owner_only", map[string]any{}),
		call("c2", "page", map[string]any{"action": "click", "selector": "#a"}),
		call("c3", codeModeToolName, map[string]any{"code": `
			const errors = [];
			for (const run of [() => tools.owner_only({}), () => tools.page({action: "tabs_close", tab_id: "t1"})]) {
				try { await run(); errors.push("ran"); } catch (e) { errors.push(String(e)); }
			}
			return errors.join("|");`}),
		call("c4", "page", map[string]any{"action": "open", "url": "https://example.com"}),
	}}
	runner, err := NewRunner(client, Config{MaxSteps: 0, PlainTextReplyMode: true, PlainTextAllowSendTool: true, ProtocolRepairLimit: 8}, member)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "试试"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []*familyTestTool{secret, fullTools.open, fullTools.click, fullTools.tabs, memberTools.click, memberTools.tabs} {
		if len(tool.inputs) != 0 {
			t.Fatalf("%s ran without permission: %#v", tool.name, tool.inputs)
		}
	}
	if len(memberTools.open.inputs) != 1 {
		t.Fatalf("the member's own action must still run once, got %#v", memberTools.open.inputs)
	}
	denied := 0
	for _, step := range result.Steps {
		if strings.Contains(step.Error, "没有权限") {
			denied++
		}
	}
	if denied < 2 {
		t.Fatalf("denied steps = %d: %#v", denied, result.Steps)
	}
}
