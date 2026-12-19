// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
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
	}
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
		got = append(got, scope.Scope+"|"+scope.BotName+"|"+scope.Platform+"|"+scope.SessionLabel)
	}
	want := []string{"s-multi|小 A|qq|群 5", "s-group|小 A|qq|群 123", "s-dm|小 A|qq|ns · 私聊 9", "s-old|||"}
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
