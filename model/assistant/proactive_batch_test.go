// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestProactiveReplyBatchRoutesOnceAndSelectsTarget(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"relevance":{"directed":false,"reason":"在说去吃饭"},"chat_in":{"score":0.05,"reason":"没什么可接"},"burst_1":{"directed":true,"reason":"在问报错怎么处理"}}`,
	}}
	runtime := NewRuntime(BotConfig{
		BotAccount:              "42",
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	candidates := []proactiveReplyCandidate{
		{
			Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "message-1", SenderName: "Alice"},
			Text:  "这个报错应该怎么处理",
		},
		{
			Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-2", MessageID: "message-2", SenderName: "Bob"},
			Text:  "我先去吃饭了",
		},
	}

	event, text, turn, allowed := runtime.routeProactiveReplyBatch(context.Background(), candidates)
	if !allowed {
		t.Fatal("batch route should allow the selected question")
	}
	if event.MessageID != "message-1" || text != "这个报错应该怎么处理" {
		t.Fatalf("selected event = %q text = %q", event.MessageID, text)
	}
	if len(turn) != 1 || turn[0].Event.MessageID != "message-1" {
		t.Fatalf("selected turn = %#v, want only message-1", turn)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("router calls = %d, want 1", len(provider.requests))
	}
	requestText := provider.requests[0].Messages[len(provider.requests[0].Messages)-1].Content
	// 评分喂的是对话稿：两条候选按发送者和正文各占一行，不带账号。
	for _, want := range []string{`Alice（user-1）[burst=1]: 这个报错应该怎么处理`, `Bob（user-2）[current]: 我先去吃饭了`} {
		if !strings.Contains(requestText, want) {
			t.Fatalf("batch transcript missing %s: %s", want, requestText)
		}
	}
	// 账号照主回复写进「昵称（账号）」：认人只看账号。真实号码由隐私代理换成别名，这里的
	// 假 provider 不经过代理，所以看得到原样的账号。
	if strings.Count(requestText, "user-1") != 1 || strings.Count(requestText, "user-2") != 1 {
		t.Fatalf("each candidate account should appear once beside its name: %s", requestText)
	}
	routePrompt := provider.requests[0].Messages[0].Content
	for _, want := range []string{"relevance 只评估标了 [current] 的那一条", "chat_in 综合评估整批新消息", "标了 [burst=k] 的连发消息", "其余未标记的历史消息仅作上下文，不作为回复目标", "同一内容已经回答"} {
		if !strings.Contains(routePrompt, want) {
			t.Fatalf("batch route prompt missing %q: %s", want, routePrompt)
		}
	}
}

func TestProactiveReplyRouterTimeoutKeepsQuestionsSilent(t *testing.T) {
	// 路由超时以前会退回一条词表规则：扫到问号或「怎么/为什么」就当成公开问题强行
	// 回答。那是拿关键词判断语义意图，而且判错的方向是「本来不该说话却开口」。
	// 没有模型结论时保持沉默才是保守的默认值。
	runtime := NewRuntime(BotConfig{
		BotAccount:              "42",
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return failingLLMProvider{err: context.DeadlineExceeded}, nil
	})
	candidate := proactiveReplyCandidate{
		Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "question-1"},
		Text:  "这个报错应该怎么处理？",
	}
	event, _, _, allowed := runtime.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{candidate})
	if allowed {
		t.Fatalf("timed-out routing still produced a reply: %#v", event)
	}
	if !strings.Contains(event.routingReason, "保持沉默") {
		t.Fatalf("routing reason = %q", event.routingReason)
	}
}

func TestProactiveReplyRouterTimeoutKeepsStatementSilent(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return failingLLMProvider{err: context.DeadlineExceeded}, nil
	})
	candidate := proactiveReplyCandidate{
		Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "statement-1"},
		Text:  "我先去吃饭了",
	}
	_, _, _, allowed := runtime.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{candidate})
	if allowed {
		t.Fatal("plain statement should not bypass timed-out semantic routing")
	}
}

func TestProactiveReplyBatchSelectsCompleteSemanticTurn(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"relevance":{"directed":true,"reason":"连着在问算式"},"chat_in":{"score":0.1,"reason":"不是闲聊"},"burst_1":{"directed":true,"reason":"在问算式"},"burst_2":{"directed":true,"reason":"在问算式"}}`,
	}}
	runtime := NewRuntime(BotConfig{
		BotAccount:              "42",
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.9,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	candidates := []proactiveReplyCandidate{
		{Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "message-1"}, Text: "1+1"},
		{Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "message-2"}, Text: "5+6"},
		{Event: MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "message-3"}, Text: "4+8"},
	}

	event, text, turn, allowed := runtime.routeProactiveReplyBatch(context.Background(), candidates)
	if !allowed || event.MessageID != "message-3" || text != "4+8" {
		t.Fatalf("route = event %q text %q allowed %v", event.MessageID, text, allowed)
	}
	// 同一个人连发的几条合成一次回复：最新一条是回复对象，前面的挂在 burstTargets 上一起回答。
	if len(turn) != 1 || len(event.burstTargets) != 2 {
		t.Fatalf("turn = %d, burst targets = %#v, want message-3 answering the two before it", len(turn), event.burstTargets)
	}
	for index, want := range []string{"message-1", "message-2"} {
		if event.burstTargets[index].Event.MessageID != want {
			t.Fatalf("burstTargets[%d] = %q, want %q", index, event.burstTargets[index].Event.MessageID, want)
		}
	}
}
