// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 没执行的、执行失败的调用和 send 不进历史；成功的按顺序留下，ID 换成历史前缀。
func TestSucceededToolCallsSkipsFailedAndUnexecuted(t *testing.T) {
	executed := []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "a", Name: "image", Arguments: map[string]any{"prompt": "猫"}},
			{ID: "b", Name: WebSearchToolName, Arguments: map[string]any{"query": "x"}},
			{ID: "c", Name: finalizeToolName, Arguments: map[string]any{"text": "好"}},
		}},
		{Role: llm.RoleTool, ToolCallID: "a", Content: "queued"},
		{Role: llm.RoleTool, ToolCallID: "b", Content: "timeout", ToolError: true},
		{Role: llm.RoleTool, ToolCallID: "c", Content: "这次 send 没有发出", ToolError: true},
		{Role: llm.RoleSystem, Content: "提醒"},
	}
	calls := SucceededToolCalls(executed)
	if len(calls) != 1 || calls[0].ID != "a" || calls[0].Name != "image" {
		t.Fatalf("calls = %#v", calls)
	}
	messages := HistoryToolMessages("k", calls)
	if len(messages) != 2 || !llm.IsHistoryToolMessage(messages[0]) || !llm.IsHistoryToolMessage(messages[1]) || messages[1].Content != historyToolResult || strings.Contains(messages[1].Content, "queued") {
		t.Fatalf("messages = %#v", messages)
	}
	if HistoryToolMessages("k", nil) != nil {
		t.Fatal("no calls should render nothing")
	}
}

func TestHistoryToolMessagesCompactsOversizedArguments(t *testing.T) {
	longScript := "const a = 1;\n" + strings.Repeat("console.log('line');\n", 40)
	longNested := strings.Repeat("长参数", 80)
	original := map[string]any{
		"name": "codemode",
		"input": map[string]any{
			"code":   longScript,
			"short":  "保持原样",
			"items":  []any{"短项", longNested},
			"limit":  10,
			"enable": true,
		},
	}
	messages := HistoryToolMessages("c1", []llm.ToolCall{{ID: "x1", Name: ToolsExecuteToolName, Arguments: original}})
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	args := messages[0].ToolCalls[0].Arguments
	input := args["input"].(map[string]any)
	code := input["code"].(string)
	if strings.ContainsAny(code, "\r\n") || !strings.HasSuffix(code, "…") || len([]rune(code)) != historyToolArgMaxRunes+1 {
		t.Fatalf("code not compacted properly (len=%d): %q", len([]rune(code)), code)
	}
	if input["short"] != "保持原样" || input["limit"] != 10 || input["enable"] != true {
		t.Fatalf("short/non-string args altered: %#v", input)
	}
	items := input["items"].([]any)
	if items[0] != "短项" || !strings.HasSuffix(items[1].(string), "…") {
		t.Fatalf("nested slice args = %#v", items)
	}
	// 调用方持有的原始参数映射不能被原地改写。
	if original["input"].(map[string]any)["code"] != longScript {
		t.Fatal("caller arguments map was mutated in place")
	}
}

func TestNativeHistoryToolCallChecksCurrentMember(t *testing.T) {
	registry, members := familyTestRegistry()
	registry.DisableOperations(testDisableReason, DisabledOperation{Tool: "page_tabs", Field: "action", Values: []string{"close"}})
	for _, action := range []string{"open", "tabs_close", "tabs_list"} {
		call := llm.ToolCall{ID: "demo", Name: "page", Arguments: map[string]any{"action": action}}
		got, err := registry.NativeHistoryToolCall(call)
		if action == "tabs_list" {
			if err != nil || got.Name != call.Name || got.ID != call.ID || got.Arguments["action"] != action {
				t.Fatalf("valid history changed: %+v, %v", got, err)
			}
		} else if err == nil {
			t.Errorf("history accepted invalid or disabled action %q", action)
		}
	}
	if len(members.tabs.inputs)+len(members.open.inputs) != 0 {
		t.Fatal("history replay executed a tool")
	}
}
