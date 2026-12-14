// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
)

// 把表格、流程图这类纯文本讲不清的内容渲染成图片发出去。
//
// 只有用户明确要求图片交付时调用；普通表格和列表仍以文字回答。
const dianaRenderToolName = "render"

const (
	renderImageWidth     = 1000
	renderImageMaxHeight = 2600
	// mermaid 是异步画的，拍照前要留给脚本一段虚拟时间。Markdown 和 SVG
	// 加载完就定型，用不着。
	renderMermaidTimeBudget = 6 * time.Second
)

type dianaRenderTool struct {
	runtime *Runtime
	event   MessageEvent

	deliveryResultChecker
	*renderPreviewer
}

func newDianaRenderTool(runtime *Runtime, event MessageEvent) *dianaRenderTool {
	return &dianaRenderTool{runtime: runtime, event: event, renderPreviewer: &renderPreviewer{}}
}

func (t *dianaRenderTool) Name() string { return dianaRenderToolName }

// 「五子棋盘用 svg」来自线上：mermaid/Markdown 画棋盘坐标会错位。出图要起浏览器，
// 一两句话的内容别用它。
func (t *dianaRenderTool) Description() string {
	return `把表格、流程图、结构图或 SVG 渲染成一张图片发到当前会话。` + renderPreviewDescription +
		`渲染有权使用的工作目录文件时直接传 path，与 content、draft_id 三选一，不必读取后复制全文。` +
		`适用于用户要求图片、图表、棋盘等画面，以及多列复杂表格、流程图、结构图、公式推导等纯文本难以看清的复杂内容；简单问答和简短列表默认文字，不为普通文字美化排版出图，也不拿效果图冒充改了界面或代码。五子棋盘用 svg。` +
		`图由运行时发送，调用后一句话交代，不复述图里的内容。`
}

func (t *dianaRenderTool) InputSchema() map[string]any {
	properties := map[string]any{
		"path": toolStringParam("工作目录内 Markdown、Mermaid 或 SVG 文件路径，与 content、draft_id 三选一；群成员仅限本群保存的文件"),
		"format": map[string]any{
			"type": "string",
			"enum": []string{renderFormatMarkdown, renderFormatMermaid, renderFormatSVG},
		},
		"content": map[string]any{
			"type":        "string",
			"description": "GitHub 风格 Markdown、mermaid 源码或以 <svg> 开头的 SVG",
		},
		"title": map[string]any{
			"type":        "string",
			"description": "图片顶部标题",
		},
	}
	for name, schema := range renderPreviewSchema() {
		properties[name] = schema
	}
	return map[string]any{"type": "object", "properties": properties, "required": []string{"format"}}
}

type dianaRenderResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Format  string `json:"format,omitempty"`
	DraftID string `json:"draft_id,omitempty"`
	Review  string `json:"review,omitempty"`
}

func (t *dianaRenderTool) Run(ctx context.Context, input map[string]any) (string, error) {
	input, err := agent.ResolveTextDraft(ctx, input, wantPreview(input))
	if err != nil {
		return "", err
	}
	format := strings.ToLower(strings.TrimSpace(configToolString(input, "format")))
	title := configToolString(input, "title")

	if !renderFormatValid(format) {
		return t.fail(ctx, format, "format 只支持 markdown、mermaid 或 svg。", "")
	}
	owner := false
	if strings.TrimSpace(configToolString(input, "path")) != "" && t.runtime != nil {
		owner = t.runtime.relationshipPolicy(ctx, t.event).Owner
	}
	content, sourceErr := toolTextSource(t.runtime, t.event, owner, input, defaultFileDeliveryMaxSize)
	if sourceErr != nil {
		return t.fail(ctx, format, sourceErr.Error(), "")
	}
	// 出图使用内置的一次性隔离浏览器。
	if !t.runtime.sandboxedBrowserEnabled(t.event) {
		return t.fail(ctx, format, "内置网页渲染不可用，画不了图。", "")
	}

	page, err := buildRenderPage(format, content, title)
	if err != nil {
		return t.fail(ctx, format, renderContentErrorMessage(format, err), err.Error())
	}

	page, fontFiles, err := prepareRenderFontHTML(ctx, page)
	if err != nil {
		return t.fail(ctx, format, "字体准备失败："+firstLineOf(err.Error()), err.Error())
	}
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	request := agent.ScreenshotRequest{
		HTML:              page,
		WaitForFonts:      len(fontFiles) > 0,
		FontFiles:         fontFiles,
		Width:             renderImageWidth,
		Height:            renderImageMaxHeight,
		DeviceScaleFactor: 2,
		Timeout:           time.Duration(cfg.AgentBrowserTimeoutMS) * time.Millisecond,
	}
	if format == renderFormatMermaid {
		request.VirtualTimeBudget = renderMermaidTimeBudget
	}
	shot, err := agent.CaptureHTMLScreenshot(ctx, request)
	if err != nil {
		return t.fail(ctx, format, "渲染失败："+firstLineOf(err.Error()), err.Error())
	}

	png := trimRenderScreenshot(shot, renderTrimPadding(format, title))
	result := dianaRenderResult{OK: true, Format: format}
	if wantPreview(input) {
		result.Review, result.Message = t.preview(ctx, t.runtime, t.event, png, configToolString(input, "expect"))
	} else {
		if err := t.runtime.sendPNGImage(ctx, t.event, png); err != nil {
			return "", fmt.Errorf("发送图片失败：%w", err)
		}
		result.Message = "图片已经发到会话里了。"
	}
	result.DraftID = agent.SaveTextDraft(ctx, input)
	t.record(ctx, result, "")
	return marshalRenderResult(result), nil
}

