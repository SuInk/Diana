// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// x.com 主页在浏览器里调 UserOriginalsTimeline 拿到的响应（结构照 2026-12 的真实
// 接口）：置顶不在 TimelineAddEntries 里，长推取 note_tweet 全文，短链换回原链接，
// 媒体和引用自己的短链去掉，视频取最高码率，引用展开一层。
const xProfileTimelineFixture = `{"data":{"user_result_by_screen_name":{"result":{"__typename":"User","profile_user_originals_timeline":{"timeline":{"instructions":[
 {"__typename":"TimelineClearCache"},
 {"__typename":"TimelinePinEntry","entry":{"entry_id":"tweet-1"}},
 {"__typename":"TimelineAddEntries","entries":[
  {"entry_id":"tweet-200","content":{"__typename":"TimelineTimelineItem","itemContent":{"__typename":"TimelineTweet","tweet_results":{"rest_id":"200","result":{"__typename":"Tweet","rest_id":"200","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},
    "details":{"created_at_ms":1797022818000,"full_text":"Resets <3 land by 8pm PST https://t.co/abc https://t.co/media"},
    "url_entities":[{"url":"https://t.co/abc","expanded_url":"https://openai.com/blog"}],
    "media_entities2":[{"type":"photo","media_url_https":"https://pbs.twimg.com/media/a.jpg"},{"type":"video","media_url_https":"https://pbs.twimg.com/thumb.jpg","video_info":{"variants":[{"content_type":"application/x-mpegURL","url":"https://video.twimg.com/a.m3u8"},{"bitrate":256000,"content_type":"video/mp4","url":"https://video.twimg.com/low.mp4"},{"bitrate":2176000,"content_type":"video/mp4","url":"https://video.twimg.com/high.mp4"}]}}]}}}}},
  {"entry_id":"tweet-300","content":{"__typename":"TimelineTimelineItem","itemContent":{"__typename":"TimelineTweet","tweet_results":{"rest_id":"300","result":{"__typename":"Tweet","rest_id":"300","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},
    "details":{"created_at_ms":1797030000000,"full_text":"Truncated long post https://t.co/note"},
    "note_tweet":{"note_tweet_results":{"result":{"text":"Full long post, see https://t.co/zz","entity_set":{"urls":[{"url":"https://t.co/zz","expanded_url":"https://example.com/full"}]}}}},
    "url_entities":[],"media_entities2":[],
    "quoted_tweet_results":{"rest_id":"50","result":{"__typename":"Tweet","rest_id":"50","core":{"user_results":{"result":{"core":{"name":"OpenAI","screen_name":"OpenAI"}}}},"details":{"created_at_ms":1797000000000,"full_text":"GPT-6.3 is here https://t.co/q"},"media_entities2":[{"type":"photo","media_url_https":"https://pbs.twimg.com/media/q.jpg"}]}}}}}}},
  {"entry_id":"promoted-tweet-9","content":{"itemContent":{"tweet_results":{"result":{"__typename":"Tweet","rest_id":"9","core":{"user_results":{"result":{"core":{"screen_name":"thsottiaux"}}}},"details":{"created_at_ms":1797040000000,"full_text":"ad"}}}}}},
  {"entry_id":"tweet-150","content":{"itemContent":{"tweet_results":{"result":{"__typename":"TweetWithVisibilityResults","tweet":{"rest_id":"150","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},"details":{"created_at_ms":1796900000000,"full_text":"limited visibility"}}}}}}}
 ]},
 {"__typename":"TimelineTerminateTimeline"}]}}}}}}`

