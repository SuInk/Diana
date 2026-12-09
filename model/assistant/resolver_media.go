// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/netguard"
)

const (
	defaultPlatformTimeout  = 60 * time.Second
	defaultVideoMaxMB       = 200
	defaultVideoMaxDuration = 15 * 60
	defaultVideoMaxHeight   = 720
	douyinPlayURL           = "https://aweme.snssdk.com/aweme/v1/play/?video_id=%s&ratio=%s&line=0"
	// 2026-09 抖音在 detail 接口前加了 Argus 网关：带浏览器全套参数的请求会被拒为
	// "Uifid Not Found"，补上 uifid 头之后又要 "Signature Not Found"。以 open.douyin.com
	// 为来源、只带 aweme_id 和 aid 的精简请求不走这道校验，不需要 Cookie 和签名。
	douyinOpenDetailAPI = "https://www.douyin.com/aweme/v1/web/aweme/detail/?aweme_id=%s&aid=6383"
	// 移动端 feed 走 App 协议，完全绕开 Argus，响应里会混入推荐内容，按 aweme_id 挑。
	douyinMobileUserAgent = "com.ss.android.ugc.aweme/300904 (Linux; U; Android 12; zh_CN; SM-G9730; Build/SQ3A.220705.004; Cronet/TTNetVersion:2e47e0ce 2022-05-19)"
	// Douyin started rejecting the shared Chrome 138 resolver identity on the
	// detail endpoint in September 2026, while a current desktop Chrome identity
	// succeeds with the same cookie and request parameters.
	douyinUserAgent       = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
	xiaohongshuExploreURL = "https://www.xiaohongshu.com/explore/%s?xsec_source=%s&xsec_token=%s"
)

var douyinMobileFeedAPIs = []string{
	"https://api5-normal-c-hl.amemv.com/aweme/v1/feed/?aweme_id=%s&aid=1128",
	"https://aweme.snssdk.com/aweme/v1/feed/?aweme_id=%s&aid=1128",
}

var (
	douyinIDPattern       = regexp.MustCompile(`(?i)/(?:video|note)/([0-9]+)`)
	xiaohongshuStateRegex = regexp.MustCompile(`(?is)window\.__INITIAL_STATE__=(.*?)</script>`)
)

type ytdlpInfo struct {
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Description      string            `json:"description"`
	Thumbnail        string            `json:"thumbnail"`
	Duration         float64           `json:"duration"`
	ViewCount        int64             `json:"view_count"`
	LikeCount        int64             `json:"like_count"`
	RequestedFormats []ytdlpFormat     `json:"requested_formats"`
	Formats          []ytdlpFormat     `json:"formats"`
	HTTPHeaders      map[string]string `json:"http_headers"`
}

type ytdlpFormat struct {
	URL         string            `json:"url"`
	Ext         string            `json:"ext"`
	VCodec      string            `json:"vcodec"`
	ACodec      string            `json:"acodec"`
	Height      int               `json:"height"`
	Width       int               `json:"width"`
	Filesize    int64             `json:"filesize"`
	ApproxSize  int64             `json:"filesize_approx"`
	HTTPHeaders map[string]string `json:"http_headers"`
}

type bilibiliViewResponse struct {
	Code int `json:"code"`
	Data struct {
		BVID     string `json:"bvid"`
		CID      int64  `json:"cid"`
		Title    string `json:"title"`
		Pic      string `json:"pic"`
		Desc     string `json:"desc"`
		Duration int    `json:"duration"`
		Owner    struct {
			Name string `json:"name"`
			Mid  int64  `json:"mid"`
		} `json:"owner"`
		Stat struct {
			View     int `json:"view"`
			Danmaku  int `json:"danmaku"`
			Reply    int `json:"reply"`
			Favorite int `json:"favorite"`
			Coin     int `json:"coin"`
			Share    int `json:"share"`
			Like     int `json:"like"`
		} `json:"stat"`
		Pages []struct {
			CID      int64 `json:"cid"`
			Duration int   `json:"duration"`
		} `json:"pages"`
	} `json:"data"`
	Message string `json:"message"`
}

type bilibiliPlayURLResponse struct {
	Code int `json:"code"`
	Data struct {
		Dash struct {
			Video []bilibiliDashMedia `json:"video"`
			Audio []bilibiliDashMedia `json:"audio"`
		} `json:"dash"`
		DURL []struct {
			URL       string   `json:"url"`
			BackupURL []string `json:"backup_url"`
			Size      int64    `json:"size"`
		} `json:"durl"`
	} `json:"data"`
	Message string `json:"message"`
}

type bilibiliDashMedia struct {
	BaseURL    string   `json:"base_url"`
	BaseURL2   string   `json:"baseUrl"`
	BackupURL  []string `json:"backup_url"`
	BackupURL2 []string `json:"backupUrl"`
	ID         int      `json:"id"`
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	Bandwidth  int      `json:"bandwidth"`
	Codecs     string   `json:"codecs"`
}

func downloadPlatformVideoFile(ctx context.Context, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !isKnownResolverPlatformURL(raw) {
		return ""
	}
	if isBilibiliURL(raw) {
		if path := downloadBilibiliVideoFile(ctx, raw); path != "" {
			return path
		}
	}
	if isDouyinURL(raw) {
		if path := downloadDouyinVideoFile(ctx, raw); path != "" {
			return path
		}
	}
	if isXiaohongshuURL(raw) {
		if path := downloadXiaohongshuVideoFile(ctx, raw); path != "" {
			return path
		}
	}
	if isTwitterURL(raw) {
		return downloadTwitterVideoFile(ctx, raw)
	}
	return downloadYTDLPVideoFile(ctx, raw)
}

func downloadYTDLPVideoFile(ctx context.Context, raw string) string {
	ytDLPPath, err := lookResolverCommand("yt-dlp")
	if err != nil {
		recordResolverFailure(ctx, "yt-dlp", err.Error())
		return ""
	}
	workDir, err := os.MkdirTemp("", "diana-resolver-video-*")
	if err != nil {
		recordResolverFailure(ctx, "创建下载目录", err.Error())
		return ""
	}
	outputPattern := filepath.Join(workDir, "video.%(ext)s")
	cmdCtx, cancel := context.WithTimeout(ctx, resolverSocialBudget)
	defer cancel()
	args, cleanup := ytDLPFullVideoDownloadArgs(ctx, outputPattern, raw)
	defer cleanup()
	cmd := procgroup.CommandContext(cmdCtx, ytDLPPath, args...)
	// yt-dlp 会自己去调 ffmpeg，子进程也得能找到这些目录。
	cmd.Env = resolverCommandEnv()
	if output, err := cmd.CombinedOutput(); err != nil {
		recordResolverFailure(ctx, "yt-dlp 下载", fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(output))))
		log.Printf("resolver yt-dlp video download failed for %s: %v: %s", raw, err, strings.TrimSpace(string(output)))
		_ = os.RemoveAll(workDir)
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(workDir, "video.*"))
	if err != nil || len(matches) == 0 {
		recordResolverFailure(ctx, "yt-dlp 下载", "进程结束后未生成媒体文件")
		_ = os.RemoveAll(workDir)
		return ""
	}
	sort.Strings(matches)
	path := matches[0]
	if !videoFileAllowed(ctx, path) {
		_ = os.RemoveAll(workDir)
		return ""
	}
	return path
}

