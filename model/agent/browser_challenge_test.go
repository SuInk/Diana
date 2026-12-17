// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestBrowserVerificationStage(t *testing.T) {
	for _, test := range []struct {
		title, text string
		blocked     bool
	}{
		{"请稍候…", "正在进行安全验证\n由 Cloudflare 提供的性能和安全服务", true},
		{"Just a moment...", "Verifying you are human. This may take a few seconds.", true},
		{"百度安全验证", "", true},
		{"请稍候…", "正在生成报告", false},
		{"Cloudflare 配置指南", "正在进行安全验证\nVerify you are human", false},
		{"新闻", "今天的新闻", false},
	} {
		out, err := browserRenderOutput(RenderedPage{Title: test.title, Text: test.text, URL: "https://example.org"}, "验证", 0, 4096)
		if err != nil {
			t.Fatal(err)
		}
		page := browserRenderPages(out)[0]
		if (page.SourceStage == sourceStageVerification) != test.blocked {
			t.Errorf("%s: %s", test.title, out)
		}
		if test.blocked {
			if page.Text != "" || len(page.FindMatches) != 0 || len(responseSources("", []Step{{Tool: browserRenderToolName, Output: out}})) != 0 {
				t.Errorf("verification counted as source: %s", out)
			}
			if !strings.Contains(researchObservationGuidance(browserRenderToolName, out, 2), "人机验证页") {
				t.Error("missing guidance")
			}
		}
	}
}

func TestRunnerBrowserVerification(t *testing.T) {
	const target = "https://example.org/article"
	const other = "https://example.org/other"
	for _, test := range []struct {
		name                                          string
		dual, disabled, deny, batch, parallel, repeat bool
		maxSteps                                      int
		want                                          string
	}{
		{name: "member sandbox", want: "browser_open"},
		{name: "owner dual sandbox first", dual: true, want: "sandbox_browser_open"},
		{name: "disabled", disabled: true},
		{name: "hook denied", deny: true, want: "browser_open"},
		{name: "sandbox denied without fallback", dual: true, deny: true, want: "sandbox_browser_open"},
		{name: "budget", maxSteps: 1},
		{name: "batch", batch: true, want: "browser_open"},
		{name: "parallel", parallel: true, want: "browser_open"},
		{name: "repeat", repeat: true, want: "browser_open"},
	} {
		t.Run(test.name, func(t *testing.T) {
			render := NewBrowserRenderTool(PageRendererFunc(func(ctx context.Context, url string) (RenderedPage, error) {
				if url == other {
					return RenderedPage{RequestedURL: url, URL: url, Text: "普通正文"}, nil
				}
				return RenderedPage{RequestedURL: url, URL: "https://redirect.example.org", Title: "请稍候…", Text: "正在进行安全验证\nCloudflare"}, nil
			}))
			open := &familyTestTool{name: "browser_open", schema: (&BrowserOpenTool{}).InputSchema()}
			sandbox := &familyTestTool{name: "sandbox_browser_open", schema: open.schema}
			reg := NewToolRegistry(render, open)
			reg.RegisterFamily(BrowserToolFamily())
			if test.dual {
				reg.Register(sandbox)
			}
			if test.disabled {
				reg.DisableTools("disabled", open.name)
			}
			read := func(url string) *llm.GenerateResponse {
				return dispatchReply(true, "browser", map[string]any{"action": "read", "url": url})
			}
			first := read(target)
			if test.batch {
				first = read(other)
				first.ToolCalls[0].Arguments["urls"] = []any{target, "https://example.org/another-challenge"}
			}
			if test.parallel {
				call := read(other).ToolCalls[0]
				call.ID = "other"
				first.ToolCalls = append([]llm.ToolCall{call}, first.ToolCalls...)
			}
			client := &dispatchTestClient{replies: []*llm.GenerateResponse{first}}
			if test.repeat {
				again := read(target)
				again.ToolCalls[0].Arguments["find"] = "测试"
				client.replies = append(client.replies, again)
			}
			client.replies = append(client.replies, &llm.GenerateResponse{Text: "完成"})
			runner, err := NewRunner(client, Config{MaxSteps: test.maxSteps, PlainTextReplyMode: true}, reg)
			if err != nil {
				t.Fatal(err)
			}
			req := Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "读取页面"}}}
			if test.deny {
				req.Hooks.BeforeToolCall = func(_ context.Context, call ToolCallContext) error {
					if call.Tool == test.want {
						return errors.New("blocked")
					}
					return nil
				}
			}
			resp, err := runner.Run(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			var opens []Step
			for _, step := range resp.Steps {
				if strings.HasSuffix(step.Tool, "browser_open") {
					opens = append(opens, step)
				}
			}
			if test.want == "" {
				if len(opens) != 0 || len(resp.Steps) != 1 || resp.Steps[0].Tool != browserRenderToolName {
					t.Fatalf("unexpected steps: %+v", resp.Steps)
				}
				return
			}
			if len(opens) != 1 || opens[0].Tool != test.want || opens[0].Input["url"] != target || opens[0].Skipped != test.deny {
				t.Fatalf("steps: %+v", resp.Steps)
			}
			if test.deny {
				if len(open.inputs)+len(sandbox.inputs) != 0 || opens[0].Error == "" {
					t.Fatalf("ignored hook: %+v", opens)
				}
				return
			}
			if len(open.inputs)+len(sandbox.inputs) != 1 || (len(sandbox.inputs) == 1) != test.dual {
				t.Fatal("wrong browser")
			}
			if len(client.requests) < 2 {
				t.Fatal("no model turn after browser open")
			}
			for _, m := range client.requests[1].Messages {
				if m.Role == llm.RoleUser && strings.Contains(m.Content, "自动切换到") && strings.Contains(m.Content, `{"ok":true}`) {
					return
				}
			}
			t.Fatal("missing interactive observation")
		})
	}
}
