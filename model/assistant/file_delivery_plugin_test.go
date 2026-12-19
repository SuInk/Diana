package assistant

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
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

// sendFilesForTest 按 send(files) 的写法发文件：解析、校验、投递三步和真实收尾一样。
func sendFilesForTest(t *testing.T, r *Runtime, event MessageEvent, owner bool, items ...map[string]any) error {
	t.Helper()
	raw := make([]any, 0, len(items))
	for _, item := range items {
		raw = append(raw, item)
	}
	files := agent.FinalizeFilesFromInput(map[string]any{"files": raw})
	if len(files) != len(items) {
		return errNoSendFiles
	}
	prepared, err := r.prepareFinalizeFiles(t.Context(), event, owner, files)
	if err != nil {
		return err
	}
	return r.deliverPreparedFinalizeFiles(t.Context(), event, prepared)
}

var errNoSendFiles = errors.New("files 里有一项没有来源")

// content 打包成文件发出；精简运行时没有内置浏览器，预览跳过、文件照发。
func TestSendFilesContentDelivered(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77"}
	source := "package main\n\nfunc main() {}\n"
	if err := sendFilesForTest(t, r, event, false, map[string]any{"filename": "main.go", "content": source}); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 {
		t.Fatalf("expected one upload, got %d", len(*uploads))
	}
	got := (*uploads)[0]
	if got.method != "sendDocument" || got.filename != "main.go" || got.body != source || got.chat != "-100123" || got.topic != "77" {
		t.Fatalf("unexpected upload: %+v", got)
	}
}

func TestSendFilesComposedRejectsBadInput(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}
	for name, item := range map[string]map[string]any{
		"path traversal": {"filename": "../x.py", "content": "x"},
		"directory":      {"filename": "src/x.py", "content": "x"},
		"hidden":         {"filename": ".bashrc", "content": "x"},
		"no extension":   {"filename": "notes", "content": "x"},
		"no filename":    {"content": "x"},
		"executable":     {"filename": "setup.exe", "content": "x"},
		"empty content":  {"filename": "a.txt", "content": "  "},
		"mixed sources":  {"filename": "a.txt", "content": "x", "path": "outputs/a.txt"},
		"markdown no id": {"as": "markdown", "content": "x"},
	} {
		if err := sendFilesForTest(t, r, event, false, item); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	if len(*uploads) != 0 {
		t.Fatalf("rejected input reached the platform: %+v", *uploads)
	}
	if _, _, err := r.prepareComposedFile(t.Context(), event, false, agent.FinalizeFile{Filename: "a.txt", Content: "hello"}, 4); err == nil {
		t.Fatal("over the size limit accepted")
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

func TestSendFilesResolvesTelegramTransportWithoutEventPlatform(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "multi"}[multi], func(t *testing.T) {
			r, uploads := newFileDeliveryTestRuntime(t)
			event := MessageEvent{Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77"}
			if multi {
				r.channel = NewMultiChannel([]ChannelBinding{{ProfileID: "tg", Platform: PlatformTelegram, Channel: r.channel}})
				event.ProfileID = "tg"
			}
			const content = "# 中文文件\n\n完整内容 😀\n"
			if err := sendFilesForTest(t, r, event, false, map[string]any{"filename": "说明.md", "content": content, "preview": false}); err != nil {
				t.Fatal(err)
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
func TestSendFilesJoinsPathsInOrder(t *testing.T) {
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
	if err := sendFilesForTest(t, r, event, true, map[string]any{"filename": "all.md", "paths": []any{"outputs/job/01.md", "outputs/job/02.md"}, "preview": false}); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 || (*uploads)[0].body != "# 第一部分\n正文一\n\n# 第二部分\n正文二\n" {
		t.Fatalf("uploads: %+v", *uploads)
	}
}

// as=markdown 把聊天里的文本附件转成 .md 发出，内容按原文、不进模型。
func TestSendFilesChatDocumentAsMarkdown(t *testing.T) {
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
	if err := sendFilesForTest(t, r, event, false, map[string]any{"message_id": "42", "as": "markdown", "preview": false}); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 || (*uploads)[0].body != content || (*uploads)[0].filename != "attachment.md" {
		t.Fatalf("交付文本失败: %+v", *uploads)
	}
	for _, item := range []map[string]any{
		{"message_id": "42", "as": "markdown", "filename": "demo.html"},
		{"message_id": "42", "as": "markdown", "media_index": float64(2)},
		{"message_id": "44", "as": "markdown"},
	} {
		if err := sendFilesForTest(t, r, event, false, item); err == nil || len(*uploads) != 1 {
			t.Fatalf("无效来源不应发送: %v", item)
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
	tool := &fileDeliverySource{runtime: r, event: event, owner: true}
	data, err := tool.chatDocument(ctx, input, 1024)
	if err != nil || string(data) != "目标群文本" {
		t.Fatalf("目标会话文本未读取: %s %v", data, err)
	}
	if _, err := (&fileDeliverySource{runtime: r, event: qqGroupEvent("50002")}).chatDocument(ctx, input, 1024); err == nil {
		t.Fatal("不允许普通成员跨机器人交付")
	}
	input["group_id"] = "-1002"
	if _, err := tool.chatDocument(ctx, input, 1024); err == nil {
		t.Fatal("不允许回退到同号消息")
	}
}

func TestSendFilesChatDocumentSinglePreview(t *testing.T) {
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
	if err := sendFilesForTest(t, r, event, false, map[string]any{"message_id": "42", "as": "markdown", "preview": true}); err != nil || len(*uploads) != 2 {
		t.Fatalf("单张预览交付失败，共 %d 次上传: %v", len(*uploads), err)
	}
	if (*uploads)[0].method != "sendPhoto" {
		t.Fatalf("预览应为图片，得到 %s", (*uploads)[0].method)
	}
	if last := (*uploads)[1]; last.method != "sendDocument" || last.body != content {
		t.Fatal("MD 交付缺内容")
	}
}
