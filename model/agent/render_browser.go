// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/browseruser"
	"github.com/SuInk/diana/internal/termux"
	"github.com/SuInk/diana/internal/xvfb"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/model/netguard"

	"golang.org/x/net/html"
)

const (
	defaultRenderBrowserTimeout     = 25 * time.Second
	defaultRenderBrowserHTMLBytes   = 4 * 1024 * 1024
	defaultRenderBrowserVirtualTime = 8 * time.Second
	// 页面稳住 2.5 秒且没有观察窗内到期的一次性回调就收尾（见 settledWithoutScheduledWork）。
	// 稳定窗是 0.9 秒，这里留它的近三倍：延迟补内容的页面几乎都在稳住后一两秒内再动。
	defaultRenderBrowserSettledGrace = 2500 * time.Millisecond
	// renderBrowserProbeTimeout 只够跑一次 --version；探测卡住不该拖住整个设置页。
	renderBrowserProbeTimeout = 5 * time.Second
)

// RenderedPage is the sanitized result of one disposable browser run.
type RenderedPage struct {
	SourceStage     string                 `json:"source_stage,omitempty"`
	SourceType      string                 `json:"source_type,omitempty"`
	SourceURLs      []string               `json:"source_urls,omitempty"`
	SourceNotice    string                 `json:"source_notice,omitempty"`
	RetrievedAt     string                 `json:"retrieved_at,omitempty"`
	RequestedURL    string                 `json:"requested_url"`
	URL             string                 `json:"url"`
	Title           string                 `json:"title,omitempty"`
	Description     string                 `json:"description,omitempty"`
	Text            string                 `json:"text,omitempty"`
	Truncated       bool                   `json:"truncated,omitempty"`
	Sandboxed       bool                   `json:"sandboxed"`
	BrowserEngine   string                 `json:"browser_engine"`
	ReadyState      string                 `json:"ready_state,omitempty"`
	Stable          bool                   `json:"stable"`
	StabilityReason string                 `json:"stability_reason,omitempty"`
	WaitedMS        int64                  `json:"waited_ms,omitempty"`
	DOMChanges      int64                  `json:"dom_changes,omitempty"`
	ContentChanges  int64                  `json:"content_changes,omitempty"`
	PendingRequests int                    `json:"pending_requests,omitempty"`
	NavigationChain []string               `json:"navigation_chain,omitempty"`
	PreviousPages   []RenderedPageSnapshot `json:"previous_pages,omitempty"`
	// Links 是页面上可见的链接。不直接序列化：browser_render 去重排序后编进输出，
	// 见 browser_render_output.go。
	Links []RenderedLink `json:"-"`
	// Images 是页面上可以直接下载的图片地址：og:image 和正文里的 <img>。用户要发网上的图时，
	// 模型从这里拿直链交给 remote_image，不必退回截图。
	Images []RenderedImage `json:"images,omitempty"`
}

// RenderedLink 是页面上的一个 <a>：解析成绝对地址的 href 和它的可见文字。
type RenderedLink struct {
	URL     string
	Snippet string
	Text    string
}

// RenderedImage 是页面上的一张图：绝对地址和 alt 文字。
type RenderedImage struct {
	URL string `json:"url"`
	Alt string `json:"alt,omitempty"`
}

// RenderedPageSnapshot preserves meaningful content seen before a redirect.
type RenderedPageSnapshot struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// TextOffset 只在 browser_render 分页输出里出现：这一段正文从这一页正文的第几个字起。
	TextOffset int    `json:"text_offset,omitempty"`
	Text       string `json:"text,omitempty"`
}

// PageRenderer renders one public HTTP(S) page without using a personal browser profile.
type PageRenderer interface {
	Render(ctx context.Context, rawURL string) (RenderedPage, error)
}

// PageRendererFunc adapts a function to PageRenderer.
type PageRendererFunc func(context.Context, string) (RenderedPage, error)

func (f PageRendererFunc) Render(ctx context.Context, rawURL string) (RenderedPage, error) {
	return f(ctx, rawURL)
}

// RenderEngineBrowser 是 browser_render 的 engine=browser：跳过 TinyFish fetch 和它的
// 缓存，直接用本地浏览器渲染。fetch 返回了正文就不会退回浏览器，可快速读取有时缺图片
// （11-09 读 X 主页拿不到头像直链）、缺 JS 才渲染出的内容，模型得能主动换浏览器重读。
const (
	RenderEngineAuto    = "auto"
	RenderEngineBrowser = "browser"
)

type renderEngineContextKey struct{}

// WithRenderEngine 让这一次渲染按 engine 选读取方式，空串或 auto 照旧。走 context 是因为
// 中间可能隔着别的 PageRenderer 包装，接口签名不用跟着改。
func WithRenderEngine(ctx context.Context, engine string) context.Context {
	engine = strings.ToLower(strings.TrimSpace(engine))
	if engine == "" || engine == RenderEngineAuto {
		return ctx
	}
	return context.WithValue(ctx, renderEngineContextKey{}, engine)
}

func renderEngineFromContext(ctx context.Context) string {
	if engine, ok := ctx.Value(renderEngineContextKey{}).(string); ok {
		return engine
	}
	return RenderEngineAuto
}

// renderReadyKeyContextKey 带着这一次渲染的提前收尾判定，见 WithRenderReadyKey。
type renderReadyKeyContextKey struct{}

// WithRenderReadyKey 让这一次渲染在页面要的东西已经齐了、并且稳住时提前收尾，不再等
// 文档 complete、网络静默和最短观察期。普通网页要等这些是怕拿到半成品；搜索结果页
// 不一样：Google 的结果页一直挂在 interactive、网络也一直有零星请求，按通用规则每次
// 都要等满 8 秒，可结果在页面出来后一两秒就齐了。
//
// key 从当时的快照里取出调用方关心的部分（比如结果链接列表），取不出来返回空串。
// 同一个 key 保持一个稳定窗口（cfg.StabilityWindow）不变、期间也没有新的跳转才收尾：
// Bing 会先出一两条结果再把剩下的填进来，只看「有结果」会拿到半成品。
func WithRenderReadyKey(ctx context.Context, key func(RenderedPage) string) context.Context {
	if key == nil {
		return ctx
	}
	return context.WithValue(ctx, renderReadyKeyContextKey{}, key)
}

