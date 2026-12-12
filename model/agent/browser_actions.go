// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/internal/secretmask"
)

// 交互式浏览器的第二批动作：标签页、滚动、按键、前进后退、下拉框、等待和执行脚本。
//
// 这组工具只登记给主人（群成员的工具面里只有一次性隔离的 browser_render，见
// RelationshipPolicy.allowedAgentToolNames），连的是带着主人登录态的浏览器，所以
// 不再设「只读」「不许执行脚本」这类档位：主人在自己浏览器里能做的，机器人替他也
// 能做。每一步照样进操作记录（browser_action），事后查得清。

const (
	defaultBrowserWaitMS = 5_000
	maxBrowserWaitMS     = 30_000
	maxBrowserKeyRepeat  = 20
)

// RepeatableTool 标记「连续两次相同调用不算重复」的工具。
//
// Runner 默认跳过和上一次一模一样的调用，防止模型原地打转；但浏览器这组的结果取决
// 于页面当时的状态：连按两次 PageDown、连点两次「下一页」、隔一会儿再读一次页面，
// 参数一样，结果不一样。
type RepeatableTool interface {
	Tool
	RepeatableCalls() bool
}

func toolNumberParam(description string) map[string]any {
	return describedParam(description, map[string]any{"type": "number"})
}

// numberFromInput 读一个数值参数，第二个返回值说明调用方到底传没传。
func numberFromInput(input map[string]any, key string) (float64, bool) {
	if input == nil {
		return 0, false
	}
	switch value := input[key].(type) {
	case float64:
		return value, true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		parsed, err := value.Float64()
		return parsed, err == nil
	}
	return 0, false
}

// ---- cdpClient 上的真实输入 ----

// navigate 跳转并把加载失败（域名解析不到、连接被拒）当成错误交回去。Page.navigate
// 在这种情况下是「调用成功、结果里带 errorText」，不检查的话模型会读到一张错误页。
//
// Page.navigate 要等到响应头回来才返回。服务器一直不回的话它就一直挂着，所以这里
// 按浏览器超时（机器人配置的 agent_browser_timeout_ms）给它一个硬期限；到期或者
// 任务被取消，就补发 Page.stopLoading 把这次加载掐掉，不让标签页在后台一直转圈。
func (c *cdpClient) navigate(ctx context.Context, pageURL string) error {
	timeout := c.timeout
	if timeout <= 0 {
		timeout = DefaultBrowserTimeoutMS * time.Millisecond
	}
	navCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var result struct {
		ErrorText string `json:"errorText"`
	}
	if err := c.call(navCtx, "Page.navigate", map[string]any{"url": pageURL}, &result); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return err
		}
		c.abortLoading()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("打开 %s 时任务已结束，已停止加载：%w", pageURL, ctxErr)
		}
		return &browserTimeoutError{message: fmt.Sprintf("打开 %s 超时：%s 内页面没有响应，已停止加载。这个网址可能打不开或响应太慢，换个地址或稍后再试", pageURL, timeout)}
	}
	if text := strings.TrimSpace(result.ErrorText); text != "" {
		return fmt.Errorf("打开 %s 失败：%s", pageURL, text)
	}
	return nil
}

// abortLoading 补发 Page.stopLoading。调用方的 ctx 已经结束，所以用自己的短期限；
// 这条命令由浏览器进程处理，页面卡着也回。
func (c *cdpClient) abortLoading() {
	if c == nil || c.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), browserAbortTimeout)
	defer cancel()
	_, _ = c.roundTrip(ctx, "Page.stopLoading", nil)
}

