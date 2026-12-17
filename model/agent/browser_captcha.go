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
	"sync"
	"time"
)

// 自动过人机验证。
//
// 能做的和不能做的分得很开：
//   - 勾选框类（reCAPTCHA「我不是机器人」、Cloudflare Turnstile、hCaptcha、页面自绘的
//     验证复选框）：用真实鼠标点它的确认框。这类组件看的是浏览器信誉，点在真 Chrome
//     上相当大概率直接过。
//   - 「拖到最右」的简单滑块：匀速+轻微抖动拖过去。
//   - 图片点选、缺口拼图、滑块对图（极验、腾讯 tcaptcha）：做不到就是做不到——没有
//     视觉的话缺口位置算不出来。认出来就如实回报，让模型改走 browser_handoff 请主人。
//
// 验证码组件几乎都在跨域 iframe 里：靠 Page.getFrameTree + createIsolatedWorld 逐个
// frame 扫描，frameOffset 把里面的坐标换算回主视口，点击照旧走 Input.dispatchMouseEvent，
// 和模型按截图坐标点是同一条输入管线。

const (
	captchaKindRecaptcha = "recaptcha"
	captchaKindTurnstile = "turnstile"
	captchaKindHCaptcha  = "hcaptcha"
	captchaKindGeeTest   = "geetest"
	captchaKindTencent   = "tencent"
	captchaKindMTCaptcha = "mtcaptcha"
	captchaKindGeneric   = "generic"
	captchaKindSlider    = "slider"
	captchaKindPuzzle    = "puzzle"
)

// captchaKindName 是写给模型看的供应商名。
func captchaKindName(kind string) string {
	switch kind {
	case captchaKindRecaptcha:
		return "reCAPTCHA"
	case captchaKindTurnstile:
		return "Cloudflare Turnstile"
	case captchaKindHCaptcha:
		return "hCaptcha"
	case captchaKindGeeTest:
		return "极验"
	case captchaKindTencent:
		return "腾讯验证码"
	case captchaKindMTCaptcha:
		return "MTCaptcha"
	case captchaKindSlider, captchaKindPuzzle:
		return "滑块"
	default:
		return "人机验证"
	}
}

// classifyCaptchaFrameURL 按 iframe 地址认供应商。challenge=true 的帧装着的是挑图、
// 拼图那一层：它的出现本身意味着验证已经升级成自动点不动的形态。
func classifyCaptchaFrameURL(rawURL string) (kind string, challenge bool) {
	u := strings.ToLower(rawURL)
	switch {
	case strings.Contains(u, "recaptcha"):
		if strings.Contains(u, "bframe") {
			return captchaKindRecaptcha, true
		}
		return captchaKindRecaptcha, false
	case strings.Contains(u, "challenges.cloudflare.com"):
		return captchaKindTurnstile, false
	case strings.Contains(u, "hcaptcha.com"):
		if strings.Contains(u, "frame=challenge") {
			return captchaKindHCaptcha, true
		}
		return captchaKindHCaptcha, false
	case strings.Contains(u, "geetest"):
		return captchaKindGeeTest, true
	case strings.Contains(u, "mtcaptcha"):
		return captchaKindMTCaptcha, true
	// 腾讯只认它的真实域名：裸 "tcaptcha" 会撞上 mtcaptcha.com。
	case strings.Contains(u, "turing.captcha.qcloud.com"), strings.Contains(u, "tcaptcha.qq.com"), strings.Contains(u, "t.captcha.qq.com"):
		return captchaKindTencent, true
	}
	return "", false
}

// browserCaptchaScan 是一帧的扫描结果：能点的勾选框、滑块、升级出来的挑战层、
// 已经写好 token 的 response 字段（组件放行时会自动填，认它最稳）。
type browserCaptchaScan struct {
	Checkboxes []captchaBox    `json:"checkboxes"`
	Checked    bool            `json:"checked"`
	Sliders    []captchaSlider `json:"sliders"`
	Challenge  bool            `json:"challenge"`
	Tokens     int             `json:"tokens"`
}

type captchaBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type captchaSlider struct {
	HX     float64 `json:"hx"`
	HY     float64 `json:"hy"`
	HW     float64 `json:"hw"`
	HH     float64 `json:"hh"`
	TX     float64 `json:"tx"`
	TY     float64 `json:"ty"`
	TW     float64 `json:"tw"`
	TH     float64 `json:"th"`
	Puzzle bool    `json:"puzzle"`
	Done   bool    `json:"done"`
}

