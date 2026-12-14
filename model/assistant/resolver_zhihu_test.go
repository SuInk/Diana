// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const zhihuTestCookie = `_xsrf=x; d_c0=AbCdEf123=|1700000000; z_c0=2|1:0|10:1700000000|4:z_c0|token`

func TestParseZhihuURL(t *testing.T) {
	cases := []struct {
		raw  string
		kind zhihuTargetKind
		id   string
	}{
		{"https://www.zhihu.com/question/123/answer/456?utm_psn=1&share_code=x", zhihuTargetAnswer, "456"},
		{"https://zhihu.com/answer/456", zhihuTargetAnswer, "456"},
		{"https://m.zhihu.com/question/123", zhihuTargetQuestion, "123"},
		{"https://www.zhihu.com/question/123/", zhihuTargetQuestion, "123"},
		{"https://zhuanlan.zhihu.com/p/2051627750994229178", zhihuTargetArticle, "2051627750994229178"},
		{"https://www.zhihu.com/p/789", zhihuTargetArticle, "789"},
		{"https://www.zhihu.com/pin/42", zhihuTargetPin, "42"},
	}
	for _, tc := range cases {
		target, ok := parseZhihuURL(tc.raw)
		if !ok || target.Kind != tc.kind || target.ID != tc.id {
			t.Errorf("parseZhihuURL(%q) = %+v, %v; want kind %d id %s", tc.raw, target, ok, tc.kind, tc.id)
		}
	}
	for _, raw := range []string{
		"https://www.zhihu.com/people/someone",
		"https://zhuanlan.zhihu.com/c_123",
		"https://link.zhihu.com/?target=https%3A//example.com",
		"https://www.zhihu.com/question/123/log",
		"https://evilzhihu.com/question/123",
		"https://www.zhihu.com/topic/19550225/hot",
	} {
		if _, ok := parseZhihuURL(raw); ok {
			t.Errorf("parseZhihuURL(%q) should not match", raw)
		}
	}
}

func TestZhihuMarkdown(t *testing.T) {
	got := zhihuMarkdown(`<p>第一段&amp;<b>加粗</b><i>斜体</i>，见<a href="https://link.zhihu.com/?target=https%3A//example.com/a%3Fb%3D1" class=" wrap external">外链</a>和<a class="member_mention" href="//www.zhihu.com/people/abc">@某人</a></p>` +
		`<figure><noscript><img src="https://pic1.zhimg.com/dup.jpg"/></noscript><img src="data:image/svg+xml;utf8,x" data-actualsrc="//pic2.zhimg.com/v2-a_720w.jpg" data-original="https://pic2.zhimg.com/v2-a_r.jpg"/><figcaption>图注</figcaption></figure>` +
		`<p></p><h2>小标题</h2><p>公式 <img eeimg="1" src="//www.zhihu.com/equation?tex=x%5E2" alt="x^2"/> 结束<br/>换行</p>` +
		`<ul><li>一</li><li>二</li></ul><ol><li>甲</li><li>乙</li></ol><blockquote>引用一<br/>引用二</blockquote>` +
		"<div class=\"highlight\"><pre><code class=\"language-go\">fmt.Println(1)\n</code></pre></div><hr/>" +
		`<table><tbody><tr><th>列1</th><th>列2</th></tr><tr><td>a|b</td><td>c</td></tr></tbody></table>` +
		`<p>甲段<br/><br/>乙段<br/> <br/>丙段<br/></p>`)
	want := strings.Join([]string{
		"第一段&**加粗***斜体*，见[外链](https://example.com/a?b=1)和[@某人](https://www.zhihu.com/people/abc)",
		"![图注](https://pic2.zhimg.com/v2-a_r.jpg)",
		"## 小标题",
		"公式 $x^2$ 结束  \n换行",
		"- 一\n- 二",
		"1. 甲\n2. 乙",
		"> 引用一  \n> 引用二",
	}, "\n\n")
	want += "\n\n```go\nfmt.Println(1)\n```\n\n---\n\n| 列1 | 列2 |\n| --- | --- |\n| a\\|b | c |\n\n甲段\n\n乙段\n\n丙段"
	if got != want {
		t.Fatalf("zhihuMarkdown =\n%s\n\nwant\n%s", got, want)
	}
}

