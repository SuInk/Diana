// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
)

const (
	fileDeliveryPluginID       = "official.file-delivery"
	dianaFileDeliveryToolName  = "send_file"
	defaultFileDeliveryMaxSize = 10 << 20
	fileDeliveryMaxNameRunes   = 100

	fileDeliverySettingMaxFileBytes = "max_file_bytes"
	fileDeliverySettingPreview      = "preview"
	fileDeliverySettingOwnerOnly    = "owner_only"
	// 这两项控制 render 的多媒体能力，沿用原设置键。
	fileDeliverySettingRenderMedia     = "render_media"
	fileDeliverySettingMaxVideoSeconds = "max_video_seconds"
)

// 内容来自模型输出的文本，这些扩展名在接收端双击就会执行或安装，一律不发。
var fileDeliveryBlockedExts = map[string]struct{}{
	"exe": {}, "dll": {}, "so": {}, "dylib": {}, "com": {}, "scr": {}, "msi": {}, "pif": {}, "cpl": {},
	"apk": {}, "ipa": {}, "jar": {}, "lnk": {}, "hta": {}, "vbs": {}, "vbe": {}, "wsf": {}, "wsh": {}, "reg": {},
}

var fileDeliveryCodeLanguages = map[string]string{
	"py": "python", "js": "javascript", "mjs": "javascript", "ts": "typescript", "tsx": "tsx", "jsx": "jsx",
	"go": "go", "rs": "rust", "java": "java", "kt": "kotlin", "c": "c", "h": "c", "cpp": "cpp", "cc": "cpp",
	"hpp": "cpp", "cs": "csharp", "rb": "ruby", "php": "php", "swift": "swift", "lua": "lua", "sh": "bash",
	"bash": "bash", "zsh": "bash", "ps1": "powershell", "bat": "bat", "cmd": "bat", "sql": "sql", "html": "html",
	"htm": "html", "css": "css", "scss": "scss", "vue": "vue", "json": "json", "yaml": "yaml", "yml": "yaml",
	"toml": "toml", "xml": "xml", "ini": "ini", "dockerfile": "dockerfile", "r": "r", "dart": "dart", "tex": "latex",
}

// FileDeliveryPlugin 让模型把自己写好的代码、SVG、文档作为可下载文件发到会话，
// 可选附带一张渲染预览图；也能把 HTML/SVG 直接渲染成图片、视频或 GIF 发出去。
type FileDeliveryPlugin struct{}

func NewFileDeliveryPlugin() *FileDeliveryPlugin { return &FileDeliveryPlugin{} }

func (p *FileDeliveryPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          fileDeliveryPluginID,
		Name:        "文件交付",
		Version:     "0.1.6",
		Description: "启用内置 Agent 后，模型可以把写好的代码、SVG、Markdown、配置等文本内容直接打包成文件发到会话供下载，不需要命令工具或工作目录。SVG、Mermaid、Markdown、HTML 和代码可附带一张渲染预览图；HTML 页面和 SVG 还能直接渲染成图片、PDF、MP4 视频或 GIF 发出（渲染使用内置浏览器，视频和 GIF 需要 ffmpeg）。",
		Official:    true,
		BuiltIn:     true,
		// send_file 和渲染发图是内置 Agent 的基础能力，不再摆成开关；可调参数在机器人页。
		Internal:    true,
		Permissions: []string{"message:send", "file:send", "browser:render"},
		Settings: []PluginSettingSpec{
			{
				Key:         fileDeliverySettingMaxFileBytes,
				Label:       "单个文件大小上限",
				Description: "模型生成的单个文件超过该大小时拒绝发送。",
				Type:        PluginSettingTypeSize,
				Default:     defaultFileDeliveryMaxSize,
				Min:         settingRange(4 * 1024),
				Max:         settingRange(50 * 1024 * 1024),
			},
			{
				Key:         fileDeliverySettingPreview,
				Label:       "默认附带预览图",
				Description: "发送 SVG、Mermaid、Markdown、HTML 或代码文件时，先发一张渲染后的预览图。模型也可以按次关闭。引用草稿发文件时默认不再附图。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         fileDeliverySettingOwnerOnly,
				Label:       "仅主人可用",
				Description: "开启后只有主人触发的对话能让机器人发文件或渲染。",
				Type:        PluginSettingTypeBool,
				Default:     false,
			},
			{
				Key:         fileDeliverySettingRenderMedia,
				Label:       "HTML/动画渲染",
				Description: "允许模型把 HTML 页面或 SVG 渲染成图片、PDF、视频或 GIF 发出。页面可以运行脚本，但在断网的一次性隔离浏览器里执行，读不到本机文件。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         fileDeliverySettingMaxVideoSeconds,
				Label:       "视频/GIF 最长时长",
				Description: "单次渲染的视频或 GIF 不能超过这个时长。录制按帧截图，越长越慢。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultRenderMediaMaxSeconds,
				Min:         settingRange(1),
				Max:         settingRange(maxRenderMediaMaxSeconds),
				Step:        1,
				Unit:        "秒",
				ShowWhen:    &PluginSettingCondition{Key: fileDeliverySettingRenderMedia, Values: []string{"true"}},
			},
		},
	}
}