// browserCaptchaScanScript 在一帧的隔离环境里跑。trusted 为 true 时（这个帧的地址
// 本身就是验证码供应商）帧里任何 checkbox 都收；否则要求候选坐在 captcha 味的容器里，
// 免得把页面上「记住我」「同意条款」这类普通复选框当验证点掉。
const browserCaptchaScanScript = `((trusted) => {
const vw = innerWidth, vh = innerHeight;
const out = {checkboxes: [], checked: false, sliders: [], challenge: false, tokens: 0};
const visible = el => {
  const r = el && el.getBoundingClientRect ? el.getBoundingClientRect() : null;
  if (!r || r.width < 4 || r.height < 4 || r.bottom <= 0 || r.right <= 0 || r.top >= vh || r.left >= vw) return null;
  const cs = getComputedStyle(el);
  if (cs.visibility === "hidden" || cs.display === "none") return null;
  return r;
};
const CAP = /captcha|turnstile|vdcode|nc[_-]?\d|geetest|cf-chl|verify|vd\d/i;
const scoped = el => {
  for (let p = el; p; p = p.parentElement) {
    const name = (p.id || "") + " " + (typeof p.className === "string" ? p.className : "");
    if (CAP.test(name)) return true;
  }
  return false;
};
const isChecked = el => !!el && (el.checked === true || el.getAttribute("aria-checked") === "true" ||
  /(^|\s)(recaptcha-checkbox-checked|checked|success|done)(\s|$)/.test(typeof el.className === "string" ? el.className : ""));
const seen = new Set();
const addBox = (el, force) => {
  if (!el || seen.has(el)) return;
  const r = visible(el);
  if (!r) return;
  if (!force && !trusted && !scoped(el)) return;
  seen.add(el);
  if (isChecked(el)) { out.checked = true; return; }
  out.checkboxes.push({x: r.left, y: r.top, w: r.width, h: r.height});
};
// 各家自己的锚点：认到就是验证码，不再要求外层容器像。
for (const sel of ["#recaptcha-anchor", "#checkbox[aria-checked]", ".recaptcha-checkbox", ".hcaptcha-checkbox", ".cb-lb", "label.ctp-checkbox-label"]) {
  document.querySelectorAll(sel).forEach(el => addBox(el, true));
}
for (const el of document.querySelectorAll("[role=checkbox], input[type=checkbox]")) addBox(el, false);
// 点击完成验证式按钮：验证码容器里、按钮字样。
for (const el of document.querySelectorAll("button,[role=button],input[type=button],.geetest_radar_tip,[class*=verify-btn],[class*=verify_btn]")) {
  if (!trusted && !scoped(el)) continue;
  const t = (el.innerText || el.getAttribute("aria-label") || el.value || "").replace(/\s+/g, " ").trim();
  if (!/点击|验证|开始|verify|human|start/i.test(t)) continue;
  addBox(el, true);
}
// 滑块：小把手 + 明显更宽的轨道祖先。容器里出现 canvas/拼图块就当缺口型，不自动拖。
const DONE = /验证通过|验证成功|已通过|校验通过|succeeded|success|passed|completed/i;
const seenSlider = new Set();
for (const el of document.querySelectorAll("[class*=slider],[id*=slider],[class*=drag],[id*=drag],[role=slider],[class*=nc_iconfont],[id*=nc_],[class*=slide-btn],[class*=slide_btn],[class*=handler]")) {
  if (seen.has(el) || seenSlider.has(el)) continue;
  const r = visible(el);
  if (!r || r.width > 100 || r.height > 100 || r.width < 8 || r.height < 8) continue;
  let track = null, container = el;
  for (let p = el.parentElement; p; p = p.parentElement) {
    const pr = p.getBoundingClientRect();
    if (scoped(p)) container = p;
    if (pr.width >= r.width * 2.2 && pr.width >= 140) { track = pr; break; }
  }
  if (!track) continue;
  const scopeEl = container !== el ? container : el.parentElement;
  const scopeText = ((scopeEl && scopeEl.innerText) || "") + " " + ((scopeEl && typeof scopeEl.className === "string" ? scopeEl.className : "") || "");
  if (!trusted && !scoped(el) && !/滑|拖|按住|slide|drag|验证/i.test(scopeText + " " + (el.getAttribute("aria-label") || ""))) continue;
  seenSlider.add(el);
  let puzzle = false;
  if (scopeEl && scopeEl.querySelector && scopeEl.querySelector("canvas,[class*=puzzle],[class*=jigsaw],[class*=slice],[class*=bgimg],[class*=bg_img],[id*=puzzle],[class*=block]")) puzzle = true;
  const done = DONE.test(scopeText.slice(0, 500)) || el.getAttribute("aria-valuenow") === "100";
  if (!done && !puzzle && scopeEl && scopeEl.setAttribute) {
    // 给把手和容器留标记：拖完之后那次验证靠它们认“文案变成功 / 组件整个收掉”。
    el.setAttribute("data-diana-handle", "1");
    scopeEl.setAttribute("data-diana-scope", "1");
  }
  out.sliders.push({hx: r.left, hy: r.top, hw: r.width, hh: r.height, tx: track.left, ty: track.top, tw: track.width, th: track.height, puzzle, done});
}
// 挑战层：大的挑图 iframe 或弹层面板浮上来了。
for (const f of document.querySelectorAll("iframe")) {
  const src = (f.src || "").toLowerCase();
  if (!/bframe|frame=challenge|turing\.captcha|captcha[^"']*challenge/.test(src)) continue;
  const r = f.getBoundingClientRect();
  const cs = getComputedStyle(f);
  if (r.width > 180 && r.height > 150 && cs.visibility !== "hidden" && cs.display !== "none" && r.bottom > 0 && r.top < vh) out.challenge = true;
}
for (const sel of ["[name=g-recaptcha-response]", "[name=h-captcha-response]", "[name=cf-turnstile-response]", "[name=captcha-token]"]) {
  document.querySelectorAll(sel).forEach(el => { if ((el.value || "").length > 8) out.tokens++; });
}
return out;
})`