func TestZhihuFileName(t *testing.T) {
	post := zhihuPost{Label: "知乎回答", Title: `如何看待 a/b:c*"d"?` + strings.Repeat("长", 80)}
	name := zhihuFileName(post, zhihuTarget{Kind: zhihuTargetAnswer, ID: "1"})
	if strings.ContainsAny(name, `/\:*?"<>|`) || !strings.HasSuffix(name, ".md") || len([]rune(name)) != zhihuFileNameMaxRunes+3 {
		t.Fatalf("file name = %q", name)
	}
	if got := zhihuFileName(zhihuPost{Label: "知乎想法", Title: "某人"}, zhihuTarget{Kind: zhihuTargetPin, ID: "42"}); got != "知乎想法-42.md" {
		t.Fatalf("pin file name = %q", got)
	}
}

// newZhihuTestResolver 把知乎请求转到桩服务器，并核对每个请求都带着覆盖实际 path 的签名。
func newZhihuTestResolver(t *testing.T, routes map[string]func(w http.ResponseWriter)) (*ResolverPlugin, *[]string) {
	t.Helper()
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		if r.Header.Get("X-Test-Host") != "www.zhihu.com" || r.Header.Get("Cookie") != zhihuTestCookie || r.Header.Get("x-zse-93") != zhihuZse93 {
			t.Errorf("unexpected headers for %s: %v", r.URL, r.Header)
		}
		sum := md5.Sum([]byte(zhihuZse93 + "+" + r.URL.RequestURI() + "+" + "AbCdEf123=|1700000000"))
		if got := openZhihuSign(t, r.Header.Get("x-zse-96")); got != hex.EncodeToString(sum[:])[14:] {
			t.Errorf("signature for %s does not cover the request path", r.URL.RequestURI())
		}
		route, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":4041,"message":"资源不存在"}}`))
			return
		}
		route(w)
	}))
	t.Cleanup(server.Close)
	target, _ := url.Parse(server.URL)
	plugin := NewResolverPlugin(nil)
	plugin.zhihuHTTPClient = &http.Client{Transport: hostRewriteTransport{target: target}}
	return plugin, &seen
}

