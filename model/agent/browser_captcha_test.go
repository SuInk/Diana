// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestClassifyCaptchaFrameURL(t *testing.T) {
	for _, tc := range []struct {
		url       string
		kind      string
		challenge bool
	}{
		{"https://www.google.com/recaptcha/api2/anchor?ar=1&k=abc", captchaKindRecaptcha, false},
		{"https://www.recaptcha.net/recaptcha/api2/bframe?k=abc", captchaKindRecaptcha, true},
		{"https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/g/turnstile/abc", captchaKindTurnstile, false},
		{"https://newassets.hcaptcha.com/captcha/v1/x/static/hcaptcha.html#frame=checkbox", captchaKindHCaptcha, false},
		{"https://newassets.hcaptcha.com/captcha/v1/x/static/hcaptcha.html#frame=challenge", captchaKindHCaptcha, true},
		{"https://api.geetest.com/static/js/gt.0.4.9.js", captchaKindGeeTest, true},
		{"https://turing.captcha.qcloud.com/TCDNFrame.html", captchaKindTencent, true},
		{"https://service.mtcaptcha.com/mtcv1/client/iframe.html?sitekey=x", captchaKindMTCaptcha, true},
		{"https://example.com/page", "", false},
	} {
		kind, challenge := classifyCaptchaFrameURL(tc.url)
		if kind != tc.kind || challenge != tc.challenge {
			t.Fatalf("%s → (%q,%v)，要 (%q,%v)", tc.url, kind, challenge, tc.kind, tc.challenge)
		}
	}
}

// 自动过验证码登记给主人浏览器和群友沙箱；个人浏览器（非沙箱）的代理白名单本来就
// 加载不出验证码 iframe，给了也没用。
func TestBrowserCaptchaToolRegistered(t *testing.T) {
	owner := NewToolRegistry()
	owner.RegisterBrowserTools(t.TempDir(), Config{}.WithDefaults())
	if _, ok := owner.getRegistered("browser_captcha"); !ok {
		t.Fatal("主人浏览器没有 browser_captcha")
	}
	family, ok := owner.Get(BrowserToolFamilyName)
	if !ok || !strings.Contains(family.Description(), "captcha") {
		t.Fatal("browser 族里看不到 captcha 动作")
	}

	sandbox := NewToolRegistry()
	sandbox.RegisterBrowserTools(t.TempDir(), Config{PersonalBrowser: &sandboxBrowserStub{}, BrowserScreenshotRestricted: true})
	if _, ok := sandbox.getRegistered("browser_captcha"); !ok {
		t.Fatal("沙箱没有 browser_captcha")
	}

	family, ok = sandbox.Get(BrowserToolFamilyName)
	if !ok || strings.Contains(family.Description(), "handoff") || !strings.Contains(family.Description(), "attempted") {
		t.Fatal("沙箱浏览器的工具说明需要区分验证结果，不能建议未授权的接管操作")
	}

	personal := NewToolRegistry()
	personal.RegisterBrowserTools(t.TempDir(), Config{PersonalBrowser: &personalBrowserStub{}, BrowserOperationHosts: []string{"example.com"}})
	if _, ok := personal.getRegistered("browser_captcha"); ok {
		t.Fatal("非沙箱个人浏览器不该有 browser_captcha：白名单代理加载不出验证码")
	}
}

