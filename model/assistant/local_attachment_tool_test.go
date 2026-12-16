package assistant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 三个文件入口都经过真实 Runtime 和 QQ 适配器，仅开放平台请求由测试服务接收。
func TestQQOfficialFileDeliveryTools(t *testing.T) {
	for _, group := range []bool{true, false} {
		for _, entry := range []string{"send_attachment", "send_file", "mcp_media", "near_limit"} {
			t.Run(fmt.Sprintf("group=%t/%s", group, entry), func(t *testing.T) {
				t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
				api := newQQFakeAPI(t)
				r := NewRuntime(BotConfig{Platform: PlatformQQOfficial}, api.channel(), NewPluginManager(), nil, nil, nil, nil)
				// 不填 event.Platform 也要能按实际通道能力发送。
				event := MessageEvent{Kind: EventKindPrivate, UserID: "U", MessageID: "trigger"}
				prefix := "/v2/users/U"
				if group {
					event.Kind, event.GroupID = EventKindGroup, "G"
					prefix = "/v2/groups/G"
				}
				name, data := "notes.md", []byte("# 文件\n原始内容")
				var result string
				var err error
				switch entry {
				case "send_attachment", "near_limit":
					if entry == "near_limit" {
						data = bytes.Repeat([]byte("x"), localAttachmentMaxBytes-1)
					}
					root := AgentWorkspaceDir()
					if err := os.MkdirAll(root, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
						t.Fatal(err)
					}
					var prepared preparedFinalizeFiles
					prepared, err = r.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{{Path: name, As: "document"}})
					if err == nil {
						err = r.deliverPreparedFinalizeFiles(context.Background(), event, prepared)
					}
				case "send_file":
					name = "main.go"
					tool := newDianaFileDeliveryTool(r, event, SettingValues{}, RelationshipPolicy{Owner: true})
					result, err = tool.Run(context.Background(), map[string]any{"filename": name, "content": string(data), "preview": false})
				case "mcp_media":
					media := agent.MCPMedia{Kind: agent.MCPMediaAudio, MIMEType: "audio/wav", Data: data}
					id, storeErr := agent.StoreMCPMedia(media)
					if storeErr != nil {
						t.Fatal(storeErr)
					}
					media, _ = agent.LookupMCPMedia(id)
					name = mcpMediaFileName(media)
					result, err = newDianaMCPMediaTool(r, event).Run(context.Background(), map[string]any{"media_id": id})
				}
				if err != nil {
					t.Fatal(err)
				}
				if entry == "send_file" && !decodeFileDeliveryResult(t, result).OK {
					t.Fatalf("send_file failed: %s", result)
				}
				if !bytes.Equal(api.put, data) || len(api.prepares) != 1 || len(api.messages) != 1 {
					t.Fatalf("uploaded %d/%d bytes, prepares=%d, messages=%d", len(api.put), len(data), len(api.prepares), len(api.messages))
				}
				if prepare := api.prepares[0]; prepare["file_type"] != float64(4) || prepare["file_name"] != name {
					t.Fatalf("prepare = %#v", prepare)
				}
				for _, path := range api.paths {
					if path != "PUT /put/1" && !strings.HasPrefix(path, "POST "+prefix+"/") {
						t.Fatalf("wrong transport: %v", api.paths)
					}
				}
				if sent := api.messages[0]; sent["msg_type"] != float64(7) || sent["msg_id"] != "trigger" {
					t.Fatalf("message = %#v", sent)
				}
			})
		}
	}
}

// sentFileSegments 取出只带一个文件段的消息里的文件段：文件统一走 send 发出。
func sentFileSegments(messages []OutgoingMessage) []MessageSegment {
	var files []MessageSegment
	for _, msg := range messages {
		if len(msg.Segments) == 1 && msg.Segments[0].Type == "file" {
			files = append(files, msg.Segments[0])
		}
	}
	return files
}

func TestFileAttachmentOneBotSendsFileSegment(t *testing.T) {
	for _, group := range []bool{true, false} {
		t.Run(fmt.Sprintf("group=%t", group), func(t *testing.T) {
			channel := &recordingChannel{}
			r := NewRuntime(BotConfig{Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, nil)
			event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindPrivate, UserID: "10001"}
			if group {
				event.Kind, event.GroupID = EventKindGroup, "10001"
			}
			if err := r.sendFileAttachment(context.Background(), event, "notes.md", []byte("hello")); err != nil {
				t.Fatal(err)
			}
			sent := channel.sentSnapshot()
			files := sentFileSegments(sent)
			if len(sent) != 1 || len(files) != 1 || files[0].Data["name"] != "notes.md" || len(channel.callsSnapshot()) != 0 {
				t.Fatalf("sent=%#v calls=%#v", sent, channel.callsSnapshot())
			}
			if group && sent[0].GroupID != "10001" || !group && sent[0].UserID != "10001" {
				t.Fatalf("wrong target: %#v", sent[0])
			}
			if _, err := os.Stat(files[0].Data["file"]); !os.IsNotExist(err) {
				t.Fatalf("attachment snapshot was not cleaned up: %v", err)
			}
		})
	}
}

