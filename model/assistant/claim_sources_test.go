// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	stdcontext "context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestClaimSourcesSurviveIntoTheNextTurn(t *testing.T) {
	runtime := &Runtime{plugins: NewDefaultPluginManager(), recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "42"}
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: "https://official.example/commit/abc123", Title: "提交页写明改了环境代理"}})
	context := runtime.claimSourceContext(event)
	if !strings.Contains(context, "https://official.example/commit/abc123") {
		t.Fatalf("下一轮拿不到来源链接：%q", context)
	}
	if !strings.Contains(context, "提交页写明改了环境代理") {
		t.Fatalf("来源缺少可对应的结论：%q", context)
	}
	if !strings.Contains(context, "有人索取链接时") {
		t.Fatalf("缺少索取链接才给出的约束：%q", context)
	}
	if other := runtime.claimSourceContext(MessageEvent{GroupID: "43"}); other != "" {
		t.Fatalf("来源不应跨会话可见：%q", other)
	}
}

func TestClaimSourcesIgnoreClaimsWithoutEvidence(t *testing.T) {
	runtime := &Runtime{plugins: NewDefaultPluginManager(), recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{UserID: "u1"}
	runtime.rememberClaimSources(event, []agent.SourceReference{})
	if context := runtime.claimSourceContext(event); context != "" {
		t.Fatalf("没有证据时不该注入来源块：%q", context)
	}
}

func TestClaimSourcesFallBackToRetrievedCandidatesWhenNothingWasBound(t *testing.T) {
	runtime := &Runtime{plugins: NewDefaultPluginManager(), recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "44"}
	// 纯文本收尾也保留工具实际返回的来源。
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: "https://official.example/notice", Title: "公告写明了"}, {URL: "https://searched.example/schedule", Title: "检索到但没绑定"}})
	context := runtime.claimSourceContext(event)
	if !strings.Contains(context, "https://searched.example/schedule") {
		t.Fatalf("没绑定的 claim 丢掉了已检索来源：%q", context)
	}
	if !strings.Contains(context, "https://official.example/notice") {
		t.Fatalf("已绑定证据应当仍然保留：%q", context)
	}
	if strings.Contains(context, "https://aggregator.example/notice") {
		t.Fatalf("已经绑定过证据的 claim 不该再灌候选来源：%q", context)
	}
	if strings.Index(context, "https://official.example/notice") > strings.Index(context, "https://searched.example/schedule") {
		t.Fatalf("模型自己引用的来源应排在候选之前：%q", context)
	}
}

func TestClaimSourcesSwitchStopsRecordingAndClearsWhatWasKept(t *testing.T) {
	plugins := NewDefaultPluginManager()
	runtime := &Runtime{plugins: plugins, recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "88"}
	sources := []agent.SourceReference{{URL: "https://official.example/commit/abc123", Title: "提交页写明改了环境代理"}}
	runtime.rememberClaimSources(event, sources)
	if runtime.claimSourceContext(event) == "" {
		t.Fatal("默认应保留来源以便追问")
	}
	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingSourceRecall: false}); err != nil {
		t.Fatal(err)
	}
	if context := runtime.claimSourceContext(event); context != "" {
		t.Fatalf("关掉开关后不该再注入来源：%q", context)
	}
	runtime.mu.RLock()
	kept := len(runtime.recentClaimSources[sessionKey(event)])
	runtime.mu.RUnlock()
	if kept != 0 {
		t.Fatalf("关掉开关后已存来源应被清掉，仍剩 %d 条", kept)
	}
	runtime.rememberClaimSources(event, sources)
	if context := runtime.claimSourceContext(event); context != "" {
		t.Fatalf("关掉开关后不该继续记录：%q", context)
	}
}

func TestReplyLinkPolicyStaysSilentOnDefaultAndOverridesOtherwise(t *testing.T) {
	plugins := NewDefaultPluginManager()
	runtime := &Runtime{plugins: plugins, recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "99"}
	if rule := runtime.replyLinkPolicyContext(event); rule != "" {
		t.Fatalf("默认档不该注入链接规则，避免和人设打架：%q", rule)
	}
	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingLinkPolicy: replyLinkPolicyAlways}); err != nil {
		t.Fatal(err)
	}
	if rule := runtime.replyLinkPolicyContext(event); !strings.Contains(rule, "附上相关的 URL 原文") {
		t.Fatalf("附带链接档应给出明确规则：%q", rule)
	}
	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingLinkPolicy: replyLinkPolicyNever}); err != nil {
		t.Fatal(err)
	}
	if rule := runtime.replyLinkPolicyContext(event); !strings.Contains(rule, "不要在回复里给出 URL") {
		t.Fatalf("禁链档应给出明确规则：%q", rule)
	}
}

