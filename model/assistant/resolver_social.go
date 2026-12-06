// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/applog"
)

// 每次解析独立收集实际失败信息，供回退耗尽后的用户提示使用。
// 不改变旧下载器签名，也不让并发解析互相覆盖错误。
type resolverFailuresKey struct{}
type resolverFailures struct {
	mu      sync.Mutex
	details []string
}

func withResolverFailures(ctx context.Context) context.Context {
	if _, ok := ctx.Value(resolverFailuresKey{}).(*resolverFailures); ok {
		return ctx
	}
	return context.WithValue(ctx, resolverFailuresKey{}, &resolverFailures{})
}

func recordResolverFailure(ctx context.Context, stage, detail string) {
	failures, ok := ctx.Value(resolverFailuresKey{}).(*resolverFailures)
	if !ok || strings.TrimSpace(detail) == "" {
		return
	}
	detail = stage + "：" + truncateRunes(sanitizePublicErrorDetail(detail), 400)
	failures.mu.Lock()
	defer failures.mu.Unlock()
	for _, previous := range failures.details {
		if previous == detail {
			return
		}
	}
	if len(failures.details) < 3 {
		failures.details = append(failures.details, detail)
	} else {
		failures.details[2] = detail
	}
}

func resolverFailureDetail(ctx context.Context) string {
	failures, ok := ctx.Value(resolverFailuresKey{}).(*resolverFailures)
	if !ok {
		return ""
	}
	failures.mu.Lock()
	defer failures.mu.Unlock()
	return strings.Join(failures.details, "；")
}

type resolverSocialResult struct {
	Handled         bool
	Failed          bool
	Suppressed      bool
	Context         string
	ImageURLs       []string
	VideoURLs       []string
	ForwardMessages []OutgoingMessage
	ResourceKeys    []string
	// Files 是解析卡片之后单独发出的文件（如知乎全文的 .md）。
	Files []resolverFile
}

// resolverFile 是一份要作为文件附件发出的解析结果。
type resolverFile struct {
	Name string
	Data []byte
}

// resolverSocialForwardMessages restores the merged-forward contract for the
// current media resolver. Older platform adapters built these nodes themselves;
// newer adapters return normalized context and media, so complete the same
// structure before the response reaches the runtime sender.
func resolverSocialForwardMessages(result resolverSocialResult) []OutgoingMessage {
	if len(result.ForwardMessages) > 0 {
		return append([]OutgoingMessage(nil), result.ForwardMessages...)
	}
	text := strings.TrimSpace(result.Context)
	images := dedupeMediaURLs(result.ImageURLs)
	videos := dedupeMediaURLs(result.VideoURLs)
	nodes := make([]OutgoingMessage, 0, 1+len(images)+len(videos))
	if len(videos) > 0 {
		if text != "" || len(images) > 0 {
			nodes = append(nodes, OutgoingMessage{Text: text, ImageURLs: images, ImagesFirst: true})
		}
	} else {
		if text != "" {
			nodes = append(nodes, OutgoingMessage{Text: text})
		}
		for _, imageURL := range images {
			nodes = append(nodes, OutgoingMessage{ImageURLs: []string{imageURL}})
		}
	}
	for _, videoURL := range videos {
		nodes = append(nodes, OutgoingMessage{VideoURLs: []string{videoURL}})
	}
	return nodes
}

func resolverNickname() string {
	return firstNonEmpty(
		strings.TrimSpace(os.Getenv("DIANA_RESOLVER_NICKNAME")),
		strings.TrimSpace(os.Getenv("R_GLOBAL_NICKNAME")),
	)
}

