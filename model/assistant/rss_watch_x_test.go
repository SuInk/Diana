// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// x.com 主页随 HTML 流式下发的时间线查询结果（结构照 2026-12 的真实页面）：置顶
// 不在 TimelineAddEntries 里，长推取 note_tweet 全文，短链换回原链接，媒体和引用
// 自己的短链去掉，视频取最高码率，引用展开一层。
const xProfileTimelineFixture = `{"data":{"user_result_by_screen_name":{"result":{"__typename":"User","profile_user_originals_timeline":{"timeline":{"instructions":[
 {"__typename":"TimelineClearCache"},
 {"__typename":"TimelinePinEntry","entry":{"entry_id":"tweet-1"}},
 {"__typename":"TimelineAddEntries","entries":[
  {"entry_id":"tweet-200","content":{"__typename":"TimelineTimelineItem","content":{"__typename":"TimelineTweet","tweet_results":{"rest_id":"200","result":{"__typename":"Tweet","rest_id":"200","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},
    "details":{"created_at_ms":1797022818000,"full_text":"Resets <3 land by 8pm PST https://t.co/abc https://t.co/media"},
    "url_entities":[{"url":"https://t.co/abc","expanded_url":"https://openai.com/blog"}],
    "media_entities2":[{"type":"photo","media_url_https":"https://pbs.twimg.com/media/a.jpg"},{"type":"video","media_url_https":"https://pbs.twimg.com/thumb.jpg","video_info":{"variants":[{"content_type":"application/x-mpegURL","url":"https://video.twimg.com/a.m3u8"},{"bitrate":256000,"content_type":"video/mp4","url":"https://video.twimg.com/low.mp4"},{"bitrate":2176000,"content_type":"video/mp4","url":"https://video.twimg.com/high.mp4"}]}}]}}}}},
  {"entry_id":"tweet-300","content":{"__typename":"TimelineTimelineItem","content":{"__typename":"TimelineTweet","tweet_results":{"rest_id":"300","result":{"__typename":"Tweet","rest_id":"300","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},
    "details":{"created_at_ms":1797030000000,"full_text":"Truncated long post https://t.co/note"},
    "note_tweet":{"note_tweet_results":{"result":{"text":"Full long post, see https://t.co/zz","entity_set":{"urls":[{"url":"https://t.co/zz","expanded_url":"https://example.com/full"}]}}}},
    "url_entities":[],"media_entities2":[],
    "quoted_tweet_results":{"rest_id":"50","result":{"__typename":"Tweet","rest_id":"50","core":{"user_results":{"result":{"core":{"name":"OpenAI","screen_name":"OpenAI"}}}},"details":{"created_at_ms":1797000000000,"full_text":"GPT-6.3 is here https://t.co/q"},"media_entities2":[{"type":"photo","media_url_https":"https://pbs.twimg.com/media/q.jpg"}]}}}}}}},
  {"entry_id":"promoted-tweet-9","content":{"content":{"tweet_results":{"result":{"__typename":"Tweet","rest_id":"9","core":{"user_results":{"result":{"core":{"screen_name":"thsottiaux"}}}},"details":{"created_at_ms":1797040000000,"full_text":"ad"}}}}}},
  {"entry_id":"tweet-150","content":{"content":{"tweet_results":{"result":{"__typename":"TweetWithVisibilityResults","tweet":{"rest_id":"150","core":{"user_results":{"result":{"core":{"name":"Tibo","screen_name":"thsottiaux"}}}},"details":{"created_at_ms":1796900000000,"full_text":"limited visibility"}}}}}}}
 ]},
 {"__typename":"TimelineTerminateTimeline"}]}}}}}}`

