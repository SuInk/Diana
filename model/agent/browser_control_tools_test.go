// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/browserctl"
)

// stubBridge 记下下发过的指令，并按预置结果回执。
type stubBridge struct {
	ready   bool
	last    browserctl.Command
	result  browserctl.Result
	failure error
}

func (b *stubBridge) Ready() bool { return b.ready }

func (b *stubBridge) Dispatch(_ context.Context, cmd browserctl.Command) (browserctl.Result, error) {
	b.last = cmd
	if b.failure != nil {
		return browserctl.Result{}, b.failure
	}
	return b.result, nil
}

func browserExtToolNames(t *testing.T, cfg Config) map[string]bool {
	t.Helper()
	registry, err := NewDefaultToolRegistry(cfg)
	if err != nil {
		t.Fatalf("创建注册表失败：%v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	names := map[string]bool{}
	for _, name := range registry.Names() {
		if strings.HasPrefix(name, "browser_ext_") {
			names[name] = true
		}
	}
	return names
}

func TestBrowserControlToolsUnregisteredWithoutBridge(t *testing.T) {
	names := browserExtToolNames(t, Config{WorkDir: t.TempDir()})
	if len(names) != 0 {
		t.Fatalf("没有控制面时不该登记扩展工具，得到 %v", names)
	}
}

func TestBrowserControlToolsRegisteredWithBridge(t *testing.T) {
	names := browserExtToolNames(t, Config{WorkDir: t.TempDir(), BrowserControl: &stubBridge{ready: true}})
	for _, want := range []string{
		"browser_ext_tabs",
		"browser_ext_read",
		"browser_ext_open",
		"browser_ext_click",
		"browser_ext_type",
	} {
		if !names[want] {
			t.Errorf("缺少工具 %s，实际 %v", want, names)
		}
	}
}

func TestBrowserFamilyRoutesExtensionActionsWithTheirOwnTabID(t *testing.T) {
	bridge := &stubBridge{ready: true, result: browserctl.Result{OK: true, Data: json.RawMessage(`{"text":"正文"}`)}}
	registry, err := NewDefaultToolRegistry(Config{WorkDir: t.TempDir(), BrowserControl: bridge})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	for _, name := range registry.PresentedNames() {
		if strings.HasPrefix(name, "browser_ext_") {
			t.Fatalf("extension tool listed separately: %s", name)
		}
	}
	tool, ok := registry.Get("browser")
	if !ok {
		t.Fatal("missing unified browser")
	}
	fields := memberSchema(tool)["properties"].(map[string]any)
	if fields["tab_id"].(map[string]any)["type"] != "string" || fields["extension_tab_id"].(map[string]any)["type"] != "integer" {
		t.Fatalf("wrong tab ID schemas: tab_id=%v extension_tab_id=%v", fields["tab_id"], fields["extension_tab_id"])
	}

	ctx := context.Background()
	if _, err := tool.Run(ctx, map[string]any{"action": "extension_read", "extension_tab_id": float64(7), "connection": "test"}); err != nil {
		t.Fatal(err)
	}
	if bridge.last.Op != browserctl.OpPageRead || bridge.last.TabID != 7 || bridge.last.Connection != "test" {
		t.Fatalf("unexpected extension command: %+v", bridge.last)
	}

	name, input := registry.normalizeFamilyCall("browser_ext_read", map[string]any{"tab_id": float64(9)})
	if name != "browser" || input["action"] != "extension_read" || input["extension_tab_id"] != float64(9) {
		t.Fatalf("old read call did not normalize: %q %v", name, input)
	}
	if _, err := tool.Run(ctx, input); err != nil || bridge.last.TabID != 9 {
		t.Fatalf("old read call did not reach its tab: %+v, %v", bridge.last, err)
	}
	for _, mismatched := range []map[string]any{
		{"action": "extension_click", "tab_id": "9", "selector": "#go"},
		{"action": "screenshot", "extension_tab_id": float64(9)},
	} {
		if _, err := tool.Run(ctx, mismatched); err == nil || !strings.Contains(err.Error(), "extension_tab_id") {
			t.Fatalf("wrong tab ID field was not rejected: %v", err)
		}
	}
	_, conflicting := registry.normalizeFamilyCall("browser_ext_read", map[string]any{"tab_id": float64(9), "extension_tab_id": float64(7)})
	if _, err := tool.Run(ctx, conflicting); err == nil || bridge.last.TabID != 9 {
		t.Fatalf("conflicting tab IDs reached the extension: %+v, %v", bridge.last, err)
	}

	bridge.failure = errors.New("当前扩展只读")
	if _, err := tool.Run(ctx, map[string]any{"action": "extension_click", "selector": "#go", "extension_tab_id": float64(7)}); !errors.Is(err, bridge.failure) {
		t.Fatalf("extension permission result was lost: %v", err)
	}
}

func TestBrowserFamilyShowsExtensionWithoutCDP(t *testing.T) {
	registry, err := NewDefaultToolRegistry(Config{WorkDir: t.TempDir(), BrowserToolsDisabled: true, BrowserControl: &stubBridge{ready: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	tool, ok := registry.Get("browser")
	if !ok {
		t.Fatal("extension actions missing with CDP disabled")
	}
	if schemaEnumAllows(memberSchema(tool)["properties"].(map[string]any)["action"].(map[string]any)["enum"], "screenshot") {
		t.Fatal("extension-only registry offered a CDP screenshot")
	}
	if _, err := tool.Run(context.Background(), map[string]any{"action": "extension_tabs"}); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserControlToolsExcludedFromExtensionScope(t *testing.T) {
	// 共享扩展底座按 ExtensionScope 取字段并算缓存键。控制面句柄不可序列化，
	// 也不该按机器人拆出第二套 MCP 进程，所以必须不在其中。
	cfg := Config{WorkDir: t.TempDir(), BrowserControl: &stubBridge{ready: true}}
	if cfg.ExtensionScope().BrowserControl != nil {
		t.Fatal("ExtensionScope 不该带上控制面句柄")
	}
	if _, err := json.Marshal(cfg.ExtensionScope()); err != nil {
		t.Fatalf("扩展作用域配置必须可序列化：%v", err)
	}
}

func TestBrowserExtReadPassesParamsAndPagesFullText(t *testing.T) {
	bridge := &stubBridge{ready: true, result: browserctl.Result{OK: true, Data: json.RawMessage(`{"text":"正文"}`)}}
	tool := &BrowserExtReadTool{base: browserControlToolBase{root: t.TempDir(), bridge: bridge}}
	out, err := tool.Run(context.Background(), map[string]any{
		"tab_id":   float64(7),
		"selector": "#main",
	})
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if !strings.Contains(out, "正文") {
		t.Fatalf("应把回执原样交给模型，得到 %s", out)
	}
	if bridge.last.Op != browserctl.OpPageRead || bridge.last.TabID != 7 || bridge.last.Selector != "#main" {
		t.Fatalf("指令参数没传对：%+v", bridge.last)
	}
	// 长正文按整行分页，照抄 next_offset 能读完。
	var want strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&want, "第 %d 行\n", i)
	}
	data, _ := json.Marshal(map[string]any{"url": "https://example.com", "text": want.String()})
	bridge.result = browserctl.Result{OK: true, Data: data}
	ctx := WithToolOutputBudget(context.Background(), 800)
	var got strings.Builder
	for offset, calls := 0, 0; ; calls++ {
		if calls > 100 {
			t.Fatal("pagination did not finish")
		}
		out, err := tool.Run(ctx, map[string]any{"tab_id": float64(7), "connection": "test", "offset": offset})
		if err != nil {
			t.Fatal(err)
		}
		var page browserPageSnapshot
		if err := json.Unmarshal([]byte(out), &page); err != nil || len([]rune(out)) > 800 {
			t.Fatalf("bad page %v: %s", err, out)
		}
		got.WriteString(page.Text)
		if page.NextOffset == 0 {
			break
		}
		for _, param := range []string{`"action":"extension_read"`, `"connection":"test"`, `"extension_tab_id":7`, fmt.Sprintf(`"offset":%d`, page.NextOffset)} {
			if !strings.Contains(page.ReadNotice, param) {
				t.Fatalf("read notice missing %s: %s", param, page.ReadNotice)
			}
		}
		offset = page.NextOffset
	}
	if got.String() != want.String() {
		t.Fatal("pages do not add up to the full text")
	}
}

func TestBrowserExtToolsSurfaceBridgeError(t *testing.T) {
	bridge := &stubBridge{failure: errors.New("浏览器控制当前只读，点击、输入和导航都没有授权")}
	tool := &BrowserExtClickTool{base: browserControlToolBase{root: t.TempDir(), bridge: bridge}}
	if _, err := tool.Run(context.Background(), map[string]any{"selector": "#go"}); err == nil ||
		!strings.Contains(err.Error(), "只读") {
		t.Fatalf("控制面拒绝的原因应原样交给模型，得到 %v", err)
	}
}

func TestBrowserControlToolsHaveNoScreenshot(t *testing.T) {
	// 截图要 <all_urls> 级权限，和「只授权白名单站点」冲突，所以这组工具里没有它。
	names := browserExtToolNames(t, Config{WorkDir: t.TempDir(), BrowserControl: &stubBridge{ready: true}})
	if names["browser_ext_screenshot"] {
		t.Fatal("不该登记扩展截图工具")
	}
	if browserctl.KnownOp("page.screenshot") {
		t.Fatal("协议里不该有截图指令")
	}
}

func TestBrowserExtToolsWithoutBridgeExplainThemselves(t *testing.T) {
	tool := &BrowserExtTabsTool{base: browserControlToolBase{root: t.TempDir()}}
	_, err := tool.Run(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatalf("没有控制面时应说清是没启用，得到 %v", err)
	}
}

func TestBrowserToolsDisabledSkipsCDPTools(t *testing.T) {
	registry, err := NewDefaultToolRegistry(Config{WorkDir: t.TempDir(), BrowserToolsDisabled: true})
	if err != nil {
		t.Fatalf("创建注册表失败：%v", err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	for _, name := range InteractiveBrowserToolNames {
		if _, ok := registry.Get(name); ok {
			t.Fatalf("BrowserToolsDisabled 时不该登记 %s", name)
		}
	}
}
