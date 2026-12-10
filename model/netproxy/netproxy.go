// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package netproxy 管 Diana 唯一的出站代理：系统设置里的「网络代理」。
//
// Diana 自己不做分流规则。配了地址，所有对外请求都交给它，哪些站点走代理、走哪个
// 节点由用户的代理软件（如 Clash 规则）决定；只有本机和局域网地址始终直连——自建
// 接口、本地模型、OneBot 实现大多在这些地址上，绕到代理软件再转回来既慢又常常不通。
package netproxy

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/gorilla/websocket"
)

// Mask 代替回显时的代理密码。
const Mask = "******"

type state struct {
	raw   string
	proxy *url.URL
	// err 记地址格式错误，此时 proxy 为 nil。
	err error
}

var current atomic.Pointer[state]

// Configure 换上系统设置里的地址，留空就全部直连。代理只认这一处设置，不读
// HTTPS_PROXY 这类环境变量。返回值是地址格式错误，出错时仍会记下这个状态，
// 让走代理的请求明确失败而不是悄悄直连。
func Configure(saved string) error {
	raw := strings.TrimSpace(saved)
	if raw == "" {
		current.Store(nil)
		return nil
	}
	st := &state{raw: raw}
	st.proxy, st.err = Parse(raw)
	current.Store(st)
	return st.err
}

// Configured 说明当前有没有生效的代理地址（含格式错误的）。
func Configured() bool { return current.Load() != nil }

// URL 返回生效的代理地址原文，给 yt-dlp 这类子进程用；没配或格式不对时为空。
func URL() string {
	if st := current.Load(); st != nil && st.err == nil {
		return st.raw
	}
	return ""
}

// For 给一个请求挑代理：没配或目标在本机、局域网时返回 nil（直连）。
// 地址格式不对时返回错误，请求直接失败。
func For(req *http.Request) (*url.URL, error) {
	st := current.Load()
	if st == nil || req == nil || req.URL == nil || Local(req.URL.Hostname()) {
		return nil, nil
	}
	if st.err != nil {
		return nil, st.err
	}
	return st.proxy, nil
}

// Install 让 http.DefaultTransport（以及从它 Clone 出来的 Transport、http.DefaultClient、
// 没指定 Transport 的 http.Client）和 websocket.DefaultDialer 都按全局代理出站。
// 启动时在建任何客户端之前调用一次。
func Install() {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport.Proxy = For
	}
	websocket.DefaultDialer.Proxy = ForWebSocket
}

// ForWebSocket 是给 gorilla/websocket 拨号用的 For。它自带的代理实现只认 socks5，
// 碰到 socks5h 直接报 unknown scheme；而它的 socks5 本来就把域名交给代理解析，
// 和 socks5h 是同一回事，所以这里把 socks5h 换成 socks5 交给它。
func ForWebSocket(req *http.Request) (*url.URL, error) {
	proxy, err := For(req)
	if err != nil || proxy == nil || proxy.Scheme != "socks5h" {
		return proxy, err
	}
	converted := *proxy
	converted.Scheme = "socks5"
	return &converted, nil
}

// Local 判断目标是不是本机或局域网：这些地址始终直连。
func Local(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() || cgnat.Contains(addr)
	}
	// 不带点的主机名是 Docker 服务名、局域网机器名这类，公网上不存在。
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// cgnat 是运营商级 NAT 段，Tailscale 这类组网也用它，按局域网处理。
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Parse 校验代理地址。报错里不带原文：地址里可能嵌着代理密码。
func Parse(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("代理地址格式不对")
	}
	switch parsed.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("代理地址只支持 http、https、socks5、socks5h")
	}
	if parsed.Hostname() == "" {
		return nil, errors.New("代理地址缺少主机")
	}
	return parsed, nil
}

// Redact 把地址里的密码换成 Mask，用于回显和日志。
func Redact(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.User == nil {
		return strings.TrimSpace(raw)
	}
	if _, has := parsed.User.Password(); has {
		parsed.User = url.UserPassword(parsed.User.Username(), Mask)
	}
	return strings.Replace(parsed.String(), url.QueryEscape(Mask), Mask, 1)
}

// Address 只给协议、主机和端口，日志和提示里用。
func Address(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host}).String()
}

// Unmask 把回显过的地址还原：用户没改密码（密码处仍是 Mask）时换回原来的密码。
func Unmask(submitted, previous string) string {
	submitted = strings.TrimSpace(submitted)
	next, err := url.Parse(submitted)
	if err != nil || next.User == nil {
		return submitted
	}
	if password, ok := next.User.Password(); !ok || password != Mask {
		return submitted
	}
	prev, err := url.Parse(strings.TrimSpace(previous))
	if err != nil || prev.User == nil {
		return submitted
	}
	password, _ := prev.User.Password()
	next.User = url.UserPassword(next.User.Username(), password)
	return next.String()
}

// Settings 是持久化的「网络代理」设置。
type Settings struct {
	URL string `json:"url"`
	// Notice 是一次性迁移留给设置页的说明（如几处旧代理地址不一致），保存一次设置后清掉。
	Notice string `json:"notice,omitempty"`
}
