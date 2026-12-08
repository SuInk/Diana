// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 识别接口和 rss-watches/:id 系列路由共用前缀，静态段 resolve 不能被当成订阅 ID。
func TestResolveRSSWatchSourceRoute(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>测试源</title><item><guid>1</guid><title>头条</title></item></channel></rss>`))
	}))
	defer feed.Close()
	runtime := assistant.NewRuntime(assistant.BotConfig{OwnerID: "10001"}, fakeChannel{}, assistant.NewPluginManager(assistant.NewRSSWatchPlugin(feed.Client())), nil, nil, nil, nil)
	router := botTestRouter(NewBotHandler(context.Background(), runtime))

	response := performJSONRequest(router, http.MethodPost, "/api/assistant/tasks/rss-watches/resolve", `{"input":"`+feed.URL+`/feed"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var resolved assistant.RSSWatchResolvedSource
	if err := json.Unmarshal(response.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Kind != "rss" || resolved.Name != "测试源" || len(resolved.Recent) != 1 || resolved.Recent[0] != "头条" {
		t.Fatalf("resolved=%#v", resolved)
	}
	if bad := performJSONRequest(router, http.MethodPost, "/api/assistant/tasks/rss-watches/resolve", `{"input":"随便写点"}`); bad.Code != http.StatusBadRequest {
		t.Fatalf("bad input status=%d", bad.Code)
	}
}