// mouseClick 在视口坐标上按真实鼠标事件点击。el.click() 发出去的事件 isTrusted 为
// false，不少站点的按钮只认真实点击。
func (c *cdpClient) mouseClick(ctx context.Context, x, y float64, button string, clicks int) error {
	if err := c.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil); err != nil {
		return err
	}
	for i := 1; i <= clicks; i++ {
		for _, kind := range []string{"mousePressed", "mouseReleased"} {
			if err := c.call(ctx, "Input.dispatchMouseEvent", map[string]any{
				"type": kind, "x": x, "y": y, "button": button, "clickCount": i,
			}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

type browserKey struct {
	key     string
	code    string
	keyCode int
	text    string
}

var namedBrowserKeys = map[string]browserKey{
	"enter":      {"Enter", "Enter", 13, "\r"},
	"tab":        {"Tab", "Tab", 9, ""},
	"escape":     {"Escape", "Escape", 27, ""},
	"esc":        {"Escape", "Escape", 27, ""},
	"backspace":  {"Backspace", "Backspace", 8, ""},
	"delete":     {"Delete", "Delete", 46, ""},
	"space":      {" ", "Space", 32, " "},
	"arrowup":    {"ArrowUp", "ArrowUp", 38, ""},
	"arrowdown":  {"ArrowDown", "ArrowDown", 40, ""},
	"arrowleft":  {"ArrowLeft", "ArrowLeft", 37, ""},
	"arrowright": {"ArrowRight", "ArrowRight", 39, ""},
	"up":         {"ArrowUp", "ArrowUp", 38, ""},
	"down":       {"ArrowDown", "ArrowDown", 40, ""},
	"left":       {"ArrowLeft", "ArrowLeft", 37, ""},
	"right":      {"ArrowRight", "ArrowRight", 39, ""},
	"home":       {"Home", "Home", 36, ""},
	"end":        {"End", "End", 35, ""},
	"pageup":     {"PageUp", "PageUp", 33, ""},
	"pagedown":   {"PageDown", "PageDown", 34, ""},
}

var browserKeyModifiers = map[string]int{
	"alt": 1, "option": 1,
	"ctrl": 2, "control": 2,
	"meta": 4, "cmd": 4, "command": 4,
	"shift": 8,
}

// parseBrowserKey 把 "Enter"、"PageDown"、"Control+A"、"a" 这类写法拆成按键和修饰键位。
func parseBrowserKey(spec string) (browserKey, int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return browserKey{}, 0, errors.New("key is required")
	}
	parts := strings.Split(spec, "+")
	// "Control++" 这种写法里最后一段是空的，按的是加号本身。
	if strings.HasSuffix(spec, "++") {
		parts = append(parts[:len(parts)-2], "+")
	}
	modifiers := 0
	for _, part := range parts[:len(parts)-1] {
		bit, ok := browserKeyModifiers[strings.ToLower(strings.TrimSpace(part))]
		if !ok {
			return browserKey{}, 0, fmt.Errorf("unknown modifier %q", part)
		}
		modifiers |= bit
	}
	name := strings.TrimSpace(parts[len(parts)-1])
	if name == "" {
		name = parts[len(parts)-1]
	}
	if key, ok := namedBrowserKeys[strings.ToLower(name)]; ok {
		return key, modifiers, nil
	}
	if utf8.RuneCountInString(name) != 1 {
		return browserKey{}, 0, fmt.Errorf("unknown key %q", name)
	}
	r, _ := utf8.DecodeRuneInString(name)
	key := browserKey{key: name, text: name}
	switch {
	case r >= 'a' && r <= 'z':
		key.code = "Key" + strings.ToUpper(name)
		key.keyCode = int(r - 'a' + 'A')
	case r >= 'A' && r <= 'Z':
		key.code = "Key" + name
		key.keyCode = int(r)
	case r >= '0' && r <= '9':
		key.code = "Digit" + name
		key.keyCode = int(r)
	}
	return key, modifiers, nil
}

// pressKey 按一次键，走 Input.dispatchKeyEvent，和真人按键同一条输入管线。
func (c *cdpClient) pressKey(ctx context.Context, spec string) error {
	key, modifiers, err := parseBrowserKey(spec)
	if err != nil {
		return err
	}
	text := key.text
	// 带 Ctrl/Alt/Meta 的组合键是快捷键，不该往输入框里打出字符。
	if modifiers&(1|2|4) != 0 {
		text = ""
	}
	down := map[string]any{
		"type":                  "rawKeyDown",
		"key":                   key.key,
		"code":                  key.code,
		"windowsVirtualKeyCode": key.keyCode,
		"modifiers":             modifiers,
	}
	if text != "" {
		down["type"] = "keyDown"
		down["text"] = text
		down["unmodifiedText"] = text
	}
	if err := c.call(ctx, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return c.call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type":                  "keyUp",
		"key":                   key.key,
		"code":                  key.code,
		"windowsVirtualKeyCode": key.keyCode,
		"modifiers":             modifiers,
	}, nil)
}

// settle 在一次可能引起跳转的输入之后等页面落定：先给一小段时间让跳转开始，再等到
// 文档不在 loading。跳转途中执行上下文会被销毁，这时的报错不算失败。
func (c *cdpClient) settle(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(250 * time.Millisecond):
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := c.evaluate(ctx, `document.readyState`)
		var state string
		if err == nil && json.Unmarshal(raw, &state) == nil && state != "loading" {
			return
		}
		if c.pageFailure() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// pageState 把动作结果和页面当前地址、标题拼在一起交回模型。
func (c *cdpClient) pageState(ctx context.Context, extra map[string]any) (string, error) {
	result := map[string]any{"ok": true}
	for key, value := range extra {
		result[key] = value
	}
	if raw, err := c.evaluate(ctx, `({url: location.href, title: document.title})`); err == nil {
		var page struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &page) == nil {
			result["url"] = page.URL
			result["title"] = page.Title
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// evalLimit 是 browser_eval 这一次脚本最多跑多久：默认一个浏览器超时，模型要求更久
// 时最多放宽到 maxBrowserWaitMS（浏览器超时本身更长时以它为准）。
func (b browserToolBase) evalLimit(requestedMS int) time.Duration {
	limit := b.timeout
	if limit <= 0 {
		limit = DefaultBrowserTimeoutMS * time.Millisecond
	}
	if requestedMS > 0 {
		limit = min(time.Duration(requestedMS)*time.Millisecond, max(limit, maxBrowserWaitMS*time.Millisecond))
	}
	return limit
}

// evaluateScript 和 evaluate 的区别是把页面里抛出的异常当错误交回去，而不是返回 null。
// timeout 大于零时交给 V8：同步执行超过它就被就地打断。
func (c *cdpClient) evaluateScript(ctx context.Context, expression string, timeout time.Duration) (json.RawMessage, error) {
	var out struct {
		Result struct {
			Type        string          `json:"type"`
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	params := map[string]any{
		"expression":    expression,
		"awaitPromise":  true,
		"returnByValue": true,
		"userGesture":   true,
	}
	if timeout > 0 {
		params["timeout"] = timeout.Milliseconds()
	}
	started := time.Now()
	if err := c.call(ctx, "Runtime.evaluate", params, &out); err != nil {
		// V8 按 timeout 打断脚本时，Chrome 回的是一条命令错误：不等 Promise 时是
		// 「Execution was terminated」，等 Promise（awaitPromise）时只有一句
		// 「Internal error」，只能靠「到点才回」认出来。
		var remote *cdpRemoteError
		if timeout > 0 && errors.As(err, &remote) && (strings.Contains(remote.message, "Execution was terminated") ||
			(strings.Contains(remote.message, "Internal error") && time.Since(started) >= timeout-50*time.Millisecond)) {
			return nil, fmt.Errorf("脚本 %s 内没有跑完，已中断（检查有没有死循环，或者用 timeout_ms 放宽）", timeout)
		}
		return nil, err
	}
	if details := out.ExceptionDetails; details != nil {
		message := strings.TrimSpace(details.Text)
		if details.Exception != nil && strings.TrimSpace(details.Exception.Description) != "" {
			message = strings.TrimSpace(details.Exception.Description)
		}
		return nil, fmt.Errorf("脚本抛出异常：%s", message)
	}
	if len(out.Result.Value) == 0 {
		if out.Result.Type == "undefined" || out.Result.Description == "" {
			return []byte("null"), nil
		}
		// 函数、Symbol 这类不能按值返回的结果，给个描述比给个 null 有用。
		return json.Marshal(out.Result.Description)
	}
	return compactCDPValue(out.Result.Value), nil
}

// ---- 标签页 ----

type BrowserTabsTool struct {
	base browserToolBase
}

func (t *BrowserTabsTool) Name() string { return t.base.toolPrefix + "browser_tabs" }

func (t *BrowserTabsTool) Description() string {
	return `列出、切换、关闭或新开浏览器标签页；切换后其他浏览器工具作用在那一页。`
}

func (t *BrowserTabsTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"action"}, map[string]any{
		"action": toolEnumParam("close 省略 tab_id 时关当前页", "list", "switch", "close", "new"),
		"tab_id": toolStringParam("标签页 ID，来自 list"),
		"url":    toolStringParam("new 专用，默认空白页"),
	})
}

func (t *BrowserTabsTool) RepeatableCalls() bool { return true }

func (t *BrowserTabsTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	action := strings.ToLower(stringFromInput(input, "action"))
	tabID := stringFromInput(input, "tab_id")
	callCtx, cancel := context.WithTimeout(ctx, t.base.timeout)
	defer cancel()
	switch action {
	case "new":
		pageURL := firstNonEmptyString(stringFromInput(input, "url"), "about:blank")
		if err := t.base.checkURL(pageURL); err != nil {
			return "", err
		}
		// 赋给具名的 err 而不是在这个块里另声明一个：releaseWith 要改写的是返回值。
		var client *cdpClient
		client, err = t.base.pageClient(ctx, true)
		if err != nil {
			return "", err
		}
		defer t.base.releaseWith(client, &err, recoverDiscard, "打开 "+pageURL+" 后")
		if pageURL != "about:blank" {
			if err := t.base.load(ctx, client, pageURL, true); err != nil {
				return "", err
			}
		}
		return client.pageState(ctx, map[string]any{"tab_id": t.base.session.active()})
	case "list", "":
		return t.list(callCtx)
	case "switch", "close":
	default:
		return "", fmt.Errorf("unsupported action %q", action)
	}
	baseURL, err := t.base.endpoint(callCtx)
	if err != nil {
		return "", err
	}
	if action == "close" && tabID == "" {
		tabID = t.base.session.active()
	}
	if tabID == "" {
		return "", errors.New("tab_id is required")
	}
	targets, err := listBrowserTargets(callCtx, baseURL)
	if err != nil {
		return "", err
	}
	var found *browserTarget
	for i := range targets {
		if targets[i].ID == tabID && targets[i].Type == "page" {
			found = &targets[i]
			break
		}
	}
	if found == nil {
		return "", fmt.Errorf("没有 ID 为 %s 的标签页，先用 action=list 查一下", tabID)
	}
	if t.base.userTab(tabID) {
		return "", errors.New("这个标签是主人自己在画面里开的，不能切过去也不能关；要用就 action=new 开一个新标签")
	}
	if action == "close" {
		if err := browserTargetCommand(callCtx, baseURL, "close", tabID); err != nil {
			return "", err
		}
		if t.base.session.active() == tabID {
			t.base.session.setActive("")
		}
		return t.list(callCtx)
	}
	// 切到前台是给看实时画面的人看的；模型那一侧靠 session 记住操作的是哪一页。
	_ = browserTargetCommand(callCtx, baseURL, "activate", tabID)
	t.base.session.setActive(tabID)
	body, err := json.Marshal(map[string]any{"ok": true, "tab_id": tabID, "url": found.URL, "title": found.Title})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (t *BrowserTabsTool) list(ctx context.Context) (string, error) {
	baseURL, err := t.base.endpoint(ctx)
	if err != nil {
		return "", err
	}
	targets, err := listBrowserTargets(ctx, baseURL)
	if err != nil {
		return "", err
	}
	active := t.base.session.active()
	tabs := make([]map[string]any, 0, len(targets))
	for _, target := range targets {
		// 主人自己开的标签不列出来：列出来模型就会想切过去。
		if target.Type != "page" || t.base.userTab(target.ID) {
			continue
		}
		tabs = append(tabs, map[string]any{
			"tab_id": target.ID,
			"url":    target.URL,
			"title":  target.Title,
			"active": target.ID == active,
		})
	}
	body, err := json.Marshal(map[string]any{"tabs": tabs})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// browserTargetCommand 调 DevTools 的 /json/activate 与 /json/close。
func browserTargetCommand(ctx context.Context, baseURL, command, targetID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/json/"+command+"/"+url.PathEscape(targetID), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return browserConnectError(baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("browser cdp %s failed: HTTP %d", command, resp.StatusCode)
	}
	return nil
}

// ---- 滚动 ----

type BrowserScrollTool struct {
	base browserToolBase
}

func (t *BrowserScrollTool) Name() string { return t.base.toolPrefix + "browser_scroll" }

func (t *BrowserScrollTool) Description() string {
	return `滚动页面，或把某个元素滚进视口。`
}

func (t *BrowserScrollTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"direction": toolEnumParam("", "down", "up", "top", "bottom"),
		"amount":    toolIntParam("up/down 的像素数，默认约一屏"),
		"selector":  toolStringParam("单独给时滚进视口；配 direction 时滚这个容器"),
	})
}

func (t *BrowserScrollTool) RepeatableCalls() bool { return true }

func (t *BrowserScrollTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	direction := strings.ToLower(stringFromInput(input, "direction"))
	selector := stringFromInput(input, "selector")
	if direction == "" && selector == "" {
		direction = "down"
	}
	switch direction {
	case "", "down", "up", "top", "bottom":
	default:
		return "", fmt.Errorf("unsupported direction %q", direction)
	}
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	expr := fmt.Sprintf(`(() => {
const selector = %s, direction = %s, amount = %d;
const el = selector ? document.querySelector(selector) : null;
if (selector && !el) return {ok:false, error:"selector not found"};
if (el && !direction) {
  el.scrollIntoView({block:"center", inline:"nearest"});
} else {
  const box = el || document.scrollingElement || document.documentElement;
  const step = amount > 0 ? amount : Math.round((el ? el.clientHeight : window.innerHeight) * 0.85);
  const top = direction === "top" ? 0 : direction === "bottom" ? box.scrollHeight
    : box.scrollTop + (direction === "up" ? -step : step);
  if (el) el.scrollTo({top, behavior:"instant"}); else window.scrollTo({top, behavior:"instant"});
}
const box = el && direction ? el : (document.scrollingElement || document.documentElement);
const viewport = el && direction ? el.clientHeight : window.innerHeight;
return {
  ok: true,
  scroll_y: Math.round(box.scrollTop),
  scroll_height: Math.round(box.scrollHeight),
  viewport_height: Math.round(viewport),
  at_top: box.scrollTop <= 1,
  at_bottom: box.scrollTop + viewport >= box.scrollHeight - 2
};
})()`, jsString(selector), jsString(direction), intFromInput(input, "amount", 0))
	raw, err := client.evaluate(ctx, expr)
	if err != nil {
		return "", err
	}
	if t.base.sandbox {
		var scrolled map[string]any
		if json.Unmarshal(raw, &scrolled) == nil && scrolled["ok"] == true {
			return t.base.sandboxState(ctx, client, 0, map[string]any{"scrolled": scrolled})
		}
	}
	return string(raw), nil
}

// ---- 按键 ----

type BrowserPressKeyTool struct {
	base browserToolBase
}

func (t *BrowserPressKeyTool) Name() string { return t.base.toolPrefix + "browser_press_key" }

func (t *BrowserPressKeyTool) Description() string {
	return `按键盘键，走真实按键事件，支持组合键。`
}

func (t *BrowserPressKeyTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"key"}, map[string]any{
		"key":      toolStringParam("键名，如 Enter、ArrowDown、Control+A"),
		"selector": toolStringParam("先聚焦的元素，默认当前焦点"),
		"repeat":   toolIntParam("连按次数，默认 1，最多 20"),
	})
}

func (t *BrowserPressKeyTool) RepeatableCalls() bool { return true }

func (t *BrowserPressKeyTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	key := rawStringFromInput(input, "key")
	if _, _, err := parseBrowserKey(key); err != nil {
		return "", err
	}
	repeat := intFromInput(input, "repeat", 1)
	if repeat < 1 {
		repeat = 1
	}
	if repeat > maxBrowserKeyRepeat {
		repeat = maxBrowserKeyRepeat
	}
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	if selector := stringFromInput(input, "selector"); selector != "" {
		raw, err := client.evaluate(ctx, fmt.Sprintf(`(() => {
const el = document.querySelector(%s);
if (!el) return false;
el.scrollIntoView({block:"center", inline:"center"});
el.focus();
return true;
})()`, jsString(selector)))
		if err != nil {
			return "", err
		}
		var ok bool
		if json.Unmarshal(raw, &ok) != nil || !ok {
			return `{"ok":false,"error":"selector not found"}`, nil
		}
	}
	for i := 0; i < repeat; i++ {
		if err := client.pressKey(ctx, key); err != nil {
			return "", err
		}
	}
	client.settle(ctx)
	if t.base.sandbox {
		return t.base.sandboxState(ctx, client, 0, map[string]any{"key": strings.TrimSpace(key), "repeat": repeat})
	}
	return client.pageState(ctx, map[string]any{"key": strings.TrimSpace(key), "repeat": repeat})
}

// ---- 前进、后退、刷新 ----

type BrowserNavigateTool struct {
	base browserToolBase
}

func (t *BrowserNavigateTool) Name() string { return t.base.toolPrefix + "browser_navigate" }

func (t *BrowserNavigateTool) Description() string {
	return `当前标签页后退、前进或刷新，返回新页面文本。`
}

func (t *BrowserNavigateTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"action"}, map[string]any{
		"action": toolEnumParam("", "back", "forward", "reload"),
	})
}

