// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/SuInk/diana/model/netguard"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 知乎对匿名访问基本全关：网页先过 zse-ck JS 挑战，过了还要求登录；网页 API
// 带上 x-zse-96 签名后匿名也只回 40352（环境异常）或 40353（需要登录）。所以
// 只有配置了登录 Cookie 才走这里，用 Cookie 里的 d_c0 给 API 签名；没配置时交回
// 原有的标题抓取 / 沙盒浏览器流程，行为和以前一样。
const (
	zhihuAPIBase = "https://www.zhihu.com"
	// 每一段（问题本身、每个回答各算一段）一条消息发得下就整段直接发；超过平台单条
	// 上限（见 resolverTextFitsOneMessage）才只贴一段摘要，全文排版成 .md 文件发出。
	// 模型上下文放前一段正文，几段平分 zhihuBodyMaxRunes。
	zhihuDisplayMaxRunes  = 200
	zhihuBodyMaxRunes     = 3000
	zhihuFileNameMaxRunes = 60
	zhihuQuestionAnswers  = 3
)

type zhihuTargetKind int

const (
	zhihuTargetAnswer zhihuTargetKind = iota + 1
	zhihuTargetArticle
	zhihuTargetQuestion
	zhihuTargetPin
)

type zhihuTarget struct {
	Kind zhihuTargetKind
	ID   string
}

func (t zhihuTarget) resourceKey() string {
	switch t.Kind {
	case zhihuTargetAnswer:
		return "zhihu:answer:" + t.ID
	case zhihuTargetArticle:
		return "zhihu:article:" + t.ID
	case zhihuTargetQuestion:
		return "zhihu:question:" + t.ID
	case zhihuTargetPin:
		return "zhihu:pin:" + t.ID
	}
	return ""
}

var (
	zhihuAnswerPattern   = regexp.MustCompile(`^/(?:question/\d+/)?answer/(\d+)/?$`)
	zhihuQuestionPattern = regexp.MustCompile(`^/question/(\d+)/?$`)
	zhihuArticlePattern  = regexp.MustCompile(`^/p/(\d+)/?$`)
	zhihuPinPattern      = regexp.MustCompile(`^/pin/(\d+)/?$`)
)

// parseZhihuURL 识别回答、专栏文章、问题和想法；用户主页、专栏首页、话题、
// link.zhihu.com 外链跳转等返回 false，交给通用抓取。
func parseZhihuURL(raw string) (zhihuTarget, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return zhihuTarget{}, false
	}
	host := strings.ToLower(parsed.Hostname())
	path := parsed.Path
	switch host {
	case "zhuanlan.zhihu.com":
		if match := zhihuArticlePattern.FindStringSubmatch(path); match != nil {
			return zhihuTarget{Kind: zhihuTargetArticle, ID: match[1]}, true
		}
		return zhihuTarget{}, false
	case "zhihu.com", "www.zhihu.com", "m.zhihu.com":
	default:
		return zhihuTarget{}, false
	}
	for _, rule := range []struct {
		pattern *regexp.Regexp
		kind    zhihuTargetKind
	}{
		{zhihuAnswerPattern, zhihuTargetAnswer},
		{zhihuQuestionPattern, zhihuTargetQuestion},
		{zhihuArticlePattern, zhihuTargetArticle},
		{zhihuPinPattern, zhihuTargetPin},
	} {
		if match := rule.pattern.FindStringSubmatch(path); match != nil {
			return zhihuTarget{Kind: rule.kind, ID: match[1]}, true
		}
	}
	return zhihuTarget{}, false
}

func zhihuNativeEnabled(settings SettingValues) bool {
	return (settings.Bool(resolverSettingDownloadMedia, true) || settings.Bool(resolverSettingFetchTitle, true)) &&
		strings.TrimSpace(settings.String(resolverSettingZhihuCookie, "")) != ""
}

func isZhihuContentURL(raw string) bool {
	_, ok := parseZhihuURL(raw)
	return ok
}

type zhihuAuthor struct {
	Name     string `json:"name"`
	Headline string `json:"headline"`
}

