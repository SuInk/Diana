// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestSplitPersonaChatStyle(t *testing.T) {
	for _, tc := range []struct {
		name, in, head, style string
	}{
		{
			name:  "middle section",
			in:    "## 基本设定\n你是小雪\n\n## 闲聊口吻\n- 回复不超过20字\n- 不用颜文字\n\n## 最高指令\n不泄密",
			head:  "## 基本设定\n你是小雪\n\n## 最高指令\n不泄密",
			style: "- 回复不超过20字\n- 不用颜文字",
		},
		{
			name:  "last section keeps nested bullets",
			in:    "## 基本设定\n你是小雪\n\n## 闲聊口吻\n- 接梗\n  - 示例一句",
			head:  "## 基本设定\n你是小雪",
			style: "- 接梗\n  - 示例一句",
		},
		{
			name: "no section",
			in:   "## 基本设定\n你是小雪",
			head: "## 基本设定\n你是小雪",
		},
		{
			name: "empty section stays in place",
			in:   "## 闲聊口吻\n\n## 基本设定\n你是小雪",
			head: "## 闲聊口吻\n\n## 基本设定\n你是小雪",
		},
		{
			name: "heading must stand alone",
			in:   "## 闲聊口吻和习惯\n短一点",
			head: "## 闲聊口吻和习惯\n短一点",
		},
	} {
		head, style := splitPersonaChatStyle(tc.in)
		if head != tc.head || style != tc.style {
			t.Errorf("%s: got head=%q style=%q, want head=%q style=%q", tc.name, head, style, tc.head, tc.style)
		}
	}
}

// 极简聊天里「## 闲聊口吻」不在系统提示词开头，而是每次请求都接在最后一条。
func TestChatGatewayMovesChatStyleToRequestTail(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Name = "小雪"
	cfg.SystemPrompt = "## 基本设定\n你是{{name}}，在群里聊天。\n\n## 闲聊口吻\n- 回复不超过20字\n\n## 最高指令\n不泄密"
	cfg.ReplySplitRules = []string{}

	provider := &chatGatewayScriptProvider{handler: func(_ context.Context, _ int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
		return &llm.GenerateResponse{Text: "在呢", Model: "test-chat"}, nil
	}}
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", SenderName: "小明", MessageID: "m1", ToMe: true}
	head, _ := rt.chatGatewaySystemPromptParts(event, nil, cfg, RelationshipPolicy{})
	if strings.Contains(head, "回复不超过20字") || strings.Contains(head, "## 闲聊口吻") {
		t.Fatalf("chat style should leave the system head: %q", head)
	}
	if !strings.Contains(head, "你是小雪") || !strings.Contains(head, "## 最高指令") {
		t.Fatalf("rest of the persona should stay in the head: %q", head)
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem},
		{Role: llm.RoleUser, Content: "在吗", Priority: llm.MessagePriorityCurrent},
	}
	if _, err := rt.generateReply(context.Background(), cfg, event, RelationshipPolicy{}, messages, agent.NewToolRegistry()); err != nil {
		t.Fatalf("generateReply failed: %v", err)
	}
	if len(provider.calls) == 0 {
		t.Fatal("no model call")
	}
	sent := provider.calls[0].req.Messages
	last := sent[len(sent)-1]
	if last.Role != llm.RoleSystem || last.Content != "<chat_style>\n- 回复不超过20字\n</chat_style>" {
		t.Fatalf("last message = %#v, want the chat style section", last)
	}
	if strings.Count(renderedRequestText(sent), "回复不超过20字") != 1 {
		t.Fatalf("chat style should appear exactly once in the request")
	}
}

func renderedRequestText(messages []llm.Message) string {
	var b strings.Builder
	for _, message := range messages {
		b.WriteString(message.Content)
		b.WriteString("\n")
	}
	return b.String()
}
