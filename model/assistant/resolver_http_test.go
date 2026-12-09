// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// resolverProxyStub 是本地代理桩：记下经过它的每个请求，HTTPS 的 CONNECT 一律拒绝，
// 明文请求回一段固定内容。测试因此不会碰外网。
type resolverProxyStub struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newResolverProxyStub(t *testing.T) *resolverProxyStub {
	t.Helper()
	stub := &resolverProxyStub{}
	stub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		if r.Method == http.MethodConnect {
			stub.seen = append(stub.seen, "CONNECT "+r.Host)
		} else {
			stub.seen = append(stub.seen, r.Method+" "+r.URL.String())
		}
		stub.mu.Unlock()
		if r.Method == http.MethodConnect {
			http.Error(w, "stub refuses tunnels", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "media-bytes")
	}))
	t.Cleanup(stub.Close)
	return stub
}

func (s *resolverProxyStub) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

func resolverProxyContext(proxyURL string) context.Context {
	return withResolverFailures(withResolverCredentials(context.Background(), resolverCredentials{ProxyURL: proxyURL}))
}

// 跳过目标域名的 DNS 校验，免得测试去解析 api.bilibili.com。
func allowResolverTestTargets(t *testing.T) {
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "true")
}

func TestBilibiliNativeRequestsGoThroughResolverProxy(t *testing.T) {
	allowResolverTestTargets(t)
	stub := newResolverProxyStub(t)
	ctx := resolverProxyContext(stub.URL)

	var out map[string]any
	if fetchBilibiliJSON(ctx, "https://api.bilibili.com/x/web-interface/wbi/view?bvid=BV1xx411c7mD", "", &out) {
		t.Fatal("the stub refuses tunnels, so the API call must fail")
	}
	resolveBilibiliURL(ctx, "https://b23.tv/abc123")

	got := stub.requests()
	for _, want := range []string{"CONNECT api.bilibili.com:443", "CONNECT b23.tv:443"} {
		if !slices.Contains(got, want) {
			t.Fatalf("proxy saw %q, want %q among them", got, want)
		}
	}
	if detail := resolverFailureDetail(ctx); !strings.Contains(detail, "B站接口") {
		t.Fatalf("failure detail = %q, want the B站 API failure recorded", detail)
	}
}

func TestResolverMediaDownloadGoesThroughResolverProxy(t *testing.T) {
	allowResolverTestTargets(t)
	stub := newResolverProxyStub(t)
	ctx := resolverProxyContext(stub.URL)
	path := filepath.Join(t.TempDir(), "video.m4s")

	const cdn = "http://upos-sz-mirror08c.bilivideo.com/upgcxcode/video.m4s"
	if !downloadURLToFile(ctx, cdn, path, bilibiliDownloadHeaders(ctx, nil), 1<<20) {
		t.Fatalf("download through proxy failed; proxy saw %q", stub.requests())
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "media-bytes" {
		t.Fatalf("downloaded %q err=%v, want the proxy's response", data, err)
	}
	if got := stub.requests(); !slices.Contains(got, "GET "+cdn) {
		t.Fatalf("proxy saw %q, want the CDN request", got)
	}
}

// 代理地址填错或连不上时要报代理错误，不能悄悄改成直连。
func TestResolverHTTPClientNeverFallsBackToDirect(t *testing.T) {
	allowResolverTestTargets(t)
	direct := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { direct++ }))
	defer target.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedProxy := "http://" + listener.Addr().String()
	_ = listener.Close()

	for _, tc := range []struct {
		proxy, wantErr string
	}{
		{"ftp://127.0.0.1:21", "解析代理只支持"},
		{"socks5://", "解析代理地址缺少主机"},
		{closedProxy, "proxyconnect"},
	} {
		client := resolverHTTPClient(resolverProxyContext(tc.proxy), 5*time.Second)
		resp, err := client.Get(target.URL)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("proxy %q: request succeeded, want a proxy error", tc.proxy)
		}
		if !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("proxy %q: error = %v, want it to mention %q", tc.proxy, err, tc.wantErr)
		}
	}
	if direct != 0 {
		t.Fatalf("target was reached directly %d times", direct)
	}
}

func TestResolverHTTPClientConnectsDirectlyWithoutProxy(t *testing.T) {
	allowResolverTestTargets(t)
	t.Setenv("DIANA_RESOLVER_PROXY", "")
	t.Setenv("RESOLVER_PROXY", "")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()

	resp, err := resolverHTTPClient(resolverProxyContext(""), 5*time.Second).Get(target.URL)
	if err != nil {
		t.Fatalf("direct request without a proxy: %v", err)
	}
	resp.Body.Close()
}

// resolverScopedProxyContext 建一个只让 platforms 走代理的上下文；platforms 为 nil
// 表示没设置过。linkPlatform 为 "-" 表示没有链接上下文。
func resolverScopedProxyContext(proxyURL string, platforms []string, linkPlatform string) context.Context {
	ctx := withResolverCredentials(context.Background(), resolverCredentials{ProxyURL: proxyURL, ProxyPlatforms: platforms})
	if linkPlatform != "-" {
		ctx = withResolverLinkPlatform(ctx, linkPlatform)
	}
	return ctx
}

