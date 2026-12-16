// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 调用方追加的收尾字段出现在工具定义里，模型填了就原样带回；没声明的字段和空值不带，
// 也不能覆盖信封自带的字段。
func TestFinalizeFieldsRoundTrip(t *testing.T) {
	fields := []FinalizeField{{Name: "sticker", Description: "配一张表情包的关键词"}, {Name: "content", Description: "不许覆盖"}}
	definition := finalizeToolDefinition(false, fields...)
	properties, _ := definition.Parameters["properties"].(map[string]any)
	if _, ok := properties["sticker"]; !ok {
		t.Fatalf("sticker missing from finalize schema: %#v", properties)
	}
	if content, _ := properties["content"].(map[string]any); content["description"] == "不许覆盖" {
		t.Fatal("caller field overrode the built-in content field")
	}

	client := &silentFinalizeClient{arguments: map[string]any{
		"content": "嘿嘿，被你发现了", "sticker": " 得意 叉腰 ", "mood": "happy", "silent": false,
	}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2, FinalizeFields: fields[:1]}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "你是不是偷吃了"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "嘿嘿，被你发现了" || len(resp.FinalizeFields) != 1 || resp.FinalizeFields["sticker"] != "得意 叉腰" {
		t.Fatalf("resp = %#v", resp)
	}
}

// 显式静默时表情包也不能触发投递。
func TestFinalizeFieldsDroppedOnExplicitSilentFinish(t *testing.T) {
	client := &silentFinalizeClient{arguments: map[string]any{"content": "", "silent": true, "sticker": "晚安"}}
	runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), MaxSteps: 2, FinalizeFields: []FinalizeField{{Name: "sticker"}}}, NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := runner.Run(context.Background(), Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "晚安"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Silent || resp.Text != "" || len(resp.FinalizeFields) != 0 {
		t.Fatalf("resp = %#v", resp)
	}
}

func TestRichSendBodyBoundaries(t *testing.T) {
	r := &Runner{cfg: Config{FinalizeFields: []FinalizeField{{Name: "rich"}}}}
	call := llm.ToolCall{Name: "send", Arguments: map[string]any{"rich": "正文"}}
	got, err := r.finalSendAction([]llm.ToolCall{call}, "旁白")
	if err != nil || got.Content != "正文" || got.Silent {
		t.Fatalf("unexpected action: %#v %v", got, err)
	}
	if _, err = r.finalSendAction([]llm.ToolCall{call, call}, ""); err == nil {
		t.Fatal("accepted duplicate rich send")
	}
	r.cfg.MidTurnSend = func(context.Context, MidTurnSendInput) (string, error) {
		t.Fatal("rich was sent mid-turn")
		return "", nil
	}
	if _, ok := r.executeMidTurnSend(t.Context(), call.Arguments, nil); ok {
		t.Fatal("accepted mid-turn rich")
	}
	call.Arguments["messages"] = []string{"普通"}
	if _, err = r.finalSendAction([]llm.ToolCall{call}, ""); err == nil {
		t.Fatal("accepted mixed rich and ordinary messages")
	}
	r.cfg.FinalizeFields = nil
	if got, err = r.finalSendAction([]llm.ToolCall{call}, ""); err != nil || got.Content != "普通" {
		t.Fatal("undeclared rich replaced ordinary text")
	}
}

// 超出富消息上限的 rich 不收尾，按协议错误退回模型删减重发，不交给下游压缩改写。
func TestRichSendOverLimitGoesBackToModel(t *testing.T) {
	r := &Runner{cfg: Config{FinalizeFields: []FinalizeField{{Name: "rich", MaxRunes: 4}}}}
	if _, err := r.finalSendAction([]llm.ToolCall{{Name: "send", Arguments: map[string]any{"rich": "四个汉字"}}}, ""); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	_, err := r.finalSendAction([]llm.ToolCall{{Name: "send", Arguments: map[string]any{"rich": "五个汉字呀"}}}, "")
	if err == nil || !strings.Contains(err.Error(), "5 字") {
		t.Fatalf("err = %v", err)
	}
}
