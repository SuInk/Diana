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

func TestTelegramRichBlocksNativeStructure(t *testing.T) {
	source := "## 对比😀\n\n价格 $400-600K，**重点**，`a_b`， https://example.com\n\n> 引用\n\n3. 第三项\n4. 第四项\n\n| 名称 | 数值 |\n| --- | ---: |\n| A | 42 |\n\n```go\nx := `||literal||`\n```"
	blocks, ok := telegramRichBlocks(source)
	if !ok || len(blocks) != 6 {
		t.Fatalf("blocks=%#v, ok=%v", blocks, ok)
	}
	for i, kind := range []string{"heading", "paragraph", "blockquote", "list", "table", "pre"} {
		if blocks[i].(map[string]any)["type"] != kind {
			t.Fatalf("block %d = %#v", i, blocks[i])
		}
	}
	list := blocks[3].(map[string]any)["items"].([]any)
	if list[0].(map[string]any)["value"] != 3 || list[1].(map[string]any)["value"] != 4 {
		t.Fatal("ordered list start lost")
	}
	table := blocks[4].(map[string]any)["cells"].([]any)
	if len(table) != 2 || table[0].([]any)[0].(map[string]any)["is_header"] != true {
		t.Fatal("table header lost")
	}
	if table[1].([]any)[1].(map[string]any)["align"] != "right" {
		t.Fatal("table alignment lost")
	}
	encoded, _ := json.Marshal(blocks)
	if !strings.Contains(string(encoded), "$400-600K") || strings.Contains(string(encoded), "mathematical") {
		t.Fatal("currency interpreted as math")
	}
	if !strings.Contains(string(encoded), `"type":"url"`) {
		t.Fatal("bare URL lost its link")
	}
	if !strings.Contains(string(encoded), "||literal||") {
		t.Fatal("code lost literal spoiler markers")
	}
}

func TestTelegramRichLiteralMarkers(t *testing.T) {
	for _, source := range []string{
		"`@username ||literal||`",
		"```sh\necho '@username ||literal||'\n```",
		"    @username ||literal||\n",
		"[profile](https://example.com/@username)",
	} {
		if _, ok := telegramRichBlocks(source); !ok {
			t.Errorf("literal markers should not force fallback: %q", source)
		}
	}
	for _, source := range []string{
		"**@username**", "> ||secret||", "[||secret||](https://example.com)",
		"`safe` @username", "```sh\nsafe\n```\n\n||secret||",
		"**> 折叠一\n> 折叠二||", "**> 折叠无结尾\n> 第二行",
	} {
		if _, ok := telegramRichBlocks(source); ok {
			t.Errorf("visible mention/spoiler/expandable quote must retain legacy rendering: %q", source)
		}
	}
}

func TestTelegramRichBlocksUnsupportedKeepsLegacy(t *testing.T) {
	for _, source := range []string{"<diana-at id=\"12\"/>", "@username", "||隐藏||", "<b>HTML</b>", "![image](https://example.com/a.png)", "[local](file:///tmp/a)", "网址：https://example.com", strings.Repeat("x", 32769)} {
		if _, ok := telegramRichBlocks(source); ok {
			t.Errorf("unexpected rich support for %q", source[:min(len(source), 80)])
		}
	}
	wide := "|" + strings.Repeat(" x |", 21) + "\n|" + strings.Repeat("---|", 21) + "\n|" + strings.Repeat(" y |", 21)
	if _, ok := telegramRichBlocks(wide); ok {
		t.Fatal("oversized table must use legacy path")
	}
}

func TestTelegramRichInlineTextDecodesOnce(t *testing.T) {
	for source, want := range map[string]string{
		`\&amp;`: "&amp;", "&amp;amp;": "&amp;", "&lt;b&gt;": "<b>", `\*原样\*`: "*原样*",
	} {
		if got := telegramRichInlineText([]byte(source)); got != want {
			t.Errorf("%q = %q, want %q", source, got, want)
		}
	}
}

