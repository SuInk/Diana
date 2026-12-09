// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/SuInk/diana/model/netproxy"
)

// 改成系统设置里唯一的「网络代理」之前，代理散在三处：链接解析的「解析代理」、
// 音乐的「音乐代理」（自定义地址 / 沿用解析代理 / 系统环境变量）和每个 Telegram
// 机器人自己的代理地址；另外解析认 DIANA_RESOLVER_PROXY，其余请求照 Go 默认认
// HTTPS_PROXY 等环境变量。现在代理只认系统设置，这里在启动时把它们一次性合成一条全局地址。
//
// 一次性迁移代码 2026-12 加入，按 AGENTS.md 保留 6 个月，到期连同
// BotConfig.LegacyTelegramProxyURL 一起删。

const (
	legacyResolverProxyURL = "proxy_url"
	legacyMusicProxyMode   = "proxy_mode"
	legacyMusicProxyURL    = "proxy_url"
)

// legacyProxyEnvNames 是以前会被当成代理的环境变量：解析认的两个，加上 Go 默认 Transport 认的。
var legacyProxyEnvNames = []string{
	"DIANA_RESOLVER_PROXY", "RESOLVER_PROXY",
	"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "HTTP_PROXY", "http_proxy",
}

type legacyProxySource struct {
	label string
	url   string
}

// MigrateLegacyNetworkProxy 从旧配置里找出代理地址。states 必须是 Restore 之前读出的
// 原始插件状态：Restore 会按当前清单清掉已经下线的设置键。ok 为 false 表示没有可迁移的地址。
//
// 取第一个有效地址（链接解析 → 音乐 → Telegram 机器人 → 环境变量）。几处地址不一样时，其余的
// 写进 Notice 和日志，只给协议、主机和端口，不带账号密码。
func MigrateLegacyNetworkProxy(states map[string]PersistedPluginState, profiles []BotConfig) (netproxy.Settings, bool) {
	sources := legacyProxySources(states, profiles)
	var chosen legacyProxySource
	for _, source := range sources {
		if _, err := netproxy.Parse(source.url); err == nil {
			chosen = source
			break
		}
	}
	if chosen.url == "" {
		return netproxy.Settings{}, false
	}
	var others []string
	seen := map[string]bool{chosen.url: true}
	for _, source := range sources {
		if seen[source.url] {
			continue
		}
		seen[source.url] = true
		address := "格式不对的地址"
		if _, err := netproxy.Parse(source.url); err == nil {
			address = netproxy.Address(source.url)
		}
		others = append(others, fmt.Sprintf("%s（%s）", source.label, address))
	}
	notice := fmt.Sprintf("已把%s的代理地址迁成网络代理。现在 Diana 的所有对外请求都经它出站，本机和局域网地址直连；哪些站点走代理由代理软件的规则决定。", chosen.label)
	if len(others) > 0 {
		notice += "这些旧地址没有保留：" + strings.Join(others, "、") + "。需要不同出口的，请在代理软件里按域名配规则。"
	}
	return netproxy.Settings{URL: chosen.url, Notice: notice}, true
}

func legacyProxySources(states map[string]PersistedPluginState, profiles []BotConfig) []legacyProxySource {
	var sources []legacyProxySource
	add := func(label string, values map[string]any, key string) {
		if raw, _ := values[key].(string); strings.TrimSpace(raw) != "" {
			sources = append(sources, legacyProxySource{label: label, url: strings.TrimSpace(raw)})
		}
	}
	resolver := states[resolverPluginID]
	add("「链接解析」", resolver.Settings, legacyResolverProxyURL)
	// 共用设置之前的老数据里，解析代理按机器人存过一份。
	for _, id := range slices.Sorted(maps.Keys(resolver.ProfileSettings)) {
		add("「链接解析」", resolver.ProfileSettings[id], legacyResolverProxyURL)
	}
	music := states[musicPluginID]
	if mode, _ := music.Settings[legacyMusicProxyMode].(string); strings.TrimSpace(mode) == "custom" {
		add("「音乐增强」", music.Settings, legacyMusicProxyURL)
	}
	// 「沿用链接解析的代理」不用单独处理：解析代理已经排在最前面；「系统代理」由下面的环境变量覆盖。
	for _, profile := range profiles {
		if raw := strings.TrimSpace(profile.LegacyTelegramProxyURL); raw != "" {
			name := firstNonEmpty(strings.TrimSpace(profile.Name), strings.TrimSpace(profile.ID))
			sources = append(sources, legacyProxySource{label: "Telegram 机器人「" + name + "」", url: raw})
		}
	}
	for _, name := range legacyProxyEnvNames {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			// 和 Go 读 HTTP_PROXY 一样，没写协议的按 http。
			if !strings.Contains(value, "://") {
				value = "http://" + value
			}
			sources = append(sources, legacyProxySource{label: "环境变量 " + name, url: value})
		}
	}
	return sources
}
