package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 文件解析、文件交付内化后不在插件列表里，参数改由机器人页经 builtin-settings 读、
// 经原来的 settings 接口写。这里钉住：列表里看不到、机器人页读得到、存下的值读得回来。
func TestBuiltInPluginSettingsMoveToBotPage(t *testing.T) {
	const parserID, deliveryID = "official.file-parser-go", "official.file-delivery"
	r := assistant.NewRuntime(assistant.BotConfig{ID: "qq-a"}, fakeChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, nil)
	h := NewBotHandlerWithFactory(context.Background(), r, nil)
	profiles := NewMemoryBotProfileStore(r.ProfileConfig(""))
	if err := profiles.SaveProfiles(assistant.ProfileSet{Profiles: []assistant.BotConfig{
		{ID: "qq-a", Platform: assistant.PlatformOneBotV11},
		{ID: "qq-b", Platform: assistant.PlatformOneBotV11},
	}}); err != nil {
		t.Fatal(err)
	}
	h.SetProfileStore(profiles)
	router := botTestRouter(h)

	get := func(path string) []assistant.PluginState {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		var states []assistant.PluginState
		if err := json.Unmarshal(rec.Body.Bytes(), &states); err != nil {
			t.Fatal(err)
		}
		return states
	}
	find := func(states []assistant.PluginState, id string) (assistant.PluginState, bool) {
		for _, state := range states {
			if state.Manifest.ID == id {
				return state, true
			}
		}
		return assistant.PluginState{}, false
	}

	for _, id := range []string{parserID, deliveryID} {
		if _, ok := find(get("/api/assistant/plugins?profile=qq-a"), id); ok {
			t.Fatalf("%s 已内化，不该再出现在插件列表里", id)
		}
		if _, ok := find(get("/api/assistant/plugins/builtin-settings"), id); !ok {
			t.Fatalf("%s 的参数应当能在机器人页读到", id)
		}
	}

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/assistant/plugins/"+parserID+"/settings", strings.NewReader(`{"settings":{"max_chars":3000}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	saved, _ := find(get("/api/assistant/plugins/builtin-settings"), parserID)
	if got, _ := saved.Settings["max_chars"].(float64); got != 3000 {
		t.Fatalf("max_chars = %v, want 3000", saved.Settings["max_chars"])
	}
}
