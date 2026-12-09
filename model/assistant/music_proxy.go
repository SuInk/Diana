// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SuInk/diana/model/netproxy"
)

// 音乐插件自己不再配代理：QQ 音乐的 CDN 按出口 IP 拒绝海外请求（403、空正文），
// 要绕过只能让请求经中国大陆出口出站，这交给系统设置里的全局「网络代理」和用户
// 代理软件的规则。这里只负责把出口相关的失败翻成能照着做的提示。

// MusicProxyStatus 告诉设置页代理实际落在哪：地址只给协议、主机和端口，不回显账号密码。
type MusicProxyStatus struct {
	OK      bool   `json:"ok"`
	Address string `json:"address,omitempty"`
	Message string `json:"message"`
}

// ProxyStatus 只看配置，不发请求；代理通不通看各家曲库的下载实测。
func (p *MusicPlugin) ProxyStatus() MusicProxyStatus {
	if !netproxy.Configured() {
		return MusicProxyStatus{OK: true, Message: "未配置网络代理，所有曲库直连"}
	}
	raw := netproxy.URL()
	if raw == "" {
		return MusicProxyStatus{Message: "系统设置里的网络代理地址格式不对，曲库请求会失败"}
	}
	address := netproxy.Address(raw)
	return MusicProxyStatus{OK: true, Address: address, Message: fmt.Sprintf("曲库请求经网络代理 %s 出站，走不走代理由代理软件的规则决定；本机和局域网的自建 API 直连", address)}
}

// musicQQHost 认 QQ 音乐用到的域名：接口在 u.y.qq.com，音频在
// ws/isure/dl.stream.qqmusic.qq.com，分享短链在 c6.y.qq.com，都在 qq.com 下面。
func musicQQHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "qq.com" || strings.HasSuffix(host, ".qq.com")
}

// musicProxied 说明发往这个域名的请求会不会交给全局代理。
func musicProxied(host string) bool {
	return netproxy.Configured() && !netproxy.Local(host)
}

// noteMusicProxyProblem 把代理相关的失败翻成能照着做的一句话，只记第一次。
func noteMusicProxyProblem(ctx context.Context, endpoint string, status int, transportErr error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return
	}
	proxied := musicProxied(parsed.Hostname())
	switch {
	case proxied && transportErr != nil:
		// *url.Error 会带出完整请求地址，QQ CDN 地址里有 vkey 和 Cookie 主人的 uin；
		// 这段提示会进工具结果、可能被转述到群里，只留底层原因。
		cause := transportErr
		var urlErr *url.Error
		if errors.As(transportErr, &urlErr) && urlErr.Err != nil {
			cause = urlErr.Err
		}
		recordMusicProxyProblem(ctx, fmt.Sprintf("经网络代理请求失败，代理可能连不上或拒绝转发：%v", cause))
	case proxied && status == http.StatusForbidden:
		recordMusicProxyProblem(ctx, "已经过网络代理，但 CDN 仍返回 403，代理出口不在中国大陆（检查代理软件是否让 qq.com 走了中国大陆节点）；香港、新加坡、日本等出口不一定能绕过，请换中国大陆出口的代理")
	case !proxied && status == http.StatusForbidden && musicQQHost(parsed.Hostname()):
		recordMusicProxyProblem(ctx, "QQ 音乐 CDN 返回 403，部署机出口不在中国大陆时会被拒绝，可在系统设置的“网络代理”里配置代理，并让代理软件对 qq.com 走中国大陆节点")
	}
}
