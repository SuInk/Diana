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

// flattenTurn 按模型读到的顺序摊平请求，图片写成 [IMG]。
func flattenTurn(messages []llm.Message) string {
	var b strings.Builder
	for _, message := range messages {
		if len(message.Parts) == 0 {
			b.WriteString(message.Content)
		}
		for _, part := range message.Parts {
			if part.Type == llm.ContentPartText {
				b.WriteString(part.Text)
			} else {
				b.WriteString("[IMG]")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func assertOrder(t *testing.T, text string, wants ...string) {
	t.Helper()
	at := 0
	for _, want := range wants {
		index := strings.Index(text[at:], want)
		if index < 0 {
			t.Fatalf("%q 缺失或顺序不对:\n%s", want, text)
		}
		at += index + len(want)
	}
}

func transcriptImageRuntime(t *testing.T) (*Runtime, BotConfig, map[string]string) {
	t.Helper()
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	path, hash := writeRecallImageFixture(t)
	return r, cfg, map[string]string{"cached_file": path, imageContentSHA256Key: hash}
}

func buildTurn(t *testing.T, r *Runtime, cfg BotConfig, event MessageEvent, history []MessageEvent) transcriptBuild {
	t.Helper()
	registry := agent.NewToolRegistry()
	t.Cleanup(func() { registry.Close() })
	in := replyContextInput{cfg: cfg, text: event.RawMessage, registry: registry, history: history, chatHistory: history, preload: &promptContextPreload{}}
	out, err := r.buildReplyContext(context.Background(), event, &in)
	if err != nil {
		t.Fatal(err)
	}
	return r.transcriptContext("test", out.event, cfg, out.messages)
}

// 生产 2026-12-22：甲发截图，两秒后乙让机器人找图，截图接在乙那句话后面，机器人拿截图
// 里的事回了乙。图要紧跟甲那一行，乙的话留在最后。
func TestTranscriptImagesStayWithTheirMessage(t *testing.T) {
	r, cfg, data := transcriptImageRuntime(t)
	photo := photoEvent("2001", "1001", 1000)
	photo.Segments[0].Data = data
	history := []MessageEvent{textEvent("2002", "1003", "早前一句", 990), photo, textEvent("2003", "1003", "后来一句", 1005)}
	build := buildTurn(t, r, cfg, textEvent("2009", "1002", "给我找张图", 1010), history)
	text := flattenTurn(build.messages)
	assertOrder(t, text, "早前一句", "#2001]", "原图附在这条后面</image>\n图1", "[IMG]", "后来一句", "# "+replyLastTitle, "给我找张图")
	if strings.Count(text, "[IMG]") != 1 || strings.Contains(text, recentContextImagesTag) {
		t.Fatalf("图应只在原处出现一次:\n%s", text)
	}
	if last := build.messages[len(build.messages)-1]; llmMessageHasImagePart(last) || !strings.HasSuffix(strings.TrimSpace(flattenTurn([]llm.Message{last})), "给我找张图") {
		t.Fatalf("当前消息应排在最后且不带别人的图: %#v", last)
	}
	if strings.Contains(strings.Join(build.turn.lines, "\n"), "原图附在") {
		t.Fatal("本轮的附图说明不应写进累积的聊天记录")
	}
}

// 对不上本轮新增记录的图单独成块，仍排在当前消息前面；当前消息自己带的图不重复附。
func TestTranscriptImagesOutsideNewLinesPrecedeCurrent(t *testing.T) {
	image := func(key, url string) llm.Message {
		return llm.Message{Role: llm.RoleUser, SourceKey: key, ContextGroup: transcriptImageGroup, Priority: llm.MessagePriorityCurrent,
			Parts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "图：" + key}, {Type: llm.ContentPartImageURL, ImageURL: url}}}
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-22 18:00:01 #m1] 甲: 你好", SourceKey: "k1", HistoryTime: 1},
		{Role: llm.RoleUser, Content: recentContextImagesTag, ContextGroup: transcriptImageGroup, Priority: llm.MessagePriorityCurrent},
		image("k-old", "data:old"), image("k-same", "data:same"),
		{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: "当前", Parts: []llm.ContentPart{{Type: llm.ContentPartText, Text: "当前"}, {Type: llm.ContentPartImageURL, ImageURL: "data:same"}}},
	}
	text := flattenTurn(buildTranscriptContext(messages, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{})).messages)
	assertOrder(t, text, "你好", recentContextImagesTag, "图：k-old", "[IMG]", "</recent_context_images>", "# "+replyLastTitle, "当前", "[IMG]")
	if strings.Contains(text, "k-same") || strings.Count(text, "[IMG]") != 2 {
		t.Fatalf("重复的图没有去掉:\n%s", text)
	}
}

// 引用别人的图：原消息在记录里就不再贴描述；不在时写进引用块，标原消息的 ID 和作者。
func TestHistoryQuotedImageKeepsItsOwner(t *testing.T) {
	r, cfg, data := transcriptImageRuntime(t)
	store := newRecallImageTestStore()
	const desc = "验龄弹窗截图"
	if err := store.SaveImageDescription(context.Background(), ImageDescriptionRecord{ContentSHA256: data[imageContentSHA256Key], Description: desc, Version: recallImageDescriptionVersion}); err != nil {
		t.Fatal(err)
	}
	r.SetMessageHistoryStore(store)
	photo := photoEvent("2001", "1001", 1000)
	photo.Segments[0].Data = data
	quote := func(id string, at int64) MessageEvent {
		event := textEvent(id, "1003", "换节点", at)
		event.Segments = append([]MessageSegment{{Type: "reply", Data: map[string]string{"id": "2001"}}}, event.Segments...)
		event.Quoted = &QuotedMessage{MessageID: "2001", UserID: "1001", SenderName: "甲", Segments: photo.Segments}
		return event
	}
	current := textEvent("2009", "1002", "给我找张图", 1010)

	text := flattenTurn(buildTurn(t, r, cfg, current, []MessageEvent{photo, quote("2011", 1003), quote("2012", 1005)}).messages)
	if strings.Count(text, desc) != 1 || strings.Contains(text, "message_id=201") || strings.Count(text, "换节点") != 2 {
		t.Fatalf("描述应只跟着原消息出现一次:\n%s", text)
	}

	r2, _, _ := transcriptImageRuntime(t)
	r2.SetMessageHistoryStore(store)
	text = flattenTurn(buildTurn(t, r2, cfg, current, []MessageEvent{quote("2011", 1003)}).messages)
	assertOrder(t, text, "换节点", "<quoted_message>", "甲（1001）: <image message_id=2001>"+desc+"</image>", "</quoted_message>")
	if strings.Contains(text, "message_id=2011>") {
		t.Fatalf("引用的图不应算成引用者发的:\n%s", text)
	}
}
