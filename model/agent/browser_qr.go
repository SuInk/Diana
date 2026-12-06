// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// 扫码登录那一页的两个动作：先把拦路的「我已阅读并同意」勾上，再把二维码整块抠下来。
// 二维码本身得真手机去扫，这步帮不了人——能帮的是把码截出来递到主人手里，然后盯着
// 页面等扫完，省得主人再跑一趟控制台。

// browserConsentScript 勾掉还没选的协议复选框：只认框旁边就写着「同意/协议/隐私」
// 字样的，普通勾选框不碰。返回勾了几个。
const browserConsentScript = `(() => {
const WORD = /同意|协议|政策|条款|隐私|须读|agree|consent|terms|policy|privacy/i;
const near = el => {
  let text = "";
  const label = el.closest("label") || (el.id && document.querySelector('label[for="' + el.id + '"]'));
  if (label) text += " " + (label.innerText || "");
  let p = el.parentElement;
  for (let i = 0; p && i < 3; i++, p = p.parentElement) {
    const t = p.innerText || "";
    if (t.length > 220) break;
    text += " " + t;
  }
  return WORD.test(text);
};
let clicked = 0;
const seen = new Set();
for (const el of document.querySelectorAll('input[type=checkbox], [role=checkbox]')) {
  if (seen.has(el)) continue;
  seen.add(el);
  if (el.checked === true || el.getAttribute("aria-checked") === "true" || /(^|\s)(checked|active|selected)(\s|$)/.test(typeof el.className === "string" ? el.className : "")) continue;
  const r = el.getBoundingClientRect();
  if (r.width < 4 || r.height < 4 || r.bottom <= 0 || r.right <= 0 || r.top >= innerHeight || r.left >= innerWidth) continue;
  const cs = getComputedStyle(el);
  if (cs.visibility === "hidden" || cs.display === "none") continue;
  if (!near(el)) continue;
  const x = r.left + r.width / 2, y = r.top + r.height / 2;
  for (const type of ["mousedown", "mouseup", "click"]) {
    el.dispatchEvent(new MouseEvent(type, {bubbles: true, cancelable: true, clientX: x, clientY: y}));
  }
  clicked++;
}
return clicked;
})()`

// browserQRScript 在一帧里找最像登录二维码的那块。返回 null 表示这帧没有。
// 规则：候选是 img/canvas 或类名、id 带 qr/scan/code 的元素，尺寸在二维码常见的
// 60-560px 之间；img/canvas 本体比容器更可信——src、alt 带码样，或者干脆坐在
// 带 qr 名字的容器里。key 是这块内容的身份，轮询时靠它认「码换了一张」。
const browserQRScript = `(() => {
const vw = innerWidth, vh = innerHeight;
const QR = /qr|qrcode|scan|login.?code|code.?img|二維碼|二维码|扫码/i;
const visible = el => {
  const r = el && el.getBoundingClientRect ? el.getBoundingClientRect() : null;
  if (!r || r.width < 60 || r.height < 60 || r.width > 560 || r.height > 560 || r.bottom <= 0 || r.right <= 0 || r.top >= vh || r.left >= vw) return null;
  const cs = getComputedStyle(el);
  if (cs.visibility === "hidden" || cs.display === "none") return null;
  return r;
};
const qrNamed = el => {
  for (let p = el; p; p = p.parentElement) {
    const name = (p.id || "") + " " + (typeof p.className === "string" ? p.className : "") + " " + (p.getAttribute && p.getAttribute("aria-label") || "");
    if (QR.test(name)) return true;
  }
  return false;
};
let best = null;
const offer = (el, r, score, key) => {
  if (!best || score > best.score) best = {x: r.left, y: r.top, w: r.width, h: r.height, score, key};
};
for (const el of document.querySelectorAll("img,canvas")) {
  const r = visible(el);
  if (!r) continue;
  const tag = el.tagName.toLowerCase();
  const meta = ((el.getAttribute("src") || "") + " " + (el.getAttribute("alt") || "") + " " + (el.id || "") + " " + (typeof el.className === "string" ? el.className : "")).toLowerCase();
  const named = qrNamed(el);
  let score = 0;
  if (QR.test(meta)) score += 3;
  if (named) score += 2;
  if (/data:image/.test(meta)) score += 1;
  // 二维码几乎都是正方形：宽高差越大越不像。
  if (Math.abs(r.width - r.height) / Math.max(r.width, r.height) > 0.25) score -= 2;
  if (score < 1) continue;
  let key = tag + ":" + Math.round(r.width) + "x" + Math.round(r.height);
  if (tag === "img") key += ":" + (el.getAttribute("src") || "").length + ":" + (el.getAttribute("src") || "").slice(-64);
  offer(el, r, score, key);
}
// 只有容器名字带码、里面没直接命中 img/canvas 时才拿容器凑数。
if (!best) {
  for (const el of document.querySelectorAll("[class*=qr],[id*=qr],[class*=QR],[id*=QR],[class*=Qr],[id*=Qr],[class*=scan-code],[id*=scan-code]")) {
    const r = visible(el);
    if (!r) continue;
    if (Math.abs(r.width - r.height) / Math.max(r.width, r.height) > 0.3) continue;
    const shot = el.querySelector("img,canvas,svg");
    if (!shot && !(el.innerHTML || "").length) continue;
    offer(el, r, 1, "box:" + Math.round(r.width));
  }
}
if (!best) return null;
// 往外扩一圈边距，截出去的图扫码更好认。
const pad = Math.min(16, best.w * 0.08);
return {x: Math.max(0, best.x - pad), y: Math.max(0, best.y - pad), w: Math.min(vw, best.x + best.w + pad) - Math.max(0, best.x - pad), h: Math.min(vh, best.y + best.h + pad) - Math.max(0, best.y - pad), key: best.key};
})`

