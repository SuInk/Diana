package assistant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestToolTextSourceWorkspaceBoundaries(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"page.html": "<p>hello</p>", ".mcp.json": "secret", "binary": string([]byte{0xff})} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.html")
	if err := os.WriteFile(outside, []byte("<p>outside</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".mcp.json"), filepath.Join(root, "alias.html")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		owner bool
		input map[string]any
		limit int64
		ok    bool
	}{
		{"inline member", false, map[string]any{"content": "<p>hello</p>"}, 100, true},
		{"owner file", true, map[string]any{"path": "page.html"}, 100, true},
		{"absolute workspace path", true, map[string]any{"path": filepath.Join(root, "page.html")}, 100, true},
		{"member denied", false, map[string]any{"path": "page.html"}, 100, false},
		{"ambiguous", true, map[string]any{"path": "page.html", "content": "<p>other</p>"}, 100, false},
		{"credential", true, map[string]any{"path": ".mcp.json"}, 100, false},
		{"credential alias", true, map[string]any{"path": "alias.html"}, 100, false},
		{"outside", true, map[string]any{"path": outside}, 100, false},
		{"symlink escape", true, map[string]any{"path": "escape.html"}, 100, false},
		{"traversal", true, map[string]any{"path": "../app.db"}, 100, false},
		{"missing", true, map[string]any{"path": "missing.html"}, 100, false},
		{"directory", true, map[string]any{"path": "."}, 100, false},
		{"too large", true, map[string]any{"path": "page.html"}, 4, false},
		{"inline too large", false, map[string]any{"content": "<p>hello</p>"}, 4, false},
		{"inline unlimited", false, map[string]any{"content": "<p>hello</p>"}, 0, true},
		{"file unlimited", true, map[string]any{"path": "page.html"}, 0, true},
		{"binary", true, map[string]any{"path": "binary"}, 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := toolTextSource(nil, MessageEvent{}, tc.owner, tc.input, tc.limit)
			if (err == nil) != tc.ok {
				t.Fatalf("got %q, %v; want success=%v", got, err, tc.ok)
			}
			if tc.ok && got != "<p>hello</p>" {
				t.Fatalf("content changed: %q", got)
			}
		})
	}
}

// 上限为 0 表示不限：按原路径发和把几个文件接成一个，都和单个来源一样对待。
func TestFileDeliverySourcesTreatZeroLimitAsUnlimited(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"a.md": "first", "b.md": "second"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := &fileDeliverySource{owner: true}
	paths := map[string]any{"paths": []any{"a.md", "b.md"}}
	for _, tc := range []struct {
		limit int64
		ok    bool
	}{{0, true}, {100, true}, {4, false}} {
		if path, ok, err := localWorkspaceFilePath(nil, MessageEvent{}, true, "a.md", tc.limit); ok != tc.ok || (err == nil) != tc.ok {
			t.Errorf("limit %d: path=%q ok=%v err=%v", tc.limit, path, ok, err)
		}
		if data, err := source.source(paths, tc.limit); (err == nil) != tc.ok || tc.ok && string(data) != "first\n\nsecond" {
			t.Errorf("limit %d: joined=%q err=%v", tc.limit, data, err)
		}
	}
	// 每个文件都没超、接起来超了，仍按上限拒绝。
	if _, err := source.source(paths, 8); err == nil {
		t.Error("joined size limit ignored")
	}
}

func TestFileDeliverySendsWorkspaceTextWithoutTruncation(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	if err := os.MkdirAll(AgentWorkspaceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	source := "<!doctype html><html><body>" + strings.Repeat("<p>line</p>\n", 1268) + "</body></html>"
	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), "page.html"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	r, uploads := newFileDeliveryTestRuntime(t)
	if err := sendFilesForTest(t, r, MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}, true, map[string]any{"path": "page.html", "as": "document"}); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 || (*uploads)[0].body != source {
		t.Fatal("file was truncated or not sent")
	}
	media := newDianaRenderTool(nil, MessageEvent{}).withMedia(nil, RelationshipPolicy{Owner: true})
	spec, err := media.parse(map[string]any{"format": "html", "path": "page.html"})
	if err != nil || spec.content != source {
		t.Fatalf("render source mismatch: %v", err)
	}
}

// 二进制文件（比如模型生成的 MIDI）走 path 原样交付，不再要求打 zip；预览跳过。
func TestFileDeliverySendsWorkspaceBinary(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	if err := os.MkdirAll(AgentWorkspaceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	source := "MThd\x00\x00\x00\x06\x00\x01\x00\x05\x01\xe0MTrk\xff\x2f\x00"
	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), "song.mid"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	r, uploads := newFileDeliveryTestRuntime(t)
	if err := sendFilesForTest(t, r, MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "1"}, true, map[string]any{"path": "song.mid"}); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 || (*uploads)[0].body != source {
		t.Fatal("binary file changed or not sent")
	}
}

