package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/applog"
)

func decodeRenderMediaResult(t *testing.T, raw string) dianaRenderResult {
	t.Helper()
	var result dianaRenderResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return result
}

// 参数、开关和身份都要在起浏览器之前拦下，并且把原因说成模型能照着改的话。
func TestRenderMediaRejectsBeforeRendering(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "555", UserID: "10001"}
	html := "<p>hi</p>"
	cases := []struct {
		name     string
		settings SettingValues
		input    map[string]any
		want     string
	}{
		{"unknown format", nil, map[string]any{"format": "unknown", "content": html}, "format"},
		{"no source", nil, map[string]any{"format": "html", "output": "image", "width": 1100}, "source"},
		{"mixed sources", nil, map[string]any{"format": "html", "source": html, "path": "x.html"}, "只能提供一个"},
		{"unknown source type", nil, map[string]any{"format": "html", "source": html, "source_type": "url"}, "source_type"},
		{"explicit path denied", nil, map[string]any{"format": "html", "source": "secret.html", "source_type": "path"}, "本群"},
		{"multiple sources", nil, map[string]any{"format": "svg", "content": "<svg/>", "path": "example.svg"}, "只能提供一个"},
		{"markdown pdf", nil, map[string]any{"format": "markdown", "content": "# hello", "output": "pdf"}, "只支持"},
		{"mermaid video", nil, map[string]any{"format": "mermaid", "content": "graph TD", "output": "video"}, "只支持"},
		{"sized svg owner only", SettingValues{fileDeliverySettingOwnerOnly: true}, map[string]any{"format": "svg", "content": "<svg/>", "width": 320}, "主人"},
		{"svg pdf disabled", SettingValues{fileDeliverySettingRenderMedia: false}, map[string]any{"format": "svg", "content": "<svg/>", "output": "pdf"}, "没有开启"},
		{"static svg remains available", SettingValues{fileDeliverySettingOwnerOnly: true}, map[string]any{"format": "svg", "content": "<svg/>"}, "网页渲染"},
		{"unknown output", nil, map[string]any{"format": "html", "content": html, "output": "webm"}, "output"},
		{"empty", nil, map[string]any{"format": "html", "content": "  "}, "空"},
		{"placeholder", nil, map[string]any{"format": "html", "content": "file-read-needed"}, "HTML 正文"},
		{"file URL", nil, map[string]any{"format": "html", "content": "file:///workspace/page.html"}, "path"},
		{"path denied", nil, map[string]any{"format": "html", "path": "page.html"}, "本群"},
		{"too large", SettingValues{fileDeliverySettingMaxFileBytes: 4}, map[string]any{"format": "html", "content": html}, "上限"},
		{"too long", nil, map[string]any{"format": "html", "content": html, "output": "video", "duration": 11}, "duration"},
		{"setting caps duration", SettingValues{fileDeliverySettingMaxVideoSeconds: 2}, map[string]any{"format": "html", "content": html, "output": "gif", "duration": "3"}, "duration"},
		{"bad fps", nil, map[string]any{"format": "html", "content": html, "output": "video", "fps": 60}, "fps"},
		{"bad width", nil, map[string]any{"format": "html", "content": html, "width": 10}, "width"},
		{"owner only", SettingValues{fileDeliverySettingOwnerOnly: true}, map[string]any{"format": "html", "content": html}, "主人"},
		{"render disabled", SettingValues{fileDeliverySettingRenderMedia: false}, map[string]any{"format": "html", "content": html}, "没有开启"},
		{"browser disabled", nil, map[string]any{"format": "html", "content": html}, "网页渲染"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := newDianaRenderTool(runtime, event).withMedia(tc.settings, RelationshipPolicy{})
			raw, err := tool.Run(context.Background(), tc.input)
			if err != nil {
				t.Fatalf("工具不该抛错：%v", err)
			}
			if result := decodeRenderMediaResult(t, raw); result.OK || !strings.Contains(result.Message, tc.want) {
				t.Fatalf("got %+v, want message containing %q", result, tc.want)
			}
		})
	}
}