// earlyRenderReadiness 跟着每一拍的探针看 ready key 有没有稳住。页面内容没变的那一拍
// 沿用上次的 key，不重抓快照。
type earlyRenderReadiness struct {
	key        func(RenderedPage) string
	signature  string
	navigation time.Time
	current    string
	since      time.Time
}

func newEarlyRenderReadiness(ctx context.Context) *earlyRenderReadiness {
	key, _ := ctx.Value(renderReadyKeyContextKey{}).(func(RenderedPage) string)
	if key == nil {
		return nil
	}
	return &earlyRenderReadiness{key: key}
}

// observe 返回这一拍能不能收尾；capture 只在页面内容变了、需要新快照时调用。
func (r *earlyRenderReadiness) observe(now time.Time, probe browserDOMProbe, activity browserActivitySnapshot, window time.Duration, capture func() (RenderedPage, error)) bool {
	if r == nil {
		return false
	}
	if !activity.LastNavigation.Equal(r.navigation) || !probe.meaningful() || probe.SemanticSignature == "" {
		r.navigation, r.signature, r.current = activity.LastNavigation, "", ""
		if !probe.meaningful() || probe.SemanticSignature == "" {
			return false
		}
	}
	if probe.SemanticSignature != r.signature {
		page, err := capture()
		if err != nil {
			r.signature, r.current = "", ""
			return false
		}
		r.signature = probe.SemanticSignature
		if key := r.key(page); key != r.current {
			r.current, r.since = key, now
		}
	}
	return r.current != "" && now.Sub(r.since) >= window
}

// BrowserWindow 决定一次性浏览器开不开窗口。
type BrowserWindow string

const (
	// BrowserWindowHidden 是默认：有头但看不见。窗口开在屏幕外面（Linux 容器里开在
	// Xvfb 虚拟屏上），也不抢前台。只用有头，凑不出显示环境就直接报错，不回退无头。
	BrowserWindowHidden BrowserWindow = ""
	// BrowserWindowVisible 是有头而且看得见，排查渲染问题用。
	BrowserWindowVisible BrowserWindow = "visible"
)

type SandboxedBrowserConfig struct {
	Executable string
	// Window 决定窗口看不看得见，默认有头隐藏。有头需要一块屏幕，这台机器凑不出来（Linux
	// 上既没有图形会话也没装 Xvfb，比如 slim 镜像）时渲染直接报错。每次仍是一次性的
	// 隔离 Profile。
	Window BrowserWindow
	// Headless 直接以无头模式启动，不要屏幕（打印 PDF 用）。
	Headless          bool
	Timeout           time.Duration
	MaxHTMLBytes      int
	VirtualTimeBudget time.Duration
	StabilityWindow   time.Duration
	NetworkIdleWindow time.Duration
	PollInterval      time.Duration
	// SettledGrace 是页面 complete、网络静止后 DOM 连续不动多久就收尾，不再等满
	// VirtualTimeBudget；只有观察窗内还会到期的一次性 setTimeout 能把它拦下。
	// 默认 defaultRenderBrowserSettledGrace，设成 0 以上、不超过 VirtualTimeBudget。
	SettledGrace time.Duration
	// ReuseProcess 让渲染复用一个常驻浏览器进程，每次在隐身上下文里打开页面，
	// 省掉每次启动 Chrome 的时间。搜索结果页和 browser_render 都用；起不来时退回
	// 一次性浏览器。截图仍走一次性进程。
	ReuseProcess bool
	// ExtraArgs are trusted, caller-owned Chrome flags for specialized local rendering paths.
	ExtraArgs []string
	// FetchAPIKey 非空时读网页先走 TinyFish fetch 接口（见 tinyfish_fetch.go），
	// 失败才起本地浏览器。截图不受影响。FetchEndpoint 只给测试替换地址用。
	FetchAPIKey   string
	FetchEndpoint string
	// PageFetchers 是按顺序试的快速读取接口（TinyFish、DeepSeek），都失败才起本地浏览器。
	// 非空时取代 FetchAPIKey；顺序由调用方按搜索路由排好。
	PageFetchers []PageFetchSource
}

// 快速读取接口的种类。
const (
	PageFetchTinyFish = "tinyfish"
	PageFetchDeepSeek = "deepseek"
)

// PageFetchSource 是一个读网页的 fetch 接口。Endpoint 留空用该服务的官方地址。
type PageFetchSource struct {
	Kind     string
	APIKey   string
	Endpoint string
}

// pageFetchers 返回这次要按顺序试的 fetch 接口：没给列表时沿用 FetchAPIKey（TinyFish）。
func (cfg SandboxedBrowserConfig) pageFetchers() []PageFetchSource {
	if len(cfg.PageFetchers) > 0 {
		return cfg.PageFetchers
	}
	if strings.TrimSpace(cfg.FetchAPIKey) != "" {
		return []PageFetchSource{{Kind: PageFetchTinyFish, APIKey: cfg.FetchAPIKey, Endpoint: cfg.FetchEndpoint}}
	}
	return nil
}

// SandboxedBrowser starts a fresh Chrome/Chromium profile for every render.
type SandboxedBrowser struct {
	cfg SandboxedBrowserConfig
}

func NewSandboxedBrowser(cfg SandboxedBrowserConfig) *SandboxedBrowser {
	return &SandboxedBrowser{cfg: sandboxedBrowserConfigWithDefaults(cfg)}
}