func TestTelegramRichLiteralMarkerDelivery(t *testing.T) {
	for _, tc := range []struct{ text, method string }{
		{"## Intro\n\n## Example\n\n`@user ||literal||`", "sendRichMessage"},
		{"## Intro\n\n## Example\n\n[profile](https://example.com/@user)", "sendRichMessage"},
		{"## Intro\n\n## Example\n\n@user", "sendMessage"},
		{"## Intro\n\n## Example\n\n||secret||", "sendMessage"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/"+tc.method) {
					t.Errorf("method = %s, want %s", r.URL.Path, tc.method)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
			}))
			defer server.Close()
			channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: true})
			if err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", Text: tc.text}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTelegramRichSendAndSafeFallback(t *testing.T) {
	for _, tc := range []struct {
		name             string
		enabled, literal bool
		code             int
		description      string
		want             []string
		wantErr          bool
	}{
		{"default", false, false, 0, "", []string{"sendMessage"}, false},
		{"enabled", true, false, 0, "", []string{"sendRichMessage"}, false},
		{"literal", true, true, 0, "", []string{"sendMessage"}, false},
		{"unsupported", true, false, 404, "Not Found", []string{"sendRichMessage", "sendMessage"}, false},
		{"not available", true, false, 400, "Rich messages are not supported", []string{"sendRichMessage", "sendMessage"}, false},
		{"bad blocks", true, false, 400, "Bad Request: invalid blocks", []string{"sendRichMessage"}, true},
		{"forbidden", true, false, 403, "Forbidden", []string{"sendRichMessage"}, true},
		{"rate limit", true, false, 429, "Too Many Requests", []string{"sendRichMessage"}, true},
		{"server error", true, false, 500, "Internal Server Error", []string{"sendRichMessage"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				mu.Lock()
				calls = append(calls, method)
				mu.Unlock()
				var params map[string]any
				_ = json.NewDecoder(r.Body).Decode(&params)
				if params["chat_id"] != "-123" || params["message_thread_id"] != "17" || params["reply_parameters"] == nil {
					t.Error("routing/reply lost")
				}
				if method == "sendRichMessage" {
					if params["rich_message"] == nil || params["text"] != nil || params["entities"] != nil {
						t.Error("invalid rich envelope")
					}
					if tc.code != 0 {
						_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": tc.code, "description": tc.description})
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 42}})
			}))
			defer server.Close()
			channel := NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: server.URL, RichMessages: tc.enabled})
			err := channel.Send(context.Background(), OutgoingMessage{GroupID: "-123", MessageThreadID: "17", ReplyMessageID: "8", Text: "## 一\n\n**内容**\n\n## 二\n\n正文", LiteralText: tc.literal})
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("err=%v calls=%v want=%v", err, calls, tc.want)
			}
		})
	}
	if telegramRichUnsupported(errors.New("network timeout")) {
		t.Fatal("ambiguous transport error must not retry")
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

// CommonMark 的定界符规则在中文标点旁失效（「**注意：**别」）。同一文本节点内的成对标记
// 应补成原生富文本节点；跨节点的未解析标记仍整条退回 entities 路径，绝不漏出星号。
func TestTelegramRichBlocksFallBackOnUnparsedDelimiters(t *testing.T) {
	for _, tc := range []struct {
		text string
		kind string
	}{
		{"**注意：**别这样", "bold"},
		{"这是**“重点”**内容", "bold"},
		{"结论：**能用。**然后", "bold"},
		{"- **步骤一：**打开设置", "bold"},
		{"机构**备案**（可在公示平台查）", "bold"},
		{"| 项 | 值 |\n| - | - |\n| a | **“b”**c |", "bold"},
		{"用 ~~“旧的”~~新的", "strikethrough"},
		{"语气*“轻一点”*吧", "italic"},
	} {
		blocks, ok := telegramRichBlocks(tc.text)
		if !ok {
			t.Fatalf("%q should stay on rich path", tc.text)
		}
		encoded, err := json.Marshal(blocks)
		if err != nil {
			t.Fatal(err)
		}
		raw := string(encoded)
		if strings.ContainsAny(raw, "*~") || !strings.Contains(raw, `"type":"`+tc.kind+`"`) {
			t.Fatalf("%q leaked delimiters or missed %s span: %s", tc.text, tc.kind, raw)
		}
	}
	for _, text := range []string{
		"**[链接](https://example.com)：**说明",
		"~~[旧版](https://example.com)：~~新版",
	} {
		if blocks, ok := telegramRichBlocks(text); ok {
			t.Fatalf("%q should fall back on cross-node delimiters, got %#v", text, blocks)
		}
		plain, entities := telegramRichText(text, nil)
		if strings.ContainsAny(plain, "*~") || len(entities) == 0 {
			t.Fatalf("entities path must render %q, got %q %#v", text, plain, entities)
		}
	}
	for _, text := range []string{"正常**加粗**文字", "3 * 4 = 12", "`a**b`", "```\n**x\n```", "snake_case_name 不是斜体"} {
		if _, ok := telegramRichBlocks(text); !ok {
			t.Fatalf("%q should stay on rich path", text)
		}
	}
}

// 开关打开只表示允许：聊天、短回答照发 sendMessage（列表是顶格文本，单个标题是
// 加粗行，表格是等宽块），只有分了两节以上的长文和公式才换 sendRichMessage。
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
		{"| a | b |\n| - | - |\n| 1 | 2 |", "sendMessage"},
		{"> - 引用里的列表", "sendMessage"},
		{"## 一\n\n- 甲\n\n## 二\n\n| a | b |\n| - | - |\n| 1 | 2 |", "sendRichMessage"},
		{"> ## 一\n>\n> ## 二", "sendRichMessage"},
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