func (p *ResolverPlugin) resolveSocialMedia(ctx context.Context, req PluginRequest, raw string, maxImages int, cacheTTL time.Duration) resolverSocialResult {
	credentials := resolverCredentials{
		BiliSessdata: bilibiliSessdata(ctx), DouyinCookie: resolverDouyinCookie(ctx),
		XHSCookie: resolverXHSCookie(ctx), YTDLPCookies: resolverYTDLPCookies(ctx),
		ZhihuCookie:    resolverZhihuCookie(ctx),
		ProxyURL:       resolverProxyURL(ctx),
		CookiesBrowser: credentialFromContext(ctx, func(c resolverCredentials) string { return c.CookiesBrowser }),
	}
	if !hasResolverCredentials(ctx) {
		credentials.CookiesBrowser = os.Getenv("DIANA_YTDLP_COOKIES_FROM_BROWSER")
		credentials.YTDLPCookies = firstNonEmpty(credentials.YTDLPCookies, defaultYTDLPCookiesPath())
	}
	cookieFingerprint, stableCookies := resolverCookieFileFingerprint(credentials.YTDLPCookies)
	key := sharedResultKey([]any{"social-v1", resolverURLDedupeKey(raw), req.Settings, credentials, cookieFingerprint, maxImages, resolverVideoMaxHeight(ctx), resolverVideoDownloadMaxMB(ctx), resolverNickname()})
	if !stableCookies || credentials.CookiesBrowser != "" {
		key = ""
	}
	if p.client != nil && p.client.Jar != nil {
		key = ""
	}
	valid := func(value resolverSocialResult) bool {
		current, stable := resolverCookieFileFingerprint(credentials.YTDLPCookies)
		return validSharedSocialResult(value) && stable && current == cookieFingerprint
	}
	result, err := p.sharedSocial.load(ctx, key, cacheTTL, resolverSocialBudget, valid, func(loadCtx context.Context) (resolverSocialResult, error) {
		// 下载拖到预算截止，loadCtx 一过期整条结果都会被丢掉，标题、作者这些早已
		// 拿到的元数据跟着没了，只能落到通用网页抓取。给下载提前几秒截止，让它以
		// 「媒体下载失败」收尾，原生解析结果照常交回。
		fetchCtx := loadCtx
		if deadline, ok := loadCtx.Deadline(); ok {
			var cancel context.CancelFunc
			fetchCtx, cancel = context.WithDeadline(loadCtx, deadline.Add(-resolverSocialResultReserve))
			defer cancel()
		}
		value := p.resolveSocialMediaFresh(fetchCtx, req, raw, maxImages)
		return value, loadCtx.Err()
	})
	if err != nil {
		return resolverSocialResult{}
	}
	return result
}

// resolverSocialBudget 是单条链接原生解析（含下载）的总预算；
// resolverSocialResultReserve 是其中留给收尾的时间，下载在这之前截止。
var (
	resolverSocialBudget        = 5 * time.Minute
	resolverSocialResultReserve = 5 * time.Second
)

func resolverCookieFileFingerprint(path string) (string, bool) {
	if path == "" {
		return "", true
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > sharedCacheMaxEntryBytes {
		return "", false
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, sharedCacheMaxEntryBytes+1))
	if err != nil || len(data) > sharedCacheMaxEntryBytes {
		return "", false
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), true
}

func validSharedSocialResult(result resolverSocialResult) bool {
	if !result.Handled || result.Failed || result.Suppressed || len(result.ResourceKeys) == 0 || strings.TrimSpace(result.Context) == "" {
		return false
	}
	for _, path := range result.VideoURLs {
		if path != "" && !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
			if _, err := os.Stat(path); err != nil {
				return false
			}
		}
	}
	return true
}

func (p *ResolverPlugin) resolveSocialMediaFresh(ctx context.Context, req PluginRequest, raw string, maxImages int) resolverSocialResult {
	ctx = withResolverFailures(ctx)
	parsed, err := url.Parse(raw)
	if err != nil {
		return resolverSocialResult{}
	}
	platform, label := platformKeyAndLabel(parsed.Hostname())
	if !platformParsesNatively(platform) {
		// 只能抓标题的平台走通用元数据路径，不进媒体分发。
		return resolverSocialResult{}
	}
	var result resolverSocialResult
	switch platform {
	case "bilibili":
		result = p.resolveBilibiliMedia(ctx, req, raw)
	case "douyin":
		result = p.resolveDouyinMedia(ctx, req, raw, maxImages)
	case "xiaohongshu":
		result = p.resolveXiaohongshuMedia(ctx, req, raw, maxImages)
	case "x":
		result = p.resolveTwitterMedia(ctx, req, raw)
	case "github":
		result = p.resolveGitHubMedia(ctx, req, raw)
	case "zhihu":
		result = p.resolveZhihuText(ctx, req, raw, maxImages)
	case "weibo":
		result = p.resolveWeiboMedia(ctx, req, raw, maxImages)
	case "heybox":
		result = p.resolveHeyboxMedia(ctx, req, raw, maxImages)
	case "youtube":
		result = p.resolveYTDLPMedia(ctx, req, raw, label)
	default:
		return resolverSocialResult{}
	}
	if !result.Failed && len(result.ResourceKeys) == 0 {
		if key := resolverResourceKeyFromURL(platform, raw); key != "" {
			result.ResourceKeys = []string{key}
		}
	}
	return result
}

