// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

// X 时间线有三个来源，按顺序试，前一个拿不到就换下一个：
//
//  1. X 官方 API：填了 Bearer Token 才用。按量计费，同一条推文在一个 UTC 自然日里
//     只计一次费，所以每次直接取最新几条，不靠 since_id 省钱。
//  2. x.com 公开主页：不用登录也不用浏览器。页面是服务端渲染的，最近几条原创（含引用）
//     连同完整数据一起嵌在 HTML 里；纯转推不在其中。
//  3. FxTwitter 公共接口：什么都不用配，但不稳定，同一个账号也时好时坏。
//
// 订阅里存的仍是 FxTwitter 地址，它只用来认出「这是一个 X 账号」；换来源不改订阅。
const (
	rssWatchSettingXBearerToken = "x_api_bearer_token"

	xAPIBase             = "https://api.x.com/2"
	xAPITimelinePageSize = 10
)

// defaultTwitterFeedHandle 认出按 X 账号建的订阅（默认 FxTwitter 地址），返回账号名。
// 用户自己填的 FxTwitter 兼容实例不走多来源，照原地址抓。
func defaultTwitterFeedHandle(feedURL string) string {
	parsed, err := url.Parse(feedURL)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "api.fxtwitter.com") {
		return ""
	}
	return twitterHandleFromStatusesURL(feedURL)
}

func (p *RSSWatchPlugin) fetchTwitterTimeline(ctx context.Context, feedURL, handle string, settings SettingValues) (parsedFeed, error) {
	var failures []string
	if token := strings.TrimSpace(settings.String(rssWatchSettingXBearerToken, "")); token != "" {
		secretmask.Register(token)
		feed, err := p.fetchTwitterOfficial(ctx, handle, token)
		if err == nil {
			return titledTwitterFeed(feed, handle), nil
		}
		failures = append(failures, "X 官方 API: "+err.Error())
	}
	feed, err := p.fetchTwitterProfilePage(ctx, handle)
	if err == nil {
		return titledTwitterFeed(feed, handle), nil
	}
	failures = append(failures, "x.com 主页: "+err.Error())
	feed, err = p.fetchHTTPFeed(ctx, feedURL)
	if err == nil {
		return feed, nil
	}
	failures = append(failures, err.Error())
	return parsedFeed{}, errors.New(strings.Join(failures, "；"))
}

// titledTwitterFeed 标题用订阅的账号，不取第一条的作者：第一条常常是转推。
func titledTwitterFeed(feed parsedFeed, handle string) parsedFeed {
	feed.Title = "@" + handle
	return feed
}

// ---- 统一的推文结构 ----

// xTimelinePost 是三个来源共用的中间形态，转成 feed 条目的规则只写一份。
type xTimelinePost struct {
	ID           string
	URL          string
	Text         string
	PublishedAt  time.Time
	AuthorName   string
	AuthorHandle string
	// Repost 表示这是订阅的账号转推的别人的推文：Author 是原作者。
	Repost bool
	Photos []string
	Videos []rssWatchVideo
	Quote  *xTimelinePost
}

func twitterPostsFeed(posts []xTimelinePost) parsedFeed {
	feed := parsedFeed{Items: make([]rssWatchItem, 0, len(posts))}
	for _, post := range posts {
		if item, ok := twitterPostItem(post); ok {
			feed.Items = append(feed.Items, item)
		}
	}
	return feed
}