// browserCaptchaFrame 是一帧的扫描：kind 是按地址认出来的供应商，ox/oy 是这帧
// 在主视口里的偏移。
type browserCaptchaFrame struct {
	id            string
	url           string
	kind          string
	challengeKind bool
	ox, oy        float64
	scan          browserCaptchaScan
}

// scanCaptchaFrames 逐帧跑扫描脚本。跨域 iframe 一样进：createIsolatedWorld 对 OOPIF
// 也开得出来；读不到的帧（正在跳转、已经没了）跳过。
func (c *cdpClient) scanCaptchaFrames(ctx context.Context) ([]browserCaptchaFrame, error) {
	var tree struct {
		FrameTree browserFrameNode `json:"frameTree"`
	}
	if err := c.call(ctx, "Page.getFrameTree", nil, &tree); err != nil {
		return nil, err
	}
	_ = c.call(ctx, "DOM.enable", nil, nil)
	frames := flattenBrowserFrames(tree.FrameTree, nil)
	out := make([]browserCaptchaFrame, 0, len(frames))
	for i, f := range frames {
		fr := browserCaptchaFrame{id: f.Frame.ID, url: f.Frame.URL}
		if i > 0 {
			x, y, w, h, err := c.frameOffset(ctx, f.Frame.ID)
			if err != nil || w < 4 || h < 4 {
				continue
			}
			fr.ox, fr.oy = x, y
			// 供应商只认子帧的地址：页面 URL 里带 "recaptcha"（demo 页常见）不能
			// 把主文档当成供应商帧信任。
			fr.kind, fr.challengeKind = classifyCaptchaFrameURL(fr.url)
		}
		contextID, err := c.frameContext(ctx, fr.id)
		if err != nil {
			continue
		}
		trusted := fr.kind != "" && !fr.challengeKind
		raw, err := c.evaluateIn(ctx, contextID, fmt.Sprintf("(%s)(%t)", browserCaptchaScanScript, trusted))
		if err != nil {
			continue
		}
		if json.Unmarshal(raw, &fr.scan) == nil {
			out = append(out, fr)
		}
	}
	return out, nil
}

// captchaSolvedFrames 看一遍扫描结果：token 写上了、勾选框勾上了、滑块到终点了，
// 都算通过；挑战层浮出来算升级成挑图。
func captchaSolvedFrames(frames []browserCaptchaFrame) (solved, challenge bool) {
	for _, fr := range frames {
		if fr.scan.Tokens > 0 || fr.scan.Checked {
			solved = true
		}
		for _, sl := range fr.scan.Sliders {
			if sl.Done {
				solved = true
			}
		}
		if fr.scan.Challenge {
			challenge = true
		}
	}
	return solved, challenge
}