func zhihuJSON(body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func zhihuCtx(cookie string) context.Context {
	return withResolverCredentials(context.Background(), resolverCredentials{ZhihuCookie: cookie})
}

func TestResolveZhihuAnswerSendsSummaryAndMarkdownFile(t *testing.T) {
	long := strings.Repeat("长", 5000)
	raw := "https://www.zhihu.com/question/123/answer/456"
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/answers/456": zhihuJSON(`{"id":456,"content":"<p>先说<b>结论</b>。</p><figure><img src=\"https://pic1.zhimg.com/v2-x_720w.jpg\" data-original=\"https://pic1.zhimg.com/v2-x_r.jpg\"/></figure><p>` + long + `</p>","voteup_count":1200,"comment_count":35,
			"author":{"name":"答主"},"question":{"id":123,"title":"如何看待抖音上的抓间谍热潮？"}}`),
	})
	result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, raw, 9)
	if !result.Handled || len(result.ForwardMessages) != 1 || len(result.Files) != 1 {
		t.Fatalf("result = %+v", result)
	}
	display := result.ForwardMessages[0].Text
	if !strings.HasPrefix(display, "[知乎回答] 如何看待抖音上的抓间谍热潮？\n作者：答主 · 赞同 1200 · 评论 35\n先说结论。") ||
		!strings.HasSuffix(display, "\n全文较长，已排版成文件 如何看待抖音上的抓间谍热潮？.md") || len([]rune(display)) > 320 {
		t.Fatalf("display = %q", display)
	}
	file := result.Files[0]
	wantDoc := "# 如何看待抖音上的抓间谍热潮？\n\n> 知乎回答 · 作者：答主 · 赞同 1200 · 评论 35\n>\n> 原文：<" + raw + ">\n\n" +
		"先说**结论**。\n\n![](https://pic1.zhimg.com/v2-x_r.jpg)\n\n" + long + "\n"
	if file.Name != "如何看待抖音上的抓间谍热潮？.md" || string(file.Data) != wantDoc {
		t.Fatalf("file %q =\n%.300s", file.Name, file.Data)
	}
	if !strings.Contains(result.Context, "正文：先说结论。\n"+strings.Repeat("长", 10)) {
		t.Errorf("context = %.200s", result.Context)
	}
	if len(result.ImageURLs) != 0 || len(result.ResourceKeys) != 1 || result.ResourceKeys[0] != "zhihu:answer:456" {
		t.Errorf("images = %v keys = %v", result.ImageURLs, result.ResourceKeys)
	}
}

func TestResolveZhihuShortAnswerIsSentInline(t *testing.T) {
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/answers/7": zhihuJSON(`{"content":"<p>短回答</p><figure><img data-original=\"https://pic1.zhimg.com/a_r.jpg\"/></figure><figure><img src=\"https://pic1.zhimg.com/b.jpg\"/></figure><p><img eeimg=\"1\" alt=\"x\" src=\"//www.zhihu.com/equation?tex=x\"/></p>",
			"voteup_count":2,"author":{"name":"答主"},"question":{"title":"问题"}}`),
	})
	raw := "https://www.zhihu.com/answer/7"
	result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, raw, 1)
	if result.Context != "[知乎回答] 问题\n作者：答主 · 赞同 2\n短回答\nx" || len(result.Files) != 0 || len(result.ForwardMessages) != 2 ||
		result.ForwardMessages[0].Text != result.Context || len(result.ForwardMessages[1].ImageURLs) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if len(result.ImageURLs) != 1 || result.ImageURLs[0] != "https://pic1.zhimg.com/a_r.jpg" {
		t.Fatalf("images should follow order and the limit: %v", result.ImageURLs)
	}
	textOnly := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{Settings: SettingValues{resolverSettingDownloadMedia: false}}, raw, 9)
	if len(textOnly.ImageURLs) != 0 || textOnly.Context != result.Context || len(textOnly.ForwardMessages) != 1 {
		t.Fatalf("text only = %+v", textOnly)
	}
}

// 问题页按段发：问题本身一条，每个回答各一条；发不下的那个回答单独出文件。
func TestResolveZhihuQuestionSendsEachAnswerSeparately(t *testing.T) {
	long := strings.Repeat("长", resolverMessageMaxRunes)
	plugin, seen := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/questions/123": zhihuJSON(`{"title":"如何看待抖音上的抓间谍热潮？","detail":"<p>最近刷到很多。</p>","answer_count":88,"follower_count":500,"visit_count":100000}`),
		"/api/v4/questions/123/answers": zhihuJSON(`{"data":[{"id":1,"content":"<p>第一个回答</p><figure><noscript><img src=\"https://pic1.zhimg.com/a_720w.jpg\"/></noscript><img data-original=\"https://pic1.zhimg.com/a_r.jpg\"/></figure>","voteup_count":10,"comment_count":2,"author":{"name":"甲"}},
			{"id":2,"content":"<p>第二个回答</p><p>` + long + `</p>","voteup_count":5,"author":{"name":"乙"}},
			{"id":3,"excerpt":"","author":{"name":"空"}},
			{"id":4,"excerpt":"第三个回答摘要","voteup_count":1,"author":{"name":"丙"}}]}`),
	})
	result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, "https://www.zhihu.com/question/123", 9)
	var texts []string
	for _, message := range result.ForwardMessages {
		if message.Text != "" {
			texts = append(texts, message.Text)
		}
	}
	want := []string{
		"[知乎问题] 如何看待抖音上的抓间谍热潮？\n回答 88 · 关注 500 · 浏览 100000\n问题描述：最近刷到很多。",
		"[知乎回答] 如何看待抖音上的抓间谍热潮？\n第 1 个回答（共 88 个） · 作者：甲 · 赞同 10 · 评论 2\n第一个回答",
		"",
		"[知乎回答] 如何看待抖音上的抓间谍热潮？\n第 3 个回答（共 88 个） · 作者：丙 · 赞同 1\n第三个回答摘要",
	}
	if len(texts) != 4 || texts[0] != want[0] || texts[1] != want[1] || texts[3] != want[3] {
		t.Fatalf("messages =\n%s", strings.Join(texts, "\n----\n"))
	}
	if !strings.HasPrefix(texts[2], "[知乎回答] 如何看待抖音上的抓间谍热潮？\n第 2 个回答（共 88 个） · 作者：乙 · 赞同 5\n第二个回答") ||
		!strings.HasSuffix(texts[2], "全文较长，已排版成文件 如何看待抖音上的抓间谍热潮？-回答2.md") {
		t.Fatalf("long answer message = %q", texts[2])
	}
	if len(result.ForwardMessages) != 5 || len(result.ForwardMessages[2].ImageURLs) != 1 || len(result.ImageURLs) != 1 {
		t.Fatalf("the first answer's image should follow it: %+v", result.ForwardMessages)
	}
	if len(result.Files) != 1 || result.Files[0].Name != "如何看待抖音上的抓间谍热潮？-回答2.md" {
		t.Fatalf("only the long answer gets a file: %+v", result.Files)
	}
	doc := string(result.Files[0].Data)
	if !strings.HasPrefix(doc, "# 如何看待抖音上的抓间谍热潮？\n\n> 知乎回答 · 第 2 个回答（共 88 个） · 作者：乙 · 赞同 5\n>\n> 原文：<https://www.zhihu.com/question/123/answer/2>\n\n第二个回答") {
		t.Errorf("document =\n%.300s", doc)
	}
	for _, part := range []string{want[0], want[1], want[3], "全文较长，已排版成文件 如何看待抖音上的抓间谍热潮？-回答2.md\n正文：第二个回答"} {
		if !strings.Contains(result.Context, part) {
			t.Errorf("context missing %q", part)
		}
	}
	if len(*seen) != 2 {
		t.Errorf("requests = %v", *seen)
	}
}

func TestResolveZhihuQuestionSurvivesAnswerFailure(t *testing.T) {
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/questions/123": zhihuJSON(`{"title":"问题标题","answer_count":0}`),
	})
	result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, "https://www.zhihu.com/question/123", 9)
	if !result.Handled || result.Context != "[知乎问题] 问题标题" || len(result.Files) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestResolveZhihuArticleAndPin(t *testing.T) {
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/articles/789": zhihuJSON(`{"title":"专栏标题","content":"<p>专栏正文</p>","voteup_count":3,"author":{"name":"作者甲"}}`),
		"/api/v4/pins/42": zhihuJSON(`{"author":{"name":"想法作者"},"like_count":7,"content":[{"type":"text","content":"今天天气不错<br>出门走走"},
			{"type":"image","url":"https://pic.zhimg.com/a.jpg"},{"type":"link","title":"外链标题","url":"https://example.com"}]}`),
	})
	article := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, "https://zhuanlan.zhihu.com/p/789", 9)
	if article.Context != "[知乎专栏] 专栏标题\n作者：作者甲 · 赞同 3\n专栏正文" || len(article.Files) != 0 || len(article.ForwardMessages) != 1 {
		t.Errorf("short article should be sent inline: %+v", article)
	}
	pin := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, "https://www.zhihu.com/pin/42", 9)
	if pin.Context != "[知乎想法]\n作者：想法作者 · 赞 7\n今天天气不错\n出门走走\n[图片]\n链接：外链标题" ||
		len(pin.ImageURLs) != 1 || pin.ImageURLs[0] != "https://pic.zhimg.com/a.jpg" || len(pin.Files) != 0 {
		t.Errorf("pin = %+v", pin)
	}
	var rawPin zhihuPin
	if err := json.Unmarshal([]byte(`{"author":{"name":"想法作者"},"like_count":7,"content":[{"type":"text","content":"今天天气不错<br>出门走走"},
		{"type":"image","url":"https://pic.zhimg.com/a.jpg"},{"type":"link","title":"外链标题","url":"https://example.com"}]}`), &rawPin); err != nil {
		t.Fatal(err)
	}
	pinPost := zhihuPinPost(rawPin)
	wantPin := "# 知乎想法 · 想法作者\n\n> 知乎想法 · 作者：想法作者 · 赞 7\n>\n> 原文：<https://www.zhihu.com/pin/42>\n\n" +
		"今天天气不错  \n出门走走\n\n![](https://pic.zhimg.com/a.jpg)\n\n[外链标题](https://example.com)\n"
	if name, doc := zhihuFileName(pinPost, zhihuTarget{Kind: zhihuTargetPin, ID: "42"}), zhihuDocument(pinPost, "https://www.zhihu.com/pin/42"); name != "知乎想法-42.md" || doc != wantPin {
		t.Errorf("pin file %q =\n%s", name, doc)
	}
}

// 没配 Cookie 或接口失败都交回通用流程，不把失败备注发进群。
func TestResolveZhihuFallsBackWithoutUsableCookie(t *testing.T) {
	plugin, seen := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/answers/456": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"need_login":true,"code":40353,"message":"请您登录后查看更多专业优质内容。"}}`))
		},
	})
	raw := "https://www.zhihu.com/question/123/answer/456"
	if result := plugin.resolveZhihuText(zhihuCtx(""), PluginRequest{}, raw, 9); result.Handled {
		t.Fatalf("no cookie should fall back, got %+v", result)
	}
	if result := plugin.resolveZhihuText(zhihuCtx("z_c0=only"), PluginRequest{}, raw, 9); result.Handled {
		t.Fatalf("cookie without d_c0 should fall back, got %+v", result)
	}
	if len(*seen) != 0 {
		t.Fatalf("unusable cookies should not hit the API: %v", *seen)
	}
	if result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, raw, 9); result.Handled {
		t.Fatalf("login failure should fall back, got %+v", result)
	}
	if result := plugin.resolveZhihuText(zhihuCtx(zhihuTestCookie), PluginRequest{}, "https://www.zhihu.com/people/x", 9); result.Handled {
		t.Fatalf("profile pages are not parsed, got %+v", result)
	}
}

