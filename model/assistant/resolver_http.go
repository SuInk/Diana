// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SuInk/diana/model/netguard"
)

// resolverHTTPClient 给链接解析自己发的请求（平台接口、短链跳转、媒体直链下载）建客户端。
//
// 配了「解析代理」（或 DIANA_RESOLVER_PROXY）就全部经它出站，和 yt-dlp 的 --proxy
// 走同一个出口；没配就直连。以前只有 yt-dlp 带代理，部署在海外的实例直连 B 站接口
// 拿到 412，CDN 直链也常超时。
//
// 地址填错时每个请求都直接报代理错误，代理连不上时也照样失败，不悄悄改成直连：
// 直连的结果正是用户最初看到的 412，看上去会像代理没生效。目标地址仍按公网规则校验，
// 只有连代理这一跳放行。
func resolverHTTPClient(ctx context.Context, timeout time.Duration) *http.Client {
	raw := strings.TrimSpace(resolverProxyURL(ctx))
	if raw == "" {
		return netguard.NewPublicHTTPClient(timeout)
	}
	proxy, err := parseProxyURL("解析代理", raw)
	return netguard.NewPublicHTTPClientVia(timeout, func(*http.Request) (*url.URL, error) {
		if err != nil {
			return nil, err
		}
		return proxy, nil
	})
}