func (p *FileDeliveryPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

// render 和 send_file 用 ok/message 表达业务失败。直接调用保留原有结构化回执，
// 由 Runner 调用时还要同步失败状态，避免模型一边读到失败一边收到成功提示。
type deliveryResultChecker struct{}

func (deliveryResultChecker) CheckToolResult(output string) error {
	var result struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		return fmt.Errorf("无法解析交付回执：%w", err)
	}
	if !result.OK {
		return fmt.Errorf("操作未完成：%s", result.Message)
	}
	return nil
}

type dianaFileDeliveryTool struct {
	deliveryResultChecker
	runtime  *Runtime
	event    MessageEvent
	settings SettingValues
	owner    bool
}

func newDianaFileDeliveryTool(runtime *Runtime, event MessageEvent, settings SettingValues, relationship RelationshipPolicy) *dianaFileDeliveryTool {
	return &dianaFileDeliveryTool{runtime: runtime, event: event, settings: settings, owner: relationship.Owner}
}

func (t *dianaFileDeliveryTool) Name() string { return dianaFileDeliveryToolName }

func (t *dianaFileDeliveryTool) CatalogDescription() string {
	return "按 message_id 将聊天文本附件转为 MD 和一张预览图，或打包发送代码、Markdown、工作区文件（path），勿把几百行塞进正文；只发送不留存"
}

// 「只发送不留存」来自 #811：模型拿它发完文件就说「存好了」，工作目录里却没有。
// 文件由运行时发，正文再贴一遍内容会刷屏（#603）。
func (t *dianaFileDeliveryTool) Description() string {
	return `工作区已有成品优先用 send(files) 直接发。翻译或整理 PDF 默认交付 PDF，除非要求文本。需要排版时用 render 的 HTML 转 PDF。` +
		`聊天文本附件转 MD 和一张预览图直接传 message_id 和 preview=true，保留来源会话参数，无需读正文。可传 draft_id 交付源码、content 打包文件或 paths 合并文本。文章和长文本默认发 .md，文章用标题和段落排版，代码示例用代码块。只发送不留存，存文件用 write 或 download，调用后一句话交代。`
}

func (t *dianaFileDeliveryTool) InputSchema() map[string]any {
	properties := map[string]any{
		"filename":             toolStringParam("带扩展名的文件名，不含目录，如 main.go；使用 message_id 时默认 attachment.md，其他来源必填"),
		"message_id":           toolStringParam("文本文件的消息 ID，直接转成 .md。preview=true 同时发一张开头预览图。与 content、path、paths、draft_id 互斥"),
		"file_index":           toolIntParam("消息里有多个文件时指定第几个，从 1 起", 1, 1000),
		"profile_id":           toolStringParam("仅主人：用 message_id 时是文件所在的那台机器人；用 content、path、paths、draft_id 时是要发去的那台机器人，配合 group_id"),
		"group_id":             toolStringParam("仅主人跨群：用 message_id 时是文件所在的群；用 content、path、paths、draft_id 时是要发去的群"),
		"private_chat_user_id": toolStringParam("文件所在私聊的账号 ID，跨会话仅主人可用"),
		"content":              toolStringParam("完整文件内容，UTF-8 文本"),
		"path":                 toolStringParam("工作目录内已有文件的路径，文本或二进制均可，不可与其他来源混用；群成员仅限本群保存的文件"),
		"paths":                toolStringArrayParam("几个文本文件按顺序接成一个发出，路径规则同 path；不可与其他来源混用"),
		"preview":              toolBoolParam("先发预览图给用户，message_id 来源长文只发一张开头节选，用 draft_id 时默认不附图，其他来源按插件设置；无论是否附图都会发文件"),
	}
	for name, schema := range agent.TextDraftSchema(false) {
		properties[name] = schema
	}
	return toolObjectSchema(nil, properties)
}

type dianaFileDeliveryResult struct {
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
	Filename string `json:"filename,omitempty"`
	Bytes    int    `json:"bytes,omitempty"`
	Preview  string `json:"preview,omitempty"`
	DraftID  string `json:"draft_id,omitempty"`
}