func ytDLPFullVideoDownloadArgs(ctx context.Context, outputPattern, raw string) ([]string, func()) {
	args := []string{
		"--no-playlist",
		"--quiet",
		"--no-warnings",
		"-f", ytDLPFormatSelector(resolverVideoMaxHeight(ctx)),
		"--merge-output-format", "mp4",
		"-o", outputPattern,
	}
	if maxMB := resolverVideoDownloadMaxMB(ctx); maxMB > 0 {
		args = append(args, "--max-filesize", fmt.Sprintf("%dM", maxMB))
	}
	args, cleanup := prepareYTDLPResolverArgs(ctx, args, raw)
	return append(args, raw), cleanup
}

func prepareYTDLPResolverArgs(ctx context.Context, args []string, raw string) ([]string, func()) {
	cleanup := func() {}
	hasCookieFile := false
	// cookies 文件是站点登录态，路径来自插件设置或环境变量，用到时登记给 Agent 的
	// 挡读清单：run_command 的沙箱只限写不限读。
	if cookies := resolverYTDLPCookies(ctx); cookies != "" {
		agent.ProtectRuntimeFiles(cookies)
		args = append(args, "--cookies", cookies)
		hasCookieFile = true
	} else if cookies := defaultYTDLPCookiesPath(); cookies != "" && !hasResolverCredentials(ctx) {
		agent.ProtectRuntimeFiles(cookies)
		args = append(args, "--cookies", cookies)
		hasCookieFile = true
	}
	browser := credentialFromContext(ctx, func(c resolverCredentials) string { return c.CookiesBrowser })
	if !hasResolverCredentials(ctx) {
		browser = strings.TrimSpace(os.Getenv("DIANA_YTDLP_COOKIES_FROM_BROWSER"))
	}
	if browser != "" {
		args = append(args, "--cookies-from-browser", browser)
	}
	if proxy := resolverProxyURL(ctx); proxy != "" && resolverProxyCovers(ctx, raw) {
		args = append(args, "--proxy", proxy)
	}
	// yt-dlp 已废弃通过 --add-header 传递 Cookie，改为写入临时 Netscape cookie 文件，
	// 既消除 Deprecated Feature 警告，也避免 Cookie 跨重定向域泄漏。
	if !hasCookieFile {
		if domain, cookieHeader := ytDLPPlatformCookie(ctx, raw); domain != "" && cookieHeader != "" {
			if tmpFile, err := writeTempNetscapeCookieFile(domain, cookieHeader); err == nil {
				args = append(args, "--cookies", tmpFile)
				cleanup = func() { _ = os.Remove(tmpFile) }
			}
		}
	}
	return args, cleanup
}