// xProfilePageHTML 照真实页面的写法把查询结果包成 JS 字符串字面量：前面还有一份
// 资料卡查询，< 写成 \x3C。
func xProfilePageHTML(t *testing.T, document string) []byte {
	t.Helper()
	encode := func(value string) string {
		quoted, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(quoted), "<", `\x3C`)
	}
	profile := encode(`{"data":{"user_result_by_screen_name":{"result":{"core":{"screen_name":"thsottiaux"}}}}}`)
	return []byte(`<html><body><div data-href="/thsottiaux/status/200"></div>` +
		`<script>($R=>$R[1].next($R[2]={kind:1,requestId:1,key:"a",result:$R[3]={kind:0,value:` + profile + `}}))($R["x"])</script>` +
		`<script>($R=>$R[25].next($R[26]={kind:1,requestId:2,key:"b",result:$R[27]={kind:0,value:` + encode(document) + `}}))($R["x"])</script></body></html>`)
}

func TestParseXProfilePage(t *testing.T) {
	feed, err := parseXProfilePage(xProfilePageHTML(t, xProfileTimelineFixture), "thsottiaux")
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

func TestParseXProfilePageWithoutTimeline(t *testing.T) {
	if _, err := parseXProfilePage([]byte(`<html><script>value:"{\"data\":{}}"</script></html>`), "gone"); err == nil {
		t.Fatal("页面里没有时间线时应报错")
	}
}

// TestLiveXProfilePage 抓真实的 x.com 主页，确认页面结构没变。设 DIANA_LIVE_RSS=1 才跑。
func TestLiveXProfilePage(t *testing.T) {
	if os.Getenv("DIANA_LIVE_RSS") != "1" {
		t.Skip("set DIANA_LIVE_RSS=1 to fetch x.com")
	}
	feed, err := NewRSSWatchPlugin(nil).fetchTwitterProfilePage(context.Background(), "OpenAI")
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) == 0 || feed.Items[0].PublishedAt.IsZero() || feed.Items[0].Content == "" {
		t.Fatalf("应读到带时间和正文的推文：%+v", feed.Items)
	}
	t.Logf("读到 %d 条，最新 %s %s", len(feed.Items), feed.Items[0].PublishedAt, feed.Items[0].Link)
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

// 官方 API 失败（额度用完）时退回 FxTwitter；全都失败时把每一步的原因和出路都说出来，
// 官方 API 失败（额度用完）时读 x.com 主页；主页也读不到才退回 FxTwitter。全都失败时
// 把每一步的原因都说出来，并且不能让任务按「源已失效」退避到 6 小时。
func TestFetchTwitterTimelineFallsBack(t *testing.T) {
	xAPIUserIDs.Delete("thsottiaux")
	pageStatus, fxStatus := http.StatusOK, http.StatusOK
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
			if pageStatus != http.StatusOK {
				w.WriteHeader(pageStatus)
				return
			}
			_, _ = w.Write(xProfilePageHTML(t, xProfileTimelineFixture))
		default:
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"title":"CreditsDepleted","detail":"Your enrolled account does not have any credits"}`))
		}
	})
	feedURL, _ := twitterFeedURL("thsottiaux")
	withToken := SettingValues{rssWatchSettingXBearerToken: "tok"}
	feed, err := plugin.fetchFresh(context.Background(), feedURL, withToken)
	if err != nil || feed.Title != "@thsottiaux" || len(feed.Items) != 3 || feed.Items[0].ID != "300" || fxCalls.Load() != 0 {
		t.Fatalf("应改读 x.com 主页：%+v %v（FxTwitter 调用 %d 次）", feed, err, fxCalls.Load())
	}

	pageStatus = http.StatusServiceUnavailable
	feed, err = plugin.fetchFresh(context.Background(), feedURL, nil)
	if err != nil || len(feed.Items) != 1 || feed.Items[0].ID != "9" {
		t.Fatalf("主页读不到时应退回 FxTwitter：%+v %v", feed, err)
	}

	fxStatus = http.StatusNotFound
	_, err = plugin.fetchFresh(context.Background(), feedURL, withToken)
	if err == nil || !strings.Contains(err.Error(), "额度用完") || !strings.Contains(err.Error(), "x.com 主页: 返回状态 503") || !strings.Contains(err.Error(), "FxTwitter 接口返回 404") {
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