func TestReplyLinkPolicyNeverKeepsSourcesOutOfContextButNotDiscarded(t *testing.T) {
	plugins := NewDefaultPluginManager()
	runtime := &Runtime{plugins: plugins, recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "100"}
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: "https://official.example/commit/abc123", Title: "提交页写明改了环境代理"}})
	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingLinkPolicy: replyLinkPolicyNever}); err != nil {
		t.Fatal(err)
	}
	if context := runtime.claimSourceContext(event); context != "" {
		t.Fatalf("禁链时不该把 URL 送进上下文：%q", context)
	}
	if _, err := plugins.UpdateSettings(webSearchPluginID, map[string]any{webSearchSettingLinkPolicy: replyLinkPolicyOnRequest}); err != nil {
		t.Fatal(err)
	}
	if context := runtime.claimSourceContext(event); !strings.Contains(context, "https://official.example/commit/abc123") {
		t.Fatalf("改回默认档后来源应立刻可用：%q", context)
	}
}

func TestClaimSourcesDedupeExpireAndCap(t *testing.T) {
	now := time.Now()
	records := []claimSourceRecord{
		{URL: "https://a.example/1", SavedAt: now},
		{URL: "https://a.example/1", SavedAt: now},
		{URL: "https://stale.example/old", SavedAt: now.Add(-recentClaimSourceTTL - time.Minute)},
	}
	for index := 0; index < recentClaimSourceLimit+3; index++ {
		records = append(records, claimSourceRecord{URL: "https://b.example/" + string(rune('a'+index)), SavedAt: now})
	}
	out := dedupeClaimSources(records, now)
	if len(out) != recentClaimSourceLimit {
		t.Fatalf("条目数=%d，want %d", len(out), recentClaimSourceLimit)
	}
	seen := map[string]bool{}
	for _, record := range out {
		if seen[record.URL] {
			t.Fatalf("出现重复来源：%#v", out)
		}
		seen[record.URL] = true
		if strings.Contains(record.URL, "stale.example") {
			t.Fatalf("过期来源没有被丢弃：%#v", out)
		}
	}
}

func TestClaimSourcesKeepNewestAcrossRuns(t *testing.T) {
	runtime := &Runtime{plugins: NewDefaultPluginManager(), recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{GroupID: "7"}
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: "https://first.example/page", Title: "第一轮结论"}})
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: "https://second.example/page", Title: "第二轮结论"}})
	context := runtime.claimSourceContext(event)
	first := strings.Index(context, "https://first.example/page")
	second := strings.Index(context, "https://second.example/page")
	if first < 0 || second < 0 {
		t.Fatalf("两轮来源都应保留：%q", context)
	}
	if second > first {
		t.Fatalf("最近一轮的来源应排在前面：%q", context)
	}
}

// 2026-12-21 生产：来源清单标成常驻资料、排在聊天记录前面，相邻两次主回复 496 对里变了
// 60 次，每变一次后面的聊天记录都接不上前缀缓存。清单变了，聊天记录及其之前的部分要逐字不变。
func TestClaimSourcesDoNotBreakHistoryPrefix(t *testing.T) {
	runtime := &Runtime{plugins: NewDefaultPluginManager(), recentClaimSources: map[string][]claimSourceRecord{}}
	event := MessageEvent{Kind: EventKindGroup, GroupID: "42"}
	build := func() []llm.Message {
		in := &replyContextInput{preload: &promptContextPreload{}}
		background, _, _ := runtime.replyBackground(stdcontext.Background(), event, in, true, semanticReferencePromptContext{})
		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "词条", ContextGroup: transcriptStableGroup + "entity_index"},
			{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: 早", SourceKey: "k1"},
		}
		messages = append(messages, background...)
		messages = append(messages,
			llm.Message{Role: llm.RoleUser, Content: "<status>本轮</status>", Transient: true},
			llm.Message{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 链接呢", Priority: llm.MessagePriorityCurrent})
		return buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}), transcriptRoundsBudget).messages
	}
	before := build()
	const url = "https://official.example/commit/abc123"
	runtime.rememberClaimSources(event, []agent.SourceReference{{URL: url, Title: "提交页"}})
	after := build()

	history := -1
	for index, message := range after {
		if strings.HasPrefix(message.Content, "# "+replyRecentTitle+"\n") {
			history = index
		}
	}
	if history < 0 || len(before) <= history {
		t.Fatalf("没有单独的聊天记录: %#v", after)
	}
	for index := 0; index <= history; index++ {
		if before[index].Content != after[index].Content {
			t.Fatalf("来源清单改动了第 %d 条前缀:\n%s\n---\n%s", index, before[index].Content, after[index].Content)
		}
	}
	found := false
	for _, message := range after[history+1:] {
		found = found || strings.Contains(message.Content, url)
	}
	if !found {
		t.Fatalf("来源清单要跟在聊天记录后面: %#v", after)
	}
}