// browserQRState 是一帧里二维码的状态：key 对不上说明码换了一张（过期刷新很常见），
// expired 是页面上明写了「失效/过期/请刷新」。
type browserQRState struct {
	Key     string  `json:"key"`
	Expired bool    `json:"expired"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	ox, oy  float64
}

// scanBrowserQR 逐帧跑二维码脚本，拿分数最高的那块（每帧至多返回一个候选）。
func (c *cdpClient) scanBrowserQR(ctx context.Context) (*browserQRState, error) {
	var tree struct {
		FrameTree browserFrameNode `json:"frameTree"`
	}
	if err := c.call(ctx, "Page.getFrameTree", nil, &tree); err != nil {
		return nil, err
	}
	frames := flattenBrowserFrames(tree.FrameTree, nil)
	var best *browserQRState
	for i, f := range frames {
		fr := browserQRState{}
		if i > 0 {
			x, y, w, h, err := c.frameOffset(ctx, f.Frame.ID)
			if err != nil || w < 4 || h < 4 {
				continue
			}
			fr.ox, fr.oy = x, y
		}
		contextID, err := c.frameContext(ctx, f.Frame.ID)
		if err != nil {
			continue
		}
		raw, err := c.evaluateIn(ctx, contextID, "("+browserQRScript+")()")
		if err != nil {
			continue
		}
		var found struct {
			X   float64 `json:"x"`
			Y   float64 `json:"y"`
			W   float64 `json:"w"`
			H   float64 `json:"h"`
			Key string  `json:"key"`
		}
		if json.Unmarshal(raw, &found) != nil || found.Key == "" {
			continue
		}
		fr.Key, fr.X, fr.Y, fr.W, fr.H = found.Key, found.X, found.Y, found.W, found.H
		// 「二维码已失效，点击刷新」式遮罩只看盖在码中心点上方、大小差不多的那几层：
		// 整页正文里带「刷新」字样的页面太多了，不能当过期。
		dead, err := c.evaluateIn(ctx, contextID, fmt.Sprintf(`(() => {
const els = document.elementsFromPoint(%f, %f);
for (const el of els.slice(0, 4)) {
  const r = el.getBoundingClientRect();
  if (r.width > %f * 2.5 || r.height > %f * 2.5) continue;
  const t = (el.innerText || "") + " " + (typeof el.className === "string" ? el.className : "");
  if (/失效|过期|刷新|重新加载|expired|refresh/i.test(t.slice(0, 120))) return true;
}
return false;
})()`, fr.X+fr.W/2, fr.Y+fr.H/2, fr.W, fr.H))
		if err == nil {
			var hit bool
			if json.Unmarshal(dead, &hit) == nil && hit {
				fr.Expired = true
			}
		}
		if best == nil || fr.W*fr.H > best.W*best.H {
			best = &fr
		}
	}
	return best, nil
}

// clickBrowserConsent 逐帧勾协议复选框。登录页一般都在主文档，iframe 也顺手扫一遍，
// 没勾选态返回 0。
func (c *cdpClient) clickBrowserConsent(ctx context.Context) int {
	var tree struct {
		FrameTree browserFrameNode `json:"frameTree"`
	}
	if err := c.call(ctx, "Page.getFrameTree", nil, &tree); err != nil {
		return 0
	}
	clicked := 0
	for _, f := range flattenBrowserFrames(tree.FrameTree, nil) {
		contextID, err := c.frameContext(ctx, f.Frame.ID)
		if err != nil {
			continue
		}
		raw, err := c.evaluateIn(ctx, contextID, browserConsentScript)
		if err != nil {
			continue
		}
		var n int
		if json.Unmarshal(raw, &n) == nil {
			clicked += n
		}
	}
	return clicked
}

// captureQRClip 把二维码那块按主视口坐标截下来，返回 data URL。
func (c *cdpClient) captureQRClip(ctx context.Context, qr *browserQRState) (string, error) {
	var result struct {
		Data string `json:"data"`
	}
	err := c.call(ctx, "Page.captureScreenshot", map[string]any{
		"format": "png", "fromSurface": true,
		"clip": map[string]any{
			"x": math.Max(0, qr.ox+qr.X), "y": math.Max(0, qr.oy+qr.Y),
			"width": math.Max(1, qr.W), "height": math.Max(1, qr.H), "scale": 1,
		},
	}, &result)
	if err != nil || result.Data == "" {
		return "", fmt.Errorf("截二维码失败")
	}
	return "data:image/png;base64," + result.Data, nil
}

// BrowserQRCode 是扫码登录页的一次识别结果。
type BrowserQRCode struct {
	Found          bool
	ConsentClicked int
	Image          string // data:image/png;base64,... 形式的二维码截图
	URL            string
}

// TryBuiltinBrowserQR 认当前标签页上的登录二维码：先勾掉没选的协议复选框，再等一
// 拍让码重画，最后找到二维码块并裁成一张图。页面上没认到码返回 nil。
func TryBuiltinBrowserQR(ctx context.Context, bridge BuiltinBrowserBridge, sessionKey string, timeout time.Duration) *BrowserQRCode {
	if bridge == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = DefaultBrowserTimeoutMS * time.Millisecond
	}
	endpoint, err := bridge.Endpoint(ctx)
	if err != nil || strings.TrimSpace(endpoint) == "" {
		return nil
	}
	base := browserToolBase{timeout: timeout, session: browserTabs.session(sessionKey), tabs: browserTabs}
	client, err := base.captchaClient(ctx, strings.TrimRight(endpoint, "/"))
	if err != nil {
		return nil
	}
	defer client.Close()
	consent := client.clickBrowserConsent(ctx)
	if consent > 0 {
		// 勾完协议很多页面才把码画出来，给一点重绘时间。
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(800 * time.Millisecond):
		}
	}
	qr, err := client.scanBrowserQR(ctx)
	if err != nil || qr == nil {
		return nil
	}
	image, err := client.captureQRClip(ctx, qr)
	if err != nil {
		return nil
	}
	var page struct {
		URL string `json:"url"`
	}
	if raw, err := client.evaluate(ctx, `({url: location.href})`); err == nil {
		_ = json.Unmarshal(raw, &page)
	}
	return &BrowserQRCode{Found: true, ConsentClicked: consent, Image: image, URL: page.URL}
}

// WatchBuiltinBrowserQR 盯住扫码页等人扫完：页面跳走（登录成功最常见）或二维码
// 组件消失算扫完；码的 key 变了或页面写明失效，就重截一张交给 refresh 换图。
// 返回 "done"/"expired"/"cancelled"，由调用方映射成交接结果。
func WatchBuiltinBrowserQR(ctx context.Context, bridge BuiltinBrowserBridge, sessionKey string, timeout time.Duration, refresh func(image string) bool) string {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpoint, err := bridge.Endpoint(ctx)
	if err != nil || strings.TrimSpace(endpoint) == "" {
		return "cancelled"
	}
	base := browserToolBase{timeout: DefaultBrowserTimeoutMS * time.Millisecond, session: browserTabs.session(sessionKey), tabs: browserTabs}
	client, err := base.captchaClient(ctx, strings.TrimRight(endpoint, "/"))
	if err != nil {
		return "cancelled"
	}
	defer client.Close()
	var start struct {
		URL string `json:"url"`
	}
	if raw, err := client.evaluate(ctx, `({url: location.href})`); err == nil {
		_ = json.Unmarshal(raw, &start)
	}
	// done 是「别盯了」：自己到点算 expired，被调用方取消（新一轮顶上来、浏览器没了）
	// 算 cancelled，调用方不该再发「没人扫」的提示。
	done := func() string {
		if errors.Is(ctx.Err(), context.Canceled) {
			return "cancelled"
		}
		return "expired"
	}
	lastKey := ""
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return done()
		case <-time.After(2 * time.Second):
		}
		var page struct {
			URL string `json:"url"`
		}
		if raw, err := client.evaluate(ctx, `({url: location.href})`); err == nil {
			_ = json.Unmarshal(raw, &page)
		}
		if client.navigationObserved.Load() || (start.URL != "" && page.URL != "" && page.URL != start.URL) {
			return "done"
		}
		qr, err := client.scanBrowserQR(ctx)
		if err != nil {
			continue
		}
		if qr == nil {
			// 码没了：扫码成功页面自己收掉最常见，少数是组件整页重画——再等一轮确认。
			select {
			case <-ctx.Done():
				return done()
			case <-time.After(1500 * time.Millisecond):
			}
			again, err := client.scanBrowserQR(ctx)
			if err == nil && again == nil {
				return "done"
			}
			continue
		}
		if lastKey == "" {
			lastKey = qr.Key
			continue
		}
		if qr.Key != lastKey || qr.Expired {
			lastKey = qr.Key
			if image, err := client.captureQRClip(ctx, qr); err == nil && refresh != nil {
				refresh(image)
			}
		}
	}
	return done()
}
