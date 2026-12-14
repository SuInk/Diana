// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"html"
	"strings"
)

// 文件只在运行时解码，既不放进模型上下文，也不写入当前群共享的工作目录。
func (t *dianaFileDeliveryTool) chatDocument(ctx context.Context, input map[string]any, limit int64) ([]byte, error) {
	for _, key := range []string{"content", "path", "paths", "draft_id"} {
		if input[key] != nil {
			return nil, fmt.Errorf("message_id 不能与 %s 同时使用", key)
		}
	}
	id := strings.TrimSpace(configToolString(input, "message_id"))
	history := newDianaChatHistoryTool(t.runtime, t.event)
	scope, _, err := history.mediaScope(ctx, input)
	if err != nil {
		return nil, err
	}
	if (sessionKey(scope) != sessionKey(t.event) || scope.ProfileID != t.event.ProfileID) && (!t.owner || !t.runtime.relationshipPolicy(ctx, t.event).Owner) {
		return nil, fmt.Errorf("只有主人能跨会话交付文件")
	}
	// 交付不能用同号消息跨会话兜底，也不能沿引用带出其他群的文件。
	source, found, _ := history.findMediaSource(ctx, scope, id, true)
	if !found || sessionKey(source) != sessionKey(scope) {
		return nil, fmt.Errorf("指定会话中找不到消息 %s", id)
	}
	files := historyFileSources(id, source)
	if len(files) == 0 {
		return nil, fmt.Errorf("消息 %s 没有文件附件", id)
	}
	index := 1
	if input["file_index"] != nil {
		index, err = groupToolInteger(input["file_index"])
		if err != nil || index < 1 || index > len(files) {
			return nil, fmt.Errorf("file_index 应为 1 到 %d", len(files))
		}
	} else if len(files) > 1 {
		return nil, fmt.Errorf("消息中有 %d 个文件，请用 file_index 指定", len(files))
	}
	file := files[index-1]
	if file.groupID != scope.GroupID {
		return nil, fmt.Errorf("引用文件不属于指定会话")
	}
	if videoFileSegment(file.segment) || isKnownBinaryFileName(mediaSegmentName(file.segment)) {
		return nil, fmt.Errorf("仅支持文本附件")
	}
	data, err := t.runtime.readChatMediaSegment(ctx, source, file.segment)
	if err != nil {
		return nil, fmt.Errorf("读取消息附件失败：%w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("附件超过 %d 字节", limit)
	}
	text, _, ok := decodeFileText(data)
	if !ok || strings.TrimSpace(text) == "" || strings.HasPrefix(text, "%PDF-") {
		return nil, fmt.Errorf("附件不是可用文本，不能直接转为 Markdown")
	}
	if int64(len(text)) > limit {
		return nil, fmt.Errorf("解码后的文本超过 %d 字节", limit)
	}
	return []byte(text), nil
}

// 只用开头一段排一张图，完整内容留在 MD。用户文件始终按纯文本转义。
func chatDocumentPage(content string) string {
	const maxLines, maxRunes = 22, 600
	var preview strings.Builder
	lines, count := 1, 0
	label := "文本预览"
	for _, r := range content {
		if count >= maxRunes || (r == '\n' && lines >= maxLines) {
			label = "开头节选 · 全文见 MD 附件"
			break
		}
		if r == '\n' {
			lines++
		}
		if r == '\r' {
			continue
		}
		preview.WriteRune(r)
		count++
	}
	const css = `
body {margin:0;background:#fff;font:22px/1.65 ` + renderFontStack + `;color:#202632}
#render-root {padding:36px 44px}
h1 {font-size:22px;color:#265a71;margin:0 0 18px;border-bottom:2px solid #d8e3e7;padding-bottom:14px}
article {white-space:pre-wrap;overflow-wrap:anywhere;tab-size:4}
`
	return fmt.Sprintf(renderPageTemplate, css, "document", "<h1>"+label+"</h1>", "<article>"+html.EscapeString(preview.String())+"</article>", "")
}

func (t *dianaFileDeliveryTool) sendDocumentPreview(ctx context.Context, content string) string {
	if !t.runtime.sandboxedBrowserEnabled(t.event) {
		return "skipped: 内置网页渲染不可用"
	}
	png, err := t.runtime.renderPagePNG(ctx, t.event, chatDocumentPage(content), renderFormatMarkdown, "")
	if err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	if err := t.runtime.sendPNGImage(ctx, t.event, png); err != nil {
		return "failed: " + firstLineOf(err.Error())
	}
	return "sent"
}
