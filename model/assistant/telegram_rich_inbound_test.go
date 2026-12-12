package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

// 结构照 Bot API 的 RichBlock/RichText 写：另一个 bot 用 sendRichMessage 发的长报告，
// 没有 text，正文全在 rich_message 里。
const telegramRichInboundReport = `{
  "update_id": 1,
  "message": {
    "message_id": 367828,
    "date": 1765500000,
    "chat": {"id": -1004402809405, "type": "supergroup", "title": "群"},
    "from": {"id": 7776264871, "is_bot": true, "first_name": "小雪", "username": "xiaoxue_bot"},
    "reply_to_message": {
      "message_id": 367821,
      "date": 1765499990,
      "chat": {"id": -1004402809405, "type": "supergroup"},
      "from": {"id": 1001, "first_name": "Alice"},
      "text": "总结下最近1k条消息"
    },
    "rich_message": {
      "blocks": [
        {"type": "heading", "size": 2, "text": ["群聊总结 ", {"type": "custom_emoji", "custom_emoji_id": "1", "alternative_text": "📝"}]},
        {"type": "paragraph", "text": ["共 ", {"type": "bold", "text": "1000"}, " 条，", {"type": "mention", "text": "@diana_bot", "username": "diana_bot"}, " 也在。"]},
        {"type": "list", "items": [
          {"label": "•", "blocks": [{"type": "paragraph", "text": "话题一"}, {"type": "list", "items": [{"label": "◦", "blocks": [{"type": "paragraph", "text": "子项"}]}]}]},
          {"label": "", "value": 2, "type": "1", "blocks": [{"type": "paragraph", "text": [{"type": "url", "text": "原文", "url": "https://example.com/a"}]}]},
          {"label": "", "has_checkbox": true, "is_checked": true, "blocks": [{"type": "paragraph", "text": "已办"}]}
        ]},
        {"type": "table", "cells": [
          [{"text": "成员", "is_header": true, "align": "left", "valign": "top"}, {"text": "条数", "is_header": true, "align": "right", "valign": "top"}],
          [{"text": "Alice", "align": "left", "valign": "top"}, {"text": ["4", "2"], "align": "right", "valign": "top"}]
        ]},
        {"type": "pre", "language": "go", "text": "x := 1\ny := 2\n"},
        {"type": "blockquote", "blocks": [{"type": "paragraph", "text": "引一句\n第二行"}], "credit": "某人"},
        {"type": "details", "summary": "展开细节", "blocks": [{"type": "paragraph", "text": "折叠内容"}]},
        {"type": "divider"},
        {"type": "photo", "photo": [{"file_id": "p", "file_unique_id": "u", "width": 1, "height": 1}], "caption": {"text": "截图"}},
        {"type": "footer", "text": [{"type": "italic", "text": "由小雪生成"}, " ", {"type": "mathematical_expression", "expression": "x^2"}]}
      ]
    }
  }
}`

func TestTelegramInboundRichMessageFlattensToText(t *testing.T) {
	var update telegramUpdate
	if err := json.Unmarshal([]byte(telegramRichInboundReport), &update); err != nil {
		t.Fatal(err)
	}
	event := telegramMessageToEvent(update.Message, "8888", "diana_bot")
	want := strings.Join([]string{
		"## 群聊总结 📝",
		"共 1000 条，@diana_bot 也在。",
		"• 话题一",
		"  ◦ 子项",
		"2. 原文 (https://example.com/a)",
		"- [x] 已办",
		"| 成员 | 条数 |",
		"| --- | --- |",
		"| Alice | 42 |",
		"```go",
		"x := 1",
		"y := 2",
		"```",
		"> 引一句",
		"> 第二行",
		"> — 某人",
		"▸ 展开细节",
		"  折叠内容",
		"---",
		"[图片] 截图",
		"由小雪生成 $x^2$",
	}, "\n")
	if event.RawMessage != want {
		t.Fatalf("RawMessage =\n%s\nwant\n%s", event.RawMessage, want)
	}
	var text string
	hasReply := false
	for _, segment := range event.Segments {
		switch segment.Type {
		case "text":
			text = segment.Data["text"]
		case "reply":
			hasReply = segment.Data["id"] == "367821"
		}
	}
	if text != want || !hasReply {
		t.Fatalf("segments = %#v", event.Segments)
	}
	// rich 正文里的提及照样出 entity，被 @ 的机器人能认出是在叫自己。
	if len(event.MentionTargets) != 1 || event.MentionTargets[0].Target != "self" {
		t.Fatalf("mentions = %#v", event.MentionTargets)
	}
}

