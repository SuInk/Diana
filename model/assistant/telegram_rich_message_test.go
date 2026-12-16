package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Markdown 原样交给 Telegram 排版（2026-12-16 生产：本地转块不认 ---，整条退回普通消息，
// 表格和公式全糊）。只换 Diana 自己的提及和换行标记。
func TestTelegramRichSendsMarkdownVerbatim(t *testing.T) {
	var params map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendRichMessage") {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&params)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
	}))
	defer server.Close()
	body := "猜的是**“杯子摔碎”**——\n\n---\n\n$$E = D(\\hat{s}_y, s_y)$$\n\n| a | b |\n|:--|--:|\n| 1 | 2 |"
	channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: true})
	err := channel.Send(context.Background(), OutgoingMessage{
		GroupID: "-123", MessageThreadID: "17", ReplyMessageID: "8", telegramRichReply: true,
		MentionUserID: "101", MentionNames: map[string]string{"101": "小[明]", "102": "无用"}, MentionUsernames: map[string]string{"102": "alice"},
		Text: body + "<diana-br/>问 <at>102</at> 和 <at>103</at>",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "[@小\\[明\\]](tg://user?id=101) " + body + "\n问 [@alice](tg://user?id=102) 和"
	rich, _ := params["rich_message"].(map[string]any)
	if rich["markdown"] != want || rich["skip_entity_detection"] != true {
		t.Fatalf("rich_message=%#v\nwant markdown %q", rich, want)
	}
	if params["chat_id"] != "-123" || params["message_thread_id"] != "17" || params["reply_parameters"] == nil {
		t.Fatalf("routing lost: %#v", params)
	}
}

func TestTelegramRichSendAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		enabled, literal, direct bool
		code                     int
		description              string
		want                     []string
		wantErr                  bool
	}{
		{"default", false, false, false, 0, "", []string{"sendMessage"}, false},
		{"enabled", true, false, false, 0, "", []string{"sendRichMessage"}, false},
		{"literal", true, true, false, 0, "", []string{"sendMessage"}, false},
		{"unsupported", true, false, false, 404, "Not Found", []string{"sendRichMessage", "sendMessage"}, false},
		{"not available", true, false, true, 400, "Rich messages are not supported", []string{"sendRichMessage", "sendMessage"}, false},
		{"auto rejected", true, false, false, 400, "Bad Request: can't parse", []string{"sendRichMessage", "sendMessage"}, false},
		{"send rich rejected", true, false, true, 400, "Bad Request: can't parse", []string{"sendRichMessage"}, true},
		{"forbidden", true, false, false, 403, "Forbidden", []string{"sendRichMessage"}, true},
		{"rate limit", true, false, false, 429, "Too Many Requests", []string{"sendRichMessage"}, true},
		{"server error", true, false, false, 500, "Internal Server Error", []string{"sendRichMessage"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				mu.Lock()
				calls = append(calls, method)
				mu.Unlock()
				if method == "sendRichMessage" && tc.code != 0 {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": tc.code, "description": tc.description})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
			}))
			defer server.Close()
			channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: tc.enabled})
			err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", Text: "## 一\n\n**内容**\n\n## 二\n\n正文", LiteralText: tc.literal, telegramRichReply: tc.direct})
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("err=%v calls=%v want %v", err, calls, tc.want)
			}
		})
	}
	if telegramRichUnsupported(errors.New("network timeout")) {
		t.Fatal("unknown errors must not be treated as unsupported")
	}
}

// 富消息上限是 32768 字，不受普通消息 4096 的限制。
func TestTelegramRichLongArticleIsOneMessage(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
	}))
	defer server.Close()
	channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: true})
	article := "## 一\n\n" + strings.Repeat("长文正文。", 2000)
	if err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", Text: article, telegramRichReply: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{"sendRichMessage"}) {
		t.Fatalf("calls=%v", calls)
	}
}

