// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/netproxy"
	"github.com/gin-gonic/gin"
)

// NetworkProxyStore 持久化系统设置里的全局网络代理。
type NetworkProxyStore interface {
	LoadNetworkProxy(context.Context) (netproxy.Settings, bool, error)
	SaveNetworkProxy(context.Context, netproxy.Settings) error
}

// NetworkProxyHandler 管「设置 → 网络代理」。Diana 只存一条地址，不做分流规则。
type NetworkProxyHandler struct {
	mu       sync.Mutex
	store    NetworkProxyStore
	settings netproxy.Settings
	logs     AppLogWriter
	// traceURL 是测试出口用的地址，测试里换成本地桩。
	traceURL string
}

// NewNetworkProxyHandler 读出保存的设置并立即生效。
func NewNetworkProxyHandler(ctx context.Context, store NetworkProxyStore) (*NetworkProxyHandler, error) {
	settings, _, err := store.LoadNetworkProxy(ctx)
	if err != nil {
		return nil, err
	}
	// 存下的地址校验过；格式不对只可能是手改了数据库，照样生效，让请求明确报错。
	_ = netproxy.Configure(settings.URL)
	return &NetworkProxyHandler{store: store, settings: settings, traceURL: "https://www.cloudflare.com/cdn-cgi/trace"}, nil
}

func (h *NetworkProxyHandler) SetLogStore(logs AppLogWriter) { h.logs = logs }

func (h *NetworkProxyHandler) Register(router gin.IRouter) {
	router.GET("/api/system/network-proxy", h.get)
	router.PUT("/api/system/network-proxy", h.save)
	router.POST("/api/system/network-proxy/test", h.test)
}

type networkProxyView struct {
	// URL 是保存的地址，密码换成 netproxy.Mask。
	URL string `json:"url"`
	// Source 是实际生效地址的出处：setting、env:变量名，没配时为空。
	Source string `json:"source,omitempty"`
	// EnvURL 是设置留空时环境变量提供的地址（已遮住密码）。
	EnvURL string `json:"env_url,omitempty"`
	Notice string `json:"notice,omitempty"`
}

func (h *NetworkProxyHandler) view() networkProxyView {
	view := networkProxyView{URL: netproxy.Redact(h.settings.URL), Source: netproxy.Source(), Notice: h.settings.Notice}
	if strings.HasPrefix(view.Source, "env:") {
		view.EnvURL = netproxy.Redact(netproxy.URL())
	}
	return view
}

func (h *NetworkProxyHandler) get(c *gin.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.JSON(http.StatusOK, h.view())
}

func (h *NetworkProxyHandler) save(c *gin.Context) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	raw := netproxy.Unmask(payload.URL, h.settings.URL)
	if raw != "" {
		if _, err := netproxy.Parse(raw); err != nil {
			writeError(c, http.StatusBadRequest, err)
			return
		}
	}
	next := netproxy.Settings{URL: raw}
	if err := h.store.SaveNetworkProxy(c.Request.Context(), next); err != nil {
		logAndWriteError(c, h.logs, http.StatusInternalServerError, "system_network_proxy_save", err, "", nil)
		return
	}
	h.settings = next
	_ = netproxy.Configure(raw)
	recordRequestOperation(c, h.logs, "system.network-proxy.save", "网络代理已更新", "", map[string]any{"address": netproxy.Address(raw)})
	c.JSON(http.StatusOK, h.view())
}

type networkProxyTestResult struct {
	OK        bool   `json:"ok"`
	IP        string `json:"ip,omitempty"`
	Location  string `json:"location,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

// test 经页面上填的地址（还没保存也行；留空时用当前生效的地址）请求一次 Cloudflare trace，报出口 IP 和地区。
// 目标地址是写死的，不接受调用方指定。
func (h *NetworkProxyHandler) test(c *gin.Context) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	h.mu.Lock()
	raw := netproxy.Unmask(payload.URL, h.settings.URL)
	if strings.TrimSpace(payload.URL) == "" {
		// 输入框留空时测当前生效的地址（环境变量提供的那条）。
		raw = netproxy.URL()
	}
	traceURL := h.traceURL
	h.mu.Unlock()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if raw != "" {
		proxy, err := netproxy.Parse(raw)
		if err != nil {
			c.JSON(http.StatusOK, networkProxyTestResult{Error: err.Error()})
			return
		}
		transport.Proxy = http.ProxyURL(proxy)
	}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	started := time.Now()
	result, err := fetchProxyTrace(c.Request.Context(), client, traceURL)
	if err != nil {
		c.JSON(http.StatusOK, networkProxyTestResult{Error: proxyTestError(err)})
		return
	}
	result.OK = true
	result.LatencyMS = time.Since(started).Milliseconds()
	c.JSON(http.StatusOK, result)
}

func fetchProxyTrace(ctx context.Context, client *http.Client, traceURL string) (networkProxyTestResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, traceURL, nil)
	if err != nil {
		return networkProxyTestResult{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return networkProxyTestResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return networkProxyTestResult{}, errors.New("测试地址返回 " + resp.Status)
	}
	var result networkProxyTestResult
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 8<<10))
	for scanner.Scan() {
		key, value, _ := strings.Cut(scanner.Text(), "=")
		switch key {
		case "ip":
			result.IP = value
		case "loc":
			result.Location = value
		}
	}
	return result, nil
}

// proxyTestError 只留底层原因：*url.Error 会带出请求地址。
func proxyTestError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	return err.Error()
}
