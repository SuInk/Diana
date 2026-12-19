// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// Each wrapper and its captured image IDs belong to exactly one reply.
type dianaScreenshotTool struct {
	source  agent.ToolResultPartsTool
	runtime *Runtime
	event   MessageEvent
	mu      sync.Mutex
	images  map[string]string
	parts   []llm.ContentPart
}

func (r *Runtime) wrapScreenshotTools(registry *agent.ToolRegistry, event MessageEvent) {
	var sources []*dianaScreenshotTool
	for _, name := range []string{"browser_screenshot", "webpage_screenshot"} {
		tool, ok := registry.Get(name)
		if !ok {
			continue
		}
		if wrapped, ok := tool.(*dianaScreenshotTool); ok {
			sources = append(sources, wrapped)
			continue
		}
		source, ok := tool.(agent.ToolResultPartsTool)
		if !ok {
			continue
		}
		wrapped := &dianaScreenshotTool{source: source, runtime: r, event: event, images: map[string]string{}}
		registry.Register(wrapped)
		sources = append(sources, wrapped)
	}
	if len(sources) > 0 {
		registry.Register(&dianaSendScreenshotTool{sources: sources})
	}
}

func (t *dianaScreenshotTool) Name() string          { return t.source.Name() }
func (t *dianaScreenshotTool) RepeatableCalls() bool { return true }
func (t *dianaScreenshotTool) Description() string {
	return t.source.Description() + " 截图交给模型查看并返回 image_id；发图用 browser 的 send_screenshot 动作。"
}

func (t *dianaScreenshotTool) InputSchema() map[string]any {
	base := toolObjectSchema(nil, map[string]any{})
	if typed, ok := t.source.(agent.ToolInputSchema); ok {
		base = typed.InputSchema()
	}
	properties, ok := base["properties"].(map[string]any)
	if !ok {
		properties = map[string]any{}
		base["properties"] = properties
	}
	properties["action"] = toolEnumParam("capture 查看新截图；send 发送本轮已查看的截图", "capture", "send")
	properties["image_id"] = toolStringParam("send 必填：本轮 capture 返回的图片 ID")
	delete(base, "required") // Capture-specific requirements are enforced by the source.
	return withOwnerTargetParams(base)
}
func (t *dianaScreenshotTool) Run(ctx context.Context, input map[string]any) (string, error) {
	action := configToolString(input, "action")
	if action == "send" {
		ctx, err := t.runtime.ownerDeliveryContext(ctx, t.event, input)
		if err != nil {
			return "", err
		}
		return sendScreenshot(ctx, configToolString(input, "image_id"), t)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parts = nil
	if action != "" && action != "capture" {
		return "", fmt.Errorf("action 必须是 capture 或 send")
	}
	if configToolString(input, "image_id") != "" {
		return "", fmt.Errorf("发送已有截图请调用 browser 的 send_screenshot，并传入 image_id")
	}
	if len(t.images) >= 8 {
		return "", fmt.Errorf("本轮最多保留 8 张截图")
	}
	output, err := t.source.Run(ctx, input)
	if err != nil {
		return "", err
	}
	parts := t.source.ToolResultParts(output)
	if len(parts) != 1 || parts[0].Type != llm.ContentPartImageURL || parts[0].ImageURL == "" {
		return "", fmt.Errorf("截图没有返回可查看的真实图片")
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		return "", err
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	id := "screenshot_" + hex.EncodeToString(token[:])
	t.images[id] = parts[0].ImageURL
	t.parts = parts
	result["image_id"] = id
	result["message"] = fmt.Sprintf("截图已供查看，要发给对方请调用 browser，参数 {\"action\":\"send_screenshot\",\"image_id\":\"%s\"}。拿到 status=sent 后再确认已发送。", id)
	data, err := json.Marshal(result)
	return string(data), err
}
func (t *dianaScreenshotTool) ToolResultParts(string) []llm.ContentPart {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]llm.ContentPart(nil), t.parts...)
}

type dianaSendScreenshotTool struct {
	sources []*dianaScreenshotTool
}

func (t *dianaSendScreenshotTool) Name() string          { return "browser_send_screenshot" }
func (t *dianaSendScreenshotTool) RepeatableCalls() bool { return true }
func (t *dianaSendScreenshotTool) Description() string {
	return "按 image_id 把本轮截图发到当前会话。返回 status=sent 后再确认已发送。"
}
func (t *dianaSendScreenshotTool) InputSchema() map[string]any {
	return withOwnerTargetParams(toolObjectSchema([]string{"image_id"}, map[string]any{
		"image_id": toolStringParam("本轮 screenshot 或 screenshot_url 返回的图片 ID"),
	}))
}
func (t *dianaSendScreenshotTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if len(t.sources) > 0 {
		var err error
		if ctx, err = t.sources[0].runtime.ownerDeliveryContext(ctx, t.sources[0].event, input); err != nil {
			return "", err
		}
	}
	return sendScreenshot(ctx, configToolString(input, "image_id"), t.sources...)
}

func sendScreenshot(ctx context.Context, id string, sources ...*dianaScreenshotTool) (string, error) {
	for _, source := range sources {
		if output, err := source.send(ctx, id); output != "" || err != nil {
			return output, err
		}
	}
	return "", fmt.Errorf("截图 ID 无效，请使用本轮 screenshot 或 screenshot_url 返回的 image_id")
}

func (t *dianaScreenshotTool) send(ctx context.Context, id string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parts = nil
	image, ok := t.images[id]
	if !ok {
		return "", nil
	}
	dest := ownerDeliveryEvent(ctx, t.event)
	shared, paths, err := t.runtime.shareAgentImages(ctx, dest.Platform, []string{image})
	if err != nil {
		return "", err
	}
	defer func() {
		for _, path := range paths {
			cleanupLocalMediaFile(path)
		}
	}()
	if err := t.runtime.sendOutgoing(ctx, dest, routeOutgoingToEvent(dest, OutgoingMessage{ImageURLs: shared})); err != nil {
		return "", fmt.Errorf("发送截图失败：%w", err)
	}
	delete(t.images, id)
	return `{"status":"sent","message":"截图已发送到当前会话，不要重复发送。"}`, nil
}