func (b *SandboxedBrowser) Render(ctx context.Context, rawURL string) (RenderedPage, error) {
	if b == nil {
		return RenderedPage{}, errors.New("browser is not configured")
	}
	timeout := b.cfg.Timeout
	if timeout <= 0 {
		timeout = defaultRenderBrowserTimeout
	}
	queueCtx := ctx
	if err := validateSandboxedBrowserURL(ctx, rawURL); err != nil {
		return RenderedPage{}, err
	}
	var sourceErr error
	if apiURL, ok := githubReleaseAPIURL(rawURL); ok {
		releaseCtx, cancelRelease := context.WithTimeout(ctx, timeout)
		var page RenderedPage
		page, sourceErr = readGitHubRelease(releaseCtx, rawURL, apiURL)
		cancelRelease()
		if sourceErr == nil {
			return page, nil
		}
	}
	// fetch 接口自带期限，不占浏览器那份超时：它失败退回浏览器时，浏览器照样有完整的
	// 渲染时间。
	forceBrowser := renderEngineFromContext(ctx) == RenderEngineBrowser
	var fetchErr error
	if sourceErr == nil && !forceBrowser {
		for _, source := range b.cfg.pageFetchers() {
			var page RenderedPage
			var err error
			switch source.Kind {
			case PageFetchTinyFish:
				page, err = fetchTinyFishPage(ctx, source.APIKey, source.Endpoint, rawURL)
			case PageFetchDeepSeek:
				page, err = fetchDeepSeekPage(ctx, source.APIKey, source.Endpoint, rawURL)
			default:
				continue
			}
			if err == nil {
				return page, nil
			}
			if ctx.Err() != nil {
				return RenderedPage{}, err
			}
			fetchErr = errors.Join(fetchErr, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	page, err := b.renderBrowser(queueCtx, ctx, rawURL)
	if forceBrowser && err != nil {
		// 指定了浏览器就不悄悄换回快速读取：模型要知道这次没拿到浏览器渲染的结果。
		err = fmt.Errorf("engine=browser 指定的本地浏览器读取失败，未改用快速读取：%w", err)
	}
	if fetchErr != nil && err != nil {
		return RenderedPage{}, errors.Join(err, fetchErr)
	}
	if sourceErr != nil {
		if err != nil {
			return RenderedPage{}, errors.Join(sourceErr, err)
		}
		page.SourceNotice = "GitHub 官方 API 核验失败，以下仅为网页读取结果；不能据此或搜索空结果断言版本不存在。原因：" + sourceErr.Error()
	}
	page.RetrievedAt = time.Now().UTC().Format(time.RFC3339)
	return page, err
}

// renderBrowser 先排队拿一次性浏览器的名额，再起进程。排队的时间不算进渲染超时：
// 渲染的期限在拿到名额之后按原来剩下的时长顺延，没排队时和以前完全一样。
func (b *SandboxedBrowser) renderBrowser(queueCtx, ctx context.Context, rawURL string, screenshot ...*[]byte) (RenderedPage, error) {
	executable, err := findChromeExecutable(b.cfg.Executable)
	if err != nil {
		return RenderedPage{}, err
	}
	queued := time.Now()
	release, err := disposableBrowsers.acquire(queueCtx)
	if err != nil {
		return RenderedPage{}, err
	}
	defer release()
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(queueCtx, deadline.Add(time.Since(queued)))
		defer cancel()
	}

	if b.cfg.ReuseProcess && len(screenshot) == 0 {
		if page, ok, err := b.renderOnWarmBrowser(ctx, executable, rawURL); ok {
			return page, err
		}
	}

	dirs, err := newBrowserSandboxDirs("diana-render-browser-")
	if err != nil {
		return RenderedPage{}, err
	}
	defer dirs.remove()

	return b.renderObservable(ctx, executable, dirs.root, dirs.profile, dirs.cache, dirs.crash, rawURL, screenshot...)
}

// renderDisplay 是一次性有头浏览器共用的那块屏：有图形会话就用现成的，Linux 容器里
// 按需拉一块 Xvfb，之后一直留着给后面的渲染用。
var renderDisplay = &xvfb.Shared{Width: 1920, Height: 1080}

// errNoRenderDisplay 是有头浏览器凑不出屏幕：只用有头，不回退无头。
var errNoRenderDisplay = errors.New("有头浏览器需要图形界面：当前环境既没有 DISPLAY/WAYLAND_DISPLAY，也没装 Xvfb（Debian/Ubuntu：apt-get install -y xvfb）")

// resolveBrowserDisplay 返回要补给有头浏览器进程的环境变量。
var resolveBrowserDisplay = func() ([]string, error) {
	env, ok := renderDisplay.Env()
	if !ok {
		return nil, errNoRenderDisplay
	}
	return env, nil
}

func sandboxedBrowserConfigWithDefaults(cfg SandboxedBrowserConfig) SandboxedBrowserConfig {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultRenderBrowserTimeout
	}
	if cfg.Timeout > MaxAllowedBrowserTimeoutMS*time.Millisecond {
		cfg.Timeout = MaxAllowedBrowserTimeoutMS * time.Millisecond
	}
	if cfg.MaxHTMLBytes <= 0 {
		cfg.MaxHTMLBytes = defaultRenderBrowserHTMLBytes
	}
	if cfg.VirtualTimeBudget <= 0 {
		cfg.VirtualTimeBudget = defaultRenderBrowserVirtualTime
	}
	if cfg.VirtualTimeBudget > 15*time.Second {
		cfg.VirtualTimeBudget = 15 * time.Second
	}
	if cfg.StabilityWindow <= 0 {
		cfg.StabilityWindow = 900 * time.Millisecond
	}
	if cfg.StabilityWindow > 5*time.Second {
		cfg.StabilityWindow = 5 * time.Second
	}
	if cfg.NetworkIdleWindow <= 0 {
		cfg.NetworkIdleWindow = 750 * time.Millisecond
	}
	if cfg.NetworkIdleWindow > 5*time.Second {
		cfg.NetworkIdleWindow = 5 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.PollInterval < 100*time.Millisecond {
		cfg.PollInterval = 100 * time.Millisecond
	}
	if cfg.PollInterval > time.Second {
		cfg.PollInterval = time.Second
	}
	if cfg.SettledGrace <= 0 {
		cfg.SettledGrace = defaultRenderBrowserSettledGrace
	}
	// 宽限期不能短于稳定窗（否则 contentStable 一成立就收尾，宽限形同虚设），也
	// 不能长过观察窗（那就永远轮不到它）。
	if cfg.SettledGrace < cfg.StabilityWindow {
		cfg.SettledGrace = cfg.StabilityWindow
	}
	if cfg.SettledGrace > cfg.VirtualTimeBudget {
		cfg.SettledGrace = cfg.VirtualTimeBudget
	}
	return cfg
}

// RenderBrowserStatus 是一次性渲染浏览器的可用性探测结果。
type RenderBrowserStatus struct {
	Available bool
	Path      string
	Version   string
	Engine    string
	// Detail 在不可用时说明卡在哪一步，直接给用户看。
	Detail string
}

// ProbeRenderBrowser 检查沙盒渲染现在能不能真的跑起来。
//
// 判定以「--version 真的执行成功」为准，而不是文件存在：架构不匹配、缺动态库、
// 悬空的符号链接都能骗过存在性检查，却一渲染就失败——那时候用户已经在群里发过
// 链接了，只会看到一句「渲染失败」，还不知道是环境问题。
func ProbeRenderBrowser(ctx context.Context, configured string) RenderBrowserStatus {
	path, err := findChromeExecutable(configured)
	if err != nil {
		return RenderBrowserStatus{Detail: renderBrowserProbeDetail(configured)}
	}
	// Windows 上的 chrome.exe 是 GUI 子系统程序，--version 什么都不往标准输出写，
	// 拿它判活会把装好的 Chrome 判成不可用。这里退回到「可执行文件存在」，
	// 版本号留空。
	if runtime.GOOS == "windows" {
		return RenderBrowserStatus{Available: true, Path: path, Engine: "chrome"}
	}
	probeCtx, cancel := context.WithTimeout(ctx, renderBrowserProbeTimeout)
	defer cancel()
	output, err := procgroup.CommandContext(probeCtx, path, "--version").CombinedOutput()
	if err != nil {
		detail := "找到了 " + path + "，但它执行失败"
		if message := compactBrowserError(string(output)); message != "" {
			detail += "：" + message
		}
		return RenderBrowserStatus{Path: path, Detail: detail}
	}
	version := strings.TrimSpace(firstNonEmptyLine(string(output)))
	return RenderBrowserStatus{Available: true, Path: path, Version: version, Engine: "chrome"}
}

// ProbeRenderBrowserRendering 验证版本、本地截图及网页沙箱/CDP 执行。
// --version 只能证明文件能执行，不能发现浏览器启动后卡住、沙箱参数不兼容或无法
// 产出 PNG。插件依赖页用这个探测，结论才和真正调用时一致。
func ProbeRenderBrowserRendering(ctx context.Context, configured string) RenderBrowserStatus {
	status := ProbeRenderBrowser(ctx, configured)
	if !status.Available {
		return status
	}
	probeCtx, cancel := context.WithTimeout(ctx, renderBrowserProbeTimeout)
	defer cancel()
	executable := status.Path
	_, err := captureHTMLScreenshot(probeCtx, ScreenshotRequest{
		HTML:       `<!doctype html><meta charset="utf-8"><title>Diana browser probe</title><body>ok</body>`,
		Width:      64,
		Height:     64,
		Executable: executable,
		Timeout:    renderBrowserProbeTimeout,
	})
	if err != nil {
		status.Available = false
		status.Detail = "找到了 " + status.Path + "，但真实截图失败：" + err.Error()
		return status
	}
	sandboxCtx, cancelSandbox := context.WithTimeout(ctx, renderBrowserProbeTimeout)
	defer cancelSandbox()
	if err := probeSandboxedChrome(sandboxCtx, status.Path); err != nil {
		status.Available = false
		status.Detail = "找到了 " + status.Path + "，但网页沙箱启动失败：" + err.Error()
		// 启动报错里已经带了换档提示（见 WithBrowserSandboxHint）就不再重复。
		if !strings.Contains(err.Error(), "浏览器沙箱") {
			status.Detail += "。Docker 部署请使用项目提供的 chromium-seccomp.json；宿主机禁用了用户命名空间时需由管理员放开；放不开（proot 等）可以在浏览器页把「浏览器沙箱」改成「自动」或「关闭」"
		}
	}
	return status
}

func renderBrowserProbeDetail(configured string) string {
	if strings.TrimSpace(configured) != "" {
		return "配置的浏览器路径不存在：" + strings.TrimSpace(configured)
	}
	return "没有找到 Chromium / Google Chrome"
}

func firstNonEmptyLine(value string) string {
	for _, line := range strings.Split(value, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// testChromeExecutable 只给测试用：非空时代替自动查找，让默认路径落到假浏览器上。
var testChromeExecutable string

// findChromeExecutable 解析浏览器可执行文件。网页渲染、截图和可用性探测共用它，
// 所以几条路径找到的永远是同一个浏览器。configured 为空时按常见安装位置自动找，
// 不读环境变量。
func findChromeExecutable(configured string) (string, error) {
	configured = strings.TrimSpace(configured)
	if configured == "" {
		configured = testChromeExecutable
	}
	if configured != "" {
		if info, err := os.Stat(configured); err == nil && !info.IsDir() {
			return configured, nil
		}
		if path, err := exec.LookPath(configured); err == nil {
			return path, nil
		}
		return "", fmt.Errorf("configured browser executable not found: %s", configured)
	}

	// Termux 的程序都在 $PREFIX/bin，服务管理器起的进程 PATH 里未必有它。
	paths := termux.ChromiumPaths()
	switch runtime.GOOS {
	case "darwin":
		paths = append(paths,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		)
	case "linux":
		// systemd 起的服务通常只继承 /usr/bin:/bin:/usr/sbin:/sbin，snap 和 /opt
		// 下装的浏览器靠 PATH 一个都找不到，界面上就成了「没装浏览器」。
		paths = append(paths,
			"/opt/google/chrome/chrome",
			"/snap/bin/chromium",
			"/usr/lib/chromium/chromium",
			"/usr/lib/chromium-browser/chromium-browser",
		)
		// WebUI 依赖管理从 Chrome for Testing 下载的完整版 Chrome（slim 镜像
		// 没有包管理器权限时的无 root 安装路），位置约定跟着 APP_DB_PATH 走。
		paths = append(paths, downloadedChromePaths()...)
	case "windows":
		for _, base := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
			if base == "" {
				continue
			}
			paths = append(paths,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
	}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "msedge"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("Chrome/Chromium executable was not found")
}

// sandboxedChromeBaseArgs 是两条渲染路径共用的沙盒加固参数：CDP 那条（网页渲染）
// 和一次性截图那条（关系图）。
//
// 抽出来之前截图自己手抄了一份子集，抄漏的不只是重复代码——它没有
// --host-resolver-rules，也就是说那条路没有把 localhost 和内网域名挡掉，加固强度
// 和网页渲染不一样。同一个进程里跑的两个浏览器，沙盒不该有强弱之分。
//
// 只放两条路都成立的参数：带模式色彩的（远程调试端口、截图输出、窗口尺寸）留给
// 各自的调用点追加。
// browserSandboxDirs 是一次浏览器运行的临时目录组：整棵树只归这次运行，用完删掉。
// 两条渲染路径都要它，别再各写一遍——目录权限（0700）和清理时机这种事，写错一次
// 就是一个留在 /tmp 里的可读 profile。
type browserSandboxDirs struct {
	root    string
	profile string
	cache   string
	crash   string
}

// chromeSingletonSocketSuffix 是 Chrome 在 TMPDIR 下建单实例套接字的路径尾巴。
// Unix 套接字路径上限 108 字节（macOS 104），超了 Chrome 报「Socket path too long」直接 abort。
const chromeSingletonSocketSuffix = "/org.chromium.Chromium.XXXXXX/SingletonSocket"

// shortBrowserTempPrefix 是临时目录太深时换用的前缀。
const shortBrowserTempPrefix = "dhb-"

// browserSandboxPrefix 在系统临时目录太深时把前缀换短：根目录同时是 Chrome 的 TMPDIR，
// 安卓 Termux 的临时目录是 /data/data/com.termux/files/usr/tmp，拼上长前缀就超出套接字
// 路径上限，浏览器起不来。MkdirTemp 在前缀后面补 10 位随机数。
func browserSandboxPrefix(tempDir, prefix string) string {
	if len(filepath.Join(tempDir, prefix))+10+len(chromeSingletonSocketSuffix) > 103 {
		return shortBrowserTempPrefix
	}
	return prefix
}

func newBrowserSandboxDirs(prefix string) (browserSandboxDirs, error) {
	root, err := os.MkdirTemp("", browserSandboxPrefix(os.TempDir(), prefix))
	if err != nil {
		return browserSandboxDirs{}, err
	}
	dirs := browserSandboxDirs{
		root:    root,
		profile: filepath.Join(root, "profile"),
		cache:   filepath.Join(root, "cache"),
		crash:   filepath.Join(root, "crash"),
	}
	if err := os.Chmod(root, 0o700); err != nil {
		dirs.remove()
		return browserSandboxDirs{}, err
	}
	for _, dir := range []string{dirs.profile, dirs.cache, dirs.crash} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			dirs.remove()
			return browserSandboxDirs{}, err
		}
	}
	return dirs, nil
}

func (d browserSandboxDirs) remove() {
	if d.root != "" {
		_ = os.RemoveAll(d.root)
	}
}

// downloadedChromePaths 返回 WebUI 依赖管理下载的 Chrome for Testing 完整版
// Chrome 候选路径。位置约定与 assistant 包的媒体/工作区目录一致：优先
// DIANA_BROWSER_DIR，否则跟着 APP_DB_PATH 走，最后回落到用户缓存目录。
func downloadedChromePaths() []string {
	dir := strings.TrimSpace(os.Getenv("DIANA_BROWSER_DIR"))
	if dir == "" {
		if dbPath := strings.TrimSpace(os.Getenv("APP_DB_PATH")); dbPath != "" {
			dir = filepath.Join(filepath.Dir(dbPath), "browser")
		} else if cacheDir, err := os.UserCacheDir(); err == nil {
			dir = filepath.Join(cacheDir, "diana", "browser")
		}
	}
	var dirs []string
	// root 运行时依赖页把 Chrome 装到 diana 用户够得着的目录（见 internal/browseruser），
	// 排在前面：数据目录在 /root 下的老安装重装一次就换过来。
	if shared := browseruser.DownloadDir(); shared != "" {
		dirs = append(dirs, shared)
	}
	if dir != "" {
		dirs = append(dirs, dir)
	}
	var paths []string
	for _, dir := range dirs {
		paths = append(paths,
			filepath.Join(dir, "chrome-linux64", "chrome"),
			filepath.Join(dir, "chrome-linux-arm64", "chrome"),
		)
	}
	return paths
}

func sandboxedChromeBaseArgs(profileDir, cacheDir, crashDir string) []string {
	return sandboxedChromeBaseArgsForMode(profileDir, cacheDir, crashDir, false)
}

func sandboxedChromeBaseArgsForMode(profileDir, cacheDir, crashDir string, headless bool) []string {
	args := []string{
		"--user-data-dir=" + profileDir,
		"--disk-cache-dir=" + cacheDir,
		"--crash-dumps-dir=" + crashDir,
		"--disable-extensions",
		// Docker 默认只给 64MB 的 /dev/shm，Chrome 渲染稍大的页面（B 站首页就够）会
		// 把它撑爆，标签页崩掉、调试连接断开，调用方看到的是 broken pipe 或整个浏览器
		// 卡死。改用 /tmp 放共享内存，不再依赖容器的 shm 大小；非 Linux 上这个开关无效。
		// 放在代码里而不是只在 docker-compose.yml 里调 shm_size：docker run、k8s、
		// 用户自己改过的 Compose 文件都照样生效，代价是共享内存落在磁盘上，略慢。
		"--disable-dev-shm-usage",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-domain-reliability",
		"--disable-features=AutofillServerCommunication,MediaRouter,OptimizationHints,Translate",
		"--disable-notifications",
		"--disable-sync",
		"--metrics-recording-only",
		"--mute-audio",
		"--no-default-browser-check",
		"--no-first-run",
		"--no-pings",
		"--password-store=basic",
		"--use-mock-keychain",
		"--hide-scrollbars",
		// 有头模式会继承宿主显示器的 ICC 色彩配置；固定 sRGB，网页截图和 SVG/HTML
		// 转 PNG 才不会因运行机器不同而偏色。
		"--force-color-profile=srgb",
		// UA 用 Chrome 自己的，不覆盖（原因见 BrowserUserAgent）；语言偏好跟 HTTP
		// 抓取那条路共用。
		"--lang=zh-CN",
		"--accept-lang=" + BrowserAcceptLanguage,
		// 关掉 Blink 的自动化标记，navigator.webdriver 才不会是 true。这是页面里
		// 一行 JS 就能读到的字段，UA 改了它没改等于没改。
		"--disable-blink-features=AutomationControlled",
		"--host-resolver-rules=MAP localhost ~NOTFOUND, MAP *.localhost ~NOTFOUND, MAP *.local ~NOTFOUND, MAP host.docker.internal ~NOTFOUND, MAP gateway.docker.internal ~NOTFOUND",
	}
	if headless {
		args = append([]string{"--headless=new"}, args...)
	}
	if browserNoSandbox() {
		args = append(args, "--no-sandbox")
	}
	return args
}

func sandboxedChromeArgs(profileDir, cacheDir, crashDir string, cfg SandboxedBrowserConfig) []string {
	return sandboxedChromeArgsForWindow(profileDir, cacheDir, crashDir, cfg.Window)
}

func sandboxedChromeArgsForWindow(profileDir, cacheDir, crashDir string, window BrowserWindow) []string {
	args := append(sandboxedChromeBaseArgsForMode(profileDir, cacheDir, crashDir, false),
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--window-size=1280,960",
	)
	// 不开启动窗口：macOS 上 Chrome 一开窗口就抢到前台，每读一个链接就把
	// 人正在用的窗口抢走一次。页面由 openBackgroundPage 在后台另开。
	return append(args, "--no-startup-window")
}

func sandboxedBrowserEnvironment(current []string, root string) []string {
	blocked := map[string]bool{
		"HOME": true, "TMPDIR": true, "XDG_CACHE_HOME": true,
		"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true,
	}
	out := make([]string, 0, len(current)+5)
	for _, value := range current {
		key, _, _ := strings.Cut(value, "=")
		if !blocked[key] {
			out = append(out, value)
		}
	}
	return append(out,
		"HOME="+root,
		"TMPDIR="+root,
		"XDG_CACHE_HOME="+filepath.Join(root, "xdg-cache"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "xdg-config"),
		"XDG_DATA_HOME="+filepath.Join(root, "xdg-data"),
	)
}

func validateSandboxedBrowserURL(ctx context.Context, value string) error {
	if err := validateBrowserURL(value); err != nil {
		return err
	}
	return netguard.ValidatePublicURLStrict(ctx, value)
}

func parseRenderedPage(data []byte, requestedURL string, truncated bool) (RenderedPage, error) {
	document, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return RenderedPage{}, fmt.Errorf("parse rendered page: %w", err)
	}
	page := RenderedPage{
		RequestedURL: requestedURL,
		URL:          requestedURL,
		Truncated:    truncated,
	}
	title := normalizeRenderedText(nodeText(findElement(document, "title")))
	// Some sites abbreviate the browser-tab title but retain the full headline
	// in Open Graph metadata. Only replace a matching, explicitly shortened title.
	fullTitle := normalizeRenderedText(metaContent(document, "property", "og:title"))
	prefix := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(title, "..."), "…"))
	if title == "" || (prefix != title && prefix != "" && strings.HasPrefix(fullTitle, prefix) && len(fullTitle) > len(title)) {
		title = firstNonEmptyString(fullTitle, title)
	}
	page.Title = title
	page.Description = strings.TrimSpace(firstNonEmptyString(
		metaContent(document, "name", "description"),
		metaContent(document, "property", "og:description"),
	))
	if canonical := firstNonEmptyString(
		linkHref(document, "canonical"),
		metaContent(document, "property", "og:url"),
	); canonical != "" {
		if resolved := resolveRenderedPageURL(requestedURL, canonical); resolved != "" {
			page.URL = resolved
		}
	}
	content := renderedContentRoot(document)
	page.Text = normalizeRenderedText(visibleNodeText(content))
	if page.Title == "" && page.Description == "" && page.Text == "" {
		return RenderedPage{}, errors.New("browser rendered an empty page")
	}
	page.Links = renderedPageLinks(document, requestedURL)
	page.Images = renderedPageImages(document, requestedURL)
	return page, nil
}