// Optional replay of the actual production HTML; no platform delivery occurs.
func TestRenderMediaProductionFileReplay(t *testing.T) {
	path := os.Getenv("DIANA_RENDER_REPLAY_HTML")
	if path == "" {
		t.Skip("set DIANA_RENDER_REPLAY_HTML to replay a production HTML file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	if err := os.MkdirAll(AgentWorkspaceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), "page.html"), data, 0600); err != nil {
		t.Fatal(err)
	}
	tool := newDianaRenderTool(nil, MessageEvent{}).withMedia(nil, RelationshipPolicy{Owner: true})
	spec, err := tool.parse(map[string]any{"format": "html", "path": "page.html"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := buildRenderMediaRequest(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	png, size, err := agent.CaptureHTMLStill(context.Background(), req, renderMediaStillAt)
	if err != nil {
		t.Fatal(err)
	}
	if output := os.Getenv("DIANA_RENDER_REPLAY_PNG"); output != "" {
		if err := os.WriteFile(output, png, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("rendered production HTML: input=%d output=%d size=%+v", len(data), len(png), size)
}

// 用真实 Runner 检查 send(files) 能交付本轮草稿：draft_id 在收尾时展开成正文，默认不附图。
func TestSendFilesDeliversDraftWithinRun(t *testing.T) {
	r, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "10002"}
	const body = "  标题\n\n正文\n"
	var id string
	client := llmClientFunc(func(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{Name: agent.FinalizeToolName, ID: "send-1", Arguments: map[string]any{
			"messages": []any{"发你了"},
			"files":    []any{map[string]any{"filename": "report.md", "draft_id": id}},
		}}}}, nil
	})
	runner, err := agent.NewRunner(client, agent.Config{MaxSteps: 3, FinalizeFilesEnabled: true}, agent.NewToolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	req := agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "请发文件"}}}
	req.Hooks.PrepareRequest = func(ctx context.Context, request llm.GenerateRequest) (llm.GenerateRequest, error) {
		if id == "" {
			id = agent.SaveTextDraft(ctx, map[string]any{"content": body})
		}
		return request, nil
	}
	ctx, holder := withFinalizeFiles(t.Context())
	r.reviewReplyFiles(&req.Hooks, event, false, holder)
	resp, err := runner.Run(ctx, req)
	if err != nil || resp.Text != "发你了" {
		t.Fatalf("run: %+v %v", resp, err)
	}
	if err := r.deliverPreparedFinalizeFiles(t.Context(), event, holder.prepared); err != nil {
		t.Fatal(err)
	}
	if len(*uploads) != 1 || (*uploads)[0].method != "sendDocument" || (*uploads)[0].body != body {
		t.Fatalf("uploads=%+v", *uploads)
	}
}

func TestDeliveryFailureReachesAgent(t *testing.T) {
	rt, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "10002"}
	for _, tc := range []struct {
		tool agent.Tool
		args map[string]any
	}{
		{newDianaRenderTool(rt, event), map[string]any{"format": "markdown", "preview": true}},
		{newDianaRenderTool(rt, event).withMedia(nil, RelationshipPolicy{}), map[string]any{"format": "html", "preview": true}},
	} {
		t.Run(tc.tool.Name(), func(t *testing.T) {
			want := "content"
			if tc.tool.Name() == dianaRenderToolName {
				want = "source"
			}
			var sawFailure bool
			client := llmClientFunc(func(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
				for _, msg := range req.Messages {
					if msg.Role == llm.RoleTool {
						sawFailure = msg.ToolError && strings.Contains(msg.Content, want)
						return &llm.GenerateResponse{Text: "没有交付"}, nil
					}
				}
				return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{Name: tc.tool.Name(), ID: "bad-input", Arguments: tc.args}}}, nil
			})
			runner, err := agent.NewRunner(client, agent.Config{MaxSteps: 2, PlainTextReplyMode: true}, agent.NewToolRegistry(tc.tool))
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			got, err := runner.Run(t.Context(), agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "制作文档"}}})
			if err != nil || !sawFailure || len(got.Steps) != 1 || !strings.Contains(got.Steps[0].Error, want) || len(*uploads) != 0 {
				t.Fatalf("failure not reported: %+v %v", got, err)
			}
		})
	}
}

func TestRenderSourceDispatch(t *testing.T) {
	rt, uploads := newFileDeliveryTestRuntime(t)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "10002"}
	tool := newDianaRenderTool(rt, event).withMedia(nil, RelationshipPolicy{})
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"legacy content", map[string]any{"content": "<p>example</p>"}, "网页渲染"},
		{"legacy path", map[string]any{"path": "sample.html"}, "本群"},
		{"legacy conflict", map[string]any{"content": "<p>x</p>", "path": "sample.html"}, "参数"},
		{"do not guess path", map[string]any{"source": "sample.html"}, "HTML 正文"},
		{"new path", map[string]any{"source_type": "path", "source": "sample.html"}, "本群"},
		{"empty source", map[string]any{"source": ""}, "source"},
		{"mixed input", map[string]any{"source": "<p>example</p>", "content": "other"}, "参数"},
		{"draft", map[string]any{"source_type": "draft_id"}, "网页渲染"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.args["format"] = "html"
			client := llmClientFunc(func(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						return &llm.GenerateResponse{Text: "停止"}, nil
					}
				}
				if tc.name == "draft" {
					tc.args["source"] = agent.SaveTextDraft(ctx, map[string]any{"content": "<p>text</p>"})
				}
				return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{Name: "render", ID: "a", Arguments: tc.args}}}, nil
			})
			runner, err := agent.NewRunner(client, agent.Config{PlainTextReplyMode: true, MaxSteps: 2}, agent.NewToolRegistry(tool))
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			got, err := runner.Run(t.Context(), agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "画图"}}})
			if err != nil || len(got.Steps) != 1 || !strings.Contains(got.Steps[0].Error, tc.want) || len(*uploads) != 0 {
				t.Fatalf("%+v %v", got.Steps, err)
			}
		})
	}
}
