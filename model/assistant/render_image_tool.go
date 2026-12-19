// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

const dianaRenderToolName = "render"

const (
	renderImageWidth     = 1000
	renderImageMaxHeight = 2600
	// mermaid 是异步画的，拍照前要留给脚本一段虚拟时间。Markdown 和 SVG
	// 加载完就定型，用不着。
	renderMermaidTimeBudget = 6 * time.Second
)

type dianaRenderTool struct {
	runtime  *Runtime
	event    MessageEvent
	media    bool
	settings SettingValues
	owner    bool

	deliveryResultChecker
	*renderPreviewer
}

func newDianaRenderTool(runtime *Runtime, event MessageEvent) *dianaRenderTool {
	return &dianaRenderTool{runtime: runtime, event: event, renderPreviewer: &renderPreviewer{}}
}

func (t *dianaRenderTool) Name() string { return dianaRenderToolName }

// 只有支持文件交付的平台才接入 HTML、定尺寸 SVG 和多媒体输出。
func (t *dianaRenderTool) withMedia(settings SettingValues, relationship RelationshipPolicy) *dianaRenderTool {
	t.media, t.settings, t.owner = true, settings, relationship.Owner
	return t
}

func (t *dianaRenderTool) mediaAvailable() bool {
	return t.media && t.settings.Bool(fileDeliverySettingRenderMedia, true) &&
		(t.owner || !t.settings.Bool(fileDeliverySettingOwnerOnly, false))
}

func (t *dianaRenderTool) Description() string {
	outputs := "Markdown、Mermaid、SVG 出图。"
	if t.mediaAvailable() {
		outputs = "Markdown、Mermaid 出图，HTML、SVG 还可导出 PDF、MP4、GIF。"
	}
	return "已有数据直接画图表、流程图。" + outputs + "源码填 source。" + renderPreviewDescription +
		"已有源码文件用 source_type=path，草稿用 source_type=draft_id。五子棋盘用 svg。离线运行，资源须内联，SVG 禁脚本。普通回复用文字，不拿效果图冒充实际修改。交付时自动发送，勿重复发。"
}

func (t *dianaRenderTool) InputSchema() map[string]any {
	formats := []string{renderFormatMarkdown, renderFormatMermaid, renderFormatSVG}
	props := renderPreviewSchema()
	props["source"] = map[string]any{"type": "string", "minLength": 1, "description": "必填。直接写完整源码。复用时填工作区文件路径或草稿编号并指定 source_type。"}
	props["source_type"] = toolEnumParam("默认 content 提供完整源码，path 使用文件（群成员仅限本群保存的文件），draft_id 使用本轮草稿。", "content", "path", "draft_id")
	props["title"] = toolStringParam("Markdown、Mermaid 或自动尺寸 SVG 图片顶部标题，其他格式直接写入正文")
	if t.mediaAvailable() {
		formats = append(formats, renderMediaFormatHTML)
		for k, v := range renderMediaSchema() {
			props[k] = v
		}
	}
	props["format"] = toolEnumParam("输入源码格式", formats...)
	return withOwnerTargetParams(toolObjectSchema([]string{"format", "source"}, props))
}