// TestBrowserCaptchaIntegration 用本机 Chrome 实跑：仿冒的 Turnstile 勾选框 iframe
// 点完变 checked，「拖到最右」的滑块拖完出「验证通过」。设
// DIANA_BROWSER_TOOLS_INTEGRATION=1 才跑。
func TestBrowserCaptchaIntegration(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/widget":
			fmt.Fprint(w, `<div class="captcha"><label><input type="checkbox" id="cb"> 我不是机器人</label></div>`)
		case "/checkbox":
			fmt.Fprint(w, `<title>checkbox</title><iframe src="/widget" style="width:320px;height:80px;border:0"></iframe>`)
		default:
			fmt.Fprint(w, `<title>slider</title>
<div class="captcha" id="box" style="width:320px">
  <div id="track" style="width:300px;height:34px;background:#eee;position:relative">
    <div id="handle" class="slider-btn" style="position:absolute;left:0;width:40px;height:34px;background:#49f"></div>
  </div>
  <span>请按住滑块拖动到最右边验证</span>
</div>
<script>
const handle = document.getElementById("handle"), track = document.getElementById("track"), box = document.getElementById("box");
let dragging = false, left = 0;
handle.addEventListener("mousedown", () => { dragging = true; });
document.addEventListener("mousemove", e => {
  if (!dragging) return;
  left = Math.min(Math.max(e.clientX - track.getBoundingClientRect().left - 20, 0), track.clientWidth - 40);
  handle.style.left = left + "px";
});
document.addEventListener("mouseup", () => {
  dragging = false;
  if (left >= track.clientWidth - 44) box.innerHTML = "验证通过";
});
</script>`)
		}
	}))
	defer server.Close()

	root := t.TempDir()
	cdpURL := startIntegrationChrome(t, executable, root)
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := func(name string, input map[string]any) string {
		t.Helper()
		tool, _ := registry.Get(name)
		out, err := tool.Run(ctx, input)
		if err != nil {
			t.Fatalf("%s(%v): %v", name, input, err)
		}
		return out
	}
	var result struct {
		Solved bool   `json:"solved"`
		Found  bool   `json:"found"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	}

	run("browser_open", map[string]any{"url": server.URL + "/checkbox"})
	out := run("browser_captcha", nil)
	result.Solved = false
	_ = json.Unmarshal([]byte(out), &result)
	if !result.Found || !result.Solved {
		t.Fatalf("勾选框验证码应当自动点掉：%s", out)
	}

	run("browser_open", map[string]any{"url": server.URL + "/slider"})
	out = run("browser_captcha", nil)
	result.Solved = false
	_ = json.Unmarshal([]byte(out), &result)
	if !result.Found || !result.Solved || result.Kind != captchaKindSlider {
		t.Fatalf("简单滑块应当自动拖过去：%s", out)
	}

	run("browser_open", map[string]any{"url": server.URL + "/widget"})
	out = run("browser_captcha", nil)
	var plain struct {
		Found  bool   `json:"found"`
		Solved bool   `json:"solved"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal([]byte(out), &plain)
	if plain.Solved && !plain.Found {
		t.Fatalf("结果矛盾：%s", out)
	}
}

