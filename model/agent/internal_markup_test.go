// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func internalMarkupTools() []llm.ToolDefinition {
	return []llm.ToolDefinition{{Name: "lookup_web", Parameters: map[string]any{"type": "object", "properties": map[string]any{
		"queries": map[string]any{}, "path": map[string]any{}, "size": map[string]any{}, "id": map[string]any{}, "text": map[string]any{},
	}}}}
}

func TestStripInternalMarkup(t *testing.T) {
	tools, fields := internalMarkupTools(), []FinalizeField{{Name: "reply_to"}, {Name: "rich"}, {Name: "sticker"}}
	rememberParameterNames(tools)
	if _, err := NewRunner(&plainTextModeClient{}, Config{FinalizeFields: fields}, NewToolRegistry()); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"好的\n<reply_to>100200301</reply_to>":      "好的",
		"<queries>[\"一\", \"二\"]</queries>":       "",
		"我查一下<queries>[\"一\"]</queries>":          "我查一下",
		"<rich>正文\n<reply_to>1</reply_to></rich>": "<rich>正文\n</rich>",
		"<text>第一段\n\n第二段</text>":                 "第一段\n\n第二段",
		"笑<|close|>":                              "笑",
		"好</x:parameter>":                         "好",
		"好</… ：parameter>":                        "好",
	} {
		if got := StripInternalMarkup(in); got != want {
			t.Errorf("StripInternalMarkup(%q) = %q, want %q", in, got, want)
		}
		if !containsInternalMarkup(in, tools, fields) {
			t.Errorf("containsInternalMarkup(%q) = false", in)
		}
	}
	for _, in := range []string{
		"来源 <https://example.com/a>",
		"#include <stdio.h>\n#include <string.h>",
		"看 /proc/<pid>/smaps，参数写 <path> 或 <id>",
		"cat <路径>：显示文档，Vec<u8>，lock<'a>(&'a self)，a < b 且 c > d",
		"<shmem name='x'>\n  <model type='y'/>\n  <size unit='M'>32</size>\n  <size>32</size>\n</shmem>",
		"比如 <id>1</id> 这种写法",
		"编辑器 <-> Agent，冲突标记 <<<<<<< 和 >>>>>>>",
		"`<|im_end|>` 是特殊记号\n```\n<queries>[1]</queries>\n```",
		"<sticker>开心</sticker>",
		"<message>一</message>",
	} {
		if got := StripInternalMarkup(in); got != in {
			t.Errorf("StripInternalMarkup(%q) = %q, want unchanged", in, got)
		}
		if containsInternalMarkup(in, tools, fields) {
			t.Errorf("containsInternalMarkup(%q) = true", in)
		}
	}
}

// 第一次打回重写；再犯不静默，交给出站清理，正文照发。
func TestInternalMarkupRetriesOnce(t *testing.T) {
	const leaked = "好的\n<reply_to>100200301</reply_to>"
	for _, tc := range []struct{ second, want string }{{"好的", "好的"}, {leaked, leaked}} {
		client := &plainTextModeClient{responses: []*llm.GenerateResponse{{Text: leaked}, {Text: tc.second}}}
		runner, err := NewRunner(client, Config{MaxSteps: 4, PlainTextReplyMode: true, FinalizeFields: []FinalizeField{{Name: "reply_to"}}}, NewToolRegistry())
		if err != nil {
			t.Fatal(err)
		}
		resp, err := runner.Run(t.Context(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "在吗"}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(client.requests) != 2 || resp.Silent || resp.Text != tc.want {
			t.Fatalf("requests=%d silent=%t text=%q", len(client.requests), resp.Silent, resp.Text)
		}
	}
}