type zhihuAnswer struct {
	ID           json.Number `json:"id"`
	Content      string      `json:"content"`
	Excerpt      string      `json:"excerpt"`
	VoteupCount  int         `json:"voteup_count"`
	CommentCount int         `json:"comment_count"`
	Author       zhihuAuthor `json:"author"`
	Question     struct {
		ID    json.Number `json:"id"`
		Title string      `json:"title"`
	} `json:"question"`
}

type zhihuArticle struct {
	Title        string      `json:"title"`
	Content      string      `json:"content"`
	Excerpt      string      `json:"excerpt"`
	VoteupCount  int         `json:"voteup_count"`
	CommentCount int         `json:"comment_count"`
	Author       zhihuAuthor `json:"author"`
}

type zhihuQuestion struct {
	Title         string `json:"title"`
	Detail        string `json:"detail"`
	AnswerCount   int    `json:"answer_count"`
	FollowerCount int    `json:"follower_count"`
	VisitCount    int    `json:"visit_count"`
}

type zhihuPin struct {
	Author       zhihuAuthor `json:"author"`
	ExcerptTitle string      `json:"excerpt_title"`
	LikeCount    int         `json:"like_count"`
	CommentCount int         `json:"comment_count"`
	Content      []struct {
		Type    string `json:"type"`
		Content string `json:"content"`
		Title   string `json:"title"`
		URL     string `json:"url"`
	} `json:"content"`
}

// zhihuPost 是知乎解析出的一段：回答、文章、想法各一段；问题页是问题本身一段，
// 后面每个回答各一段，分开发消息、分开出文件。Markdown 是完整排版的全文，作为 .md
// 文件发出；Plain 是同一份全文的纯文本，摘要和模型上下文从这里取。
type zhihuPost struct {
	Label    string
	Title    string
	Meta     string
	Markdown string
	Plain    string
	// Images 是正文里的图片原图地址，短内容直接在群里发时随文字一起发。
	Images []string
	// URL 是这一段的原文地址，留空用用户发的链接；问题页里的回答指向回答本身。
	URL string
	// NameSuffix 接在文件名的标题后面，区分同一个问题下的几个回答。
	NameSuffix string
}

var zhihuTextBreaks = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Li: true, atom.Blockquote: true, atom.Pre: true, atom.Figure: true, atom.Figcaption: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Tr: true, atom.Hr: true,
}

// zhihuPlainText 把知乎正文 HTML 还原成纯文本：块级元素各占一行，公式图还原成 TeX，
// 其他图片和空段落丢弃。
func zhihuPlainText(raw string) string {
	body := parseHTMLDocument(raw).Find("body")
	// 解析器按启用脚本处理 <noscript>，里面的 <img> 是一段原样文本，不删会漏进正文。
	body.Find("noscript").Remove()
	body.Find("img[eeimg]").Each(func(_ int, img *goquery.Selection) {
		img.ReplaceWithHtml(html.EscapeString(img.AttrOr("alt", "")))
	})
	lines := strings.Split(htmlSelectionText(body, htmlTextOptions{breakAfter: zhihuTextBreaks}), "\n")
	return strings.Join(nonEmptyStrings(lines), "\n")
}

// zhihuImageURL 取正文图片的原图地址：data-original 是原图，data-actualsrc 是懒加载的
// 真实地址，src 可能是占位的 data: 图。协议相对地址补成 https。
func zhihuImageURL(img *goquery.Selection) string {
	for _, attr := range []string{"data-original", "data-actualsrc", "src"} {
		value := strings.TrimSpace(img.AttrOr(attr, ""))
		if strings.HasPrefix(value, "//") {
			value = "https:" + value
		}
		if strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://") {
			return value
		}
	}
	return ""
}

func zhihuAuthorLine(author zhihuAuthor, stats ...string) string {
	parts := []string{}
	if name := strings.TrimSpace(author.Name); name != "" {
		parts = append(parts, "作者："+name)
	}
	for _, stat := range stats {
		if stat != "" {
			parts = append(parts, stat)
		}
	}
	return strings.Join(parts, " · ")
}