func renderedContentRoot(document *html.Node) *html.Node {
	article, main := findElement(document, "article"), findElement(document, "main")
	if main != nil {
		heading := findElement(main, "h1")
		// A recommendation card may be the first article. It must not replace
		// the main page's heading and content. Keep article-only extraction for
		// README-style pages whose primary heading belongs to the article.
		if article == nil || !renderedNodeWithin(article, main) || (heading != nil && !renderedNodeWithin(heading, article)) {
			return main
		}
	}
	return firstNonNilNode(article, main, findElement(document, "body"), document)
}

func renderedNodeWithin(node, parent *html.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if current == parent {
			return true
		}
	}
	return false
}

// renderedPageImages 先放 og:image（通常是这一页的主图），再按出现顺序放正文里的 <img>。
// 懒加载的图片 src 往往是占位符，真实地址在 data-src 里。明确标了小尺寸的是图标或
// 统计像素，SVG 多是图标且发不出去，一并跳过。
func renderedPageImages(document *html.Node, base string) []RenderedImage {
	var images []RenderedImage
	seen := map[string]bool{}
	add := func(raw, alt string) {
		resolved := resolveRenderedPageURL(base, strings.TrimSpace(raw))
		if resolved == "" || seen[resolved] {
			return
		}
		if path := strings.ToLower(resolved); strings.Contains(path, ".svg") {
			return
		}
		seen[resolved] = true
		images = append(images, RenderedImage{URL: resolved, Alt: normalizeRenderedText(alt)})
	}
	add(metaContent(document, "property", "og:image"), metaContent(document, "property", "og:image:alt"))
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil || nodeIsHidden(node) {
			return
		}
		if node.Type == html.ElementNode && strings.EqualFold(node.Data, "img") {
			if renderedImageTooSmall(nodeAttr(node, "width")) || renderedImageTooSmall(nodeAttr(node, "height")) {
				return
			}
			add(firstNonEmptyString(nodeAttr(node, "data-src"), nodeAttr(node, "src")), nodeAttr(node, "alt"))
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	return images
}

func renderedImageTooSmall(value string) bool {
	size, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(value), "px"))
	return err == nil && size < 64
}