func TestParseXOriginalsTimeline(t *testing.T) {
	feed, err := parseXOriginalsTimeline([]byte(xProfileTimelineFixture), "thsottiaux")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range feed.Items {
		ids = append(ids, item.ID)
	}
	if got := strings.Join(ids, ","); got != "300,200,150" {
		t.Fatalf("条目顺序/过滤不对：%s", got)
	}
	note, media := feed.Items[0], feed.Items[1]
	if !strings.HasPrefix(note.Content, "Full long post, see https://example.com/full") {
		t.Fatalf("长推应取全文并展开短链：%q", note.Content)
	}
	if !strings.Contains(note.Content, "引用推文 @OpenAI\nGPT-6.3 is here\nhttps://x.com/OpenAI/status/50") || strings.Contains(note.Content, "t.co") {
		t.Fatalf("引用应展开、短链应去掉：%q", note.Content)
	}
	if len(note.Images) != 1 || note.Images[0] != "https://pbs.twimg.com/media/q.jpg" {
		t.Fatalf("引用的配图应带上：%v", note.Images)
	}
	if media.Content != "Resets <3 land by 8pm PST https://openai.com/blog" {
		t.Fatalf("正文不对：%q", media.Content)
	}
	if media.Link != "https://x.com/thsottiaux/status/200" || media.Author != "Tibo" || !media.PublishedAt.Equal(time.UnixMilli(1797022818000)) {
		t.Fatalf("链接、作者或时间不对：%+v", media)
	}
	if len(media.Images) != 1 || len(media.Videos) != 1 || media.Videos[0].URL != "https://video.twimg.com/high.mp4" || media.Videos[0].ThumbnailURL != "https://pbs.twimg.com/thumb.jpg" {
		t.Fatalf("媒体不对：%v %+v", media.Images, media.Videos)
	}
}

func TestParseXOriginalsTimelineWithoutTimeline(t *testing.T) {
	if _, err := parseXOriginalsTimeline([]byte(`{"data":{"user_result_by_screen_name":{"result":{"__typename":"UserUnavailable"}}}}`), "gone"); err == nil {
		t.Fatal("接口里没有时间线时应报错")
	}
	if _, err := parseXOriginalsTimeline([]byte(`<!doctype html>`), "gone"); err == nil {
		t.Fatal("不是 JSON 时应报错")
	}
}

// TestLiveXProfileByBrowser 用有头浏览器打开真实的 x.com 主页，确认时间线接口和结构没变。
// 设 DIANA_LIVE_RSS=1 才跑，要本机有 Chrome 和屏幕（或 Xvfb）。DIANA_LIVE_X_HANDLES
// 可以换成逗号分隔的几个账号。
func TestLiveXProfileByBrowser(t *testing.T) {
	if os.Getenv("DIANA_LIVE_RSS") != "1" {
		t.Skip("set DIANA_LIVE_RSS=1 to open x.com in a browser")
	}
	handles := strings.Split(firstNonEmptyString([]string{os.Getenv("DIANA_LIVE_X_HANDLES"), "OpenAI"}), ",")
	for _, handle := range handles {
		handle = strings.TrimSpace(handle)
		body, err := browserCaptureXOriginalsTimeline(context.Background(), handle)
		if err != nil {
			t.Fatalf("@%s: %v", handle, err)
		}
		feed, err := parseXOriginalsTimeline(body, handle)
		if err != nil {
			t.Fatalf("@%s: %v", handle, err)
		}
		if len(feed.Items) == 0 || feed.Items[0].PublishedAt.IsZero() || feed.Items[0].Content == "" {
			t.Fatalf("@%s 应读到带时间和正文的推文：%+v", handle, feed.Items)
		}
		t.Logf("@%s 读到 %d 条，最新 %s %s", handle, len(feed.Items), feed.Items[0].PublishedAt, feed.Items[0].Link)
	}
}

