// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

// send(files=[{url}]) 直接发公网图片；防盗链站点靠 headers 过，拿到网页时不能当图片发。
func TestPrepareFinalizeFilesFromURL(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "true")
	photo := testTinyPNG(t)
	var agents []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents = append(agents, r.UserAgent())
		if r.Referer() != "https://example.com/post" {
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>no hotlink</body></html>"))
			return
		}
		_, _ = w.Write(photo)
	}))
	defer server.Close()
	rt := NewRuntime(BotConfig{OwnerID: "owner", AgentMode: AgentModeStandard}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-2", MessageID: "ask"}
	prepare := func(item agent.FinalizeFile) (preparedFinalizeFiles, error) {
		return rt.prepareFinalizeFiles(context.Background(), event, false, []agent.FinalizeFile{item})
	}
	link := server.URL + "/a.png"
	const tries = 2 // 头一次拿到网页后，会补上本站 Referer 再取一次
	for _, as := range []string{"", "photo"} {
		if _, err := prepare(agent.FinalizeFile{URL: link, As: as}); err == nil || !strings.Contains(err.Error(), "不是图片") {
			t.Fatalf("as=%q 防盗链网页应报错: %v", as, err)
		}
	}
	// 同一地址刚缓存过占位网页，带上请求头要重新取到正图。
	prepared, err := prepare(agent.FinalizeFile{URL: link, Headers: map[string]string{"referer": "https://example.com/post", "User-Agent": "Mozilla/5.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.photos) != 1 || !bytes.Equal(prepared.photos[0].data, photo) || prepared.photos[0].name != "a.png" {
		t.Fatalf("直链图片没按图片发出: %+v", prepared)
	}
	if len(agents) != tries+1 || agents[tries] != "Mozilla/5.0" {
		t.Fatalf("User-Agent 没带上: %q", agents)
	}
	for _, name := range []string{"Cookie", "Authorization", "Host"} {
		if _, err := prepare(agent.FinalizeFile{URL: link, Headers: map[string]string{name: "x"}}); err == nil || len(agents) != tries+1 {
			t.Fatalf("%s 应在请求前被拒绝: %v", name, err)
		}
	}
	if _, err := prepare(agent.FinalizeFile{URL: link, Path: "a.png"}); err == nil || !strings.Contains(err.Error(), "url") {
		t.Fatalf("url 和 path 同填应报错: %v", err)
	}
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "false")
	if _, err := prepare(agent.FinalizeFile{URL: server.URL + "/other.png"}); err == nil || len(agents) != tries+1 {
		t.Fatalf("内网地址应被拒绝: %v", err)
	}
}

// 没填 Referer 被拒时自动补上来源页重试一次；填过的、限流的不重试。
func TestFetchPublicFileRetriesHotlinkRefusal(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	t.Setenv("DIANA_ALLOW_PRIVATE_HTTP_FETCHES", "true")
	photo := testTinyPNG(t)
	hits := 0
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch {
		case r.URL.Path == "/busy.png":
			w.WriteHeader(http.StatusTooManyRequests)
		case r.Referer() != server.URL+"/" || !strings.HasPrefix(r.UserAgent(), "Mozilla/"):
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = w.Write(photo)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		path    string
		headers map[string]string
		ok      bool
		hits    int
	}{
		{"/a.png", nil, true, 2},
		{"/b.png", map[string]string{"Referer": "https://example.com/"}, false, 1},
		{"/busy.png", nil, false, 1},
	} {
		hits = 0
		payload, err := fetchPublicFile(context.Background(), server.URL+tc.path, tc.headers, true, 1<<20)
		if (err == nil) != tc.ok || hits != tc.hits || (tc.ok && !bytes.Equal(payload.data, photo)) {
			t.Fatalf("%s: err=%v hits=%d", tc.path, err, hits)
		}
	}
	if got := hotlinkHeaders("https://i.pximg.net/a.jpg", nil)["Referer"]; got != "https://www.pixiv.net/" {
		t.Fatalf("图床应填站点域名: %q", got)
	}
}