// TestBrowserCaptchaRealRecaptcha 打 Google 官方的 reCAPTCHA demo 页：勾选框组件
// 不管环境信誉都先渲染出来，所以稳定断言「认出来并点下去了」；点完是直接放行还是
// 升级成挑图，看本机出口 IP 和浏览器信誉，两种结果都算行为正确。设
// DIANA_BROWSER_TOOLS_INTEGRATION=1 才跑。
func TestBrowserCaptchaRealRecaptcha(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	cdpURL := startIntegrationChrome(t, executable, root)
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	run := func(name string, input map[string]any) string {
		t.Helper()
		tool, _ := registry.Get(name)
		out, err := tool.Run(ctx, input)
		if err != nil {
			t.Fatalf("%s(%v): %v", name, input, err)
		}
		return out
	}
	run("browser_open", map[string]any{"url": "https://www.google.com/recaptcha/api2/demo"})
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(3 * time.Second):
	}
	out := run("browser_captcha", nil)
	t.Logf("recaptcha: %s", out)
	var result struct {
		Found     bool `json:"found"`
		Attempted bool `json:"attempted"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("%s", out)
	}
	if !result.Found || !result.Attempted {
		t.Fatalf("reCAPTCHA 勾选框应当认出来并点下去：%s", out)
	}
}

// TestRealSiteCaptchaSweep 打公网上还活着的验证码测试页（清单参考
// captcharena.org/build/test-pages），逐个记「认没认出来、点没点过、什么组件」，
// 再顺手列出页面上的验证 iframe——组件没渲染和渲染了没认出是两回事，排障要看后者。
// 只记录不硬断言：demo 页是厂商的门面，组件会腐化、信誉判决看本机环境。
// 设 DIANA_BROWSER_TOOLS_INTEGRATION=1 才跑，别拿它当 CI 压人家页面。
func TestRealSiteCaptchaSweep(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	sites := []string{
		"https://measure.captcharena.org",
		"https://accounts.hcaptcha.com/demo",
		"https://2captcha.com/demo/recaptcha-v2",
		"https://2captcha.com/demo/cloudflare-turnstile",
		"https://2captcha.com/demo/geetest",
		"https://2captcha.com/demo/mtcaptcha",
		"https://2captcha.com/demo/clickcaptcha",
		"https://2captcha.com/demo/rotatecaptcha",
		"https://2captcha.com/demo/text",
		"https://2captcha.com/demo/lemin",
		"https://seleniumbase.io/apps/turnstile",
		"https://peet.ws/turnstile-test/managed.html",
		"https://linux.do/login",
	}
	root := t.TempDir()
	// 有头是桌面上生产的默认跑法：验证组件给不给渲染差的就是这个。
	var cdpURL string
	if os.Getenv("DIANA_BROWSER_HEADFUL") == "1" {
		cdpURL = startIntegrationChromeHeadful(t, executable, root)
	} else {
		cdpURL = startIntegrationChrome(t, executable, root)
	}
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	run := func(name string, input map[string]any) (string, error) {
		t.Helper()
		tool, _ := registry.Get(name)
		return tool.Run(ctx, input)
	}
	const iframeProbe = `(() => ({
		navEntries: performance.getEntriesByType("resource").filter(e => /recaptcha|hcaptcha|turnstile|captcha/.test(e.name)).map(e => ({url: e.name.slice(0, 70), dur: Math.round(e.duration), size: e.transferSize})),
		iframes: Array.from(document.querySelectorAll("iframe")).map(f => {
			const r = f.getBoundingClientRect();
			return {src: (f.src || "(no src)").slice(0, 60), w: r.width, h: r.height, x: r.x, y: r.y};
		})
	}))()`
	for _, site := range sites {
		if _, err := run("browser_open", map[string]any{"url": site}); err != nil {
			t.Logf("%-55s open: %v", site, err)
			continue
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(4 * time.Second):
		}
		out, err := run("browser_captcha", nil)
		if err != nil {
			t.Logf("%-55s captcha: %v", site, err)
		} else {
			t.Logf("%-55s captcha: %s", site, out)
		}
		if probe, err := run("browser_eval", map[string]any{"script": iframeProbe}); err == nil {
			t.Logf("%-55s probe: %.600s", site, probe)
		}
	}
}

// TestRealSiteFingerprintProbe 看自动化检测站眼里这台浏览器长什么样：
// webdriver、headless 特征、自动化泄漏——Turnstile 不渲染组件多半就是这些露的。
// 只记录。设 DIANA_BROWSER_TOOLS_INTEGRATION=1 才跑。
func TestRealSiteFingerprintProbe(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	var cdpURL string
	if os.Getenv("DIANA_BROWSER_HEADFUL") == "1" {
		cdpURL = startIntegrationChromeHeadful(t, executable, root)
	} else {
		cdpURL = startIntegrationChrome(t, executable, root)
	}
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(name string, input map[string]any) (string, error) {
		tool, _ := registry.Get(name)
		return tool.Run(ctx, input)
	}
	if _, err := run("browser_open", map[string]any{"url": "https://bot.sannysoft.com"}); err != nil {
		t.Skip(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(5 * time.Second):
	}
	out, err := run("browser_eval", map[string]any{"script": `(() => ({
		webdriver: navigator.webdriver,
		ua: navigator.userAgent,
		langs: navigator.languages,
		plugins: navigator.plugins.length,
		headlessTable: document.body.innerText.slice(0, 3000)
	}))()`})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sannysoft: %s", out)
}

// TestRealSiteQRSweep 打公网扫码登录页：认码、勾协议、抠图。认不到时先点一下
// 「扫码登录」页签（不少站默认开密码页签）再认一次，区分「真没码」和「藏在页签
// 后面」。只记录不硬断言：各家页签/风控各异，要的是现场数据。env 门控同 sweep。
func TestRealSiteQRSweep(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	sites := []string{
		"https://passport.bilibili.com/login",
		"https://www.zhihu.com/signin",
		"https://login.taobao.com",
		"https://passport.jd.com/new/login.aspx",
		"https://im.dingtalk.com",
		"https://w.qq.com",
	}
	root := t.TempDir()
	var cdpURL string
	if os.Getenv("DIANA_BROWSER_HEADFUL") == "1" {
		cdpURL = startIntegrationChromeHeadful(t, executable, root)
	} else {
		cdpURL = startIntegrationChrome(t, executable, root)
	}
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL, BrowserSessionKey: "qr-sweep"}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	run := func(name string, input map[string]any) (string, error) {
		t.Helper()
		tool, _ := registry.Get(name)
		return tool.Run(ctx, input)
	}
	// 页面上找写着「扫码」的可点元素点一下：开的是密码页签就切到扫码页。
	const qrTab = `(() => {
		const els = Array.from(document.querySelectorAll("a,button,[role=tab],li,span,div"));
		const el = els.find(e => {
			const t = (e.innerText || "").trim();
			const r = e.getBoundingClientRect();
			return /扫码|二维码|QR/i.test(t) && t.length < 12 && r.width > 10 && r.height > 10 && r.bottom > 0 && r.top < innerHeight;
		});
		if (!el) return "no tab";
		el.click();
		return "clicked: " + (el.innerText || "").trim().slice(0, 20);
	})()`
	for _, site := range sites {
		if _, err := run("browser_open", map[string]any{"url": site}); err != nil {
			t.Logf("%-45s open: %v", site, err)
			continue
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Second):
		}
		qr := TryBuiltinBrowserQR(ctx, cdpBridge(cdpURL), "qr-sweep", 15*time.Second)
		if qr == nil {
			if clicked, err := run("browser_eval", map[string]any{"script": qrTab}); err == nil {
				t.Logf("%-45s tab: %s", site, clicked)
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(4 * time.Second):
				}
				qr = TryBuiltinBrowserQR(ctx, cdpBridge(cdpURL), "qr-sweep", 15*time.Second)
			}
		}
		if qr == nil {
			t.Logf("%-45s qr: nil", site)
			continue
		}
		t.Logf("%-45s qr: found consent=%d image=%dB url=%s", site, qr.ConsentClicked, len(qr.Image), qr.URL)
	}
}

// cdpBridge 是只有一个调试地址的内置浏览器桩，给 TryBuiltinBrowser* 用。
type cdpBridge string

func (b cdpBridge) Endpoint(context.Context) (string, error) { return string(b), nil }

// TestBrowserQRIntegration 用本机 Chrome 实跑：「我已阅读并同意」的复选框被自动勾上，
// 二维码块裁成一张图。设 DIANA_BROWSER_TOOLS_INTEGRATION=1 才跑。
func TestBrowserQRIntegration(t *testing.T) {
	if os.Getenv("DIANA_BROWSER_TOOLS_INTEGRATION") != "1" {
		t.Skip("set DIANA_BROWSER_TOOLS_INTEGRATION=1 to run Chrome integration")
	}
	executable, err := FindBrowserExecutable("")
	if err != nil {
		t.Skip(err)
	}
	pixel := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<title>qr login</title>
<label><input type="checkbox" id="agree">我已阅读并同意《用户协议》和《隐私政策》</label>
<div class="qr-panel"><img id="qrimg" src="data:image/png;base64,%s" style="width:200px;height:200px"></div>`, pixel)
	}))
	defer server.Close()

	root := t.TempDir()
	cdpURL := startIntegrationChrome(t, executable, root)
	registry := NewToolRegistry()
	registry.RegisterBrowserTools(root, Config{BrowserCDPURL: cdpURL, BrowserSessionKey: "qr-test"}.WithDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	open, _ := registry.Get("browser_open")
	if _, err := open.Run(ctx, map[string]any{"url": server.URL}); err != nil {
		t.Fatal(err)
	}
	qr := TryBuiltinBrowserQR(ctx, cdpBridge(cdpURL), "qr-test", 15*time.Second)
	if qr == nil {
		t.Fatal("页面上有二维码块，应当认出来")
	}
	if qr.ConsentClicked != 1 {
		t.Fatalf("协议复选框应当自动勾上一个，实际 %d", qr.ConsentClicked)
	}
	if !strings.HasPrefix(qr.Image, "data:image/png;base64,") || len(qr.Image) < 200 {
		t.Fatalf("二维码截图不对：%.60s", qr.Image)
	}
}

