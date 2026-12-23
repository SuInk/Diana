// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// hotlinkReferers 是图片域名和站点域名不同的常见图床，Referer 要填站点。
var hotlinkReferers = map[string]string{
	"pximg.net":     "https://www.pixiv.net/",
	"sinaimg.cn":    "https://weibo.com/",
	"hdslb.com":     "https://www.bilibili.com/",
	"zhimg.com":     "https://www.zhihu.com/",
	"xhscdn.com":    "https://www.xiaohongshu.com/",
	"doubanio.com":  "https://www.douban.com/",
	"max-c.com":     "https://www.xiaoheihe.cn/",
	"music.126.net": neteaseReferer,
}

// hotlinkHeaders 给没填 Referer 的直链补上来源页和浏览器标识，其余请求头照旧。不认识的
// 域名用图片自己的站点，多数防盗链只查是不是本站。已经填了 Referer 的返回 nil。
func hotlinkHeaders(raw string, headers map[string]string) map[string]string {
	filled := map[string]string{}
	for name, value := range headers {
		filled[strings.ToLower(name)] = value
	}
	link, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || link.Host == "" || filled["referer"] != "" {
		return nil
	}
	referer := link.Scheme + "://" + link.Host + "/"
	host := strings.ToLower(link.Hostname())
	for domain, site := range hotlinkReferers {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			referer = site
		}
	}
	out := maps.Clone(headers)
	if out == nil {
		out = map[string]string{}
	}
	out["Referer"] = referer
	if filled["user-agent"] == "" {
		out["User-Agent"] = resolverUserAgent()
	}
	return out
}

// downloadRefused 报告站点是不是拒绝了请求。限流（429）和服务器故障换请求头没有用。
func downloadRefused(err error) bool {
	var status *mediaDownloadStatusError
	return errors.As(err, &status) && (status.code == 401 || status.code == 403 || status.code == 404)
}

// fetchPublicFile 下载公网直链。被拒，或者要图片却拿到别的东西时，补上来源页再取一次：
// 实测只把原因告诉模型，它会换图或放弃，不会自己补请求头。
func fetchPublicFile(ctx context.Context, raw string, headers map[string]string, wantImage bool, maxBytes int64) (workspaceMediaPayload, error) {
	payload, err := fetchWorkspaceURL(ctx, raw, headers, maxBytes)
	notImage := err == nil && wantImage && !strings.HasPrefix(agent.SniffMediaType(payload.data), "image/")
	if !notImage && !downloadRefused(err) {
		return payload, err
	}
	retryHeaders := hotlinkHeaders(raw, headers)
	if retryHeaders == nil {
		return payload, err
	}
	if retried, retryErr := fetchWorkspaceURL(ctx, raw, retryHeaders, maxBytes); retryErr == nil {
		return retried, nil
	}
	return payload, err
}
