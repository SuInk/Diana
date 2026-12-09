// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"context"
	"log"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"
)

// migrateLegacyNetworkProxy 把散在链接解析、音乐、Telegram 和环境变量里的旧代理地址合成
// 系统设置里唯一的「网络代理」。只在从没保存过网络代理时做一次：没找到地址也存一份空设置，
// 之后再加环境变量或用户清空设置，都不会被旧值填回。
// 一次性迁移代码 2026-12 加入，按 AGENTS.md 保留 6 个月。
func migrateLegacyNetworkProxy(ctx context.Context, store *storage.SQLiteStore, states map[string]assistant.PersistedPluginState, profiles []assistant.BotConfig) {
	if _, found, err := store.LoadNetworkProxy(ctx); err != nil || found {
		if err != nil {
			log.Printf("读取网络代理设置失败，跳过旧代理迁移: %v", err)
		}
		return
	}
	settings, ok := assistant.MigrateLegacyNetworkProxy(states, profiles)
	if err := store.SaveNetworkProxy(ctx, settings); err != nil {
		log.Printf("保存迁移后的网络代理失败: %v", err)
		return
	}
	if ok {
		log.Printf("旧代理设置已迁移到网络代理：%s", settings.Notice)
	}
}