func TestTelegramInboundRichMessageEditedAndQuoted(t *testing.T) {
	rich := `{"blocks":[{"type":"paragraph","text":["改过的 ",{"type":"text_mention","text":"Diana","user":{"id":8888,"is_bot":true,"first_name":"Diana"}}]}]}`
	raw := `{"update_id":2,"edited_message":{"message_id":5,"date":1,"edit_date":2,"chat":{"id":-1,"type":"supergroup"},"from":{"id":7,"first_name":"小雪"},"rich_message":` + rich + `}}`
	var update telegramUpdate
	if err := json.Unmarshal([]byte(raw), &update); err != nil {
		t.Fatal(err)
	}
	event := telegramMessageToEvent(update.EditedMessage, "8888", "diana_bot")
	if event.RawMessage != "改过的 Diana" {
		t.Fatalf("edited RawMessage = %q", event.RawMessage)
	}
	if len(event.MentionTargets) != 1 || event.MentionTargets[0].Target != "self" {
		t.Fatalf("mentions = %#v", event.MentionTargets)
	}

	// 回复一条 rich 消息时，引用里也要有它的正文。
	reply := `{"update_id":3,"message":{"message_id":6,"date":3,"chat":{"id":-1,"type":"supergroup"},"from":{"id":9,"first_name":"Bob"},"text":"同意",` +
		`"reply_to_message":{"message_id":5,"date":1,"chat":{"id":-1,"type":"supergroup"},"from":{"id":7,"first_name":"小雪"},"rich_message":` + rich + `}}}`
	update = telegramUpdate{}
	if err := json.Unmarshal([]byte(reply), &update); err != nil {
		t.Fatal(err)
	}
	event = telegramMessageToEvent(update.Message, "8888", "diana_bot")
	if event.Quoted == nil || event.Quoted.RawMessage != "改过的 Diana" {
		t.Fatalf("quoted = %#v", event.Quoted)
	}
}

func TestTelegramInboundPlainTextUntouchedByRichDecoder(t *testing.T) {
	raw := `{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"text":"hi @diana_bot","entities":[{"type":"mention","offset":3,"length":10}],` +
		`"rich_message":{"blocks":[{"type":"paragraph","text":"别用我"}]}}`
	var message telegramMessage
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		t.Fatal(err)
	}
	if message.Text != "hi @diana_bot" || len(message.Entities) != 1 || message.Entities[0].Offset != 3 {
		t.Fatalf("message = %#v", message)
	}
	photo := `{"message_id":2,"date":1,"chat":{"id":1,"type":"private"},"caption":"图注","photo":[{"file_id":"p"}]}`
	message = telegramMessage{}
	if err := json.Unmarshal([]byte(photo), &message); err != nil {
		t.Fatal(err)
	}
	if message.Text != "" || message.Caption != "图注" {
		t.Fatalf("caption message = %#v", message)
	}
}

func TestTelegramRichPlainTextMentionOffsetsAreUTF16(t *testing.T) {
	blocks := []any{
		map[string]any{"type": "blockquote", "blocks": []any{
			map[string]any{"type": "paragraph", "text": []any{"😀 ", map[string]any{"type": "mention", "text": "@x", "username": "x"}}},
		}},
		map[string]any{"type": "future_block", "text": "新块类型也保留文字"},
	}
	text, entities := telegramRichMessagePlainText(blocks)
	if text != "> 😀 @x\n新块类型也保留文字" {
		t.Fatalf("text = %q", text)
	}
	// 「> 」2 + 😀 占 2 个 UTF-16 单元 + 空格 1
	if len(entities) != 1 || entities[0].Offset != 5 || entities[0].Length != 2 {
		t.Fatalf("entities = %#v", entities)
	}
	if got := telegramMentionTargets(text, entities, "", "x"); len(got) != 1 || got[0].Target != "self" {
		t.Fatalf("mention targets = %#v", got)
	}
}
