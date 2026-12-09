// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"strings"

	"github.com/SuInk/diana/model/netproxy"
)

const networkProxyKey = "network_proxy"

// LoadNetworkProxy 读系统设置里的全局网络代理；found 为 false 表示从没保存过。
func (s *SQLiteStore) LoadNetworkProxy(ctx context.Context) (netproxy.Settings, bool, error) {
	var settings netproxy.Settings
	ok, err := s.loadJSON(ctx, networkProxyKey, &settings)
	return settings, ok, err
}

// SaveNetworkProxy 保存全局网络代理。地址可能带代理密码，和其他凭据一样放在 app_state。
func (s *SQLiteStore) SaveNetworkProxy(ctx context.Context, settings netproxy.Settings) error {
	settings.URL = strings.TrimSpace(settings.URL)
	return s.saveJSON(ctx, networkProxyKey, settings)
}