func zhihuCount(label string, n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%s %d", label, n)
}

func zhihuJoin(lines ...string) string {
	return strings.Join(nonEmptyStrings(lines), "\n")
}

// zhihuContentImages 按顺序取正文里的图片原图地址（公式图除外）。
func zhihuContentImages(raw string) []string {
	var images []string
	parseHTMLDocument(raw).Find("img").Each(func(_ int, img *goquery.Selection) {
		if img.AttrOr("eeimg", "") != "" {
			return
		}
		if src := zhihuImageURL(img); src != "" {
			images = append(images, src)
		}
	})
	return dedupeMediaURLs(images)
}

// zhihuBody 取正文的 Markdown 和纯文本；接口没给 content（被折叠、只给摘要）时退回摘要。
func zhihuBody(content, excerpt string) (string, string) {
	if plain := zhihuPlainText(content); plain != "" {
		return zhihuMarkdown(content), plain
	}
	excerpt = strings.TrimSpace(excerpt)
	return excerpt, excerpt
}

func zhihuAnswerPost(answer zhihuAnswer) zhihuPost {
	markdown, plain := zhihuBody(answer.Content, answer.Excerpt)
	return zhihuPost{
		Label: "知乎回答", Title: strings.TrimSpace(answer.Question.Title),
		Meta:     zhihuAuthorLine(answer.Author, zhihuCount("赞同", answer.VoteupCount), zhihuCount("评论", answer.CommentCount)),
		Markdown: markdown, Plain: plain, Images: zhihuContentImages(answer.Content),
	}
}

func zhihuArticlePost(article zhihuArticle) zhihuPost {
	markdown, plain := zhihuBody(article.Content, article.Excerpt)
	return zhihuPost{
		Label: "知乎专栏", Title: strings.TrimSpace(article.Title),
		Meta:     zhihuAuthorLine(article.Author, zhihuCount("赞同", article.VoteupCount), zhihuCount("评论", article.CommentCount)),
		Markdown: markdown, Plain: plain, Images: zhihuContentImages(article.Content),
	}
}

// zhihuQuestionPosts 把问题页拆成几段：问题本身（回答数、关注、浏览和问题描述）一段，
// 排在前面的每个回答各一段，带上是第几个回答、作者、赞同和评论数。
func zhihuQuestionPosts(questionID string, question zhihuQuestion, answers []zhihuAnswer) []zhihuPost {
	title := strings.TrimSpace(question.Title)
	head := zhihuPost{
		Label: "知乎问题", Title: title,
		Meta: strings.Join(nonEmptyStrings([]string{zhihuCount("回答", question.AnswerCount), zhihuCount("关注", question.FollowerCount), zhihuCount("浏览", question.VisitCount)}), " · "),
	}
	if detail := zhihuPlainText(question.Detail); detail != "" {
		head.Markdown = zhihuMarkdown(question.Detail)
		head.Plain = "问题描述：" + detail
		head.Images = zhihuContentImages(question.Detail)
	}
	posts := []zhihuPost{head}
	for _, answer := range answers {
		post := zhihuAnswerPost(answer)
		if post.Plain == "" {
			continue
		}
		n := len(posts)
		rank := fmt.Sprintf("第 %d 个回答", n)
		if question.AnswerCount > 0 {
			rank = fmt.Sprintf("第 %d 个回答（共 %d 个）", n, question.AnswerCount)
		}
		post.Title = firstNonEmpty(post.Title, title)
		post.Meta = strings.Join(nonEmptyStrings([]string{rank, post.Meta}), " · ")
		post.NameSuffix = fmt.Sprintf("-回答%d", n)
		if id := answer.ID.String(); id != "" {
			post.URL = "https://www.zhihu.com/question/" + questionID + "/answer/" + id
		}
		posts = append(posts, post)
	}
	return posts
}