func twitterPostItem(post xTimelinePost) (rssWatchItem, bool) {
	id := strings.TrimSpace(post.ID)
	if id == "" {
		return rssWatchItem{}, false
	}
	text := strings.TrimSpace(post.Text)
	author := strings.TrimSpace(post.AuthorName)
	if handle := strings.TrimSpace(post.AuthorHandle); handle != "" && author == "" {
		author = "@" + handle
	}
	// 普通转推在时间线里和原创平级，作者是原作者。推送抬头写的是订阅的账号，不在
	// 正文里写明的话，转推就像是订阅的人自己发的：生产 11-16 订阅 @mizorewww，转推的
	// @qian_crypto 那条被当成本人发的推了。引用推文则带着自己的正文和媒体，在下面展开。
	if post.Repost {
		original := strings.TrimSpace(post.AuthorHandle)
		if original != "" {
			original = "@" + original
		} else {
			original = firstNonEmpty(author, "原作者")
		}
		text = "转推 " + original + "：\n" + text
	}
	images := append([]string(nil), post.Photos...)
	videos := append([]rssWatchVideo(nil), post.Videos...)
	if quote := post.Quote; quote != nil {
		quoteText := strings.TrimSpace(quote.Text)
		quoteLink := strings.TrimSpace(quote.URL)
		if quoteText != "" || quoteLink != "" {
			quoteAuthor := strings.TrimSpace(quote.AuthorName)
			if handle := strings.TrimSpace(quote.AuthorHandle); handle != "" {
				quoteAuthor = "@" + handle
			}
			text += "\n\n引用推文 " + quoteAuthor + "\n" + quoteText + "\n" + quoteLink
			images = append(images, quote.Photos...)
			videos = append(videos, quote.Videos...)
		}
	}
	// X 帖子没有标题。以前拿正文前 120 字加「...」充当标题，和正文开头对不上，
	// 原文推送时把这段又发了一遍。
	return rssWatchItem{
		ID:          id,
		Link:        strings.TrimSpace(post.URL),
		Author:      author,
		Content:     text,
		PublishedAt: post.PublishedAt,
		Images:      images,
		Videos:      videos,
	}, true
}

func xStatusURL(handle, id string) string {
	if handle == "" {
		handle = "i/web"
	}
	return "https://x.com/" + handle + "/status/" + id
}

// sortTwitterPosts 新的在前。来源给的顺序大体如此，但置顶、自回复串会打乱它，
// 而游标逻辑认的是第一条。
func sortTwitterPosts(posts []xTimelinePost) []xTimelinePost {
	seen := map[string]bool{}
	out := posts[:0]
	for _, post := range posts {
		if post.ID == "" || seen[post.ID] {
			continue
		}
		seen[post.ID] = true
		out = append(out, post)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PublishedAt.After(out[j].PublishedAt) })
	return out
}

// ---- x.com 公开主页 ----

