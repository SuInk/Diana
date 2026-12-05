// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

func TestRelationRenderDependenciesReportFontAndBrowserSeparately(t *testing.T) {
	browser := ResolverDependency{
		Name:      browserDependencyName,
		Available: true,
		Path:      "/test/chrome",
		Version:   "Chromium test",
	}
	deps := RelationRenderDependencies([]ResolverDependency{browser})
	if len(deps) != 2 {
		t.Fatalf("dependencies=%#v", deps)
	}
	if deps[0].Name != relationFontDependencyName {
		t.Fatalf("first dependency should report the font path: %#v", deps[0])
	}
	if deps[1].Name != browserDependencyName || !deps[1].Available || deps[1].Path != browser.Path {
		t.Fatalf("browser probe was not preserved: %#v", deps[1])
	}
}

func TestBrowserDependencyUsesSystemInstaller(t *testing.T) {
	lookup := func(name string) (string, error) {
		if name == "apk" {
			return "/sbin/apk", nil
		}
		return "", fmt.Errorf("missing")
	}
	deps := browserDependenciesFromStatus(agent.RenderBrowserStatus{Detail: "missing browser"}, "linux", lookup)
	if len(deps) != 1 || deps[0].Available || !deps[0].Installable || deps[0].Installer != "apk" {
		t.Fatalf("wrong installer: %#v", deps)
	}
	deps = browserDependenciesFromStatus(agent.RenderBrowserStatus{Available: true, Path: "/usr/bin/chromium", Version: "Chromium 142"}, "linux", lookup)
	if !deps[0].Available || deps[0].Installable || deps[0].Path != "/usr/bin/chromium" {
		t.Fatalf("existing browser not reused: %#v", deps)
	}
	deps = browserDependenciesFromStatus(agent.RenderBrowserStatus{Detail: "screenshot failed"}, "linux", func(string) (string, error) { return "", fmt.Errorf("missing") })
	if runningOnMusl() {
		// musl（Alpine）上没有 CfT 退路，保持「手动安装」提示。
		if deps[0].Installable || !strings.Contains(deps[0].Detail, "手动安装") || !strings.Contains(deps[0].Detail, "screenshot failed") {
			t.Fatalf("musl should keep manual-install hint: %#v", deps)
		}
	} else if !deps[0].Installable || deps[0].Installer != "Chrome for Testing" ||
		!strings.Contains(deps[0].Detail, "无 root 下载") || !strings.Contains(deps[0].Detail, "screenshot failed") {
		t.Fatalf("missing installer: %#v", deps)
	}
	// 非 Linux 没有 headless shell 退路，保持原来的「手动安装」提示。
	deps = browserDependenciesFromStatus(agent.RenderBrowserStatus{Detail: "screenshot failed"}, "darwin", func(string) (string, error) { return "", fmt.Errorf("missing") })
	if deps[0].Installable || !strings.Contains(deps[0].Detail, "手动安装") {
		t.Fatalf("darwin should keep manual-install hint: %#v", deps)
	}
}

// 浏览器页一打开，来源状态和插件依赖两个接口同时到；缓存还空时它们该共用一次探测，
// 而不是各起一遍 Chrome。
func TestBrowserDependenciesShareColdProbe(t *testing.T) {
	browserDepsMu.Lock()
	saved := browserDepsCache
	browserDepsCache = nil
	browserDepsMu.Unlock()
	savedProbe := browserDependencyProbe
	t.Cleanup(func() {
		browserDepsMu.Lock()
		browserDepsCache = saved
		browserDepsMu.Unlock()
		browserDependencyProbe = savedProbe
	})

	var probes atomic.Int32
	release := make(chan struct{})
	browserDependencyProbe = func() []ResolverDependency {
		probes.Add(1)
		<-release
		return []ResolverDependency{{Name: browserDependencyName, Available: true}}
	}

	var wg sync.WaitGroup
	results := make([][]ResolverDependency, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = BrowserDependencies()
		}(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := probes.Load(); got != 1 {
		t.Fatalf("probes=%d, want 1", got)
	}
	for i, deps := range results {
		if len(deps) != 1 || !deps[0].Available {
			t.Fatalf("result %d=%#v", i, deps)
		}
	}
	// 之后直接读缓存，不再探测。
	BrowserDependencies()
	if got := probes.Load(); got != 1 {
		t.Fatalf("probes after cache=%d, want 1", got)
	}
}
