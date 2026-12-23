// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func replyContextTestRequest(history ...string) llm.GenerateRequest {
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设和规则"},
		{Role: llm.RoleSystem, Content: "Runner 协议"},
	}
	for _, line := range history {
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史 12:00] " + line})
	}
	messages = append(messages,
		llm.Message{Role: llm.RoleSystem, Content: "【当前消息的对话对象】小明"},
		llm.Message{Role: llm.RoleUser, Content: "现在几点"},
	)
	return llm.GenerateRequest{Messages: messages, Tools: []llm.ToolDefinition{{Name: "send", Parameters: map[string]any{"type": "object"}}}}
}

// 图上的块按请求顺序分三类，各块合计等于整份请求；同一会话下一轮从头相同的部分不算新发。
func TestReplyContextStoreSegmentsAndCountsNewTokens(t *testing.T) {
	var store replyContextStore
	now := time.Now()
	first := replyContextTestRequest("小红: 早")
	store.note("bot\x00group:1", first, llm.Usage{InputTokens: 900, CachedInputTokens: 0}, 64000, now)
	breakdown, ok := store.overview("bot", now)
	if !ok {
		t.Fatal("no breakdown after the first request")
	}
	var names, kinds []string
	for _, segment := range breakdown.Segments {
		names, kinds = append(names, segment.Name), append(kinds, segment.Kind)
	}
	wantNames := []string{replyContextToolsName, "头部（人设、规则）", "Runner 系统提示", replyContextHistoryName, "【当前消息的对话对象】", replyContextCurrentName}
	wantKinds := []string{"prefix", "prefix", "prefix", "history", "changing", "changing"}
	if len(names) != len(wantNames) {
		t.Fatalf("segments = %v", names)
	}
	for index := range wantNames {
		if names[index] != wantNames[index] || kinds[index] != wantKinds[index] {
			t.Fatalf("segment %d = %s/%s, want %s/%s", index, names[index], kinds[index], wantNames[index], wantKinds[index])
		}
	}
	whole := llm.EstimateToolDefinitionsTokens(first.Tools) + replyContextTestMessagesTokens(first.Messages)
	if breakdown.TotalTokens != whole || breakdown.NewTokens != whole {
		t.Fatalf("first round total=%d new=%d, want both %d", breakdown.TotalTokens, breakdown.NewTokens, whole)
	}
	if breakdown.ContextWindow != 64000 || breakdown.InputTokens != 900 {
		t.Fatalf("window=%d input=%d", breakdown.ContextWindow, breakdown.InputTokens)
	}

	// 下一轮：头部和第一条历史不变，新历史、尾部和当前消息是新的。
	second := replyContextTestRequest("小红: 早", "小明: 在吗")
	store.note("bot\x00group:1", second, llm.Usage{}, 64000, now.Add(time.Minute))
	breakdown, _ = store.overview("bot", now.Add(time.Minute))
	for _, segment := range breakdown.Segments {
		switch segment.Kind {
		case "prefix":
			if segment.NewTokens != 0 {
				t.Fatalf("unchanged prefix %s counted as new: %d", segment.Name, segment.NewTokens)
			}
		case "history":
			if segment.NewTokens <= 0 || segment.NewTokens >= segment.Tokens {
				t.Fatalf("history new=%d of %d, want only the appended line", segment.NewTokens, segment.Tokens)
			}
		}
	}
}

// 多个会话平均成一次；别的机器人和 24 小时前的记录不算。
func TestReplyContextOverviewAveragesRecentSessionsOfOneProfile(t *testing.T) {
	var store replyContextStore
	now := time.Now()
	store.note("bot\x00group:1", replyContextTestRequest("a: 1"), llm.Usage{InputTokens: 100}, 64000, now)
	store.note("bot\x00group:2", replyContextTestRequest("a: 1", "b: 2", "c: 3"), llm.Usage{InputTokens: 300}, 32000, now)
	store.note("other\x00group:1", replyContextTestRequest("x: 1"), llm.Usage{InputTokens: 9999}, 8000, now)
	breakdown, ok := store.overview("bot", now)
	if !ok || breakdown.Sessions != 2 {
		t.Fatalf("sessions = %d ok=%v", breakdown.Sessions, ok)
	}
	if breakdown.InputTokens != 200 || breakdown.ContextWindow != 32000 {
		t.Fatalf("input=%d window=%d, want the average and the smallest window", breakdown.InputTokens, breakdown.ContextWindow)
	}
	if _, ok := store.overview("bot", now.Add(replyContextMaxAge+time.Minute)); ok {
		t.Fatal("records older than 24 hours still shown")
	}
}