// renderContentPNG 用 render 工具同一套页面构造、净化和截图链把内容画成 PNG。
// 调用方负责先确认内置网页渲染可用。
func (r *Runtime) renderContentPNG(ctx context.Context, event MessageEvent, format, content, title string) ([]byte, error) {
	page, err := buildRenderPage(format, content, title)
	if err != nil {
		return nil, fmt.Errorf("%s", renderContentErrorMessage(format, err))
	}
	return r.renderPagePNG(ctx, event, page, format, title)
}

func (r *Runtime) renderPagePNG(ctx context.Context, event MessageEvent, page, format, title string) ([]byte, error) {
	page, fontFiles, err := prepareRenderFontHTML(ctx, page)
	if err != nil {
		return nil, fmt.Errorf("字体准备失败：%s", firstLineOf(err.Error()))
	}
	cfg := r.effectiveConfigForEvent(event)
	request := agent.ScreenshotRequest{
		HTML:              page,
		WaitForFonts:      len(fontFiles) > 0,
		FontFiles:         fontFiles,
		Width:             renderImageWidth,
		Height:            renderImageMaxHeight,
		DeviceScaleFactor: 2,
		Timeout:           time.Duration(cfg.AgentBrowserTimeoutMS) * time.Millisecond,
	}
	if format == renderFormatMermaid {
		request.VirtualTimeBudget = renderMermaidTimeBudget
	}
	shot, err := agent.CaptureHTMLScreenshot(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("渲染失败：%s", firstLineOf(err.Error()))
	}
	return trimRenderScreenshot(shot, renderTrimPadding(format, title)), nil
}

// sendPNGImage 按实际通道投递：Telegram 使用临时文件 multipart 上传，
// 其他通道继续使用内联图片。
func (r *Runtime) sendPNGImage(ctx context.Context, event MessageEvent, png []byte) error {
	platform, err := r.outboundPlatformForEvent(event)
	if err != nil {
		return err
	}
	event.Platform = platform
	if platform != PlatformTelegram {
		image := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		return r.sendOutgoing(ctx, event, OutgoingMessage{ImageURLs: []string{image}})
	}
	// Telegram 不接受 data URI / base64://，必须以文件 multipart 上传。
	dir, err := os.MkdirTemp("", "diana-render-image-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	pngPath := filepath.Join(dir, "image.png")
	if err := os.WriteFile(pngPath, png, 0600); err != nil {
		return err
	}
	if err := r.sendOutgoing(ctx, event, routeOutgoingToEvent(event, OutgoingMessage{ImageURLs: []string{pngPath}})); err != nil {
		return fmt.Errorf("发送图片失败：%w", err)
	}
	return nil
}

// renderContentErrorMessage 把内容层面的错误说成模型能照着改的话。
//
// buildRenderPage 的错误分两类：格式不对（模型写错了，说清楚哪里错）和
// 净化拒绝（写了不该写的东西）。两类都不该只回一句「渲染失败」——模型看到
// 那句话只会原样再试一次。
func renderContentErrorMessage(format string, err error) string {
	detail := firstLineOf(err.Error())
	detail = strings.TrimPrefix(detail, "render: ")
	if format == renderFormatSVG {
		return "SVG 不合要求：" + detail + "（只接受静态图形，不能带脚本、事件属性或外链）"
	}
	return "内容不合要求：" + detail
}

func (t *dianaRenderTool) fail(ctx context.Context, format, message, detail string) (string, error) {
	result := dianaRenderResult{Message: message, Format: format}
	t.record(ctx, result, detail)
	return marshalRenderResult(result), nil
}

func (t *dianaRenderTool) record(ctx context.Context, result dianaRenderResult, detail string) {
	writer := t.runtime.appLogWriter()
	if writer == nil {
		return
	}
	kind, level := applog.KindOperation, applog.LevelInfo
	if !result.OK {
		kind, level = applog.KindError, applog.LevelError
	}
	// 审计不该被上游取消卡住，用自己的短超时。
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:     kind,
		Level:    level,
		Action:   "render",
		Message:  result.Message,
		Detail:   detail,
		Actor:    oneBotEventActor(t.event),
		Target:   strings.TrimSpace(firstNonEmpty(t.event.GroupID, t.event.UserID)),
		Metadata: map[string]any{"format": result.Format},
	})
}

func marshalRenderResult(result dianaRenderResult) string {
	encoded, err := json.Marshal(result)
	if err != nil {
		return `{"ok":false,"message":"渲染结果无法编码"}`
	}
	return string(encoded)
}

// firstLineOf 只取错误的第一行：浏览器的报错常常拖着一整屏堆栈，群里发不下。
func firstLineOf(value string) string {
	for _, line := range strings.Split(value, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
