// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 扫描件不自动 OCR：读正文时只说是扫描件、共几页、怎么看；模型按 media_indexes 指定
// 页码，这几页渲染成图片附给它，越界的页单独报失败。
func TestHistoryToolViewsScannedPDFPagesOnDemand(t *testing.T) {
	t.Setenv("DIANA_OCR_RENDER_CONCURRENCY", "1")
	ctx, cancel := pdfRenderTestContext(t)
	defer cancel()
	pdfPath := filepath.Join(t.TempDir(), "扫描件.pdf")
	if err := os.WriteFile(pdfPath, minimalImageOnlyPDF(), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(NewFileParserPlugin(nil)), nil, nil, nil, nil)
	runtime.remember(MessageEvent{
		Kind:      EventKindGroup,
		GroupID:   "10001",
		UserID:    "20001",
		MessageID: "scan-1",
		Segments:  []MessageSegment{{Type: "file", Data: map[string]string{"name": "扫描件.pdf", "file": pdfPath}}},
	})
	tool := newDianaChatHistoryTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20002"})

	output, err := tool.Run(ctx, map[string]any{"message_id": "scan-1", "file_index": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "PDF 扫描件，共 1 页") || !strings.Contains(output, "media_indexes") {
		t.Fatalf("扫描件应说明页数和按页看图的方法：%s", output)
	}
	if len(tool.resultParts) != 0 {
		t.Fatalf("读正文不应附图：%d", len(tool.resultParts))
	}

	output, err = tool.Run(ctx, map[string]any{"message_id": "scan-1", "file_index": 1, "media_indexes": []any{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, `"media_type":"pdf_page"`) || !strings.Contains(output, "PDF 共 1 页，没有这一页") {
		t.Fatalf("应附第 1 页、第 2 页报越界：%s", output)
	}
	if strings.Contains(output, "扫描件，共 1 页") || strings.Contains(output, "正文尚未解析") {
		t.Fatalf("看页时不应再附正文说明：%s", output)
	}
	if len(tool.resultParts) != 1 || !strings.HasPrefix(tool.resultParts[0].ImageURL, "data:image/jpeg;base64,") {
		t.Fatalf("第 1 页应作为图片附上：%#v", tool.resultParts)
	}
}