func zhihuPinPost(pin zhihuPin) zhihuPost {
	var markdown, plain, images []string
	for _, item := range pin.Content {
		switch item.Type {
		case "text":
			if text := zhihuPlainText(item.Content); text != "" {
				markdown = append(markdown, zhihuMarkdown(item.Content))
				plain = append(plain, text)
			}
		case "image":
			if src := strings.TrimSpace(item.URL); strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") {
				markdown = append(markdown, "![]("+src+")")
				plain = append(plain, "[图片]")
				images = append(images, src)
			}
		case "link":
			if title := strings.TrimSpace(item.Title); title != "" {
				if href := zhihuMarkdownLink(item.URL); href != "" {
					markdown = append(markdown, fmt.Sprintf("[%s](%s)", zhihuMarkdownEscapeBracket(title), href))
				} else {
					markdown = append(markdown, title)
				}
				plain = append(plain, "链接："+title)
			}
		}
	}
	if len(plain) == 0 && strings.TrimSpace(pin.ExcerptTitle) != "" {
		markdown = []string{strings.TrimSpace(pin.ExcerptTitle)}
		plain = markdown
	}
	return zhihuPost{
		Label: "知乎想法", Title: strings.TrimSpace(pin.Author.Name),
		Meta:     zhihuAuthorLine(pin.Author, zhihuCount("赞", pin.LikeCount), zhihuCount("评论", pin.CommentCount)),
		Markdown: strings.Join(markdown, "\n\n"), Plain: strings.Join(plain, "\n"), Images: images,
	}
}

// zhihuDocument 是发出去的 .md 文件：标题、来源信息、全文。
func zhihuDocument(post zhihuPost, sourceURL string) string {
	title := firstNonEmpty(post.Title, post.Label)
	if post.Label == "知乎想法" {
		title = post.Label + " · " + firstNonEmpty(post.Title, "匿名用户")
	}
	lines := []string{"# " + title, "", "> " + strings.Join(nonEmptyStrings([]string{post.Label, post.Meta}), " · "), ">", "> 原文：<" + firstNonEmpty(post.URL, sourceURL) + ">"}
	if body := strings.TrimSpace(post.Markdown); body != "" {
		lines = append(lines, "", body)
	}
	return strings.Join(lines, "\n") + "\n"
}

var zhihuFileNameReplacer = strings.NewReplacer("/", "／", "\\", "＼", ":", "：", "*", "＊", "?", "？", "\"", "＂", "<", "＜", ">", "＞", "|", "｜", "\n", " ", "\r", " ", "\t", " ")

// zhihuFileName 用标题做文件名：替换掉文件系统和群文件不接受的字符，过长截断。
func zhihuFileName(post zhihuPost, target zhihuTarget) string {
	name := strings.TrimSpace(zhihuFileNameReplacer.Replace(post.Title))
	if post.Label == "知乎想法" || name == "" {
		name = post.Label + "-" + target.ID
	}
	if runes := []rune(name); len(runes) > zhihuFileNameMaxRunes {
		name = string(runes[:zhihuFileNameMaxRunes])
	}
	return name + post.NameSuffix + ".md"
}

// zhihuAPIError 是知乎接口失败时返回的 {"error":{...}}。
type zhihuAPIError struct {
	Error *struct {
		Code      int    `json:"code"`
		Message   string `json:"message"`
		NeedLogin bool   `json:"need_login"`
	} `json:"error"`
}

// zhihuFailureReason 把接口错误归成日志里的原因：login（Cookie 没登录或失效）、
// anticrawl（风控要求验证）、not_found、sign（签名被拒）、error。
func zhihuFailureReason(status int, body []byte) string {
	var payload zhihuAPIError
	if json.Unmarshal(body, &payload) == nil && payload.Error != nil {
		switch payload.Error.Code {
		case 40352, 40362:
			return "anticrawl"
		case 40353, 100, 401:
			return "login"
		case 4041, 404:
			return "not_found"
		case 10003:
			return "sign"
		}
		if payload.Error.NeedLogin {
			return "login"
		}
	}
	switch status {
	case http.StatusUnauthorized:
		return "login"
	case http.StatusNotFound:
		return "not_found"
	}
	return "error"
}

