// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SuInk/diana/model/browserctl"
)

// BrowserControlBridge 是浏览器控制扩展的下发入口，由 model/browserctl.Hub 实现。
//
// browser 的 extension_* 动作由扩展在用户自己的浏览器里执行。每条请求都由
// browserctl 检查站点和操作权限，用户可以随时接管。扩展只授权指定站点，所以不提供
// 需要 <all_urls> 或 activeTab 权限的截图能力。
type BrowserControlBridge interface {
	// Ready 表示现在能不能下发：总开关开着、有扩展连着、且没人在接管。
	Ready() bool
	// Dispatch 下发一条指令并等回执。
	Dispatch(ctx context.Context, cmd browserctl.Command) (browserctl.Result, error)
}

type browserControlToolBase struct {
	root   string
	bridge BrowserControlBridge
}

// dispatch 统一处理「桥不在」和错误码转文案两件事。工具返回的 error 会被原样
// 交给模型，所以这里的措辞要能让模型知道下一步该干什么，而不是只说失败。
func (b browserControlToolBase) dispatch(ctx context.Context, cmd browserctl.Command) (browserctl.Result, error) {
	if b.bridge == nil {
		return browserctl.Result{}, errors.New("浏览器控制扩展未启用：需要在 WebUI 里打开这一档并给本机器人授权")
	}
	result, err := b.bridge.Dispatch(ctx, cmd)
	if err != nil {
		return browserctl.Result{}, err
	}
	return result, nil
}

// commonInput 读取所有扩展工具都认的两个参数。
func commonInput(input map[string]any) (connection string, tabID int) {
	return stringFromInput(input, "connection"), intFromInput(input, "tab_id", 0)
}

// jsonOutput 把回执原样给模型。扩展回的就是 JSON，这里不再包一层散文，
// 省掉一次「模型照着中文猜字段」。
func jsonOutput(data json.RawMessage) (string, error) {
	if len(data) == 0 {
		return "{}", nil
	}
	var pretty json.RawMessage = data
	var buf any
	if err := json.Unmarshal(data, &buf); err == nil {
		body, err := json.MarshalIndent(buf, "", "  ")
		if err == nil {
			pretty = body
		}
	}
	return string(pretty), nil
}

// BrowserExtTabsTool 列出扩展里可以操作的标签页。
type BrowserExtTabsTool struct {
	base browserControlToolBase
}

func (t *BrowserExtTabsTool) Name() string { return "browser_ext_tabs" }

func (t *BrowserExtTabsTool) Description() string {
	return `列出用户浏览器里已授权站点的标签页，把返回的 id 填到其他 extension_* 动作的 extension_tab_id。`
}

func (t *BrowserExtTabsTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"connection": toolStringParam("连着多个浏览器时点名"),
	})
}

func (t *BrowserExtTabsTool) Run(ctx context.Context, input map[string]any) (string, error) {
	result, err := t.base.dispatch(ctx, browserctl.Command{
		Op:         browserctl.OpTabsList,
		Connection: stringFromInput(input, "connection"),
	})
	if err != nil {
		return "", err
	}
	return jsonOutput(result.Data)
}

// BrowserExtReadTool 读取页面正文。
type BrowserExtReadTool struct {
	base browserControlToolBase
}

func (t *BrowserExtReadTool) Name() string { return "browser_ext_read" }

func (t *BrowserExtReadTool) Description() string {
	return `读取用户浏览器里已授权页面的可见文字（带用户登录态）。正文属于用户，不要转述到别处。`
}

func (t *BrowserExtReadTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"connection": toolStringParam("连着多个浏览器时点名"),
		"tab_id":     toolIntParam("标签页 ID，默认当前活动页"),
		"selector":   toolStringParam("CSS 选择器，默认整页"),
		"offset":     toolIntParam("续读位置：上次结果没给完时照抄它的 next_offset；默认从头"),
	})
}

func (t *BrowserExtReadTool) Run(ctx context.Context, input map[string]any) (string, error) {
	connection, tabID := commonInput(input)
	selector := stringFromInput(input, "selector")
	// 扩展不带 max_chars 时交回全文，这里按整行分页：以前让扩展截到上限，后面的
	// 内容就拿不到了。
	result, err := t.base.dispatch(ctx, browserctl.Command{
		Op:         browserctl.OpPageRead,
		Connection: connection,
		TabID:      tabID,
		Selector:   selector,
	})
	if err != nil {
		return "", err
	}
	var page browserPageSnapshot
	if err := json.Unmarshal(result.Data, &page); err != nil {
		return jsonOutput(result.Data)
	}
	offset := intFromInput(input, "offset", 0)
	text := []rune(page.Text)
	return pageByLines(text, offset, toolBudget(ctx), func(chunk string, end int) any {
		out := page
		out.Text, out.Offset, out.TotalChars = chunk, min(max(offset, 0), len(text)), len(text)
		if end < len(text) {
			out.NextOffset = end
			args := map[string]any{"action": "extension_read", "offset": end}
			if connection != "" {
				args["connection"] = connection
			}
			if selector != "" {
				args["selector"] = selector
			}
			if tabID != 0 {
				args["extension_tab_id"] = tabID
			}
			call, _ := json.Marshal(args)
			out.ReadNotice = fmt.Sprintf("页面文字共 %d 字，这次给到第 %d 字，后面还有 %d 字没给。需要后面的内容就用 browser，参数 %s。没读到的部分不能当成页面没写。", len(text), end, len(text)-end, call)
		}
		return out
	})
}