type dianaRenderResult struct {
	OK       bool    `json:"ok"`
	Message  string  `json:"message"`
	Format   string  `json:"format,omitempty"`
	Output   string  `json:"output,omitempty"`
	Filename string  `json:"filename,omitempty"`
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	Frames   int     `json:"frames,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	Bytes    int64   `json:"bytes,omitempty"`
	DraftID  string  `json:"draft_id,omitempty"`
	Review   string  `json:"review,omitempty"`
}

// NormalizeLegacyInput 让历史调用中的单一来源继续可用。冲突时保留原样，交给校验拒绝。
func (t *dianaRenderTool) NormalizeLegacyInput(input map[string]any) map[string]any {
	if input["source"] != nil || input["source_type"] != nil {
		return input
	}
	key := ""
	for _, name := range []string{"content", "path", "draft_id"} {
		if input[name] != nil {
			if key != "" {
				return input
			}
			key = name
		}
	}
	if key == "" {
		return input
	}
	out := maps.Clone(input)
	out["source_type"], out["source"] = key, out[key]
	delete(out, key)
	return out
}

// 按明确的来源类型展开，绝不根据内容猜路径。只改副本，保留原调用用于审计。
func renderSourceInput(input map[string]any) (map[string]any, error) {
	if input["content"] != nil || input["path"] != nil || input["draft_id"] != nil {
		return nil, fmt.Errorf("渲染来源只能提供一个，请用 source 和 source_type")
	}
	source, ok := input["source"].(string)
	if !ok || strings.TrimSpace(source) == "" {
		return nil, fmt.Errorf("source 为空。新作请在 source 写完整源码，已有文件或草稿将路径或编号填入 source 并指定 source_type。")
	}
	kind := configToolString(input, "source_type")
	switch kind {
	case "":
		kind = "content"
	case "content", "path", "draft_id":
	default:
		return nil, fmt.Errorf("source_type 只支持 content、path 或 draft_id")
	}
	out := maps.Clone(input)
	delete(out, "source_type")
	delete(out, "source")
	out[kind] = source
	return out, nil
}

func (t *dianaRenderTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return "", err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	format := strings.ToLower(strings.TrimSpace(configToolString(input, "format")))
	output := strings.ToLower(strings.TrimSpace(configToolString(input, "output")))
	if output == "" {
		output = renderMediaOutputImage
	}
	result := dianaRenderResult{Format: format, Output: output}
	reject := func(message string) (string, error) {
		result.Message = message
		return t.fail(ctx, result, "")
	}
	if !renderFormatValid(format) && format != renderMediaFormatHTML {
		return reject("format 不支持，请从当前 render 的格式列表中选择。")
	}
	sized := input["width"] != nil || input["height"] != nil
	if (format == renderFormatMarkdown || format == renderFormatMermaid) && (output != renderMediaOutputImage || sized) {
		return reject("Markdown 和 Mermaid 只支持自动尺寸的图片。需要指定尺寸或输出 PDF、视频、GIF 时，请用 HTML 或 SVG。")
	}
	media := format == renderMediaFormatHTML || (format == renderFormatSVG && (sized || output != renderMediaOutputImage))
	if media && !t.mediaAvailable() {
		if !t.media {
			return reject("当前平台只支持 Markdown、Mermaid 和静态 SVG 出图。")
		}
		if !t.settings.Bool(fileDeliverySettingRenderMedia, true) {
			return reject("文件交付插件没有开启 HTML/动画渲染。")
		}
		return reject("发文件和多媒体渲染目前只对主人开放。")
	}
	if media && strings.TrimSpace(configToolString(input, "title")) != "" {
		return reject("请将标题写进 HTML 或 SVG 正文，去掉 title 后重试。")
	}
	input, err := renderSourceInput(t.NormalizeLegacyInput(input))
	if err != nil {
		return reject(err.Error())
	}
	input, err = agent.ResolveTextDraft(ctx, input, wantPreview(input))
	if err != nil {
		return "", err
	}
	if media {
		return t.renderMedia(ctx, input)
	}
	title := configToolString(input, "title")
	owner := false
	if strings.TrimSpace(configToolString(input, "path")) != "" && t.runtime != nil {
		owner = t.runtime.relationshipPolicy(ctx, t.event).Owner
	}
	content, sourceErr := toolTextSource(t.runtime, t.event, owner, input, defaultFileDeliveryMaxSize)
	if sourceErr != nil {
		return reject(sourceErr.Error())
	}
	// 出图使用内置的一次性隔离浏览器。
	if !t.runtime.sandboxedBrowserEnabled(t.event) {
		return reject("内置网页渲染不可用，画不了图。")
	}

	png, err := t.runtime.renderContentPNG(ctx, t.event, format, content, title)
	if err != nil {
		return reject(err.Error())
	}
	result.OK = true
	result.Bytes = int64(len(png))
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

// firstLineOf 只取错误的第一行：浏览器的报错常常拖着一整屏堆栈，群里发不下。
func firstLineOf(value string) string {
	for _, line := range strings.Split(value, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