// zhihuCookieValue 取 Cookie 请求头里某个字段的值。
func zhihuCookieValue(cookie, name string) string {
	for _, part := range strings.Split(cookie, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(key) == name {
			return strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return ""
}

// zhihuClient 用一份登录 Cookie 请求签名接口；baseURL 和 httpClient 在测试里替换。
type zhihuClient struct {
	baseURL    string
	httpClient *http.Client
	cookie     string
}

func newZhihuClient(cookie string, httpClient *http.Client) *zhihuClient {
	if httpClient == nil {
		httpClient = netguard.NewPublicHTTPClient(defaultPlatformTimeout)
	}
	return &zhihuClient{baseURL: zhihuAPIBase, httpClient: httpClient, cookie: cookie}
}

// get 请求一个站内 API 路径（含 query）并解析 JSON；失败时返回原因，见 zhihuFailureReason。
func (c *zhihuClient) get(ctx context.Context, path string, target any) string {
	dc0 := zhihuCookieValue(c.cookie, "d_c0")
	if dc0 == "" {
		// 签名必须用 d_c0；Network 面板复制的 Cookie 一般都带，缺了就说不通。
		return "missing_d_c0"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return "error"
	}
	req.Header.Set("User-Agent", resolverUserAgent())
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Referer", "https://www.zhihu.com/")
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("x-requested-with", "fetch")
	req.Header.Set("x-zse-93", zhihuZse93)
	req.Header.Set("x-zse-96", zhihuSign(path, dc0))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		log.Printf("resolver zhihu request failed: %v", err)
		return "error"
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "error"
	}
	if resp.StatusCode != http.StatusOK {
		return zhihuFailureReason(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return "error"
	}
	return ""
}

const (
	zhihuAnswerInclude   = "content,excerpt,voteup_count,comment_count"
	zhihuQuestionInclude = "detail,answer_count,follower_count,visit_count"
	// 浏览器用 encodeURIComponent 拼 include，签名按实际发出的 path 算，这里照抄同一写法。
	zhihuQuestionAnswersInclude = "data%5B*%5D.content%2Cexcerpt%2Cvoteup_count%2Ccomment_count"
)

// fetch 取一个链接的内容，按发送顺序返回各段，见 zhihuPost。
func (c *zhihuClient) fetch(ctx context.Context, target zhihuTarget) ([]zhihuPost, string) {
	switch target.Kind {
	case zhihuTargetAnswer:
		var answer zhihuAnswer
		if reason := c.get(ctx, "/api/v4/answers/"+target.ID+"?include="+url.QueryEscape(zhihuAnswerInclude), &answer); reason != "" {
			return nil, reason
		}
		return []zhihuPost{zhihuAnswerPost(answer)}, ""
	case zhihuTargetArticle:
		var article zhihuArticle
		if reason := c.get(ctx, "/api/v4/articles/"+target.ID, &article); reason != "" {
			return nil, reason
		}
		return []zhihuPost{zhihuArticlePost(article)}, ""
	case zhihuTargetQuestion:
		var question zhihuQuestion
		if reason := c.get(ctx, "/api/v4/questions/"+target.ID+"?include="+url.QueryEscape(zhihuQuestionInclude), &question); reason != "" {
			return nil, reason
		}
		// 高赞回答是锦上添花，取不到也照常给出问题本身。
		var answers struct {
			Data []zhihuAnswer `json:"data"`
		}
		path := fmt.Sprintf("/api/v4/questions/%s/answers?include=%s&limit=%d&offset=0&sort_by=default", target.ID, zhihuQuestionAnswersInclude, zhihuQuestionAnswers)
		if reason := c.get(ctx, path, &answers); reason != "" {
			answers.Data = nil
		}
		return zhihuQuestionPosts(target.ID, question, answers.Data), ""
	case zhihuTargetPin:
		var pin zhihuPin
		if reason := c.get(ctx, "/api/v4/pins/"+target.ID, &pin); reason != "" {
			return nil, reason
		}
		return []zhihuPost{zhihuPinPost(pin)}, ""
	}
	return nil, "error"
}

func resolverZhihuCookie(ctx context.Context) string {
	return sanitizeResolverCookieHeader(credentialFromContext(ctx, func(c resolverCredentials) string { return c.ZhihuCookie }))
}

// resolveZhihuText 只在配置了知乎 Cookie 时接手。每一段（问题页是问题本身和每个回答）
// 各发一条：一条消息发得下的整段发出（图片跟在后面），超过平台单条上限的只发摘要，
// 全文排版成 .md 文件在消息之后发出。失败也交回通用流程，不把「Cookie 失效」之类的
// 备注发进群，原因写进解析日志。
func (p *ResolverPlugin) resolveZhihuText(ctx context.Context, req PluginRequest, raw string, maxImages int) resolverSocialResult {
	target, ok := parseZhihuURL(raw)
	if !ok {
		return resolverSocialResult{}
	}
	cookie := resolverZhihuCookie(ctx)
	if cookie == "" {
		return resolverSocialResult{}
	}
	posts, reason := newZhihuClient(cookie, p.zhihuHTTPClient).fetch(ctx, target)
	if reason != "" {
		recordResolverMediaLog(ctx, req, raw, "zhihu", false, reason)
		return resolverSocialResult{}
	}
	defer recordResolverMediaLog(ctx, req, raw, "zhihu", true, "")
	result := resolverSocialResult{Handled: true, ResourceKeys: []string{target.resourceKey()}}
	// 关掉「下载并发送媒体」时只发文字；没注入设置的直接调用照常带图。
	downloadMedia := len(req.Settings) == 0 || req.Settings.Bool(resolverSettingDownloadMedia, true)
	bodyBudget := zhihuBodyMaxRunes / len(posts)
	var contexts []string
	for _, post := range posts {
		title := "[" + post.Label + "]"
		if post.Label != "知乎想法" && post.Title != "" {
			title += " " + post.Title
		}
		if inline := zhihuJoin(title, post.Meta, post.Plain); resolverTextFitsOneMessage(req.Event.Platform, inline) {
			contexts = append(contexts, inline)
			result.ForwardMessages = append(result.ForwardMessages, OutgoingMessage{Text: inline})
			// 几段共用 maxImages 张图的额度；limitStrings 把 0 当成不限，额度用完要单独跳过。
			if left := maxImages - len(result.ImageURLs); downloadMedia && (maxImages <= 0 || left > 0) {
				images := limitStrings(post.Images, left)
				for _, image := range images {
					result.ForwardMessages = append(result.ForwardMessages, OutgoingMessage{ImageURLs: []string{image}})
				}
				result.ImageURLs = append(result.ImageURLs, images...)
			}
			continue
		}
		file := resolverFile{Name: zhihuFileName(post, target), Data: []byte(zhihuDocument(post, raw))}
		display := zhihuJoin(title, post.Meta, truncateRunes(compactWhitespace(post.Plain), zhihuDisplayMaxRunes), "全文较长，已排版成文件 "+file.Name)
		contexts = append(contexts, display+"\n正文："+truncateRunes(post.Plain, bodyBudget))
		result.ForwardMessages = append(result.ForwardMessages, OutgoingMessage{Text: display})
		result.Files = append(result.Files, file)
	}
	result.Context = strings.Join(contexts, "\n\n")
	return result
}

// resolverMessageMaxRunes 是非 Telegram 平台单条文字的保守上限：X 长文正文截在 4000 字，
// 加上标题在 QQ 上一直能整条发出。
const resolverMessageMaxRunes = 4000

// resolverTextFitsOneMessage 判断一段解析文字能不能作为一条消息发出：Telegram 按
// sendMessage 的 4096 个 UTF-16 码元硬上限算，其他平台按 resolverMessageMaxRunes。
func resolverTextFitsOneMessage(platform, text string) bool {
	if NormalizePlatformID(platform) == PlatformTelegram {
		return utf16Length(text) <= telegramTextLimit
	}
	return utf8.RuneCountInString(text) <= resolverMessageMaxRunes
}