func (t *BrowserNavigateTool) RepeatableCalls() bool { return true }

func (t *BrowserNavigateTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	action := strings.ToLower(stringFromInput(input, "action"))
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	switch action {
	case "reload":
		if err := client.call(ctx, "Page.reload", map[string]any{}, nil); err != nil {
			return "", err
		}
	case "back", "forward":
		var history struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID int `json:"id"`
			} `json:"entries"`
		}
		if err := client.call(ctx, "Page.getNavigationHistory", map[string]any{}, &history); err != nil {
			return "", err
		}
		next := history.CurrentIndex - 1
		if action == "forward" {
			next = history.CurrentIndex + 1
		}
		if next < 0 || next >= len(history.Entries) {
			return "", fmt.Errorf("当前标签页没有可以%s的页面", map[string]string{"back": "后退", "forward": "前进"}[action])
		}
		if err := client.call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": history.Entries[next].ID}, nil); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported action %q", action)
	}
	client.settle(ctx)
	_ = client.waitReady(ctx)
	return t.base.pageSnapshot(ctx, client, "", 0)
}

// ---- 下拉框 ----

type BrowserSelectTool struct {
	base browserToolBase
}

func (t *BrowserSelectTool) Name() string { return "browser_select" }

func (t *BrowserSelectTool) Description() string {
	return `在 <select> 下拉框里选一项。`
}

