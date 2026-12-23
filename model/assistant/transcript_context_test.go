// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// oneRound 是记录里只有 human、刚回过 reply 的上一轮。
func oneRound(human, reply string) transcriptTurn {
	turn := transcriptTurn{lines: []string{human}}
	turn.setReply(reply, "", 0)
	return turn
}

// transcriptReplies 是上一轮里还没进记录的回复。
func transcriptReplies(turn transcriptTurn) string {
	var replies []string
	for _, line := range turn.pending {
		if line.reply {
			replies = append(replies, line.own)
		}
	}
	return strings.Join(replies, "|")
}

func transcriptOwnLine(message llm.Message, text string) string {
	return "[" + message.SourceKey + "] Diana（10000）: " + text
}

// 主回复的上下文照 chatluna 组织：聊天记录（含机器人自己的话）在「# 最近消息」，记忆
// 单独一条排在当前消息前，尾部 system 进「# 提示」，和「# 最后消息」同一条。
// 以前几轮的工具步骤不进去，当前消息之后的（进度存档）原样接在后面。
func TestBuildTranscriptContextOrdersSections(t *testing.T) {
	history := agent.HistoryReplyMessages("h1", "早上好呀，今天也要元气满满<diana-message/>记得吃早饭")
	history[0].SourceKey = "k1"
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-07 10:00:00 #m_1] 晴天（50001）: 早", SourceKey: "k0"},
		history[0], history[1],
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: llm.HistoryToolCallIDPrefix + "x", Name: "search"}}},
		{Role: llm.RoleTool, ToolCallID: llm.HistoryToolCallIDPrefix + "x", ToolName: "search", Content: "（结果略）"},
		{Role: llm.RoleUser, Content: "【关系、权限与分层长期记忆】\n- [偏好] 晴天爱喝奶茶"},
		{Role: llm.RoleSystem, Content: "<sticker_catalog>\n- st_1: 开心\n</sticker_catalog>", TrailingSystem: true},
		{Role: llm.RoleUser, Content: "[12-07 10:01:00 #m_2] 雨天（50002）: 在吗", Priority: llm.MessagePriorityCurrent},
		{Role: llm.RoleAssistant, Content: "（本轮工具循环）"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	if len(build.messages) != 5 || build.messages[0].Content != "人设" || build.messages[4].Content != "（本轮工具循环）" {
		t.Fatalf("应只剩系统头、三条 user 和当前消息之后的部分: %#v", build.messages)
	}
	want := "# 最近消息\n" +
		"[12-07 10:00:00 #m_1] 晴天（50001）: 早\n\n" +
		"[k1] Diana（10000）: 早上好呀，今天也要元气满满\n记得吃早饭\n\n" +
		"# 记忆与背景\n<recalled_context>\n【关系、权限与分层长期记忆】\n- [偏好] 晴天爱喝奶茶\n</recalled_context>\n\n" +
		"# 提示\n<sticker_catalog>\n- st_1: 开心\n</sticker_catalog>\n\n" +
		"# 最后消息\n[12-07 10:01:00 #m_2] 雨天（50002）: 在吗"
	if got := transcriptText(transcriptBuild{messages: build.messages[1:4]}); got != want {
		t.Fatalf("本轮 user 不对:\n%s\n---want---\n%s", got, want)
	}
	if build.messages[1].Role != llm.RoleUser || !reflect.DeepEqual(build.turn.seen, map[string]bool{
		"[12-07 10:00:00 #m_1] 晴天（50001）: 早":      true,
		"[k1] Diana（10000）: 早上好呀，今天也要元气满满\n记得吃早饭": true,
	}) {
		t.Fatalf("记给下一轮的聊天记录不对: %#v", build.turn.seen)
	}
}

// 重新开始时只带最近约 3000 token，留出往后追加的余量；短消息多时最多带到配置的条数。
func TestBuildTranscriptContextRestartKeepsRecentTokens(t *testing.T) {
	limit, budget := transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{})
	if limit != 79 || budget != 8000 || transcriptRestartBudget(budget) != 3000 {
		t.Fatalf("默认取 79 条、累积 8000、重新开始带 3000，实际 %d、%d、%d", limit, budget, transcriptRestartBudget(budget))
	}
	build := func(body string) transcriptBuild {
		messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设"}}
		for index := 0; index < 100; index++ {
			messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: " + itoa(index) + body, SourceKey: "k" + itoa(index)})
		}
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 当前"})
		return buildTranscriptContext(messages, transcriptOwnLine, nil, limit, budget)
	}
	long := build(strings.Repeat("长", 200)).turn
	if got := transcriptTokens(long.lines); got > 3000 || got < 2700 || !strings.Contains(long.lines[len(long.lines)-1], "99长") {
		t.Fatalf("应带最近约 3000 token: %d 条，%d token", len(long.lines), got)
	}
	if short := build("短").turn; len(short.lines) != limit {
		t.Fatalf("短消息最多带 %d 条，实际 %d", limit, len(short.lines))
	}
}

// 生产 2026-12-23：群里短句多，按 80 条重新开始，每 5 次回复就断一次，离占满上下文还很远。
// 现在按 token 算，条数再多，没超总量就一直往后追加。
func TestBuildTranscriptContextAccumulatesByTokens(t *testing.T) {
	limit, budget := transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{})
	var history []llm.Message
	var state *transcriptTurn
	restarts := 0
	for round := 0; round < 12; round++ {
		for index := 0; index < 20; index++ {
			id := itoa(1000 + len(history))
			history = append(history, llm.Message{Role: llm.RoleUser, SourceKey: id, HistoryTime: int64(1000 + len(history)),
				Content: "[12-23 10:00:00 #" + id + "] 晴天（50001）: 短句"})
		}
		current := history[len(history)-1]
		current.Priority = llm.MessagePriorityCurrent
		messages := append([]llm.Message{{Role: llm.RoleSystem, Content: "人设"}}, history[max(0, len(history)-1-limit):len(history)-1]...)
		build := buildTranscriptContext(append(messages, current), transcriptOwnLine, state, limit, budget)
		if state != nil && !reflect.DeepEqual(build.turn.lines[:min(len(build.turn.lines), len(state.lines))], state.lines) {
			restarts++
		}
		if got := transcriptTokens(build.turn.lines); got > budget {
			t.Fatalf("第 %d 轮累积 %d token，超过上限", round, got)
		}
		state = &build.turn
	}
	if len(state.lines) <= 80 || restarts != 0 {
		t.Fatalf("240 条短句没到 8000 token，不该重新开始: %d 条，重新开始 %d 次", len(state.lines), restarts)
	}
}

// 两次回复之间来的消息比窗口还多时，中间漏了一段。接着写会让前后两段像是连着说的，
// 应重新开始。
func TestBuildTranscriptContextRestartsAfterGap(t *testing.T) {
	previous := oneRound("[12-23 10:00:00 #1] 晴天（50001）: 很早的话", "在")
	previous.sources = map[string]string{"user:1": previous.lines[0]}
	var messages []llm.Message
	for index := 0; index < 6; index++ {
		id := itoa(100 + index)
		messages = append(messages, llm.Message{Role: llm.RoleUser, SourceKey: id, HistoryTime: int64(index + 10), Content: "[12-23 12:00:00 #" + id + "] 雨天（50002）: 新话题"})
	}
	messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "当前"})
	if got := buildTranscriptContext(messages, transcriptOwnLine, &previous, 6, 8000).messages[0].Content; strings.Contains(got, "很早的话") {
		t.Fatalf("窗口接不上时应重新开始: %s", got)
	}
	if got := buildTranscriptContext(messages, transcriptOwnLine, &previous, 7, 8000).messages[0].Content; !strings.Contains(got, "很早的话") {
		t.Fatalf("窗口没满说明没有漏消息，应接着写: %s", got)
	}
}

