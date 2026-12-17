// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
)

// openMessagePDF 打开消息里第 fileIndex 个文件（从 1 起，0 当 1）当 PDF 看页。PDF 的页
// 和图片一样是画面：扫描件没有文字层时，模型按 media_indexes 指定页码，渲染成图片
// 附给它，看几页花几页，不自动整份识别。不是 PDF 时 isPDF 为 false。
func (t *dianaChatHistoryTool) openMessagePDF(ctx context.Context, scope MessageEvent, messageID string, source MessageEvent, fileIndex int) (session pdfRenderSession, isPDF bool, err error) {
	files := historyFileSources(messageID, source)
	if fileIndex <= 0 {
		fileIndex = 1
	}
	if fileIndex > len(files) {
		return nil, false, nil
	}
	file := files[fileIndex-1]
	name := strings.ToLower(firstNonEmpty(file.segment.Data["name"], file.segment.Data["file"], file.segment.Data["filename"]))
	if !strings.HasSuffix(name, ".pdf") {
		return nil, false, nil
	}
	plugin, settings, enabled := t.runtime.pluginWithSettingsForEvent(fileParserPluginID, scope)
	parser, _ := plugin.(*FileParserPlugin)
	if !enabled || parser == nil || parser.pdfRenderer == nil {
		return nil, false, nil
	}
	found := collectFileRefs(PluginRequest{Event: MessageEvent{ProfileID: scope.ProfileID, Platform: scope.Platform, GroupID: file.groupID, Segments: []MessageSegment{file.segment}}})
	if len(found) != 1 {
		return nil, false, nil
	}
	channel, _, channelErr := t.runtime.outboundChannelForEvent(scope)
	if channelErr != nil {
		channel = nil
	}
	ref := parser.resolveOneBotFile(ctx, channel, found[0])
	data, _, contentType, err := parser.readRef(ctx, ref, settings.Bytes(fileParserSettingMaxFileBytes, parser.maxBytes))
	if err != nil {
		return nil, true, err
	}
	if !looksPDF(ref.Name, contentType, data) {
		return nil, false, nil
	}
	session, err = parser.pdfRenderer.Open(ctx, data)
	return session, true, err
}
