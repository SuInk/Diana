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
	"github.com/SuInk/diana/model/llm"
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
	for _, want := range []string{"调用 browser", `"action":"send_screenshot","image_id":"` + result.ImageID + `"`, "status=sent"} {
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
	// 非主人想改投到别的群会被拒绝，截图留在本轮，照常还能发回当前会话。
	if _, err := tool.Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID, "user_id": "other", "group_id": "other"}); err == nil || uploaded != nil {
		t.Fatalf("non-owner redirect err=%v uploaded=%d", err, len(uploaded))
	}
	if _, err := tool.Run(ctx, map[string]any{"action": "send", "image_id": result.ImageID, "user_id": "other"}); err != nil {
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

type interactiveScreenshotStub struct{ *agent.WebpageScreenshotTool }

func (interactiveScreenshotStub) Name() string { return "browser_screenshot" }

func TestBrowserScreenshotRunnerSendsFromBothSources(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	data := assistantScreenshotPNG(t)
	capture := screenshotBrowserStub{data: data}
	registry := agent.NewToolRegistry(newBuiltInBrowserRenderer(capture).AgentTools()...)
	registry.Register(interactiveScreenshotStub{agent.NewWebpageScreenshotTool(capture)})
	registry.RegisterFamily(agent.BrowserToolFamily())
	var delivered int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		file, _, err := req.FormFile("photo")
		if err != nil {
			t.Error(err)
			http.Error(w, "missing photo", http.StatusBadRequest)
			return
		}
		defer file.Close()
		got, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(got, data) || req.FormValue("chat_id") != "-100123" {
			t.Error("wrong photo or destination")
		}
		delivered++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	defer api.Close()
	r := NewRuntime(BotConfig{Platform: PlatformTelegram}, NewTelegramChannel(TelegramConfig{BotToken: "test", APIBaseURL: api.URL}), NewPluginManager(), nil, nil, nil, nil)
	r.wrapScreenshotTools(registry, MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-100123", UserID: "123"})
	catalog := registry.SystemPromptCatalog()
	if strings.Count(catalog, "- browser:") != 1 || !strings.Contains(catalog, "send_screenshot(image_id)") || strings.Contains(catalog, "webpage_screenshot") {
		t.Fatalf("browser catalog = %s", catalog)
	}
	var imageID string
	turns := []struct{ tool, action string }{
		{"browser", "screenshot_url"}, {"browser", "send_screenshot"},
		{"browser", "screenshot"}, {"browser", "send_screenshot"},
		{"browser", "screenshot"}, {"browser_screenshot", "send"},
		{"browser", "screenshot_url"}, {"browser", "send"},
	}
	provider := &chatGatewayScriptProvider{handler: func(_ context.Context, index int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
		if index == len(turns) {
			return &llm.GenerateResponse{Text: "图已发出"}, nil
		}
		if index > len(turns) {
			return nil, fmt.Errorf("unexpected call %d", index)
		}
		turn := turns[index]
		input := map[string]any{"action": turn.action}
		if index%2 == 0 {
			input["url"] = "https://example.com"
		} else {
			if imageID == "" {
				return nil, fmt.Errorf("capture failed before call %d", index)
			}
			input["image_id"] = imageID
			imageID = ""
		}
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{
			ID: fmt.Sprintf("call%d", index), Name: agent.ToolsExecuteToolName,
			Arguments: map[string]any{"name": turn.tool, "input": input},
		}}}, nil
	}}
	runner, err := agent.NewRunner(provider, agent.Config{PlainTextReplyMode: true, MaxSteps: 12, CoreTools: []string{agent.BrowserToolFamilyName}}, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	response, err := runner.Run(context.Background(), agent.Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "把截图发出来"}},
		Observer: func(_ context.Context, run agent.RunEvent) {
			if run.Phase != agent.RunPhaseToolCompleted {
				return
			}
			var result struct {
				ImageID string `json:"image_id"`
			}
			if json.Unmarshal([]byte(run.ToolOutput), &result) == nil && result.ImageID != "" {
				imageID = result.ImageID
			}
		},
	})
	if err != nil || delivered != len(turns)/2 {
		t.Fatalf("delivered %d photos, response=%+v, err=%v", delivered, response, err)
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
		browser, ok := registry.Get("browser")
		if !ok || !strings.Contains(browser.Description(), "send_screenshot") || strings.Contains(browser.Description(), "- screenshot：") {
			t.Fatalf("wrong public browser contract: %v", browser)
		}
	}
}