func ytDLPPlatformCookie(ctx context.Context, raw string) (domain string, cookieHeader string) {
	if sessdata := bilibiliSessdata(ctx); sessdata != "" && isBilibiliURL(raw) {
		return ".bilibili.com", "SESSDATA=" + sessdata
	}
	cookie := platformCookieHeader(ctx, raw)
	if cookie == "" {
		return "", ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch {
	case hostMatchesDomain(host, "douyin.com"):
		return ".douyin.com", cookie
	case hostMatchesDomain(host, xiaohongshuHosts...):
		return ".xiaohongshu.com", cookie
	default:
		return "", ""
	}
}

func writeTempNetscapeCookieFile(domain, cookieHeader string) (string, error) {
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	written := 0
	for _, part := range strings.Split(cookieHeader, ";") {
		name, value, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if !ok || name == "" || strings.ContainsAny(name+value, "\r\n\t") {
			continue
		}
		fmt.Fprintf(&b, "%s\tTRUE\t/\tTRUE\t0\t%s\t%s\n", domain, name, value)
		written++
	}
	if written == 0 {
		return "", fmt.Errorf("no valid cookie pairs")
	}
	file, err := os.CreateTemp("", "diana-ytdlp-cookies-*.txt")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := file.WriteString(b.String()); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// Robot contexts never inherit environment credentials. The context-free path
// remains available for one-time legacy migration and standalone helpers.

func resolverYTDLPCookies(ctx context.Context) string {
	if value := credentialFromContext(ctx, func(c resolverCredentials) string { return c.YTDLPCookies }); value != "" || hasResolverCredentials(ctx) {
		return value
	}
	return strings.TrimSpace(os.Getenv("DIANA_YTDLP_COOKIES"))
}

func resolverProxyURL(ctx context.Context) string {
	if value := credentialFromContext(ctx, func(c resolverCredentials) string { return c.ProxyURL }); value != "" || hasResolverCredentials(ctx) {
		return value
	}
	return firstNonEmpty(os.Getenv("DIANA_RESOLVER_PROXY"), os.Getenv("RESOLVER_PROXY"))
}

func resolverDouyinCookie(ctx context.Context) string {
	if value := credentialFromContext(ctx, func(c resolverCredentials) string { return c.DouyinCookie }); value != "" || hasResolverCredentials(ctx) {
		return sanitizeResolverCookieHeader(value)
	}
	return sanitizeResolverCookieHeader(firstNonEmpty(os.Getenv("DIANA_DOUYIN_CK"), os.Getenv("DOUYIN_CK"), os.Getenv("douyin_ck")))
}

func resolverXHSCookie(ctx context.Context) string {
	if value := credentialFromContext(ctx, func(c resolverCredentials) string { return c.XHSCookie }); value != "" || hasResolverCredentials(ctx) {
		return sanitizeResolverCookieHeader(value)
	}
	return sanitizeResolverCookieHeader(firstNonEmpty(os.Getenv("DIANA_XHS_CK"), os.Getenv("XHS_CK"), os.Getenv("xhs_ck")))
}

// sanitizeResolverCookieHeader removes browser-export artifacts that cannot be
// sent as an HTTP Cookie header. Some browser extensions include a bare domain
// marker or decoded Unicode values (for example IsDouyinActive with Chinese
// text); Go rejects the whole header before the request reaches the platform.
func sanitizeResolverCookieHeader(raw string) string {
	raw = strings.TrimSpace(raw)
	// 从 curl 命令里复制的 -b '...' / -H "cookie: ..." 会连引号和头名一起贴进来。
	// 不剥掉的话首尾两个字段名值都带着引号，恰好常常就是登录字段。
	for _, quote := range []string{"'", `"`} {
		if len(raw) >= 2 && strings.HasPrefix(raw, quote) && strings.HasSuffix(raw, quote) {
			raw = strings.TrimSpace(raw[1 : len(raw)-1])
		}
	}
	if name, value, ok := strings.Cut(raw, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "cookie") {
		raw = strings.TrimSpace(value)
	}
	// Preserve the historical single-token form used by callers and tests. It
	// contains no browser-export structure to clean and is safe as an HTTP value.
	if !strings.Contains(raw, ";") && !strings.Contains(raw, "=") && resolverCookieHeaderASCII(raw) {
		return raw
	}
	parts := make([]string, 0, strings.Count(raw, ";")+1)
	for segment := range strings.SplitSeq(raw, ";") {
		segment = strings.TrimSpace(segment)
		name, value, ok := strings.Cut(segment, "=")
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if !ok || name == "" || !resolverCookieHeaderASCII(name) || !resolverCookieHeaderASCII(value) {
			continue
		}
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; ")
}

func resolverCookieHeaderASCII(value string) bool {
	for _, r := range value {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

// defaultYTDLPCookiesPaths 是约定的 yt-dlp cookies 位置：工作目录优先，其次是
// 数据目录（APP_DB_PATH 所在目录）。Docker 只挂数据目录，文件放那里才能跨容器保留，
// yt-dlp 回写 cookie 时也有权限。
func defaultYTDLPCookiesPaths() []string {
	var paths []string
	if path, err := filepath.Abs("ytb_cookies.txt"); err == nil {
		paths = append(paths, path)
	}
	if dbPath := strings.TrimSpace(os.Getenv("APP_DB_PATH")); dbPath != "" {
		if path, err := filepath.Abs(filepath.Join(filepath.Dir(dbPath), "ytb_cookies.txt")); err == nil && (len(paths) == 0 || path != paths[0]) {
			paths = append(paths, path)
		}
	}
	return paths
}

func defaultYTDLPCookiesPath() string {
	for _, path := range defaultYTDLPCookiesPaths() {
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() && info.Size() > 0 {
			return path
		}
	}
	return ""
}

func downloadDouyinVideoFile(ctx context.Context, raw string) string {
	detail, status := fetchDouyinDetail(ctx, raw)
	if status != "" {
		return ""
	}
	return downloadDouyinMediaDetailFile(ctx, detail)
}

func downloadDouyinMediaDetailFile(ctx context.Context, detail douyinMediaDetail) string {
	if douyinDetailIsImagePost(detail) {
		return ""
	}
	if douyinDetailTooLong(ctx, detail) {
		log.Printf("resolver douyin video too long: %dms > %ds", detail.Video.Duration, resolverVideoMaxDuration(ctx))
		return ""
	}
	headers := resolverCommonHeaders()
	headers["User-Agent"] = douyinUserAgent
	if detail.AwemeID != "" {
		headers["Referer"] = "https://www.douyin.com/video/" + detail.AwemeID
	}
	if cookie := resolverDouyinCookie(ctx); cookie != "" {
		headers["Cookie"] = cookie
	}
	maxHeight := resolverVideoMaxHeight(ctx)
	// 作品带了码率档就按清晰度和大小上限挑一档；挑出来的档下不动时不退回
	// play 接口，那边只会给同一份或更大的文件。
	if candidates := douyinVideoCandidates(detail.Video.BitRate, maxHeight, resolverVideoDownloadMaxBytes(ctx)); len(candidates) > 0 {
		for _, candidate := range candidates {
			for _, raw := range candidate.PlayAddr.URLList {
				if path := downloadGenericVideoFile(ctx, raw, headers); path != "" {
					return path
				}
			}
		}
		return ""
	}
	uri := strings.TrimSpace(detail.Video.PlayAddr.URI)
	if uri == "" {
		return ""
	}
	return downloadGenericVideoFile(ctx, douyinPlayAddrURL(uri, maxHeight), headers)
}

// douyinVideoBitRate 是 detail 里 video.bit_rate 的一档。
type douyinVideoBitRate struct {
	GearName string `json:"gear_name"`
	Format   string `json:"format"`
	IsH265   int    `json:"is_h265"`
	BitRate  int64  `json:"bit_rate"`
	PlayAddr struct {
		URLList  []string `json:"url_list"`
		DataSize int64    `json:"data_size"`
		Width    int      `json:"width"`
		Height   int      `json:"height"`
	} `json:"play_addr"`
}

// shortSide 是这一档的「几 p」：竖屏 720x1280 算 720p。
func (b douyinVideoBitRate) shortSide() int {
	if b.PlayAddr.Width > 0 && b.PlayAddr.Width < b.PlayAddr.Height {
		return b.PlayAddr.Width
	}
	return b.PlayAddr.Height
}

// douyinVideoCandidates 挑出清晰度、大小都在上限内的码率档，按清晰度从高到低，
// 同清晰度先 H.264、再按码率从高到低。dash 档是分离的音视频流，不能单独当成片下。
// maxHeight、maxBytes 为 0 表示不限；接口没给大小的档不按大小筛，下载时仍会限流截断。
func douyinVideoCandidates(rates []douyinVideoBitRate, maxHeight int, maxBytes int64) []douyinVideoBitRate {
	var out []douyinVideoBitRate
	for _, rate := range rates {
		if strings.EqualFold(rate.Format, "dash") || len(rate.PlayAddr.URLList) == 0 {
			continue
		}
		if maxHeight > 0 && rate.shortSide() > maxHeight {
			continue
		}
		if maxBytes > 0 && rate.PlayAddr.DataSize > maxBytes {
			continue
		}
		out = append(out, rate)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].shortSide(), out[j].shortSide(); a != b {
			return a > b
		}
		if out[i].IsH265 != out[j].IsH265 {
			return out[i].IsH265 == 0
		}
		return out[i].BitRate > out[j].BitRate
	})
	return out
}

// douyinDetailTooLong 判断作品时长是否超过管理员设置的上限；接口没给时长时不拦。
func douyinDetailTooLong(ctx context.Context, detail douyinMediaDetail) bool {
	return detail.Video.Duration > 0 && detail.Video.Duration > int64(resolverVideoMaxDuration(ctx))*1000
}

// douyinPlayAddrURL 把 play_addr 的 uri 换成可以直接下载的地址。
//
// uri 通常是 video_id，要拼到 play 接口上；但有些作品回的是完整的 CDN 地址，
// 那时再拼一次只会让 play 接口收到一个 URL 当 video_id，返回 0 字节。
func douyinPlayAddrURL(uri string, maxHeight int) string {
	if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
		return uri
	}
	return fmt.Sprintf(douyinPlayURL, uri, douyinPlayRatio(maxHeight))
}

// douyinPlayRatio 把清晰度上限换成 play 接口认的 ratio，最低给 540p。
func douyinPlayRatio(maxHeight int) string {
	switch {
	case maxHeight <= 0 || maxHeight >= 1080:
		return "1080p"
	case maxHeight >= 720:
		return "720p"
	default:
		return "540p"
	}
}

// douyinWebHeaders 组装抖音网页接口的请求头。配置了 Cookie 就一并带上：匿名请求
// 容易被风控盯上，登录态也决定能看到哪些内容。Argus 先看 uifid 请求头，缺了直接
// 403，所以 UIFID 除了留在 Cookie 里，还要单独作为请求头发一份。
func douyinWebHeaders(ctx context.Context, referer string) map[string]string {
	headers := resolverCommonHeaders()
	headers["User-Agent"] = douyinUserAgent
	headers["Accept-Language"] = "zh-CN,zh;q=0.8,zh-TW;q=0.7,zh-HK;q=0.5,en-US;q=0.3,en;q=0.2"
	if referer != "" {
		headers["Referer"] = referer
	}
	if cookie := resolverDouyinCookie(ctx); cookie != "" {
		headers["Cookie"] = cookie
		if uifid := douyinCookieValue(cookie, "UIFID"); uifid != "" {
			headers["uifid"] = uifid
		}
	}
	return headers
}

// douyinCookieValue 取出 Cookie 里的某个字段，用于把 UIFID 同时放进请求头。
func douyinCookieValue(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		key, value, found := strings.Cut(part, "=")
		if found && strings.TrimSpace(key) == name {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func downloadXiaohongshuVideoFile(ctx context.Context, raw string) string {
	note, status := fetchXiaohongshuNote(ctx, raw)
	if status != "" {
		return ""
	}
	if strings.TrimSpace(anyString(note["type"])) != "video" {
		return ""
	}
	for _, videoURL := range xiaohongshuVideoCandidateURLs(note) {
		if path := downloadGenericVideoFile(ctx, videoURL, xiaohongshuVideoDownloadHeaders()); path != "" {
			return path
		}
	}
	return ""
}

func downloadTwitterVideoFile(ctx context.Context, raw string) string {
	// X has no stable public media API. Use the bundled extractor instead of
	// the unauthenticated third-party endpoint from the historical version.
	return downloadYTDLPVideoFile(ctx, raw)
}

func downloadBilibiliVideoFile(ctx context.Context, raw string) string {
	if path := downloadBilibiliVideoFileViaAPI(ctx, raw); path != "" {
		return path
	}
	info, ok := ytdlpDumpInfo(ctx, raw)
	if !ok {
		return ""
	}
	if info.Duration > 0 && info.Duration > float64(resolverVideoMaxDuration(ctx)) {
		log.Printf("resolver bilibili video too long: %.1fs > %ds", info.Duration, resolverVideoMaxDuration(ctx))
		return ""
	}
	video, audio := selectBilibiliFormats(resolverVideoMaxHeight(ctx), info)
	if video.URL == "" {
		return ""
	}
	workDir, err := os.MkdirTemp("", "diana-bili-video-*")
	if err != nil {
		return ""
	}
	videoPath := filepath.Join(workDir, "video.m4s")
	audioPath := filepath.Join(workDir, "audio.m4s")
	outputPath := filepath.Join(workDir, "video.mp4")
	headers := bilibiliDownloadHeaders(ctx, info.HTTPHeaders)
	if !downloadURLToFile(ctx, video.URL, videoPath, mergeHeaders(headers, video.HTTPHeaders), resolverVideoDownloadMaxBytes(ctx)) {
		_ = os.RemoveAll(workDir)
		return ""
	}
	if audio.URL != "" {
		if !downloadURLToFile(ctx, audio.URL, audioPath, mergeHeaders(headers, audio.HTTPHeaders), resolverVideoDownloadMaxBytes(ctx)) {
			_ = os.RemoveAll(workDir)
			return ""
		}
		if !mergeMediaToMP4(ctx, videoPath, audioPath, outputPath) {
			_ = os.RemoveAll(workDir)
			return ""
		}
		_ = os.Remove(videoPath)
		_ = os.Remove(audioPath)
	} else {
		outputPath = videoPath
	}
	if !videoFileAllowed(ctx, outputPath) {
		_ = os.RemoveAll(workDir)
		return ""
	}
	return outputPath
}

func downloadBilibiliVideoFileViaAPI(ctx context.Context, raw string) string {
	view, ok := fetchBilibiliView(ctx, raw)
	if !ok || view.Data.CID == 0 {
		return ""
	}
	cid := view.Data.CID
	duration := view.Data.Duration
	page := bilibiliPageFromURL(raw)
	if page > 0 && page <= len(view.Data.Pages) {
		if view.Data.Pages[page-1].CID != 0 {
			cid = view.Data.Pages[page-1].CID
		}
		if view.Data.Pages[page-1].Duration > 0 {
			duration = view.Data.Pages[page-1].Duration
		}
	}
	if duration > 0 && duration > resolverVideoMaxDuration(ctx) {
		log.Printf("resolver bilibili video too long: %ds > %ds", duration, resolverVideoMaxDuration(ctx))
		return ""
	}
	play, ok := fetchBilibiliPlayURL(ctx, view.Data.BVID, cid)
	if !ok {
		return ""
	}
	workDir, err := os.MkdirTemp("", "diana-bili-video-*")
	if err != nil {
		return ""
	}
	outputPath := filepath.Join(workDir, "video.mp4")
	headers := bilibiliDownloadHeaders(ctx, nil)
	video, audio := selectBilibiliDashMedia(resolverVideoMaxHeight(ctx), play.Data.Dash.Video, play.Data.Dash.Audio)
	if video.Base() != "" {
		videoPath := filepath.Join(workDir, "video.m4s")
		audioPath := filepath.Join(workDir, "audio.m4s")
		if !downloadBilibiliCandidateURLs(ctx, video.URLs(), videoPath, headers, resolverVideoDownloadMaxBytes(ctx)) {
			_ = os.RemoveAll(workDir)
			return ""
		}
		if audio.Base() != "" {
			if !downloadBilibiliCandidateURLs(ctx, audio.URLs(), audioPath, headers, resolverVideoDownloadMaxBytes(ctx)) {
				_ = os.RemoveAll(workDir)
				return ""
			}
			if !mergeMediaToMP4(ctx, videoPath, audioPath, outputPath) {
				_ = os.RemoveAll(workDir)
				return ""
			}
			_ = os.Remove(videoPath)
			_ = os.Remove(audioPath)
		} else {
			outputPath = videoPath
		}
	} else if len(play.Data.DURL) > 0 {
		if !downloadBilibiliCandidateURLs(ctx, append([]string{play.Data.DURL[0].URL}, play.Data.DURL[0].BackupURL...), outputPath, headers, resolverVideoDownloadMaxBytes(ctx)) {
			_ = os.RemoveAll(workDir)
			return ""
		}
	} else {
		_ = os.RemoveAll(workDir)
		return ""
	}
	if !videoFileAllowed(ctx, outputPath) {
		_ = os.RemoveAll(workDir)
		return ""
	}
	return outputPath
}

func fetchBilibiliView(ctx context.Context, raw string) (bilibiliViewResponse, bool) {
	pageURL := resolveBilibiliURL(ctx, raw)
	bvid := bilibiliBVID(pageURL)
	if bvid == "" {
		return bilibiliViewResponse{}, false
	}
	apiURL := bilibiliViewAPIURL(ctx, bvid)
	var resp bilibiliViewResponse
	if !fetchBilibiliJSON(ctx, apiURL, pageURL, &resp) || resp.Code != 0 {
		log.Printf("resolver bilibili view failed: code=%d message=%s", resp.Code, resp.Message)
		return bilibiliViewResponse{}, false
	}
	return resp, true
}

// bilibiliViewAPIURL 优先给 wbi/view 带上 WBI 签名：不签名的请求更容易被风控成 412。
// 取不到密钥时退回不签名的地址，接口目前仍接受。
func bilibiliViewAPIURL(ctx context.Context, bvid string) string {
	const endpoint = "https://api.bilibili.com/x/web-interface/wbi/view?"
	params := url.Values{"bvid": {strings.TrimSpace(bvid)}}
	if signed, ok := signBilibiliWBIParams(ctx, params); ok {
		return endpoint + signed.Encode()
	}
	return endpoint + params.Encode()
}

func fetchBilibiliPlayURL(ctx context.Context, bvid string, cid int64) (bilibiliPlayURLResponse, bool) {
	values := url.Values{}
	values.Set("bvid", bvid)
	values.Set("cid", strconv.FormatInt(cid, 10))
	values.Set("qn", "64")
	values.Set("fnval", "4048")
	values.Set("fourk", "0")
	apiURL := "https://api.bilibili.com/x/player/playurl?" + values.Encode()
	referer := "https://www.bilibili.com/video/" + bvid + "/"
	var resp bilibiliPlayURLResponse
	if !fetchBilibiliJSON(ctx, apiURL, referer, &resp) || resp.Code != 0 {
		log.Printf("resolver bilibili playurl failed: code=%d message=%s", resp.Code, resp.Message)
		return bilibiliPlayURLResponse{}, false
	}
	return resp, true
}

func fetchBilibiliJSON(ctx context.Context, raw string, referer string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false
	}
	for key, value := range bilibiliDownloadHeaders(ctx, nil) {
		req.Header.Set(key, value)
	}
	if strings.TrimSpace(referer) != "" {
		req.Header.Set("Referer", referer)
	}
	client := resolverHTTPClient(ctx, 15*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		recordResolverFailure(ctx, "B站接口", err.Error())
		log.Printf("resolver bilibili api failed for %s: %v", redactURLQuery(raw), err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		recordResolverFailure(ctx, "B站接口", resp.Status)
		log.Printf("resolver bilibili api bad status for %s: %s", redactURLQuery(raw), resp.Status)
		return false
	}
	body, err := netguard.ReadLimited(resp.Body, 4<<20)
	if err != nil {
		log.Printf("resolver bilibili api read failed for %s: %v", redactURLQuery(raw), err)
		return false
	}
	if err := json.Unmarshal(body, out); err != nil {
		log.Printf("resolver bilibili api json parse failed for %s: %v", redactURLQuery(raw), err)
		return false
	}
	return true
}

func resolveBilibiliURL(ctx context.Context, raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if !hostMatchesDomain(parsed.Hostname(), "b23.tv", "bili2233.cn") {
		return raw
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, raw, nil)
	if err != nil {
		return raw
	}
	for key, value := range bilibiliDownloadHeaders(ctx, nil) {
		req.Header.Set(key, value)
	}
	client := resolverHTTPClient(ctx, 10*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return raw
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		return resp.Request.URL.String()
	}
	return raw
}

func bilibiliBVID(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	for _, part := range strings.Split(parsed.Path, "/") {
		if strings.HasPrefix(part, "BV") && len(part) >= 12 {
			return part
		}
	}
	return ""
}

func bilibiliPageFromURL(raw string) int {
	parsed, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	page, _ := strconv.Atoi(parsed.Query().Get("p"))
	return page
}

func selectBilibiliDashMedia(maxHeight int, videos []bilibiliDashMedia, audios []bilibiliDashMedia) (bilibiliDashMedia, bilibiliDashMedia) {
	var video bilibiliDashMedia
	for _, candidate := range videos {
		if candidate.Base() == "" || (maxHeight > 0 && candidate.Height > maxHeight) {
			continue
		}
		if video.Base() == "" || preferBilibiliDashVideo(candidate, video) {
			video = candidate
		}
	}
	var audio bilibiliDashMedia
	for _, candidate := range audios {
		if candidate.Base() == "" {
			continue
		}
		if audio.Base() == "" || candidate.Bandwidth > audio.Bandwidth {
			audio = candidate
		}
	}
	return video, audio
}

func preferBilibiliDashVideo(candidate bilibiliDashMedia, current bilibiliDashMedia) bool {
	if candidate.Height != current.Height {
		return candidate.Height > current.Height
	}
	if strings.Contains(candidate.Codecs, "avc") != strings.Contains(current.Codecs, "avc") {
		return strings.Contains(candidate.Codecs, "avc")
	}
	return candidate.Bandwidth > current.Bandwidth
}

func (m bilibiliDashMedia) Base() string {
	return firstNonEmpty(m.BaseURL, m.BaseURL2)
}

func (m bilibiliDashMedia) URLs() []string {
	urls := []string{m.Base()}
	urls = append(urls, m.BackupURL...)
	urls = append(urls, m.BackupURL2...)
	out := urls[:0]
	seen := map[string]bool{}
	for _, raw := range urls {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		out = append(out, raw)
	}
	return out
}

func downloadBilibiliCandidateURLs(ctx context.Context, urls []string, path string, headers map[string]string, maxBytes int64) bool {
	for _, raw := range urls {
		if downloadURLToFile(ctx, raw, path, headers, maxBytes) {
			return true
		}
		_ = os.Remove(path)
	}
	return false
}

func ytdlpDumpInfo(ctx context.Context, raw string) (ytdlpInfo, bool) {
	ytDLPPath, err := lookResolverCommand("yt-dlp")
	if err != nil {
		recordResolverFailure(ctx, "yt-dlp", err.Error())
		return ytdlpInfo{}, false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := []string{"--simulate", "--dump-json", "--no-warnings"}
	args, cleanup := prepareYTDLPResolverArgs(ctx, args, raw)
	defer cleanup()
	args = append(args, raw)
	cmd := procgroup.CommandContext(cmdCtx, ytDLPPath, args...)
	cmd.Env = resolverCommandEnv()
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			recordResolverFailure(ctx, "yt-dlp 元数据", fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(exitErr.Stderr))))
			log.Printf("resolver yt-dlp dump failed for %s: %v: %s", raw, err, strings.TrimSpace(string(exitErr.Stderr)))
		} else {
			recordResolverFailure(ctx, "yt-dlp 元数据", err.Error())
			log.Printf("resolver yt-dlp dump failed for %s: %v", raw, err)
		}
		return ytdlpInfo{}, false
	}
	var info ytdlpInfo
	if err := json.Unmarshal(output, &info); err != nil {
		recordResolverFailure(ctx, "yt-dlp JSON 解码", err.Error())
		log.Printf("resolver yt-dlp dump json parse failed for %s: %v", raw, err)
		return ytdlpInfo{}, false
	}
	return info, true
}

func selectBilibiliFormats(maxHeight int, info ytdlpInfo) (ytdlpFormat, ytdlpFormat) {
	var video ytdlpFormat
	var audio ytdlpFormat
	for _, format := range info.Formats {
		if format.URL == "" {
			continue
		}
		if format.VCodec != "" && format.VCodec != "none" && (format.ACodec == "" || format.ACodec == "none") {
			if format.Height <= 0 || (maxHeight > 0 && format.Height > maxHeight) {
				continue
			}
			if video.URL == "" || preferVideoFormat(format, video) {
				video = format
			}
			continue
		}
		if format.ACodec != "" && format.ACodec != "none" && (format.VCodec == "" || format.VCodec == "none") {
			if audio.URL == "" || formatSize(format) > formatSize(audio) {
				audio = format
			}
		}
	}
	if video.URL == "" {
		for _, format := range info.RequestedFormats {
			if format.VCodec != "" && format.VCodec != "none" {
				video = format
				break
			}
		}
	}
	if audio.URL == "" {
		for _, format := range info.RequestedFormats {
			if format.ACodec != "" && format.ACodec != "none" && (format.VCodec == "" || format.VCodec == "none") {
				audio = format
				break
			}
		}
	}
	return video, audio
}

func preferVideoFormat(candidate ytdlpFormat, current ytdlpFormat) bool {
	if candidate.Height != current.Height {
		return candidate.Height > current.Height
	}
	if strings.HasPrefix(candidate.VCodec, "avc") != strings.HasPrefix(current.VCodec, "avc") {
		return strings.HasPrefix(candidate.VCodec, "avc")
	}
	return formatSize(candidate) > formatSize(current)
}

func formatSize(format ytdlpFormat) int64 {
	if format.Filesize > 0 {
		return format.Filesize
	}
	return format.ApproxSize
}

func bilibiliDownloadHeaders(ctx context.Context, base map[string]string) map[string]string {
	headers := map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/148.0.0.0 Safari/537.36",
		"Referer":    "https://www.bilibili.com",
	}
	if sessdata := bilibiliSessdata(ctx); sessdata != "" {
		headers["Cookie"] = "SESSDATA=" + sessdata
	}
	for key, value := range base {
		if strings.TrimSpace(value) != "" {
			headers[key] = value
		}
	}
	return headers
}

