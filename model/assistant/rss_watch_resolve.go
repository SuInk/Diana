// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"

	"github.com/SuInk/diana/internal/secretmask"
)

// RSSWatchResolvedSource 是 WebUI「粘贴链接」识别出的一个订阅来源：用户随手贴的
// 推特主页、B 站空间或网站首页，整理成订阅表单认的写法，再附上 Feed 名称和
// 最近几条标题，让人在保存前看到订上的到底是什么。
type RSSWatchResolvedSource struct {
	// Kind 决定填进表单的哪一栏：twitter、bilibili 或 rss。
	Kind string `json:"kind"`
	// Value 是交回创建接口的写法：推特填用户名，B 站原样保留，RSS 填发现到的 Feed 地址。
	Value   string   `json:"value"`
	Source  string   `json:"source"`
	Handle  string   `json:"handle,omitempty"`
	FeedURL string   `json:"feed_url"`
	Name    string   `json:"name,omitempty"`
	Recent  []string `json:"recent,omitempty"`
}

const (
	rssResolveRecentTitles = 3
	// 网站首页里找 Feed 时最多试这么多个候选地址：页面声明的加上常见路径，
	// 再多就是在瞎猜，也拖慢识别。
	rssResolveMaxCandidates = 8
)

// 推特主页链接里这些路径不是用户名。
var twitterReservedPaths = map[string]struct{}{
	"home": {}, "explore": {}, "i": {}, "search": {}, "notifications": {}, "messages": {},
	"settings": {}, "intent": {}, "hashtag": {}, "share": {}, "compose": {}, "login": {},
}

// 网站首页没有声明 Feed 时按这个顺序试常见路径。
var commonFeedPaths = []string{"/feed", "/rss", "/feed.xml", "/rss.xml", "/atom.xml", "/index.xml"}

// ResolveRSSWatchSource 识别一个随手粘贴的来源：推特和 B 站按链接形状直接认，
// 其余当网址处理——本身是 Feed 就用它，是网页就在页面里找它声明的 RSS/Atom，
// 再找不到就试常见路径。每种都实际抓一次，保证识别出来的来源能订上。
func (r *Runtime) ResolveRSSWatchSource(ctx context.Context, profileID, raw string) (RSSWatchResolvedSource, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RSSWatchResolvedSource{}, fmt.Errorf("请粘贴链接或账号")
	}
	event := MessageEvent{ProfileID: strings.TrimSpace(profileID)}
	pluginValue, settings, enabled := r.plugins.PluginWithSettingsForGroup(rssWatchPluginID, r.pluginOverridesForEvent(event), r.pluginSettingOverridesForEvent(event))
	plugin, ok := pluginValue.(*RSSWatchPlugin)
	if !enabled || !ok {
		return RSSWatchResolvedSource{}, fmt.Errorf("RSS 与社交订阅插件未启用")
	}
	ctx = r.withBilibiliFeedCredentials(ctx, event)
	resolved, err := classifyRSSWatchInput(raw)
	if err != nil {
		return RSSWatchResolvedSource{}, err
	}
	var feed parsedFeed
	if resolved.Kind == "rss" {
		resolved.FeedURL, feed, err = plugin.discoverFeed(ctx, resolved.FeedURL, settings)
		resolved.Value = resolved.FeedURL
	} else {
		feed, err = plugin.fetchFresh(ctx, resolved.FeedURL, settings)
	}
	if err != nil {
		return RSSWatchResolvedSource{}, err
	}
	resolved.Name = feed.Title
	for _, item := range feed.Items {
		if len(resolved.Recent) == rssResolveRecentTitles {
			break
		}
		if title := firstNonEmpty(item.Title, cleanFeedText(item.Content, 80)); title != "" {
			resolved.Recent = append(resolved.Recent, title)
		}
	}
	return resolved, nil
}

// classifyRSSWatchInput 只看写法，不联网：B 站来源、推特账号，剩下的都当网址。
// 没写协议的域名补 https，方便直接贴「sspai.com」这种。
func classifyRSSWatchInput(raw string) (RSSWatchResolvedSource, error) {
	if source, ok, err := bilibiliSourceFromInput(raw); ok {
		if err != nil {
			return RSSWatchResolvedSource{}, err
		}
		return RSSWatchResolvedSource{Kind: "bilibili", Value: raw, Source: source.Source, Handle: source.Handle, FeedURL: source.FeedURL}, nil
	}
	if handle, ok := twitterHandleFromInput(raw); ok {
		feedURL, err := twitterFeedURL(handle)
		if err != nil {
			return RSSWatchResolvedSource{}, err
		}
		return RSSWatchResolvedSource{Kind: "twitter", Value: handle, Source: "twitter", Handle: handle, FeedURL: feedURL}, nil
	}
	if !strings.Contains(raw, "://") && strings.Contains(raw, ".") && !strings.ContainsAny(raw, " \t") {
		raw = "https://" + raw
	}
	feedURL, err := normalizeRSSURL(raw)
	if err != nil {
		return RSSWatchResolvedSource{}, fmt.Errorf("认不出这个来源：请粘贴网站或 Feed 链接、X 主页链接、@用户名，或 B 站空间、直播间、番剧链接")
	}
	return RSSWatchResolvedSource{Kind: "rss", Value: feedURL, Source: "rss", FeedURL: feedURL}, nil
}

