// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestWeiboStatusID(t *testing.T) {
	cases := map[string]string{
		"https://m.weibo.cn/detail/5234367615996775":                           "5234367615996775",
		"https://m.weibo.cn/status/ABcd1234E":                                  "ABcd1234E",
		"https://m.weibo.cn/7777777/ABcd1234E":                                 "ABcd1234E",
		"https://weibo.com/7777777/P5kWdcfDe":                                  "P5kWdcfDe",
		"https://weibo.com/tv/show/1034:5007449447661594?mid=5112721292920028": "P5kWdcfDe",
		"https://video.weibo.com/show?fid=1034:5145615399845897":               "",
		"https://weibo.com/ttarticle/p/show?id=2309404962180771742222":         "",
		"https://weibo.com/u/7777777":                                          "",
		"https://example.com/7777777/abc":                                      "",
	}
	for raw, want := range cases {
		if got := weiboStatusID(raw); got != want {
			t.Errorf("weiboStatusID(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestWeiboMidToID(t *testing.T) {
	if got := weiboMidToID("5112721292920028"); got != "P5kWdcfDe" {
		t.Fatalf("weiboMidToID = %q", got)
	}
}

func TestParseWeiboResponse(t *testing.T) {
	if _, reason := parseWeiboResponse([]byte(`{"ok":0,"errno":"20170","msg":"hidden"}`)); reason != "invisible" {
		t.Fatalf("reason = %q", reason)
	}
	if _, reason := parseWeiboResponse([]byte(`<html>Sina Visitor System</html>`)); reason != "error" {
		t.Fatalf("reason = %q", reason)
	}
	body := `{"ok":1,"data":{"id":"1","text":"今天天气好<br />出去玩 <span class=\"url-icon\"><img alt=\"[哈哈]\" src=\"x.png\"></span> <a href=\"/n/a\">@某人</a>&amp;朋友",
		"user":{"screen_name":"测试博主"},
		"pics":[{"url":"https://img.example.com/m/1.jpg","large":{"url":"https://img.example.com/l/1.jpg"}},{"url":"https://img.example.com/m/2.jpg","large":{"url":""}}],
		"page_info":{"title":"一段视频","page_pic":{"url":"https://img.example.com/cover.jpg"},"urls":{"mp4_hd_mp4":"https://video.example.com/hd.mp4","mp4_ld_mp4":"https://video.example.com/ld.mp4"}},
		"retweeted_status":{"text":"原微博","user":{"screen_name":"原作者"}}}}`
	status, reason := parseWeiboResponse([]byte(body))
	if reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	if got := status.imageURLs(); len(got) != 2 || got[0] != "https://img.example.com/l/1.jpg" || got[1] != "https://img.example.com/m/2.jpg" {
		t.Fatalf("images = %#v", got)
	}
	if got := status.videoURL(); got != "https://video.example.com/hd.mp4" {
		t.Fatalf("video = %q", got)
	}
	text := weiboContext(status)
	for _, want := range []string{"[微博] 测试博主", "今天天气好\n出去玩 [哈哈] @某人&朋友", "视频：一段视频", "转发自 @原作者：原微博"} {
		if !strings.Contains(text, want) {
			t.Errorf("context missing %q:\n%s", want, text)
		}
	}
}

func TestHeyboxLinkID(t *testing.T) {
	cases := map[string]string{
		"https://www.xiaoheihe.cn/app/bbs/link/61c8729f7180?h_camp=link&h_src=YXBwX3NoYXJl": "61c8729f7180",
		"https://api.xiaoheihe.cn/v3/bbs/app/api/web/share?link_id=abc123&foo=1":            "abc123",
		"https://www.xiaoheihe.cn/app/topic/game/pc/12345":                                  "",
		"https://api.xiaoheihe.cn/v3/bbs/app/api/web/share?link_id=a/../b":                  "",
		"https://example.com/app/bbs/link/abc":                                              "",
	}
	for raw, want := range cases {
		if got := heyboxLinkID(raw); got != want {
			t.Errorf("heyboxLinkID(%q) = %q, want %q", raw, got, want)
		}
	}
}

// 期望值由参考实现 nonebot-plugin-parser 的 get_hkey 在相同输入下算出（它内部会把时间戳加 1）。
func TestHeyboxHkeyMatchesReference(t *testing.T) {
	if got := heyboxHkey(heyboxLinkTreePath, 1700000001, "0123456789ABCDEF0123456789ABCDEF"); got != "YT27P47" {
		t.Fatalf("hkey = %q", got)
	}
	if got := heyboxHkey(heyboxLinkTreePath, 1791871825, "ABCDEF0123456789ABCDEF0123456789"); got != "UW3PX14" {
		t.Fatalf("hkey = %q", got)
	}
}

func TestHeyboxLinkTreeURL(t *testing.T) {
	raw := heyboxLinkTreeURL("abc123", 1700000000, "0123456789ABCDEF0123456789ABCDEF")
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Host != "api.xiaoheihe.cn" || parsed.Path != heyboxLinkTreePath ||
		query.Get("hkey") != "YT27P47" || query.Get("link_id") != "abc123" || query.Get("x_client_type") != "weboutapp" {
		t.Fatalf("url = %s", raw)
	}
	if query.Has("device_id") || query.Has("x_xhh_tokenid") {
		t.Fatalf("url should not carry device identity: %s", raw)
	}
}

func TestParseHeyboxResponse(t *testing.T) {
	if _, reason := parseHeyboxResponse([]byte(`{"msg":"","result":{},"status":"show_captcha"}`)); reason != "captcha" {
		t.Fatalf("reason = %q", reason)
	}
	if _, reason := parseHeyboxResponse([]byte(`{"status":"failed","msg":"非法请求"}`)); reason != "error" {
		t.Fatalf("reason = %q", reason)
	}
	body := `{"status":"ok","result":{"link":{"title":"测试帖子","description":"摘要","has_video":1,"video_url":"https://video.example.com/v.mp4","video_thumb":"https://img.example.com/t.jpg",
		"click":10,"link_award_num":5,"comment_num":3,"user":{"username":"测试用户"},
		"text":"[{\"type\":\"html\",\"text\":\"<p></p><p><img class=\\\"lazy\\\" data-original=\\\"https://img.example.com/a.png\\\"/></p><p>第一段&nbsp;内容</p><p>第二段</p><p><img data-original=\\\"https://img.example.com/b.png?x=1&amp;y=2\\\"/></p>\"},{\"type\":\"img\",\"url\":\"https://img.example.com/dup.png\"}]"}}}`
	link, reason := parseHeyboxResponse([]byte(body))
	if reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	text, images := heyboxBody(link.Text)
	if text != "第一段 内容\n第二段" {
		t.Fatalf("text = %q", text)
	}
	if len(images) != 2 || images[0] != "https://img.example.com/a.png" || images[1] != `https://img.example.com/b.png?x=1&y=2\` {
		t.Fatalf("images = %#v", images)
	}
	ctx := heyboxContext(link, text)
	for _, want := range []string{"[小黑盒] 测试帖子", "作者：测试用户", "浏览 10 · 赞 5 · 评论 3", "第一段 内容"} {
		if !strings.Contains(ctx, want) {
			t.Errorf("context missing %q:\n%s", want, ctx)
		}
	}
}

func TestHeyboxBodyImageSegments(t *testing.T) {
	text, images := heyboxBody(`[{"type":"text","text":"前言"},{"type":"img","url":"https://img.example.com/1.png"}]`)
	if text != "前言" || len(images) != 1 || images[0] != "https://img.example.com/1.png" {
		t.Fatalf("text=%q images=%#v", text, images)
	}
}

func TestWeiboAndHeyboxResourceKeys(t *testing.T) {
	if got := resolverResourceKeyFromURL("weibo", "https://weibo.com/7777777/P5kWdcfDe"); got != "weibo:P5kWdcfDe" {
		t.Fatalf("weibo key = %q", got)
	}
	if got := resolverResourceKeyFromURL("heybox", "https://www.xiaoheihe.cn/app/bbs/link/abc123"); got != "heybox:abc123" {
		t.Fatalf("heybox key = %q", got)
	}
}

func TestHeyboxContextOmitsZeroClicks(t *testing.T) {
	var link heyboxLink
	link.Title = "Claude被曝破解RSA-2048"
	link.User.Username = "Honglizi"
	link.Click = 0
	link.LikeNum = 101
	link.CommentNum = 62
	got := heyboxContext(link, "正文内容")
	if strings.Contains(got, "浏览 0") {
		t.Fatalf("zero click count should be omitted:\n%s", got)
	}
	if !strings.Contains(got, "赞 101 · 评论 62") {
		t.Fatalf("missing like/comment stats:\n%s", got)
	}
}

func TestHeyboxAndWeiboKnownResolverRoutingAndLogs(t *testing.T) {
	shareURL := "https://api.xiaoheihe.cn/v3/bbs/app/api/web/share?h_camp=link&h_session_id=testSessionToken1&h_src=YXBwX3NoYXJl&link_id=abc123def456&new_post_share_style_v2=1"
	postURL := "https://www.xiaoheihe.cn/app/bbs/link/abc123def456?h_camp=link&h_src=YXBwX3NoYXJl"
	gameURL := "https://www.xiaoheihe.cn/app/topic/game/pc/12345"
	weiboPost := "https://m.weibo.cn/detail/5234367615996775"
	weiboArticle := "https://weibo.com/ttarticle/p/show?id=2309404962180771742222"

	for _, valid := range []string{shareURL, postURL, weiboPost} {
		if !isKnownResolverPlatformURL(valid) {
			t.Fatalf("expected known resolver URL: %s", valid)
		}
	}
	for _, nonPost := range []string{gameURL, weiboArticle} {
		if isKnownResolverPlatformURL(nonPost) {
			t.Fatalf("non-post URL must stay on generic/browser path: %s", nonPost)
		}
	}

	// 同一篇小黑盒帖子的 api 分享地址与网页地址去重为同一条。
	if got := dedupeURLs([]string{shareURL, postURL}); len(got) != 1 {
		t.Fatalf("dedupeURLs = %#v, want 1", got)
	}

	// 运行日志保留规范帖子地址并去掉 h_session_id。
	const wantCanonical = "https://www.xiaoheihe.cn/app/bbs/link/abc123def456"
	if got := resolverLogURL(shareURL); got != wantCanonical {
		t.Fatalf("resolverLogURL = %q, want %q", got, wantCanonical)
	}
	if got := sanitizeBrowserRenderLogURL(shareURL); got != wantCanonical {
		t.Fatalf("sanitizeBrowserRenderLogURL = %q, want %q", got, wantCanonical)
	}
	if got := resolverLogURL("https://www.youtube.com/watch?v=dQw4w9WgXcQ&si=secret"); got != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" {
		t.Fatalf("youtube resolverLogURL = %q", got)
	}

	// QQ 分享卡片与普通链接都能直接触发链接解析，且启用解析时内置浏览器不再重复渲染同一条小黑盒链接。
	manager := enableResolverForTest(NewDefaultPluginManager())
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, manager, nil, nil, nil, nil)
	cardEvent := MessageEvent{
		Kind:       EventKindGroup,
		GroupID:    "20001",
		UserID:     "10001",
		RawMessage: `[CQ:json,data={"meta":{"news":{"jumpUrl":"https://api.xiaoheihe.cn/v3/bbs/app/api/web/share?h_camp=link&amp;h_session_id=testSessionToken2&amp;link_id=abc123def456","tag":"小黑盒"}}}]`,
	}
	if !runtime.shouldHandleResolver(cardEvent, "[卡片·小黑盒] 示例音箱预售") {
		t.Fatal("QQ Xiaoheihe share card should trigger resolver")
	}

	rendered := 0
	browser := runtime.builtInBrowserRenderer(cardEvent)
	browser.renderer = agent.PageRendererFunc(func(_ context.Context, _ string) (agent.RenderedPage, error) {
		rendered++
		return agent.RenderedPage{Sandboxed: true}, nil
	})
	if resp, err := browser.Handle(context.Background(), PluginRequest{
		Text:  shareURL + "\n\n然然 锐评一下",
		Event: MessageEvent{Kind: EventKindGroup, GroupID: "20001", RawMessage: shareURL},
	}); err != nil || resp != nil || rendered != 0 {
		t.Fatalf("enabled resolver URL should not also trigger browser_render: rendered=%d resp=%#v err=%v", rendered, resp, err)
	}

	// 关掉媒体下载时链接解析不接手，平台仍启用，内置浏览器照常接手并脱敏日志地址。
	noMedia := enableResolverForTest(NewDefaultPluginManager())
	if _, err := noMedia.UpdateSettings(resolverPluginID, map[string]any{resolverSettingDownloadMedia: false}); err != nil {
		t.Fatal(err)
	}
	disabledRuntime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, noMedia, nil, nil, nil, nil)
	logs := &captureAppLogs{}
	browserWhenDisabled := disabledRuntime.builtInBrowserRenderer(cardEvent)
	browserWhenDisabled.renderer = agent.PageRendererFunc(func(_ context.Context, raw string) (agent.RenderedPage, error) {
		rendered++
		return agent.RenderedPage{RequestedURL: raw, URL: wantCanonical, Title: "测试", Sandboxed: true, Stable: true}, nil
	})
	if resp, err := browserWhenDisabled.Handle(context.Background(), PluginRequest{
		Text:    shareURL,
		Event:   MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", RawMessage: shareURL},
		AppLogs: logs,
	}); err != nil || resp == nil || rendered != 1 {
		t.Fatalf("resolver without media download should fall back to browser_render: rendered=%d resp=%#v err=%v", rendered, resp, err)
	}
	entries := logs.entriesSnapshot()
	if len(entries) != 1 || entries[0].Target != wantCanonical || strings.Contains(entries[0].Target, "h_session_id") {
		t.Fatalf("browser_render log target was not canonicalized: %#v", entries)
	}
}

// TestWeiboPlainTextParsesHTML 覆盖按标签正则抠文本时会出错的写法：alt 里带另一种引号、
// 属性值里有 >、实体和 <script>。
func TestWeiboPlainTextParsesHTML(t *testing.T) {
	raw := `第一行<br />第二行 <img alt="[it's ok]" src="a.png"> <a href="/n?a=1&gt;2" data-x="a>b">@某人</a>` +
		`<script>var leak = 1</script>&lt;不是标签&gt;&#8203;<BR>末行`
	want := "第一行\n第二行 [it's ok] @某人<不是标签>\n末行"
	if got := weiboPlainText(raw); got != want {
		t.Fatalf("weiboPlainText = %q, want %q", got, want)
	}
}

// TestHeyboxBodyParsesImageAttributes 覆盖单引号、换行分隔的属性和只有占位 src 的图片。
func TestHeyboxBodyParsesImageAttributes(t *testing.T) {
	segment := `<div><img src='placeholder.png'
		data-actualsrc='https://img.example.com/a.png?x=1&amp;y=2'></div><div>正文&nbsp;一</div><p><img src="only-placeholder.png">正文二</p>`
	encoded, err := json.Marshal([]map[string]string{{"type": "html", "text": segment}})
	if err != nil {
		t.Fatal(err)
	}
	text, images := heyboxBody(string(encoded))
	if text != "正文 一\n正文二" {
		t.Fatalf("text = %q", text)
	}
	if len(images) != 1 || images[0] != `https://img.example.com/a.png?x=1&y=2\` {
		t.Fatalf("images = %#v", images)
	}
}
