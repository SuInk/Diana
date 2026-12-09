// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// clearLegacyProxyEnv 清掉本机可能带着的代理环境变量，免得混进迁移结果。
func clearLegacyProxyEnv(t *testing.T) {
	t.Helper()
	for _, name := range legacyProxyEnvNames {
		t.Setenv(name, "")
	}
}

func TestMigrateLegacyNetworkProxyPicksFirstAndReportsOthers(t *testing.T) {
	clearLegacyProxyEnv(t)
	states := map[string]PersistedPluginState{
		resolverPluginID: {Settings: map[string]any{"proxy_url": " socks5://u:secret@10.0.0.1:1080 "}},
		musicPluginID:    {Settings: map[string]any{"proxy_mode": "custom", "proxy_url": "http://10.0.0.2:3128"}},
	}
	profiles := []BotConfig{
		{ID: "tg1", Name: "小 T", LegacyTelegramProxyURL: "socks5://u:secret@10.0.0.1:1080"},
		{ID: "tg2", LegacyTelegramProxyURL: "http://user:password@10.0.0.3:8080"},
	}
	got, ok := MigrateLegacyNetworkProxy(states, profiles)
	if !ok || got.URL != "socks5://u:secret@10.0.0.1:1080" {
		t.Fatalf("got %#v ok=%v, want the resolver proxy", got, ok)
	}
	for _, want := range []string{"「链接解析」", "「音乐增强」（http://10.0.0.2:3128）", "Telegram 机器人「tg2」（http://10.0.0.3:8080）"} {
		if !strings.Contains(got.Notice, want) {
			t.Fatalf("notice = %q, want %q", got.Notice, want)
		}
	}
	// 和选中地址相同的不算冲突；提示里不能出现密码。
	if strings.Contains(got.Notice, "小 T") || strings.Contains(got.Notice, "secret") || strings.Contains(got.Notice, "password") {
		t.Fatalf("notice = %q", got.Notice)
	}
}

func TestMigrateLegacyNetworkProxyFallsBackInOrder(t *testing.T) {
	clearLegacyProxyEnv(t)
	// 解析没填、音乐选的是沿用解析代理：落到 Telegram。
	states := map[string]PersistedPluginState{musicPluginID: {Settings: map[string]any{"proxy_mode": "resolver"}}}
	got, ok := MigrateLegacyNetworkProxy(states, []BotConfig{{ID: "tg", LegacyTelegramProxyURL: "http://10.0.0.3:8080"}})
	if !ok || got.URL != "http://10.0.0.3:8080" {
		t.Fatalf("got %#v ok=%v", got, ok)
	}
	// 老数据里按机器人存的解析代理也认；格式不对的跳过。
	states = map[string]PersistedPluginState{resolverPluginID: {
		Settings:        map[string]any{"proxy_url": "ftp://bad"},
		ProfileSettings: map[string]map[string]any{"bot": {"proxy_url": "http://10.0.0.4:3128"}},
	}}
	if got, ok := MigrateLegacyNetworkProxy(states, nil); !ok || got.URL != "http://10.0.0.4:3128" || !strings.Contains(got.Notice, "格式不对") {
		t.Fatalf("profile settings: got %#v ok=%v", got, ok)
	}
	if _, ok := MigrateLegacyNetworkProxy(map[string]PersistedPluginState{musicPluginID: {Settings: map[string]any{"proxy_mode": "custom"}}}, nil); ok {
		t.Fatal("nothing to migrate should report ok=false")
	}
}

// 代理只认系统设置后，以前会被当成代理的环境变量排在旧设置后面迁进来。
func TestMigrateLegacyNetworkProxyReadsEnvironmentLast(t *testing.T) {
	clearLegacyProxyEnv(t)
	t.Setenv("HTTP_PROXY", "127.0.0.1:7890")
	got, ok := MigrateLegacyNetworkProxy(nil, nil)
	if !ok || got.URL != "http://127.0.0.1:7890" || !strings.Contains(got.Notice, "环境变量 HTTP_PROXY") {
		t.Fatalf("没写协议的 HTTP_PROXY 应按 http 迁移：%#v ok=%v", got, ok)
	}
	t.Setenv("DIANA_RESOLVER_PROXY", "socks5h://10.0.0.5:1080")
	if got, _ := MigrateLegacyNetworkProxy(nil, nil); got.URL != "socks5h://10.0.0.5:1080" || !strings.Contains(got.Notice, "环境变量 HTTP_PROXY（http://127.0.0.1:7890）") {
		t.Fatalf("解析代理环境变量应排在 HTTP_PROXY 前：%#v", got)
	}
	states := map[string]PersistedPluginState{resolverPluginID: {Settings: map[string]any{"proxy_url": "http://10.0.0.1:3128"}}}
	if got, _ := MigrateLegacyNetworkProxy(states, nil); got.URL != "http://10.0.0.1:3128" {
		t.Fatalf("旧设置应排在环境变量前：%#v", got)
	}
}