// renderedLinkCardChars 用来认出一条链接所在的「结果卡片」：往上最多三层，取正文不超过
// 这个长度的最外层祖先。再往上就是整列结果或整页，不再是这一条的摘要。它决定摘要从
// 哪个元素取，不截摘要本身。
const renderedLinkCardChars = 1200

// renderedLinkSnippet 取链接所在卡片的整段文字，给搜索引擎结果页当摘要。
func renderedLinkSnippet(node *html.Node, text string) string {
	snippet := ""
	for parent, depth := node.Parent, 0; parent != nil && depth < 3; parent, depth = parent.Parent, depth+1 {
		context := normalizeRenderedText(visibleNodeText(parent))
		if len([]rune(context)) > renderedLinkCardChars {
			break
		}
		if len(context) > len(text)+20 {
			snippet = context
		}
	}
	return snippet
}

func renderedPageLinks(document *html.Node, base string) []RenderedLink {
	var links []RenderedLink
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil || nodeIsHidden(node) {
			return
		}
		if node.Type == html.ElementNode && strings.EqualFold(node.Data, "a") {
			if resolved := resolveRenderedPageURL(base, strings.TrimSpace(nodeAttr(node, "href"))); resolved != "" {
				text := normalizeRenderedText(visibleNodeText(node))
				if text != "" {
					links = append(links, RenderedLink{URL: resolved, Text: text, Snippet: renderedLinkSnippet(node, text)})
				}
			}
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	return links
}

func findElement(node *html.Node, tag string) *html.Node {
	if node == nil {
		return nil
	}
	if node.Type == html.ElementNode && strings.EqualFold(node.Data, tag) {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, tag); found != nil {
			return found
		}
	}
	return nil
}