func TestRenderMediaFailureIsLogged(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	logs := &captureRenderLogs{}
	runtime.SetAppLogWriter(logs)
	tool := newDianaRenderTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "555", UserID: "1"}).withMedia(nil, RelationshipPolicy{})
	if _, err := tool.Run(context.Background(), map[string]any{"format": "html", "content": "<p>x</p>"}); err != nil {
		t.Fatal(err)
	}
	entry, ok := logs.find(dianaRenderToolName)
	if !ok || entry.Level != applog.LevelError {
		t.Fatalf("失败应当记成 error：%#v", logs.entries)
	}
}

func TestRenderMediaDefaults(t *testing.T) {
	tool := newDianaRenderTool(nil, MessageEvent{}).withMedia(nil, RelationshipPolicy{})
	spec, err := tool.parse(map[string]any{"format": "HTML", "content": "<p>x</p>", "output": "gif"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.width != 640 || spec.height != 360 || spec.fps != defaultRenderMediaGIFFPS || spec.frames != defaultRenderMediaSeconds*defaultRenderMediaGIFFPS || spec.sized {
		t.Fatalf("unexpected gif defaults: %+v", spec)
	}
	spec, err = tool.parse(map[string]any{"format": "svg", "content": "<svg/>", "output": "video", "duration": 1.5, "fps": 20, "width": 400})
	if err != nil {
		t.Fatal(err)
	}
	if spec.frames != 30 || spec.width != 400 || spec.height != 720 || !spec.sized {
		t.Fatalf("unexpected video spec: %+v", spec)
	}
	spec, err = tool.parse(map[string]any{"format": "html", "content": "<p>x</p>"})
	if err != nil || spec.output != renderMediaOutputImage || spec.height != 0 || spec.frames != 0 {
		t.Fatalf("image should default to full-page height: %+v %v", spec, err)
	}
}

// 用插件设置的真实默认值跑：max_file_bytes 默认是 0（不限），不能把任何正文都判成超限。
func TestRenderMediaAcceptsSourceWithDefaultSettings(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	if err := os.MkdirAll(AgentWorkspaceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	const source = "<p>hello</p>"
	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), "page.html"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(NewFileDeliveryPlugin()), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "555", UserID: "10001"}
	_, settings, enabled := runtime.pluginWithSettingsForEvent(fileDeliveryPluginID, event)
	if _, present := settings[fileDeliverySettingMaxFileBytes]; !enabled || !present {
		t.Fatalf("拿不到文件插件的默认设置：enabled=%v settings=%v", enabled, settings)
	}
	tool := newDianaRenderTool(runtime, event).withMedia(settings, RelationshipPolicy{Owner: true})
	for _, output := range []string{renderMediaOutputImage, renderMediaOutputPDF, renderMediaOutputVideo, renderMediaOutputGIF} {
		for key, value := range map[string]string{"content": source, "path": "page.html"} {
			spec, err := tool.parse(map[string]any{"format": "html", "output": output, key: value})
			if err != nil || spec.content != source {
				t.Errorf("output=%s %s: content=%q err=%v", output, key, spec.content, err)
			}
		}
	}
}

// SVG 要走 render 同一套净化：脚本和事件属性进不了带脚本执行能力的页面。
func TestRenderMediaSVGIsSanitizedAndFitted(t *testing.T) {
	request, err := buildRenderMediaRequest(context.Background(), renderMediaSpec{
		format: renderFormatSVG, output: renderMediaOutputVideo, width: 1280, height: 720,
		content: `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script><circle r="5"><animate attributeName="r" to="9" dur="1s"/></circle></svg>`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(request.HTML, "alert") {
		t.Fatalf("svg script survived: %s", request.HTML)
	}
	if !strings.Contains(request.HTML, "<animate") {
		t.Fatalf("SMIL animation should be kept: %s", request.HTML)
	}
	if request.FitSelector != "#render-root" || request.Height != 0 {
		t.Fatalf("svg without explicit size should fit its box: %+v", request)
	}
	if _, err := buildRenderMediaRequest(context.Background(), renderMediaSpec{format: renderFormatSVG, content: "<div/>"}); err == nil {
		t.Fatal("non-svg content accepted")
	}
}

func TestRenderMediaFFmpegArgs(t *testing.T) {
	mp4 := strings.Join(renderMediaMP4Args(24, "in/%05d.jpg", "out.mp4"), " ")
	for _, want := range []string{"-framerate 24", "libx264", "yuv420p", "+faststart", "pad=ceil(iw/2)*2:ceil(ih/2)*2"} {
		if !strings.Contains(mp4, want) {
			t.Fatalf("mp4 args missing %q: %s", want, mp4)
		}
	}
	gif := strings.Join(renderMediaGIFArgs(12, "in/%05d.png", "out.gif"), " ")
	for _, want := range []string{"-framerate 12", "palettegen", "paletteuse", "-loop 0"} {
		if !strings.Contains(gif, want) {
			t.Fatalf("gif args missing %q: %s", want, gif)
		}
	}
}

func TestRenderMediaToolAllowedForNonOwners(t *testing.T) {
	if !(RelationshipPolicy{}).allowedAgentToolNames()[dianaRenderToolName] {
		t.Fatal("render should be available to non-owners; owner_only is enforced by the plugin setting")
	}
}

func TestUnifiedRenderRegistry(t *testing.T) {
	rt, _ := newFileDeliveryTestRuntime(t)
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformTelegram
	event := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup, GroupID: "-1001", UserID: "10002"}
	reg, err := rt.newReplyAgentRegistry(t.Context(), cfg, event, RelationshipPolicy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if _, ok := reg.Get("render_media"); ok {
		t.Fatal("legacy tool still registered")
	}
	tool, ok := reg.Get("render")
	if !ok {
		t.Fatal("missing render")
	}
	render, ok := tool.(*dianaRenderTool)
	if !ok {
		t.Fatalf("render type=%T", tool)
	}
	schema := render.InputSchema()["properties"].(map[string]any)
	if !strings.Contains(render.Description(), "已有数据直接画图表") || !strings.Contains(render.Description(), "source_type=path") {
		t.Fatal("缺少直接出图和复用源码文件的指引")
	}
	if schema["output"] == nil || schema["source"] == nil || schema["source_type"] == nil || schema["title"] == nil {
		t.Fatalf("missing parameters: %v", schema)
	}
	for _, restricted := range []*dianaRenderTool{
		newDianaRenderTool(rt, event),
		newDianaRenderTool(rt, event).withMedia(SettingValues{fileDeliverySettingRenderMedia: false}, RelationshipPolicy{Owner: true}),
		newDianaRenderTool(rt, event).withMedia(SettingValues{fileDeliverySettingOwnerOnly: true}, RelationshipPolicy{}),
	} {
		props := restricted.InputSchema()["properties"].(map[string]any)
		enum, _ := json.Marshal(props["format"])
		if strings.Contains(string(enum), "html") || props["output"] != nil || strings.Contains(restricted.Description(), "PDF") {
			t.Fatal("restricted multimedia advertised")
		}
		raw, err := restricted.Run(t.Context(), map[string]any{"format": "html", "content": "<p>x</p>"})
		if err != nil || decodeRenderMediaResult(t, raw).OK || strings.Contains(raw, "网页渲染") {
			t.Fatalf("missing runtime gate %q / %v", raw, err)
		}
	}
}

func TestUnifiedRenderTelegramBrowser(t *testing.T) {
	if os.Getenv("DIANA_TEST_REAL_BROWSER") != "1" {
		t.Skip("requires local Chrome")
	}
	rt, uploads := newFileDeliveryTestRuntime(t)
	rt.plugins.builtInBrowser = true
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "10002"}
	render := newDianaRenderTool(rt, event).withMedia(nil, RelationshipPolicy{})
	for _, tc := range []struct{ format, body, output, method string }{
		{"markdown", "# Test", "image", "sendPhoto"},
		{"svg", `<svg xmlns="http://www.w3.org/2000/svg" width="200" height="100"><rect width="120" height="80"/></svg>`, "image", "sendPhoto"},
		{"html", "<p>Sample</p>", "image", "sendPhoto"},
		{"html", "<p>Sample</p>", "pdf", "sendDocument"},
	} {
		before := len(*uploads)
		raw, err := render.Run(t.Context(), map[string]any{"format": tc.format, "source": tc.body, "output": tc.output})
		if err != nil || !decodeRenderMediaResult(t, raw).OK || len(*uploads) != before+1 || (*uploads)[before].method != tc.method {
			t.Fatalf("%s/%s: %s err=%v uploads=%d", tc.format, tc.output, raw, err, len(*uploads))
		}
	}
}
