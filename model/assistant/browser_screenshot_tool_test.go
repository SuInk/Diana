// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

type screenshotBrowserStub struct{ data []byte }

func (s screenshotBrowserStub) Render(_ context.Context, rawURL string) (agent.RenderedPage, error) {
	return agent.RenderedPage{URL: rawURL, Sandboxed: true}, nil
}
func (s screenshotBrowserStub) Screenshot(_ context.Context, rawURL string) (agent.PageScreenshot, error) {
	if rawURL != "https://example.com" {
		return agent.PageScreenshot{}, fmt.Errorf("test capture failure")
	}
	return agent.PageScreenshot{URL: rawURL, Title: "Example", Stable: true, PNG: s.data}, nil
}

func assistantScreenshotPNG(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	if err := png.Encode(&output, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestScreenshotViewAndTelegramDeliveryStayInCurrentReply(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	data := assistantScreenshotPNG(t)
	var uploaded []byte
	var chatID, threadID string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			http.Error(w, "invalid", 400)
			return
		}
		defer r.MultipartForm.RemoveAll()
		chatID, threadID = r.FormValue("chat_id"), r.FormValue("message_thread_id")
		file, _, err := r.FormFile("photo")
		if err != nil {
			t.Error(err)
			http.Error(w, "no photo", 400)
			return
		}
		defer file.Close()
		uploaded, _ = io.ReadAll(file)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", MessageThreadID: "77", UserID: "123"}
	newTool := func(event MessageEvent) agent.ToolResultPartsTool {
		registry := agent.NewToolRegistry(agent.NewWebpageScreenshotTool(screenshotBrowserStub{data: data}))
		r.wrapScreenshotTools(registry, event)
		tool, _ := registry.Get("webpage_screenshot")
		return tool.(agent.ToolResultPartsTool)
	}
	tool := newTool(event)
	ctx := context.Background()
	if _, err := tool.Run(ctx, map[string]any{"action": "send", "image_id": "photo.png"}); err == nil {
		t.Fatal("arbitrary local file accepted")
	}
	output, err := tool.Run(ctx, map[string]any{"url": "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ImageID string `json:"image_id"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil || result.ImageID == "" {
		t.Fatalf("no image ID: %s %v", output, err)
	}
	// 附言要写成可以照抄的第二步，并说清不是收尾的 send 工具：生产上 k3 只看到「用
	// action=send」，调了 send 说「给你截了张图」，图没发出去。
	for _, want := range []string{"还没发出去", `"action":"send","image_id":"` + result.ImageID + `"`, "tools_execute 的 name 填 webpage_screenshot", "不是 send 工具"} {
		if !strings.Contains(result.Message, want) {
			t.Fatalf("capture message misses %q: %s", want, result.Message)
		}
	}
	if len(tool.ToolResultParts(output)) != 1 {
		t.Fatal("missing visual evidence")
	}
	other := newTool(MessageEvent{Platform: PlatformTelegram, Kind: EventKindPrivate, UserID: "other"})
	if _, err := other.Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID}); err == nil {
		t.Fatal("another conversation reused screenshot ID")
	}
	// Even a fresh reply in the same conversation cannot reuse the ID.
	if _, err := newTool(event).Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID}); err == nil {
		t.Fatal("another reply reused screenshot ID")
	}
	if _, err := tool.Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID, "user_id": "other", "group_id": "other"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(uploaded, data) || chatID != event.GroupID || threadID != event.MessageThreadID {
		t.Fatalf("wrong image or destination: %s %s", chatID, threadID)
	}
	if len(tool.ToolResultParts("")) != 0 {
		t.Fatal("stale picture after send")
	}
	if _, err := tool.Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID}); err == nil {
		t.Fatal("duplicate send accepted")
	}
	if _, err := tool.Run(ctx, map[string]any{"url": "https://example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Run(ctx, map[string]any{"url": "https://other.example"}); err == nil {
		t.Fatal("expected capture failure")
	}
	if len(tool.ToolResultParts("")) != 0 {
		t.Fatal("stale screenshot attached after failed capture")
	}
}

// 按需目录只列第一句、截到三十几个字：两步用法必须写进这一句，没取定义直接调用的
// 模型也知道截完还要再调一次 action=send。
func TestScreenshotCatalogLineMentionsSendStep(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	registry := agent.NewToolRegistry(agent.NewWebpageScreenshotTool(screenshotBrowserStub{data: assistantScreenshotPNG(t)}))
	r.wrapScreenshotTools(registry, MessageEvent{Kind: EventKindGroup, GroupID: "1", UserID: "2"})
	tool, _ := registry.Get("webpage_screenshot")
	described, ok := tool.(agent.ToolCatalogDescription)
	if !ok {
		t.Fatal("screenshot wrapper must give its own catalog line")
	}
	line := described.CatalogDescription()
	if !strings.Contains(line, "action=send") || len([]rune(strings.SplitN(line, "。", 2)[0])) > 36 {
		t.Fatalf("catalog first sentence must fit the 36-rune purpose and name the send step: %q", line)
	}
}

func TestPublicScreenshotIsBuiltInAndDoesNotGrantLoggedBrowser(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	tools := newBuiltInBrowserRenderer(screenshotBrowserStub{data: assistantScreenshotPNG(t)}).AgentTools()
	{
		cfg := BotConfig{AgentBrowserScreenshotAccess: BrowserScreenshotAccess{Mode: BrowserScreenshotDisabled}}.WithDefaults()
		registry, err := (&Runtime{}).newAgentRegistry(context.Background(), cfg, MessageEvent{UserID: "member"}, RelationshipPolicy{}, tools...)
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()
		if _, ok := registry.Get("webpage_screenshot"); !ok {
			t.Fatal("built-in webpage_screenshot is missing")
		}
		for _, name := range []string{"browser_screenshot", "browser_open", "browser_click", "view_image", "send_attachment"} {
			if _, ok := registry.Get(name); ok {
				t.Fatalf("public screenshot granted %s", name)
			}
		}
	}
}