// 历史轮次合入同一条时间线，已展示过的消息不重复。
func TestBuildTranscriptContextFoldsAgainstPreviousTurn(t *testing.T) {
	previous := &transcriptTurn{
		lines:   []string{"第一轮原话", "[] Diana（10000）: 第一轮的回复", "上一轮原话"},
		pending: []transcriptLine{{own: "上一轮的回复", reply: true}},
		seen:    map[string]bool{"a": true, "b": true, "c": true},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "b", SourceKey: "kb"},
		{Role: llm.RoleUser, Content: "c", SourceKey: "kc"},
		{Role: llm.RoleUser, Content: "d", SourceKey: "kd"},
		{Role: llm.RoleUser, Content: "当前"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	want := "# 最近消息\n第一轮原话\n\n[] Diana（10000）: 第一轮的回复\n\n上一轮原话\n\n[] Diana（10000）: 上一轮的回复\n\nd\n\n# 最后消息\n当前"
	if len(build.messages) != 2 || build.messages[1].Content != want || build.turn.lines[len(build.turn.lines)-1] != "d" {
		t.Fatalf("时间线或本轮新增原文错误: %#v", build)
	}
	if !build.turn.seen["d"] {
		t.Fatalf("新的聊天记录要记进已发: %#v", build.turn.seen)
	}
}

// 连续三轮共用历史前缀，动态资料只出现一次。
func TestBuildTranscriptContextAppendsAcrossRounds(t *testing.T) {
	memory := llm.Message{Role: llm.RoleUser, Content: "【关系、权限与分层长期记忆】\n- [偏好] 晴天爱喝奶茶"}
	lines := []string{"[12-13 10:00:00 #1] 晴天（50001）: 早", "[12-13 10:01:00 #2] 雨天（50002）: 在吗", "[12-13 10:02:00 #3] 晴天（50001）: 吃了吗", "[4] 雨天（50002）: 还没"}
	var state *transcriptTurn
	var prefix string
	for round := 1; round <= 3; round++ {
		messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设"}}
		for index, line := range lines[:round] {
			messages = append(messages, llm.Message{Role: llm.RoleUser, Content: line, SourceKey: line, HistoryTime: int64(10 * (index + 1))})
		}
		messages = append(messages, memory, llm.Message{Role: llm.RoleUser, Content: lines[round], HistoryTime: int64(10 * (round + 1)), Priority: llm.MessagePriorityCurrent})
		build := buildTranscriptContext(messages, transcriptOwnLine, state, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
		body := transcriptText(transcriptBuild{messages: build.messages[1:]})
		if len(build.messages) != 4 || !strings.HasPrefix(body, prefix) || strings.Count(body, "# 最后消息") != 1 || strings.Count(body, "晴天爱喝奶茶") != 1 || strings.Count(body, "Diana（10000）") != round-1 {
			t.Fatalf("第 %d 轮上下文错误: %s", round, body)
		}
		for _, line := range lines[:round+1] {
			if strings.Count(body, line) != 1 {
				t.Fatal(body)
			}
		}
		prefix, _, _ = strings.Cut(body, "\n\n# 记忆与背景")
		prefix += "\n\n" + lines[round]
		build.turn.setReply("回复"+string(rune('0'+round)), "", int64(10*(round+1)+1))
		state = &build.turn
	}
}

func TestBuildTranscriptContextKeepsTransientStatusOutOfLaterTurns(t *testing.T) {
	status := llm.Message{Role: llm.RoleUser, Content: "<status>草稿 draft_1 待审批</status>", Transient: true}
	first := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		status,
		{Role: llm.RoleUser, Content: "请发草稿", Priority: llm.MessagePriorityCurrent},
	}, transcriptOwnLine, nil, 10, transcriptBudget(BotConfig{}))
	if len(first.messages) != 3 || !reflect.DeepEqual(first.messages[1], status) ||
		!strings.Contains(first.messages[2].Content, "# 最后消息\n请发草稿") {
		t.Fatalf("本轮需要同时发送状态和真实用户消息: %#v", first.messages)
	}
	first.turn.setReply("草稿已提交", "", 0)
	next := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "继续聊天", Priority: llm.MessagePriorityCurrent},
	}, transcriptOwnLine, &first.turn, 10, transcriptBudget(BotConfig{}))
	if len(next.messages) != 2 || !strings.Contains(next.messages[1].Content, "请发草稿") || !strings.Contains(next.messages[1].Content, "Diana（10000）: 草稿已提交") {
		t.Fatalf("下一轮需要保留真实聊天: %#v", next.messages)
	}
	for _, message := range next.messages {
		if strings.Contains(message.Content, "draft_1") {
			t.Fatalf("临时状态进入下一轮: %q", message.Content)
		}
	}
}

// 生产 12-19：本轮状态、会话便签每轮都变，以前排在聊天记录那条 user 前面，主回复
// 每轮只命中人设和工具，历史全按未缓存计费。「# 最近消息」应单独在前，本轮块接在
// 它后面，当前消息仍是最后一条；上一轮发过的聊天记录原样留在前缀里。
func TestBuildTranscriptContextKeepsTransientAfterRounds(t *testing.T) {
	turnMessages := func(index int) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "【圈内实体与术语索引】小橘=猫", ContextGroup: transcriptStableGroup + "entity_index"},
			{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: 第" + itoa(index) + "句", SourceKey: "k" + itoa(index)},
			{Role: llm.RoleUser, Content: "<calendar>今天</calendar>", Transient: true},
			{Role: llm.RoleUser, Content: "<status>心情第" + itoa(index) + "轮</status>", Transient: true},
			{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 问" + itoa(index), Priority: llm.MessagePriorityCurrent},
		}
	}
	limit := transcriptRecentLimit(BotConfig{})
	check := func(build transcriptBuild, index int) {
		t.Helper()
		messages := build.messages
		if len(messages) != 6 || !strings.HasPrefix(messages[2].Content, "# 最近消息\n") || strings.Contains(messages[2].Content, "# 最后消息") ||
			messages[3].Content != "<calendar>今天</calendar>" || messages[4].Content != "<status>心情第"+itoa(index)+"轮</status>" ||
			!strings.HasPrefix(messages[5].Content, "# 最后消息\n") || !strings.HasSuffix(messages[5].Content, "问"+itoa(index)) {
			t.Fatalf("第 %d 轮顺序不对: %#v", index, messages)
		}
		if len(messages[5].TextSections) != 1 || messages[5].TextSections[0].Line != 0 || messages[2].Transient || !messages[3].Transient {
			t.Fatalf("拆开后的分节或临时标记不对: %#v", messages)
		}
	}
	first := buildTranscriptContext(turnMessages(1), transcriptOwnLine, nil, limit, transcriptBudget(BotConfig{}))
	check(first, 1)
	first.turn.setReply("在", "", 0)
	second := buildTranscriptContext(turnMessages(2), transcriptOwnLine, &first.turn, limit, transcriptBudget(BotConfig{}))
	check(second, 2)
	if !reflect.DeepEqual(second.messages[:2], first.messages[:2]) || !strings.HasPrefix(second.messages[2].Content, first.messages[2].Content) {
		t.Fatalf("上一轮发过的聊天记录应原样留在前缀里:\n%s\n---prev---\n%s", second.messages[2].Content, first.messages[2].Content)
	}
}

// 生产 12-08：窗口中间一条聊天记录变了（图片描述后来补上），按连续一段折叠就整段重发。
// 逐条判断：没变的不发，变了的那条照发。
func TestBuildTranscriptContextSkipsSeenLinesAroundChangedOne(t *testing.T) {
	previous := &transcriptTurn{
		lines:   []string{"上一轮"},
		pending: []transcriptLine{{own: "回复", reply: true}},
		seen:    map[string]bool{"a": true, "图：尚无缓存描述": true, "c": true},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "a", SourceKey: "ka"},
		{Role: llm.RoleUser, Content: "图：一只猫", SourceKey: "kb"},
		{Role: llm.RoleUser, Content: "c", SourceKey: "kc"},
		{Role: llm.RoleUser, Content: "d", SourceKey: "kd"},
		{Role: llm.RoleUser, Content: "当前"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	if got := build.messages[1].Content; !strings.HasPrefix(got, "# 最近消息\n上一轮\n\n[] Diana（10000）: 回复\n\n图：一只猫\n\nd\n\n# 最后消息\n当前") {
		t.Fatalf("只发变了的和新的: %q", got)
	}
}

// 估算 token 超了预算就重新开始，记忆段重新发一次。
func TestBuildTranscriptContextRestartsOverBudget(t *testing.T) {
	previous := &transcriptTurn{
		lines: []string{strings.Repeat("很长的一轮", 200), "b"},
		seen:  map[string]bool{"a": true, "b": true},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "b", SourceKey: "kb"},
		{Role: llm.RoleUser, Content: "记忆甲"},
		{Role: llm.RoleUser, Content: "当前"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), 300)
	if len(build.messages) != 4 || len(build.turn.lines) != 1 {
		t.Fatalf("超预算要丢掉前面各轮: %#v", build.messages)
	}
	if got := transcriptText(transcriptBuild{messages: build.messages[1:]}); got != "# 最近消息\nb\n\n# 记忆与背景\n<recalled_context>\n记忆甲\n</recalled_context>\n\n# 最后消息\n当前" {
		t.Fatalf("重新开始要带上聊天记录和记忆段: %q", got)
	}
}

// 当前消息带的图片跟着本轮 user 一起发。
func TestBuildTranscriptContextKeepsCurrentImages(t *testing.T) {
	image := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "https://example.com/a.png"}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "[历史] 晴天（50001）: 看图"}, image}},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	parts := build.messages[1].Parts
	if len(parts) != 2 || parts[0].Type != llm.ContentPartText || !strings.Contains(parts[0].Text, "# 最后消息\n[历史] 晴天（50001）: 看图") || !reflect.DeepEqual(parts[1], image) {
		t.Fatalf("图片要跟着本轮 user: %#v", parts)
	}
}

// 2026-12-08 线上：群友 @ 机器人发图问「解释一下」，前面附了两张候选图，各标着「不是本条
// 消息自带的」，本条的图排在最后、没有任何标注，模型就当本条没图。图都挪到末尾时，
// 每张图前面的标签要跟着图走，正文里只留正文。
func TestBuildTranscriptContextKeepsImageLabelsWithImages(t *testing.T) {
	candidate := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "https://example.com/candidate.png"}
	own := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "https://example.com/own.png"}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Parts: []llm.ContentPart{
			{Type: llm.ContentPartText, Text: "【最近上下文中的图片（候选，不是本条消息自带的）】"},
			{Type: llm.ContentPartText, Text: "图1：群友 18:52:36发的图（原图，message_id=800）"},
			candidate,
		}},
		{Role: llm.RoleUser, Parts: []llm.ContentPart{
			{Type: llm.ContentPartText, Text: "[12-08 18:53:19 #900] 晴天（50001）: 解释一下\n<image message_id=900/>"},
			{Type: llm.ContentPartText, Text: "<image message_id=900/>"},
			own,
		}},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	parts := build.messages[1].Parts
	want := []llm.ContentPart{
		{Type: llm.ContentPartText, Text: "图1：群友 18:52:36发的图（原图，message_id=800）"},
		candidate,
		{Type: llm.ContentPartText, Text: "<image message_id=900/>"},
		own,
	}
	if len(parts) != len(want)+1 || !reflect.DeepEqual(parts[1:], want) {
		t.Fatalf("标签要紧挨在各自的图前面: %#v", parts)
	}
	body := parts[0].Text
	if !strings.HasSuffix(body, "# 最后消息\n[12-08 18:53:19 #900] 晴天（50001）: 解释一下\n<image message_id=900/>") {
		t.Fatalf("最后消息那一行要带图片占位: %q", body)
	}
	if strings.Contains(body, "图1：") {
		t.Fatalf("图的标签不该留在正文里: %q", body)
	}
}

