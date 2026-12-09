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

	"github.com/SuInk/diana/model/netproxy"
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

// useGlobalProxy 换上全局网络代理，测试结束恢复成没配。
func useGlobalProxy(t *testing.T, raw string) {
	t.Helper()
	for _, name := range []string{netproxy.EnvName, "DIANA_RESOLVER_PROXY", "RESOLVER_PROXY", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
	_ = netproxy.Configure(raw)
	t.Cleanup(func() { _ = netproxy.Configure("") })
}

func resolverTestContext() context.Context {
	return withResolverFailures(context.Background())
}

// 跳过目标域名的 DNS 校验，免得测试去解析 api.bilibili.com。
func allowResolverTestTargets(t *testing.T) {
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "true")
}

func TestBilibiliNativeRequestsGoThroughGlobalProxy(t *testing.T) {
	allowResolverTestTargets(t)
	stub := newResolverProxyStub(t)
	useGlobalProxy(t, stub.URL)
	ctx := resolverTestContext()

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

func TestResolverMediaDownloadGoesThroughGlobalProxy(t *testing.T) {
	allowResolverTestTargets(t)
	stub := newResolverProxyStub(t)
	useGlobalProxy(t, stub.URL)
	ctx := resolverTestContext()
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
func TestResolverRequestsNeverFallBackToDirect(t *testing.T) {
	allowResolverTestTargets(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedProxy := "http://" + listener.Addr().String()
	_ = listener.Close()

	for _, tc := range []struct {
		proxy, wantErr string
	}{
		{"ftp://127.0.0.1:21", "代理地址只支持"},
		{"socks5://", "代理地址缺少主机"},
		{closedProxy, "proxyconnect"},
	} {
		useGlobalProxy(t, tc.proxy)
		ctx := resolverTestContext()
		var out map[string]any
		if fetchBilibiliJSON(ctx, "http://api.bilibili.com/x/web-interface/nav", "", &out) {
			t.Fatalf("proxy %q: request succeeded, want a proxy error", tc.proxy)
		}
		if detail := resolverFailureDetail(ctx); !strings.Contains(detail, tc.wantErr) {
			t.Fatalf("proxy %q: failure = %q, want it to mention %q", tc.proxy, detail, tc.wantErr)
		}
	}
}

// yt-dlp 是子进程，不经 Go 的 Transport，全局代理要以 --proxy 交给它。
func TestYTDLPArgsCarryGlobalProxy(t *testing.T) {
	useGlobalProxy(t, "socks5h://127.0.0.1:7890")
	args, cleanup := prepareYTDLPResolverArgs(resolverTestContext(), nil, "https://www.youtube.com/watch?v=x")
	defer cleanup()
	if i := slices.Index(args, "--proxy"); i < 0 || args[i+1] != "socks5h://127.0.0.1:7890" {
		t.Fatalf("args = %q, want --proxy with the global address", args)
	}
	useGlobalProxy(t, "")
	args, cleanup2 := prepareYTDLPResolverArgs(resolverTestContext(), nil, "https://www.youtube.com/watch?v=x")
	defer cleanup2()
	if slices.Contains(args, "--proxy") {
		t.Fatalf("args = %q, want no --proxy without a global proxy", args)
	}
}