// 只追加上下文里往轮的当前消息和机器人回复算聊天历史，头部之后没标题的 system 消息
// 单列「尾部与运行时提示」，都不再落进「其他段落」。
func TestReplyContextBlockClassifiesAppendedTurns(t *testing.T) {
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设和规则"},
		{Role: llm.RoleSystem, Content: "Runner 协议"},
		{Role: llm.RoleUser, Content: "[12-06 18:20:00 #m_1] 小红（u_1）: 早"},
		{Role: llm.RoleUser, Content: "[2026-12-06 18:30:03（UTC+08:00） 星期日 #m_2] 小明（u_2）: 在吗"},
		{Role: llm.RoleAssistant, Content: "在呀"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "search"}}},
		{Role: llm.RoleTool, ToolCallID: "call_1", Content: "结果"},
		{Role: llm.RoleSystem, Content: "说「已设好」之前，本轮必须有工具结果确认。\n【可用贴纸目录】……"},
		{Role: llm.RoleSystem, Content: "<sticker_catalog>\n- st_1: 笑\n</sticker_catalog>"},
		{Role: llm.RoleSystem, Content: "【Owner】user_id=u_1"},
		{Role: llm.RoleUser, Content: "[2026-12-06 18:40:36（UTC+08:00） 星期日 #m_3] 小明（u_2）: 几点了"},
	}
	want := []string{
		"头部（人设、规则）", "Runner 系统提示", replyContextHistoryName, replyContextHistoryName, replyContextHistoryName,
		"工具调用与结果", "工具调用与结果", replyContextTailName, replyContextTailName, "【Owner】", replyContextCurrentName,
	}
	headEnd := leadingSystemMessages(messages)
	for index, message := range messages {
		if name, _ := replyContextBlock(index, len(messages)-1, message, headEnd); name != want[index] {
			t.Fatalf("message %d (%q) = %s, want %s", index, message.Content, name, want[index])
		}
	}
}

// 开头就变了的会话整份算新发，不摊进本轮新发的平均：续接会话的头部仍是 0。
func TestReplyContextOverviewKeepsRebuiltSessionsOutOfNewTokens(t *testing.T) {
	var store replyContextStore
	now := time.Now()
	store.note("bot\x00group:1", replyContextTestRequest("a: 1"), llm.Usage{}, 64000, now)
	store.note("bot\x00group:1", replyContextTestRequest("a: 1", "b: 2"), llm.Usage{}, 64000, now.Add(time.Minute))
	// 另一个会话只有第一轮：整份重发。
	store.note("bot\x00group:2", replyContextTestRequest("x: 1"), llm.Usage{}, 64000, now.Add(time.Minute))
	breakdown, ok := store.overview("bot", now.Add(time.Minute))
	if !ok || breakdown.Sessions != 2 || breakdown.RebuiltSessions != 1 {
		t.Fatalf("sessions=%d rebuilt=%d ok=%v", breakdown.Sessions, breakdown.RebuiltSessions, ok)
	}
	for _, segment := range breakdown.Segments {
		if segment.Kind == "prefix" && segment.NewTokens != 0 {
			t.Fatalf("prefix %s new=%d: rebuilt session leaked into the average", segment.Name, segment.NewTokens)
		}
		if segment.Name == replyContextHistoryName && (segment.NewTokens <= 0 || segment.NewTokens >= segment.Tokens) {
			t.Fatalf("history new=%d of %d, want only the continued session's appended line", segment.NewTokens, segment.Tokens)
		}
	}

	// 头部变了：这个会话本轮算重发；全部会话都是重发时按全部会话算新发。
	changed := replyContextTestRequest("a: 1", "b: 2")
	changed.Messages[0].Content = "改过的人设"
	store.note("bot\x00group:1", changed, llm.Usage{}, 64000, now.Add(2*time.Minute))
	breakdown, _ = store.overview("bot", now.Add(2*time.Minute))
	if breakdown.RebuiltSessions != 2 {
		t.Fatalf("rebuilt=%d, want 2", breakdown.RebuiltSessions)
	}
	// 工具定义没变，仍算沿用；其余各块整份新发。
	for _, segment := range breakdown.Segments {
		if segment.Name != replyContextToolsName && segment.NewTokens != segment.Tokens {
			t.Fatalf("%s new=%d of %d, want everything new", segment.Name, segment.NewTokens, segment.Tokens)
		}
	}
}

// 记录器只记第一个成功的请求：后面的工具步骤不覆盖。
func TestReplyRequestRecorderKeepsFirstSuccessfulRequest(t *testing.T) {
	ctx, recorder := withReplyRequestRecorder(context.Background())
	provider := &replyRequestRecordProvider{provider: replyContextEchoProvider{}}
	for _, text := range []string{"第一步", "第二步"} {
		if _, err := provider.Generate(ctx, llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: text}}}); err != nil {
			t.Fatal(err)
		}
	}
	request, _, _, _, ok := recorder.first()
	if !ok || request.Messages[0].Content != "第一步" {
		t.Fatalf("recorded %#v ok=%v", request.Messages, ok)
	}
}