func (t *BrowserSelectTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"selector"}, map[string]any{
		"selector":       toolStringParam("<select> 的 CSS 选择器"),
		"value":          toolStringParam("option 的 value"),
		"label":          toolStringParam("option 的显示文字，与 value 二选一"),
		"options_offset": toolIntParam("没找到选项时列出的候选没给完，照抄上次的 next_options_offset 接着看"),
	})
}

// browserSelectMiss 是没找到选项时的结果：候选整条分页，装不下的照 next_options_offset
// 续看。以前只列前 50 个。
type browserSelectMiss struct {
	OK                bool                `json:"ok"`
	Error             string              `json:"error"`
	OptionsOffset     int                 `json:"options_offset,omitempty"`
	TotalOptions      int                 `json:"total_options"`
	NextOptionsOffset int                 `json:"next_options_offset,omitempty"`
	ReadNotice        string              `json:"read_notice,omitempty"`
	Options           []map[string]string `json:"options"`
}

func browserSelectMissPage(raw []byte, offset, budget int) (string, bool) {
	var miss browserSelectMiss
	if json.Unmarshal(raw, &miss) != nil || miss.OK || len(miss.Options) == 0 {
		return "", false
	}
	if budget <= 0 {
		budget = ToolOutputMaxChars
	}
	all := miss.Options
	offset = min(max(offset, 0), len(all))
	encode := func(end int) (string, bool) {
		page := miss
		page.Options, page.OptionsOffset, page.TotalOptions = all[offset:end], offset, len(all)
		if end < len(all) {
			page.NextOptionsOffset = end
			page.ReadNotice = fmt.Sprintf("候选共 %d 个，这次列到第 %d 个；要看后面的就带 options_offset=%d 再调一次。", len(all), end, end)
		}
		data, _ := json.Marshal(page)
		return string(data), utf8.RuneCount(data) <= budget
	}
	lo, hi := offset+1, len(all)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if _, ok := encode(mid); ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	out, _ := encode(min(lo, len(all)))
	return out, true
}