func (t *dianaFileDeliveryTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t.settings.Bool(fileDeliverySettingOwnerOnly, false) && !t.owner {
		return t.fail(ctx, "", "发文件目前只对主人开放，这次不能发。")
	}
	fromMessage := strings.TrimSpace(configToolString(input, "message_id")) != ""
	filename := configToolString(input, "filename")
	if fromMessage && filename == "" {
		filename = "attachment.md"
	}
	name, err := fileDeliveryName(filename)
	if err != nil {
		return t.fail(ctx, "", err.Error())
	}
	fromDraft := input["draft_id"] != nil
	input, err = agent.ResolveTextDraft(ctx, input, false)
	if err != nil {
		return "", err
	}
	limit := t.settings.Bytes(fileDeliverySettingMaxFileBytes, defaultFileDeliveryMaxSize)
	var data []byte
	var sourceErr error
	if fromMessage {
		if fileDeliveryExt(name) != "md" && fileDeliveryExt(name) != "markdown" {
			return t.fail(ctx, name, "消息文本附件请使用 .md 文件名。")
		}
		data, sourceErr = t.chatDocument(ctx, input, limit)
	} else {
		data, sourceErr = t.source(input, limit)
	}
	if sourceErr != nil {
		return t.fail(ctx, name, sourceErr.Error())
	}
	if !fromMessage {
		// 内容取自本会话（工作区、正文或草稿），group_id/profile_id 只能是发去哪：
		// 主人「把这个文件发到某群」时，之前这两个参数被当成来源忽略，文件发回了当前会话。
		if strings.TrimSpace(configToolString(input, "private_chat_user_id")) != "" {
			return t.fail(ctx, name, "private_chat_user_id 只用于按 message_id 取别处的文件；要发到别人私聊，用 cross_session_message。")
		}
		scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input)
		if err != nil {
			return t.fail(ctx, name, err.Error())
		}
		if moved {
			scoped := *t
			scoped.event = scopedEvent
			t = &scoped
		}
	}
	preview := !fromDraft && t.settings.Bool(fileDeliverySettingPreview, true)
	if _, ok := input["preview"]; ok {
		preview = toolInputBool(input, "preview")
	}
	previewStatus := ""
	if preview {
		if fromMessage {
			previewStatus = t.sendDocumentPreview(ctx, string(data))
		} else if utf8.Valid(data) {
			previewStatus = t.sendPreview(ctx, name, string(data))
		} else {
			previewStatus = "skipped: 二进制文件没有预览"
		}
	}
	if err := t.runtime.sendFileAttachment(ctx, t.event, name, data); err != nil {
		return t.fail(ctx, name, "文件发送失败："+firstLineOf(err.Error()))
	}
	result := dianaFileDeliveryResult{OK: true, Message: "文件已经发到会话里了。", Filename: name, Bytes: len(data), Preview: previewStatus, DraftID: agent.SaveTextDraft(ctx, input)}
	t.record(ctx, result, "")
	return marshalFileDeliveryResult(result), nil
}

// source 取要发的内容：content、path 走通用的取法；paths 把几个文本文件按顺序接成
// 一个，分段写出来的长产出不用再让模型把全文重抄一遍。
func (t *dianaFileDeliveryTool) source(input map[string]any, limit int64) ([]byte, error) {
	paths, err := toolStringValues(input["paths"])
	if err != nil {
		return nil, fmt.Errorf("paths: %w", err)
	}
	if len(paths) == 0 {
		return toolFileSource(t.runtime, t.event, t.owner, input, limit)
	}
	if strings.TrimSpace(configToolString(input, "content")) != "" || strings.TrimSpace(configToolString(input, "path")) != "" {
		return nil, fmt.Errorf("content、path、paths 只能提供一个")
	}
	var joined []byte
	for index, path := range paths {
		part, err := toolFileSource(t.runtime, t.event, t.owner, map[string]any{"path": path}, limit)
		if err != nil {
			return nil, fmt.Errorf("%s：%w", path, err)
		}
		if !utf8.Valid(part) {
			return nil, fmt.Errorf("%s 不是文本文件，不能和别的文件接在一起", path)
		}
		if index > 0 {
			joined = append(bytes.TrimRight(joined, "\n"), '\n', '\n')
		}
		joined = append(joined, part...)
		if int64(len(joined)) > limit {
			return nil, fmt.Errorf("合并后超过单个文件的大小上限 %d 字节", limit)
		}
	}
	return joined, nil
}