func resolverPlatformResourcePrefix(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "youtube", "youtube.com":
		return "youtube"
	case "x", "x / twitter", "twitter":
		return "x"
	default:
		return strings.ToLower(strings.TrimSpace(platform))
	}
}

func resolverResourceKeyFromURL(platform, raw string) string {
	switch platform {
	case "bilibili":
		if id := bilibiliBVID(raw); id != "" {
			return "bilibili:" + strings.ToUpper(id)
		}
	case "douyin":
		if match := douyinIDPattern.FindStringSubmatch(raw); len(match) > 1 {
			return "douyin:" + match[1]
		}
	case "xiaohongshu":
		if id, _, _ := xiaohongshuRequestParts(raw); id != "" {
			return "xiaohongshu:" + id
		}
	case "x":
		if id := twitterStatusID(raw); id != "" {
			return "x:" + id
		}
		if id := twitterArticleID(raw); id != "" {
			return "x:article:" + id
		}
		if handle := twitterProfileHandle(raw); handle != "" {
			return "x:profile:" + strings.ToLower(handle)
		}
	case "youtube":
		if id := youtubeVideoID(raw); id != "" {
			return "youtube:" + id
		}
	case "weibo":
		if id := weiboStatusID(raw); id != "" {
			return "weibo:" + id
		}
	case "heybox":
		if id := heyboxLinkID(raw); id != "" {
			return "heybox:" + id
		}
	case "github":
		if target, ok := parseGitHubURL(raw); ok {
			return target.resourceKey()
		}
	case "zhihu":
		if target, ok := parseZhihuURL(raw); ok {
			return target.resourceKey()
		}
	}
	return ""
}

