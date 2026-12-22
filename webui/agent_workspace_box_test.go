// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/gin-gonic/gin"
)

type boxTestNames struct{}

func (boxTestNames) GroupNamesByID(_ context.Context, ids []string) map[string]string {
	names := map[string]string{}
	for _, id := range ids {
		if id == "123" {
			names[id] = "测试群"
		}
	}
	return names
}

func (boxTestNames) ResolveUserDisplayNames(context.Context, []string) (map[string]string, error) {
	return map[string]string{"9": "小满", "123": "不该用到群上"}, nil
}

// 容器范围用宿主目录模拟：后端只经 FileStore 访问，换成 HostFileStore 行为一样。
func newBoxWorkspaceTestRouter(t *testing.T, scopes map[string]string) (*gin.Engine, map[string]string) {
	t.Helper()
	dirs := map[string]string{}
	var registered []agent.BoxScope
	for scope, key := range scopes {
		dirs[scope] = t.TempDir()
		registered = append(registered, agent.BoxScope{Scope: scope, Key: key})
	}
	handler := newAgentWorkspaceTestHandler(t.TempDir())
	handler.box = agentWorkspaceBoxBackend{
		status: func() (bool, string) { return true, "" },
		scopes: func() ([]agent.BoxScope, error) { return registered, nil },
		store: func(scope string) (agent.FileStore, error) {
			dir, ok := dirs[scope]
			if !ok {
				return nil, &fs.PathError{Op: "open", Path: scope, Err: fs.ErrNotExist}
			}
			return agent.HostFileStore(agent.Config{WorkDir: dir}), nil
		},
		sizes: func(context.Context) (map[string]int64, error) {
			sizes := map[string]int64{}
			for scope := range dirs {
				sizes[scope] = 7
			}
			return sizes, nil
		},
		reset: func(_ context.Context, scope string) error {
			dir, ok := dirs[scope]
			if !ok {
				return &fs.PathError{Op: "open", Path: scope, Err: fs.ErrNotExist}
			}
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			return os.Mkdir(dir, 0o755)
		},
	}
	handler.names = boxTestNames{}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler.Register(router)
	return router, dirs
}

