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

const renderFinalizeTestTable = "| 名次 | 模型 | 得分 |\n|---|---|---:|\n| 1 | A | 100% |\n| 2 | B | 96% |"

const renderFinalizeFieldName = "render"

// renderFinalizeLLMProvider 在收尾时按需填 render；sawField 记下收尾工具是否带了这个字段。
type renderFinalizeLLMProvider struct {
	capturingLLMProvider
	table    string
	sawField bool
}

func (p *renderFinalizeLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	response, err := p.capturingLLMProvider.Generate(ctx, req)
	if err != nil || response.Text != p.reply {
		return response, err
	}
	for _, tool := range req.Tools {
		if tool.Name != "send" {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		_, p.sawField = properties[renderFinalizeFieldName]
		arguments := map[string]any{"content": response.Text}
		if p.table != "" {
			arguments[renderFinalizeFieldName] = p.table
		}
		response.ToolCalls = []llm.ToolCall{{ID: "finalize", Name: tool.Name, Arguments: arguments}}
		response.Text = ""
	}
	return response, nil
}

func renderFinalizeRuntime(t *testing.T, provider *renderFinalizeLLMProvider, browser bool) (*Runtime, *recordingChannel) {
	t.Helper()
	channel := &recordingChannel{}
	// 默认插件表里「网页渲染」是开着的；空插件表等于它没装。
	plugins := NewPluginManager()
	if browser {
		plugins = NewDefaultPluginManager()
	}
	rt := NewRuntime(BotConfig{AgentEnabled: true}.WithDefaults(), channel, plugins, nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	return rt, channel
}

// 普通榜单回复只发文字；即使内置浏览器可用，收尾协议也不再提供隐式出图字段。
func TestReplyFinalizeDoesNotOfferRenderField(t *testing.T) {
	withFastSendTiming(t)
	for _, browser := range []bool{true, false} {
		provider := &renderFinalizeLLMProvider{capturingLLMProvider: capturingLLMProvider{reply: "前几名如下<diana-br/>1. A：100%<diana-br/>2. B：96%"}}
		rt, channel := renderFinalizeRuntime(t, provider, browser)
		event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "rank", RawMessage: "来个榜单看看"}
		if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
			t.Fatal(err)
		}
		if provider.sawField {
			t.Fatal("agent_finalize still offered the render field")
		}
		var text strings.Builder
		for _, message := range channel.sentSnapshot() {
			if len(message.ImageURLs) != 0 {
				t.Fatalf("unexpected rendered image: %#v", message)
			}
			text.WriteString(message.Text)
		}
		if !strings.Contains(text.String(), "96%") {
			t.Fatalf("ranking lost: %q", text.String())
		}
	}
}

// 模型可能沿用历史里的旧信封，未声明的 render 字段不再触发任何出图。
func TestReplyFinalizeIgnoresLegacyRenderField(t *testing.T) {
	withFastSendTiming(t)
	provider := &renderFinalizeLLMProvider{capturingLLMProvider: capturingLLMProvider{reply: "前几名如下"}, table: renderFinalizeTestTable}
	rt, channel := renderFinalizeRuntime(t, provider, true)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "rank", RawMessage: "来个榜单看看"}
	if _, err := rt.replyTo(context.Background(), event, event.RawMessage); err != nil {
		t.Fatal(err)
	}
	if provider.sawField {
		t.Fatal("agent_finalize offered the removed field")
	}
	var text strings.Builder
	for _, message := range channel.sentSnapshot() {
		if len(message.ImageURLs) != 0 {
			t.Fatalf("legacy field sent an image: %#v", message)
		}
		text.WriteString(message.Text + "\n")
	}
	if !strings.Contains(text.String(), "前几名如下") {
		t.Fatalf("reply lost: %q", text.String())
	}
}

// 「不拿效果图冒充已修改」写在渲染工具的描述里，不再另写进系统提示词。
func TestRenderToolsRefuseToStandInForRealEdits(t *testing.T) {
	rt := NewRuntime(BotConfig{AgentEnabled: true}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001"}
	for _, tool := range []agent.Tool{newDianaRenderTool(rt, event), newDianaRenderTool(rt, event).withMedia(nil, RelationshipPolicy{})} {
		desc := tool.Description()
		if !strings.Contains(desc, "冒充") && !strings.Contains(desc, "代替实际修改") {
			t.Fatalf("%s 描述没说不拿效果图冒充修改：%q", tool.Name(), desc)
		}
	}
}
