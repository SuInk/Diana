// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"slices"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type sendTargetTestTool struct {
	finalizeFilesTestTool
}

func (sendTargetTestTool) SendTargetParams() map[string]any {
	return map[string]any{"group_id": toolStringParam("目标群"), "user_id": toolStringParam("目标账号")}
}

// 带 group_id 的 send 发到别的会话、不收尾：交给登记的投递工具，结果回给模型，
// 本轮接着走，之后不带目标的 send 才是回复。投递工具不单独出现在工具目录里。
func TestSendWithTargetRunsTargetToolAndContinues(t *testing.T) {
	var delivered []map[string]any
	target := sendTargetTestTool{finalizeFilesTestTool{name: "deliver", fn: func(_ context.Context, input map[string]any) (string, error) {
		delivered = append(delivered, input)
		return `{"ok":true,"delivered":true}`, nil
	}}}
	registry := NewToolRegistry(target, finalizeFilesTestTool{name: "noop", fn: func(context.Context, map[string]any) (string, error) { return "ok", nil }})
	client := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{
			"messages": []any{"给隔壁群的"}, "group_id": "100200301",
		}}}},
		{ToolCalls: []llm.ToolCall{{ID: "s2", Name: finalizeToolName, Arguments: map[string]any{"messages": []any{"发过去了"}}}}},
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 4, SendTargetTool: "deliver"}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(registry.PresentedNames(), "deliver") {
		t.Fatalf("target tool must stay out of the catalog: %v", registry.PresentedNames())
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "发到隔壁群"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "发过去了" {
		t.Fatalf("reply = %q", resp.Text)
	}
	if len(delivered) != 1 || delivered[0]["group_id"] != "100200301" {
		t.Fatalf("delivered = %#v", delivered)
	}
	if len(client.requests) != 2 {
		t.Fatalf("targeted send must not end the turn, requests = %d", len(client.requests))
	}
	var sendDef *llm.ToolDefinition
	for i, def := range client.requests[0].Tools {
		if def.Name == finalizeToolName {
			sendDef = &client.requests[0].Tools[i]
		}
		if def.Name == "deliver" {
			t.Fatal("target tool must not be offered on its own")
		}
	}
	if sendDef == nil {
		t.Fatal("send definition missing")
	}
	if props, _ := sendDef.Parameters["properties"].(map[string]any); props["group_id"] == nil || props["user_id"] == nil {
		t.Fatalf("send must carry target params: %#v", sendDef.Parameters)
	}
}

// 没登记投递工具时，带目标的 send 不能悄悄变成当前会话的回复。
func TestSendWithTargetWithoutTargetToolIsRejected(t *testing.T) {
	client := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{
		{ToolCalls: []llm.ToolCall{{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{"messages": []any{"私聊内容"}, "user_id": "10086"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "s2", Name: finalizeToolName, Arguments: map[string]any{"messages": []any{"这里发不了私聊"}}}}},
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 4}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "私聊发他"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text == "私聊内容" {
		t.Fatal("targeted send leaked into the current conversation")
	}
}