func (t *BrowserSelectTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	selector := stringFromInput(input, "selector")
	value := rawStringFromInput(input, "value")
	label := stringFromInput(input, "label")
	if selector == "" {
		return "", errors.New("selector is required")
	}
	if value == "" && label == "" {
		return "", errors.New("value or label is required")
	}
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	expr := fmt.Sprintf(`(() => {
const el = document.querySelector(%s);
if (!el) return {ok:false, error:"selector not found"};
if (el.tagName !== "SELECT") return {ok:false, error:"element is not a <select>"};
const value = %s, label = %s;
const options = Array.from(el.options);
const option = options.find(o => value !== "" ? o.value === value : o.text.trim() === label)
  || (label ? options.find(o => o.text.trim().includes(label)) : null);
if (!option) return {ok:false, error:"option not found", options: options.map(o => ({value:o.value, label:o.text.trim()}))};
const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value").set;
setter.call(el, option.value);
el.dispatchEvent(new Event("input", {bubbles:true}));
el.dispatchEvent(new Event("change", {bubbles:true}));
return {ok:true, value: option.value, label: option.text.trim()};
})()`, jsString(selector), jsString(value), jsString(label))
	raw, err := client.evaluate(ctx, expr)
	if err != nil {
		return "", err
	}
	if page, ok := browserSelectMissPage(raw, intFromInput(input, "options_offset", 0), ToolOutputBudget(ctx)); ok {
		return page, nil
	}
	return string(raw), nil
}