func bilibiliSessdata(ctx context.Context) string {
	if value := credentialFromContext(ctx, func(c resolverCredentials) string { return c.BiliSessdata }); value != "" || hasResolverCredentials(ctx) {
		return value
	}
	return cookieFieldValue(firstNonEmpty(os.Getenv("DIANA_BILI_SESSDATA"), os.Getenv("BILI_SESSDATA")), "SESSDATA")
}

func platformCookieHeader(ctx context.Context, raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch {
	case hostMatchesDomain(host, "douyin.com"):
		return resolverDouyinCookie(ctx)
	case hostMatchesDomain(host, xiaohongshuHosts...):
		return resolverXHSCookie(ctx)
	default:
		return ""
	}
}

func resolverCommonHeaders() map[string]string {
	return map[string]string{
		"User-Agent": resolverUserAgent(),
	}
}

func fetchFinalURL(ctx context.Context, raw string, headers map[string]string) string {
	finalURL, _, _ := fetchFinalURLDetails(ctx, raw, headers)
	return finalURL
}

func fetchFinalURLDetails(ctx context.Context, raw string, headers map[string]string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", 0, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := resolverHTTPClient(ctx, 12*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		return resp.Request.URL.String(), resp.StatusCode, nil
	}
	return "", resp.StatusCode, nil
}

