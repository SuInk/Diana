package assistant

import (
	"context"
	"encoding/json"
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
	// 这个精简测试运行时没有初始化内置浏览器服务，预览应跳过但文件照发。
	if !strings.HasPrefix(result.Preview, "skipped") {
		t.Fatalf("preview should be skipped without core browser, got %q", result.Preview)
	}
	if len(*uploads) != 1 {
		t.Fatalf("expected one upload, got %d", len(*uploads))
	}
	got := (*uploads)[0]
	if got.method != "sendDocument" || got.filename != "main.go" || got.body != source || got.chat != "-100123" || got.topic != "77" {
		t.Fatalf("unexpected upload: %+v", got)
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

func TestFileDeliveryChatDocumentByID(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "10002", MessageID: "42"}
	content := "周四开会\n\n<script>不要执行</script>"
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	event.Segments = []MessageSegment{{Type: "file", Data: map[string]string{"name": "note.txt", "cached_file": path}}}
	r.remember(event)
	event.Segments = nil
	event.MessageID = "43"
	tool := newDianaFileDeliveryTool(r, event, SettingValues{}, RelationshipPolicy{})
	raw, err := tool.Run(t.Context(), map[string]any{"message_id": "42", "preview": false})
	if err != nil || !decodeFileDeliveryResult(t, raw).OK || strings.Contains(raw, "周四") || len(*uploads) != 1 || (*uploads)[0].body != content || (*uploads)[0].filename != "attachment.md" {
		t.Fatalf("交付文本失败: %s %v %+v", raw, err, *uploads)
	}
	for _, input := range []map[string]any{
		{"message_id": "42", "content": "混入正文"}, {"message_id": "42", "filename": "demo.html"}, {"message_id": "42", "group_id": "-1002"}, {"message_id": "42", "file_index": 2}, {"message_id": "44"},
	} {
		out, err := tool.Run(t.Context(), input)
		if err == nil && decodeFileDeliveryResult(t, out).OK || len(*uploads) != 1 {
			t.Fatalf("无效来源不应发送: %v %s", input, out)
		}
	}
	long := chatDocumentPage(strings.Repeat("中", 900) + "不应进入预览")
	if strings.Contains(long, "不应进入预览") || !strings.Contains(long, "全文见 MD") {
		t.Fatal("长文应只展示开头")
	}
	page := chatDocumentPage(content)
	if strings.Contains(page, "<script>不要执行") || !strings.Contains(page, "&lt;script&gt;不要执行") || strings.Contains(page, "window.paginate") {
		t.Fatal("附件未按纯文本转义")
	}
}

func TestFileDeliveryChatDocumentCrossBot(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	ctx := t.Context()
	event := qqGroupEvent("owner")
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("目标群文本"), 0600); err != nil {
		t.Fatal(err)
	}
	tg := MessageEvent{ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "31415", MessageID: "42", Time: 100, Segments: []MessageSegment{{Type: "file", Data: map[string]string{"name": "note.txt", "cached_file": path}}}}
	r.remember(tg)
	current := event
	current.MessageID = "42"
	current.Segments = []MessageSegment{{Type: "file", Data: map[string]string{"name": "missing.txt"}}}
	r.remember(current)
	input := map[string]any{"message_id": "42", "profile_id": "tg", "group_id": "-1001"}
	tool := newDianaFileDeliveryTool(r, event, nil, RelationshipPolicy{Owner: true})
	data, err := tool.chatDocument(ctx, input, 1024)
	if err != nil || string(data) != "目标群文本" {
		t.Fatalf("目标会话文本未读取: %s %v", data, err)
	}
	if _, err := newDianaFileDeliveryTool(r, qqGroupEvent("50002"), nil, RelationshipPolicy{}).chatDocument(ctx, input, 1024); err == nil {
		t.Fatal("不允许普通成员跨机器人交付")
	}
	input["group_id"] = "-1002"
	if _, err := tool.chatDocument(ctx, input, 1024); err == nil {
		t.Fatal("不允许回退到同号消息")
	}
}

func TestFileDeliveryChatDocumentSinglePreview(t *testing.T) {
	if os.Getenv("DIANA_TEST_REAL_BROWSER") != "1" {
		t.Skip("requires local Chrome")
	}
	content := strings.Repeat("Document sample line 1234\n", 105)
	r, uploads := newFileDeliveryTestRuntime(t)
	r.plugins.builtInBrowser = true
	path := filepath.Join(t.TempDir(), "long.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "10002", MessageID: "42", Segments: []MessageSegment{{Type: "file", Data: map[string]string{"name": "long.txt", "cached_file": path}}}}
	r.remember(event)
	event.MessageID = "43"
	event.Segments = nil
	tool := newDianaFileDeliveryTool(r, event, nil, RelationshipPolicy{})
	out, err := tool.Run(t.Context(), map[string]any{"message_id": "42", "preview": true})
	if err != nil || len(*uploads) != 2 || !strings.Contains(out, "sent") || strings.Contains(out, "Document sample") {
		t.Fatalf("单张预览交付失败，共 %d 次上传: %s %v", len(*uploads), out, err)
	}
	for _, upload := range (*uploads)[:len(*uploads)-1] {
		if upload.method != "sendPhoto" {
			t.Fatalf("预览应为图片，得到 %s", upload.method)
		}
	}
	if last := (*uploads)[len(*uploads)-1]; last.method != "sendDocument" || last.body != content {
		t.Fatal("MD 交付缺内容")
	}
}
