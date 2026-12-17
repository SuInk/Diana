// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// PDF 和其他文件一样按行续读：首次只提取前面一部分页，续读提示给 start_line，按它读时
// 整份提取，能读到后面的页；不再有专门的 pdf_page 分页参数。
func TestFileParserPDFContinuesByStartLine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS helper integration")
	}
	helper := filepath.Join(t.TempDir(), "pdf-helper")
	// $4 是 --max-pages：首次读只给前 2 页（共 100 页），续读时给全部 100 页。
	script := `#!/bin/sh
n=100
if [ "$4" -lt 100 ]; then n=2; fi
printf '{"total_pages":100,"processed_pages":%d,"text_pages":%d,"vision_pages":0,"pages":[' "$n" "$n"
i=1
while [ $i -le $n ]; do
  [ $i -gt 1 ] && printf ','
  printf '{"number":%d,"source":"pdfkit","text":"page %d body line with enough words to fill the budget quickly"}' "$i" "$i"
  i=$((i+1))
done
printf ']}\n'
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIANA_MACOS_PDF_HELPER", helper)
	plugin := NewFileParserPlugin(&http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/pdf"}},
			Body:       io.NopCloser(strings.NewReader("%PDF-1.4\n%%EOF")),
		}, nil
	})})
	ref := fileRef{Name: "book.pdf", URL: "https://example.com/book.pdf", MessageID: "m1", FileIndex: 1}

	first := plugin.parseRefLines(context.Background(), nil, ref, 1<<20, 1, 0)
	if !first.Partial || !strings.Contains(first.Context, "page 2 body") || strings.Contains(first.Context, "page 3 body") {
		t.Fatalf("首次应只给前 2 页并标出没读完：%s", first.Context)
	}
	if strings.Contains(first.Context, "pdf_page") || !strings.Contains(first.Context, "start_line=") {
		t.Fatalf("续读提示应和其他文件一样用 start_line：%s", first.Context)
	}
	marker := "start_line="
	rest := first.Context[strings.Index(first.Context, marker)+len(marker):]
	line := 0
	for _, r := range rest {
		if r < '0' || r > '9' {
			break
		}
		line = line*10 + int(r-'0')
	}
	if line <= 1 {
		t.Fatalf("续读行号 = %d：%s", line, first.Context)
	}
	next := plugin.parseRefLines(context.Background(), nil, ref, 1<<20, line, 0)
	if !strings.Contains(next.Context, "page 3 body") || !strings.Contains(next.Context, "page 100 body") || next.Partial {
		t.Fatalf("按 start_line 续读应读到后面所有页：%s", next.Context[:min(len(next.Context), 600)])
	}
	if strings.Contains(next.Context, "page 2 body") {
		t.Fatalf("续读不应重复已给过的页：%s", next.Context[:min(len(next.Context), 600)])
	}
}