func TestTelegramRichMessagesConfigRoundTrip(t *testing.T) {
	if !DefaultBotConfig().TelegramRichMessagesEnabled() || !(BotConfig{}).WithDefaults().TelegramRichMessagesEnabled() {
		t.Fatal("unconfigured bots must default on")
	}
	for _, enabled := range []bool{true, false} {
		cfg := BotConfig{Platform: PlatformTelegram, TelegramRichMessages: boolPointer(enabled)}
		got := ConfigFromPayload(PayloadFromConfig(cfg), cfg)
		if got.TelegramRichMessagesEnabled() != enabled {
			t.Fatal("setting lost")
		}
		if strings.Contains(platformOutputRulesForConfig(cfg), "已开启 Rich Messages") != enabled {
			t.Fatal("prompt capability mismatch")
		}
	}
}

func TestTelegramRichMessagesDefaultAndExplicitOptOut(t *testing.T) {
	for _, tc := range []struct {
		json string
		want bool
	}{
		{`{}`, true},
		{`{"telegram_rich_messages":null}`, true},
		{`{"telegram_rich_messages":true}`, true},
		{`{"telegram_rich_messages":false}`, false},
	} {
		t.Run(tc.json, func(t *testing.T) {
			var cfg BotConfig
			if err := json.Unmarshal([]byte(tc.json), &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Platform = PlatformTelegram
			for i := 0; i < 2; i++ {
				cfg = cfg.WithDefaults()
				if cfg.TelegramRichMessagesEnabled() != tc.want {
					t.Fatal("default or persisted preference changed")
				}
				channel := NewChannelForConfig(cfg).(*TelegramChannel)
				if channel.cfg.RichMessages != tc.want {
					t.Fatal("transport preference mismatch")
				}
				payload := PayloadFromConfig(cfg)
				encoded, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(encoded), `"telegram_rich_messages":`+strconv.FormatBool(tc.want)) {
					t.Fatal("preference omitted from payload")
				}
				var decoded ConfigPayload
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				cfg = ConfigFromPayload(decoded, cfg)
				encoded, err = json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &cfg); err != nil {
					t.Fatal(err)
				}
			}
			if got := ConfigFromPayload(ConfigPayload{}, cfg); got.TelegramRichMessagesEnabled() != tc.want {
				t.Fatal("omitted field in an older client must preserve preference")
			}
		})
	}
}

func TestTelegramRichOnlyWhenStructureNeedsIt(t *testing.T) {
	for _, tc := range []struct{ text, method string }{
		{"哈哈好呀", "sendMessage"},
		{"**重点**是 `go test`，见 [文档](https://example.com)", "sendMessage"},
		{"第一段\n\n第二段", "sendMessage"},
		{"```go\nfmt.Println(1)\n```", "sendMessage"},
		{"> 引用一句\n\n回一句", "sendMessage"},
		{"## 标题\n\n正文", "sendMessage"},
		{"- 一\n- 二", "sendMessage"},
		{"填这组就对：\n\n1. Brand：`google`\n2. Model：`Pixel 8`", "sendMessage"},
		{"| a | b |\n| - | - |\n| 1 | 2 |", "sendRichMessage"},
		{"> - 引用里的列表", "sendMessage"},
		{"## 一\n\n- 甲\n\n## 二\n\n| a | b |\n| - | - |\n| 1 | 2 |", "sendRichMessage"},
		{"> ## 一\n>\n> ## 二", "sendRichMessage"},
		{"行内 $x^2$ 公式", "sendRichMessage"},
		{"预算 $400-600K", "sendMessage"},
		{"**> 折叠\n> ## 一\n> ## 二||", "sendMessage"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			var got []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = append(got, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
			}))
			defer server.Close()
			channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: true})
			if err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", Text: tc.text}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, []string{tc.method}) {
				t.Fatalf("calls=%v want %s", got, tc.method)
			}
		})
	}
}