func TestZhihuFailureReason(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{403, `{"error":{"code":40352,"need_login":true}}`, "anticrawl"},
		{403, `{"error":{"code":40353,"need_login":true}}`, "login"},
		{403, `{"error":{"code":10003}}`, "sign"},
		{404, `{"error":{"code":4041}}`, "not_found"},
		{401, `not json`, "login"},
		{500, ``, "error"},
	}
	for _, tc := range cases {
		if got := zhihuFailureReason(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("zhihuFailureReason(%d, %s) = %s, want %s", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestZhihuCookieCredentialCheck(t *testing.T) {
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/me": zhihuJSON(`{"name":"知乎用户"}`),
	})
	check := credentialByKey(t, plugin.TestCredentialsForKey(context.Background(), SettingValues{resolverSettingZhihuCookie: zhihuTestCookie}, resolverSettingZhihuCookie), resolverSettingZhihuCookie)
	if check.State != CredentialValid || check.Account != "知乎用户" {
		t.Fatalf("check = %+v", check)
	}
	check = credentialByKey(t, plugin.TestCredentialsForKey(context.Background(), SettingValues{resolverSettingZhihuCookie: "d_c0=x"}, resolverSettingZhihuCookie), resolverSettingZhihuCookie)
	if check.State != CredentialInvalid || !strings.Contains(check.Message, "z_c0") {
		t.Fatalf("missing z_c0 check = %+v", check)
	}
	check = credentialByKey(t, plugin.TestCredentialsForKey(context.Background(), SettingValues{}, resolverSettingZhihuCookie), resolverSettingZhihuCookie)
	if check.State != CredentialUnconfigured {
		t.Fatalf("unconfigured check = %+v", check)
	}

	expired, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/me": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":100,"message":"请求需要登录"}}`))
		},
	})
	check = credentialByKey(t, expired.TestCredentialsForKey(context.Background(), SettingValues{resolverSettingZhihuCookie: zhihuTestCookie}, resolverSettingZhihuCookie), resolverSettingZhihuCookie)
	if check.State != CredentialInvalid {
		t.Fatalf("expired check = %+v", check)
	}
}

func TestResolverTextFitsOneMessage(t *testing.T) {
	cjk := strings.Repeat("字", resolverMessageMaxRunes)
	if !resolverTextFitsOneMessage(PlatformOneBotV11, cjk) || resolverTextFitsOneMessage(PlatformOneBotV11, cjk+"字") {
		t.Fatal("OneBot limit should be resolverMessageMaxRunes runes")
	}
	// Telegram 按 UTF-16 码元算：4096 个汉字发得下，2049 个 emoji（4098 码元）发不下。
	if !resolverTextFitsOneMessage(PlatformTelegram, strings.Repeat("字", telegramTextLimit)) || resolverTextFitsOneMessage(PlatformTelegram, strings.Repeat("😀", 2049)) {
		t.Fatal("Telegram limit should count UTF-16 code units")
	}
}

func TestZhihuShareTriggersGroupDelivery(t *testing.T) {
	plugin, _ := newZhihuTestResolver(t, map[string]func(http.ResponseWriter){
		"/api/v4/answers/456": zhihuJSON(`{"id":456,"content":"<p>回答正文</p>","question":{"title":"示例问题"}}`),
	})
	manager := enableResolverForTest(NewPluginManager(plugin))
	channel := resolverForwardChannel()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, manager, nil, nil, nil, nil)
	event := MessageEvent{
		Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "20001", UserID: "10001",
		SelfID: "42", MessageID: "share-1", SenderLevel: 20,
		RawMessage: "示例问题 - 答主的回答 - 知乎\nhttps://www.zhihu.com/question/123/answer/456",
	}
	if runtime.shouldHandleResolver(event, event.RawMessage) {
		t.Fatal("没有 Cookie 时应保留原来的网页读取流程")
	}
	if _, err := manager.UpdateSettings(resolverPluginID, map[string]any{
		resolverSettingZhihuCookie: zhihuTestCookie, resolverSettingFollowUpComment: false,
		resolverSettingPlatformLevelRules: []any{map[string]any{"platform": "zhihu", "minimum_level": 20, "unknown_policy": LevelUnknownDeny, "enabled": true}},
	}); err != nil {
		t.Fatal(err)
	}
	if !runtime.shouldHandleResolver(event, event.RawMessage) {
		t.Fatal("带分享标题的知乎回答没有触发独立投递")
	}
	reply, err := runtime.replyTo(context.Background(), event, event.RawMessage)
	if err != nil || !strings.Contains(reply, "回答正文") || countRecordingCalls(channel, "send_group_forward_msg") != 1 {
		t.Fatalf("reply=%q err=%v calls=%v", reply, err, channel.calls)
	}
	event.SenderLevel = 19
	if !runtime.resolverBlockedByPlatformLevelRule(context.Background(), event, event.RawMessage) {
		t.Fatal("低于知乎群等级要求时不能绕过限制回退到聊天")
	}
}

func TestZhihuStandaloneRouting(t *testing.T) {
	manager := resolverManager(t)
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, manager, nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001"}
	set := func(platforms []any, fetchTitle bool) {
		t.Helper()
		if _, err := manager.UpdateSettings(resolverPluginID, map[string]any{
			resolverSettingZhihuCookie: zhihuTestCookie, resolverSettingEnabledPlatforms: platforms,
			resolverSettingDownloadMedia: false, resolverSettingFetchTitle: fetchTitle,
		}); err != nil {
			t.Fatal(err)
		}
	}
	set([]any{"zhihu"}, true)
	for _, raw := range []string{"https://www.zhihu.com/question/1", "https://zhuanlan.zhihu.com/p/2", "https://www.zhihu.com/pin/3"} {
		if !runtime.shouldHandleResolver(event, raw) {
			t.Errorf("应触发知乎正文解析 %s", raw)
		}
	}
	for _, raw := range []string{"https://www.zhihu.com/people/demo", "https://www.zhihu.com/topic/1", "https://github.com/example/repo"} {
		if runtime.shouldHandleResolver(event, raw) {
			t.Errorf("不应独立投递 %s", raw)
		}
	}
	const answer = "https://www.zhihu.com/answer/456"
	set([]any{"zhihu"}, false)
	if runtime.shouldHandleResolver(event, answer) {
		t.Fatal("关闭媒体和标题抓取后不应触发")
	}
	set([]any{"bilibili"}, true)
	if runtime.shouldHandleResolver(event, answer) {
		t.Fatal("停用知乎后不应触发")
	}
}