// browserCaptchaOutcome 是一次自动尝试的结果，给工具和 handoff 预尝试共用。
type browserCaptchaOutcome struct {
	found     bool
	kind      string
	attempted bool
	solved    bool
	detail    string
}

// mouseDrag 把指针从 (x1,y1) 拖到 (x2,y2)：按下、分段带抖动地移动、松开。滑块验证
// 看轨迹，直线瞬移会被当场判机器人。
func (c *cdpClient) mouseDrag(ctx context.Context, x1, y1, x2, y2 float64) error {
	if err := c.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x1, "y": y1}, nil); err != nil {
		return err
	}
	if err := c.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": x1, "y": y1, "button": "left", "clickCount": 1}, nil); err != nil {
		return err
	}
	distance := math.Abs(x2 - x1)
	steps := int(distance / 12)
	steps = min(max(steps, 8), 30)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		ease := 1 - (1-t)*(1-t)*(1-t)
		x := x1 + (x2-x1)*ease
		y := y1 + (y2-y1)*ease + math.Sin(float64(i)*1.7)*1.2
		if err := c.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(14 * time.Millisecond):
		}
	}
	return c.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": x2, "y": y2, "button": "left", "clickCount": 1}, nil)
}

// captchaVerifyWait 是点完/拖完之后最多等多久的通过标记。
const captchaVerifyWait = 8 * time.Second

// sliderSolved 单独看滑块那一帧：打过标记的把手或容器没了（组件自己收掉）、或容器
// 文案/状态变成成功，都算通过。
func (c *cdpClient) sliderSolved(ctx context.Context, frameID string) bool {
	contextID, err := c.frameContext(ctx, frameID)
	if err != nil {
		return false
	}
	raw, err := c.evaluateIn(ctx, contextID, `(() => {
const h = document.querySelector("[data-diana-handle]");
const s = document.querySelector("[data-diana-scope]");
if (!h || !s) return true;
const text = (s.innerText || "") + " " + (typeof s.className === "string" ? s.className : "");
return /验证通过|验证成功|已通过|校验通过|succeed|success|passed|completed/i.test(text.slice(0, 500)) || h.getAttribute("aria-valuenow") === "100";
})()`)
	var done bool
	return err == nil && json.Unmarshal(raw, &done) == nil && done
}

// verifyCaptcha 轮询重扫整页，看通过标记出现没有、挑战层浮出来没有。页面整个跳走
// 也算过：不少验证过了会直接提交表单。deadline 是整次尝试的总期限，先到先收。
func (b browserToolBase) verifyCaptcha(ctx context.Context, client *cdpClient, cand captchaCandidate, deadline time.Time) (solved, challenge bool) {
	if wait := time.Now().Add(captchaVerifyWait); wait.Before(deadline) {
		deadline = wait
	}
	for ctx.Err() == nil && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false, false
		case <-time.After(300 * time.Millisecond):
		}
		frames, err := client.scanCaptchaFrames(ctx)
		if err != nil {
			return false, false
		}
		if client.navigationObserved.Load() {
			return true, false
		}
		s, ch := captchaSolvedFrames(frames)
		if s || ch {
			return s, ch
		}
		if cand.slider != nil && client.sliderSolved(ctx, cand.frameID) {
			return true, false
		}
	}
	return false, false
}

// captchaCandidate 是一个可操作的验证控件：勾选框记着主视口坐标（x/y 已换算），
// 滑块留着自己帧里的把手和轨道，靠 ox/oy 在拖动时再换算。
type captchaCandidate struct {
	kind, frameID string
	x, y          float64
	ox, oy        float64
	slider        *captchaSlider
}

func captchaCandidateKind(provider, generic, sliders []captchaCandidate) string {
	for _, group := range [][]captchaCandidate{provider, generic, sliders} {
		if len(group) > 0 {
			return group[0].kind
		}
	}
	return ""
}