func firstNonNilNode(nodes ...*html.Node) *html.Node {
	for _, node := range nodes {
		if node != nil {
			return node
		}
	}
	return nil
}

func nodeText(node *html.Node) string {
	if node == nil {
		return ""
	}
	var builder strings.Builder
	var walk func(*html.Node)
	walk = func(current *html.Node) {
		if current.Type == html.TextNode {
			builder.WriteString(current.Data)
			builder.WriteByte(' ')
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return builder.String()
}

func visibleNodeText(node *html.Node) string {
	if node == nil {
		return ""
	}
	var builder strings.Builder
	var walk func(*html.Node, bool)
	walk = func(current *html.Node, hidden bool) {
		if current == nil {
			return
		}
		if current.Type == html.ElementNode {
			// 文档目录只重复章节标题，不能挤掉正文里的实现与条件。
			for _, attr := range current.Attr {
				if attr.Key == "class" || attr.Key == "id" {
					for _, token := range strings.Fields(strings.ToLower(attr.Val)) {
						if token == "toc" || token == "table-of-contents" {
							return
						}
					}
				}
			}
			tag := strings.ToLower(current.Data)
			switch tag {
			case "script", "style", "noscript", "svg", "canvas", "template", "head", "nav":
				return
			}
			hidden = hidden || nodeIsHidden(current)
			if hidden {
				return
			}
			if renderedBlockTags[tag] {
				builder.WriteByte('\n')
			}
		}
		if current.Type == html.TextNode && !hidden {
			builder.WriteString(current.Data)
			builder.WriteByte(' ')
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child, hidden)
		}
		if current.Type == html.ElementNode && renderedBlockTags[strings.ToLower(current.Data)] {
			builder.WriteByte('\n')
		}
	}
	walk(node, false)
	return builder.String()
}

var renderedBlockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true,
	"br": true, "dd": true, "div": true, "dl": true, "dt": true,
	"fieldset": true, "figcaption": true, "figure": true, "footer": true,
	"form": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "header": true, "hr": true, "li": true,
	"main": true, "nav": true, "ol": true, "p": true, "pre": true,
	"section": true, "table": true, "tbody": true, "td": true,
	"tfoot": true, "th": true, "thead": true, "tr": true, "ul": true,
}

