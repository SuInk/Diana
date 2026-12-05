// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package browserbox

import (
	"context"
	"time"
)

// downloadGuard 让一个浏览器进程拒绝所有下载。
//
// Browser.setDownloadBehavior 只在设它的那条 CDP 会话连着时有效：会话一断，Chrome
// 就把下载行为复原成默认（允许，落到默认下载目录）。所以守卫一直连着浏览器，进程关掉
// 时一起关。群友沙箱和个人浏览器都用它：网页上的文件不该落到这台机器的磁盘上。
type downloadGuard struct {
	endpoint string
	session  *Session
}

const downloadGuardTimeout = 5 * time.Second

func denyDownloads(ctx context.Context, endpoint string) (*downloadGuard, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadGuardTimeout)
	defer cancel()
	target, err := browserWebSocket(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	session, err := Dial(ctx, target)
	if err != nil {
		return nil, err
	}
	if err := session.Call(ctx, "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}, nil); err != nil {
		session.Close()
		return nil, err
	}
	return &downloadGuard{endpoint: endpoint, session: session}, nil
}

// Covers 回答这个守卫是否还在管着 endpoint 上的浏览器：会话还连着，而且连的就是它。
func (g *downloadGuard) Covers(endpoint string) bool {
	if g == nil || g.endpoint != endpoint {
		return false
	}
	select {
	case <-g.session.closed:
		return false
	default:
		return true
	}
}

func (g *downloadGuard) Close() {
	if g != nil {
		g.session.Close()
	}
}
