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

// 真 Chrome 跑在这台机器试跑出来的那一层里：
//   - bubblewrap：每个 Chrome 进程都在自己的网络和挂载命名空间里、带着 --no-sandbox，
//     盒子外经转发连得上调试端口。
//   - Landlock：Chrome 进程带着 no_new_privs（启动器套规则时设的），Chrome 自带沙箱照开。
//
// 两种都要经代理打得开网页、直连不了本机端口。
func TestSandboxBrowserRunsInsideOuterSandboxIntegration(t *testing.T) {
	tier := OuterSandboxLevel()
	if want := os.Getenv("DIANA_EXPECT_OUTER_SANDBOX"); want != "" && tier != want {
		t.Fatalf("这台机器试跑出来是 %s，应当是 %s", tier, want)
	}
	switch tier {
	case OuterSandboxBubblewrap, OuterSandboxLandlock, OuterSandboxLandlockFS:
	default:
		t.Skipf("这台机器的系统沙箱是 %s", tier)
	}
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

	pids := chromeProcessesFor(t, browser.dataDir, tier == OuterSandboxBubblewrap)
	if len(pids) == 0 {
		t.Fatalf("找不到用 %s 的 Chrome 进程", browser.dataDir)
	}
	selfNet, _ := os.Readlink("/proc/self/ns/net")
	selfMnt, _ := os.Readlink("/proc/self/ns/mnt")
	for _, pid := range pids {
		if tier != OuterSandboxBubblewrap {
			status, err := os.ReadFile(filepath.Join("/proc", pid, "status"))
			if err == nil && !strings.Contains(string(status), "NoNewPrivs:\t1") {
				t.Errorf("Chrome 进程 %s 没经过 Landlock 启动器（no_new_privs 没设）", pid)
			}
			continue
		}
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
// noSandbox 表示这一层应当关掉 Chrome 自带的沙箱（bubblewrap），否则应当开着（Landlock）。
func chromeProcessesFor(t *testing.T, dataDir string, noSandbox bool) []string {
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
		if strings.Contains(string(cmdline), "--user-data-dir") && strings.Contains(string(cmdline), "--no-sandbox") != noSandbox {
			t.Errorf("Chrome 的 --no-sandbox 和这一层不符（应当 %v）：%s", noSandbox, strings.Join(args, " "))
		}
		pids = append(pids, entry.Name())
	}
	return pids
}