func youtubeVideoID(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
	if host == "youtu.be" {
		return strings.Trim(strings.TrimSpace(parsed.Path), "/")
	}
	if id := strings.TrimSpace(parsed.Query().Get("v")); id != "" {
		return id
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) >= 2 && (parts[0] == "shorts" || parts[0] == "embed") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

func (p *ResolverPlugin) resolveTwitterMedia(ctx context.Context, req PluginRequest, raw string) resolverSocialResult {
	ctx = withResolverFailures(ctx)
	// 长文直链（x.com/i/article/<id>）既不是推文也不是主页，必须先分流出去，
	// 否则会一路掉到 yt-dlp，最后只回一句「媒体下载失败」。
	if id := twitterArticleID(raw); id != "" {
		return p.resolveTwitterArticle(ctx, req, raw, id)
	}
	if handle := twitterProfileHandle(raw); handle != "" {
		return p.resolveTwitterProfile(ctx, req, raw, handle)
	}
	if p.videoDownloader != nil && p.twitterPostFetcher == nil && p.twitterMediaDownloader == nil {
		result := resolverSocialResult{Handled: true, Context: fmt.Sprintf("%s识别：小蓝鸟学习版", resolverNickname())}
		return p.attachDownloadedVideo(ctx, req, raw, "x", result)
	}
	fetchPost := p.twitterPostFetcher
	if fetchPost == nil {
		fetchPost = fetchTwitterPost
	}
	post, ok := fetchPost(ctx, raw)
	if !ok {
		return p.resolveYTDLPMedia(ctx, req, raw, "X / Twitter")
	}
	metaText := twitterMetaText(resolverNickname(), post)
	nodes := []OutgoingMessage{{Text: metaText}}
	// 推文只放了一个长文链接时，正文全在 article 里；不展开的话群里只能看到一个光链接。
	if articleText := twitterPostArticleText(post, raw); articleText != "" {
		nodes = append(nodes, OutgoingMessage{Text: articleText})
		metaText += "\n\n" + articleText
		post.Media = append(post.Media, post.Article.Media...)
	}
	metaText, nodes = appendTwitterStats(metaText, nodes, post)
	for index, reply := range post.Replies {
		text := strings.TrimSpace(reply.Text)
		if text == "" {
			continue
		}
		label := fmt.Sprintf("作者补充 %d：%s", index+1, text)
		nodes = append(nodes, OutgoingMessage{Text: label})
		metaText += "\n\n" + label
		post.Media = append(post.Media, reply.Media...)
	}
	post.Media = dedupeTwitterMedia(post.Media)
	if len(post.Media) == 0 {
		return resolverSocialResult{Handled: true, Context: metaText, ForwardMessages: nodes}
	}
	imageURLs, videoURLs, nodes := p.deliverTwitterMedia(ctx, req, raw, post.Media, nodes)
	return resolverSocialResult{
		Handled:         true,
		Context:         metaText,
		ImageURLs:       imageURLs,
		VideoURLs:       videoURLs,
		ForwardMessages: nodes,
	}
}

func (p *ResolverPlugin) resolveBilibiliMedia(ctx context.Context, req PluginRequest, raw string) resolverSocialResult {
	pageURL := resolveBilibiliURL(ctx, raw)
	if roomID := bilibiliLiveRoomID(pageURL); roomID != "" {
		return p.resolveLiveRoom(ctx, req, raw, "bilibili", "Bilibili", roomID, "")
	}
	result := resolverSocialResult{Handled: true}
	view, ok := fetchBilibiliView(ctx, pageURL)
	if ok {
		if key := bilibiliResolverResourceKey(view); key != "" {
			result.ResourceKeys = []string{key}
		}
		result.Context = fmt.Sprintf("[Bilibili] %s", strings.TrimSpace(view.Data.Title))
		if owner := strings.TrimSpace(view.Data.Owner.Name); owner != "" {
			result.Context += "\nUP主：" + owner
		}
		if desc := strings.TrimSpace(view.Data.Desc); desc != "" {
			result.Context += "\n简介：" + truncateRunes(desc, 240)
		}
		if conclusion, ok := fetchBilibiliAIConclusion(ctx, raw, view); ok {
			result.Context += "\n【B站 AI 总结】" + conclusion
		}
		result.Context = appendResolverStatsLine(result.Context, bilibiliStats(view)...)
		result.ImageURLs = singleURL(view.Data.Pic)
		if view.Data.Duration > resolverVideoMaxDuration(ctx) {
			result.Context += fmt.Sprintf("\n视频时长超过限制（%d 秒），未下载。", resolverVideoMaxDuration(ctx))
			recordResolverMediaLog(ctx, req, raw, "bilibili", false, "duration limit")
			return result
		}
	} else {
		result.Context = "[Bilibili] 已识别链接，但元数据读取失败。"
	}
	return p.attachDownloadedVideo(ctx, req, raw, "bilibili", result)
}

func bilibiliStats(view bilibiliViewResponse) []resolverStat {
	stat := view.Data.Stat
	return []resolverStat{
		{"播放", resolverCountFromInt(int64(stat.View))},
		{"点赞", resolverCountFromInt(int64(stat.Like))},
		{"投币", resolverCountFromInt(int64(stat.Coin))},
		{"收藏", resolverCountFromInt(int64(stat.Favorite))},
	}
}

func bilibiliResolverResourceKey(view bilibiliViewResponse) string {
	bvid := strings.TrimSpace(view.Data.BVID)
	if bvid == "" {
		return ""
	}
	return "bilibili:" + strings.ToUpper(bvid)
}

func (p *ResolverPlugin) resolveDouyinMedia(ctx context.Context, req PluginRequest, raw string, maxImages int) resolverSocialResult {
	result := resolverSocialResult{Handled: true}
	fetchDetail := fetchDouyinMediaDetail
	if p.douyinDetailFetcher != nil {
		fetchDetail = p.douyinDetailFetcher
	}
	pageURL := douyinPageURL(ctx, raw)
	if roomID, webRID := douyinLiveTarget(pageURL); roomID != "" || webRID != "" {
		return p.resolveLiveRoom(ctx, req, raw, "douyin", "抖音", roomID, webRID)
	}
	detail, ok, status := fetchDetail(ctx, pageURL)
	if !ok {
		result.Failed = true
		result.Context = "[抖音] 链接已识别，但平台接口解析失败。"
		recordResolverMediaLog(ctx, req, raw, "douyin", false, status)
		return result
	}
	if id := strings.TrimSpace(detail.AwemeID); id != "" {
		result.ResourceKeys = []string{"douyin:" + id}
	}
	result.Context = "[抖音] " + strings.TrimSpace(detail.Desc)
	if result.Context == "[抖音] " {
		result.Context = "[抖音] 已识别内容"
	}
	result.Context = appendResolverStatsLine(result.Context, detail.stats()...)
	if douyinDetailIsImagePost(detail) {
		result.ImageURLs = limitStrings(douyinMediaImageURLs(detail), maxImages)
		if len(result.ImageURLs) == 0 {
			result.Context += "\n图集解析成功，但没有取得可发送的图片地址。"
		}
		recordResolverMediaLog(ctx, req, raw, "douyin", len(result.ImageURLs) > 0, "")
		return result
	}
	result.ImageURLs = singleURL(firstNonEmptyString(detail.Video.Cover.URLList))
	if douyinDetailTooLong(ctx, detail) {
		result.Context += fmt.Sprintf("\n视频时长 %d 分钟，超过限制（%d 秒），未下载。", detail.Video.Duration/60000, resolverVideoMaxDuration(ctx))
		recordResolverMediaLog(ctx, req, raw, "douyin", false, "duration limit")
		return result
	}
	if p.videoDownloader != nil || p.mediaDownloader != nil {
		return p.attachDownloadedVideo(ctx, req, raw, "douyin", result)
	}
	if path := downloadDouyinMediaDetailFile(ctx, detail); path != "" {
		result.VideoURLs = []string{path}
		recordResolverMediaLog(ctx, req, raw, "douyin", true, "")
		return result
	}
	reason := resolverDownloadFailureHint(ctx, raw)
	result.Failed = true
	result.Context += resolverPublicDownloadFailure
	recordResolverMediaLog(ctx, req, raw, "douyin", false, reason)
	return result
}

// resolveLiveRoom 读直播间信息。直播没有成片，不走视频下载。
func (p *ResolverPlugin) resolveLiveRoom(ctx context.Context, req PluginRequest, raw, platform, label, roomID, webRID string) resolverSocialResult {
	fetch := p.liveRoomFetcher
	if fetch == nil {
		fetch = fetchLiveRoom
	}
	info, status := fetch(ctx, platform, roomID, webRID)
	recordResolverMediaLog(ctx, req, raw, platform, status == "", firstNonEmpty(status, "live_room"))
	return liveRoomSocialResult(platform, label, info, status)
}

func (p *ResolverPlugin) resolveXiaohongshuMedia(ctx context.Context, req PluginRequest, raw string, maxImages int) resolverSocialResult {
	result := resolverSocialResult{Handled: true}
	note, status := fetchXiaohongshuNote(ctx, raw)
	if status != "" {
		// 失败提示不占这条笔记的去重窗口和结果缓存：换好 Cookie 马上重发，
		// 拿到的该是真结果，而不是被当成「十分钟内已经发过」吞掉。
		result.Failed = true
		switch status {
		case "missing_cookie":
			result.Context = "[小红书] 需要在插件设置里填写小红书 Cookie（或配置 DIANA_XHS_CK）后才能解析笔记。"
		case "expired_link":
			result.Context = "[小红书] 分享链接已失效。"
		case "live_link":
			result.Context = "[小红书] 暂不支持直播链接。"
		default:
			if strings.HasPrefix(status, "unsupported_link") {
				// 短链跳转到的不是笔记页（首页、商品页、个人主页等），
				// 群里只报结论，具体落地地址留在日志里排查。
				result.Context = "[小红书] 这个分享链接没有指向可解析的笔记。"
				break
			}
			result.Context = "[小红书] 页面暂时无法读取：" + status
		}
		recordResolverMediaLog(ctx, req, raw, "xiaohongshu", false, status)
		return result
	}
	result.Context = xiaohongshuSocialContext(note)
	if id := firstNonEmpty(strings.TrimSpace(anyString(note["noteId"])), strings.TrimSpace(anyString(note["note_id"])), strings.TrimSpace(anyString(note["id"]))); id != "" {
		result.ResourceKeys = []string{"xiaohongshu:" + id}
	}
	if strings.TrimSpace(anyString(note["type"])) == "normal" {
		result.ImageURLs = limitStrings(xiaohongshuMediaImageURLs(note), maxImages)
		recordResolverMediaLog(ctx, req, raw, "xiaohongshu", len(result.ImageURLs) > 0, "")
		return result
	}
	result.ImageURLs = singleURL(firstNonEmptyString(xiaohongshuMediaImageURLs(note)))
	return p.attachDownloadedVideo(ctx, req, raw, "xiaohongshu", result)
}

func xiaohongshuSocialContext(note map[string]any) string {
	user, _ := note["user"].(map[string]any)
	text := fmt.Sprintf("[小红书] %s\n作者：%s\n%s",
		strings.TrimSpace(anyString(note["title"])),
		strings.TrimSpace(anyString(user["nickname"])),
		strings.TrimSpace(anyString(note["desc"])),
	)
	interact, _ := note["interactInfo"].(map[string]any)
	return appendResolverStatsLine(text,
		resolverStat{"点赞", xiaohongshuCount(interact["likedCount"])},
		resolverStat{"收藏", xiaohongshuCount(interact["collectedCount"])},
		resolverStat{"评论", xiaohongshuCount(interact["commentCount"])},
		resolverStat{"分享", xiaohongshuCount(interact["shareCount"])},
	)
}

// xiaohongshuCount 读页面状态里的计数：通常是「1.2万」这样的字符串，
// 偶尔是数字。
func xiaohongshuCount(value any) resolverCount {
	if number, ok := value.(float64); ok {
		return resolverCountFromInt(int64(number))
	}
	return resolverCountFromString(anyString(value))
}

func (p *ResolverPlugin) resolveYTDLPMedia(ctx context.Context, req PluginRequest, raw, platform string) resolverSocialResult {
	ctx = withResolverFailures(ctx)
	result := resolverSocialResult{Handled: true, Context: "[" + platform + "] 已识别链接"}
	if info, ok := ytdlpDumpInfo(ctx, raw); ok {
		if id := strings.TrimSpace(info.ID); id != "" {
			result.ResourceKeys = []string{resolverPlatformResourcePrefix(platform) + ":" + id}
		}
		if title := strings.TrimSpace(info.Title); title != "" {
			result.Context = "[" + platform + "] " + title
		}
		if desc := strings.TrimSpace(info.Description); desc != "" {
			result.Context += "\n简介：" + truncateRunes(desc, 240)
		}
		result.Context = appendResolverStatsLine(result.Context,
			resolverStat{"播放", resolverCountFromInt(info.ViewCount)},
			resolverStat{"点赞", resolverCountFromInt(info.LikeCount)},
		)
		result.ImageURLs = singleURL(info.Thumbnail)
		if info.Duration > float64(resolverVideoMaxDuration(ctx)) {
			result.Context += fmt.Sprintf("\n视频时长超过限制（%d 秒），未下载。", resolverVideoMaxDuration(ctx))
			recordResolverMediaLog(ctx, req, raw, platform, false, "duration limit")
			return result
		}
	}
	return p.attachDownloadedVideo(ctx, req, raw, platform, result)
}

func (p *ResolverPlugin) attachDownloadedVideo(ctx context.Context, req PluginRequest, raw, platform string, result resolverSocialResult) resolverSocialResult {
	ctx = withResolverFailures(ctx)
	download := p.mediaDownloader
	if p.videoDownloader != nil {
		download = p.videoDownloader
	}
	if download == nil {
		download = downloadPlatformVideoFile
	}
	path := download(ctx, raw)
	if path != "" {
		result.VideoURLs = []string{path}
		recordResolverMediaLog(ctx, req, raw, platform, true, "")
		return result
	}
	reason := resolverDownloadFailureHint(ctx, raw)
	result.Failed = true
	result.Context += resolverPublicDownloadFailure
	recordResolverMediaLog(ctx, req, raw, platform, false, reason)
	return result
}

type douyinMediaDetail struct {
	AwemeID   string `json:"aweme_id"`
	Desc      string `json:"desc"`
	AwemeType int    `json:"aweme_type"`
	Video     struct {
		Cover struct {
			URLList []string `json:"url_list"`
		} `json:"cover"`
		PlayAddr struct {
			URI string `json:"uri"`
		} `json:"play_addr"`
		// Duration 单位是毫秒。
		Duration int64                `json:"duration"`
		BitRate  []douyinVideoBitRate `json:"bit_rate"`
	} `json:"video"`
	Images []struct {
		URLList []string `json:"url_list"`
	} `json:"images"`
	Statistics struct {
		PlayCount    resolverCount `json:"play_count"`
		DiggCount    resolverCount `json:"digg_count"`
		CollectCount resolverCount `json:"collect_count"`
		CommentCount resolverCount `json:"comment_count"`
		ShareCount   resolverCount `json:"share_count"`
	} `json:"statistics"`
}

// stats 里的播放数公开接口基本恒为 0，有值时才显示。
func (d douyinMediaDetail) stats() []resolverStat {
	return []resolverStat{
		{"播放", d.Statistics.PlayCount},
		{"点赞", d.Statistics.DiggCount},
		{"收藏", d.Statistics.CollectCount},
		{"评论", d.Statistics.CommentCount},
		{"分享", d.Statistics.ShareCount},
	}
}

func fetchDouyinMediaDetail(ctx context.Context, raw string) (douyinMediaDetail, bool, string) {
	detail, status := fetchDouyinDetail(ctx, raw)
	return detail, status == "", status
}

// fetchDouyinDetail 依次走两条链路，返回空 status 表示成功。
//
// 网页接口前面的 Argus 网关会拒掉带全套浏览器参数的请求，所以只发精简请求，
// 拿不到再走移动端 feed 接口。
func fetchDouyinDetail(ctx context.Context, raw string) (douyinMediaDetail, string) {
	match := douyinIDPattern.FindStringSubmatch(douyinPageURL(ctx, raw))
	if len(match) < 2 {
		return douyinMediaDetail{}, "unsupported_link"
	}
	awemeID := match[1]

	openHeaders := douyinWebHeaders(ctx, "https://open.douyin.com/")
	openHeaders["Origin"] = "https://open.douyin.com"
	var openResponse struct {
		AwemeDetail douyinMediaDetail `json:"aweme_detail"`
	}
	if fetchResolverJSON(ctx, fmt.Sprintf(douyinOpenDetailAPI, awemeID), openHeaders, &openResponse) && douyinDetailUsable(openResponse.AwemeDetail) {
		return normalizeDouyinDetail(openResponse.AwemeDetail, awemeID), ""
	}

	mobileHeaders := resolverCommonHeaders()
	mobileHeaders["User-Agent"] = douyinMobileUserAgent
	for _, api := range douyinMobileFeedAPIs {
		var feed struct {
			AwemeList []douyinMediaDetail `json:"aweme_list"`
		}
		if !fetchResolverJSON(ctx, fmt.Sprintf(api, awemeID), mobileHeaders, &feed) {
			continue
		}
		if item, ok := pickDouyinFeedItem(feed.AwemeList, awemeID); ok {
			return normalizeDouyinDetail(item, awemeID), ""
		}
	}

	return douyinMediaDetail{}, "request_failed"
}

// pickDouyinFeedItem 从 feed 响应里挑出目标作品：接口会连带返回推荐内容。
func pickDouyinFeedItem(list []douyinMediaDetail, awemeID string) (douyinMediaDetail, bool) {
	for _, item := range list {
		if strings.TrimSpace(item.AwemeID) == awemeID && douyinDetailUsable(item) {
			return item, true
		}
	}
	return douyinMediaDetail{}, false
}

// douyinDetailUsable 判断响应是不是真有内容：被风控挡下时字段会是空的。
func douyinDetailUsable(detail douyinMediaDetail) bool {
	return strings.TrimSpace(detail.Video.PlayAddr.URI) != "" || len(detail.Images) > 0
}

func normalizeDouyinDetail(detail douyinMediaDetail, awemeID string) douyinMediaDetail {
	if strings.TrimSpace(detail.AwemeID) == "" {
		detail.AwemeID = awemeID
	}
	return detail
}

// douyinDetailIsImagePost 判断这条作品是不是图集。
//
// aweme_type 不可靠：share/note 形式的图集回的是 0，而它的 video.play_addr 指向背景
// 音乐的 mp3，只看 type 就会把图集当视频送去下载，最后只能拿到一个空响应。有 images
// 就按图集处理，type 只作兜底。
func douyinDetailIsImagePost(detail douyinMediaDetail) bool {
	return len(detail.Images) > 0 || resolverDouyinMediaType(detail.AwemeType) == "image"
}

func resolverDouyinMediaType(code int) string {
	switch code {
	case 2, 68, 150:
		return "image"
	default:
		return "video"
	}
}

func douyinMediaImageURLs(detail douyinMediaDetail) []string {
	out := make([]string, 0, len(detail.Images))
	for _, image := range detail.Images {
		if value := firstNonEmptyString(image.URLList); value != "" {
			out = append(out, value)
		}
	}
	return dedupeMediaURLs(out)
}

func xiaohongshuMediaImageURLs(note map[string]any) []string {
	items, _ := note["imageList"].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		image, _ := item.(map[string]any)
		for _, key := range []string{"urlDefault", "urlPre", "url"} {
			if value := strings.TrimSpace(anyString(image[key])); value != "" {
				out = append(out, value)
				break
			}
		}
	}
	return dedupeMediaURLs(out)
}