// sendPreview 预览失败不拦文件发送，只把原因带回给模型。
func (t *dianaFileDeliveryTool) sendPreview(ctx context.Context, name, content string) string {
	// HTML 预览要跑页面脚本，归 render_media 开关管；关着就退回源码预览。
	if ext := fileDeliveryExt(name); (ext == "html" || ext == "htm") && t.settings.Bool(fileDeliverySettingRenderMedia, true) {
		return t.sendHTMLPreview(ctx, content)
	}
	format, source := fileDeliveryPreviewSource(name, content)
	if format == "" {
		return "skipped: 该类型没有预览"
	}
	if !t.runtime.sandboxedBrowserEnabled(t.event) {
		return "skipped: 内置网页渲染不可用"
	}
	png, err := t.runtime.renderContentPNG(ctx, t.event, format, source, "")
	if err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	if err := t.runtime.sendPNGImage(ctx, t.event, png); err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	return "sent"
}

func (t *dianaFileDeliveryTool) sendHTMLPreview(ctx context.Context, content string) string {
	if !t.runtime.sandboxedBrowserEnabled(t.event) {
		return "skipped: 内置网页渲染不可用"
	}
	request, err := buildRenderMediaRequest(ctx, renderMediaSpec{format: renderMediaFormatHTML, output: renderMediaOutputImage, content: content, width: renderMediaDefaultSizes[renderMediaOutputImage].width})
	if err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	png, _, err := agent.CaptureHTMLStill(ctx, request, renderMediaStillAt)
	if err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	if err := t.runtime.sendPNGImage(ctx, t.event, png); err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	return "sent"
}

func fileDeliveryPreviewSource(name, content string) (string, string) {
	ext := fileDeliveryExt(name)
	switch ext {
	case "svg":
		return renderFormatSVG, content
	case "mmd", "mermaid":
		return renderFormatMermaid, content
	case "md", "markdown":
		return renderFormatMarkdown, content
	case "txt", "log", "csv", "tsv":
		return renderFormatMarkdown, fileDeliveryCodeFence("", content)
	}
	if lang, ok := fileDeliveryCodeLanguages[ext]; ok {
		return renderFormatMarkdown, fileDeliveryCodeFence(lang, content)
	}
	return "", ""
}

// fileDeliveryCodeFence 用比内容里最长反引号串更长的围栏，内容里自带 ``` 也不会提前闭合。
func fileDeliveryCodeFence(lang, content string) string {
	longest, run := 0, 0
	for _, r := range content {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + lang + "\n" + strings.TrimRight(content, "\n") + "\n" + fence
}

func fileDeliveryExt(name string) string {
	if strings.EqualFold(name, "Dockerfile") {
		return "dockerfile"
	}
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}

func fileDeliveryName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("filename 不能为空。")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("filename 只能是文件名，不能带目录、以点开头或包含 /\\:*?\"<>| 这些字符。")
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("filename 不能包含控制字符。")
	}
	if utf8.RuneCountInString(name) > fileDeliveryMaxNameRunes {
		return "", fmt.Errorf("filename 太长，最多 %d 个字符。", fileDeliveryMaxNameRunes)
	}
	ext := fileDeliveryExt(name)
	if ext == "" {
		return "", fmt.Errorf("filename 需要带扩展名，例如 main.py、image.svg。")
	}
	if _, blocked := fileDeliveryBlockedExts[ext]; blocked {
		return "", fmt.Errorf("不发送 .%s 这类可执行或安装文件。", ext)
	}
	return name, nil
}

func (t *dianaFileDeliveryTool) fail(ctx context.Context, name, message string) (string, error) {
	result := dianaFileDeliveryResult{Message: message, Filename: name}
	t.record(ctx, result, "")
	return marshalFileDeliveryResult(result), nil
}

func (t *dianaFileDeliveryTool) record(ctx context.Context, result dianaFileDeliveryResult, detail string) {
	writer := t.runtime.appLogWriter()
	if writer == nil {
		return
	}
	kind, level := applog.KindOperation, applog.LevelInfo
	if !result.OK {
		kind, level = applog.KindError, applog.LevelError
	}
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:     kind,
		Level:    level,
		Action:   "send_file",
		Message:  result.Message,
		Detail:   detail,
		Actor:    oneBotEventActor(t.event),
		Target:   strings.TrimSpace(firstNonEmpty(t.event.GroupID, t.event.UserID)),
		Metadata: map[string]any{"filename": result.Filename, "bytes": result.Bytes, "preview": result.Preview},
	})
}

func marshalFileDeliveryResult(result dianaFileDeliveryResult) string {
	encoded, err := json.Marshal(result)
	if err != nil {
		return `{"ok":false,"message":"结果无法编码"}`
	}
	return string(encoded)
}