// attemptCaptcha 认一遍当前页的验证码并试着自动过。顺序是先供应商勾选框（在验证码
// iframe 里），再页面自绘的验证复选框，最后简单滑块；图片、拼图类认出来不碰，直接
// 在结果里说明要走 handoff。
func (b browserToolBase) attemptCaptcha(ctx context.Context, client *cdpClient) browserCaptchaOutcome {
	client.limitFor(max(b.timeout, captchaVerifyWait+4*time.Second))
	// 验证组件常是异步挂上的（加载第三方 js、等挑战下发），打开页面立刻扫常常
	// 扑空：啥都没扫到时轮着重扫一小段，见到供应商 iframe 或任何控件就进正题。
	// 正常页面最多多等这几秒，换来「已挂载但没认出来」和「压根没渲染」分得开。
	var frames []browserCaptchaFrame
	scanDeadline := time.Now().Add(min(b.timeout, 4*time.Second))
	for {
		var err error
		frames, err = client.scanCaptchaFrames(ctx)
		if err != nil {
			return browserCaptchaOutcome{detail: "页面结构没读出来：" + err.Error()}
		}
		seen := false
		for _, fr := range frames {
			if fr.scan.Challenge || fr.scan.Tokens > 0 || len(fr.scan.Checkboxes) > 0 || len(fr.scan.Sliders) > 0 {
				seen = true
				break
			}
		}
		if seen || ctx.Err() != nil || !time.Now().Before(scanDeadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(400 * time.Millisecond):
		}
	}
	if solved, _ := captchaSolvedFrames(frames); solved {
		return browserCaptchaOutcome{found: true, solved: true, detail: "人机验证已经是通过状态，不用点"}
	}
	var provider, generic, sliders []captchaCandidate
	blocked := ""
	challenge := false
	for _, fr := range frames {
		if fr.scan.Challenge {
			challenge = true
		}
		if fr.challengeKind {
			if blocked == "" {
				blocked = fr.kind
			}
			continue
		}
		for _, cb := range fr.scan.Checkboxes {
			kind := fr.kind
			if kind == "" {
				kind = captchaKindGeneric
			}
			c := captchaCandidate{kind: kind, frameID: fr.id, x: fr.ox + cb.X + cb.W/2, y: fr.oy + cb.Y + cb.H/2}
			if kind == captchaKindGeneric {
				generic = append(generic, c)
			} else {
				provider = append(provider, c)
			}
		}
		for i := range fr.scan.Sliders {
			sl := fr.scan.Sliders[i]
			if sl.Done {
				continue
			}
			if sl.Puzzle {
				if blocked == "" {
					blocked = captchaKindPuzzle
				}
				continue
			}
			sliders = append(sliders, captchaCandidate{kind: captchaKindSlider, frameID: fr.id, ox: fr.ox, oy: fr.oy, slider: &sl})
		}
	}
	outcome := browserCaptchaOutcome{
		found: len(provider)+len(generic)+len(sliders) > 0 || blocked != "" || challenge,
		kind:  firstNonEmptyString(blocked, captchaCandidateKind(provider, generic, sliders)),
	}
	// 点一个等一轮，过了就停，没过换下一个候选。deadline 是整次尝试的总期限：
	// 几个候选不能把等待时间叠到模型等不起。
	deadline := time.Now().Add(max(b.timeout, captchaVerifyWait))
	if limit := time.Now().Add(3 * captchaVerifyWait); deadline.After(limit) {
		deadline = limit
	}
	act := func(c captchaCandidate) (bool, bool) {
		outcome.attempted = true
		outcome.kind = firstNonEmptyString(c.kind, outcome.kind)
		client.navigationObserved.Store(false)
		if c.slider != nil {
			hx := c.ox + c.slider.HX + c.slider.HW/2
			hy := c.oy + c.slider.HY + c.slider.HH/2
			target := c.ox + c.slider.TX + c.slider.TW - c.slider.HW/2 - 2
			_ = client.mouseDrag(ctx, hx, hy, target, hy)
		} else {
			_ = client.mouseClick(ctx, c.x, c.y, "left", 1)
		}
		return b.verifyCaptcha(ctx, client, c, deadline)
	}
	for _, c := range [][]captchaCandidate{provider, generic, sliders} {
		for _, candidate := range c {
			if solved, ch := act(candidate); solved || ch {
				return b.captchaFinish(outcome, solved, ch, blocked)
			}
		}
	}
	return b.captchaFinish(outcome, false, challenge, blocked)
}

