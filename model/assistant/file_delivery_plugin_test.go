package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fileDeliveryUpload struct {
	method, filename, chat, topic, body string
}

func newFileDeliveryTestRuntime(t *testing.T) (*Runtime, *[]fileDeliveryUpload) {
	t.Helper()
	uploads := &[]fileDeliveryUpload{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upload := fileDeliveryUpload{method: filepath.Base(r.URL.Path)}
		if err := r.ParseMultipartForm(1 << 20); err == nil {
			defer r.MultipartForm.RemoveAll()
			if file, header, err := r.FormFile("document"); err == nil {
				data, _ := io.ReadAll(file)
				file.Close()
				upload.filename, upload.body = header.Filename, string(data)
			}
			upload.chat, upload.topic = r.FormValue("chat_id"), r.FormValue("message_thread_id")
		} else {
			var payload struct {
				Text     string           `json:"text"`
				Entities []map[string]any `json:"entities"`
			}
			raw, _ := io.ReadAll(r.Body)
			if json.Unmarshal(raw, &payload) == nil {
				upload.body = payload.Text
				for _, entity := range payload.Entities {
					if entity["type"] == "pre" {
						upload.filename = "pre:" + strings.TrimSpace(fmt.Sprint(entity["language"]))
					}
				}
			}
		}
		*uploads = append(*uploads, upload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	t.Cleanup(api.Close)
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	return r, uploads
}

func decodeFileDeliveryResult(t *testing.T, raw string) dianaFileDeliveryResult {
	t.Helper()
	var result dianaFileDeliveryResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return result
}

func TestFileDeliverySendsGeneratedFile(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77"}
	tool := newDianaFileDeliveryTool(r, event, SettingValues{}, RelationshipPolicy{})
	source := "package main\n\nfunc main() {}\n"
	raw, err := tool.Run(context.Background(), map[string]any{"filename": "main.go", "content": source})
	if err != nil {
		t.Fatal(err)
	}
	result := decodeFileDeliveryResult(t, raw)
	if !result.OK || result.Filename != "main.go" || result.Bytes != len(source) {
		t.Fatalf("unexpected result: %+v", result)
	}
	// 短代码先发一条可复制的代码块消息（Telegram 渲染成 pre），再发文件。
	if result.Preview != "sent_as_code_block" {
		t.Fatalf("short code should be previewed as a code block, got %q", result.Preview)
	}
	if len(*uploads) != 2 {
		t.Fatalf("expected code block and upload, got %+v", *uploads)
	}
	if preview := (*uploads)[0]; preview.method != "sendMessage" || preview.filename != "pre:go" || preview.body != strings.TrimRight(source, "\n") {
		t.Fatalf("unexpected code block preview: %+v", preview)
	}
	got := (*uploads)[1]
	if got.method != "sendDocument" || got.filename != "main.go" || got.body != source || got.chat != "-100123" || got.topic != "77" {
		t.Fatalf("unexpected upload: %+v", got)
	}
}

func TestFileDeliveryLongCodeKeepsImagePreview(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	tool := newDianaFileDeliveryTool(r, MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}, SettingValues{}, RelationshipPolicy{})
	source := strings.Repeat("1", fileDeliveryInlineMaxRunes+1)
	raw, err := tool.Run(context.Background(), map[string]any{"filename": "pi.txt", "content": source})
	if err != nil {
		t.Fatal(err)
	}
	// 太长的不发成文字；精简运行时没有内置浏览器，图片预览跳过，只发文件。
	if result := decodeFileDeliveryResult(t, raw); !result.OK || !strings.HasPrefix(result.Preview, "skipped") {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(*uploads) != 1 || (*uploads)[0].method != "sendDocument" {
		t.Fatalf("expected only the document: %+v", *uploads)
	}
}

func TestFileDeliveryInlineLanguage(t *testing.T) {
	cases := []struct {
		name       string
		renderHTML bool
		lang       string
		ok         bool
	}{
		{"main.go", true, "go", true},
		{"notes.txt", true, "", true},
		{"Dockerfile", true, "dockerfile", true},
		{"page.html", true, "", false},
		{"page.html", false, "html", true},
		{"logo.svg", true, "", false},
		{"README.md", true, "", false},
		{"flow.mmd", true, "", false},
	}
	for _, tc := range cases {
		lang, ok := fileDeliveryInlineLanguage(tc.name, tc.renderHTML)
		if lang != tc.lang || ok != tc.ok {
			t.Fatalf("%s render=%v: got %q %v", tc.name, tc.renderHTML, lang, ok)
		}
	}
}

func TestFileDeliveryPreviewCanBeDisabled(t *testing.T) {
	r, _ := newFileDeliveryTestRuntime(t)
	tool := newDianaFileDeliveryTool(r, MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}, SettingValues{}, RelationshipPolicy{})
	raw, err := tool.Run(context.Background(), map[string]any{"filename": "logo.svg", "content": `<svg xmlns="http://www.w3.org/2000/svg"/>`, "preview": false})
	if err != nil {
		t.Fatal(err)
	}
	if result := decodeFileDeliveryResult(t, raw); !result.OK || result.Preview != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestFileDeliveryRejectsBadInput(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}
	cases := []struct {
		name     string
		settings SettingValues
		input    map[string]any
	}{
		{"path traversal", nil, map[string]any{"filename": "../x.py", "content": "x"}},
		{"directory", nil, map[string]any{"filename": "src/x.py", "content": "x"}},
		{"hidden", nil, map[string]any{"filename": ".bashrc", "content": "x"}},
		{"no extension", nil, map[string]any{"filename": "notes", "content": "x"}},
		{"executable", nil, map[string]any{"filename": "setup.exe", "content": "x"}},
		{"empty content", nil, map[string]any{"filename": "a.txt", "content": "  "}},
		{"too large", SettingValues{fileDeliverySettingMaxFileBytes: 4}, map[string]any{"filename": "a.txt", "content": "hello"}},
		{"owner only", SettingValues{fileDeliverySettingOwnerOnly: true}, map[string]any{"filename": "a.txt", "content": "hello"}},
	}
	for _, tc := range cases {
		tool := newDianaFileDeliveryTool(r, event, tc.settings, RelationshipPolicy{})
		raw, err := tool.Run(context.Background(), tc.input)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if result := decodeFileDeliveryResult(t, raw); result.OK {
			t.Fatalf("%s: accepted: %+v", tc.name, result)
		}
	}
	if len(*uploads) != 0 {
		t.Fatalf("rejected input reached the platform: %+v", *uploads)
	}
	owner := newDianaFileDeliveryTool(r, event, SettingValues{fileDeliverySettingOwnerOnly: true}, RelationshipPolicy{Owner: true})
	raw, _ := owner.Run(context.Background(), map[string]any{"filename": "a.txt", "content": "hello"})
	if result := decodeFileDeliveryResult(t, raw); !result.OK {
		t.Fatalf("owner rejected: %+v", result)
	}
}

func TestFileDeliveryPreviewSource(t *testing.T) {
	cases := []struct {
		name, content, format, contains string
	}{
		{"a.svg", "<svg/>", renderFormatSVG, "<svg/>"},
		{"flow.mmd", "graph TD; A-->B", renderFormatMermaid, "graph TD"},
		{"README.md", "# hi", renderFormatMarkdown, "# hi"},
		{"snake.py", "print(1)", renderFormatMarkdown, "```python\nprint(1)\n```"},
		{"Dockerfile", "FROM scratch", renderFormatMarkdown, "```dockerfile"},
		{"doc.md.txt", "x", renderFormatMarkdown, "```\nx\n```"},
		{"a.bin", "x", "", ""},
	}
	for _, tc := range cases {
		format, source := fileDeliveryPreviewSource(tc.name, tc.content)
		if format != tc.format || !strings.Contains(source, tc.contains) {
			t.Fatalf("%s: got %q %q", tc.name, format, source)
		}
	}
	// 内容自带 ``` 时围栏要更长，不能被提前闭合。
	if fence := fileDeliveryCodeFence("md", "a\n```\nb"); !strings.HasPrefix(fence, "````md\n") || !strings.HasSuffix(fence, "\n````") {
		t.Fatalf("fence not escaped: %q", fence)
	}
}

func TestFileDeliveryToolAllowedForNonOwners(t *testing.T) {
	if !(RelationshipPolicy{}).allowedAgentToolNames()[dianaFileDeliveryToolName] {
		t.Fatal("send_file should be available to non-owners; owner_only is enforced by the plugin setting")
	}
	state, ok := NewDefaultPluginManager().Get(fileDeliveryPluginID)
	if !ok || !state.Enabled {
		t.Fatalf("file delivery plugin should be registered and enabled by default: %+v", state)
	}
}

func TestFileDeliveryResolvesTelegramTransportWithoutEventPlatform(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "multi"}[multi], func(t *testing.T) {
			r, uploads := newFileDeliveryTestRuntime(t)
			event := MessageEvent{Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77"}
			if multi {
				r.channel = NewMultiChannel([]ChannelBinding{{ProfileID: "tg", Platform: PlatformTelegram, Channel: r.channel}})
				event.ProfileID = "tg"
			}
			tool := newDianaFileDeliveryTool(r, event, SettingValues{}, RelationshipPolicy{})
			const content = "# 中文文件\n\n完整内容 😀\n"
			raw, err := tool.Run(context.Background(), map[string]any{"filename": "说明.md", "content": content, "preview": false})
			if err != nil {
				t.Fatal(err)
			}
			if result := decodeFileDeliveryResult(t, raw); !result.OK {
				t.Fatalf("delivery failed: %+v", result)
			}
			if len(*uploads) != 1 {
				t.Fatalf("expected one upload: %+v", *uploads)
			}
			got := (*uploads)[0]
			if got.method != "sendDocument" || got.filename != "说明.md" || got.body != content || got.chat != event.GroupID || got.topic != "77" {
				t.Fatalf("wrong upload: %+v", got)
			}
		})
	}
}

