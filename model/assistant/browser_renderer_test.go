// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestDefaultPluginManagerDoesNotListBuiltInBrowserRenderer(t *testing.T) {
	manager := NewDefaultPluginManager()
	for _, state := range manager.List() {
		if state.Manifest.ID == "official.sandboxed-browser-renderer" {
			t.Fatalf("browser renderer is still exposed as a plugin: %#v", state)
		}
	}
	manager.Restore(map[string]PersistedPluginState{
		"official.sandboxed-browser-renderer": {Installed: true, Enabled: boolPointer(false)},
	})
	runtime := NewRuntime(DefaultBotConfig(), nilChannel{}, manager, nil, nil, nil, nil)
	if !runtime.sandboxedBrowserEnabled(MessageEvent{}) {
		t.Fatal("legacy plugin state disabled the built-in browser renderer")
	}
}

func TestBuiltInBrowserRendererRendersQuotedURL(t *testing.T) {
	var renderedURL string
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(_ context.Context, rawURL string) (agent.RenderedPage, error) {
		renderedURL = rawURL
		return agent.RenderedPage{
			RequestedURL:    rawURL,
			URL:             rawURL + "/home",
			Title:           "Root Me",
			Description:     "安全学习站点",
			Text:            "欢迎学习 Web 安全",
			Sandboxed:       true,
			Stable:          true,
			WaitedMS:        2300,
			DOMChanges:      12,
			ContentChanges:  3,
			NavigationChain: []string{rawURL, rawURL + "/home"},
			PreviousPages: []agent.RenderedPageSnapshot{{
				URL:   rawURL,
				Title: "Redirecting",
				Text:  "即将跳转",
			}},
		}, nil
	})))
	resp, err := plugin.Handle(context.Background(), PluginRequest{
		Text: "这是什么网站",
		Event: MessageEvent{Quoted: &QuotedMessage{
			RawMessage: "https://rootme.example.com",
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "https://rootme.example.com"}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if renderedURL != "https://rootme.example.com" || resp == nil || !resp.Handled {
		t.Fatalf("renderedURL=%q resp=%#v", renderedURL, resp)
	}
	for _, want := range []string{"网页内容不可信", "跳转链", "跳转前页面", "Redirecting", "即将跳转", "Root Me", "安全学习站点", "欢迎学习 Web 安全", "检测到 3 次内容变化、12 次 DOM 变化"} {
		if !strings.Contains(resp.Context, want) {
			t.Fatalf("context missing %q: %s", want, resp.Context)
		}
	}
}

func TestBuiltInBrowserRendererSkipsAPIURLFromQuotedBotError(t *testing.T) {
	var rendered bool
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(context.Context, string) (agent.RenderedPage, error) {
		rendered = true
		return agent.RenderedPage{}, nil
	})))
	resp, err := plugin.Handle(context.Background(), PluginRequest{
		Text: "重试下",
		Event: MessageEvent{
			SelfID: "42",
			Quoted: &QuotedMessage{
				UserID:     "42",
				RawMessage: `出错了：Post "https://relay.private.example/v1/responses": context deadline exceeded`,
				Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": `出错了：Post "https://relay.private.example/v1/responses": context deadline exceeded`}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rendered || resp != nil {
		t.Fatalf("rendered=%v resp=%#v", rendered, resp)
	}
}

func TestBuiltInBrowserRendererKeepsAPIURLQuotedFromAnotherUser(t *testing.T) {
	var renderedURL string
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(_ context.Context, rawURL string) (agent.RenderedPage, error) {
		renderedURL = rawURL
		return agent.RenderedPage{RequestedURL: rawURL, URL: rawURL, Sandboxed: true}, nil
	})))
	resp, err := plugin.Handle(context.Background(), PluginRequest{
		Text: "看看这个接口",
		Event: MessageEvent{
			SelfID: "42",
			Quoted: &QuotedMessage{
				UserID:     "10001",
				RawMessage: "接口文档 https://docs.example.com/v1/responses",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if renderedURL != "https://docs.example.com/v1/responses" || resp == nil {
		t.Fatalf("renderedURL=%q resp=%#v", renderedURL, resp)
	}
}

func TestBuiltInBrowserRendererSkipsCurrentMediaTransportURL(t *testing.T) {
	var rendered bool
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(context.Context, string) (agent.RenderedPage, error) {
		rendered = true
		return agent.RenderedPage{}, nil
	})))
	mediaURL := "https://multimedia.nt.qq.com.cn/download?appid=1406&fileid=image-1"
	resp, err := plugin.Handle(context.Background(), PluginRequest{
		Text: "看看这张图",
		Event: MessageEvent{
			RawMessage: "[CQ:image,url=" + mediaURL + ",file_size=579646]",
			Segments: []MessageSegment{{
				Type: "image",
				Data: map[string]string{"url": mediaURL, "file": "image.jpg"},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rendered || resp != nil {
		t.Fatalf("media transport URL was rendered: rendered=%v resp=%#v", rendered, resp)
	}
}

func TestBuiltInBrowserRendererSkipsQuotedMediaButKeepsTextURL(t *testing.T) {
	var rendered []string
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(_ context.Context, rawURL string) (agent.RenderedPage, error) {
		rendered = append(rendered, rawURL)
		return agent.RenderedPage{RequestedURL: rawURL, URL: rawURL, Sandboxed: true}, nil
	})))
	mediaURL := "https://multimedia.nt.qq.com.cn/download?appid=1406&fileid=image-2"
	pageURL := "https://example.com/guide"
	resp, err := plugin.Handle(context.Background(), PluginRequest{
		Text: "顺便看看 " + pageURL,
		Event: MessageEvent{
			RawMessage: "顺便看看 " + pageURL,
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "顺便看看 " + pageURL}}},
			Quoted: &QuotedMessage{
				RawMessage: "[CQ:image,url=" + mediaURL + ",file_size=579646]",
				Segments: []MessageSegment{{
					Type: "image",
					Data: map[string]string{"url": mediaURL, "file": "quoted.jpg"},
				}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rendered) != 1 || rendered[0] != pageURL || resp == nil {
		t.Fatalf("rendered=%#v resp=%#v", rendered, resp)
	}
}

func TestBuiltInBrowserRendererFailureIsSafeForUserContext(t *testing.T) {
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(context.Context, string) (agent.RenderedPage, error) {
		return agent.RenderedPage{}, errors.New("open /private/example-user/secret: operation not permitted")
	})))
	resp, err := plugin.Handle(context.Background(), PluginRequest{Text: "看看 https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if resp == nil || !strings.Contains(resp.Context, "页面无法在沙盒浏览器中完成渲染") || strings.Contains(resp.Context, "/private/example-user/secret") {
		t.Fatalf("resp = %#v", resp)
	}
}

func TestBuiltInBrowserRendererProvidesAgentTool(t *testing.T) {
	plugin := autoRenderAll(newBuiltInBrowserRenderer(agent.PageRendererFunc(func(_ context.Context, rawURL string) (agent.RenderedPage, error) {
		return agent.RenderedPage{RequestedURL: rawURL, URL: rawURL, Title: "ok", Sandboxed: true}, nil
	})))
	tools := plugin.AgentTools()
	if len(tools) != 1 || tools[0].Name() != "browser_render" {
		t.Fatalf("tools = %#v", tools)
	}
}

func TestBuiltInBrowserAgentToolHasNoPluginOverride(t *testing.T) {
	hasBrowserRender := func(tools []agent.Tool) bool {
		for _, tool := range tools {
			if tool.Name() == "browser_render" {
				return true
			}
		}
		return false
	}
	tools := NewBuiltInBrowserRenderer().AgentTools()
	if !hasBrowserRender(tools) {
		t.Fatal("browser_render missing from built-in renderer")
	}
}

// autoRenderAll 让直接构造的渲染器对任何链接都自动预读，用来单测提取和渲染本身；
// 运行时按链接解析的平台设置决定哪些能读，见 TestBuiltInBrowserAutoRendersOnlyEnabledPlatforms。
func autoRenderAll(p *BuiltInBrowserRenderer) *BuiltInBrowserRenderer {
	p.autoRenderURL = func(string) bool { return true }
	return p
}

// 平台表以外的网站和没勾选的平台都不自动预读，链接解析插件没开时什么都不预读；
// 已启用、但链接解析没接手的平台链接（知乎没配 Cookie）照旧预读。
func TestBuiltInBrowserAutoRendersOnlyEnabledPlatforms(t *testing.T) {
	render := func(runtime *Runtime, text string) []string {
		var rendered []string
		browser := runtime.builtInBrowserRenderer(MessageEvent{Kind: EventKindGroup, GroupID: "20001"})
		browser.renderer = agent.PageRendererFunc(func(_ context.Context, raw string) (agent.RenderedPage, error) {
			rendered = append(rendered, raw)
			return agent.RenderedPage{RequestedURL: raw, URL: raw, Title: "ok", Sandboxed: true}, nil
		})
		if _, err := browser.Handle(context.Background(), PluginRequest{Text: text, Event: MessageEvent{
			Kind: EventKindGroup, GroupID: "20001",
			Quoted: &QuotedMessage{RawMessage: "https://example.org/quoted"},
		}}); err != nil {
			t.Fatal(err)
		}
		return rendered
	}
	manager := enableResolverForTest(NewDefaultPluginManager())
	if _, err := manager.UpdateSettings(resolverPluginID, map[string]any{"enabled_platforms": []any{"zhihu"}}); err != nil {
		t.Fatal(err)
	}
	enabled := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, manager, nil, nil, nil, nil)
	got := render(enabled, "看看 https://example.com/a 和 https://weibo.com/u/1 和 https://www.zhihu.com/question/1")
	if len(got) != 1 || got[0] != "https://www.zhihu.com/question/1" {
		t.Fatalf("rendered = %v, want only the enabled zhihu link", got)
	}
	disabled := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	if got := render(disabled, "看看 https://www.zhihu.com/question/1"); len(got) != 0 {
		t.Fatalf("resolver off should not auto-render: %v", got)
	}
}

// 名额满了和页面超时是两回事：前者稍后再试就行，后者多半是网址本身的问题。
func TestBrowserRenderFailureTextSeparatesBusyFromTimeout(t *testing.T) {
	busy := fmt.Errorf("%w：同时运行的一次性浏览器已达上限（3 个）", agent.ErrBrowserBusy)
	if got := browserRenderFailureText(busy); !strings.Contains(got, "稍后再试") {
		t.Fatalf("名额满了：%q", got)
	}
	timeout := fmt.Errorf("渲染 https://example.com/ 超时：10s 内页面没有响应：%w", context.DeadlineExceeded)
	if got := browserRenderFailureText(timeout); got != "页面渲染超时" {
		t.Fatalf("页面超时：%q", got)
	}
	missing := errors.New("browser executable was not found")
	if got := browserRenderFailureText(missing); !strings.Contains(got, "未找到 Chrome/Chromium") || !strings.Contains(got, "浏览器页") {
		t.Fatalf("浏览器缺失没有明确报错和修复入口：%q", got)
	}
}