// captchaFinish 给一轮尝试收尾：挑战层浮上来、只认出了拼图、点了没反应，各有各的说法。
func (b browserToolBase) captchaFinish(outcome browserCaptchaOutcome, solved, challenge bool, blocked string) browserCaptchaOutcome {
	// 公网沙箱没有接管入口。即使同一用户另有登录浏览器，也不能用它接管沙箱。
	if b.sandbox && !solved {
		switch {
		case challenge || blocked != "":
			outcome.detail = "当前验证需要人工完成。"
		case outcome.attempted:
			outcome.detail = "已尝试操作验证控件，尚未确认验证通过。"
		default:
			outcome.detail = "没有识别到验证控件，本次未操作。这不代表页面上没有验证。"
		}
		outcome.detail += "如果仍停留在验证页，请说明未读到正文，不要据此判断目标内容不存在。"
		return outcome
	}
	switch {
	case solved:
		outcome.solved = true
		outcome.detail = "已自动通过" + captchaKindName(outcome.kind) + "人机验证，接着做原来的事"
	case challenge:
		outcome.detail = captchaKindName(outcome.kind) + "升级成了图片/点选挑战，自动过不了；用 browser 的 handoff 请主人做这一步"
	case blocked != "":
		outcome.detail = captchaKindName(blocked) + "是图片缺口类验证，自动拖基本对不上；用 browser 的 handoff 请主人做这一步"
	case outcome.attempted:
		outcome.detail = "点了" + captchaKindName(outcome.kind) + "但没等到通过标记，可能还在校验或已经升级；用 browser 的 screenshot 看一眼，过不去就 handoff"
	default:
		outcome.detail = "当前页面没认出验证码组件；要主人亲手做的（登录、扫码、短信验证码）用 browser 的 handoff"
	}
	return outcome
}

// ---- browser_captcha 工具 ----

type BrowserCaptchaTool struct {
	base browserToolBase
	// llmHint 记「这一页已经让模型自己看图操作过一次」：沙箱没有接管入口，自动点
	// 不掉的让模型截图按坐标点——指引再放第二次就是它也过不去的转圈，照旧报实底。
	hintMu  sync.Mutex
	llmHint map[string]time.Time
}

func (t *BrowserCaptchaTool) Name() string { return t.base.toolPrefix + "browser_captcha" }

func (t *BrowserCaptchaTool) Description() string {
	if t.base.sandbox {
		return "检查并尝试处理当前沙箱页的人机验证。found 表示识别到验证，attempted 表示尝试过操作，solved 表示确认通过。自动点不掉时按 detail 里的指引自己截图看图操作。"
	}
	return `尝试自动过当前页面的人机验证：reCAPTCHA、Cloudflare Turnstile、hCaptcha 这类勾选框和拖到最右的简单滑块，用真实鼠标点掉或拖过去。图片点选、缺口拼图、短信/邮箱验证码自己做不了，工具会如实说明，那种情况用 handoff 请主人。`
}

func (t *BrowserCaptchaTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"tab_id": toolStringParam("标签页 ID，来自标签页列表；省略时用当前页"),
	})
}

func (t *BrowserCaptchaTool) RepeatableCalls() bool { return true }

func (t *BrowserCaptchaTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	client, err := t.base.pageClient(ctx, false, stringFromInput(input, "tab_id"))
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	if err := t.base.validatePersonalPage(ctx, client); err != nil {
		return "", err
	}
	result := t.base.attemptCaptcha(ctx, client)
	fields := map[string]any{
		"found":     result.found,
		"attempted": result.attempted,
		"solved":    result.solved,
		"detail":    result.detail,
	}
	if t.base.sandbox && !result.solved && t.offerLLMSolve(t.llmSolveKey(ctx, client)) {
		fields["detail"] = result.detail + t.llmSolveGuidance()
	}
	if result.kind != "" {
		fields["kind"] = result.kind
	}
	if t.base.sandbox {
		return t.base.sandboxState(ctx, client, 0, fields)
	}
	return client.pageState(ctx, fields)
}

// captchaLLMSolveWindow 里同一页只放一次「你自己看图操作」：模型点过一轮回来
// 再调就是它也过不去，直接报实底，免得指引→重调→指引转圈。
const captchaLLMSolveWindow = 10 * time.Minute