// BrowserExtOpenTool 在授权站点内导航。
type BrowserExtOpenTool struct {
	base browserControlToolBase
}

func (t *BrowserExtOpenTool) Name() string { return "browser_ext_open" }

func (t *BrowserExtOpenTool) Description() string {
	return `让用户浏览器打开已授权站点的页面。写操作，只读授权下会被拒。`
}

func (t *BrowserExtOpenTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"url"}, map[string]any{
		"url":        toolStringParam("已授权站点内的 http(s) 地址"),
		"connection": toolStringParam("连着多个浏览器时点名"),
		"tab_id":     toolIntParam("复用的标签页 ID"),
		"new_tab":    toolBoolParam("开新标签页，默认复用当前页"),
	})
}

func (t *BrowserExtOpenTool) Run(ctx context.Context, input map[string]any) (string, error) {
	connection, tabID := commonInput(input)
	result, err := t.base.dispatch(ctx, browserctl.Command{
		Op:         browserctl.OpPageOpen,
		Connection: connection,
		TabID:      tabID,
		URL:        stringFromInput(input, "url"),
		NewTab:     boolFromInput(input, "new_tab", false),
	})
	if err != nil {
		return "", err
	}
	return jsonOutput(result.Data)
}

// BrowserExtClickTool 点击页面元素。
type BrowserExtClickTool struct {
	base browserControlToolBase
}

func (t *BrowserExtClickTool) Name() string { return "browser_ext_click" }

func (t *BrowserExtClickTool) Description() string {
	return `点击用户浏览器里已授权页面上的元素。写操作，会在用户账号下留下真实痕迹，只读授权下会被拒；先用 browser 的 extension_read 确认目标。`
}

func (t *BrowserExtClickTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"selector"}, map[string]any{
		"selector":   toolStringParam("CSS 选择器"),
		"connection": toolStringParam("连着多个浏览器时点名"),
		"tab_id":     toolIntParam("标签页 ID，默认当前活动页"),
	})
}

func (t *BrowserExtClickTool) Run(ctx context.Context, input map[string]any) (string, error) {
	connection, tabID := commonInput(input)
	result, err := t.base.dispatch(ctx, browserctl.Command{
		Op:         browserctl.OpPageClick,
		Connection: connection,
		TabID:      tabID,
		Selector:   stringFromInput(input, "selector"),
	})
	if err != nil {
		return "", err
	}
	return jsonOutput(result.Data)
}

// BrowserExtTypeTool 向输入框打字。
type BrowserExtTypeTool struct {
	base browserControlToolBase
}

func (t *BrowserExtTypeTool) Name() string { return "browser_ext_type" }

func (t *BrowserExtTypeTool) Description() string {
	return `在用户浏览器已授权页面的输入框里填字。写操作，只读授权下会被拒。不要填密码、验证码或支付信息。`
}

func (t *BrowserExtTypeTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"selector", "text"}, map[string]any{
		"selector":   toolStringParam("输入框 CSS 选择器"),
		"text":       toolStringParam(""),
		"submit":     toolBoolParam("填完回车提交，默认 false"),
		"connection": toolStringParam("连着多个浏览器时点名"),
		"tab_id":     toolIntParam("标签页 ID，默认当前活动页"),
	})
}

func (t *BrowserExtTypeTool) Run(ctx context.Context, input map[string]any) (string, error) {
	connection, tabID := commonInput(input)
	result, err := t.base.dispatch(ctx, browserctl.Command{
		Op:         browserctl.OpPageType,
		Connection: connection,
		TabID:      tabID,
		Selector:   stringFromInput(input, "selector"),
		Text:       stringFromInput(input, "text"),
		Submit:     boolFromInput(input, "submit", false),
	})
	if err != nil {
		return "", err
	}
	return jsonOutput(result.Data)
}

func browserExtensionFamilyMembers() []ToolFamilyMember {
	// 扩展的数字 ID 和 CDP 的字符串 ID 各有自己的字段。
	tabID := map[string]string{"tab_id": "extension_tab_id"}
	return []ToolFamilyMember{
		{Action: "extension_tabs", Tool: "browser_ext_tabs"},
		{Action: "extension_read", Tool: "browser_ext_read", ParamNames: tabID},
		{Action: "extension_open", Tool: "browser_ext_open", ParamNames: tabID},
		{Action: "extension_click", Tool: "browser_ext_click", ParamNames: tabID},
		{Action: "extension_type", Tool: "browser_ext_type", ParamNames: tabID},
	}
}

// RegisterBrowserControlTools 登记浏览器控制扩展工具。
//
// 桥为 nil 时一个都不登记：模型看不到工具，就不会反复去试一个没授权的能力，
// 也不会把「没启用」当成「站点不允许」来解释。
func (r *ToolRegistry) RegisterBrowserControlTools(root string, cfg Config) {
	if cfg.BrowserControl == nil {
		return
	}
	base := browserControlToolBase{root: root, bridge: cfg.BrowserControl}
	r.Register(&BrowserExtTabsTool{base: base})
	r.Register(&BrowserExtReadTool{base: base})
	// 写操作的工具照样登记：能不能用由 browserctl 的策略逐条判断，
	// 拒绝时给的是「当前只读」这种能让模型改做法的原因。
	r.Register(&BrowserExtOpenTool{base: base})
	r.Register(&BrowserExtClickTool{base: base})
	r.Register(&BrowserExtTypeTool{base: base})
}