var resolverTestDomesticPlatforms = []string{"bilibili", "xiaohongshu", "zhihu", "weibo", "douyin", "heybox"}

// 「走解析代理的平台」按链接所属平台决定：B 站链接引出的 CDN 直链走代理，
// YouTube 链接哪怕请求的是 B 站域名也直连；没有链接上下文时按目标域名认。
func TestResolverProxyPlatformsFollowLinkPlatform(t *testing.T) {
	const cdn = "https://upos-sz-mirror08c.bilivideo.com/video.m4s"
	domestic := resolverTestDomesticPlatforms
	for _, tc := range []struct {
		name      string
		platforms []string
		link      string
		target    string
		want      bool
	}{
		{"unset proxies everything", nil, "x", "https://api.x.com/", true},
		{"unset proxies unknown sites", nil, "", "https://example.com/", true},
		{"default selection proxies unknown sites", resolverProxyPlatformKeys(), "", "https://example.com/", true},
		{"nothing ticked connects directly", []string{}, "bilibili", cdn, false},
		{"ticked link covers its CDN", domestic, "bilibili", cdn, true},
		{"unticked link stays direct", domestic, "youtube", "https://www.youtube.com/watch?v=x", false},
		{"unticked link stays direct even to a ticked host", domestic, "github", "https://api.bilibili.com/", false},
		{"unknown link stays direct unless other is ticked", domestic, "", "https://example.com/", false},
		{"other covers unknown links", []string{resolverProxyOtherSites}, "", "https://example.com/", true},
		{"other alone leaves known platforms direct", []string{resolverProxyOtherSites}, "youtube", "https://www.youtube.com/", false},
		{"single platform pick", []string{"youtube"}, "youtube", "https://rr1---sn.googlevideo.com/v", true},
		{"no link context falls back to target host", domestic, "-", "https://api.bilibili.com/x/web-interface/nav", true},
		{"no link context and unticked target", domestic, "-", "https://api.github.com/", false},
	} {
		ctx := resolverScopedProxyContext("http://127.0.0.1:7890", tc.platforms, tc.link)
		if got := resolverProxyCovers(ctx, tc.target); got != tc.want {
			t.Errorf("%s: covers = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResolverProxyPlatformsFromSettings(t *testing.T) {
	if got := resolverCredentialsFromSettings(SettingValues{}).ProxyPlatforms; got != nil {
		t.Fatalf("unset proxy platforms = %q, want nil (proxy everything)", got)
	}
	if got := resolverCredentialsFromSettings(SettingValues{resolverSettingProxyPlatforms: []any{}}).ProxyPlatforms; got == nil || len(got) != 0 {
		t.Fatalf("empty selection = %#v, want an empty non-nil slice (proxy nothing)", got)
	}
	got := resolverCredentialsFromSettings(SettingValues{resolverSettingProxyPlatforms: []any{"bilibili", "other"}}).ProxyPlatforms
	if !slices.Equal(got, []string{"bilibili", "other"}) {
		t.Fatalf("proxy platforms = %q", got)
	}
}

func TestResolverProxyPlatformsApplyToHTTPAndYTDLP(t *testing.T) {
	allowResolverTestTargets(t)
	stub := newResolverProxyStub(t)
	direct := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct++
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()

	overseas := resolverScopedProxyContext(stub.URL, resolverTestDomesticPlatforms, "youtube")
	resp, err := resolverHTTPClient(overseas, 5*time.Second).Get(target.URL)
	if err != nil {
		t.Fatalf("overseas link outside the proxy scope must connect directly: %v", err)
	}
	resp.Body.Close()
	if direct != 1 || len(stub.requests()) != 0 {
		t.Fatalf("direct=%d proxy saw %q, want one direct request and none through the proxy", direct, stub.requests())
	}
	if args, cleanup := prepareYTDLPResolverArgs(overseas, nil, "https://www.youtube.com/watch?v=x"); slices.Contains(args, "--proxy") {
		cleanup()
		t.Fatalf("yt-dlp args %q must not carry --proxy for an overseas link", args)
	} else {
		cleanup()
	}

	domestic := resolverScopedProxyContext(stub.URL, resolverTestDomesticPlatforms, "bilibili")
	if !downloadURLToFile(domestic, "http://upos-sz-mirror08c.bilivideo.com/v.m4s", filepath.Join(t.TempDir(), "v.m4s"), nil, 1<<20) {
		t.Fatalf("domestic download through proxy failed; proxy saw %q", stub.requests())
	}
	args, cleanup := prepareYTDLPResolverArgs(domestic, nil, "https://www.bilibili.com/video/BV1xx411c7mD")
	defer cleanup()
	if i := slices.Index(args, "--proxy"); i < 0 || args[i+1] != stub.URL {
		t.Fatalf("yt-dlp args %q, want --proxy %s for a domestic link", args, stub.URL)
	}
}