func TestSandboxCaptchaResultGuidance(t *testing.T) {
	sandbox := browserToolBase{sandbox: true}
	for _, tc := range []struct {
		result            browserCaptchaOutcome
		solved, challenge bool
		blocked, want     string
	}{
		{browserCaptchaOutcome{}, false, false, "", "本次未操作"},
		{browserCaptchaOutcome{found: true, attempted: true}, false, false, "", "尚未确认"},
		{browserCaptchaOutcome{found: true}, false, true, "", "人工完成"},
		{browserCaptchaOutcome{found: true}, false, false, captchaKindPuzzle, "人工完成"},
		{browserCaptchaOutcome{found: true, attempted: true, kind: captchaKindTurnstile}, true, false, "", "已自动通过"},
	} {
		got := sandbox.captchaFinish(tc.result, tc.solved, tc.challenge, tc.blocked)
		if got.found != tc.result.found || got.attempted != tc.result.attempted || got.solved != tc.solved ||
			!strings.Contains(got.detail, tc.want) || strings.Contains(got.detail, "handoff") {
			t.Errorf("unexpected sandbox result: %+v", got)
		}
	}
	owner := browserToolBase{}
	if got := owner.captchaFinish(browserCaptchaOutcome{}, false, false, ""); !strings.Contains(got.detail, "handoff") {
		t.Errorf("owner guidance changed: %+v", got)
	}
}