// 只呈现实际捕获的技术错误；没有细节时明确说明，不根据配置猜原因。
// resolverPublicDownloadFailure 是下载失败时进群的说法。下载器的原始报错（yt-dlp
// 的英文 stderr、HTTP 状态这些）只写运行日志，不进解析结果：结果会原样发成转发卡片，
// 模型也会照着复述。
const resolverPublicDownloadFailure = "\n媒体下载失败。"

func resolverDownloadFailureHint(ctx context.Context, raw string) string {
	if detail := resolverFailureDetail(ctx); detail != "" {
		return detail
	}
	return "下载器未返回媒体文件，未提供具体错误"
}

func isExpectedResolverMediaSkip(detail string) bool {
	trimmed := strings.TrimSpace(detail)
	return strings.HasPrefix(trimmed, "platform_disabled:") ||
		trimmed == "duration limit" ||
		trimmed == "live_link" ||
		strings.HasPrefix(trimmed, "unsupported_link:")
}

func resolverLogURL(raw string) string {
	if canonical := heyboxCanonicalURL(raw); canonical != "" {
		return canonical
	}
	if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil &&
		hostMatchesDomain(parsed.Hostname(), "youtube.com") &&
		strings.EqualFold(parsed.Path, "/watch") {
		if id := strings.TrimSpace(parsed.Query().Get("v")); id != "" {
			return parsed.Scheme + "://" + parsed.Host + parsed.Path + "?v=" + url.QueryEscape(id)
		}
	}
	if id := weiboStatusID(raw); id != "" && strings.Contains(raw, "/tv/show/") {
		return "https://m.weibo.cn/detail/" + id
	}
	return redactURLQuery(raw)
}

