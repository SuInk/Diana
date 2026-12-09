// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// webSearchModelRunes 是这一页交给模型的字数（去掉诊断字段的精简版）：小页按它计量。
func webSearchModelRunes(raw string) int {
	return utf8.RuneCountInString(webSearchOutputForModel(raw))
}

// 搜索页按模型看到的精简版计量：第一页的查询、搜索源、尝试记录这些诊断再多，也不挤掉命中；
// 首页写明 next_offset 和还剩几条。
func TestWebSearchPageKeepsHitsDespiteDiagnostics(t *testing.T) {
	result := webSearchResult{Status: "ok", Strategy: "parallel_queries"}
	for i := 0; i < 10; i++ {
		result.Queries = append(result.Queries, webSearchQueryCandidate{Query: strings.Repeat("查询词", 30), Hash: strings.Repeat("h", 40), Status: "done", Reason: strings.Repeat("原因", 60)})
		result.Providers = append(result.Providers, webSearchProviderState{Provider: fmt.Sprintf("provider-%d", i)})
		result.Attempts = append(result.Attempts, webSearchAttempt{Provider: "searxng", Type: "web", QueryHash: strings.Repeat("h", 40), Status: "ok", Error: strings.Repeat("e", 200)})
	}
	for i := 0; i < 80; i++ {
		result.Results = append(result.Results, WebSearchHit{URL: fmt.Sprintf("https://example.com/%d", i), Title: fmt.Sprintf("标题 %d", i), Snippet: strings.Repeat("命中摘要内容。", 40)})
	}
	raw, err := webSearchPage(result, map[string]any{"query": "q"}, 0, ToolOutputMaxChars)
	if err != nil {
		t.Fatal(err)
	}
	if n := webSearchModelRunes(raw); n > ToolOutputMaxChars || len([]rune(raw)) > ToolOutputMaxChars {
		t.Fatalf("model view %d runes, raw %d runes", n, len([]rune(raw)))
	}
	var got webSearchResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Attempts) != 10 {
		t.Fatalf("first page should keep diagnostics for logs: %d attempts", len(got.Attempts))
	}
	if len(got.Results) < 30 || len(got.Results) == 80 || got.NextOffset == 0 {
		t.Fatalf("hits = %d next = %d", len(got.Results), got.NextOffset)
	}
	if !strings.Contains(got.ReadNotice, fmt.Sprintf("命中还有 %d 条（共 80 条）", 80-len(got.Results))) || !strings.Contains(got.ReadNotice, fmt.Sprintf(`"offset":%d`, got.NextOffset)) {
		t.Fatalf("read notice = %s", got.ReadNotice)
	}
	if slim := webSearchOutputForModel(raw); !strings.Contains(slim, fmt.Sprintf(`"next_offset":%d`, got.NextOffset)) {
		t.Fatalf("model view lost next_offset: %.300s", slim)
	}
}

// browser_render 和别的工具共用单次上限：一页给满上限并写明续读，不再另切 5000 字的
// 小页；并行读几页时几页合计不超过上限，每页各带续读位置。
func TestBrowserRenderPagesAtSharedLimit(t *testing.T) {
	text := strings.Repeat("一行比较长的正文内容，用来撑满页面。\n", 2000)
	tool := NewBrowserRenderTool(PageRendererFunc(func(_ context.Context, url string) (RenderedPage, error) {
		return RenderedPage{URL: url, RequestedURL: url, Title: "T", Text: text}, nil
	}))
	ctx := WithToolOutputBudget(context.Background(), ToolOutputMaxChars)
	single, err := tool.Run(ctx, map[string]any{"url": "https://a.example"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(single)); n > ToolOutputMaxChars || n < ToolOutputMaxChars*3/4 {
		t.Fatalf("single page has %d runes, want close to %d", n, ToolOutputMaxChars)
	}
	pages := browserRenderPages(single)
	if len(pages) != 1 || pages[0].NextOffset == 0 || !strings.Contains(pages[0].ReadNotice, fmt.Sprintf(`"offset":%d`, pages[0].NextOffset)) {
		t.Fatalf("single page paging = %.400s", single)
	}
	batch, err := tool.Run(ctx, map[string]any{"url": "https://b.example", "urls": []any{"https://c.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(batch)); n > ToolOutputMaxChars {
		t.Fatalf("batch has %d runes, want <= %d", n, ToolOutputMaxChars)
	}
	pages = browserRenderPages(batch)
	if len(pages) != 2 {
		t.Fatalf("batch pages = %d", len(pages))
	}
	for _, page := range pages {
		if page.Text == "" || page.NextOffset == 0 {
			t.Fatalf("batch page should carry text and next_offset: %.300s", batch)
		}
	}
}

// 有命中时模型看到的那份不带 sources：网址都在命中里，清单只是重复，以前占掉首页一半
// （生产上 30 条命中首页只放下 4 条）。原始输出仍保留 sources 供运行记录和来源汇总。
// 原文没拆出命中时 sources 是唯一的网址来源，照旧给模型。
func TestWebSearchModelViewDropsSourcesWhenHitsExist(t *testing.T) {
	result := webSearchResult{Status: "ok", SourceNotice: strings.Repeat("来源说明。", 40)}
	for i := 0; i < 30; i++ {
		url := fmt.Sprintf("https://www.example.com/blog/some-fairly-long-article-path-%02d", i)
		result.Sources = append(result.Sources, url)
		result.Results = append(result.Results, WebSearchHit{URL: url, Title: fmt.Sprintf("标题 %d", i), Snippet: strings.Repeat("摘要", 75), Query: "q"})
	}
	// 用 5000 字的预算放大差别：带着 sources 时这一页只放得下四五条。
	raw, err := webSearchPage(result, map[string]any{"queries": []any{"a", "b", "c"}}, 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	var got webSearchResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 30 {
		t.Fatalf("raw output should keep sources: %d", len(got.Sources))
	}
	slim := webSearchOutputForModel(raw)
	if strings.Contains(slim, `"sources"`) {
		t.Fatalf("model view still lists sources: %.300s", slim)
	}
	if len(got.Results) < 10 {
		t.Fatalf("first page shows only %d of 30 hits", len(got.Results))
	}

	contentOnly := webSearchResult{Status: "ok", Content: "答案正文", Sources: []string{"https://a.example/x"}}
	data, _ := json.Marshal(contentOnly)
	if slim := webSearchOutputForModel(string(data)); !strings.Contains(slim, "https://a.example/x") {
		t.Fatalf("content-only result lost its sources: %s", slim)
	}
}
