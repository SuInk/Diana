// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package netproxy

import (
	"net/http"
	"strings"
	"testing"
)

func configure(t *testing.T, raw string) error {
	t.Helper()
	for _, name := range append([]string{EnvName, "NO_PROXY", "no_proxy"}, legacyEnvNames...) {
		t.Setenv(name, "")
	}
	t.Cleanup(func() { current.Store(nil) })
	return Configure(raw)
}

func pick(t *testing.T, target string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	chosen, err := For(req)
	if err != nil {
		t.Fatalf("For(%s): %v", target, err)
	}
	if chosen == nil {
		return ""
	}
	return chosen.String()
}

// 配了地址后公网目标都走代理，本机和局域网始终直连。
func TestForSendsPublicTargetsThroughProxyAndKeepsLocalDirect(t *testing.T) {
	if err := configure(t, "socks5://127.0.0.1:7890"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"https://api.bilibili.com/x", "https://api.telegram.org/bot", "http://1.1.1.1/"} {
		if got := pick(t, target); got != "socks5://127.0.0.1:7890" {
			t.Fatalf("%s 应走代理，得到 %q", target, got)
		}
	}
	for _, target := range []string{
		"http://127.0.0.1:3300/", "http://localhost:11434/", "http://192.168.1.5/", "http://10.0.0.2/",
		"http://[::1]:8080/", "http://100.100.1.1/", "http://ollama:11434/", "http://nas.lan/", "http://printer.local/",
	} {
		if got := pick(t, target); got != "" {
			t.Fatalf("%s 应直连，得到 %q", target, got)
		}
	}
}

// 没配时一律直连；设置留空回退 DIANA_PROXY，再回退旧的解析代理环境变量。
func TestConfigureFallsBackToEnvironment(t *testing.T) {
	if err := configure(t, ""); err != nil {
		t.Fatal(err)
	}
	if Configured() || pick(t, "https://example.com/") != "" {
		t.Fatal("没配代理时应直连")
	}
	t.Setenv("DIANA_RESOLVER_PROXY", "http://10.0.0.9:3128")
	_ = Configure("")
	if Source() != "env:DIANA_RESOLVER_PROXY" || URL() != "http://10.0.0.9:3128" {
		t.Fatalf("旧环境变量没被认：source=%q url=%q", Source(), URL())
	}
	t.Setenv(EnvName, "http://10.0.0.8:3128")
	_ = Configure("")
	if Source() != "env:"+EnvName {
		t.Fatalf("DIANA_PROXY 应优先：%q", Source())
	}
	_ = Configure("socks5h://10.0.0.7:1080")
	if Source() != "setting" || URL() != "socks5h://10.0.0.7:1080" {
		t.Fatalf("设置应优先于环境变量：source=%q url=%q", Source(), URL())
	}
}

// 地址填错时走代理的请求明确失败，不悄悄直连；报错里不带地址原文。
func TestBadAddressFailsRequestsInsteadOfGoingDirect(t *testing.T) {
	err := configure(t, "ftp://user:hunter2@proxy.example:21")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("应报格式错误且不带密码：%v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	if _, err := For(req); err == nil {
		t.Fatal("地址非法时请求应失败")
	}
	if URL() != "" {
		t.Fatal("非法地址不应交给子进程")
	}
}

func TestNoProxyEnvironmentIsHonored(t *testing.T) {
	if err := configure(t, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NO_PROXY", "example.org")
	_ = Configure("http://127.0.0.1:7890")
	if pick(t, "https://www.example.org/") != "" || pick(t, "https://example.com/") == "" {
		t.Fatal("NO_PROXY 应只排除列出的域名")
	}
}

func TestRedactAndUnmaskKeepPassword(t *testing.T) {
	raw := "socks5://user:hunter2@1.2.3.4:1080"
	shown := Redact(raw)
	if strings.Contains(shown, "hunter2") || !strings.Contains(shown, Mask) {
		t.Fatalf("回显应遮住密码：%q", shown)
	}
	if got := Unmask(shown, raw); got != raw {
		t.Fatalf("没改密码时应还原：%q", got)
	}
	if got := Unmask("socks5://user:new@1.2.3.4:1080", raw); got != "socks5://user:new@1.2.3.4:1080" {
		t.Fatalf("改了密码应用新的：%q", got)
	}
	if Address(raw) != "socks5://1.2.3.4:1080" {
		t.Fatalf("Address 不应带账号：%q", Address(raw))
	}
}