// ---- 等待 ----

type BrowserWaitTool struct {
	base browserToolBase
}

func (t *BrowserWaitTool) Name() string { return t.base.toolPrefix + "browser_wait" }

func (t *BrowserWaitTool) Description() string {
	return `等某个元素或文字出现，或单纯等一会儿。超时返回 found=false，不算失败。`
}

func (t *BrowserWaitTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"selector":   toolStringParam("等它可见"),
		"text":       toolStringParam("等页面出现这段文字"),
		"timeout_ms": toolIntParam(fmt.Sprintf("默认 %d，最多 %d；不给 selector/text 时就纯等", defaultBrowserWaitMS, maxBrowserWaitMS)),
	})
}

func (t *BrowserWaitTool) RepeatableCalls() bool { return true }

func (t *BrowserWaitTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	selector := stringFromInput(input, "selector")
	text := stringFromInput(input, "text")
	timeout := intFromInput(input, "timeout_ms", defaultBrowserWaitMS)
	if timeout <= 0 {
		timeout = defaultBrowserWaitMS
	}
	if timeout > maxBrowserWaitMS {
		timeout = maxBrowserWaitMS
	}
	started := time.Now()
	if selector == "" && text == "" {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(timeout) * time.Millisecond):
		}
		return fmt.Sprintf(`{"ok":true,"waited_ms":%d}`, timeout), nil
	}
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	// 单次探测的上限按这次要等的时长放宽：页面忙一阵（比如刚跳转、在跑重脚本）不该
	// 在模型说好的等待时间之内就被当成卡死。
	client.callLimit = max(t.base.timeout, time.Duration(timeout)*time.Millisecond)
	expr := fmt.Sprintf(`(() => {
const selector = %s, text = %s;
if (selector) {
  const el = document.querySelector(selector);
  if (!el) return false;
  const r = el.getBoundingClientRect();
  const style = getComputedStyle(el);
  if (r.width === 0 && r.height === 0) return false;
  if (style.visibility === "hidden" || style.display === "none") return false;
}
if (text && !(document.body && document.body.innerText.includes(text))) return false;
return true;
})()`, jsString(selector), jsString(text))
	deadline := started.Add(time.Duration(timeout) * time.Millisecond)
	for {
		// 等的过程中页面可能正在跳转，执行上下文被销毁时的报错不算失败，下一轮再看；
		// 页面卡死或崩了就不用再等了。
		var raw json.RawMessage
		if t.base.sandbox {
			// 沙箱的内容常在 iframe 里，哪个 frame 里出现都算。
			raw, err = client.evaluateInFrames(ctx, expr)
		} else {
			raw, err = client.evaluate(ctx, expr)
		}
		if failure := client.pageFailure(); failure != nil {
			return "", failure
		}
		if err == nil {
			var found bool
			if json.Unmarshal(raw, &found) == nil && found {
				if t.base.sandbox {
					return t.base.sandboxState(ctx, client, 0, map[string]any{"found": true, "waited_ms": time.Since(started).Milliseconds()})
				}
				return client.pageState(ctx, map[string]any{"found": true, "waited_ms": time.Since(started).Milliseconds()})
			}
		}
		if time.Now().After(deadline) {
			if t.base.sandbox {
				return t.base.sandboxState(ctx, client, 0, map[string]any{"found": false, "waited_ms": time.Since(started).Milliseconds()})
			}
			return client.pageState(ctx, map[string]any{"found": false, "waited_ms": time.Since(started).Milliseconds()})
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// ---- 执行脚本 ----

type BrowserEvalTool struct {
	base browserToolBase
	// results 留着装不下的脚本结果，续读时按 result_id 取，不重跑脚本：脚本可能点按钮、
	// 提交表单，跑第二遍不一定得到同一个结果。
	results browserEvalResults
}

const (
	browserEvalResultTTL     = 10 * time.Minute
	browserEvalResultEntries = 16
)

type browserEvalResult struct {
	text    []rune
	created time.Time
}

// browserEvalResults 是 browser_eval 分页用的结果缓存。零值可用。
type browserEvalResults struct {
	mu      sync.Mutex
	seq     int
	entries map[string]browserEvalResult
}

func (r *browserEvalResults) put(text []rune) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.entries == nil {
		r.entries = map[string]browserEvalResult{}
	}
	oldest := ""
	for id, entry := range r.entries {
		if now.Sub(entry.created) > browserEvalResultTTL {
			delete(r.entries, id)
		} else if oldest == "" || entry.created.Before(r.entries[oldest].created) {
			oldest = id
		}
	}
	if len(r.entries) >= browserEvalResultEntries && oldest != "" {
		delete(r.entries, oldest)
	}
	r.seq++
	id := fmt.Sprintf("eval-%d", r.seq)
	r.entries[id] = browserEvalResult{text: text, created: now}
	return id
}

func (r *browserEvalResults) get(id string) ([]rune, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[id]
	if !ok || time.Since(entry.created) > browserEvalResultTTL {
		return nil, false
	}
	return entry.text, true
}

// browserEvalPage 是一次装不下的脚本结果的一页。
type browserEvalPage struct {
	ResultID   string `json:"result_id"`
	Offset     int    `json:"offset,omitempty"`
	TotalChars int    `json:"total_chars"`
	NextOffset int    `json:"next_offset,omitempty"`
	ReadNotice string `json:"read_notice,omitempty"`
	Result     string `json:"result"`
}

// pagedResult 照 Pi 的做法分页：装得下原样返回，装不下的留在缓存里，按整行一页页给，
// 并写明怎么接着读。以前直接截到上限，后面的结果就没了。
func (t *BrowserEvalTool) pagedResult(ctx context.Context, id string, text []rune, offset int) (string, error) {
	budget := ToolOutputBudget(ctx)
	if budget <= 0 {
		budget = ToolOutputMaxChars
	}
	if id == "" {
		if len(text) <= budget {
			return string(text), nil
		}
		id = t.results.put(text)
	}
	return pageByLines(text, offset, budget, func(chunk string, end int) any {
		page := browserEvalPage{Result: chunk, ResultID: id, Offset: min(max(offset, 0), len(text)), TotalChars: len(text)}
		if end < len(text) {
			page.NextOffset = end
			call, _ := json.Marshal(map[string]any{"result_id": id, "offset": end})
			page.ReadNotice = fmt.Sprintf("脚本结果共 %d 字，这次给到第 %d 字，后面还有 %d 字没给。接着读就调 browser 的 eval，参数 %s，不用再带 script，脚本不会重跑。", len(text), end, len(text)-end, call)
		}
		return page
	})
}

func (t *BrowserEvalTool) Name() string { return "browser_eval" }

func (t *BrowserEvalTool) Description() string {
	return `在当前页面执行 JavaScript，按 JSON 返回结果，Promise 会等完成。`
}

func (t *BrowserEvalTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"script":     toolStringParam("JS 表达式；多条语句包成 (() => {…; return x})()"),
		"result_id":  toolStringParam("续读上次没给完的结果：照抄它的 result_id，配 offset，不填 script"),
		"offset":     toolIntParam("续读位置，照抄上次结果的 next_offset"),
		"timeout_ms": toolIntParam(fmt.Sprintf("默认浏览器超时，最多 %d", maxBrowserWaitMS)),
	})
}

