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

func transcriptOwnLine(message llm.Message, text string) string {
	return "[" + message.SourceKey + "] Diana（10000）: " + text
}

// 主回复的上下文照 chatluna 组织：系统头之后只有一条 user，聊天记录（含机器人自己的话）
// 在「# 最近消息」，当前消息在「# 最后消息」，记忆这类在后面，尾部 system 进「# 提示」。
// 以前几轮的工具步骤不进去，当前消息之后的（进度存档）原样接在后面。
func TestBuildTranscriptContextMergesIntoOneUserMessage(t *testing.T) {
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
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}))
	if len(build.messages) != 3 || build.messages[0].Content != "人设" || build.messages[2].Content != "（本轮工具循环）" {
		t.Fatalf("应只剩系统头、一条 user 和当前消息之后的部分: %#v", build.messages)
	}
	want := "# 最近消息\n" +
		"[12-07 10:00:00 #m_1] 晴天（50001）: 早\n\n" +
		"[k1] Diana（10000）: 早上好呀，今天也要元气满满\n记得吃早饭\n\n" +
		"# 最后消息\n[12-07 10:01:00 #m_2] 雨天（50002）: 在吗\n\n" +
		"# 记忆与背景\n【关系、权限与分层长期记忆】\n- [偏好] 晴天爱喝奶茶\n\n" +
		"# 提示\n<sticker_catalog>\n- st_1: 开心\n</sticker_catalog>"
	if got := build.messages[1].Content; got != want {
		t.Fatalf("本轮 user 不对:\n%s\n---want---\n%s", got, want)
	}
	if build.messages[1].Role != llm.RoleUser || !reflect.DeepEqual(build.turn.recent, []string{
		"[12-07 10:00:00 #m_1] 晴天（50001）: 早",
		"[k1] Diana（10000）: 早上好呀，今天也要元气满满\n记得吃早饭",
	}) {
		t.Fatalf("记给下一轮的聊天记录不对: %#v", build.turn.recent)
	}
}

// 「# 最近消息」最多留 39 条，加上「# 最后消息」共 40 条。
func TestBuildTranscriptContextKeepsLatestFortyMessages(t *testing.T) {
	messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设"}}
	for index := 0; index < 50; index++ {
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: 第" + string(rune('A'+index%26)) + string(rune('a'+index/26)), SourceKey: "k"})
	}
	messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 当前"})
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}))
	if len(build.turn.recent) != transcriptRecentLimit(BotConfig{}) || build.turn.recent[0] != messages[12].Content {
		t.Fatalf("应留最近 39 条: %d 条，第一条 %q", len(build.turn.recent), build.turn.recent[0])
	}
}

// 有上一轮时照 chatluna：系统头之后是上一轮完整的 user 和回复，本轮和上一轮重复的
// 聊天记录折成「...」；记给下一轮的是没折叠的完整版。
func TestBuildTranscriptContextFoldsAgainstPreviousTurn(t *testing.T) {
	previous := &transcriptTurn{
		human:  llm.Message{Role: llm.RoleUser, Content: "上一轮的 user"},
		reply:  "上一轮的回复",
		recent: []string{"a", "b", "c"},
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "b", SourceKey: "kb"},
		{Role: llm.RoleUser, Content: "c", SourceKey: "kc"},
		{Role: llm.RoleUser, Content: "d", SourceKey: "kd"},
		{Role: llm.RoleUser, Content: "当前"},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, previous, transcriptRecentLimit(BotConfig{}))
	if len(build.messages) != 4 || build.messages[1].Content != "上一轮的 user" ||
		build.messages[2].Role != llm.RoleAssistant || build.messages[2].Content != "上一轮的回复" {
		t.Fatalf("上一轮的 user 和回复要排在本轮前面: %#v", build.messages)
	}
	if got := build.messages[3].Content; !strings.HasPrefix(got, "# 最近消息\n...\n\nd\n\n# 最后消息\n当前") {
		t.Fatalf("重复的聊天记录要折成 ...: %q", got)
	}
	if !strings.HasPrefix(build.turn.human.Content, "# 最近消息\nb\n\nc\n\nd\n\n") {
		t.Fatalf("记给下一轮的要是完整版: %q", build.turn.human.Content)
	}
	if got := foldTranscriptRecent([]string{"x"}, []string{"y"}); !reflect.DeepEqual(got, []string{"y"}) {
		t.Fatalf("没有重复时原样: %#v", got)
	}
}