func nodeIsHidden(node *html.Node) bool {
	for _, attr := range node.Attr {
		key := strings.ToLower(attr.Key)
		value := strings.ToLower(strings.TrimSpace(attr.Val))
		switch key {
		case "hidden":
			return true
		case "aria-hidden":
			return value == "true"
		case "style":
			compact := strings.ReplaceAll(value, " ", "")
			return strings.Contains(compact, "display:none") || strings.Contains(compact, "visibility:hidden")
		}
	}
	return false
}

func metaContent(document *html.Node, attrName, attrValue string) string {
	var result string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil || result != "" {
			return
		}
		if node.Type == html.ElementNode && strings.EqualFold(node.Data, "meta") && strings.EqualFold(nodeAttr(node, attrName), attrValue) {
			result = normalizeRenderedText(nodeAttr(node, "content"))
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	return result
}

func linkHref(document *html.Node, rel string) string {
	var result string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil || result != "" {
			return
		}
		if node.Type == html.ElementNode && strings.EqualFold(node.Data, "link") {
			for _, value := range strings.Fields(strings.ToLower(nodeAttr(node, "rel"))) {
				if value == strings.ToLower(rel) {
					result = strings.TrimSpace(nodeAttr(node, "href"))
					return
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(document)
	return result
}

func nodeAttr(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val
		}
	}
	return ""
}

func resolveRenderedPageURL(base, candidate string) string {
	baseURL, err := url.Parse(base)
	if err != nil {
		return ""
	}
	candidateURL, err := url.Parse(candidate)
	if err != nil {
		return ""
	}
	resolved := baseURL.ResolveReference(candidateURL)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return ""
	}
	return resolved.String()
}

func normalizeRenderedText(value string) string {
	value = strings.ReplaceAll(value, "\u00a0", " ")
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	lines := strings.Split(value, "\n")
	out := make([]string, 0, len(lines))
	last := ""
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || line == last {
			continue
		}
		out = append(out, line)
		last = line
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func truncateText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "\n...[truncated]"
}

func compactBrowserError(value string) string {
	lines := strings.Split(strings.TrimSpace(value), "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return truncateText(strings.Join(lines, " "), 600)
}

type cappedBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	originalLength := len(data)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(data) > remaining {
			data = data[:remaining]
			b.truncated = true
		}
		_, _ = b.buffer.Write(data)
	} else if originalLength > 0 {
		b.truncated = true
	}
	return originalLength, nil
}