func fetchResolverJSON(ctx context.Context, raw string, headers map[string]string, target any) bool {
	body, ok := fetchResolverBody(ctx, raw, headers)
	if !ok {
		return false
	}
	if err := json.Unmarshal([]byte(body), target); err != nil {
		log.Printf("resolver json parse failed for %s: %v", redactURLQuery(raw), err)
		return false
	}
	return true
}

func fetchResolverBody(ctx context.Context, raw string, headers map[string]string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", false
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := resolverHTTPClient(ctx, defaultPlatformTimeout)
	resp, err := client.Do(req)
	if err != nil {
		recordResolverFailure(ctx, "元数据请求", err.Error())
		log.Printf("resolver request failed for %s: %v", redactURLQuery(raw), err)
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		recordResolverFailure(ctx, "元数据请求", resp.Status)
		log.Printf("resolver request bad status for %s: %s", redactURLQuery(raw), resp.Status)
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil || len(data) == 0 {
		if err != nil {
			recordResolverFailure(ctx, "元数据读取", err.Error())
		} else {
			recordResolverFailure(ctx, "元数据读取", "响应正文为空")
		}
		return "", false
	}
	return string(data), true
}

func downloadGenericVideoFile(ctx context.Context, raw string, headers map[string]string) string {
	workDir, err := os.MkdirTemp("", "diana-resolver-video-*")
	if err != nil {
		return ""
	}
	outputPath := filepath.Join(workDir, "video.mp4")
	if !downloadURLToFile(ctx, raw, outputPath, headers, resolverVideoDownloadMaxBytes(ctx)) || !videoFileAllowed(ctx, outputPath) {
		_ = os.RemoveAll(workDir)
		return ""
	}
	return outputPath
}

func xiaohongshuRequestParts(raw string) (id string, xsecSource string, xsecToken string) {
	raw = html.UnescapeString(strings.TrimSpace(raw))
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", "", ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "explore" || (parts[i] == "discovery" && parts[i+1] == "item" && i+2 < len(parts)) {
			if parts[i] == "discovery" {
				id = parts[i+2]
			} else {
				id = parts[i+1]
			}
			break
		}
	}
	query := parsed.Query()
	if id == "" {
		id = firstNonEmpty(query.Get("noteId"), query.Get("note_id"))
	}
	xsecSource = firstNonEmpty(query.Get("xsec_source"), "pc_feed")
	xsecToken = query.Get("xsec_token")
	return id, xsecSource, xsecToken
}

