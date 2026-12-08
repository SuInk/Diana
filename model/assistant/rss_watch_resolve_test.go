// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newResolveTestRuntime(client *http.Client) *Runtime {
	return NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(NewRSSWatchPlugin(client)), nil, &stubReminderStore{}, nil, nil)
}

func TestResolveRSSWatchSourceFindsFeedDeclaredInPage(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>站点</title><link rel="stylesheet" href="/a.css"><link rel="alternate" type="application/rss+xml" href="/news/feed.xml"></head><body><link rel="alternate" type="application/rss+xml" href="/ignored.xml"></body></html>`))
	})
	mux.HandleFunc("/news/feed.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rssTestBody(
			rssTestItem("2", "第二条新闻", "b", "Fri, 14 Aug 2026 11:00:00 +0800"),
			rssTestItem("1", "第一条新闻", "a", "Fri, 14 Aug 2026 10:00:00 +0800"),
		)))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	resolved, err := newResolveTestRuntime(server.Client()).ResolveRSSWatchSource(context.Background(), "", server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Kind != "rss" || resolved.Value != server.URL+"/news/feed.xml" || resolved.FeedURL != resolved.Value {
		t.Fatalf("resolved=%#v", resolved)
	}
	if len(resolved.Recent) != 2 || resolved.Recent[0] != "第二条新闻" {
		t.Fatalf("recent=%#v", resolved.Recent)
	}
}

func TestResolveRSSWatchSourceFallsBackToCommonPaths(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<html><head><title>没声明 Feed</title></head></html>`))
	})
	mux.HandleFunc("/rss.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rssTestBody(rssTestItem("1", "只有一条", "a", "Fri, 14 Aug 2026 10:00:00 +0800"))))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	resolved, err := newResolveTestRuntime(server.Client()).ResolveRSSWatchSource(context.Background(), "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Value != server.URL+"/rss.xml" {
		t.Fatalf("resolved=%#v", resolved)
	}
}

func TestResolveRSSWatchSourceAcceptsFeedURLDirectly(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(rssTestBody(rssTestItem("1", "直接是 Feed", "a", "Fri, 14 Aug 2026 10:00:00 +0800"))))
	}))
	defer server.Close()

	resolved, err := newResolveTestRuntime(server.Client()).ResolveRSSWatchSource(context.Background(), "", server.URL+"/feed")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Value != server.URL+"/feed" || requests != 1 {
		t.Fatalf("resolved=%#v requests=%d", resolved, requests)
	}
}

func TestResolveRSSWatchSourceReportsPageWithoutFeed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<html><body>hello</body></html>`))
	}))
	defer server.Close()

	_, err := newResolveTestRuntime(server.Client()).ResolveRSSWatchSource(context.Background(), "", server.URL)
	if err == nil || !strings.Contains(err.Error(), "没找到 RSS/Atom") {
		t.Fatalf("err=%v", err)
	}
}

func TestClassifyRSSWatchInput(t *testing.T) {
	cases := []struct {
		raw, kind, value string
	}{
		{"@OpenAI", "twitter", "OpenAI"},
		{"https://x.com/OpenAI/status/1", "twitter", "OpenAI"},
		{"twitter.com/sama", "twitter", "sama"},
		{"https://space.bilibili.com/123456", "bilibili", "https://space.bilibili.com/123456"},
		{"live:42", "bilibili", "live:42"},
		{"sspai.com", "rss", "https://sspai.com"},
		{"https://www.ithome.com/rss/", "rss", "https://www.ithome.com/rss/"},
	}
	for _, tc := range cases {
		got, err := classifyRSSWatchInput(tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if got.Kind != tc.kind || got.Value != tc.value {
			t.Fatalf("%s: got %#v", tc.raw, got)
		}
	}
	// x.com 的功能页不是用户主页，按普通网址处理而不是当成用户名 home。
	if got, err := classifyRSSWatchInput("https://x.com/home"); err != nil || got.Kind != "rss" {
		t.Fatalf("x.com/home: %#v %v", got, err)
	}
	if _, err := classifyRSSWatchInput("随便写点什么"); err == nil {
		t.Fatal("expected error for unrecognized input")
	}
}
