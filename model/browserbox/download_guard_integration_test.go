// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build browser_integration

package browserbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 群友沙箱和个人浏览器里，网页自己触发的下载不能落到这台机器上；守卫一断就恢复成
// 允许下载——对照这一步证明拦住下载的正是守卫，而不是测试页面本身下不下来。
func TestUserBrowserDeniesDownloadsIntegration(t *testing.T) {
	dir := t.TempDir()
	pool := NewSandboxSessionPool(dir, nil)
	defer pool.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	browser := pool.NewSandboxRequest("bot", "telegram", "alice")
	defer browser.Close()
	endpoint, err := browser.Endpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	page := openPage(ctx, t, endpoint)
	defer page.Close()

	blocked := randomFileName(t)
	clickDownload(ctx, t, page, blocked)
	if path := findFile(t, blocked, dir); path != "" {
		t.Fatalf("download was saved while denied: %s", path)
	}

	// 对照：断开守卫、改成允许下载到浏览器自己的目录后，同样的下载会落盘。默认下载
	// 目录（家目录里）在系统沙箱里本来就写不进去，所以对照要指定一个写得进去的目录。
	pool.mu.Lock()
	guard := browser.entry.downloads
	profileDir := browser.entry.dataDir
	pool.mu.Unlock()
	guard.Close()
	allow := allowDownloads(ctx, t, endpoint, profileDir)
	defer allow.Close()
	allowed := randomFileName(t)
	clickDownload(ctx, t, page, allowed)
	path := findFile(t, allowed, dir)
	if path == "" {
		t.Fatal("control download did not happen; the test page cannot prove the guard works")
	}
	_ = os.Remove(path)

	// 守卫断了，同一个浏览器不能再交出去：下一次取会关掉重开、重新禁下载。
	_ = browser.Close()
	again := pool.NewSandboxRequest("bot", "telegram", "alice")
	defer again.Close()
	reopened, err := again.Endpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pool.mu.Lock()
	renewed := again.entry.downloads
	pool.mu.Unlock()
	if !renewed.Covers(reopened) {
		t.Fatal("browser handed out without a live download guard")
	}
}

// 网页不能自己跳到 file://：工具层只放 http/https，网页里的跳转由 Chrome 挡住。
// 数据目录放在家目录里，和实际部署（~/Library/Application Support/diana）一样：
// 系统沙箱拦着家目录，浏览器自己的目录仍要放得开、照样能开网页。
func TestUserBrowserPageCannotNavigateToFileIntegration(t *testing.T) {
	pool := NewSandboxSessionPool(homeTempDir(t), nil)
	defer pool.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	browser := pool.NewSandboxRequest("bot", "telegram", "bob")
	defer browser.Close()
	endpoint, err := browser.Endpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	page := openPage(ctx, t, endpoint)
	defer page.Close()
	if err := page.Call(ctx, "Page.navigate", map[string]any{"url": "https://example.com/"}, nil); err != nil {
		t.Fatal(err)
	}
	waitForURL(ctx, t, page, "https://example.com/")
	_ = page.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href = 'file:///etc/hosts'"}, nil)
	time.Sleep(2 * time.Second)
	if got := currentURL(ctx, t, page); strings.HasPrefix(got, "file:") {
		t.Fatalf("page navigated itself to %s", got)
	}
}

func homeTempDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".diana-browser-test-")
	if err != nil {
		t.Skipf("家目录不可写：%v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func allowDownloads(ctx context.Context, t *testing.T, endpoint, dir string) *Session {
	t.Helper()
	target, err := browserWebSocket(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	session, err := Dial(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Call(ctx, "Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": dir}, nil); err != nil {
		t.Fatal(err)
	}
	return session
}

func openPage(ctx context.Context, t *testing.T, endpoint string) *Session {
	t.Helper()
	target, err := OpenTab(ctx, endpoint, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	page, err := Dial(ctx, target.WebSocketDebuggerURL)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func clickDownload(ctx context.Context, t *testing.T, page *Session, name string) {
	t.Helper()
	html := `<a id="d" download="` + name + `" href="data:application/octet-stream;base64,aGVsbG8=">d</a>`
	if err := page.Call(ctx, "Page.navigate", map[string]any{"url": "data:text/html," + html}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if err := page.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "document.getElementById('d').click()"}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
}

func randomFileName(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return "diana-download-" + hex.EncodeToString(raw) + ".bin"
}

// findFile 在浏览器数据目录和当前用户的下载目录里找这个文件（Chrome 在 macOS 上的
// 默认下载目录不跟 HOME 环境变量走）。
func findFile(t *testing.T, name string, roots ...string) string {
	t.Helper()
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, "Downloads"))
	}
	for _, root := range roots {
		var found string
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(entry.Name(), strings.TrimSuffix(name, ".bin")) {
				found = path
				return filepath.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

func currentURL(ctx context.Context, t *testing.T, page *Session) string {
	t.Helper()
	var result struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := page.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}, &result); err != nil {
		t.Fatal(err)
	}
	return result.Result.Value
}

func waitForURL(ctx context.Context, t *testing.T, page *Session, want string) {
	t.Helper()
	for ctx.Err() == nil {
		if currentURL(ctx, t, page) == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("page never reached %s", want)
}