func TestSandboxCaptchaLLMSolveGuidance(t *testing.T) {
	tool := &BrowserCaptchaTool{base: browserToolBase{sandbox: true}}
	guide := tool.llmSolveGuidance()
	for _, want := range []string{"browser_screenshot", "browser_click", "x/y"} {
		if !strings.Contains(guide, want) {
			t.Fatalf("指引缺 %s：%s", want, guide)
		}
	}
	if strings.Contains(guide, "handoff") {
		t.Fatalf("沙箱没有 handoff：%s", guide)
	}
	// 主人浏览器旁挂的沙箱工具带前缀，指引里的名字要跟着前缀走。
	prefixed := &BrowserCaptchaTool{base: browserToolBase{sandbox: true, toolPrefix: "sandbox_"}}
	if !strings.Contains(prefixed.llmSolveGuidance(), "sandbox_browser_screenshot") {
		t.Fatalf("带前缀的沙箱指引没换工具名：%s", prefixed.llmSolveGuidance())
	}

	if !tool.offerLLMSolve("tab|https://a.example") {
		t.Fatal("第一次该放指引")
	}
	if tool.offerLLMSolve("tab|https://a.example") {
		t.Fatal("同页短时间内不该重复放指引")
	}
	if !tool.offerLLMSolve("tab|https://b.example") {
		t.Fatal("换页该另放一次")
	}
}

// 端到端模拟群友沙箱撞验证页：假 Chrome 返回一棵只有验证页的 frame 树、扫描脚本
// 什么都认不出来（没渲染组件的环境），browser_captcha 跑完整 Run——第一次该拿到
// 自己截图操作的指引，第二次该报实底不重复放指引。
func TestMemberCaptchaRunSimulation(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/list" {
			_ = json.NewEncoder(w).Encode([]browserTarget{{
				ID: "t1", Type: "page", URL: "https://victim.example/login",
				Title: "Just a moment...", WebSocketDebuggerURL: "ws://" + r.Host + "/page",
			}})
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var request struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
				Params struct {
					Expression string `json:"expression"`
				} `json:"params"`
			}
			if err := conn.ReadJSON(&request); err != nil {
				return
			}
			result := map[string]any{}
			switch request.Method {
			case "Page.enable", "DOM.enable", "Runtime.enable":
			case "Page.getFrameTree":
				result["frameTree"] = map[string]any{"frame": map[string]any{
					"id": "f1", "url": "https://victim.example/login", "mimeType": "text/html",
				}}
			case "Page.createIsolatedWorld":
				result["executionContextId"] = 1
			case "Runtime.evaluate":
				// location.href 回字符串；扫描/元素脚本回空对象 = 什么控件都没认出来。
				if strings.Contains(request.Params.Expression, "location.href") {
					result["result"] = map[string]any{"type": "string", "value": "https://victim.example/login"}
				} else {
					result["result"] = map[string]any{"type": "object", "value": map[string]any{}}
				}
			default:
				// 没桩到的方法回空结果，和「不支持」一样走容错路径。
			}
			if err := conn.WriteJSON(map[string]any{"id": request.ID, "result": result}); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	// 把占位 ws 地址换成真实 server 地址：上面 handler 闭包还拿不到自己的 URL，改用
	// 请求时的 Host 拼。
	personal := &sandboxBrowserStub{personalBrowserStub{endpoint: server.URL, tab: "t1"}}
	tool := &BrowserCaptchaTool{base: browserToolBase{
		sandbox:  true,
		personal: personal,
		timeout:  1200 * time.Millisecond,
		session:  &browserSession{},
		tabs:     newBrowserTabRegistry(),
	}}
	ctx := context.Background()
	out, err := tool.Run(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"solved":false`, "browser_screenshot", "browser_click", "x/y"} {
		if !strings.Contains(out, want) {
			t.Fatalf("第一次调用没给看图操作指引，缺 %q：%s", want, out)
		}
	}
	out2, err := tool.Run(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "browser_screenshot") || !strings.Contains(out2, "没有识别到验证控件") {
		t.Fatalf("第二次调用该报实底不重复放指引：%s", out2)
	}
}
