// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

type finalizeFilesTestClient struct {
	responses []*llm.GenerateResponse
	requests  []llm.GenerateRequest
}

func (c *finalizeFilesTestClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.requests = append(c.requests, req)
	idx := len(c.requests) - 1
	if idx >= len(c.responses) {
		idx = len(c.responses) - 1
	}
	return c.responses[idx], nil
}

type finalizeFilesTestTool struct {
	name string
	fn   func(context.Context, map[string]any) (string, error)
}

func (t finalizeFilesTestTool) Name() string        { return t.name }
func (t finalizeFilesTestTool) Description() string { return "test tool" }
func (t finalizeFilesTestTool) Run(ctx context.Context, input map[string]any) (string, error) {
	return t.fn(ctx, input)
}

func TestFinalizeFilesRoundTripAndSchemaToggle(t *testing.T) {
	disabled := finalizeToolDefinitionForConfig(Config{}, false)
	if props, _ := disabled.Parameters["properties"].(map[string]any); props["files"] != nil {
		t.Fatalf("expected files property omitted when disabled, got %#v", props["files"])
	}
	enabled := finalizeToolDefinitionForConfig(Config{FinalizeFilesEnabled: true}, false)
	props, _ := enabled.Parameters["properties"].(map[string]any)
	files, _ := props["files"].(map[string]any)
	description, _ := files["description"].(string)
	if strings.Contains(disabled.Description, "send(files)") || !strings.Contains(enabled.Description, "直接用 send(files)") || !strings.Contains(description, "按工作区路径、聊天消息 ID 或公网直链发送") || !strings.Contains(description, "as=photo") {
		t.Fatalf("missing direct file delivery guidance: %q", description)
	}

	client := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{{
		ToolCalls: []llm.ToolCall{{
			ID:   "send-1",
			Name: finalizeToolName,
			Arguments: map[string]any{
				"messages": []any{"补丁和图都放下面啦"},
				"files": []any{
					map[string]any{"path": "outputs/0001-fix.patch"},
					map[string]any{"path": "outputs/chart.png", "as": "photo"},
					"outputs/raw.png",
				},
			},
		}},
	}}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2, FinalizeFilesEnabled: true}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "发给我"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Silent || resp.Text != "补丁和图都放下面啦" {
		t.Fatalf("unexpected text=%q silent=%v", resp.Text, resp.Silent)
	}
	if len(resp.FinalizeFiles) != 3 ||
		resp.FinalizeFiles[0].Path != "outputs/0001-fix.patch" ||
		resp.FinalizeFiles[1].Path != "outputs/chart.png" || resp.FinalizeFiles[1].As != "photo" ||
		resp.FinalizeFiles[2].Path != "outputs/raw.png" {
		t.Fatalf("FinalizeFiles = %#v", resp.FinalizeFiles)
	}
}

func TestFinalizeFilesOnlyDeliveryAndExplicitSilentDrop(t *testing.T) {
	// 只发文件不写正文：不应触发 emptySend 退回重试。
	client := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{{
		ToolCalls: []llm.ToolCall{{
			ID:   "send-files-only",
			Name: finalizeToolName,
			Arguments: map[string]any{
				"messages": []any{},
				"files":    []any{map[string]any{"path": "outputs/pic.png", "as": "auto"}},
			},
		}},
	}}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 3, FinalizeFilesEnabled: true}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "把图发我"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("files-only send should not retry, got %d requests", len(client.requests))
	}
	if !resp.Silent || len(resp.FinalizeFiles) != 1 || resp.FinalizeFiles[0].Path != "outputs/pic.png" {
		t.Fatalf("resp = silent:%v files:%#v", resp.Silent, resp.FinalizeFiles)
	}

	// 显式 silent=true 时丢弃附带 files。
	silentClient := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{{
		ToolCalls: []llm.ToolCall{{
			ID:   "send-silent",
			Name: finalizeToolName,
			Arguments: map[string]any{
				"messages":      []any{},
				"silent":        true,
				"silent_reason": "不是叫我",
				"files":         []any{map[string]any{"path": "outputs/pic.png"}},
			},
		}},
	}}}
	silentRunner, err := NewRunner(silentClient, Config{WorkDir: t.TempDir(), MaxSteps: 2, FinalizeFilesEnabled: true}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	silentResp, err := silentRunner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "路过"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !silentResp.Silent || len(silentResp.FinalizeFiles) != 0 {
		t.Fatalf("explicit silent must drop files, got %#v", silentResp.FinalizeFiles)
	}
}

func TestMidTurnSendForwardsFinalizeFiles(t *testing.T) {
	var captured []FinalizeFile
	registry := NewToolRegistry(finalizeFilesTestTool{
		name: "noop",
		fn:   func(context.Context, map[string]any) (string, error) { return `{"ok":true}`, nil },
	})
	client := &finalizeFilesTestClient{responses: []*llm.GenerateResponse{
		{
			ToolCalls: []llm.ToolCall{
				{ID: "t1", Name: "noop", Arguments: map[string]any{}},
				{ID: "s1", Name: finalizeToolName, Arguments: map[string]any{
					"messages": []any{},
					"files":    []any{map[string]any{"path": "outputs/step1.png", "as": "photo"}},
				}},
			},
		},
		{
			ToolCalls: []llm.ToolCall{{
				ID:        "s2",
				Name:      finalizeToolName,
				Arguments: map[string]any{"messages": []any{"都发完啦"}},
			}},
		},
	}}
	runner, err := NewRunner(client, Config{
		WorkDir:              t.TempDir(),
		MaxSteps:             4,
		FinalizeFilesEnabled: true,
		MidTurnSend: func(_ context.Context, input MidTurnSendInput) (string, error) {
			captured = append(captured, input.FinalizeFiles...)
			return "已发送", nil
		},
	}, registry)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "跑完发图"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "都发完啦" || len(captured) != 1 || captured[0].Path != "outputs/step1.png" || captured[0].As != "photo" {
		t.Fatalf("text=%q captured=%#v", resp.Text, captured)
	}
}

// files 里每项可以是工作区路径，也可以是聊天消息 ID；同时给时以路径为准，数字 ID 照原样转成字符串。
func TestParseFinalizeFilesMessageID(t *testing.T) {
	got := parseFinalizeFiles([]any{
		map[string]any{"message_id": "379082", "media_index": float64(2), "as": "photo"},
		map[string]any{"message_id": float64(381325)},
		map[string]any{"path": "outputs/a.png", "message_id": "1"},
		map[string]any{"as": "photo"},
	})
	want := []FinalizeFile{
		{MessageID: "379082", MediaIndex: 2, As: "photo"},
		{MessageID: "381325"},
		{Path: "outputs/a.png"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("第 %d 项 got %+v want %+v", i, got[i], want[i])
		}
	}
}

// 公网直链用 url；直链误填进 path 或直接给字符串也按 url 取，headers 只跟着 url 走。
func TestParseFinalizeFilesURL(t *testing.T) {
	const link = "https://example.com/a.png"
	got := parseFinalizeFiles([]any{
		map[string]any{"url": link, "as": "photo", "headers": map[string]any{"Referer": "https://example.com/", "Origin": ""}},
		map[string]any{"path": link},
		link,
		map[string]any{"path": "outputs/a.png", "headers": map[string]any{"Referer": "https://example.com/"}},
	})
	want := []FinalizeFile{
		{URL: link, As: "photo", Headers: map[string]string{"Referer": "https://example.com/"}},
		{URL: link},
		{URL: link},
		{Path: "outputs/a.png"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