const xAPITimelineFixture = `{"data":[
 {"id":"500","text":"RT @sama: trunc","created_at":"2026-12-12T02:00:00.000Z","author_id":"1","referenced_tweets":[{"type":"retweeted","id":"77"}]},
 {"id":"450","text":"reset at 9am &amp; https://t.co/l https://t.co/m","created_at":"2026-12-12T01:00:00.000Z","author_id":"1","note_tweet":{"text":"long reset at 9am &amp; https://t.co/l https://t.co/m"},
  "attachments":{"media_keys":["3_1","7_1"]},"entities":{"urls":[{"url":"https://t.co/l","expanded_url":"https://example.com"},{"url":"https://t.co/m","expanded_url":"https://x.com/photo","media_key":"3_1"}]},
  "referenced_tweets":[{"type":"quoted","id":"50"}]}
],"includes":{
 "users":[{"id":"1","name":"Tibo","username":"thsottiaux"},{"id":"2","name":"Sam","username":"sama"},{"id":"3","name":"OpenAI","username":"OpenAI"}],
 "tweets":[{"id":"77","text":"original","created_at":"2026-12-10T00:00:00.000Z","author_id":"2"},{"id":"50","text":"GPT-6.3","created_at":"2026-12-11T00:00:00.000Z","author_id":"3"}],
 "media":[{"media_key":"3_1","type":"photo","url":"https://pbs.twimg.com/media/p.jpg"},{"media_key":"7_1","type":"video","preview_image_url":"https://pbs.twimg.com/v.jpg","variants":[{"bit_rate":100,"content_type":"video/mp4","url":"https://video.twimg.com/l.mp4"},{"bit_rate":900,"content_type":"video/mp4","url":"https://video.twimg.com/h.mp4"}]}]
}}`

func newXAPITestPlugin(t *testing.T, handler http.HandlerFunc) *RSSWatchPlugin {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewRSSWatchPlugin(&http.Client{Transport: rewriteTransport{target: server.URL}})
}

func TestFetchTwitterTimelinePrefersOfficialAPI(t *testing.T) {
	xAPIUserIDs.Delete("thsottiaux")
	var lookups, fxCalls atomic.Int32
	plugin := newXAPITestPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Original-Host") == "api.fxtwitter.com" {
			fxCalls.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("缺少 Bearer 头：%q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/2/users/by/username/thsottiaux":
			lookups.Add(1)
			_, _ = w.Write([]byte(`{"data":{"id":"1","name":"Tibo","username":"thsottiaux"}}`))
		case "/2/users/1/tweets":
			if r.URL.Query().Get("exclude") != "replies" {
				t.Errorf("应排除回复：%s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(xAPITimelineFixture))
		default:
			http.NotFound(w, r)
		}
	})
	feedURL, _ := twitterFeedURL("thsottiaux")
	settings := SettingValues{rssWatchSettingXBearerToken: "tok"}
	for range 2 {
		feed, err := plugin.fetchFresh(context.Background(), feedURL, settings)
		if err != nil {
			t.Fatal(err)
		}
		if feed.Title != "@thsottiaux" || len(feed.Items) != 2 {
			t.Fatalf("feed = %+v", feed)
		}
		repost, post := feed.Items[0], feed.Items[1]
		if repost.ID != "500" || !strings.HasPrefix(repost.Content, "转推 @sama：\noriginal") {
			t.Fatalf("转推不对：%+v", repost)
		}
		if !strings.HasPrefix(post.Content, "long reset at 9am & https://example.com") || strings.Contains(post.Content, "t.co") {
			t.Fatalf("正文不对：%q", post.Content)
		}
		if !strings.Contains(post.Content, "引用推文 @OpenAI\nGPT-6.3\nhttps://x.com/OpenAI/status/50") {
			t.Fatalf("引用没展开：%q", post.Content)
		}
		if len(post.Images) != 1 || len(post.Videos) != 1 || post.Videos[0].URL != "https://video.twimg.com/h.mp4" {
			t.Fatalf("媒体不对：%v %v", post.Images, post.Videos)
		}
	}
	if lookups.Load() != 1 {
		t.Fatalf("用户名换 ID 也计费，应只查一次，实际 %d", lookups.Load())
	}
	if fxCalls.Load() != 0 {
		t.Fatal("官方 API 成功时不该再碰 FxTwitter")
	}
}

