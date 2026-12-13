// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestBuildReplyContextOrder(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.SystemPrompt = "测试人设"
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", MessageID: "m2", SenderName: "甲", RawMessage: "本轮问题"}
	event.imageContextNotice = "来源图已失效"
	history := []MessageEvent{{Kind: EventKindGroup, GroupID: event.GroupID, UserID: "2002", MessageID: "m1", SenderName: "乙", RawMessage: "先前发言"}}
	registry := agent.NewToolRegistry()
	defer registry.Close()
	in := replyContextInput{
		cfg: cfg, text: event.RawMessage, registry: registry, history: history, chatHistory: history,
		plugins: []PluginResponse{{Context: "测试插件内容"}},
		preload: &promptContextPreload{
			memoryEntityIndex: "测试实体索引",
			worldBookContext:  "测试世界书",
			memoryCueContext:  "临时记忆线索",
			forwardedOpinion:  "临时核对结果",
			sessionThread:     "测试会话便签",
		},
	}
	out, err := r.buildReplyContext(context.Background(), event, &in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"测试人设", "测试实体索引", "先前发言", "测试插件内容", "测试世界书", "临时记忆线索", "临时核对结果", "测试会话便签", "<calendar>", event.RawMessage}
	var got []string
	breakpoints := 0
	for _, m := range out.messages {
		if strings.Contains(m.Content, event.RawMessage) && strings.Count(m.Content, event.imageContextNotice) != 1 {
			t.Errorf("media notice missing or duplicated: %q", m.Content)
		}
		if m.CacheBreakpoint {
			breakpoints++
			if !strings.Contains(m.Content, history[0].RawMessage) {
				t.Errorf("cache breakpoint outside history: %q", m.Content)
			}
		}
		for _, part := range want {
			if !strings.Contains(m.Content, part) {
				continue
			}
			got = append(got, part)
			if m.Transient != (part == "临时记忆线索" || part == "临时核对结果" || part == "测试会话便签" || part == "<calendar>") {
				t.Errorf("wrong transient flag for %q", part)
			}
		}
	}
	if breakpoints != 1 || !slices.Equal(got, want) {
		t.Fatalf("breakpoints = %d, got %q, want %q", breakpoints, got, want)
	}
}

func TestBuildReplyContextAuthoritativePlugin(t *testing.T) {
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", MessageID: "m2", RawMessage: "本轮问题"}
	event.imageContextNotice = "来源图已失效"
	history := []MessageEvent{{Kind: EventKindGroup, GroupID: event.GroupID, UserID: "2002", MessageID: "m1", RawMessage: "不应进入的普通历史"}}
	in := replyContextInput{
		cfg: cfg, text: event.RawMessage, history: history, chatHistory: history,
		plugins: []PluginResponse{{RecallDisclosure: true, Context: "插件提供的原文"}},
	}
	out, err := r.buildReplyContext(context.Background(), event, &in)
	if err != nil {
		t.Fatal(err)
	}
	facts, current := 0, 0
	for _, m := range out.messages {
		if strings.Contains(m.Content, event.RawMessage) && strings.Count(m.Content, event.imageContextNotice) != 1 {
			t.Errorf("media notice missing or duplicated: %q", m.Content)
		}
		if m.CacheBreakpoint || strings.Contains(m.Content, history[0].RawMessage) || strings.Contains(m.Content, "<calendar>") {
			t.Fatalf("unexpected chat history or gateway context: %q", m.Content)
		}
		if strings.Contains(m.Content, in.plugins[0].Context) {
			facts++
		}
		if strings.Contains(m.Content, event.RawMessage) {
			current++
		}
	}
	if facts != 1 || current != 1 || out.dependencyIndex != -1 {
		t.Fatalf("facts=%d, current=%d, dependency=%d", facts, current, out.dependencyIndex)
	}
}