// 当前消息自己带的图：正文行里占位，附图前面加同样的标签；被引用消息里的图标被引用那条的
// message_id，另给的图（语义来源、插件）不加标签。
func TestLLMMessageFromEventLabelsOwnAndQuotedImages(t *testing.T) {
	ownURL := testImageDataURL(t, 32, 32)
	quotedURL := testImageDataURL(t, 40, 40)
	extraURL := testImageDataURL(t, 48, 48)
	event := MessageEvent{
		Kind:      EventKindGroup,
		MessageID: "900",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "解释一下"}},
			{Type: "image", Data: map[string]string{"url": ownURL}},
		},
		Quoted: &QuotedMessage{MessageID: "700", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": quotedURL}}}},
	}
	message := llmMessageFromEventWithImages(event, "解释一下", []string{extraURL})
	var shape []string
	for _, part := range message.Parts {
		if part.Type == llm.ContentPartText {
			shape = append(shape, part.Text)
		} else {
			shape = append(shape, "图")
		}
	}
	want := []string{"解释一下", "<image message_id=900/>", "图", "<image message_id=700/>", "图", "图"}
	if !reflect.DeepEqual(shape, want) {
		t.Fatalf("附图标签不对: %q", shape)
	}
	if got := currentImagePlaceholders(event); !reflect.DeepEqual(got, []string{"<image message_id=900/>"}) {
		t.Fatalf("正文占位不对: %q", got)
	}
}

// /new 清掉这个会话的上一轮；记忆删掉后，带着那条记忆的上一轮不再重发。
func TestTranscriptTurnStoreDropsSessionAndForgottenMemory(t *testing.T) {
	var store transcriptTurnStore
	store.putUndoable(nil, "qq\x00group:100200", 0, oneRound("晴天爱喝奶茶", "好"))
	store.putUndoable(nil, "qq\x00group:100201", 0, oneRound("别的群", "好"))
	store.forget("qq\x00group:100201", "晴天爱喝奶茶")
	if _, _, ok := store.get("qq\x00group:100201"); !ok {
		t.Fatal("不含那条记忆的上一轮要留着")
	}
	store.forget("qq\x00group:100200", "晴天爱喝奶茶")
	if _, _, ok := store.get("qq\x00group:100200"); ok {
		t.Fatal("带着被删记忆的上一轮要丢掉")
	}
	store.dropSession("group:100201")
	if _, _, ok := store.get("qq\x00group:100201"); ok {
		t.Fatal("/new 后要清掉上一轮")
	}
}

// 跑这一轮期间删了记忆：这一轮组装时可能还带着它，不能写回成上一轮。
func TestTranscriptTurnStoreSkipsWriteAfterForgetDuringRun(t *testing.T) {
	var store transcriptTurnStore
	key := "qq\x00group:100200"
	_, generation, _ := store.get(key)
	store.forget(key, "晴天爱喝奶茶")
	store.putUndoable(nil, key, generation, oneRound("晴天爱喝奶茶", "好"))
	if _, _, ok := store.get(key); ok {
		t.Fatal("期间删了记忆的那一轮不能写回")
	}
}

// 这一版没发出去就撤回它的回复，读过的聊天记录留着；之后别的轮写的不受影响。
func TestRollbackTranscriptTurnDropsOnlyUnsentReply(t *testing.T) {
	r := &Runtime{}
	key := "qq\x00group:100200"
	ctx, undo := withTranscriptUndo(context.Background())
	turn := oneRound("第二轮", "草稿")
	turn.pending = append(turn.pending, transcriptLine{own: "更早一轮还没进历史的回复", reply: true, carried: true})
	r.transcriptTurns.putUndoable(transcriptUndoFromContext(ctx), key, 0, turn)
	r.rollbackTranscriptTurn(undo)
	got, _, _ := r.transcriptTurns.get(key)
	if transcriptReplies(got) != "更早一轮还没进历史的回复" || !reflect.DeepEqual(got.lines, []string{"第二轮"}) {
		t.Fatalf("只撤没发出去的那句，读过的记录要留着: %+v", got)
	}

	_, undo = withTranscriptUndo(context.Background())
	r.transcriptTurns.putUndoable(undo, key, 0, oneRound("第三轮", "草稿"))
	r.transcriptTurns.putUndoable(nil, key, 0, oneRound("第四轮", "后来的"))
	r.rollbackTranscriptTurn(undo)
	if got, _, _ := r.transcriptTurns.get(key); transcriptReplies(got) != "后来的" {
		t.Fatalf("后来写的上一轮不能被撤掉: %+v", got)
	}
}

// 同一轮换成识图描述马上重跑时回到这一轮之前；期间别的轮写过就不动。
func TestRewindTranscriptTurnRestoresPreviousTurn(t *testing.T) {
	r := &Runtime{}
	key := "qq\x00group:100200"
	_, undo := withTranscriptUndo(context.Background())
	r.transcriptTurns.putUndoable(undo, key, 0, oneRound("第一轮", "没收到图片"))
	r.rewindTranscriptTurn(undo)
	if _, _, ok := r.transcriptTurns.get(key); ok {
		t.Fatal("之前没有记录时应清空")
	}
	r.transcriptTurns.putUndoable(nil, key, 0, oneRound("第一轮", "好"))
	r.transcriptTurns.putUndoable(undo, key, 0, oneRound("第二轮", "没收到图片"))
	r.rewindTranscriptTurn(undo)
	if got, _, _ := r.transcriptTurns.get(key); transcriptReplies(got) != "好" || !reflect.DeepEqual(got.lines, []string{"第一轮"}) {
		t.Fatalf("应还原成上一轮: %+v", got)
	}
	r.transcriptTurns.putUndoable(undo, key, 0, oneRound("第二轮", "没收到图片"))
	r.transcriptTurns.putUndoable(nil, key, 0, oneRound("第三轮", "后来的"))
	r.rewindTranscriptTurn(undo)
	if got, _, _ := r.transcriptTurns.get(key); transcriptReplies(got) != "后来的" {
		t.Fatalf("后来写的不能被还原掉: %+v", got)
	}
}