// fetchTwitterProfilePage 取 x.com/<账号> 的 HTML，从里面嵌着的查询结果里读时间线。
func (p *RSSWatchPlugin) fetchTwitterProfilePage(ctx context.Context, handle string) (parsedFeed, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://x.com/"+url.PathEscape(handle), nil)
	if err != nil {
		return parsedFeed{}, err
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "Diana-RSS/0.1")
	resp, err := p.client.Do(req)
	if err != nil {
		return parsedFeed{}, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	// 账号不存在时是 404。措辞避开「HTTP 404」，理由同 feedFetchStatusError：后面还有
	// FxTwitter 兜底，这一步的状态码不代表整个源失效。
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parsedFeed{}, fmt.Errorf("返回状态 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maximumRSSBodyBytes))
	if err != nil {
		return parsedFeed{}, fmt.Errorf("读取页面失败: %w", err)
	}
	return parseXProfilePage(body, handle)
}

// xPageQueryValue 匹配页面里随 HTML 流式下发的查询结果：形如 value:"{\"data\":...}" 的
// JS 字符串字面量。
var xPageQueryValue = regexp.MustCompile(`value:"((?:[^"\\]|\\.)*)"`)

// parseXProfilePage 在页面里找主页时间线那份查询结果。页面里同时嵌着资料卡等别的
// 查询，按内容认，不按出现顺序。
func parseXProfilePage(body []byte, handle string) (parsedFeed, error) {
	for _, match := range xPageQueryValue.FindAllSubmatch(body, -1) {
		document, ok := decodeJSStringLiteral(match[1])
		if !ok || !strings.Contains(document, "profile_user_originals_timeline") {
			continue
		}
		var payload xPageResponse
		if err := json.Unmarshal([]byte(document), &payload); err != nil {
			return parsedFeed{}, fmt.Errorf("解析时间线失败: %w", err)
		}
		timeline := payload.Data.User.Result.Timeline
		if timeline == nil {
			continue
		}
		var posts []xTimelinePost
		for _, instruction := range timeline.Timeline.Instructions {
			// 置顶在单独的指令里，常常是很久以前的推，排进来会打乱游标。
			if instruction.Typename != "TimelineAddEntries" {
				continue
			}
			for _, entry := range instruction.Entries {
				if strings.HasPrefix(entry.EntryID, "promoted") {
					continue
				}
				post, ok := xPageTweetPost(entry.Content.Content.TweetResults.Result, true)
				if ok && strings.EqualFold(post.AuthorHandle, handle) {
					posts = append(posts, post)
				}
			}
		}
		// 空时间线当失败交给下一个来源：没发过原创的账号很少见，更可能是 X 对未登录
		// 访客收紧了，静默返回空会让订阅一直「没有新内容」。
		if len(posts) == 0 {
			return parsedFeed{}, errors.New("页面里的时间线是空的")
		}
		return twitterPostsFeed(sortTwitterPosts(posts)), nil
	}
	return parsedFeed{}, errors.New("页面里没有时间线（账号受保护、被封，或 X 改了页面结构）")
}

// decodeJSStringLiteral 把 JS 双引号字符串的内容还原成文本。和 JSON 字符串只差
// \xHH 与 \' 两种转义，先换成 JSON 认的写法再交给 encoding/json。
func decodeJSStringLiteral(raw []byte) (string, bool) {
	var normalized strings.Builder
	normalized.Grow(len(raw) + 2)
	normalized.WriteByte('"')
	for index := 0; index < len(raw); index++ {
		if raw[index] != '\\' || index+1 >= len(raw) {
			normalized.WriteByte(raw[index])
			continue
		}
		switch next := raw[index+1]; {
		case next == '\'':
			normalized.WriteByte('\'')
		case next == 'x' && index+3 < len(raw):
			normalized.WriteString(`\u00`)
			normalized.Write(raw[index+2 : index+4])
			index += 2
		default:
			normalized.WriteByte('\\')
			normalized.WriteByte(next)
		}
		index++
	}
	normalized.WriteByte('"')
	var text string
	if err := json.Unmarshal([]byte(normalized.String()), &text); err != nil {
		return "", false
	}
	return text, true
}

type xPageResponse struct {
	Data struct {
		User struct {
			Result struct {
				Timeline *struct {
					Timeline struct {
						Instructions []struct {
							Typename string `json:"__typename"`
							Entries  []struct {
								EntryID string `json:"entry_id"`
								Content struct {
									Content struct {
										TweetResults struct {
											Result *xPageTweet `json:"result"`
										} `json:"tweet_results"`
									} `json:"content"`
								} `json:"content"`
							} `json:"entries"`
						} `json:"instructions"`
					} `json:"timeline"`
				} `json:"profile_user_originals_timeline"`
			} `json:"result"`
		} `json:"user_result_by_screen_name"`
	} `json:"data"`
}

type xPageTweet struct {
	Typename string      `json:"__typename"`
	RestID   string      `json:"rest_id"`
	Tweet    *xPageTweet `json:"tweet"`
	Core     struct {
		UserResults struct {
			Result struct {
				Core struct {
					Name       string `json:"name"`
					ScreenName string `json:"screen_name"`
				} `json:"core"`
			} `json:"result"`
		} `json:"user_results"`
	} `json:"core"`
	Details struct {
		FullText    string `json:"full_text"`
		CreatedAtMS int64  `json:"created_at_ms"`
	} `json:"details"`
	NoteTweet struct {
		NoteTweetResults struct {
			Result struct {
				Text      string `json:"text"`
				EntitySet struct {
					URLs []xPageURL `json:"urls"`
				} `json:"entity_set"`
			} `json:"result"`
		} `json:"note_tweet_results"`
	} `json:"note_tweet"`
	URLEntities   []xPageURL   `json:"url_entities"`
	MediaEntities []xPageMedia `json:"media_entities2"`
	Quoted        *struct {
		Result *xPageTweet `json:"result"`
	} `json:"quoted_tweet_results"`
}

type xPageURL struct {
	URL         string `json:"url"`
	ExpandedURL string `json:"expanded_url"`
}

type xPageMedia struct {
	Type          string `json:"type"`
	MediaURLHTTPS string `json:"media_url_https"`
	VideoInfo     struct {
		Variants []struct {
			Bitrate     int    `json:"bitrate"`
			ContentType string `json:"content_type"`
			URL         string `json:"url"`
		} `json:"variants"`
	} `json:"video_info"`
}

var xShortLink = regexp.MustCompile(`\s*https://t\.co/[A-Za-z0-9]+`)

// xPageTweetPost 转一条推文；expand 为真时展开一层引用。
func xPageTweetPost(tweet *xPageTweet, expand bool) (xTimelinePost, bool) {
	if tweet == nil {
		return xTimelinePost{}, false
	}
	if tweet.Tweet != nil && tweet.Typename == "TweetWithVisibilityResults" {
		tweet = tweet.Tweet
	}
	if tweet.RestID == "" {
		return xTimelinePost{}, false
	}
	names := tweet.Core.UserResults.Result.Core
	// 长推的 full_text 截断在 280 字，全文在 note_tweet 里，短链也各有一套。
	text, links := tweet.Details.FullText, tweet.URLEntities
	if note := tweet.NoteTweet.NoteTweetResults.Result; note.Text != "" {
		text, links = note.Text, note.EntitySet.URLs
	}
	for _, link := range links {
		if link.URL != "" && link.ExpandedURL != "" {
			text = strings.ReplaceAll(text, link.URL, link.ExpandedURL)
		}
	}
	// 剩下的 t.co 是媒体和引用自己的短链：图和引用都单独带上了。
	text = xShortLink.ReplaceAllString(text, "")
	post := xTimelinePost{
		ID:           tweet.RestID,
		URL:          xStatusURL(names.ScreenName, tweet.RestID),
		Text:         strings.TrimSpace(text),
		AuthorName:   names.Name,
		AuthorHandle: names.ScreenName,
	}
	if tweet.Details.CreatedAtMS > 0 {
		post.PublishedAt = time.UnixMilli(tweet.Details.CreatedAtMS).UTC()
	}
	for _, item := range tweet.MediaEntities {
		switch item.Type {
		case "photo":
			if item.MediaURLHTTPS != "" {
				post.Photos = append(post.Photos, item.MediaURLHTTPS)
			}
		case "video", "animated_gif":
			best, bitrate := "", -1
			for _, variant := range item.VideoInfo.Variants {
				if variant.ContentType == "video/mp4" && variant.URL != "" && variant.Bitrate > bitrate {
					best, bitrate = variant.URL, variant.Bitrate
				}
			}
			if best != "" {
				post.Videos = append(post.Videos, rssWatchVideo{URL: best, ThumbnailURL: item.MediaURLHTTPS})
			}
		}
	}
	if expand && tweet.Quoted != nil {
		if quote, ok := xPageTweetPost(tweet.Quoted.Result, false); ok {
			post.Quote = &quote
		}
	}
	return post, true
}

// ---- X 官方 API ----

var xAPIUserIDs sync.Map // 小写账号名 → 数字 ID；用户名换 ID 也计费，进程内记住

func (p *RSSWatchPlugin) fetchTwitterOfficial(ctx context.Context, handle, token string) (parsedFeed, error) {
	key := strings.ToLower(handle)
	userID, _ := xAPIUserIDs.Load(key)
	id, _ := userID.(string)
	if id == "" {
		var lookup struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := p.xAPIGet(ctx, token, "/users/by/username/"+url.PathEscape(handle), nil, &lookup); err != nil {
			return parsedFeed{}, err
		}
		if lookup.Data.ID == "" {
			return parsedFeed{}, fmt.Errorf("X 上找不到账号 @%s", handle)
		}
		id = lookup.Data.ID
		xAPIUserIDs.Store(key, id)
	}
	query := url.Values{
		"max_results":  {fmt.Sprint(xAPITimelinePageSize)},
		"exclude":      {"replies"},
		"tweet.fields": {"created_at,author_id,note_tweet,referenced_tweets,attachments,entities"},
		"expansions":   {"author_id,attachments.media_keys,referenced_tweets.id,referenced_tweets.id.author_id,referenced_tweets.id.attachments.media_keys"},
		"media.fields": {"type,url,preview_image_url,variants"},
		"user.fields":  {"name,username"},
	}
	var timeline xAPITimelineResponse
	if err := p.xAPIGet(ctx, token, "/users/"+id+"/tweets", query, &timeline); err != nil {
		return parsedFeed{}, err
	}
	return timeline.feed(), nil
}

func (p *RSSWatchPlugin) xAPIGet(ctx context.Context, token, path string, query url.Values, out any) error {
	endpoint := xAPIBase + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "Diana-RSS/0.1")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maximumRSSBodyBytes))
	if err != nil {
		return fmt.Errorf("读取响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return xAPIStatusError(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	return nil
}

// xAPIStatusError 把官方 API 的失败说成能照着做的话。措辞避开「HTTP 404」：
// 那几个字会让任务按「源已失效」退避到 6 小时，而这里的失败多半是额度或令牌的事。
func xAPIStatusError(status int, body []byte) error {
	var problem struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &problem)
	detail := firstNonEmpty(problem.Detail, problem.Title)
	if detail == "" && len(problem.Errors) > 0 {
		detail = problem.Errors[0].Message
	}
	hint := ""
	switch status {
	case http.StatusUnauthorized:
		hint = "Bearer Token 无效或已撤销"
	case http.StatusPaymentRequired:
		hint = "账户额度用完了，到 X 开发者后台充值"
	case http.StatusForbidden:
		hint = "这个应用没有读取权限"
	case http.StatusTooManyRequests:
		hint = "触发限流，稍后再试"
	}
	parts := []string{fmt.Sprintf("返回状态 %d", status)}
	for _, part := range []string{hint, detail} {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return errors.New(strings.Join(parts, "："))
}

type xAPITweet struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
	AuthorID  string `json:"author_id"`
	NoteTweet struct {
		Text string `json:"text"`
	} `json:"note_tweet"`
	ReferencedTweets []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"referenced_tweets"`
	Attachments struct {
		MediaKeys []string `json:"media_keys"`
	} `json:"attachments"`
	Entities struct {
		URLs []struct {
			URL         string `json:"url"`
			ExpandedURL string `json:"expanded_url"`
			MediaKey    string `json:"media_key"`
		} `json:"urls"`
	} `json:"entities"`
}

type xAPIMedia struct {
	MediaKey        string `json:"media_key"`
	Type            string `json:"type"`
	URL             string `json:"url"`
	PreviewImageURL string `json:"preview_image_url"`
	Variants        []struct {
		BitRate     int    `json:"bit_rate"`
		ContentType string `json:"content_type"`
		URL         string `json:"url"`
	} `json:"variants"`
}

type xAPITimelineResponse struct {
	Data     []xAPITweet `json:"data"`
	Includes struct {
		Users []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Username string `json:"username"`
		} `json:"users"`
		Tweets []xAPITweet `json:"tweets"`
		Media  []xAPIMedia `json:"media"`
	} `json:"includes"`
}

func (response xAPITimelineResponse) feed() parsedFeed {
	type userNames struct{ name, handle string }
	users := map[string]userNames{}
	for _, user := range response.Includes.Users {
		users[user.ID] = userNames{name: user.Name, handle: user.Username}
	}
	tweets := map[string]xAPITweet{}
	for _, tweet := range response.Includes.Tweets {
		tweets[tweet.ID] = tweet
	}
	media := map[string]xAPIMedia{}
	for _, item := range response.Includes.Media {
		media[item.MediaKey] = item
	}
	convert := func(tweet xAPITweet) xTimelinePost {
		author := users[tweet.AuthorID]
		text := firstNonEmpty(tweet.NoteTweet.Text, tweet.Text)
		for _, link := range tweet.Entities.URLs {
			replacement := link.ExpandedURL
			if link.MediaKey != "" {
				replacement = ""
			}
			if link.URL != "" {
				text = strings.ReplaceAll(text, link.URL, replacement)
			}
		}
		published, _ := time.Parse(time.RFC3339, tweet.CreatedAt)
		post := xTimelinePost{
			ID:           tweet.ID,
			URL:          xStatusURL(author.handle, tweet.ID),
			Text:         strings.TrimSpace(html.UnescapeString(text)),
			PublishedAt:  published.UTC(),
			AuthorName:   author.name,
			AuthorHandle: author.handle,
		}
		for _, key := range tweet.Attachments.MediaKeys {
			item, ok := media[key]
			if !ok {
				continue
			}
			switch item.Type {
			case "photo":
				if item.URL != "" {
					post.Photos = append(post.Photos, item.URL)
				}
			case "video", "animated_gif":
				best, bitrate := "", -1
				for _, variant := range item.Variants {
					if variant.ContentType == "video/mp4" && variant.URL != "" && variant.BitRate > bitrate {
						best, bitrate = variant.URL, variant.BitRate
					}
				}
				if best != "" {
					post.Videos = append(post.Videos, rssWatchVideo{URL: best, ThumbnailURL: item.PreviewImageURL})
				}
			}
		}
		return post
	}
	posts := make([]xTimelinePost, 0, len(response.Data))
	for _, tweet := range response.Data {
		post := convert(tweet)
		for _, ref := range tweet.ReferencedTweets {
			referenced, ok := tweets[ref.ID]
			if !ok {
				continue
			}
			switch ref.Type {
			case "retweeted":
				original := convert(referenced)
				original.ID, original.PublishedAt, original.Repost = post.ID, post.PublishedAt, true
				post = original
			case "quoted":
				quote := convert(referenced)
				post.Quote = &quote
			}
		}
		posts = append(posts, post)
	}
	return twitterPostsFeed(sortTwitterPosts(posts))
}
