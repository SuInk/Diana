// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// remoteTestCatalog 造一份带 n 家服务商的 api.json，其中 relay 家登记 model 的窗口
// 和单价，用来认出拿到的是哪份数据。
func remoteTestCatalog(providers int, model string, window int64) string {
	parts := []string{fmt.Sprintf(`"relay":{"api":"https://relay.example/v1","models":{%q:{"limit":{"context":%d},"cost":{"input":1.5,"output":6},"extra_field":"ignored"}}}`, model, window)}
	for i := 1; i < providers; i++ {
		parts = append(parts, fmt.Sprintf(`"filler-%d":{"models":{}}`, i))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// bundledTestCatalog 模拟一份有 bundled 家服务商的打包快照。
func bundledTestCatalog(t *testing.T, bundled int) *ModelsDevCatalog {
	t.Helper()
	source, _, _, err := BuildModelsDevSnapshot([]byte(remoteTestCatalog(bundled, "old-model", 1000)))
	if err != nil {
		t.Fatal(err)
	}
	return &ModelsDevCatalog{source: source}
}

func relayWindow(c *ModelsDevCatalog, model string) int64 {
	providers, _ := c.data()
	return providers["relay"][model].ContextWindowTokens
}

func TestModelsDevRemoteRefreshReplacesCatalogAndCaches(t *testing.T) {
	var requests, conditional atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(remoteTestCatalog(4, "new-model", 400000)))
	}))
	defer server.Close()
	catalog := bundledTestCatalog(t, 4)
	opts := ModelsDevRefreshOptions{URL: server.URL, CacheDir: t.TempDir(), AppVersion: "v1.0.0", Client: server.Client()}

	var meta modelsDevCacheMeta
	if updated, err := catalog.refreshRemote(context.Background(), opts, &meta); err != nil || !updated {
		t.Fatalf("refresh = %v, %v", updated, err)
	}
	if got := relayWindow(catalog, "new-model"); got != 400000 {
		t.Fatalf("window = %d, want remote value", got)
	}
	// 单价也跟着换成远程那份。
	data := catalog.load()
	if price, provider, ok := data.prices.lookup(data.source, "new-model"); !ok || provider != "relay" || price.Input != 1.5 {
		t.Fatalf("price = %#v %q %v", price, provider, ok)
	}
	// 第二次带 ETag，服务端回 304，数据不变。
	if updated, err := catalog.refreshRemote(context.Background(), opts, &meta); err != nil || updated {
		t.Fatalf("conditional refresh = %v, %v", updated, err)
	}
	if conditional.Load() != 1 || relayWindow(catalog, "new-model") != 400000 {
		t.Fatalf("conditional = %d", conditional.Load())
	}

	// 重启后同版本直接用落盘缓存，并接着带 ETag 请求。
	restarted := bundledTestCatalog(t, 4)
	restored := restarted.loadRemoteCache(opts)
	if restored.ETag != `"v1"` || relayWindow(restarted, "new-model") != 400000 {
		t.Fatalf("restored meta = %+v", restored)
	}
	// 换了版本就弃用缓存，先用新版本打包的快照。
	upgraded := bundledTestCatalog(t, 4)
	opts.AppVersion = "v1.0.1"
	if meta := upgraded.loadRemoteCache(opts); meta.ETag != "" || relayWindow(upgraded, "old-model") != 1000 {
		t.Fatalf("cache from another version was used: %+v", meta)
	}
}

func TestModelsDevRemoteRefreshKeepsCurrentCatalogOnBadData(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"server error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"not json":     func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>blocked</html>")) },
		"empty":        func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) },
		// 服务商数不到打包快照一半，当作残缺数据拒收。
		"truncated": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(remoteTestCatalog(3, "new-model", 400000)))
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(handler)
			defer server.Close()
			dir := t.TempDir()
			catalog := bundledTestCatalog(t, 10)
			var meta modelsDevCacheMeta
			opts := ModelsDevRefreshOptions{URL: server.URL, CacheDir: dir, AppVersion: "v1", Client: server.Client()}
			if _, err := catalog.refreshRemote(context.Background(), opts, &meta); err == nil {
				t.Fatal("bad response accepted")
			}
			if relayWindow(catalog, "old-model") != 1000 {
				t.Fatal("bundled catalog was replaced")
			}
			if _, err := os.Stat(filepath.Join(dir, modelsDevCacheFile)); !os.IsNotExist(err) {
				t.Fatalf("bad data was cached: %v", err)
			}
		})
	}
}

// 远程数据和打包快照走同一套裁剪：多余字段丢掉，解出来和直接解原文一致。
func TestBuildModelsDevSnapshotMatchesDecoder(t *testing.T) {
	body := remoteTestCatalog(2, "m", 123)
	source, providers, models, err := BuildModelsDevSnapshot([]byte(body))
	if err != nil || providers != 2 || models != 1 {
		t.Fatalf("build = %d providers %d models, %v", providers, models, err)
	}
	data, err := newModelsDevData(source)
	if err != nil {
		t.Fatal(err)
	}
	if data.providers["relay"]["m"].ContextWindowTokens != 123 || data.apis["relay"] != "https://relay.example/v1" {
		t.Fatalf("decoded = %#v", data.providers["relay"])
	}
	again, _, _, _ := BuildModelsDevSnapshot([]byte(body))
	if string(again) != string(source) {
		t.Fatal("snapshot is not deterministic")
	}
}
