// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

func TestMigrateLegacyNetworkProxyPicksFirstAndReportsOthers(t *testing.T) {
	states := map[string]PersistedPluginState{
		resolverPluginID: {Settings: map[string]any{"proxy_url": " socks5://u:secret@10.0.0.1:1080 "}},
		musicPluginID:    {Settings: map[string]any{"proxy_mode": "custom", "proxy_url": "http://10.0.0.2:3128"}},
	}
	profiles := []BotConfig{
		{ID: "tg1", Name: "小 T", LegacyTelegramProxyURL: "socks5://u:secret@10.0.0.1:1080"},
		{ID: "tg2", LegacyTelegramProxyURL: "http://u:pw2@10.0.0.3:8080"},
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
	if strings.Contains(got.Notice, "小 T") || strings.Contains(got.Notice, "secret") || strings.Contains(got.Notice, "pw2") {
		t.Fatalf("notice = %q", got.Notice)
	}
}

func TestMigrateLegacyNetworkProxyFallsBackInOrder(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("ALL_PROXY", "socks5://10.0.0.9:1080")
	// 解析没填、音乐选的是沿用解析代理：落到 Telegram。
	states := map[string]PersistedPluginState{musicPluginID: {Settings: map[string]any{"proxy_mode": "resolver"}}}
	got, ok := MigrateLegacyNetworkProxy(states, []BotConfig{{ID: "tg", LegacyTelegramProxyURL: "http://10.0.0.3:8080"}})
	if !ok || got.URL != "http://10.0.0.3:8080" {
		t.Fatalf("got %#v ok=%v", got, ok)
	}
	// 音乐选系统代理时读进程环境变量。
	states = map[string]PersistedPluginState{musicPluginID: {Settings: map[string]any{"proxy_mode": "system"}}}
	if got, ok := MigrateLegacyNetworkProxy(states, nil); !ok || got.URL != "socks5://10.0.0.9:1080" {
		t.Fatalf("system mode: got %#v ok=%v", got, ok)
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
