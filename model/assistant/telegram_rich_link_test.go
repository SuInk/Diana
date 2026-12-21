// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTelegramRichLinksBareURLs(t *testing.T) {
	cases := []struct{ name, in, want string }{
		// 2026-12-21 生产：富消息里直接写出来的网址点不了。
		{"紧跟中文冒号", "出处：https://example.com/a/b-c?type=x", "出处：[https://example.com/a/b-c?type\\=x](https://example.com/a/b-c?type=x)"},
		{"后面紧跟汉字", "见https://example.com/a，然后重启", "见[https://example.com/a](https://example.com/a)，然后重启"},
		{"两边是空格", "see https://example.com/a now", "see [https://example.com/a](https://example.com/a) now"},
		{"没有协议头", "打开google.com/x看看", "打开[google.com/x](http://google.com/x)看看"},
		{"多个网址", "https://a.com https://b.com", "[https://a.com](https://a.com) [https://b.com](https://b.com)"},
		{"加粗", "**https://example.com/a**", "**[https://example.com/a](https://example.com/a)**"},
		{"表格单元格", "|名称|地址|\n|---|---|\n|甲|https://example.com/a|", "|名称|地址|\n|---|---|\n|甲|[https://example.com/a](https://example.com/a)|"},
		{"网址里的下划线和转义", `https://example.com/a_b\_c`, `[https://example.com/a\_b\_c](https://example.com/a_b_c)`},
		{"网址里的括号", "https://example.com/A_(b)", `[https://example.com/A\_(b)](https://example.com/A_%28b%29)`},
		{"句末标点", "(https://example.com/a).", "([https://example.com/a](https://example.com/a))."},
		{"列表项", "- 文档 https://example.com/a", "- 文档 [https://example.com/a](https://example.com/a)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := telegramRichLinkBareURLs(tc.in); got != tc.want {
				t.Fatalf("得到 %q\n应为 %q", got, tc.want)
			}
		})
	}
}

func TestTelegramRichLeavesOtherURLsAlone(t *testing.T) {
	for _, in := range []string{
		"见 [文档](https://example.com/a)",
		"[https://example.com/a](https://example.com/a)",
		"<https://example.com/a>",
		"![图](https://example.com/a.png)",
		`<a href="https://example.com/a">https://example.com/a</a>`,
		"运行 `curl https://example.com/a`",
		"```sh\ncurl https://example.com/a\n```",
		"    curl https://example.com/a",
		"[文档][1]\n\n[1]: https://example.com/a",
		"[小满](tg://user?id=100200)",
		"发到 someone@example.com",
		"改 main.go 和 config.yaml",
	} {
		if got := telegramRichLinkBareURLs(in); got != in {
			t.Errorf("不该改动 %q，得到 %q", in, got)
		}
	}
}

func TestTelegramRichParamsLinkBareURLs(t *testing.T) {
	const table = "| a | b |\n| - | - |\n| 1 | 2 |\n\n"
	params := telegramRichParams(true, OutgoingMessage{Text: table + "出处：https://example.com/a", telegramRichReply: true}, "100200")
	rich := params["rich_message"].(map[string]any)
	if rich["markdown"] != table+"出处：[https://example.com/a](https://example.com/a)" || rich["skip_entity_detection"] != true {
		t.Fatalf("富消息参数不对: %#v", rich)
	}
	// 补链接后超过上限时按原文发，不因此丢掉富消息。
	long := "https://example.com/a " + strings.Repeat("字", telegramRichMarkdownLimit-22)
	params = telegramRichParams(true, OutgoingMessage{Text: long, telegramRichReply: true}, "100200")
	if params == nil || params["rich_message"].(map[string]any)["markdown"] != long {
		t.Fatal("超过上限时应保留原文")
	}
}

// 2026-12-21 生产：模型要求富消息，正文只有加粗和列表，末尾的出处点不了，也没有预览卡片。
func TestTelegramRichReplyKeepsLinkPreview(t *testing.T) {
	for _, tc := range []struct{ name, text, method string }{
		{"加粗和列表带链接", "死线：<diana-br/>- **3 月 1 日**：年报<diana-br/><diana-br/>出处：https://example.com/a?b=c", "sendMessage"},
		{"Markdown 链接", "见 [文档](https://example.com/a)", "sendMessage"},
		{"没有链接", "- **甲**\n- 乙", "sendRichMessage"},
		{"链接只在代码里", "运行 `curl https://example.com/a`", "sendRichMessage"},
		{"有表格", "| a | b |\n| - | - |\n| 1 | 2 |\n\nhttps://example.com/a", "sendRichMessage"},
		{"有公式", "$x^2$ 见 https://example.com/a", "sendRichMessage"},
		{"有图片", "![图](https://example.com/a.png)\n\nhttps://example.com/a", "sendRichMessage"},
		{"超过普通消息长度", "https://example.com/a " + strings.Repeat("字", telegramTextLimit), "sendRichMessage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var method string
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method = r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				_ = json.NewDecoder(r.Body).Decode(&body)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
			}))
			defer server.Close()
			channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: true})
			if err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", Text: tc.text, telegramRichReply: true}); err != nil {
				t.Fatal(err)
			}
			if method != tc.method {
				t.Fatalf("走了 %s，应为 %s", method, tc.method)
			}
			if sent, _ := body["text"].(string); strings.Contains(sent, "<diana-") {
				t.Fatalf("换行标记漏进正文: %q", sent)
			}
		})
	}
}