func (t *BrowserEvalTool) RepeatableCalls() bool { return true }

func (t *BrowserEvalTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	if id := stringFromInput(input, "result_id"); id != "" {
		text, ok := t.results.get(id)
		if !ok {
			return "", fmt.Errorf("result_id %s 已过期或不存在（结果只留 %d 分钟）；需要的话重新执行脚本，并在脚本里只取需要的部分", id, int(browserEvalResultTTL.Minutes()))
		}
		return t.pagedResult(ctx, id, text, intFromInput(input, "offset", 0))
	}
	script := rawStringFromInput(input, "script")
	if strings.TrimSpace(script) == "" {
		return "", errors.New("script is required")
	}
	limit := t.base.evalLimit(intFromInput(input, "timeout_ms", 0))
	client, err := t.base.pageClient(ctx, false)
	if err != nil {
		return "", err
	}
	defer t.base.releaseWith(client, &err, recoverKeep, "执行脚本时")
	// 同步的死循环由 V8 按 timeout 就地打断，页面不受影响；一直不结束的 Promise 由
	// 这次调用的上限兜住，再走卡死的恢复。上限比 V8 那一侧多留一秒，同步超时的
	// 情况先拿到 V8 的回话，报的原因更准。
	client.callLimit = limit + time.Second
	raw, err := client.evaluateScript(ctx, script, limit)
	if err != nil {
		return "", err
	}
	// 常驻浏览器带着主人的登录态，脚本读 document.cookie 就能把会话 Cookie 原样交给
	// 模型。当前页面的 Cookie 值在结果里一律只给掩码：模型要的是页面数据，不是会话。
	result := maskCookieValues(string(raw), client.pageCookieValues(ctx))
	return t.pagedResult(ctx, "", []rune(result), 0)
}

