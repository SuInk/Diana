// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// 当前消息注解的覆盖要真的进到拼好的当前消息里，占位符换成实际数字。
func TestPromptNoteOverridesReachCurrentMessage(t *testing.T) {
	event := MessageEvent{
		Kind: EventKindGroup, SelfID: "42", GroupID: "g", UserID: "10001",
		Segments: []MessageSegment{{Type: "at", Data: map[string]string{"qq": "10002"}}, {Type: "text", Data: map[string]string{"text": "看看这几条"}}},
	}
	sources := semanticReferenceContext{RequestedSourceCount: 3, TextSourceCount: 2, MissingSourceCount: 1}

	defaults := currentPromptTextWithSemanticContext(event, "看看这几条", sources, promptAnnotation{})
	for _, want := range []string{"语义指代已定位到 3 条历史来源，其中 2 条包含文字", "其中 1 条来源未能从持久化历史解析"} {
		if !strings.Contains(defaults, want) {
			t.Fatalf("零值注解没有渲染默认文案 %q：\n%s", want, defaults)
		}
	}
	if strings.Contains(defaults, "当前消息包含 @ 标记") || strings.Contains(defaults, "那个 @ 指的就是你") {
		t.Fatalf("不应再附冗余 @ 模板注解：\n%s", defaults)
	}

	overrides := PromptOverrides{
		promptNoteSourcesTextSpec.Key:    "共 {sources} 条来源，{text_sources} 条有字。",
		promptNoteSourcesMissingSpec.Key: "缺 {missing} 条。",
	}
	for _, render := range []func(MessageEvent, string, semanticReferenceContext, promptAnnotation) string{
		currentPromptTextWithSemanticContext, chatGatewayCurrentMessageText,
	} {
		got := render(event, "看看这几条", sources, promptAnnotation{Overrides: overrides})
		if !strings.Contains(got, "\n\n共 3 条来源，2 条有字。缺 1 条。") {
			t.Fatalf("来源注解的占位符没有渲染：\n%s", got)
		}
	}
}

// 同轮补充和只发图这两处不走 promptAnnotation，覆盖分别从参数和 ctx 上取。
func TestPromptNoteOverridesReachSupplementAndImageOnly(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, UserID: "10001", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "再补一句"}}}}
	supplement := proactiveTurnPromptText(event, "", false, PromptOverrides{promptNoteSupplementSpec.Key: "和下一条一起答"})
	if !strings.HasPrefix(supplement, "<same_turn_supplement>\n当前同轮补充消息，和下一条一起答\n") {
		t.Fatalf("同轮补充的覆盖没有生效：%s", supplement)
	}

	image := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	photos := MessageEvent{Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": image}}, {Type: "image", Data: map[string]string{"url": image + "="}}}}
	ctx := withPromptOverrides(context.Background(), PromptOverrides{promptNoteImageOnlyMultiSpec.Key: "看这 {images} 张"})
	message, _ := llmMessageFromEventWithImagesForContextDiagnostics(ctx, photos, "", nil)
	if message.Content != "看这 2 张" {
		t.Fatalf("只发多张图的覆盖没有生效：%q", message.Content)
	}
}

func TestCurrentPromptTextKeepsMentionsCleanWithoutBoilerplateNotes(t *testing.T) {
	both := MessageEvent{
		Kind: EventKindGroup, SelfID: "42", GroupID: "g", UserID: "10001",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "42", "name": "虹夏"}},
			{Type: "at", Data: map[string]string{"qq": "10002", "name": "Diana"}},
			{Type: "text", Data: map[string]string{"text": " 禁止讨论什么"}},
		},
	}
	got := currentPromptTextWithSemanticContext(both, "@虹夏（42） @Diana（10002） 禁止讨论什么", semanticReferenceContext{}, promptAnnotation{})
	if !strings.Contains(got, "<at name='虹夏'>42</at> <at name='Diana'>10002</at> 禁止讨论什么") {
		t.Fatalf("原话中的 @ 与正文应完整保留：\n%s", got)
	}
	for _, unwanted := range []string{"正文里那个 @ 指的就是你", "当前消息包含 @ 标记", "当前消息包含引用/回复标记", "<status>"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("当前消息不应附加冗余注解 %q：\n%s", unwanted, got)
		}
	}
}

// 只发一张图的同轮补充也要有正文：图在正文里占位，标明是哪条消息的。
func TestSupplementTextKeepsImagePlaceholder(t *testing.T) {
	image := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "m_3", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": image}}}}
	got := proactiveTurnPromptText(event, "", false, nil)
	if !strings.Contains(got, ": <image message_id=m_3/>\n</same_turn_supplement>") {
		t.Fatalf("只发图的补充应带图的占位：%s", got)
	}
}

func TestOptionalChatInSupplementKeepsTextWithoutRequiringAnAnswer(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, UserID: "24", RawMessage: "我这边也行了"}
	for _, got := range []string{
		proactiveTurnPromptText(event, event.RawMessage, true, nil),
		updatedReplyRequestText("刚试了", []replyRequestContext{requestContextForReply(event, "")}, true),
	} {
		if !strings.Contains(got, event.RawMessage) || strings.Contains(got, "一并回答") || strings.Contains(got, "最终答案") {
			t.Fatalf("旁听时只应补充上下文 %s", got)
		}
	}
	custom := PromptOverrides{promptNoteSupplementSpec.Key: "自定义说明"}
	if got := proactiveTurnPromptText(event, "", true, custom); !strings.Contains(got, "自定义说明") {
		t.Fatalf("丢失自定义说明 %s", got)
	}
}