// 当前消息带的图片跟着本轮 user 一起发。
func TestBuildTranscriptContextKeepsCurrentImages(t *testing.T) {
	image := llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: "https://example.com/a.png"}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "[历史] 晴天（50001）: 看图"}, image}},
	}
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}))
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
	build := buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(BotConfig{}))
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
	store.putUndoable(nil, "qq\x00group:100200", 0, transcriptTurn{human: llm.Message{Content: "晴天爱喝奶茶"}, reply: "好"})
	store.putUndoable(nil, "qq\x00group:100201", 0, transcriptTurn{human: llm.Message{Content: "别的群"}, reply: "好"})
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
	store.putUndoable(nil, key, generation, transcriptTurn{human: llm.Message{Content: "晴天爱喝奶茶"}, reply: "好"})
	if _, _, ok := store.get(key); ok {
		t.Fatal("期间删了记忆的那一轮不能写回")
	}
}

// 这一版没发出去就撤回它写的上一轮，换回写之前那份；之后别的轮写的不受影响。
func TestRollbackTranscriptTurnRestoresPreviousTurn(t *testing.T) {
	r := &Runtime{}
	key := "qq\x00group:100200"
	first := transcriptTurn{human: llm.Message{Content: "第一轮"}, reply: "在的"}
	r.transcriptTurns.putUndoable(nil, key, 0, first)

	ctx, undo := withTranscriptUndo(context.Background())
	r.transcriptTurns.putUndoable(transcriptUndoFromContext(ctx), key, 0, transcriptTurn{human: llm.Message{Content: "第二轮"}, reply: "草稿"})
	r.rollbackTranscriptTurn(undo)
	if got, _, _ := r.transcriptTurns.get(key); got.reply != "在的" {
		t.Fatalf("撤回后应回到第一轮，got %+v", got)
	}

	_, undo = withTranscriptUndo(context.Background())
	r.transcriptTurns.putUndoable(undo, key, 0, transcriptTurn{human: llm.Message{Content: "第三轮"}, reply: "草稿"})
	r.transcriptTurns.putUndoable(nil, key, 0, transcriptTurn{human: llm.Message{Content: "第四轮"}, reply: "后来的"})
	r.rollbackTranscriptTurn(undo)
	if got, _, _ := r.transcriptTurns.get(key); got.reply != "后来的" {
		t.Fatalf("后来写的上一轮不能被撤掉，got %+v", got)
	}
}

// 「最近消息条数」可以配：机器人设 10，群单独设 20 时以群为准；超出 5–200 的收回范围内。
func TestTranscriptRecentLimitFollowsConfig(t *testing.T) {
	messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设"}}
	for index := 0; index < 30; index++ {
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 晴天（50001）: 第" + string(rune('A'+index%26)) + string(rune('a'+index/26)), SourceKey: "k"})
	}
	messages = append(messages, llm.Message{Role: llm.RoleUser, Content: "[历史] 雨天（50002）: 当前"})
	bot := BotConfig{RecentMessageLimit: 10}.WithDefaults()
	if got := len(buildTranscriptContext(messages, transcriptOwnLine, nil, transcriptRecentLimit(bot)).turn.recent); got != 9 {
		t.Fatalf("机器人设 10 条应留 9 条最近消息，实际 %d", got)
	}
	group := GroupConfig{RecentMessageLimit: 20}.WithDefaults("100200", bot)
	if got := group.RecentMessageLimit; got != 20 {
		t.Fatalf("群单独设的条数被改成 %d", got)
	}
	for _, c := range []struct{ in, want int }{{0, 40}, {-1, 40}, {1, 5}, {500, 200}} {
		if got := clampRecentMessageLimit(c.in); got != c.want {
			t.Errorf("clampRecentMessageLimit(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}
