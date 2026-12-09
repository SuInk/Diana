// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/netguard"
)

const (
	resolverProxyScopeAll      = "all"
	resolverProxyScopeDomestic = "domestic"
)

type resolverLinkPlatformKey struct{}

// withResolverLinkPlatform 记下正在解析的链接属于哪个平台（resolverPlatforms 的 key，
// 认不出时为空）。之后这条链接引出的请求按它决定走不走解析代理。
func withResolverLinkPlatform(ctx context.Context, platform string) context.Context {
	return context.WithValue(ctx, resolverLinkPlatformKey{}, platform)
}

func resolverProxyScope(ctx context.Context) string {
	if credentialFromContext(ctx, func(c resolverCredentials) string { return c.ProxyScope }) == resolverProxyScopeDomestic {
		return resolverProxyScopeDomestic
	}
	return resolverProxyScopeAll
}

// resolverProxyCovers 判断发往 target 的请求要不要走解析代理（前提是配了代理）。
//
// 「全部平台」一律走；「仅国内平台」看链接所属平台：链接是 B 站，它的接口、短链和
// 各家 CDN 直链都走代理，不必维护 CDN 域名清单。没有链接上下文的调用（如 B 站动态
// 订阅）退回按 target 自身的域名认平台。
func resolverProxyCovers(ctx context.Context, target string) bool {
	if resolverProxyScope(ctx) != resolverProxyScopeDomestic {
		return true
	}
	platform, linked := ctx.Value(resolverLinkPlatformKey{}).(string)
	if !linked {
		if parsed, err := url.Parse(target); err == nil {
			platform, _ = platformKeyAndLabel(parsed.Hostname())
		}
	}
	return slices.Contains(resolverDomesticPlatforms, platform)
}

// resolverHTTPClient 给链接解析自己发的请求（平台接口、短链跳转、媒体直链下载）建客户端。
//
// 配了「解析代理」（或 DIANA_RESOLVER_PROXY）就按「解析代理范围」经它出站，和 yt-dlp
// 的 --proxy 走同一个出口；没配或不在范围内就直连。以前只有 yt-dlp 带代理，部署在
// 海外的实例直连 B 站接口拿到 412，CDN 直链也常超时。
//
// 地址填错时范围内的请求直接报代理错误，代理连不上时也照样失败，不悄悄改成直连：
// 直连的结果正是用户最初看到的 412，看上去会像代理没生效。目标地址仍按公网规则校验，
// 只有连代理这一跳放行。
func resolverHTTPClient(ctx context.Context, timeout time.Duration) *http.Client {
	raw := strings.TrimSpace(resolverProxyURL(ctx))
	if raw == "" {
		return netguard.NewPublicHTTPClient(timeout)
	}
	proxy, err := parseProxyURL("解析代理", raw)
	return netguard.NewPublicHTTPClientVia(timeout, func(req *http.Request) (*url.URL, error) {
		if !resolverProxyCovers(ctx, req.URL.String()) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return proxy, nil
	})
}
