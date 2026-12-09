// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// 配了全局网络代理后，曲库对外请求都经它出站。
func TestMusicRequestsGoThroughGlobalProxy(t *testing.T) {
	proxy, seen := musicRecordingProxy(t, http.StatusPartialContent)
	useGlobalProxy(t, proxy)
	cfg := musicConfigFromSettings(SettingValues{})
	if !(&musicFetcher{}).probeAudio(context.Background(), cfg, "http://1.1.1.1/song.m4a", map[string]string{"Referer": "https://y.qq.com/"}) {
		t.Fatal("probe through the global proxy failed")
	}
	if got := <-seen; got.URL != "http://1.1.1.1/song.m4a" || got.Range != "bytes=0-1023" || got.Referer != "https://y.qq.com/" {
		t.Fatalf("proxy saw %#v", got)
	}
}

// 代理连不上和经代理仍被 CDN 拒绝是两种处理方式，提示要分开。
func TestMusicProxyFailuresAreDistinguishable(t *testing.T) {
	forbidden, _ := musicRecordingProxy(t, http.StatusForbidden)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	listener.Close()

	for proxy, want := range map[string]string{forbidden: "代理出口不在中国大陆", closed: "代理可能连不上"} {
		useGlobalProxy(t, proxy)
		cfg := musicConfigFromSettings(SettingValues{musicSettingTimeout: 5})
		ctx, diagnostics := withMusicDiagnostics(context.Background())
		if (&musicFetcher{}).probeAudio(ctx, cfg, "http://1.1.1.1/song.m4a", nil) {
			t.Fatalf("probe via %s unexpectedly succeeded", proxy)
		}
		if !strings.Contains(diagnostics.proxyProblem(), want) {
			t.Fatalf("proxy %s problem = %q, want %q", proxy, diagnostics.proxyProblem(), want)
		}
	}
}

// 没配代理时 QQ 的 403 也要点明是出口问题，不然用户会去换 Cookie。
func TestMusicDirectQQForbiddenSuggestsProxy(t *testing.T) {
	useGlobalProxy(t, "")
	ctx, diagnostics := withMusicDiagnostics(context.Background())
	noteMusicProxyProblem(ctx, "https://ws.stream.qqmusic.qq.com/C400.m4a?vkey=x", http.StatusForbidden, nil)
	if !strings.Contains(diagnostics.proxyProblem(), "网络代理") {
		t.Fatalf("problem = %q", diagnostics.proxyProblem())
	}
	ctx, diagnostics = withMusicDiagnostics(context.Background())
	noteMusicProxyProblem(ctx, "https://m701.music.126.net/a.mp3", http.StatusForbidden, nil)
	if diagnostics.proxyProblem() != "" {
		t.Fatalf("netease 403 should not blame the exit: %q", diagnostics.proxyProblem())
	}
}

// 聊天里点歌下载失败时也要带出代理提示，不然只看得到「下载音频失败」。
func TestPrepareSongVoiceSurfacesProxyProblem(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	listener.Close()
	useGlobalProxy(t, closed)
	cfg := musicConfigFromSettings(SettingValues{musicSettingTimeout: 5})
	cfg.OutputDir = t.TempDir()
	ctx, _ := withMusicDiagnostics(context.Background())
	_, err = NewMusicPlugin(nil).prepareSongVoice(ctx, cfg, song{Source: "qq", ID: "1", PlayURL: "http://1.1.1.1/song.m4a"})
	if err == nil || !strings.Contains(err.Error(), "代理可能连不上") {
		t.Fatalf("err = %v, want the proxy hint", err)
	}
}

// 经代理请求失败的提示只留底层原因，不带出请求地址里的 vkey 和 uin。
func TestMusicProxyProblemDropsRequestURL(t *testing.T) {
	useGlobalProxy(t, "http://127.0.0.1:1")
	ctx, diagnostics := withMusicDiagnostics(context.Background())
	endpoint := "https://ws.stream.qqmusic.qq.com/C400.m4a?vkey=secret&uin=12345"
	noteMusicProxyProblem(ctx, endpoint, 0, &url.Error{Op: "Get", URL: endpoint, Err: errors.New("proxyconnect tcp: connection refused")})
	if problem := diagnostics.proxyProblem(); !strings.Contains(problem, "connection refused") || strings.Contains(problem, "vkey") || strings.Contains(problem, "uin=") {
		t.Fatalf("problem = %q", problem)
	}
}

type musicProxiedRequest struct{ URL, Range, Referer string }

func musicRecordingProxy(t *testing.T, status int) (string, <-chan musicProxiedRequest) {
	t.Helper()
	seen := make(chan musicProxiedRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- musicProxiedRequest{URL: r.URL.String(), Range: r.Header.Get("Range"), Referer: r.Header.Get("Referer")}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("ID3"))
	}))
	t.Cleanup(server.Close)
	return server.URL, seen
}

// 设置页要说清代理实际落在哪，不回显账号密码。
func TestMusicProxyStatusReportsGlobalProxy(t *testing.T) {
	plugin := NewMusicPlugin(nil)
	useGlobalProxy(t, "")
	if got := plugin.ProxyStatus(); !got.OK || !strings.Contains(got.Message, "直连") {
		t.Fatalf("off = %#v", got)
	}
	useGlobalProxy(t, "socks5://user:hunter2@10.0.0.2:1080")
	got := plugin.ProxyStatus()
	if !got.OK || got.Address != "socks5://10.0.0.2:1080" || strings.Contains(got.Message+got.Address, "hunter2") {
		t.Fatalf("set = %#v", got)
	}
	useGlobalProxy(t, "ftp://10.0.0.2:21")
	if got := plugin.ProxyStatus(); got.OK {
		t.Fatalf("bad address should not be OK: %#v", got)
	}
}