// twitterHandleFromInput 认 @handle 和 x.com / twitter.com 的主页链接。不带 @ 的
// 裸词不认：它和随手写的网站名分不开。
func twitterHandleFromInput(raw string) (string, bool) {
	if strings.HasPrefix(raw, "@") {
		handle, err := normalizeTwitterHandle(raw)
		return handle, err == nil
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(parsed.Hostname(), "www."), "mobile."))
	if host != "x.com" && host != "twitter.com" {
		return "", false
	}
	first := strings.Split(strings.Trim(parsed.Path, "/"), "/")[0]
	if _, reserved := twitterReservedPaths[strings.ToLower(first)]; reserved {
		return "", false
	}
	handle, err := normalizeTwitterHandle(first)
	return handle, err == nil
}

// discoverFeed 从一个网址找到能订的 Feed：网址本身是 Feed 就直接用；是网页就按
// 页面 <link rel="alternate"> 声明的顺序试，最后试站点根下的常见路径。
func (p *RSSWatchPlugin) discoverFeed(ctx context.Context, pageURL string, settings SettingValues) (string, parsedFeed, error) {
	timeout := time.Duration(max(5, settings.Int(rssWatchSettingTimeout, 20))) * time.Second
	pageCtx, cancel := context.WithTimeout(ctx, timeout)
	// 和 fetchFresh 一样：地址里可能带令牌，报错前遮掉。
	secretmask.RegisterURL(pageURL)
	body, finalURL, err := p.fetchBody(pageCtx, pageURL, "application/rss+xml, application/atom+xml, text/html;q=0.9, */*;q=0.5")
	cancel()
	if err != nil {
		return "", parsedFeed{}, secretmask.Error(err)
	}
	if feed, err := parseRSSOrAtom(body); err == nil {
		return pageURL, feed, nil
	}
	candidates := feedLinksFromHTML(body, finalURL)
	for _, path := range commonFeedPaths {
		candidates = append(candidates, (&url.URL{Scheme: finalURL.Scheme, Host: finalURL.Host, Path: path}).String())
	}
	tried := map[string]struct{}{pageURL: {}, finalURL.String(): {}}
	attempts := 0
	for _, candidate := range candidates {
		if attempts == rssResolveMaxCandidates {
			break
		}
		if _, done := tried[candidate]; done {
			continue
		}
		tried[candidate] = struct{}{}
		attempts++
		if feed, err := p.fetchFresh(ctx, candidate, settings); err == nil {
			return candidate, feed, nil
		}
	}
	return "", parsedFeed{}, fmt.Errorf("这个网页里没找到 RSS/Atom 地址：可以在网站上找找“RSS”“订阅”图标，把 Feed 链接贴过来")
}

// feedLinksFromHTML 取页面 <link rel="alternate"> 里声明的 RSS/Atom 地址，按出现
// 顺序、相对地址按页面最终地址补全。
func feedLinksFromHTML(body []byte, base *url.URL) []string {
	tokenizer := xhtml.NewTokenizer(bytes.NewReader(body))
	var links []string
	for {
		switch tokenizer.Next() {
		case xhtml.ErrorToken:
			return links
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, hasAttr := tokenizer.TagName()
			if string(name) == "body" {
				return links
			}
			if string(name) != "link" || !hasAttr {
				continue
			}
			var rel, kind, href string
			for {
				key, value, more := tokenizer.TagAttr()
				switch strings.ToLower(string(key)) {
				case "rel":
					rel = strings.ToLower(string(value))
				case "type":
					kind = strings.ToLower(strings.TrimSpace(string(value)))
				case "href":
					href = strings.TrimSpace(string(value))
				}
				if !more {
					break
				}
			}
			if href == "" || !strings.Contains(rel, "alternate") {
				continue
			}
			if kind != "application/rss+xml" && kind != "application/atom+xml" && kind != "application/xml" && kind != "text/xml" {
				continue
			}
			if ref, err := base.Parse(href); err == nil && (ref.Scheme == "http" || ref.Scheme == "https") {
				links = append(links, ref.String())
			}
		}
	}
}