// paths 把几个文本文件按顺序接成一个发出，分段写出来的长产出不用让模型重抄全文。
func TestFileDeliveryJoinsPathsInOrder(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	r, uploads := newFileDeliveryTestRuntime(t)
	dir := filepath.Join(AgentWorkspaceDir(), "outputs", "job")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"01.md": "# 第一部分\n正文一\n\n", "02.md": "# 第二部分\n正文二\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}
	tool := newDianaFileDeliveryTool(r, event, SettingValues{}, RelationshipPolicy{Owner: true})
	raw, err := tool.Run(context.Background(), map[string]any{"filename": "all.md", "paths": []any{"outputs/job/01.md", "outputs/job/02.md"}, "preview": false})
	if err != nil {
		t.Fatal(err)
	}
	if result := decodeFileDeliveryResult(t, raw); !result.OK {
		t.Fatalf("result: %+v", result)
	}
	if len(*uploads) != 1 || (*uploads)[0].body != "# 第一部分\n正文一\n\n# 第二部分\n正文二\n" {
		t.Fatalf("uploads: %+v", *uploads)
	}
	raw, _ = tool.Run(context.Background(), map[string]any{"filename": "all.md", "paths": []any{"outputs/job/01.md"}, "content": "x"})
	if result := decodeFileDeliveryResult(t, raw); result.OK || !strings.Contains(result.Message, "只能提供一个") {
		t.Fatalf("mixed sources accepted: %+v", result)
	}
}