func (b *cappedBuffer) Bytes() []byte  { return b.buffer.Bytes() }
func (b *cappedBuffer) String() string { return b.buffer.String() }
func (b *cappedBuffer) Len() int       { return b.buffer.Len() }

type BrowserRenderTool struct {
	renderer PageRenderer
	// reads 记批量读取里发起的每一页，见 browser_render_batch.go。零值可用。
	reads browserRenderReads
}

func NewBrowserRenderTool(renderer PageRenderer) *BrowserRenderTool {
	if renderer == nil {
		renderer = NewSandboxedBrowser(SandboxedBrowserConfig{Window: BrowserWindowHidden, ReuseProcess: true})
	}
	return &BrowserRenderTool{renderer: renderer}
}

func (t *BrowserRenderTool) Name() string { return "browser_render" }

func (t *BrowserRenderTool) CatalogDescription() string {
	return "无登录态读取公网网页正文与链接（links）；搜索定位出处后核对一手原文（urls 可并行开 3 页，find 整页定位，next_offset 续读，勿猜网址）"
}

func (t *BrowserRenderTool) Description() string {
	return `用一次性沙箱浏览器读取公网网页，不带用户登录态。技术、项目能力、价格或版本调研，在搜索定位到出处后用本工具核对一手原文，不能只靠搜索摘要收尾。返回正文和页面上的链接（links），要看站内别的页面就从 links 里取真实网址再打开，不要猜网址。` +
		`装不下的页面会分页，照结果里的 next_offset 续读；找特定段落填 find 在整页定位，不能把目录标题当实现依据。GitHub Release 地址改读官方 API 的版本与发布时间。` +
		`要核对几个候选来源时，把 url 填最相关的一个、其余填进 urls 一次并行打开（最多 3 个），不要一页一页地读。`
}

func (t *BrowserRenderTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"url"}, map[string]any{
		"url":    toolStringParam("公网页面地址，或搜索结果的 ref 编号"),
		"urls":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "同时打开的其他页面地址，和 url 合计最多 3 个"},
		"find":   toolStringParam("在整页正文里查找的关键词，多个用 | 隔开，如 pricing|价格|套餐"),
		"offset": toolIntParam("续读位置：照抄上次结果的 next_offset，或填 find_offsets 里的值读那段正文（find 要保持不变）；默认从头"),
		"engine": toolEnumParam("上次读到的正文缺内容、缺图片或页面要 JS 渲染时填 browser，跳过快速读取和缓存、用本地浏览器重新渲染；默认 auto",
			RenderEngineAuto, RenderEngineBrowser),
	})
}

func (t *BrowserRenderTool) OutputSchema() map[string]any {
	single := toolObjectSchema([]string{"url"}, map[string]any{
		"url":          map[string]any{"type": "string"},
		"title":        map[string]any{"type": "string"},
		"text":         map[string]any{"type": "string"},
		"links":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"find_matches": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"find_offsets": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		"next_offset":  map[string]any{"type": "integer"},
	})
	batchItem := toolObjectSchema([]string{"requested_url"}, map[string]any{
		"requested_url": map[string]any{"type": "string"},
		"url":           map[string]any{"type": "string"},
		"title":         map[string]any{"type": "string"},
		"text":          map[string]any{"type": "string"},
		"links":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"pending":       map[string]any{"type": "boolean"},
		"error":         map[string]any{"type": "string"},
	})
	batch := toolObjectSchema([]string{"pages"}, map[string]any{
		"pages": map[string]any{"type": "array", "items": batchItem},
	})
	return map[string]any{"anyOf": []any{single, batch}}
}

func (t *BrowserRenderTool) Run(ctx context.Context, input map[string]any) (string, error) {
	rawURL := stringFromInput(input, "url")
	if strings.TrimSpace(rawURL) == "" {
		return "", errors.New(`browser_render 缺少必填 url。请重新调用，arguments 形如 {"url":"完整的 HTTP(S) 网址","find":"可选页内关键词"}。不要只发工具名，也不要把 url 放进 input 子对象；搜索时使用已编码关键词的搜索引擎网址，读来源时照抄来源 URL。`)
	}
	budget := readingPageBudget(ctx)
	ctx = WithRenderEngine(ctx, stringFromInput(input, "engine"))
	if urls := browserRenderURLs(input); len(urls) > 1 {
		// 并行读几页时每页各给一份小页，合计不超过单次结果上限。
		return t.runBatch(ctx, urls, stringFromInput(input, "find"), min(budget*len(urls), max(ToolOutputBudget(ctx), ToolOutputMaxChars)))
	}
	// 同一页刚读过（批量里没等到的那页，或者上一次分页读到一半）就接着用那次的结果，
	// 续读时页面不重新渲染，offset 也对得上。没读过就照常在调用方的期限里读，读成功
	// 了记下来给续读用：不走批量的后台期限，快速读取失败退回浏览器时时间照旧够用。
	engine := renderEngineFromContext(ctx)
	page, err, started := t.reads.await(ctx, engine, rawURL)
	if !started {
		if page, err = t.renderer.Render(ctx, rawURL); err == nil {
			t.reads.remember(engine, rawURL, page)
		}
	}
	if err != nil {
		return "", err
	}
	return browserRenderOutput(page, stringFromInput(input, "find"), intFromInput(input, "offset", 0), budget)
}