// 「最近消息条数」可以配：机器人设 10，群单独设 20 时以群为准；超出 5–200 的收回范围内。
func TestTranscriptRecentLimitFollowsConfig(t *testing.T) {
	bot := BotConfig{RecentMessageLimit: 10}.WithDefaults()
	if limit, budget := transcriptRecentLimit(bot), transcriptBudget(bot); limit != 9 || budget != 1000 {
		t.Fatalf("机器人设 10 条：最多取 9 条，总量 1000 token，实际 %d、%d", limit, budget)
	}
	group := GroupConfig{RecentMessageLimit: 20}.WithDefaults("100200", bot)
	if got := group.RecentMessageLimit; got != 20 {
		t.Fatalf("群单独设的条数被改成 %d", got)
	}
	for _, c := range []struct{ in, want int }{{0, 80}, {-1, 80}, {1, 5}, {500, 200}} {
		if got := clampRecentMessageLimit(c.in); got != c.want {
			t.Errorf("clampRecentMessageLimit(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// 常驻资料集中放在时间线前，只使用当前版本。
func TestBuildTranscriptContextGroupsStableBlocksBeforeRounds(t *testing.T) {
	turnMessages := func(index int, catalog string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "【圈内实体与术语索引】小橘=猫", ContextGroup: transcriptStableGroup + "entity_index"},
			{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: 第" + itoa(index) + "句", SourceKey: "k"},
			{Role: llm.RoleUser, Content: "【记忆联想】第" + itoa(index) + "轮"},
			{Role: llm.RoleSystem, Content: catalog, TrailingSystem: true, ContextGroup: transcriptStableGroup + "tail"},
			{Role: llm.RoleSystem, Content: "【同名提醒】第" + itoa(index) + "轮", TrailingSystem: true},
			{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 问" + itoa(index), Priority: llm.MessagePriorityCurrent},
		}
	}
	limit := transcriptRecentLimit(BotConfig{})
	first := buildTranscriptContext(turnMessages(1, "<sticker_catalog>A</sticker_catalog>"), transcriptOwnLine, nil, limit, transcriptBudget(BotConfig{}))
	if len(first.messages) != 6 || first.messages[1].Role != llm.RoleSystem || first.messages[1].Content != "<sticker_catalog>A</sticker_catalog>" ||
		first.messages[2].Role != llm.RoleUser || first.messages[2].Content != "# 常驻资料\n【圈内实体与术语索引】小橘=猫" {
		t.Fatalf("常驻块应紧跟 system: %#v", first.messages)
	}
	if body := transcriptText(transcriptBuild{messages: first.messages[3:]}); strings.Contains(body, "sticker_catalog") || strings.Contains(body, "小橘") ||
		!strings.Contains(body, "【记忆联想】第1轮") || !strings.Contains(body, "【同名提醒】第1轮") {
		t.Fatalf("本轮只留跟着这一轮变的: %q", body)
	}
	first.turn.setReply("在", "", 0)

	second := buildTranscriptContext(turnMessages(2, "<sticker_catalog>B</sticker_catalog>"), transcriptOwnLine, &first.turn, limit, transcriptBudget(BotConfig{}))
	if len(second.messages) != 6 || second.messages[1].Content != "<sticker_catalog>B</sticker_catalog>" || !reflect.DeepEqual(second.messages[2], first.messages[2]) {
		t.Fatal("常驻块应只含当前版本")
	}
	body := transcriptText(transcriptBuild{messages: second.messages[3:]})
	if strings.Contains(body, "第1轮") {
		t.Fatal("过期的记忆或提示进入本轮")
	}
	if strings.Contains(body, "<sticker_catalog>B</sticker_catalog>") || strings.Contains(body, "小橘") || !strings.Contains(body, "【同名提醒】第2轮") {
		t.Fatalf("常驻资料不重复出现在聊天正文: %q", body)
	}
	second.turn.setReply("嗯", "", 0)
	third := buildTranscriptContext(turnMessages(3, "<sticker_catalog>B</sticker_catalog>"), transcriptOwnLine, &second.turn, limit, transcriptBudget(BotConfig{}))
	if !reflect.DeepEqual(third.messages[:3], second.messages[:3]) {
		t.Fatal("新版目录应只出现一次")
	}

	restarted := buildTranscriptContext(turnMessages(4, "<sticker_catalog>B</sticker_catalog>"), transcriptOwnLine, &third.turn, limit, 1)
	if restarted.messages[1].Content != "<sticker_catalog>B</sticker_catalog>" || strings.Contains(strings.Join(restarted.turn.lines, "\n"), "第1句") {
		t.Fatalf("重新开始也应使用新版: %#v", restarted.messages)
	}
}

// 生产 12-10：重新开始那轮只带了窗口后一半，下一轮把前一半从没发过的旧记录当成新的，
// 接在上一轮回复后面，时间倒着走。只发窗口里第一条发过的记录往后的新记录。
func TestBuildTranscriptContextDoesNotAppendOlderUnsentLines(t *testing.T) {
	previous := &transcriptTurn{
		lines:   []string{"上一轮"},
		pending: []transcriptLine{{own: "回复", reply: true}},
		seen:    map[string]bool{"[12-10 02:29:00 #m3] 晴天（50001）: 三": true, "[12-10 02:30:00 #m4] 晴天（50001）: 四": true},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-10 02:25:00 #m1] 雨天（50002）: 一", SourceKey: "k1"},
		{Role: llm.RoleUser, Content: "[12-10 02:26:00 #m2] 雨天（50002）: 二", SourceKey: "k2"},
		{Role: llm.RoleUser, Content: "[12-10 02:29:00 #m3] 晴天（50001）: 三", SourceKey: "k3"},
		{Role: llm.RoleUser, Content: "[12-10 02:30:00 #m4] 晴天（50001）: 四", SourceKey: "k4"},
		{Role: llm.RoleUser, Content: "[12-10 02:31:00 #m5] 雨天（50002）: 五", SourceKey: "k5"},
		{Role: llm.RoleUser, Content: "[2026-12-10 02:32:00（UTC+08:00） 星期四 #m6] 雨天（50002）: 当前"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	got := build.messages[len(build.messages)-1].Content
	if !strings.HasPrefix(got, "# 最近消息\n上一轮\n\n[] Diana（10000）: 回复\n\n[12-10 02:31:00 #m5] 雨天（50002）: 五\n\n# 最后消息\n") {
		t.Fatalf("比已发记录更早、没发过的不应接在后面: %q", got)
	}
	if build.turn.seen["[12-10 02:25:00 #m1] 雨天（50002）: 一"] {
		t.Fatalf("没发的旧记录不应记成已发: %#v", build.turn.seen)
	}
	if !build.turn.ids["m5"] || build.turn.ids["m6"] {
		t.Fatalf("只记定稿的消息 ID，当前消息下一轮才进记录: %#v", build.turn.ids)
	}
}

// 生产 2026-12-23：上一轮的触发消息和回复按当时发出的文字存，40% 的上下文里夹着「先回应
// 配文」这类说明，像是群友说的；机器人自己的话没有时间和消息号，看不出在回谁，还排在
// 它回之前就到了的消息前面。现在都从群历史里取，各出现一次，按时间排。
func TestTranscriptTakesLastTurnFromHistory(t *testing.T) {
	r := NewRuntime(DefaultBotConfig(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	cfg := BotConfig{Name: "Diana", BotAccount: "10000"}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "50001", MessageID: "12", Time: 120}
	history := func(id, text string, at int64) llm.Message {
		return llm.Message{Role: llm.RoleUser, SourceKey: id, HistoryTime: at, Content: "[12-23 10:0" + itoa(int(at/60)) + ":00 #" + id + "] " + text}
	}
	early, later := history("11", "晴天（50001）: 早", 60), history("13", "雨天（50002）: 我先说一句", 130)
	first := r.transcriptContext("k", event, cfg, []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"}, early, later,
		{Role: llm.RoleUser, SourceKey: "12", HistoryTime: 120, Priority: llm.MessagePriorityCurrent,
			Content: "[2026-12-23 10:02:00（UTC+08:00） 星期三 #12] 晴天（50001）: 这是什么花\n\n先回应配文里的问题或看法。"},
	})
	if !strings.Contains(first.messages[1].Content, "我先说一句") {
		t.Fatalf("本轮要看得到比触发消息晚的话: %s", first.messages[1].Content)
	}
	if got := strings.Join(first.turn.lines, "\n"); got != early.Content {
		t.Fatalf("触发消息起往后的先不定稿: %s", got)
	}
	first.turn.setReply("是月季，花期很长😂", "晴天（50001）#12", 140)
	r.transcriptTurns.putUndoable(nil, "k", first.generation, first.turn)

	event.MessageID, event.UserID, event.Time = "15", "50002", 200
	own := llm.Message{Role: llm.RoleAssistant, SourceKey: "14", HistoryTime: 140, HistoryPrefix: "[12-23 10:02:20 #14] ", HistoryReplyTo: "晴天（50001）#12", Content: "是月季\n花期很长"}
	second := r.transcriptContext("k", event, cfg, []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"}, early, history("12", "晴天（50001）: 这是什么花", 120), later, own,
		{Role: llm.RoleUser, SourceKey: "15", HistoryTime: 200, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-23 10:03:20（UTC+08:00） 星期三 #15] 雨天（50002）: 香吗"},
	})
	want := "# 最近消息\n" + strings.Join([]string{
		early.Content, "[12-23 10:02:00 #12] 晴天（50001）: 这是什么花", later.Content,
		"[12-23 10:02:20 #14] Diana（10000）[you] 回复 晴天（50001）#12: 是月季\n花期很长",
	}, "\n\n") + "\n\n# 最后消息\n[2026-12-23 10:03:20（UTC+08:00） 星期三 #15] 雨天（50002）: 香吗"
	if got := second.messages[1].Content; got != want {
		t.Fatalf("上一轮的话应按历史写法、按时间排:\n%s\n---want---\n%s", got, want)
	}
	if !second.turn.ids["12"] || !second.turn.ids["14"] {
		t.Fatalf("进了记录的触发消息和回复，以后引用时认得出: %#v", second.turn.ids)
	}
}

// 回复还没进历史时先用缓存的正文，历史里补上后不再重复；以后再说同一句照常出现。
func TestTranscriptFallsBackToCachedReplyOnce(t *testing.T) {
	own := func(id, text string, at int64) llm.Message {
		return llm.Message{Role: llm.RoleAssistant, SourceKey: id, HistoryTime: at, Content: text}
	}
	ask := llm.Message{Role: llm.RoleUser, SourceKey: "1", HistoryTime: 10, Content: "[12-23 10:00:00 #1] 晴天（50001）: 在吗"}
	last := llm.Message{Role: llm.RoleUser, HistoryTime: 100, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-23 10:05:00 #9] 晴天（50001）: 然后呢"}
	previous := transcriptTurn{pending: []transcriptLine{{text: ask.Content, key: "user:1", at: 10}}}
	previous.setReply("在的~", "晴天（50001）#1", 12)
	build := func(turn *transcriptTurn, messages ...llm.Message) transcriptBuild {
		return buildTranscriptContext(append(messages, last), transcriptOwnLine, turn, 39, 8000)
	}
	first := build(&previous, ask)
	if got := transcriptText(first); strings.Count(got, "在的") != 1 || strings.Index(got, "在的") < strings.Index(got, "在吗") {
		t.Fatalf("历史里还没有回复时用缓存的正文: %s", got)
	}
	second := build(&first.turn, ask, own("2", "在的", 12))
	if got := transcriptText(second); strings.Count(got, "在的") != 1 || strings.Contains(got, "补录") {
		t.Fatalf("历史里补上后不应重复: %s", got)
	}
	last.HistoryTime = 200
	third := build(&second.turn, ask, own("2", "在的", 12), own("3", "在的", 150))
	if got := transcriptText(third); strings.Count(got, "在的") != 2 {
		t.Fatalf("后来又说的同一句是新的一条: %s", got)
	}
}

// 平台时间只到秒：回得快时回复和触发消息同一秒，补上的回复仍要排在触发消息后面。
func TestTranscriptCachedReplyFollowsTriggerInSameSecond(t *testing.T) {
	ask := llm.Message{Role: llm.RoleUser, SourceKey: "1", HistoryTime: 10, Content: "[12-23 10:00:00 #1] 晴天（50001）: 在吗"}
	last := llm.Message{Role: llm.RoleUser, HistoryTime: 100, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-23 10:01:30 #9] 晴天（50001）: 然后呢"}
	previous := transcriptTurn{pending: []transcriptLine{{text: ask.Content, key: "user:1", at: 10}}}
	previous.setReply("在的", "晴天（50001）#1", 10)
	got := transcriptText(buildTranscriptContext([]llm.Message{ask, last}, transcriptOwnLine, &previous, 39, 8000))
	if asked, replied := strings.Index(got, "在吗"), strings.Index(got, "在的"); asked < 0 || replied < asked {
		t.Fatalf("回复应排在触发消息后面: %s", got)
	}
}

// 重跑的一轮触发消息没变，它只在「# 最后消息」里，不能又作为聊天记录出现。
func TestTranscriptRetryDoesNotRepeatTrigger(t *testing.T) {
	messages := []llm.Message{
		{Role: llm.RoleUser, SourceKey: "1", HistoryTime: 10, Content: "[12-23 10:00:00 #1] 晴天（50001）: 早"},
		{Role: llm.RoleUser, SourceKey: "2", HistoryTime: 20, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-23 10:00:20 #2] 晴天（50001）: 讲个笑话"},
	}
	first := buildTranscriptContext(messages, transcriptOwnLine, nil, 39, 8000)
	first.turn.setReply("没发出去的草稿", "", 25)
	turn := first.turn.withoutReply()
	again := buildTranscriptContext(messages, transcriptOwnLine, &turn, 39, 8000)
	if got := transcriptText(again); got != transcriptText(first) {
		t.Fatalf("重跑的上下文应和上一版一样:\n%s\n---want---\n%s", got, transcriptText(first))
	}
}

// 当前消息的引用始终附作者和原文；聊天记录里的引用，原消息已在上下文里时只留 <quote id/>。
func TestBuildTranscriptContextCollapsesQuoteOfPresentMessage(t *testing.T) {
	quoted := func(id, text string) string {
		return "<quote id='" + id + "'/>" + text + "\n<quoted_message>\n小雪（50003）: 很长的一段原文\n</quoted_message>"
	}
	previous := &transcriptTurn{
		lines:   []string{"上一轮"},
		pending: []transcriptLine{{own: "回复", reply: true}},
		seen:    map[string]bool{"[12-10 02:31:35 #m1] 小雪（50003）: 很长的一段原文": true},
		ids:     map[string]bool{"m1": true},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-10 02:31:35 #m1] 小雪（50003）: 很长的一段原文", SourceKey: "k1"},
		{Role: llm.RoleUser, Content: "[12-10 02:35:00 #m2] 雨天（50002）: " + quoted("m9", "窗口外的"), SourceKey: "k2"},
		{Role: llm.RoleUser, Content: "[2026-12-10 02:37:06（UTC+08:00） 星期四 #m3] 雨夹雪（50004）: " + quoted("m1", "我也是")},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	got := build.messages[len(build.messages)-1].Content
	if !strings.Contains(got, "雨天（50002）: <quote id='m9'/>窗口外的\n<quoted_message>") {
		t.Fatalf("引用的消息不在上下文里要附原文: %q", got)
	}
	if !strings.Contains(got, "雨夹雪（50004）: "+quoted("m1", "我也是")) {
		t.Fatalf("当前消息的引用要带作者和原文: %q", got)
	}
	next := buildTranscriptContext([]llm.Message{{Role: llm.RoleUser, Content: "再问一句"}}, transcriptOwnLine, &build.turn, 39, transcriptBudget(BotConfig{}))
	if stored := strings.Join(next.turn.lines, "\n"); !strings.HasSuffix(stored, "雨夹雪（50004）: <quote id='m1'/>我也是") {
		t.Fatalf("存进历史后不再附原文: %q", stored)
	}
	if !build.turn.seen["[12-10 02:35:00 #m2] 雨天（50002）: "+quoted("m9", "窗口外的")] {
		t.Fatalf("已发记录按原文记，下一轮才认得出: %#v", build.turn.seen)
	}
}

// 相邻几轮召回的更早原话常常只差一两条：已经在上下文里的（前面各轮召回过的、聊天记录
// 里有的）不再写，一条不剩就整块不发。一条消息的换行跟着它走。
func TestBuildTranscriptContextDedupesEarlierRecallByMessage(t *testing.T) {
	recall := func(entries ...string) llm.Message {
		return llm.Message{Role: llm.RoleUser, Content: earlierRecallPromptPrefix + strings.Join(entries, "\n") + "\n" + earlierRecallPromptSuffix, Priority: llm.MessagePriorityMemory}
	}
	a := "[12-10 09:32:11 #e1] 甲（50001）: 这是投影幕布"
	b := "[12-10 09:33:19 #e2] 甲（50001）: 我家住在15楼\n第二行"
	c := "[12-10 09:33:30 #e3] 甲（50001）: 吊不进去"
	rounds := [][]llm.Message{
		{recall(a, b)},
		{recall(a, b), recall(b, c)},
		{recall(b, c)},
		nil,
	}
	var state *transcriptTurn
	var got []string
	for index, extra := range rounds {
		messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设"}}
		messages = append(messages, extra...)
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[12-10 16:5" + string(rune('0'+index)) + ":00 #c" + string(rune('0'+index)) + "] 甲（50001）: 扛上来了", Priority: llm.MessagePriorityCurrent})
		build := buildTranscriptContext(messages, transcriptOwnLine, state, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
		for _, message := range build.messages {
			if strings.Contains(message.Content, earlierRecallPromptPrefix) && !strings.HasPrefix(message.Content, "# "+replyBackgroundTitle+"\n") {
				t.Fatal("旧召回不应随历史带入下一轮")
			}
		}
		if build.turn.ids["e1"] || build.turn.ids["e2"] {
			t.Fatal("召回消息不能标记为会话常驻")
		}
		got = append(got, transcriptText(build))
		build.turn.setReply("好", "", 0)
		state = &build.turn
	}
	if !strings.Contains(got[0], a) || !strings.Contains(got[0], b) {
		t.Fatalf("first round should carry the whole recall:\n%s", got[0])
	}
	if !strings.Contains(got[1], a) || strings.Count(got[1], b) != 1 || !strings.Contains(got[1], c) {
		t.Fatalf("同轮重复片段应合并：%s", got[1])
	}
	if strings.Contains(got[2], a) || !strings.Contains(got[2], b) || !strings.Contains(got[2], c) || strings.Contains(got[3], "earlier_messages") {
		t.Fatalf("只保留当前重新命中的片段：%v", got)
	}
}

// 同轮补充比触发消息晚：按时间接在「# 最后消息」里触发消息后面，不进「# 最近消息」；
// 触发消息已经带上的补充图只附一遍，顺序和正文一致。生产 12-11：连发三张表情包，
// 后两张排到了第一张前面，模型读成先笑后坐牢。
func TestBuildTranscriptContextPutsTurnSupplementsAfterLastMessage(t *testing.T) {
	image := func(id, url string) []llm.ContentPart {
		return []llm.ContentPart{
			{Type: llm.ContentPartText, Text: "<sticker message_id=" + id + "/>"},
			{Type: llm.ContentPartImageURL, ImageURL: url},
		}
	}
	supplement := func(id, text, url string) llm.Message {
		return llm.Message{
			Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityCurrent, ContextGroup: transcriptTurnGroup,
			Parts: append([]llm.ContentPart{{Type: llm.ContentPartText, Text: text}}, image(id, url)...),
		}
	}
	currentText := "[2026-12-11 19:51:11 #m_1] [坐牢]\n<sticker message_id=m_1/>"
	currentParts := []llm.ContentPart{{Type: llm.ContentPartText, Text: currentText}}
	for _, item := range [][2]string{{"m_1", "u1"}, {"m_2", "u2"}, {"m_3", "u3"}} {
		currentParts = append(currentParts, image(item[0], item[1])...)
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-11 16:22:21 #m_0] 晴天（50001）: 早", SourceKey: "k0"},
		supplement("m_2", "<same_turn_supplement>\n19:51:18 晴天: [笑]\n<sticker message_id=m_2/>\n</same_turn_supplement>", "u2"),
		supplement("m_3", "<same_turn_supplement>\n19:51:22 晴天: <sticker message_id=m_3/>\n</same_turn_supplement>", "u3"),
		{Role: llm.RoleUser, Content: currentText, Parts: currentParts, Priority: llm.MessagePriorityCurrent},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
	human := build.messages[len(build.messages)-1]
	want := "# 最近消息\n[12-11 16:22:21 #m_0] 晴天（50001）: 早\n\n# 最后消息\n" + currentText + "\n\n" +
		messages[2].Content + "\n\n" + messages[3].Content
	if human.Content != want {
		t.Fatalf("同轮补充应按时间接在最后消息后面:\n%s\n---want---\n%s", human.Content, want)
	}
	var order []string
	for _, part := range human.Parts[1:] {
		if part.Type == llm.ContentPartImageURL {
			order = append(order, part.ImageURL)
		} else {
			order = append(order, part.Text)
		}
	}
	wantOrder := []string{"<sticker message_id=m_1/>", "u1", "<sticker message_id=m_2/>", "u2", "<sticker message_id=m_3/>", "u3"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("图应去重并按时间排: %v", order)
	}
}

// 主聊天按 token 预算取历史。一条旧回复滑出旁路的 40 条快照后，仍可能留在主聊天中。
func TestTranscriptKeepsReplyPrefixOutsideSideHistory(t *testing.T) {
	cfg := BotConfig{Name: "Diana", BotAccount: "10000"}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "30001", MessageID: "9", Time: 500, replyHistoryLoaded: true}
	anchor := MessageEvent{Kind: EventKindGroup, GroupID: event.GroupID, SelfID: event.SelfID, UserID: event.UserID, MessageID: "1", Time: 100, RawMessage: "讲讲剧情"}
	guess := MessageEvent{Kind: EventKindGroup, GroupID: event.GroupID, SelfID: event.SelfID, UserID: event.SelfID, MessageID: "2", Time: 102, Outbound: true, RawMessage: "我猜是甲"}
	second := guess
	second.MessageID, second.Time, second.RawMessage = "3", 103, "甲的结局"
	history := []MessageEvent{anchor, guess, second}
	key := replySessionKey(event)
	build := func(current string) transcriptBuild {
		stable, _ := r.stableGroupHistory(context.Background(), event, cfg, history, true, nil)
		messages := sanitizeChatGatewayHistoryMessages(stable, nil, false)
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: current, Priority: llm.MessagePriorityCurrent})
		return r.transcriptContext(key, event, cfg, messages)
	}
	event.replyHistory = history
	first := build("猜错了")
	if got := strings.Join(first.turn.lines, "\n"); !strings.Contains(got, historyLinePrefix(guess)+"Diana（10000）[you]: 我猜是甲\n甲的结局") {
		t.Fatalf("合并气泡要沿用首条的时间和消息号: %s", got)
	}
	first.turn.setReply("认错了", "", 0)
	r.transcriptTurns.putUndoable(nil, key, first.generation, first.turn)
	event.replyHistory = nil
	next := build("那我的剧透呢")
	if got := next.messages[0].Content; strings.Count(got, "我猜是甲") != 1 || !strings.HasSuffix(got, "# 最后消息\n那我的剧透呢") {
		t.Fatalf("旧猜测不应作为新消息重发: %s", got)
	}
}

// 分条发出、或在逗号处拆成两条气泡的回复，历史里和缓存的写法不同，仍是同一句，只出现
// 一次；用户原话哪怕一模一样也保留。12-14 生产里同一句因此出现了两遍。
func TestTranscriptSkipsSplitReply(t *testing.T) {
	for _, c := range []struct{ reply, recorded string }{
		{"第一句" + notificationSplitMarker + "第二句", "第一句\n第二句"},
		{"一个也就垫个底，十次得分成二十顿吃", "一个也就垫个底\n十次得分成二十顿吃"},
		{"花期很长的，放心养吧🌹", "花期很长的"},
	} {
		previous := oneRound("讲讲", c.reply)
		build := buildTranscriptContext([]llm.Message{
			{Role: llm.RoleAssistant, Content: c.recorded, SourceKey: "reply"},
			{Role: llm.RoleUser, Content: c.recorded, SourceKey: "echo"},
			{Role: llm.RoleUser, Content: "然后呢"},
		}, transcriptOwnLine, &previous, 39, transcriptBudget(BotConfig{}))
		if got := build.turn.lines; !reflect.DeepEqual(got, []string{"讲讲", "[reply] Diana（10000）: " + c.recorded, c.recorded}) {
			t.Errorf("%q 应只按历史写法出现一次，并保留用户原话: %q", c.reply, got)
		}
	}
}

func TestTranscriptQuotedSplitReplyUsesHistorySyntax(t *testing.T) {
	prev := oneRound("问", `<quote id='m1'/>第一句<diana-message/>第二句`)
	const echo = "<quote id='m1'/>第一句\n第二句"
	b := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleAssistant, Content: echo, SourceKey: "out"},
		{Role: llm.RoleUser, Content: echo, SourceKey: "in"},
		{Role: llm.RoleUser, Content: "继续"},
	}, transcriptOwnLine, &prev, 39, transcriptBudget(BotConfig{}))
	if got := b.messages[0].Content; strings.Count(got, echo) != 2 || strings.Count(got, "Diana（10000）:") != 1 || strings.Contains(got, "<diana-") {
		t.Fatal(got)
	}
}

func TestTranscriptAddsLateImageDescriptionOnceWithoutRepeatingLastMessage(t *testing.T) {
	const original = "[2026-12-13 00:54:56 #42] 甲: 看这个\n<image message_id=42/>"
	previous := oneRound(original, "好")
	previous.lastIDs = map[string]bool{"42": true}
	const description = "<image message_id=42>视频标题\n第二行</image>"
	messages := []llm.Message{
		{Role: llm.RoleUser, SourceKey: "old", Content: "[12-13 00:54:56 #42] 甲: 看这个\n<image message_id=11>引用的图</image>\n" + description},
		{Role: llm.RoleUser, Content: "讲讲剧情"},
	}
	first := buildTranscriptContext(messages, transcriptOwnLine, &previous, 39, transcriptBudget(BotConfig{}))
	if got := transcriptText(first); !strings.Contains(got, "# 记忆与背景\n<recalled_context>\n早前消息的图片描述补充：\n"+description) || strings.Count(got, "看这个") != 1 || strings.Contains(got, "引用的图") {
		t.Fatalf("只补原图的描述: %s", got)
	}
	first.turn.setReply("稍等", "", 0)
	next := buildTranscriptContext(messages, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
	if got := transcriptText(next); strings.Count(got, "视频标题") != 1 || strings.Count(got, "看这个") != 1 {
		t.Fatalf("原话和描述都已发过: %s", got)
	}
}

func TestTranscriptSourceIdentityAndLateHistory(t *testing.T) {
	history := func(id, body string, at int64) llm.Message {
		return llm.Message{Role: llm.RoleUser, SourceKey: "group|uid|" + id, HistoryTime: at, Content: body}
	}
	last := llm.Message{Role: llm.RoleUser, Content: "当前", Priority: llm.MessagePriorityCurrent}
	first := buildTranscriptContext([]llm.Message{
		history("1", "[12-13 01:07:00 #1] 甲（123）: 原话", 100),
		history("2", "[12-13 01:09:00 #2] 乙（456）: 更正", 200),
		last,
	}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	first.turn.setReply("知道了", "", 0)
	next := buildTranscriptContext([]llm.Message{
		history("1", "[历史] 换名（123）: 原话", 100),
		history("2", "[12-13 01:09:00 #2] 乙（456）: 更正", 200),
		history("3", "[12-13 01:10:00 #3] 乙（456）: 新问题", 300),
		history("4", "[12-13 01:08:00 #4] 甲（123）: 补录", 150),
		last,
	}, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
	got := transcriptText(next)
	recent, _, _ := strings.Cut(got, "# 记忆与背景")
	if strings.Count(got, "原话") != 1 || strings.Contains(recent, "补录") || !strings.Contains(recent, "新问题") || !strings.Contains(got, "早前消息补录") {
		t.Fatalf("显示格式变化不应触发重发，补录只能作为背景: %s", got)
	}
}

// 生产 12-21：同轮补充的一句「怎么办」已经答过，之后每轮又当成「早前消息补录」
// 塞在当前消息旁边，三个半小时后别人聊别的，它还在。
func TestTranscriptDoesNotBackfillAnsweredSupplement(t *testing.T) {
	history := func(id, body string, at int64) llm.Message {
		return llm.Message{Role: llm.RoleUser, SourceKey: "group|" + id, HistoryTime: at, Content: "[12-21 14:43:00 #" + id + "] " + body}
	}
	first := buildTranscriptContext([]llm.Message{
		history("1", "甲（50001）: 早", 100),
		{Role: llm.RoleUser, SourceKey: "group|2", HistoryTime: 200, Priority: llm.MessagePriorityCurrent, ContextGroup: transcriptTurnGroup,
			Content: "<same_turn_supplement>\n<message_id value=\"2\"/>甲（50001）: 怎么办\n</same_turn_supplement>"},
		{Role: llm.RoleUser, HistoryTime: 210, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-21 14:43:21 #3] 甲（50001）: 吃什么药"},
	}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	first.turn.setReply("去医院看看", "", 0)
	next := buildTranscriptContext([]llm.Message{
		history("1", "甲（50001）: 早", 100),
		history("2", "甲（50001）: 怎么办", 200),
		history("3", "甲（50001）: 吃什么药", 210),
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: "乙（50002）: 是果汁茶"},
	}, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
	if got := transcriptText(next); strings.Count(got, "怎么办") != 1 || strings.Contains(got, "早前消息补录") {
		t.Fatalf("答过的同轮补充不能再补录: %s", got)
	}
}

// 真正迟到的消息补录一次，下一轮不再重复；以后被引用时仍展开原文。
func TestTranscriptBackfillsLateMessageOnce(t *testing.T) {
	previous := oneRound("[12-21 14:00:00 #1] 甲: 早", "早")
	previous.latest = 200
	late := llm.Message{Role: llm.RoleUser, SourceKey: "group|9", HistoryTime: 150, Content: "[12-21 13:59:00 #9] 乙: 迟到的话"}
	seen := llm.Message{Role: llm.RoleUser, SourceKey: "group|1", HistoryTime: 100, Content: "[12-21 14:00:00 #1] 甲: 早"}
	previous.sources = map[string]string{"user:group|1": seen.Content}
	last := llm.Message{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: "当前"}
	first := buildTranscriptContext([]llm.Message{seen, late, last}, transcriptOwnLine, &previous, 39, transcriptBudget(BotConfig{}))
	if got := transcriptText(first); strings.Count(got, "迟到的话") != 1 || !strings.Contains(got, "早前消息补录") {
		t.Fatalf("迟到的消息应补录一次: %s", got)
	}
	if first.turn.ids["9"] {
		t.Fatal("补录没有进时间线，引用时仍要展开原文")
	}
	first.turn.setReply("嗯", "", 0)
	next := buildTranscriptContext([]llm.Message{seen, late, last}, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
	if got := transcriptText(next); strings.Contains(got, "迟到的话") {
		t.Fatalf("补录过的不再重复: %s", got)
	}
}

// 召回内容单独一条，当前消息那条只剩提示和原话；图片跟着当前消息。
func TestTranscriptPutsRecalledContextInItsOwnMessage(t *testing.T) {
	build := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, SourceKey: "k", Content: "[历史] 甲: 早"},
		{Role: llm.RoleUser, Content: "旧消息"},
		{Role: llm.RoleUser, Content: "<status/>", Transient: true},
		{Role: llm.RoleSystem, TrailingSystem: true, Content: "提醒"},
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Parts: []llm.ContentPart{
			{Type: llm.ContentPartText, Text: "当前"}, {Type: llm.ContentPartImageURL, ImageURL: "u1"},
		}},
	}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	want := []string{"人设", "# 最近消息\n[历史] 甲: 早", "<status/>",
		"# 记忆与背景\n<recalled_context>\n旧消息\n</recalled_context>", "# 提示\n提醒\n\n# 最后消息\n当前"}
	var got []string
	for _, message := range build.messages {
		got = append(got, message.Content)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("分段不对: %#v", got)
	}
	last := build.messages[len(build.messages)-1]
	if len(build.messages[3].Parts) != 0 || len(last.Parts) != 2 || last.Parts[0].Text != last.Content || last.Parts[1].ImageURL != "u1" {
		t.Fatalf("图片应留在当前消息: %#v", last)
	}
	// 还没有聊天记录时不发空标题。
	build = buildTranscriptContext([]llm.Message{
		{Role: llm.RoleUser, Content: "旧消息"},
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: "当前"},
	}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	if len(build.messages) != 2 || build.messages[1].Content != "# 最后消息\n当前" {
		t.Fatalf("没有聊天记录时分段不对: %#v", build.messages)
	}
}

func transcriptText(build transcriptBuild) string {
	var texts []string
	for _, message := range build.messages {
		texts = append(texts, message.Content)
	}
	return strings.Join(texts, "\n\n")
}

func TestTranscriptImageUpdateForOrdinaryHistory(t *testing.T) {
	image := llm.Message{Role: llm.RoleUser, Content: "[12-13 01:07:00 #1] 甲（123）: 猜猜看\n<image message_id=1/>", SourceKey: "1", HistoryTime: 100}
	last := llm.Message{Role: llm.RoleUser, Content: "当前"}
	first := buildTranscriptContext([]llm.Message{image, last}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	first.turn.setReply("等一下", "", 0)
	image.Content = strings.ReplaceAll(image.Content, "id=1/>", "id=1>新图描述</image>")
	next := buildTranscriptContext([]llm.Message{image, last}, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
	got := transcriptText(next)
	if strings.Count(got, "猜猜看") != 1 || !strings.Contains(got, "早前消息的图片描述补充") || !strings.Contains(got, "新图描述") {
		t.Fatal(got)
	}
}

// 占位换成描述后跟着定稿，下一轮原样重发，不从这一行断开，也不再当成补充重复给一遍。
func TestTranscriptKeepsPlacedImageDescription(t *testing.T) {
	photo := llm.Message{Role: llm.RoleUser, SourceKey: "1", HistoryTime: 10, Content: "[12-23 10:00:00 #1] 甲（50001）: 看这个\n<image message_id=1>" + historyImageDescriptionPending + "</image>"}
	after := llm.Message{Role: llm.RoleUser, SourceKey: "2", HistoryTime: 11, Content: "[12-23 10:00:01 #2] 乙（50002）: 好看"}
	header := llm.Message{Role: llm.RoleUser, ContextGroup: transcriptImageGroup, Content: senderDependencyTag, Priority: llm.MessagePriorityCurrent}
	described := llm.Message{Role: llm.RoleUser, ContextGroup: transcriptImageGroup, SourceKey: "1", HistoryTime: 10, Content: "图1" + senderDependencyDescriptionMark + "一盆月季"}
	last := llm.Message{Role: llm.RoleUser, HistoryTime: 20, Priority: llm.MessagePriorityCurrent, Content: "[2026-12-23 10:00:10 #3] 乙（50002）: 这是什么花"}
	first := buildTranscriptContext([]llm.Message{photo, after, header, described, last}, transcriptOwnLine, nil, 39, 8000)
	recent, _, _ := strings.Cut(transcriptText(first), "\n\n# ")
	if !strings.Contains(recent, ">一盆月季</image>\n\n"+after.Content) {
		t.Fatalf("描述应写进原来那一行: %s", recent)
	}
	photo.Content = strings.Replace(photo.Content, historyImageDescriptionPending, "一盆粉色月季", 1)
	last.Content, last.HistoryTime = "[2026-12-23 10:01:00 #4] 甲（50001）: 香吗", 60
	next := buildTranscriptContext([]llm.Message{photo, after, last}, transcriptOwnLine, &first.turn, 39, 8000)
	if got := transcriptText(next); !strings.HasPrefix(got, recent) || strings.Contains(got, "图片描述补充") || strings.Contains(got, "内容更新") {
		t.Fatalf("下一轮应原样重发这几行:\n%s\n---want prefix---\n%s", got, recent)
	}
}

func TestTranscriptDropsReplacedEntityIndex(t *testing.T) {
	index := llm.Message{Role: llm.RoleUser, ContextGroup: transcriptStableGroup + "entity_index", Content: "过时的公共资料"}
	last := llm.Message{Role: llm.RoleUser, Content: "当前"}
	first := buildTranscriptContext([]llm.Message{index, last}, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	first.turn.setReply("好的", "", 0)
	for _, text := range []string{"更正后的资料", ""} {
		index.Content = text
		next := buildTranscriptContext([]llm.Message{index, last}, transcriptOwnLine, &first.turn, 39, transcriptBudget(BotConfig{}))
		for _, m := range next.messages {
			if strings.Contains(m.Content, "过时的公共资料") {
				t.Fatal(m.Content)
			}
		}
		if text != "" && !strings.Contains(next.messages[0].Content, text) {
			t.Fatal(next.messages)
		}
	}
}

func TestTranscriptCompactsRepeatedDescriptionsButKeepsTurns(t *testing.T) {
	const desc = "一只橘猫趴在窗台打瞌睡，旁边的花盆里开着花"
	line := func(id string) string {
		return "[12-12 11:00:00 #" + id + "] 甲: <sticker message_id=" + id + ">" + desc + "</sticker>"
	}
	data := llm.Message{Role: llm.RoleUser, Content: "常驻资料原文", ContextGroup: transcriptStableGroup}
	hint := llm.Message{Role: llm.RoleSystem, Content: "提示原文", TrailingSystem: true}
	messages := []llm.Message{data, data, hint, hint,
		{Role: llm.RoleUser, SourceKey: "a", Content: line("a")},
		{Role: llm.RoleUser, SourceKey: "b", Content: line("b")},
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: line("c")}}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, 40, transcriptBudget(BotConfig{}))
	got := build.messages[len(build.messages)-1].Content
	if !strings.Contains(got, line("a")) || !strings.Contains(got, "<sticker message_id=b>描述同 #a</sticker>") || !strings.Contains(got, line("c")) || strings.Count(got, "提示原文") != 1 || strings.Count(build.messages[0].Content, "常驻资料原文") != 1 {
		t.Fatal(build.messages)
	}
	fresh := buildTranscriptContext(messages, transcriptOwnLine, nil, 1, transcriptBudget(BotConfig{}))
	if !strings.Contains(fresh.messages[len(fresh.messages)-1].Content, line("b")) {
		t.Fatal("first visible description must survive window trimming")
	}
}

func TestTranscriptSpeakerAndCarryHintsExpireAfterTurn(t *testing.T) {
	first := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleSystem, TrailingSystem: true, Content: speakerIdentityLine("管理员")},
		{Role: llm.RoleSystem, TrailingSystem: true, Content: "<burst_carry>上句没回</burst_carry>"},
		{Role: llm.RoleUser, Content: "甲之前的话", Priority: llm.MessagePriorityCurrent},
	}, transcriptOwnLine, nil, 40, transcriptBudget(BotConfig{}))
	if text := first.messages[1].Content; !strings.Contains(text, "管理员") || !strings.Contains(text, "上句没回") {
		t.Fatal(text)
	}
	first.turn.setReply("收到了", "", 0)
	second := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "乙的新话", Priority: llm.MessagePriorityCurrent},
	}, transcriptOwnLine, &first.turn, 40, transcriptBudget(BotConfig{}))
	if len(second.messages) != 2 || !strings.Contains(second.messages[1].Content, "甲之前的话") {
		t.Fatal(second.messages)
	}
	for _, msg := range second.messages {
		if strings.Contains(msg.Content, "管理员") || strings.Contains(msg.Content, "上句没回") {
			t.Fatal(msg.Content)
		}
	}
}

func TestTranscriptGroupPauseDropsCachedRounds(t *testing.T) {
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	e := semanticTestEvent(200, "first", "上个话题")
	key := replySessionKey(e)
	prev := oneRound("旧消息", "旧回复")
	prev.latest = e.Time
	r.transcriptTurns.putUndoable(nil, key, 0, prev)
	e.Time += groupChatPauseSeconds
	e.MessageID = "next"
	b := r.transcriptContext(key, e, cfg, []llm.Message{{Role: llm.RoleUser, Content: "新消息", Priority: llm.MessagePriorityCurrent}})
	if len(b.turn.lines) != 0 || len(b.messages) != 1 || !strings.Contains(b.messages[0].Content, "新消息") {
		t.Fatal(b.messages)
	}
}

func TestParallelGroupTranscriptKeepsNewerTurn(t *testing.T) {
	var store transcriptTurnStore
	earlier, later := oneRound("先问", "慢回复"), oneRound("后问", "快回复")
	earlier.epoch, later.epoch = 1, 2
	store.putUndoable(nil, "group", 0, later)
	store.putUndoable(nil, "group", 0, earlier)
	if got, _, ok := store.get("group"); !ok || transcriptReplies(got) != "快回复" {
		t.Fatalf("late finish overwrote newer context: %+v", got)
	}
}

func TestTurnImageNumbersSkipHistoryDuplicatesAndSlices(t *testing.T) {
	label := func(id string) llm.ContentPart {
		return llm.ContentPart{Type: llm.ContentPartText, Text: "<image message_id=" + id + "/>"}
	}
	image := func(url string) llm.ContentPart {
		return llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: url}
	}
	parts := []llm.ContentPart{
		label("old"), image("history"),
		label("one"), image("overview"), image("slice1"), image("slice2"),
		label("copy"), image("overview"), label("two"), image("second"),
	}
	got := dedupeImageParts(parts, 2)
	want := append([]llm.ContentPart(nil), parts[:6]...)
	want = append(want, parts[8:]...)
	want[2].Text = "按发送顺序，第1张图：" + want[2].Text
	want[6].Text = "按发送顺序，第2张图：" + want[6].Text
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("image order: %+v", got)
	}
}

func TestTranscriptLateMediaPreviewAndQuote(t *testing.T) {
	long := strings.Repeat("画", 600) + "图末"
	const head = "[12-01 10:00:00 #11] 甲: 一组照片\n"
	const video = "[12-01 10:00:01 #22] 乙: 录像\n<media message_id=\"22\" summary=\"视频×1、视频关键帧×2、语音×1\"/>\n"
	img := llm.Message{Role: llm.RoleUser, SourceKey: "i", HistoryTime: 10, Content: head + "<image message_id=11/>"}
	clip := llm.Message{Role: llm.RoleUser, SourceKey: "v", HistoryTime: 11, Content: video + "视频关键帧1摘要=待描述"}
	run := func(prev *transcriptTurn, text string) transcriptBuild {
		last := llm.Message{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityCurrent}
		b := buildTranscriptContext([]llm.Message{img, clip, last}, transcriptOwnLine, prev, 39, transcriptBudget(BotConfig{}))
		b.turn.setReply("收到", "", 0)
		return b
	}
	first := run(nil, "前一轮")
	img.Content = head + strings.Repeat("<image message_id=11>"+long+"</image>\n", 3)
	clip.Content = video + "图片1摘要=" + long + "\n视频关键帧1摘要=" + long + "\n视频关键帧2摘要=最后一帧\n语音1转写=保留这段"
	next := run(&first.turn, "其他话题")
	got := transcriptText(next)
	if strings.Count(got, "画") > 2*transcriptMediaPreviewRunes || strings.Count(got, "…</image>") != 3 || !strings.Contains(got, video+"图片1摘要=画") || !strings.Contains(got, "语音1转写=保留这段") || strings.Contains(got, "最后一帧") {
		t.Fatal(got)
	}
	again := run(&next.turn, "接着聊")
	if strings.Count(transcriptText(again), "画") != strings.Count(got, "画") {
		t.Fatal("重复注入旧媒体")
	}
	quoted := run(&again.turn, replyMarkerFor("11")+"写了什么")
	if got := transcriptText(quoted); strings.Count(got, "图末") != 3 || strings.Contains(got, "最后一帧") {
		t.Fatal(got)
	}
	quotedClip := run(&again.turn, replyMarkerFor("22")+"最后是什么")
	if !strings.Contains(transcriptText(quotedClip), "最后一帧") {
		t.Fatal("引用视频时缺失帧描述")
	}
}

func TestTranscriptChoiceKeepsQuestionWithSpeaker(t *testing.T) {
	const question = "甲（10001）: 早上跑步还是傍晚散步还是周末爬山？"
	for _, answer := range []string{"2", "Ｂ", "B", "第二个", "２", "23", "普通回答"} {
		line := "乙（10002）: <quote id='m1'/>" + answer + "\n<quoted_message>\n" + question + "\n</quoted_message>"
		got := transcriptCollapseQuote(line, map[string]bool{"m1": true})
		if strings.Contains(got, question) != (answer != "23" && answer != "普通回答") || !strings.Contains(got, "乙（10002）: <quote id='m1'/>"+answer) {
			t.Errorf("answer=%s got=%s", answer, got)
		}
	}
}

// 旁听时同一个人接连说的几句按时间和别人的话排在一起，只有最晚一条留作最后消息；
// 下一轮不能再把它们当成迟到的记录补一遍。生产 12-21：点菜、小票被抽出来连着排，
// 模型读成同一件事，下一轮又在「早前消息补录」里看到一次。
func TestBuildTranscriptContextKeepsChatTurnInTimeOrder(t *testing.T) {
	history := func(id, text string, at int64) llm.Message {
		return llm.Message{Role: llm.RoleUser, Content: "[12-21 20:00:0" + itoa(int(at)) + " #" + id + "] " + text, SourceKey: "k-" + id, HistoryTime: at}
	}
	chat := func(id, text string, at int64) llm.Message {
		message := history(id, text, at)
		message.Priority, message.ContextGroup = llm.MessagePriorityCurrent, transcriptChatGroup
		return message
	}
	current := llm.Message{Role: llm.RoleUser, Content: "[2026-12-21 20:00:01 #m_1] 小北: 粉好便宜", Priority: llm.MessagePriorityCurrent, HistoryTime: 1}
	candidates := llm.Message{Role: llm.RoleUser, Content: "<recent_context_images>候选图</recent_context_images>", Priority: llm.MessagePriorityCurrent, ContextGroup: transcriptTurnGroup}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		history("m_0", "小南: 早", 0), history("m_2", "小南: 粉是什么", 2), history("m_4", "小南: 好吃吗", 4),
		chat("m_3", "小北: 我要闭眼点菜了\n<image_descriptions>说明</image_descriptions>", 3), chat("m_5", "小北: <image message_id=m_5/>", 5), candidates, current,
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
	want := "# 最近消息\n" + strings.Join([]string{messages[1].Content, current.Content, messages[2].Content, messages[4].Content, messages[3].Content}, "\n\n") +
		"\n\n# 最后消息\n" + messages[5].Content + "\n\n" + candidates.Content
	if got := build.messages[len(build.messages)-1].Content; got != want {
		t.Fatalf("旁听的同轮消息应按时间排:\n%s\n---want---\n%s", got, want)
	}
	if got := build.turn.lines; !reflect.DeepEqual(got, []string{messages[1].Content}) {
		t.Fatalf("同轮消息带着本轮的说明，不定稿: %q", got)
	}

	build.turn.setReply("确实便宜", "", 0)
	next := buildTranscriptContext([]llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		messages[1], history("m_1", "小北: 粉好便宜", 1), messages[2], history("m_3", "小北: 我要闭眼点菜了", 3), messages[3],
		history("m_5", "小北: <image message_id=m_5/>", 5), {Role: llm.RoleUser, Content: "[2026-12-21 20:00:09 #m_9] 小东: 真便宜", HistoryTime: 9},
	}, transcriptOwnLine, &build.turn, 39, transcriptBudget(BotConfig{})).messages
	if got := next[len(next)-1].Content; strings.Contains(got, "补录") || strings.Contains(got, "内容更新") || strings.Count(got, "闭眼点菜") != 1 || strings.Count(got, "#m_5]") != 1 {
		t.Fatalf("上一轮说过的话不应再贴一遍:\n%s", got)
	}
}

// 当前消息引用长消息时截短原文，作者和标签完整，不留半截的图片标签。
func TestTranscriptTrimQuotesKeepsTagsWhole(t *testing.T) {
	short := "<quote id='m1'/>好\n<quoted_message>\n小雪（50003）: 短的\n</quoted_message>"
	if got := transcriptTrimQuotes(short); got != short {
		t.Fatalf("短引用不改：%q", got)
	}
	long := "<quote id='m1'/>好\n<quoted_message>\n小雪（50003）: " + strings.Repeat("长", 460) + "\n<image message_id=m1>" + strings.Repeat("图", 300) + "</image>\n</quoted_message>\n后文"
	got := transcriptTrimQuotes(long)
	if strings.Contains(got, "<image") || !strings.Contains(got, "小雪（50003）: 长") || !strings.HasSuffix(got, "长…\n</quoted_message>\n后文") {
		t.Fatalf("截断结果不对：%q", got)
	}
}

// 被引用的长消息已在上下文里才截短；不在时引用块是唯一一份，要留全文。
func TestBuildTranscriptContextTrimsOnlyPresentQuotes(t *testing.T) {
	long := strings.Repeat("长", 800) + "结尾"
	for _, present := range []bool{true, false} {
		previous := &transcriptTurn{lines: []string{"上一轮"}, ids: map[string]bool{}}
		if present {
			previous.ids["m1"] = true
		}
		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "[2026-12-10 02:37:06（UTC+08:00） 星期四 #m3] 雨夹雪（50004）: <quote id='m1'/>总结一下\n<quoted_message>\n小雪（50003）: " + long + "\n</quoted_message>"},
		}
		build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}), transcriptBudget(BotConfig{}))
		got := build.messages[len(build.messages)-1].Content
		if !strings.Contains(got, "小雪（50003）: 长") || strings.Contains(got, "结尾") == present {
			t.Fatalf("present=%v: %q", present, got)
		}
	}
}