// xiaohongshuPageURL restores the note URL hidden behind the login redirect
// returned to non-browser clients. Share links currently redirect to an http://
// note URL; browsers upgrade it through HSTS and attach the site cookies, while
// net/http follows the downgrade and can end at /login?redirectPath=....
// xiaohongshuLoginBounce 判断这个地址是不是小红书的登录页。没登录时分享链接会被甩到
// /login，真正的笔记地址（带 xsec_token）塞在 redirectPath 查询参数里。
func xiaohongshuLoginBounce(raw string) bool {
	parsed, err := url.Parse(html.UnescapeString(strings.TrimSpace(raw)))
	if err != nil || !hostMatchesDomain(strings.ToLower(parsed.Hostname()), "xiaohongshu.com") {
		return false
	}
	return strings.TrimSuffix(parsed.Path, "/") == "/login"
}

// xiaohongshuCookieLoggedIn 判断这份 Cookie 有没有登录态。小红书的登录会话是
// web_session；只有 a1、webId 这些匿名标识时，笔记详情一律读不出来。
func xiaohongshuCookieLoggedIn(cookie string) bool {
	for _, part := range strings.Split(cookie, ";") {
		name, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(name), "web_session") {
			return strings.TrimSpace(value) != ""
		}
	}
	return false
}

func xiaohongshuPageURL(raw string) string {
	parsed, err := url.Parse(html.UnescapeString(strings.TrimSpace(raw)))
	if err != nil || !hostMatchesDomain(strings.ToLower(parsed.Hostname()), "xiaohongshu.com") {
		return raw
	}
	if parsed.Path == "/login" {
		redirectPath := strings.TrimSpace(parsed.Query().Get("redirectPath"))
		redirectURL, redirectErr := url.Parse(redirectPath)
		if redirectErr == nil && hostMatchesDomain(strings.ToLower(redirectURL.Hostname()), "xiaohongshu.com") {
			parsed = redirectURL
		}
	}
	if parsed.Scheme == "http" {
		parsed.Scheme = "https"
	}
	return parsed.String()
}

// 小红书分享短链有 .com 和 .cn 两套域名，App 新版分享用的是 xhslink.cn，
// 漏掉任何一个都会让整条链接识别不出平台、被链接解析静默丢弃。
var (
	xiaohongshuShortLinkHosts = []string{"xhslink.com", "xhslink.cn"}
	xiaohongshuHosts          = append([]string{"xiaohongshu.com"}, xiaohongshuShortLinkHosts...)
)

func fetchXiaohongshuNote(ctx context.Context, raw string) (map[string]any, string) {
	raw = html.UnescapeString(strings.TrimSpace(raw))
	cookie := resolverXHSCookie(ctx)
	if cookie == "" {
		return nil, "missing_cookie"
	}
	headers := xiaohongshuPageHeaders(cookie)
	pageURL := raw
	// 没登录时小红书把分享短链甩到登录页，笔记地址塞在 redirectPath 里。
	// xiaohongshuPageURL 会把它解出来，但「被甩过」这件事得记住：解出来的地址照样
	// 拿不到笔记，那不是笔记的问题，是这份 Cookie 没登录。
	bouncedToLogin := xiaohongshuLoginBounce(raw)
	if urlMatchesDomain(raw, xiaohongshuShortLinkHosts...) {
		finalURL, statusCode, err := fetchFinalURLDetails(ctx, raw, headers)
		if err != nil {
			return nil, "request_failed"
		}
		if statusCode == http.StatusNotFound || statusCode == http.StatusGone {
			return nil, "expired_link"
		}
		if statusCode < 200 || statusCode >= 400 {
			return nil, "request_failed"
		}
		if finalURL != "" {
			bouncedToLogin = bouncedToLogin || xiaohongshuLoginBounce(finalURL)
			pageURL = xiaohongshuPageURL(finalURL)
		}
	}
	xhsID, xsecSource, xsecToken := xiaohongshuRequestParts(pageURL)
	if xhsID == "" {
		return nil, xiaohongshuUnresolvedStatus(raw, pageURL)
	}
	reqURL := fmt.Sprintf(xiaohongshuExploreURL, xhsID, url.QueryEscape(firstNonEmpty(xsecSource, "pc_feed")), url.QueryEscape(xsecToken))
	body, ok := fetchResolverBody(ctx, reqURL, headers)
	if !ok {
		return nil, "request_failed"
	}
	state, ok := parseXiaohongshuState(body)
	if !ok {
		return nil, "page_unavailable"
	}
	note := xiaohongshuNoteData(state, xhsID)
	if len(note) == 0 {
		// 被甩到过登录页，或者这份 Cookie 本来就没有登录态：那么「读不到笔记」说明
		// 不了笔记有没有问题，只说明我们没有登录。报错要指到能动手的地方。
		if bouncedToLogin || !xiaohongshuCookieLoggedIn(cookie) {
			return nil, "login_required"
		}
		return nil, "note_unavailable"
	}
	note["noteId"] = xhsID
	return note, ""
}