func TestAgentWorkspaceBoxOverviewNamesSessions(t *testing.T) {
	router, _ := newBoxWorkspaceTestRouter(t, map[string]string{
		"s-old":   "",
		"s-group": `["bot-a","qq","group:123"]`,
		"s-dm":    `["bot-a","qq","ns:private:9"]`,
		// 多机器人时命名空间就是机器人 ID，副标题已经有机器人名，标题不再重复它。
		"s-multi": `["bot-a","qq","bot-a:group:5"]`,
	})
	recorder := serveWorkspace(router, http.MethodGet, "/api/workspace/box", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var overview AgentWorkspaceBoxOverview
	if err := json.Unmarshal(recorder.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, scope := range overview.Scopes {
		got = append(got, scope.Scope+"|"+scope.BotName+"|"+scope.Platform+"|"+scope.SessionLabel+"|"+scope.SessionID+"|"+scope.SessionName)
	}
	want := []string{"s-multi|小 A|qq|群 5|5|", "s-group|小 A|qq|群 123|123|测试群", "s-dm|小 A|qq|ns · 私聊 9|9|小满", "s-old|||||"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scopes = %v, want %v", got, want)
	}
}

func TestAgentWorkspaceBoxListsAndServesFiles(t *testing.T) {
	router, dirs := newBoxWorkspaceTestRouter(t, map[string]string{"s-group": `["bot-a","qq","group:123"]`})
	writeWorkspaceTestFile(t, dirs["s-group"], "outputs/plot.png", "\x89PNG\r\n\x1a\n")
	writeWorkspaceTestFile(t, dirs["s-group"], "paper.html", "<script>alert(1)</script>")
	if err := os.Symlink(filepath.Join(dirs["s-group"], "gone"), filepath.Join(dirs["s-group"], "dead")); err != nil {
		t.Fatal(err)
	}

	recorder := getWorkspace(t, router, "/api/system/workspace", "", "box", "s-group")
	if recorder.Code != http.StatusOK {
		t.Fatalf("list: %d %s", recorder.Code, recorder.Body.String())
	}
	var listing AgentWorkspaceListing
	if err := json.Unmarshal(recorder.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range listing.Entries {
		names = append(names, entry.Name+":"+entry.Kind)
	}
	if strings.Join(names, ",") != "outputs:dir,dead:link,paper.html:file" || listing.Root != "/work/s-group" {
		t.Fatalf("listing = %v root %q", names, listing.Root)
	}

	sub := getWorkspace(t, router, "/api/system/workspace", "outputs", "box", "s-group")
	if sub.Code != http.StatusOK || !strings.Contains(sub.Body.String(), `"path":"outputs/plot.png"`) {
		t.Fatalf("sub listing: %d %s", sub.Code, sub.Body.String())
	}

	file := getWorkspace(t, router, "/api/system/workspace/file", "paper.html", "box", "s-group")
	if file.Code != http.StatusOK || file.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		!strings.Contains(file.Header().Get("Content-Security-Policy"), "sandbox") || file.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("file: %d %v", file.Code, file.Header())
	}
	if image := getWorkspace(t, router, "/api/system/workspace/file", "outputs/plot.png", "box", "s-group", "download", "1"); image.Code != http.StatusOK ||
		!strings.HasPrefix(image.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %v", image.Code, image.Header())
	}

	for _, tc := range []struct{ endpoint, rel, scope string }{
		{"/api/system/workspace", "", "s-unknown"},
		{"/api/system/workspace/file", "missing.txt", "s-group"},
	} {
		if res := getWorkspace(t, router, tc.endpoint, tc.rel, "box", tc.scope); res.Code != http.StatusNotFound {
			t.Fatalf("%s %q in %s: status %d", tc.endpoint, tc.rel, tc.scope, res.Code)
		}
	}
	if res := getWorkspace(t, router, "/api/system/workspace", "../x", "box", "s-group"); res.Code != http.StatusBadRequest {
		t.Fatalf("dot-dot: status %d", res.Code)
	}
}

func TestAgentWorkspaceDirSizes(t *testing.T) {
	router, dirs := newBoxWorkspaceTestRouter(t, map[string]string{"s-group": `["bot-a","qq","group:123"]`})
	writeWorkspaceTestFile(t, dirs["s-group"], "outputs/a.txt", "12345")
	writeWorkspaceTestFile(t, dirs["s-group"], "outputs/deep/b.txt", "678")
	writeWorkspaceTestFile(t, dirs["s-group"], "top.txt", "ignored")
	if err := os.Mkdir(filepath.Join(dirs["s-group"], "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 链接到目录的不算，免得把工作区外面的东西也遍历一遍。
	if err := os.Symlink(filepath.Join(dirs["s-group"], "outputs"), filepath.Join(dirs["s-group"], "linked")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rel  string
		want string
	}{
		{"", `{"sizes":{"empty":0,"outputs":8}}`},
		{"outputs", `{"sizes":{"deep":3}}`},
	} {
		if res := getWorkspace(t, router, "/api/system/workspace/sizes", tc.rel, "box", "s-group"); res.Code != http.StatusOK || res.Body.String() != tc.want {
			t.Fatalf("%q: %d %s", tc.rel, res.Code, res.Body.String())
		}
	}
	if res := getWorkspace(t, router, "/api/system/workspace/sizes", "../x"); res.Code != http.StatusBadRequest {
		t.Fatalf("dot-dot: status %d", res.Code)
	}
	if res := getWorkspace(t, router, "/api/system/workspace/sizes", "", "box", "s-unknown"); res.Code != http.StatusNotFound {
		t.Fatalf("unknown scope: status %d", res.Code)
	}
	if res := serveWorkspace(router, http.MethodGet, "/api/workspace/box/sizes", ""); res.Code != http.StatusOK || res.Body.String() != `{"sizes":{"s-group":7}}` {
		t.Fatalf("scope sizes: %d %s", res.Code, res.Body.String())
	}
}

func TestAgentWorkspaceBoxDeleteAndReset(t *testing.T) {
	router, dirs := newBoxWorkspaceTestRouter(t, map[string]string{"s-group": `["bot-a","qq","group:123"]`, "s-other": ""})
	dir := dirs["s-group"]
	writeWorkspaceTestFile(t, dir, "outputs/a.txt", "12345")
	writeWorkspaceTestFile(t, dir, ".home/.cache/x", "cache")
	writeWorkspaceTestFile(t, dir, "keep/bot-a/k.txt", "keep")
	writeWorkspaceTestFile(t, dirs["s-other"], "mine.txt", "other")
	post := func(endpoint, body string) int {
		t.Helper()
		return serveWorkspace(router, http.MethodPost, endpoint, body).Code
	}
	for _, rel := range []string{".home", "keep", "keep/bot-a", ".trash", "../x"} {
		if code := post("/api/workspace/delete", `{"box":"s-group","path":"`+rel+`"}`); code != http.StatusBadRequest {
			t.Fatalf("delete %s: status %d", rel, code)
		}
	}
	for _, rel := range []string{"outputs/a.txt", ".home/.cache"} {
		if code := post("/api/workspace/delete", `{"box":"s-group","path":"`+rel+`"}`); code != http.StatusOK {
			t.Fatalf("delete %s: status %d", rel, code)
		}
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s 还在：%v", rel, err)
		}
	}
	if found, _ := filepath.Glob(filepath.Join(dir, ".trash", "*", "outputs", "a.txt")); len(found) != 1 {
		t.Fatalf("回收站里没有 a.txt：%v", found)
	}
	if code := post("/api/workspace/trash/empty?box=s-group", ""); code != http.StatusOK {
		t.Fatalf("empty trash: %d", code)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".trash", "*")); len(left) != 0 {
		t.Fatalf("回收站没清空：%v", left)
	}
	if code := post("/api/workspace/box/reset", `{"scope":"s-unknown"}`); code != http.StatusNotFound {
		t.Fatalf("reset unknown: %d", code)
	}
	if code := post("/api/workspace/box/reset", `{"scope":"s-group"}`); code != http.StatusOK {
		t.Fatalf("reset: %d", code)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("没清空：%v", left)
	}
	if _, err := os.Stat(filepath.Join(dirs["s-other"], "mine.txt")); err != nil {
		t.Fatalf("别的会话被动了：%v", err)
	}
}