func (t *BrowserCaptchaTool) offerLLMSolve(key string) bool {
	t.hintMu.Lock()
	defer t.hintMu.Unlock()
	if at, ok := t.llmHint[key]; ok && time.Since(at) < captchaLLMSolveWindow {
		return false
	}
	if t.llmHint == nil {
		t.llmHint = map[string]time.Time{}
	}
	for k, at := range t.llmHint {
		if time.Since(at) >= captchaLLMSolveWindow {
			delete(t.llmHint, k)
		}
	}
	t.llmHint[key] = time.Now()
	return true
}

// llmSolveKey 按标签页+当前地址记指引：同一页重调不重复放，换页了另算。
func (t *BrowserCaptchaTool) llmSolveKey(ctx context.Context, client *cdpClient) string {
	var url string
	if raw, err := client.evaluate(ctx, `location.href`); err == nil {
		_ = json.Unmarshal(raw, &url)
	}
	return client.targetID + "|" + url
}

// llmSolveGuidance 把自动点不掉的人机验证交回模型自己操作：沙箱没有人工接管，
// 截图按坐标点是唯一的兜底——图片点选这类挑战没有 DOM 规则可套。
func (t *BrowserCaptchaTool) llmSolveGuidance() string {
	screenshot := t.base.toolPrefix + "browser_screenshot"
	click := t.base.toolPrefix + "browser_click"
	return "你可以亲自看图操作这个验证：" +
		"① " + screenshot + " 截图，看清验证要做什么、控件在哪里；" +
		"② 按截图上的坐标用 " + click + " 的 x/y 去点（勾选框、每张目标图、确认/验证按钮，一次点不完就分几次点）；" +
		"③ 每操作一步再 screenshot 确认有没有进展；确认验证过了就直接接着做原任务，不用再调本工具；" +
		"④ 确实过不了的（滑块拖不动、截图看不到内容、反复两三步没进展）如实说卡在人机验证页，不要声称读到了正文。"
}

// ---- handoff 之前的自动尝试 ----

// BrowserCaptchaAttempt 是 handoff 预尝试的公开结果：只有真的过了才回非 nil。
type BrowserCaptchaAttempt struct {
	Kind   string
	Detail string
}

// TryBuiltinBrowserCaptcha 是 browser_handoff 在请主人之前先自己做的那一次：在会话
// 当前标签页里认验证码并自动过掉。没过、没认出、浏览器不在都返回 nil，调用方照常
// 走交接。
//
// 不自动开标签页：模型被要求「先打开那一页再 handoff」，这里只挑已经开着的页。
func TryBuiltinBrowserCaptcha(ctx context.Context, bridge BuiltinBrowserBridge, sessionKey string, timeout time.Duration) *BrowserCaptchaAttempt {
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
	outcome := base.attemptCaptcha(ctx, client)
	if !outcome.solved {
		return nil
	}
	return &BrowserCaptchaAttempt{Kind: outcome.kind, Detail: outcome.detail}
}

// captchaClient 连上最适合的标签页：会话记着的当前页优先，其次第一个真载着网页、
// 别的对话不占着的页。和 pageClient 的差别是绝不新开标签。
func (b browserToolBase) captchaClient(ctx context.Context, baseURL string) (*cdpClient, error) {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	targets, err := listBrowserTargets(ctx, baseURL)
	if err != nil {
		return nil, err
	}
	var target *browserTarget
	if active := b.session.active(); active != "" && !b.userTab(active) {
		for i := range targets {
			if targets[i].ID == active && targets[i].Type == "page" && targets[i].WebSocketDebuggerURL != "" {
				target = &targets[i]
				break
			}
		}
	}
	if target == nil {
		for i := range targets {
			t := &targets[i]
			if t.Type != "page" || t.WebSocketDebuggerURL == "" || b.userTab(t.ID) ||
				b.tabRegistry().heldByOther(t.ID, b.session) || isBlankBrowserTarget(t.URL) {
				continue
			}
			target = t
			break
		}
	}
	if target == nil {
		return nil, errors.New("没有可操作的标签页")
	}
	client, err := newCDPClient(ctx, target.WebSocketDebuggerURL, b.timeout)
	if err != nil {
		return nil, err
	}
	client.baseURL = baseURL
	client.targetID = target.ID
	b.session.setActive(target.ID)
	_ = client.call(ctx, "Inspector.enable", nil, nil)
	client.send("Page.enable")
	client.send("Runtime.enable")
	return client, nil
}
