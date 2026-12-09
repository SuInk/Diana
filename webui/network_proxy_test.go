// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/netproxy"
	"github.com/gin-gonic/gin"
)

type memoryNetworkProxyStore struct {
	settings netproxy.Settings
	found    bool
}

func (s *memoryNetworkProxyStore) LoadNetworkProxy(context.Context) (netproxy.Settings, bool, error) {
	return s.settings, s.found, nil
}

func (s *memoryNetworkProxyStore) SaveNetworkProxy(_ context.Context, settings netproxy.Settings) error {
	s.settings, s.found = settings, true
	return nil
}

func newNetworkProxyTestRouter(t *testing.T, store *memoryNetworkProxyStore) (*gin.Engine, *NetworkProxyHandler) {
	t.Helper()
	for _, name := range []string{netproxy.EnvName, "DIANA_RESOLVER_PROXY", "RESOLVER_PROXY"} {
		t.Setenv(name, "")
	}
	t.Cleanup(func() { _ = netproxy.Configure("") })
	gin.SetMode(gin.TestMode)
	handler, err := NewNetworkProxyHandler(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	handler.Register(router)
	return router, handler
}

func networkProxyRequest(t *testing.T, router *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// 回显遮住密码；原样提交回显值时保留原密码，迁移提示保存一次后清掉。
func TestNetworkProxyHandlerMasksAndKeepsPassword(t *testing.T) {
	store := &memoryNetworkProxyStore{settings: netproxy.Settings{URL: "socks5://u:hunter2@10.0.0.1:1080", Notice: "已迁移"}, found: true}
	router, _ := newNetworkProxyTestRouter(t, store)
	if netproxy.URL() != "socks5://u:hunter2@10.0.0.1:1080" {
		t.Fatalf("saved proxy should take effect at startup, got %q", netproxy.URL())
	}
	code, view := networkProxyRequest(t, router, http.MethodGet, "/api/system/network-proxy", "")
	shown, _ := view["url"].(string)
	if code != 200 || strings.Contains(shown, "hunter2") || view["notice"] != "已迁移" || view["source"] != "setting" {
		t.Fatalf("get = %d %#v", code, view)
	}
	body, _ := json.Marshal(map[string]string{"url": shown})
	if code, _ := networkProxyRequest(t, router, http.MethodPut, "/api/system/network-proxy", string(body)); code != 200 {
		t.Fatalf("save = %d", code)
	}
	if store.settings.URL != "socks5://u:hunter2@10.0.0.1:1080" || store.settings.Notice != "" {
		t.Fatalf("stored %#v", store.settings)
	}
	if code, out := networkProxyRequest(t, router, http.MethodPut, "/api/system/network-proxy", `{"url":"ftp://x"}`); code != 400 {
		t.Fatalf("bad url = %d %#v", code, out)
	}
	if code, _ := networkProxyRequest(t, router, http.MethodPut, "/api/system/network-proxy", `{"url":""}`); code != 200 || netproxy.Configured() {
		t.Fatal("clearing should switch to direct")
	}
}

// 测试按钮经页面上填的地址取出口 IP 和地区，没保存的地址也能测。
func TestNetworkProxyHandlerTestReportsExit(t *testing.T) {
	var seen string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.String()
		_, _ = io.WriteString(w, "fl=1\nip=203.0.113.7\nloc=CN\n")
	}))
	defer proxy.Close()
	router, handler := newNetworkProxyTestRouter(t, &memoryNetworkProxyStore{})
	handler.traceURL = "http://trace.example/cdn-cgi/trace"
	code, out := networkProxyRequest(t, router, http.MethodPost, "/api/system/network-proxy/test", `{"url":"`+proxy.URL+`"}`)
	if code != 200 || out["ok"] != true || out["ip"] != "203.0.113.7" || out["location"] != "CN" {
		t.Fatalf("test = %d %#v", code, out)
	}
	if seen != "http://trace.example/cdn-cgi/trace" {
		t.Fatalf("proxy saw %q", seen)
	}
	code, out = networkProxyRequest(t, router, http.MethodPost, "/api/system/network-proxy/test", `{"url":"http://u:hunter2@127.0.0.1:1"}`)
	if code != 200 || out["ok"] == true || strings.Contains(out["error"].(string), "hunter2") {
		t.Fatalf("unreachable proxy = %d %#v", code, out)
	}
}
