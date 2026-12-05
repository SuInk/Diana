// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build browser_integration && linux

package browserbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 真 Chrome 跑在 bubblewrap 盒子里：每个 Chrome 进程都在自己的网络和挂载命名空间里、
// 带着 --no-sandbox，盒子外经转发连得上调试端口，网页经代理打得开。
func TestSandboxBrowserRunsInsideBubblewrapIntegration(t *testing.T) {
	requireBubblewrap(t)
	pool := NewSandboxSessionPool(t.TempDir(), nil)
	defer pool.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	browser := pool.NewSandboxRequest("bot", "qq", "alice")
	defer browser.Close()
	endpoint, err := browser.Endpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	pids := chromeProcessesFor(t, browser.dataDir)
	if len(pids) == 0 {
		t.Fatalf("找不到用 %s 的 Chrome 进程", browser.dataDir)
	}
	selfNet, _ := os.Readlink("/proc/self/ns/net")
	selfMnt, _ := os.Readlink("/proc/self/ns/mnt")
	for _, pid := range pids {
		netNS, err := os.Readlink(filepath.Join("/proc", pid, "ns", "net"))
		if err != nil {
			continue // 进程刚退出
		}
		mntNS, _ := os.Readlink(filepath.Join("/proc", pid, "ns", "mnt"))
		if netNS == selfNet || mntNS == selfMnt {
			t.Errorf("Chrome 进程 %s 没进盒子：net=%s mnt=%s", pid, netNS, mntNS)
		}
	}

	page := openPage(ctx, t, endpoint)
	defer page.Close()
	if err := page.Call(ctx, "Page.navigate", map[string]any{"url": "https://example.com/"}, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var result struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = page.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, &result)
		if strings.Contains(result.Result.Value, "Example Domain") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("经代理打不开公网网页，标题：%q", result.Result.Value)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// 网页想直连本机端口（绕过代理）：盒子里没有这个端口。
	var probe struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	local := listenReply(t)
	expression := `new Promise(r => { const ws = new WebSocket("ws://` + local + `/"); ws.onopen = () => r("open"); ws.onerror = () => r("error"); setTimeout(() => r("timeout"), 5000) })`
	if err := page.Call(ctx, "Runtime.evaluate", map[string]any{"expression": expression, "awaitPromise": true, "returnByValue": true}, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Result.Value == "open" {
		t.Fatal("网页连上了本机端口")
	}
}

// chromeProcessesFor 找出命令行里带着这份 profile 的进程。
func chromeProcessesFor(t *testing.T, dataDir string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []string
	for _, entry := range entries {
		if strings.Trim(entry.Name(), "0123456789") != "" {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(cmdline), "\x00")
		if len(args) == 0 || strings.Contains(args[0], "bwrap") || !strings.Contains(string(cmdline), dataDir) {
			continue
		}
		if !strings.Contains(string(cmdline), "--no-sandbox") && strings.Contains(string(cmdline), "--user-data-dir") {
			t.Errorf("盒子里的 Chrome 没带 --no-sandbox：%s", strings.Join(args, " "))
		}
		pids = append(pids, entry.Name())
	}
	return pids
}