// parseXiaohongshuState 取出页面里的 window.__INITIAL_STATE__。它是 JS 对象字面量，
// 不是 JSON：除了 undefined，10-30 前后还多了 "AiNoteDetailStore":{"noteDetailMap":new Map([])}，
// 原样 Unmarshal 会整页失败，每条笔记都报 page_unavailable。
func parseXiaohongshuState(body string) (map[string]any, bool) {
	match := xiaohongshuStateRegex.FindStringSubmatch(body)
	if len(match) < 2 {
		return nil, false
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(xiaohongshuStateJSON(match[1])), &state); err != nil {
		return nil, false
	}
	return state, true
}

// xiaohongshuStateJSON 把状态字面量里 JSON 不认的写法换掉：undefined 换成 null，
// new Map(...) / new Set(...) 只留里面的数组。只改字符串外的部分，笔记正文里
// 写着 undefined 或 new Map( 的原样保留。
func xiaohongshuStateJSON(literal string) string {
	var out strings.Builder
	out.Grow(len(literal))
	inString, escaped := false, false
	for i := 0; i < len(literal); i++ {
		c := literal[i]
		if inString {
			out.WriteByte(c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		rest := literal[i:]
		switch {
		case c == '"':
			inString = true
			out.WriteByte(c)
		case strings.HasPrefix(rest, "new Map(") || strings.HasPrefix(rest, "new Set("):
			i += len("new Map(") - 1
			if i+1 < len(literal) && literal[i+1] == ')' {
				out.WriteString("[]")
			}
		case c == ')':
			// JSON 里没有括号，字符串外的 ) 只会是 new Map( 的收尾。
		case strings.HasPrefix(rest, "undefined") && (i == 0 || !isJSIdentByte(literal[i-1])) &&
			(len(rest) == len("undefined") || !isJSIdentByte(rest[len("undefined")])):
			out.WriteString("null")
			i += len("undefined") - 1
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func isJSIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// xiaohongshuUnresolvedStatus 解释一条没解析出笔记 ID 的小红书地址。
// 短链跳转成功后只看最终地址；只有跳转没走成（仍停在短链域名）才回落到
// 短链路径的启发式，避免把普通 /m/ 分享短链一律误报成直播链接。
func xiaohongshuUnresolvedStatus(raw, pageURL string) string {
	if isXiaohongshuLiveURL(pageURL) {
		return "live_link"
	}
	if urlMatchesDomain(pageURL, xiaohongshuShortLinkHosts...) && isXiaohongshuLiveURL(raw) {
		return "live_link"
	}
	return "unsupported_link: " + redactURLQuery(pageURL)
}

func isXiaohongshuLiveURL(raw string) bool {
	parsed, err := url.Parse(html.UnescapeString(strings.TrimSpace(raw)))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	path := strings.ToLower(parsed.Path)
	return (hostMatchesDomain(host, xiaohongshuShortLinkHosts...) && strings.HasPrefix(path, "/m/")) ||
		(hostMatchesDomain(host, "xiaohongshu.com") && (strings.Contains(path, "/live/") || strings.Contains(path, "/livestream/")))
}

func xiaohongshuPageHeaders(cookie string) map[string]string {
	headers := resolverCommonHeaders()
	headers["Accept"] = "text/html,application/xhtml+xml,application/xml;q=0.9,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.9"
	headers["Cookie"] = cookie
	return headers
}

func xiaohongshuVideoDownloadHeaders() map[string]string {
	headers := resolverCommonHeaders()
	headers["Referer"] = "https://www.xiaohongshu.com/"
	headers["Origin"] = "https://www.xiaohongshu.com"
	return headers
}

func xiaohongshuNoteData(state map[string]any, xhsID string) map[string]any {
	noteRoot, _ := state["note"].(map[string]any)
	detailMap, _ := noteRoot["noteDetailMap"].(map[string]any)
	detail, _ := detailMap[xhsID].(map[string]any)
	note, _ := detail["note"].(map[string]any)
	return note
}

func xiaohongshuVideoCandidateURLs(note map[string]any) []string {
	video, _ := note["video"].(map[string]any)
	media, _ := video["media"].(map[string]any)
	stream, _ := media["stream"].(map[string]any)
	// 10-30 前后 h264 流改挂在 EF4 下（ffprobe 实测仍是 h264+aac 的 mp4）。
	// EF5–EF7 的编码没核实过，不拿来发。
	var h264 []any
	for _, key := range []string{"h264", "EF4"} {
		items, _ := stream[key].([]any)
		h264 = append(h264, items...)
	}
	out := make([]string, 0, len(h264)*2)
	seen := map[string]bool{}
	for _, item := range h264 {
		streamItem, _ := item.(map[string]any)
		candidates := []string{anyString(streamItem["masterUrl"])}
		if backups, _ := streamItem["backupUrls"].([]any); len(backups) > 0 {
			for _, backup := range backups {
				candidates = append(candidates, anyString(backup))
			}
		}
		for _, candidate := range candidates {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" || seen[candidate] {
				continue
			}
			seen[candidate] = true
			out = append(out, candidate)
		}
	}
	return out
}

func anyString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	default:
		return ""
	}
}

func mergeHeaders(base map[string]string, extra map[string]string) map[string]string {
	headers := map[string]string{}
	for key, value := range base {
		headers[key] = value
	}
	for key, value := range extra {
		if strings.TrimSpace(value) != "" {
			headers[key] = value
		}
	}
	return headers
}

func downloadURLToFile(ctx context.Context, raw string, path string, headers map[string]string, maxBytes int64) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	// 大文件按带宽要下好几分钟，不能套元数据请求的 60 秒；由解析总预算统一截止。
	client := resolverHTTPClient(ctx, resolverSocialBudget)
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("resolver media download failed for %s: %v", redactURLQuery(raw), err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("resolver media download bad status for %s: %s", redactURLQuery(raw), resp.Status)
		return false
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		log.Printf("resolver media too large for %s: %d > %d", redactURLQuery(raw), resp.ContentLength, maxBytes)
		return false
	}
	file, err := os.Create(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var written int64
	if maxBytes > 0 {
		written, err = io.Copy(file, io.LimitReader(resp.Body, maxBytes+1))
	} else {
		written, err = io.Copy(file, resp.Body)
	}
	if err != nil || written == 0 || (maxBytes > 0 && written > maxBytes) {
		log.Printf("resolver media write failed for %s: written=%d err=%v", redactURLQuery(raw), written, err)
		return false
	}
	return true
}

func mergeMediaToMP4(ctx context.Context, videoPath string, audioPath string, outputPath string) bool {
	ffmpegPath, err := lookResolverCommand("ffmpeg")
	if err != nil {
		return false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := procgroup.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-loglevel", "error", "-y", "-i", videoPath, "-i", audioPath, "-c", "copy", outputPath)
	cmd.Env = resolverCommandEnv()
	if output, err := cmd.CombinedOutput(); err != nil {
		log.Printf("resolver ffmpeg merge failed: %v: %s", err, strings.TrimSpace(string(output)))
		return false
	}
	return true
}

func videoFileAllowed(ctx context.Context, path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		recordResolverFailure(ctx, "媒体文件校验", err.Error())
		return false
	}
	if info.IsDir() || info.Size() == 0 {
		recordResolverFailure(ctx, "媒体文件校验", "下载结果不是非空文件")
		return false
	}
	if info.Size() > resolverVideoMaxBytes(ctx) {
		recordResolverFailure(ctx, "媒体文件校验", fmt.Sprintf("文件大小 %d 字节超过限制 %d 字节", info.Size(), resolverVideoMaxBytes(ctx)))
		return false
	}
	return true
}

func resolverVideoMaxBytes(ctx context.Context) int64 {
	return int64(resolverVideoMaxMB(ctx)) * 1024 * 1024
}

func resolverVideoMaxMB(ctx context.Context) int {
	if limits, ok := ctx.Value(resolverMediaLimitsKey{}).(resolverMediaLimits); ok && limits.MaxMB > 0 {
		return limits.MaxMB
	}
	return envInt("DIANA_RESOLVER_VIDEO_MAX_MB", defaultVideoMaxMB)
}

type resolverVideoUpload struct {
	Path   string
	Name   string
	SizeMB float64
}

func resolverVideoUploadFromPath(path string) (resolverVideoUpload, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return resolverVideoUpload{}, false
	}
	return resolverVideoUploadFromInfo(path, info), true
}

func resolverVideoUploadFromInfo(path string, info os.FileInfo) resolverVideoUpload {
	return resolverVideoUpload{
		Path:   path,
		Name:   filepath.Base(path),
		SizeMB: float64(info.Size()) / 1024 / 1024,
	}
}

func localMediaPath(value string) string {
	value = strings.TrimSpace(strings.TrimPrefix(value, "file://"))
	if value == "" || !filepath.IsAbs(value) {
		return ""
	}
	return value
}

func resolverVideoDownloadMaxBytes(ctx context.Context) int64 {
	maxMB := resolverVideoDownloadMaxMB(ctx)
	if maxMB <= 0 {
		return 0
	}
	return int64(maxMB) * 1024 * 1024
}

func resolverVideoDownloadMaxMB(ctx context.Context) int {
	// Never allow an unlimited stream: the configured final-file limit is also
	// enforced while downloading so a hostile server cannot fill the disk.
	return resolverVideoMaxMB(ctx)
}

func resolverVideoMaxDuration(ctx context.Context) int {
	if limits, ok := ctx.Value(resolverMediaLimitsKey{}).(resolverMediaLimits); ok && limits.MaxDurationSeconds > 0 {
		return limits.MaxDurationSeconds
	}
	return envInt("DIANA_RESOLVER_VIDEO_MAX_DURATION", defaultVideoMaxDuration)
}

type resolverMediaLimits struct {
	MaxMB              int
	MaxDurationSeconds int
	// MaxHeight 为清晰度上限，0 表示不限。
	MaxHeight int
}

type resolverMediaLimitsKey struct{}

func withResolverMediaLimits(ctx context.Context, maxMB, maxDurationSeconds, maxHeight int) context.Context {
	return context.WithValue(ctx, resolverMediaLimitsKey{}, resolverMediaLimits{
		MaxMB:              maxMB,
		MaxDurationSeconds: maxDurationSeconds,
		MaxHeight:          maxHeight,
	})
}

// resolverVideoMaxHeight 返回清晰度上限，0 表示不限。
func resolverVideoMaxHeight(ctx context.Context) int {
	if limits, ok := ctx.Value(resolverMediaLimitsKey{}).(resolverMediaLimits); ok && limits.MaxHeight >= 0 {
		return limits.MaxHeight
	}
	return defaultVideoMaxHeight
}

// ytDLPFormatSelector 按清晰度上限拼 yt-dlp 的 -f 表达式，0 表示不限。
func ytDLPFormatSelector(maxHeight int) string {
	if maxHeight <= 0 {
		return "bv*+ba/b/best"
	}
	return fmt.Sprintf("bv*[height<=%d]+ba/b[height<=%d]/best[height<=%d]/best", maxHeight, maxHeight, maxHeight)
}

type resolverCredentialsKey struct{}

func hasResolverCredentials(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	_, ok := ctx.Value(resolverCredentialsKey{}).(resolverCredentials)
	return ok
}

func withResolverCredentials(ctx context.Context, creds resolverCredentials) context.Context {
	return context.WithValue(ctx, resolverCredentialsKey{}, creds)
}

// credentialFromContext returns this robot's value, including an explicit empty value.
func credentialFromContext(ctx context.Context, pick func(resolverCredentials) string) string {
	if ctx == nil {
		return ""
	}
	creds, ok := ctx.Value(resolverCredentialsKey{}).(resolverCredentials)
	if !ok {
		return ""
	}
	return strings.TrimSpace(pick(creds))
}

func envInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func isBilibiliURL(raw string) bool {
	return urlMatchesDomain(raw, "bilibili.com", "b23.tv", "bili2233.cn")
}

func isDouyinURL(raw string) bool {
	return urlMatchesDomain(raw, "douyin.com")
}

func isXiaohongshuURL(raw string) bool {
	return urlMatchesDomain(raw, xiaohongshuHosts...)
}

func isTwitterURL(raw string) bool {
	return urlMatchesDomain(raw, "x.com", "twitter.com")
}

func redactURLQuery(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	parsed.RawQuery = ""
	return parsed.String()
}

func cleanupLocalMediaFilesLater(paths []string, delay time.Duration) <-chan struct{} {
	done := make(chan struct{})
	var local []string
	for _, path := range paths {
		path = strings.TrimSpace(strings.TrimPrefix(path, "file://"))
		if path != "" && filepath.IsAbs(path) {
			local = append(local, path)
		}
	}
	if len(local) == 0 {
		close(done)
		return done
	}
	go func() {
		defer recoverGoroutinePanic("resolver_media.go:1301")
		defer close(done)
		time.Sleep(delay)
		for _, path := range local {
			cleanupLocalMediaFile(path)
		}
	}()
	return done
}

func cleanupLocalMediaFile(path string) {
	path = filepath.Clean(strings.TrimSpace(strings.TrimPrefix(path, "file://")))
	if path == "." || !filepath.IsAbs(path) {
		return
	}
	mediaFileHolds.Lock()
	defer mediaFileHolds.Unlock()
	if hold := mediaFileHolds.files[path]; hold != nil {
		hold.cleanup = true
		return
	}
	removeLocalMediaFile(path)
}

func removeLocalMediaFile(path string) {
	_ = os.Remove(path)

	parent := filepath.Dir(path)
	if dianaOwnedMediaTempDir(parent) {
		_ = os.Remove(parent)
	}
}

func dianaOwnedMediaTempDir(dir string) bool {
	dir, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return false
	}
	tempRoot, err := filepath.Abs(filepath.Clean(os.TempDir()))
	if err != nil || filepath.Dir(dir) != tempRoot {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	name := filepath.Base(dir)
	for _, prefix := range []string{
		"diana-agent-image-",
		"diana-bili-video-",
		renderMediaTempPrefix,
		"diana-resolver-image-",
		"diana-resolver-video-",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