func recordResolverMediaLog(ctx context.Context, req PluginRequest, raw, platform string, success bool, detail string) {
	level := applog.LevelInfo
	kind := applog.KindOperation
	message := "社交媒体解析完成"
	if !success {
		if isExpectedResolverMediaSkip(detail) {
			message = "社交媒体解析已跳过"
		} else {
			level = applog.LevelError
			kind = applog.KindError
			message = "社交媒体解析失败"
		}
	}
	target := resolverLogURL(raw)
	log.Printf("resolver media platform=%s success=%t url=%s detail=%s", platform, success, target, detail)
	if req.AppLogs == nil {
		return
	}
	_ = req.AppLogs.AppendLog(ctx, applog.Entry{
		Kind:    kind,
		Level:   level,
		Action:  "resolver_media",
		Message: message,
		Detail:  detail,
		Actor:   strings.TrimSpace(req.Event.UserID),
		Target:  target,
		Metadata: map[string]any{
			"platform": platform,
			"group_id": req.Event.GroupID,
		},
	})
}

func recordResolverVideoLog(ctx context.Context, req PluginRequest, raw, videoPath string) {
	if req.AppLogs == nil || strings.TrimSpace(videoPath) == "" {
		return
	}
	target := resolverLogURL(raw)
	metadata := map[string]any{
		"user_id":    req.Event.UserID,
		"kind":       string(req.Event.Kind),
		"url":        target,
		"video_path": videoPath,
	}
	if req.Event.GroupID != "" {
		metadata["group_id"] = req.Event.GroupID
	}
	_ = req.AppLogs.AppendLog(ctx, applog.Entry{
		Kind:     applog.KindOperation,
		Level:    applog.LevelInfo,
		Action:   "resolver_video_download",
		Message:  "链接解析插件已下载视频",
		Actor:    oneBotEventActor(req.Event),
		Target:   target,
		Metadata: metadata,
	})
}

func singleURL(value string) []string {
	if value = strings.TrimSpace(value); value != "" {
		return []string{value}
	}
	return nil
}

func limitStrings(values []string, limit int) []string {
	values = dedupeMediaURLs(values)
	if limit > 0 && len(values) > limit {
		return values[:limit]
	}
	return values
}

func dedupeMediaURLs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func truncateRunes(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if limit <= 0 || len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "..."
}