// pageCookieValues 取当前页面能看到的 Cookie 值，包括 HttpOnly 的——脚本读不到它们，
// 但页面自己的接口可能把它们回显在响应里。取不到时返回空：Cookie 遮不上不该让
// 整次脚本执行失败，已登记的凭据还有 Runner 那一道。
func (c *cdpClient) pageCookieValues(ctx context.Context) []string {
	var out struct {
		Cookies []struct {
			Value string `json:"value"`
		} `json:"cookies"`
	}
	if err := c.call(ctx, "Network.getCookies", nil, &out); err != nil {
		return nil
	}
	values := make([]string, 0, len(out.Cookies))
	for _, cookie := range out.Cookies {
		values = append(values, cookie.Value)
	}
	return values
}

// maskCookieValues 把文本里出现的 Cookie 值换成掩码。太短的值（1、true、zh-CN）
// 不是会话凭据，换掉只会把正常结果改坏。
func maskCookieValues(text string, values []string) string {
	unique := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if len([]rune(value)) < secretmask.MinKnownLength || seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, value)
	}
	if len(unique) == 0 {
		return text
	}
	// 长的先换，免得一个值是另一个值的前缀时只换掉一半。
	sort.Slice(unique, func(i, j int) bool { return len(unique[i]) > len(unique[j]) })
	pairs := make([]string, 0, len(unique)*2)
	for _, value := range unique {
		pairs = append(pairs, value, secretmask.Mask(value))
	}
	return strings.NewReplacer(pairs...).Replace(text)
}