// 官方 API 失败（额度用完）时用浏览器读 x.com 主页；主页也读不到才退回 FxTwitter。全都失败时
// 把每一步的原因都说出来，并且不能让任务按「源已失效」退避到 6 小时。
func TestFetchTwitterTimelineFallsBack(t *testing.T) {
	xAPIUserIDs.Delete("thsottiaux")
	fxStatus := http.StatusOK
	var fxCalls atomic.Int32
	plugin := newXAPITestPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Original-Host") {
		case "api.fxtwitter.com":
			fxCalls.Add(1)
			if fxStatus != http.StatusOK {
				http.Error(w, `{"code":404}`, fxStatus)
				return
			}
			_, _ = w.Write([]byte(`{"code":200,"results":[{"id":"9","text":"from fx","created_timestamp":1765500000,"author":{"screen_name":"thsottiaux"}}]}`))
		case "x.com":
			t.Error("不该再用 HTTP 请求 x.com 主页")
		default:
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"title":"CreditsDepleted","detail":"Your enrolled account does not have any credits"}`))
		}
	})
	var pageErr error
	original := captureXOriginalsTimeline
	t.Cleanup(func() { captureXOriginalsTimeline = original })
	captureXOriginalsTimeline = func(_ context.Context, handle string) ([]byte, error) {
		if handle != "thsottiaux" {
			t.Errorf("浏览器打开的账号不对：%q", handle)
		}
		if pageErr != nil {
			return nil, pageErr
		}
		return []byte(xProfileTimelineFixture), nil
	}
	feedURL, _ := twitterFeedURL("thsottiaux")
	withToken := SettingValues{rssWatchSettingXBearerToken: "tok"}
	feed, err := plugin.fetchFresh(context.Background(), feedURL, withToken)
	if err != nil || feed.Title != "@thsottiaux" || len(feed.Items) != 3 || feed.Items[0].ID != "300" || fxCalls.Load() != 0 {
		t.Fatalf("应改用浏览器读 x.com 主页：%+v %v（FxTwitter 调用 %d 次）", feed, err, fxCalls.Load())
	}

	pageErr = errors.New("等了 45s 页面也没有发出要等的请求")
	feed, err = plugin.fetchFresh(context.Background(), feedURL, nil)
	if err != nil || len(feed.Items) != 1 || feed.Items[0].ID != "9" {
		t.Fatalf("主页读不到时应退回 FxTwitter：%+v %v", feed, err)
	}

	fxStatus = http.StatusNotFound
	_, err = plugin.fetchFresh(context.Background(), feedURL, withToken)
	if err == nil || !strings.Contains(err.Error(), "额度用完") || !strings.Contains(err.Error(), "x.com 浏览器: 等了 45s") || !strings.Contains(err.Error(), "FxTwitter 接口返回 404") {
		t.Fatalf("应列出每一步的原因：%v", err)
	}
	if reminderPermanentTargetFailure(err.Error()) {
		t.Fatalf("FxTwitter 抽风不该被当成源已失效：%v", err)
	}
}

// 用户自己填的 FxTwitter 兼容实例不走多来源，照原地址抓。
func TestDefaultTwitterFeedHandleOnlyMatchesDefaultHost(t *testing.T) {
	if got := defaultTwitterFeedHandle("https://api.fxtwitter.com/2/profile/someone/statuses"); got != "someone" {
		t.Fatalf("默认地址应认出账号：%q", got)
	}
	if got := defaultTwitterFeedHandle("https://fx.example.com/2/profile/someone/statuses"); got != "" {
		t.Fatalf("自建实例不该被接管：%q", got)
	}
}

// 生产 12-23：转推带着原帖 2012 年的时间，把订阅进度拖了回去。下一轮换成不含转推的
// x.com 主页，两周前的旧帖被当成新的推了出来。已经被拖回去的订阅也要能自己恢复。
func TestTwitterOldRepostDoesNotRewindProgress(t *testing.T) {
	base := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	id := func(at time.Time) string { return strconv.FormatInt((at.UnixMilli()-1288834974657)<<22, 10) }
	latest, older := base, base.AddDate(0, 0, -7)
	ancient := time.Date(2012, 10, 5, 0, 0, 0, 0, time.UTC)
	if got := xSnowflakeTime(id(latest)); !got.Equal(latest) {
		t.Fatalf("xSnowflakeTime = %v, want %v", got, latest)
	}
	fx := func(at time.Time, text, author, repostedBy string) string {
		item := fmt.Sprintf(`{"id":%q,"url":"https://x.com/%s/status/%s","text":%q,"created_timestamp":%d,"author":{"screen_name":%q}`, id(at), author, id(at), text, at.Unix(), author)
		if repostedBy != "" {
			item += fmt.Sprintf(`,"reposted_by":{"screen_name":%q}`, repostedBy)
		}
		return item + "}"
	}
	page := func(posts ...time.Time) []byte {
		var entries []string
		for _, at := range posts {
			entries = append(entries, fmt.Sprintf(`{"entry_id":"tweet-%s","content":{"itemContent":{"tweet_results":{"result":{"__typename":"Tweet","rest_id":%q,"core":{"user_results":{"result":{"core":{"name":"demo","screen_name":"demo"}}}},"details":{"full_text":"post %s","created_at_ms":%d}}}}}}`, id(at), id(at), at.Format("01-02"), at.UnixMilli()))
		}
		return []byte(`{"data":{"user_result_by_screen_name":{"result":{"profile_user_originals_timeline":{"timeline":{"instructions":[{"__typename":"TimelineAddEntries","entries":[` + strings.Join(entries, ",") + `]}]}}}}}}`)
	}
	var pageBody []byte
	original := captureXOriginalsTimeline
	t.Cleanup(func() { captureXOriginalsTimeline = original })
	captureXOriginalsTimeline = func(context.Context, string) ([]byte, error) {
		if pageBody == nil {
			return nil, errors.New("读不到主页")
		}
		return pageBody, nil
	}
	fxBody := `{"code":200,"results":[` + fx(ancient, "ancient repost", "someone", "demo") + "," + fx(latest, "post 12-15", "demo", "") + `]}`
	// 每轮换新插件实例，绕开 feed 缓存。
	check := func(source *ReminderFeedSource) string {
		t.Helper()
		plugin := newXAPITestPlugin(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(fxBody)) })
		runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(plugin), nil, nil, nil, func() (LLMProvider, error) { return nil, errors.New("must not call LLM") })
		notice, err := runtime.checkRSSWatchSource(context.Background(), Reminder{}, source, plugin, nil)
		if err != nil {
			t.Fatal(err)
		}
		return notice
	}
	feedURL, _ := twitterFeedURL("demo")
	source := ReminderFeedSource{FeedURL: feedURL, LastItemID: id(latest), LastPublishedAt: latest}

	if notice := check(&source); !strings.Contains(notice, "ancient repost") {
		t.Fatalf("新转推照常推一次：%q", notice)
	}
	if !source.LastPublishedAt.Equal(latest) {
		t.Fatalf("进度被原帖时间拖回 %v", source.LastPublishedAt)
	}
	pageBody = page(latest, older)
	if notice := check(&source); notice != "" {
		t.Fatalf("旧帖被重推：%q", notice)
	}

	rewound := ReminderFeedSource{FeedURL: feedURL, LastItemID: id(ancient), LastPublishedAt: ancient, SeenItemIDs: []string{id(latest), id(ancient)}}
	if notice := check(&rewound); notice != "" || !rewound.LastPublishedAt.Equal(latest) {
		t.Fatalf("已倒退的进度没有恢复：%q %+v", notice, rewound)
	}
	newer := base.AddDate(0, 0, 1)
	pageBody = page(newer, latest, older)
	if notice := check(&rewound); !strings.Contains(notice, "post 12-16") || strings.Contains(notice, "post 12-08") {
		t.Fatalf("恢复后只推真正的新帖：%q", notice)
	}
}

// 源站写错的未来时间不能让之后的新内容都被当成旧的。
func TestRSSWatchProgressIgnoresFutureTime(t *testing.T) {
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	source := ReminderFeedSource{FeedURL: "https://example.com/feed", LastPublishedAt: now.AddDate(1, 0, 0)}
	if got := rssWatchProgressTime(source, now); !got.Equal(now) {
		t.Fatalf("progress = %v", got)
	}
}
