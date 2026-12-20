// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

type mutableFeed struct {
	mu   sync.Mutex
	body string
	hits int
}

func (f *mutableFeed) serve(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits++
	w.Header().Set("Content-Type", "application/rss+xml")
	_, _ = w.Write([]byte(f.body))
}

func (f *mutableFeed) set(body string) {
	f.mu.Lock()
	f.body = body
	f.mu.Unlock()
}

func rssTestBody(items ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Tibo updates</title>` + strings.Join(items, "") + `</channel></rss>`
}

func rssTestItem(id, title, content, published string) string {
	return fmt.Sprintf(`<item><guid>%s</guid><title>%s</title><description>%s</description><link>https://x.com/tibo/status/%s</link><pubDate>%s</pubDate></item>`, id, title, content, id, published)
}

func TestParseRSSAndAtom(t *testing.T) {
	rss, err := parseRSSOrAtom([]byte(rssTestBody(
		rssTestItem("2", "Reset &amp; ready", "<b>quota restored</b>", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("1", "Earlier", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	)))
	if err != nil {
		t.Fatal(err)
	}
	if rss.Title != "Tibo updates" || len(rss.Items) != 2 || rss.Items[0].ID != "2" || rss.Items[0].Content != "quota restored" {
		t.Fatalf("rss=%#v", rss)
	}
	atom := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><title>News</title><entry><id>a1</id><title>Hello</title><content>Body</content><published>2026-08-14T03:00:00Z</published><link rel="alternate" href="https://example.com/a1"/></entry></feed>`
	parsed, err := parseRSSOrAtom([]byte(atom))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Title != "News" || len(parsed.Items) != 1 || parsed.Items[0].Link != "https://example.com/a1" {
		t.Fatalf("atom=%#v", parsed)
	}
}

// TestParseFeedFormatsHandledByGofeed 覆盖手写解析不认的写法：RSS 1.0（rdf）与 dc
// 扩展、content:encoded 优先于 description、非 RFC 日期、GBK 编码声明、Atom 链接不写 rel。
func TestParseFeedFormatsHandledByGofeed(t *testing.T) {
	rdf := `<?xml version="1.0"?><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/">` +
		`<channel rdf:about="https://example.com/"><title>RDF 源</title></channel>` +
		`<item rdf:about="https://example.com/1"><title>第一条</title><link>https://example.com/1</link><description>摘要</description><content:encoded><![CDATA[<p>全文</p>]]></content:encoded><dc:creator>作者甲</dc:creator><dc:date>2026-08-14T03:00:00Z</dc:date></item></rdf:RDF>`
	feed, err := parseRSSOrAtom([]byte(rdf))
	if err != nil {
		t.Fatal(err)
	}
	if feed.Title != "RDF 源" || len(feed.Items) != 1 {
		t.Fatalf("rdf=%#v", feed)
	}
	item := feed.Items[0]
	if item.ID != "https://example.com/1" || item.Content != "全文" || item.Author != "作者甲" || !item.PublishedAt.Equal(time.Date(2026, 8, 14, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("rdf item=%#v", item)
	}

	gbk, err := simplifiedchinese.GBK.NewEncoder().String(`<?xml version="1.0" encoding="GBK"?><rss version="2.0"><channel><title>中文源</title><item><title>标题</title><guid>g1</guid><pubDate>2026-08-14 10:00:00</pubDate></item></channel></rss>`)
	if err != nil {
		t.Fatal(err)
	}
	feed, err = parseRSSOrAtom([]byte(gbk))
	if err != nil {
		t.Fatal(err)
	}
	if feed.Title != "中文源" || len(feed.Items) != 1 || feed.Items[0].Title != "标题" || feed.Items[0].PublishedAt.IsZero() {
		t.Fatalf("gbk=%#v", feed)
	}

	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><title>A</title><author><name>源作者</name></author><entry><id>e1</id><title>T</title><summary>S</summary><updated>2026-08-14T03:00:00Z</updated><link href="https://example.com/e1"/></entry></feed>`
	feed, err = parseRSSOrAtom([]byte(atom))
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 1 || feed.Items[0].Link != "https://example.com/e1" || feed.Items[0].Author != "源作者" || feed.Items[0].Content != "S" || feed.Items[0].PublishedAt.IsZero() {
		t.Fatalf("atom=%#v", feed)
	}

	if _, err := parseRSSOrAtom([]byte(`<html><body>login</body></html>`)); err == nil {
		t.Fatal("html page parsed as feed")
	}
}

func TestRSSWatchBaselineAndChangeOrdering(t *testing.T) {
	feed := &mutableFeed{body: rssTestBody(rssTestItem("1", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	plugin := NewRSSWatchPlugin(server.Client())
	baseline, _, err := plugin.snapshot(context.Background(), server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	feed.set(rssTestBody(
		rssTestItem("3", "Newest", "reset", "Fri, 14 Aug 2026 12:00:00 +0800"),
		rssTestItem("2", "Second", "pending", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("1", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	))
	change, err := plugin.check(context.Background(), server.URL, baseline.ItemID, baseline.PublishedAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change.Snapshot.ItemID != "3" || len(change.Items) != 2 || change.Items[0].ID != "2" || change.Items[1].ID != "3" {
		t.Fatalf("change=%#v", change)
	}
}

func TestRuntimeCreatesRSSWatchWithCurrentFeedAsBaseline(t *testing.T) {
	feed := &mutableFeed{body: rssTestBody(rssTestItem("base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, nil)
	item, err := runtime.CreateRSSWatch(context.Background(), RSSWatchCreateInput{FeedURL: server.URL, JudgePrompt: "只在重置额度时通知", UserID: "owner", OwnerID: "owner", Interval: 15 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if item.Kind != ReminderKindRSSWatch || item.LastFeedItemID != "base" || len(store.items) != 1 || !item.TriggerAt.After(time.Now()) {
		t.Fatalf("item=%#v stored=%#v", item, store.items)
	}
}

func TestRuntimeRSSWatchStaysSilentWhenJudgeRejects(t *testing.T) {
	feed := &mutableFeed{body: rssTestBody(
		rssTestItem("new", "General update", "nothing about quota", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	)}
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	store := &stubReminderStore{items: []Reminder{{ID: "rss-1", Kind: ReminderKindRSSWatch, OwnerID: "owner", UserID: "owner", FeedURL: server.URL, FeedSource: "twitter", FeedHandle: "tibo", FeedJudgePrompt: "只在重置额度时通知", LastFeedItemID: "base", LastFeedPublishedAt: time.Date(2026, 8, 14, 2, 0, 0, 0, time.UTC), TriggerAt: time.Now().Add(-time.Second), IntervalSeconds: 900}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{`{"notify":false,"reply":""}`}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	if len(channel.sent) != 0 || len(provider.requestsSnapshot()) != 1 || store.items[0].LastFeedItemID != "new" || store.items[0].ConsecutiveFailures != 0 {
		t.Fatalf("sent=%#v requests=%d item=%#v", channel.sent, len(provider.requestsSnapshot()), store.items[0])
	}
}

func TestRuntimeRSSWatchNotifiesAndRetriesPendingReply(t *testing.T) {
	feed := &mutableFeed{body: rssTestBody(
		rssTestItem("new", "Quota reset", "Limits reset at 12:00 UTC", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	)}
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	store := &stubReminderStore{items: []Reminder{{ID: "rss-2", Kind: ReminderKindRSSWatch, OwnerID: "owner", UserID: "owner", GroupID: "group-1", FeedURL: server.URL, FeedSource: "twitter", FeedHandle: "tibo", FeedJudgePrompt: "重置额度时通知", LastFeedItemID: "base", LastFeedPublishedAt: time.Date(2026, 8, 14, 2, 0, 0, 0, time.UTC), TriggerAt: time.Now().Add(-time.Second), IntervalSeconds: 900}}}
	channel := &scriptedChannel{sendErrs: []error{errors.New("send failed"), nil, nil}}
	provider := &sequenceLLMProvider{replies: []string{`{"notify":true,"reply":"Tibo 表示额度会在 12:00 UTC 重置：https://x.com/tibo/status/new"}`}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	if len(provider.requestsSnapshot()) != 1 || store.items[0].PendingDelivery == "" || store.items[0].LastFeedItemID != "new" || store.items[0].ConsecutiveFailures != 1 {
		t.Fatalf("requests=%d item=%#v", len(provider.requestsSnapshot()), store.items[0])
	}
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	if len(provider.requestsSnapshot()) != 1 || store.items[0].PendingDelivery != "" || store.items[0].ConsecutiveFailures != 0 {
		t.Fatalf("requests=%d item=%#v", len(provider.requestsSnapshot()), store.items[0])
	}
	feed.mu.Lock()
	hits := feed.hits
	feed.mu.Unlock()
	if hits != 1 {
		t.Fatalf("feed hits=%d, want 1", hits)
	}
}

func TestRSSJudgeDecisionRequiresNotify(t *testing.T) {
	if _, err := parseRSSJudgeDecision(`{"reply":"看起来有更新"}`); err == nil || !strings.Contains(err.Error(), "notify") {
		t.Fatalf("error=%v", err)
	}
	decision, err := parseRSSJudgeDecision("```json\n{\"notify\":false,\"reply\":\"不应发送\"}\n```")
	if err != nil || decision.Notify || decision.Reply != "" {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	original, err := parseRSSJudgeDecision(`{"notify":true,"reply_mode":"original","reply":"https://example.com/1"}`)
	if err != nil || original.ReplyMode != "original" {
		t.Fatalf("original=%#v err=%v", original, err)
	}
	processed, err := parseRSSJudgeDecision(`{"notify":true,"reply_mode":"processed","reply":"中文摘要 https://example.com/1"}`)
	if err != nil || processed.ReplyMode != "processed" {
		t.Fatalf("processed=%#v err=%v", processed, err)
	}
	if _, err := parseRSSJudgeDecision(`{"notify":true,"reply_mode":"other","reply":"https://example.com/1"}`); err == nil {
		t.Fatal("accepted unknown reply_mode")
	}
}

// 光报一个「HTTP 404」没法行动：同样是 404，可能是用户名打错了，也可能是整条
// 路由已经下线。公共 RSSHub 的 X/Twitter 路由属于后者——它把所有请求 302 到
// google.com/404，换用户名和重试都不会生效，报错必须说出这件事。
func TestFeedFetchStatusErrorExplainsRetiredRoute(t *testing.T) {
	redirected := func(finalURL string) *http.Response {
		parsed, err := url.Parse(finalURL)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Request: &http.Request{URL: parsed}}
	}

	err := feedFetchStatusError("https://rsshub.app/twitter/user/someone", redirected("https://google.com/404"))
	if err == nil || !strings.Contains(err.Error(), "公共 RSSHub") || !strings.Contains(err.Error(), "按 Twitter 用户订阅") {
		t.Fatalf("public RSSHub 404 should name the retired route and the fix: %v", err)
	}

	err = feedFetchStatusError("https://rss.example.com/twitter/user/someone", redirected("https://elsewhere.example/404"))
	if err == nil || !strings.Contains(err.Error(), "已被上游下线") {
		t.Fatalf("off-host redirect should be reported as a retired route: %v", err)
	}

	sameHost, _ := url.Parse("https://rss.example.com/feed.xml")
	err = feedFetchStatusError("https://rss.example.com/feed.xml", &http.Response{StatusCode: http.StatusNotFound, Request: &http.Request{URL: sameHost}})
	if err == nil || !strings.Contains(err.Error(), "确认用户名或 Feed 地址") {
		t.Fatalf("plain 404 should suggest checking the address: %v", err)
	}

	err = feedFetchStatusError("https://rss.example.com/feed.xml", &http.Response{StatusCode: http.StatusInternalServerError, Request: &http.Request{URL: sameHost}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), "确认用户名") {
		t.Fatalf("non-404 status should stay plain: %v", err)
	}
}

// Twitter 订阅直接读 X 公开时间线，不需要任何额外部署，也没有模板可配。
func TestTwitterFeedURLUsesPublicTimeline(t *testing.T) {
	for _, input := range []string{"someone", "@someone", "https://x.com/someone", "https://twitter.com/someone/"} {
		got, err := twitterFeedURL(input)
		if err != nil {
			t.Fatalf("twitterFeedURL(%q) error = %v", input, err)
		}
		if got != "https://api.fxtwitter.com/2/profile/someone/statuses" {
			t.Fatalf("twitterFeedURL(%q) = %q", input, got)
		}
	}
	if _, err := twitterFeedURL("bad/name"); err == nil {
		t.Fatal("invalid handle should fail")
	}
}

// 时间线响应转 feed 条目：raw_text 在上游有字符串和对象两种形态，都要认。
func TestParseTwitterStatusesFeed(t *testing.T) {
	body := []byte(`{"code":200,"results":[
		{"type":"status","id":"2","url":"https://x.com/a/status/2","text":"第二条","created_timestamp":1787482674,"author":{"name":"Alice","screen_name":"alice"}},
		{"type":"status","id":"1","url":"https://x.com/b/status/1","raw_text":{"text":"转推正文","facets":[]},"created_timestamp":1787482000,"author":{"name":"","screen_name":"bob"}},
		{"type":"status","id":"","text":"没有 id 的要丢掉"}
	]}`)
	feed, err := parseTwitterStatusesFeed(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 2 {
		t.Fatalf("items = %#v", feed.Items)
	}
	if feed.Items[0].ID != "2" || feed.Items[0].Content != "第二条" || feed.Items[0].Author != "Alice" {
		t.Fatalf("first item = %#v", feed.Items[0])
	}
	if feed.Items[0].PublishedAt.Unix() != 1787482674 {
		t.Fatalf("published = %v", feed.Items[0].PublishedAt)
	}
	// raw_text 是对象时也要取出正文；作者名为空时回退到 @handle。
	if feed.Items[1].Content != "转推正文" || feed.Items[1].Author != "@bob" {
		t.Fatalf("second item = %#v", feed.Items[1])
	}
}

// 标题必须是订阅的那个账号。时间线里第一条常常是转推，取条目作者会让订阅
// @OpenAI 显示成被转推者的名字。
func TestTwitterStatusesFeedTitleTracksSubscribedHandle(t *testing.T) {
	if got := twitterHandleFromStatusesURL("https://api.fxtwitter.com/2/profile/OpenAI/statuses"); got != "OpenAI" {
		t.Fatalf("handle = %q", got)
	}
	if got := twitterHandleFromStatusesURL("https://rss.example.com/twitter/user/OpenAI"); got != "" {
		t.Fatalf("custom template should not be parsed as a profile path: %q", got)
	}
}

// JSON 与 XML 按内容分流，自建的 FxTwitter 兼容实例也能直接用。
func TestLooksLikeJSONDocument(t *testing.T) {
	if !looksLikeJSONDocument([]byte("\n  {\"code\":200}")) {
		t.Fatal("leading whitespace should still be detected as JSON")
	}
	if looksLikeJSONDocument([]byte(`<?xml version="1.0"?><rss></rss>`)) {
		t.Fatal("XML must not be treated as JSON")
	}
}

func rssTestNamedBody(title string, items ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>` + title + `</title>` + strings.Join(items, "") + `</channel></rss>`
}

// 一条订阅盯多个来源：每个来源各自记游标，命中的内容合成一条消息发出。
func TestRuntimeRSSWatchCoversSeveralSourcesWithOneRule(t *testing.T) {
	first := &mutableFeed{body: rssTestNamedBody("站点甲", rssTestItem("a-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	second := &mutableFeed{body: rssTestNamedBody("站点乙", rssTestItem("b-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	firstServer := httptest.NewServer(http.HandlerFunc(first.serve))
	defer firstServer.Close()
	secondServer := httptest.NewServer(http.HandlerFunc(second.serve))
	defer secondServer.Close()
	store := &stubReminderStore{}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`{"notify":true,"reply_mode":"original","reply":"https://x.com/tibo/status/a-new"}`,
		`{"notify":true,"reply_mode":"original","reply":"https://x.com/tibo/status/b-new"}`,
	}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(NewRSSWatchPlugin(firstServer.Client())), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	item, err := runtime.CreateRSSWatch(context.Background(), RSSWatchCreateInput{
		FeedURLs: []string{firstServer.URL, secondServer.URL}, JudgePrompt: "只在重置额度时通知",
		UserID: "owner", OwnerID: "owner", Interval: 15 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	sources := ReminderFeedSources(item)
	if len(sources) != 2 || sources[0].LastItemID != "a-base" || sources[1].LastItemID != "b-base" {
		t.Fatalf("sources=%#v", sources)
	}
	first.set(rssTestNamedBody("站点甲",
		rssTestItem("a-new", "Quota reset", "reset", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("a-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	))
	second.set(rssTestNamedBody("站点乙",
		rssTestItem("b-new", "Quota reset", "reset", "Fri, 14 Aug 2026 11:30:00 +0800"),
		rssTestItem("b-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	))
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	if len(channel.sent) != 1 {
		t.Fatalf("sent=%#v", channel.sent)
	}
	notice := channel.sent[0].Text
	if !strings.Contains(notice, "RSS 站点甲") || !strings.Contains(notice, "RSS 站点乙") || strings.Contains(notice, item.ID) {
		t.Fatalf("notice=%q", notice)
	}
	stored := ReminderFeedSources(store.items[0])
	if len(stored) != 2 || stored[0].LastItemID != "a-new" || stored[1].LastItemID != "b-new" || store.items[0].ConsecutiveFailures != 0 {
		t.Fatalf("stored=%#v item=%#v", stored, store.items[0])
	}
}

// 一个来源抓不动，不能连累另一个来源的通知：能发的照发，游标只推进抓成功的那个。
func TestRuntimeRSSWatchKeepsGoingWhenOneSourceFails(t *testing.T) {
	healthy := &mutableFeed{body: rssTestNamedBody("站点甲",
		rssTestItem("a-new", "Quota reset", "reset", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("a-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	)}
	healthyServer := httptest.NewServer(http.HandlerFunc(healthy.serve))
	defer healthyServer.Close()
	brokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer brokenServer.Close()
	sources := []ReminderFeedSource{
		{FeedURL: healthyServer.URL, Source: "rss", Name: "站点甲", LastItemID: "a-base"},
		{FeedURL: brokenServer.URL, Source: "rss", Name: "站点乙", LastItemID: "b-base"},
	}
	store := &stubReminderStore{items: []Reminder{{
		ID: "rss-multi", Kind: ReminderKindRSSWatch, OwnerID: "owner", UserID: "owner",
		FeedURL: healthyServer.URL, FeedSource: "rss", FeedSourcesJSON: encodeReminderFeedSources(sources),
		FeedJudgePrompt: "只在重置额度时通知", LastFeedItemID: "a-base",
		TriggerAt: time.Now().Add(-time.Second), IntervalSeconds: 900,
	}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{`{"notify":true,"reply_mode":"original","reply":"https://x.com/tibo/status/a-new"}`}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(NewRSSWatchPlugin(healthyServer.Client())), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	stored := ReminderFeedSources(store.items[0])
	if len(channel.sent) != 1 || !strings.Contains(channel.sent[0].Text, "站点甲") {
		t.Fatalf("sent=%#v", channel.sent)
	}
	// 通知已经发出去，这轮不能记成失败，否则待投递内容会被下一轮重发一遍。
	if store.items[0].PendingDelivery != "" || store.items[0].ConsecutiveFailures != 0 {
		t.Fatalf("item=%#v", store.items[0])
	}
	if len(stored) != 2 || stored[0].LastItemID != "a-new" || stored[1].LastItemID != "b-base" {
		t.Fatalf("stored=%#v", stored)
	}
}

// 判断失败的来源不能推进游标，否则这批新条目再也没人看。
func TestRuntimeRSSWatchKeepsCursorWhenJudgeFails(t *testing.T) {
	feed := &mutableFeed{body: rssTestNamedBody("站点甲",
		rssTestItem("a-new", "Quota reset", "reset", "Fri, 14 Aug 2026 11:00:00 +0800"),
		rssTestItem("a-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"),
	)}
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	sources := []ReminderFeedSource{{FeedURL: server.URL, Source: "rss", Name: "站点甲", LastItemID: "a-base"}}
	store := &stubReminderStore{items: []Reminder{{
		ID: "rss-judge", Kind: ReminderKindRSSWatch, OwnerID: "owner", UserID: "owner",
		FeedURL: server.URL, FeedSource: "rss", FeedSourcesJSON: encodeReminderFeedSources(sources),
		FeedJudgePrompt: "只在重置额度时通知", LastFeedItemID: "a-base",
		TriggerAt: time.Now().Add(-time.Second), IntervalSeconds: 900,
	}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"这不是 JSON"}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	stored := ReminderFeedSources(store.items[0])
	if len(channel.sent) != 0 || len(stored) != 1 || stored[0].LastItemID != "a-base" || store.items[0].ConsecutiveFailures != 1 {
		t.Fatalf("sent=%#v stored=%#v item=%#v", channel.sent, stored, store.items[0])
	}
}

func TestResolveRSSWatchSourcesDedupesAndLimits(t *testing.T) {
	sources, err := resolveRSSWatchSources(
		[]string{"https://example.test/feed.xml", "https://example.test/feed.xml", ""},
		[]string{"tibo", "https://x.com/tibo", "@nadia"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 3 || sources[0].Handle != "tibo" || sources[1].Handle != "nadia" || sources[2].Source != "rss" {
		t.Fatalf("sources=%#v", sources)
	}
	if _, err := resolveRSSWatchSources(nil, nil); err == nil {
		t.Fatal("空来源应当报错")
	}
	handles := make([]string, 0, maximumRSSWatchSources+1)
	for index := 0; index <= maximumRSSWatchSources; index++ {
		handles = append(handles, fmt.Sprintf("user%d", index))
	}
	if _, err := resolveRSSWatchSources(nil, handles); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("error=%v", err)
	}
}

// 改订阅时留下来的来源保持自己的游标，只有新加进来的来源才重新建基线。
func TestUpdateRSSWatchKeepsCursorsOfKeptSources(t *testing.T) {
	kept := &mutableFeed{body: rssTestNamedBody("站点甲", rssTestItem("a-base", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	added := &mutableFeed{body: rssTestNamedBody("站点乙", rssTestItem("b-latest", "Initial", "old", "Fri, 14 Aug 2026 10:00:00 +0800"))}
	keptServer := httptest.NewServer(http.HandlerFunc(kept.serve))
	defer keptServer.Close()
	addedServer := httptest.NewServer(http.HandlerFunc(added.serve))
	defer addedServer.Close()
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(NewRSSWatchPlugin(keptServer.Client())), nil, store, nil, nil)
	item, err := runtime.CreateRSSWatch(context.Background(), RSSWatchCreateInput{
		FeedURL: keptServer.URL, JudgePrompt: "只在重置额度时通知", UserID: "owner", OwnerID: "owner", Interval: 15 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	urls := []string{keptServer.URL, addedServer.URL}
	updated, err := runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{FeedURLs: &urls})
	if err != nil {
		t.Fatal(err)
	}
	sources := ReminderFeedSources(updated)
	if len(sources) != 2 || sources[0].LastItemID != "a-base" || sources[1].LastItemID != "b-latest" {
		t.Fatalf("sources=%#v", sources)
	}
	if !strings.Contains(updated.Message, "站点甲") || !strings.Contains(updated.Message, "站点乙") {
		t.Fatalf("message=%q", updated.Message)
	}
}

func TestRSSWatchRulesCanBeEmptyOrCleared(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, rssTestBody(rssTestItem("base", "Initial", "old", "")))
	}))
	defer server.Close()
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, nil)
	item, err := runtime.CreateRSSWatch(context.Background(), RSSWatchCreateInput{FeedURL: server.URL, UserID: "owner", OwnerID: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if item.FeedJudgePrompt != "" || item.LastFeedItemID != "base" {
		t.Fatalf("item=%+v", item)
	}
	rule := "Only trailers"
	item, err = runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{JudgePrompt: &rule})
	if err != nil {
		t.Fatal(err)
	}
	if item.FeedJudgePrompt != rule {
		t.Fatal("rule not saved")
	}
	empty := "  "
	item, err = runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{JudgePrompt: &empty})
	if err != nil || item.FeedJudgePrompt != "" || item.LastFeedItemID != "base" {
		t.Fatalf("clear=%+v err=%v", item, err)
	}
}

func TestRSSWatchWithoutRulesSendsAllNewItemsWithoutLLM(t *testing.T) {
	var items []string
	for i := 35; i >= 0; i-- {
		items = append(items, rssTestItem(fmt.Sprint(i), fmt.Sprintf("Title %02d", i), fmt.Sprintf("Body %02d [CQ:at,qq=all]", i), ""))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, rssTestBody(items...)) }))
	defer server.Close()
	plugin := NewRSSWatchPlugin(server.Client())
	modelCalls := 0
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(plugin), nil, nil, nil, func() (LLMProvider, error) { modelCalls++; return nil, errors.New("must not call LLM") })
	source := ReminderFeedSource{FeedURL: server.URL, LastItemID: "0"}
	notice, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, &source, plugin, SettingValues{rssWatchSettingItemLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if modelCalls != 0 || source.LastItemID != "35" {
		t.Fatalf("calls=%d source=%+v", modelCalls, source)
	}
	last := -1
	for i := 1; i <= 35; i++ {
		pos := strings.Index(notice, fmt.Sprintf("Body %02d", i))
		if pos < 0 || pos <= last {
			t.Fatalf("item %d missing or out of order", i)
		}
		last = pos
	}
	if strings.Contains(notice, "Body 00") || strings.Contains(notice, "[CQ:at") {
		t.Fatal("old item or executable CQ leaked")
	}
	again, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, &source, plugin, nil)
	if err != nil || again != "" {
		t.Fatalf("duplicate delivery: %q %v", again, err)
	}
	filtered, err := plugin.check(context.Background(), server.URL, "0", time.Time{}, SettingValues{rssWatchSettingItemLimit: 1})
	if err != nil || len(filtered.Items) != 1 {
		t.Fatalf("judge limit changed: %+v %v", filtered, err)
	}
}

func TestRSSWatchRegexModesAndValidation(t *testing.T) {
	for _, tc := range []struct {
		mode, rule, want string
		invalid          bool
	}{
		{"", "", "all", false}, {"", "release", "llm", false}, {"regex", "(?i)release|更新", "regex", false},
		{"regex", "[", "", true}, {"regex", "(?=x)", "", true}, {"regex", "", "", true}, {"llm", "", "", true}, {"unknown", "x", "", true},
	} {
		mode, _, err := normalizeRSSWatchRule(tc.mode, tc.rule)
		if (err != nil) != tc.invalid || mode != tc.want {
			t.Fatalf("%+v: mode=%q err=%v", tc, mode, err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, rssTestBody(rssTestItem("base", "Initial", "old", "")))
	}))
	defer server.Close()
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(NewRSSWatchPlugin(server.Client())), nil, store, nil, nil)
	item, err := runtime.CreateRSSWatch(context.Background(), RSSWatchCreateInput{FeedURL: server.URL, UserID: "owner", OwnerID: "owner", RuleMode: "regex", JudgePrompt: "(?i)release"})
	if err != nil || item.FeedRuleMode != "regex" {
		t.Fatalf("create=%+v %v", item, err)
	}
	bad := "["
	if _, err := runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{JudgePrompt: &bad}); err == nil {
		t.Fatal("invalid regex accepted")
	}
	item, err = runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{Interval: 600 * time.Second})
	if err != nil || item.FeedRuleMode != "regex" || item.FeedJudgePrompt != "(?i)release" || item.LastFeedItemID != "base" {
		t.Fatalf("update lost rule/cursor: %+v %v", item, err)
	}
	mode := "all"
	item, err = runtime.UpdateRSSWatch(context.Background(), "owner", item.ID, RSSWatchUpdateInput{RuleMode: &mode})
	if err != nil || item.FeedRuleMode != "all" || item.FeedJudgePrompt != "" {
		t.Fatalf("clear=%+v %v", item, err)
	}
}

func TestRSSWatchRegexMatchesAllNewEntriesWithoutLLM(t *testing.T) {
	body := rssTestBody(rssTestItem("4", "ordinary", "skip", ""), rssTestItem("3", "Update", "RELEASE body", ""), rssTestItem("2", "更新 title", "matched body", ""), rssTestItem("1", "ordinary", "skip too", ""), rssTestItem("0", "release", "old", ""))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer server.Close()
	plugin := NewRSSWatchPlugin(server.Client())
	calls := 0
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(plugin), nil, nil, nil, func() (LLMProvider, error) { calls++; return nil, errors.New("unexpected model") })
	item := Reminder{FeedRuleMode: "regex", FeedJudgePrompt: "(?i)release|更新"}
	source := ReminderFeedSource{FeedURL: server.URL, LastItemID: "0"}
	notice, err := runtime.checkRSSWatchSource(context.Background(), item, &source, plugin, SettingValues{rssWatchSettingItemLimit: 1})
	if err != nil || calls != 0 || source.LastItemID != "4" || !strings.Contains(notice, "RELEASE body") || !strings.Contains(notice, "matched body") || strings.Contains(notice, "skip") || strings.Contains(notice, "old") {
		t.Fatalf("notice=%q source=%+v calls=%d err=%v", notice, source, calls, err)
	}
	source.LastItemID = "0"
	item.FeedJudgePrompt = "never matches"
	notice, err = runtime.checkRSSWatchSource(context.Background(), item, &source, plugin, nil)
	if err != nil || notice != "" || source.LastItemID != "4" {
		t.Fatalf("no match did not advance: %q %+v %v", notice, source, err)
	}
	item.FeedJudgePrompt = "["
	source.LastItemID = "0"
	_, err = runtime.checkRSSWatchSource(context.Background(), item, &source, plugin, nil)
	if err == nil || source.LastItemID != "0" {
		t.Fatal("invalid stored regex advanced cursor")
	}
}

// 生产 12-19、12-20：x.com 主页只给原创、fxtwitter 带转推，两个来源交替成功时游标
// 在转推和原创之间来回跳，同一批转推被推了好几次。
func TestRSSWatchSourceSwitchDoesNotResendSeenItems(t *testing.T) {
	withReposts := []string{rssTestItem("30", "RT c", "repost c", ""), rssTestItem("20", "RT b", "repost b", ""), rssTestItem("10", "orig a", "original a", "")}
	originalsOnly := []string{rssTestItem("10", "orig a", "original a", "")}
	body := withReposts
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, rssTestBody(body...)) }))
	defer server.Close()
	plugin := NewRSSWatchPlugin(server.Client())
	// 每轮换新插件实例，绕开 feed 缓存，模拟下一轮抓到的是另一个来源。
	fresh := func() *RSSWatchPlugin { plugin = NewRSSWatchPlugin(server.Client()); return plugin }
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(plugin), nil, nil, nil, func() (LLMProvider, error) { return nil, errors.New("must not call LLM") })
	source := ReminderFeedSource{FeedURL: server.URL, LastItemID: "10"}
	first, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, &source, plugin, nil)
	if err != nil || !strings.Contains(first, "repost c") || !strings.Contains(first, "repost b") {
		t.Fatalf("first push: %q %v", first, err)
	}
	body = originalsOnly
	if notice, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, &source, fresh(), nil); err != nil || notice != "" {
		t.Fatalf("originals-only round: %q %v", notice, err)
	}
	if source.LastItemID != "10" {
		t.Fatalf("cursor should follow originals feed: %+v", source)
	}
	body = withReposts
	if notice, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, &source, fresh(), nil); err != nil || notice != "" {
		t.Fatalf("reposts resent after source switch: %q %v", notice, err)
	}
}