type fileDeliveryAuditStore struct {
	*memoryInboundEventStore
	mu     sync.Mutex
	stages []OutboundDeliveryStage
}

func (s *fileDeliveryAuditStore) RecordInboundEventDelivery(_ context.Context, _ MessageEvent, stage OutboundDeliveryStage, _ string, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages = append(s.stages, stage)
	return nil
}

func (s *fileDeliveryAuditStore) RecordInboundEventSelfEcho(context.Context, MessageEvent, time.Time) error {
	return nil
}

// 文件统一走 send，投递记录和消息历史和普通消息一样记：12-09 生产上群文件发出去
// 了，WebUI 的投递记录里没有，模型下一轮也读不到自己发过文件。
func TestFileAttachmentRecordsDeliveryAndHistory(t *testing.T) {
	channel := &recordingChannel{}
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	store := &fileDeliveryAuditStore{memoryInboundEventStore: newMemoryInboundEventStore()}
	r.SetInboundEventStore(store)
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10001", UserID: "10002", SelfID: "42", MessageID: "m1"}
	r.remember(event)

	if err := r.sendFileAttachment(context.Background(), event, "paper.pdf", []byte("%PDF-1.5")); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	stages := append([]OutboundDeliveryStage(nil), store.stages...)
	store.mu.Unlock()
	want := []OutboundDeliveryStage{OutboundDeliveryGenerated, OutboundDeliverySendAttempted, OutboundDeliveryAcknowledged}
	if fmt.Sprint(stages) != fmt.Sprint(want) {
		t.Fatalf("delivery stages = %v, want %v", stages, want)
	}
	history := r.contextHistory(event)
	if len(history) != 2 || !history[1].Outbound || PlainText(history[1].Segments) != "[文件:paper.pdf]" {
		t.Fatalf("history = %#v", history)
	}
}

func TestFileAttachmentFailureRecordsFailedDelivery(t *testing.T) {
	channel := &recordingChannel{sendErr: errors.New("upload rejected")}
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	store := &fileDeliveryAuditStore{memoryInboundEventStore: newMemoryInboundEventStore()}
	r.SetInboundEventStore(store)
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "10001", UserID: "10002", SelfID: "42", MessageID: "m1"}
	r.remember(event)

	if err := r.sendFileAttachment(context.Background(), event, "paper.pdf", []byte("%PDF-1.5")); err == nil {
		t.Fatal("expected upload error")
	}
	store.mu.Lock()
	stages := append([]OutboundDeliveryStage(nil), store.stages...)
	store.mu.Unlock()
	if len(stages) == 0 || stages[len(stages)-1] != OutboundDeliveryFailed {
		t.Fatalf("delivery stages = %v", stages)
	}
	if history := r.contextHistory(event); len(history) != 1 {
		t.Fatalf("failed upload entered history: %#v", history)
	}
}

func TestFileAttachmentRejectsUnsupportedPlatform(t *testing.T) {
	channel := &scriptedChannel{}
	r := NewRuntime(BotConfig{Platform: "example-platform"}, channel, NewPluginManager(), nil, nil, nil, nil)
	err := r.sendFileAttachment(context.Background(), MessageEvent{Platform: "example-platform"}, "notes.md", []byte("hello"))
	if err == nil || !strings.Contains(err.Error(), "file attachment sending is unavailable") {
		t.Fatalf("error = %v", err)
	}
	if len(channel.sent) != 0 || len(channel.apiCalls) != 0 {
		t.Fatal("unsupported platform tried to send the file")
	}
}

func TestQQOfficialLocalAttachmentSizeLimit(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "large.zip")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, outboundFileMaxBytes(PlatformQQOfficial)+1); err != nil {
		t.Fatal(err)
	}
	api := newQQFakeAPI(t)
	r := NewRuntime(BotConfig{Platform: PlatformQQOfficial}, api.channel(), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "U"}
	if _, err := r.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{{Path: "large.zip", As: "document"}}); err == nil {
		t.Fatal("oversized local attachment accepted")
	}
	if len(api.paths) != 0 {
		t.Fatalf("oversized attachment reached QQ API: %v", api.paths)
	}
}