type replyContextEchoProvider struct{}

func (replyContextEchoProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return &llm.GenerateResponse{Text: "好"}, nil
}

func replyContextTestMessagesTokens(messages []llm.Message) int64 {
	var total int64
	for _, message := range messages {
		total += llm.EstimateMessageTokens(message)
	}
	return total
}

func TestReplyContextTranscriptCountsMaskedSectionsAndMediaOnce(t *testing.T) {
	request := func(last string) llm.GenerateRequest {
		build := buildTranscriptContext([]llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "词条", ContextGroup: transcriptStableGroup + "entity_index"},
			{Role: llm.RoleUser, Content: "[历史] 电话 " + testPhone + "\n\n# 提示\n引用的原话", SourceKey: "k"},
			{Role: llm.RoleUser, Content: "记忆甲"},
			{Role: llm.RoleSystem, Content: "提醒甲", TrailingSystem: true},
			{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: last + "\n\n# 记忆与背景\n用户原话"},
				{Type: llm.ContentPartImageURL, ImageURL: "https://example.org/cat.jpg", Detail: "low"},
			}},
			{Role: llm.RoleSystem, Content: "补充说明", TrailingSystem: true},
		}, transcriptOwnLine, nil, 40, transcriptBudget(BotConfig{}))
		return newSecretPrivacyScope("test-salt", nil).protectRequest(llm.GenerateRequest{Messages: build.messages})
	}
	var store replyContextStore
	now := time.Now()
	first, next := request("第一轮"), request("第二轮")
	store.note("bot\x00group:1", first, llm.Usage{}, 128000, now)
	store.note("bot\x00group:1", next, llm.Usage{}, 128000, now)
	got, _ := store.overview("bot", now)
	want := []string{"头部（人设、规则）", "常驻资料", "最近消息", "记忆与背景", "提示", "最后消息", "随附媒体", replyContextTailName}
	if len(got.Segments) != len(want) {
		t.Fatalf("segments = %+v", got.Segments)
	}
	for i, segment := range got.Segments {
		if segment.Name != want[i] || segment.Tokens <= 0 || (i < 4 && segment.NewTokens != 0) || (i >= 4 && segment.NewTokens != segment.Tokens) {
			t.Fatalf("segment %d = %+v", i, segment)
		}
	}
	if got.Segments[1].Kind != "prefix" || got.Segments[2].Kind != "history" || got.Segments[4].Tokens != llm.EstimateTextTokens("# 提示\n提醒甲\n\n") || got.Segments[6].Tokens < 1024 {
		t.Fatalf("wrong template boundaries: %+v", got.Segments)
	}
	if got.TotalTokens != replyContextTestMessagesTokens(next.Messages) || got.NewTokens != replyContextTestMessagesTokens(next.Messages[4:]) {
		t.Fatalf("split changed totals: %+v", got)
	}
	store.note("bot\x00group:1", next, llm.Usage{}, 128000, now)
	if repeated, _ := store.overview("bot", now); repeated.NewTokens != 0 {
		t.Fatalf("repeated message counted as new: %+v", repeated)
	}
}

func TestReplyContextTranscriptOptionalSectionsStayInOrder(t *testing.T) {
	var store replyContextStore
	now := time.Now()
	full := renderReplyTurn("原话", nil, []string{"记忆"}, []string{"提醒"})
	short := renderReplyTurn("原话\n\n# 提示\n原文", nil, nil, nil)
	store.note("bot\x00a", llm.GenerateRequest{Messages: []llm.Message{short}}, llm.Usage{}, 128000, now)
	if got, _ := store.overview("bot", now); len(got.Segments) != 2 || got.Segments[1].Name != "最后消息" {
		t.Fatalf("unexpected optional sections: %+v", got.Segments)
	}
	store.note("bot\x00b", llm.GenerateRequest{Messages: []llm.Message{full}}, llm.Usage{}, 128000, now.Add(-time.Minute))
	got, _ := store.overview("bot", now)
	if len(got.Segments) != 4 || got.Segments[1].Name != "记忆与背景" || got.Segments[2].Name != "提示" || got.Segments[3].Name != "最后消息" {
		t.Fatalf("wrong order across sessions: %+v", got.Segments)
	}
	want := (llm.EstimateMessageTokens(full) + llm.EstimateMessageTokens(short)) / 2
	if got.TotalTokens != want || got.NewTokens != want {
		t.Fatalf("averaging sections changed totals: got %d/%d, want %d", got.TotalTokens, got.NewTokens, want)
	}
	full.Content = "# 最近消息\n截断"
	if parts := replyContextSegments([]llm.Message{full}, nil, 0, false); len(parts) != 1 || parts[0].Name != replyContextCurrentName || parts[0].Tokens != llm.EstimateMessageTokens(full) {
		t.Fatalf("invalid boundaries should fall back to one message: %+v", parts)
	}
}