func TestLocalAttachmentViewAndDocumentUpload(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "photo.png"), img.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := agent.NewDefaultToolRegistry(agent.Config{WorkDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	readTool, ok := reg.Get("read")
	if !ok {
		t.Fatal("read tool missing")
	}
	reader := readTool.(agent.ToolResultPartsTool)
	ctx := context.Background()
	if _, err := readTool.Run(ctx, map[string]any{"path": "photo.png"}); err != nil {
		t.Fatal(err)
	}
	if len(reader.ToolResultParts("")) != 1 {
		t.Fatal("missing visual attachment")
	}
	if _, err := readTool.Run(ctx, map[string]any{"path": "missing.png"}); err == nil {
		t.Fatal("missing file accepted")
	}
	if len(reader.ToolResultParts("")) != 0 {
		t.Fatal("stale image after failure")
	}
	var received []byte
	var filename, chat, topic, method string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			http.Error(w, "invalid", 400)
			return
		}
		defer r.MultipartForm.RemoveAll()
		file, header, err := r.FormFile("document")
		if err != nil {
			t.Error(err)
			http.Error(w, "no document", 400)
			return
		}
		defer file.Close()
		received, _ = io.ReadAll(file)
		filename = header.Filename
		chat, topic, method = r.FormValue("chat_id"), r.FormValue("message_thread_id"), filepath.Base(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77"}
	prepared, err := r.prepareFinalizeFiles(ctx, event, true, []agent.FinalizeFile{{Path: "photo.png", As: "document"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.deliverPreparedFinalizeFiles(ctx, event, prepared); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received, img.Bytes()) || filename != "photo.png" || chat != "-100123" || topic != "77" || method != "sendDocument" {
		t.Fatalf("unexpected upload: %s %s %s %s bytes=%d", method, filename, chat, topic, len(received))
	}
}

func TestLocalAttachmentRejectsUnsupportedTypes(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("evil.exe", "MZ")
	write("notes.txt", "hello")
	write("chart.svg", `<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"></svg>`)

	var r *Runtime
	ctx := context.Background()
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123"}
	if _, err := r.prepareFinalizeFiles(ctx, event, true, []agent.FinalizeFile{{Path: "evil.exe", As: "document"}}); err == nil {
		t.Fatal("executable accepted as file attachment")
	}
	if _, err := r.prepareFinalizeFiles(ctx, event, true, []agent.FinalizeFile{{Path: "missing.exe", As: "document"}}); err == nil {
		t.Fatal("missing executable accepted")
	}
	if _, err := r.prepareFinalizeFiles(ctx, event, true, []agent.FinalizeFile{{Path: "notes.txt", As: "photo"}}); err == nil {
		t.Fatal("text file accepted as image")
	}
	if _, err := r.prepareFinalizeFiles(ctx, event, true, []agent.FinalizeFile{{Path: "chart.svg", As: "photo"}}); err == nil {
		t.Fatal("svg without runtime accepted")
	}
}

func TestLocalAttachmentSVGImageModeNeedsCoreBrowser(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "chart.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"></svg>`), 0600); err != nil {
		t.Fatal(err)
	}
	apiCalls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123"}
	_, err := r.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{{Path: "chart.svg", As: "photo"}})
	if err == nil {
		t.Fatal("svg image send without core browser accepted")
	}
	if !strings.Contains(err.Error(), `as="document"`) {
		t.Fatalf("error should point to as=\"document\", got: %v", err)
	}
	if apiCalls != 0 {
		t.Fatalf("unexpected api calls: %d", apiCalls)
	}
}

func TestLocalAttachmentUncommonFileTypeUploads(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	// MIDI 不在常见类型里，过去被白名单拦下、逼模型打 zip；现在只拦可执行文件。
	content := []byte("MThd\x00\x00\x00\x06\x00\x01\x00\x05\x01\xe0")
	if err := os.WriteFile(filepath.Join(root, "song.mid"), content, 0600); err != nil {
		t.Fatal(err)
	}
	var received []byte
	var filename, method string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			http.Error(w, "invalid", 400)
			return
		}
		defer r.MultipartForm.RemoveAll()
		file, header, err := r.FormFile("document")
		if err != nil {
			t.Error(err)
			http.Error(w, "no document", 400)
			return
		}
		defer file.Close()
		received, _ = io.ReadAll(file)
		filename = header.Filename
		method = filepath.Base(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123"}
	prepared, err := r.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{{Path: "song.mid"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.deliverPreparedFinalizeFiles(context.Background(), event, prepared); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received, content) || filename != "song.mid" || method != "sendDocument" {
		t.Fatalf("unexpected upload: %s %s bytes=%d", method, filename, len(received))
	}
}

func TestLocalAttachmentToolsRemainOwnerOnly(t *testing.T) {
	allowed := (RelationshipPolicy{}).allowedAgentToolNames()
	if allowed["read"] || allowed["send_attachment"] {
		t.Fatal("local tools exposed to group members")
	}
}
