// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/SuInk/diana/model/assistant"

	"github.com/gin-gonic/gin"
)

func TestSPAHandlerCacheHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := http.FS(fstest.MapFS{
		"index.html":          {Data: []byte("<html></html>")},
		"assets/index-abc.js": {Data: []byte("console.log('ok')")},
	})
	router := gin.New()
	router.NoRoute(spaHandler(root))

	tests := []struct {
		path      string
		wantCache string
	}{
		{path: "/", wantCache: "no-cache, must-revalidate"},
		{path: "/settings", wantCache: "no-cache, must-revalidate"},
		{path: "/assets/index-abc.js", wantCache: "public, max-age=31536000, immutable"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != tt.wantCache {
				t.Fatalf("Cache-Control = %q, want %q", got, tt.wantCache)
			}
		})
	}
}

func TestSPAHandlerReturnsNotModifiedForMatchingETag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := http.FS(fstest.MapFS{
		"index.html": {Data: []byte("<html></html>")},
	})
	router := gin.New()
	router.NoRoute(spaHandler(root))

	first := httptest.NewRecorder()
	router.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/", nil))
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("ETag is empty")
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	router.ServeHTTP(second, req)
	if second.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want %d", second.Code, http.StatusNotModified)
	}
	if second.Body.Len() != 0 {
		t.Fatalf("body length = %d, want 0", second.Body.Len())
	}
}

func TestLimitRequestBodyRejectsOversizedPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	called := false
	router := gin.New()
	router.Use(limitRequestBody(4))
	router.POST("/api/test", func(c *gin.Context) {
		called = true
		c.Status(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader("12345"))
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge || called {
		t.Fatalf("status = %d, called = %v", recorder.Code, called)
	}
}

// token 来源：只认启用中的 OneBot 配置档，没有就清空，绝不留着上一次的 token。
func TestBotChannelSetFactoryBindsListenerToEnabledOneBotProfile(t *testing.T) {
	const token = "0123456789abcdef"
	server := assistant.NewOneBotReverseServer(assistant.OneBotConfig{})
	factory := newBotChannelSetFactory(server, &forwardWSOriginTracker{})

	oneBot := assistant.DefaultBotConfig()
	oneBot.ID = "onebot"
	oneBot.Platform = assistant.PlatformOneBotV11
	oneBot.Enabled = true
	oneBot.OneBotReverseWSEndpoint = "ws://127.0.0.1:18080/onebot/v11/ws"
	oneBot.OneBotAccessToken = token

	telegram := assistant.DefaultBotConfig()
	telegram.ID = "telegram"
	telegram.Platform = assistant.PlatformTelegram
	telegram.Enabled = true
	telegram.TelegramBotToken = "telegram-token"

	// 激活档是 Telegram，OneBot 档只是启用着：监听器仍必须绑到 OneBot 档的 token。
	set := assistant.ProfileSet{Profiles: []assistant.BotConfig{telegram, oneBot}}
	factory(set)
	request := httptest.NewRequest("GET", "http://localhost/onebot/v11/ws", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	if recorder.Code == http.StatusUnauthorized {
		t.Fatal("listener rejected the token of the enabled OneBot profile")
	}
	if !server.Status().AccessTokenConfigured {
		t.Fatal("status must report the listener holds a token")
	}

	// OneBot 档被停用后，监听器不能继续拿着旧 token 收连接。
	oneBot.Enabled = false
	factory(assistant.ProfileSet{Profiles: []assistant.BotConfig{telegram, oneBot}})
	if server.Status().AccessTokenConfigured {
		t.Fatal("disabled OneBot profile must clear the listener token")
	}
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest("GET", "http://localhost/onebot/v11/ws", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	server.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 after the profile was disabled", recorder.Code)
	}
	if event := server.Status().LastConnectionEvent; event != "unauthorized:server_token_unset" {
		t.Fatalf("last connection event = %q", event)
	}
}

// TestLoadAppConfigReadsBothLayers 覆盖配置文件的两层：基础设施段每次启动都读，
// 业务段按 WebUI 接口的 payload 字段名解析。
func TestLoadAppConfigReadsBothLayers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `
server:
  host: 0.0.0.0
  port: "19000"
  trusted_proxies:
    - 10.0.0.1
    - "  "
storage:
  db_path: /data/diana.db
  media_max_mb: 25
admin:
  username: owner
update:
  apply_enabled: false
bot:
  platform: onebot-v11
  enabled: true
  onebot_access_token: "0123456789abcdef"
  owner_id: "10001"
  group_triggers: [Diana, diana]
llm_runtime:
  output_token_max: 64000
llm:
  provider: openai_compatible
  base_url: https://api.example.com/v1
  api_key: seed-key
  model: gp5.5
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAppConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != "19000" || cfg.Storage.DBPath != "/data/diana.db" || cfg.Storage.MediaMaxMB != 25 || cfg.Admin.Username != "owner" {
		t.Fatalf("infrastructure layer = %+v %+v %+v", cfg.Server, cfg.Storage, cfg.Admin)
	}
	if got := trimmedList(cfg.Server.TrustedProxies); len(got) != 1 || got[0] != "10.0.0.1" {
		t.Fatalf("trusted proxies = %v", got)
	}
	// 没写的布尔项保持默认值，写了的按写的来——两者必须区分开，否则「没配置」
	// 会被当成「配置为 false」。
	if boolOr(cfg.Update.ApplyEnabled, true) || !boolOr(cfg.Update.ReleaseEnabled, true) {
		t.Fatalf("update flags = %v / %v", cfg.Update.ApplyEnabled, cfg.Update.ReleaseEnabled)
	}
	if cfg.LLMRuntime.OutputTokenMax != 64000 {
		t.Fatalf("output token max = %d", cfg.LLMRuntime.OutputTokenMax)
	}

	bot, seeded, err := cfg.botSeedConfig(defaultOneBotEndpoint("19000"))
	if err != nil {
		t.Fatal(err)
	}
	if !seeded || bot.OneBotAccessToken != "0123456789abcdef" || bot.OwnerID != "10001" || !bot.Enabled {
		t.Fatalf("bot seed = %+v seeded=%v", bot, seeded)
	}
	// 配置文件没写反连地址时按实际端口兜底，不能退回写死的 18080。
	if bot.OneBotReverseWSEndpoint != "ws://127.0.0.1:19000/onebot/v11/ws" {
		t.Fatalf("bot endpoint = %q", bot.OneBotReverseWSEndpoint)
	}
	if len(bot.GroupTriggers) != 2 {
		t.Fatalf("group triggers = %v", bot.GroupTriggers)
	}

	provider, seeded, err := cfg.llmSeedConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !seeded || provider.APIKey != "seed-key" || provider.Model != "gp5.5" || provider.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("llm seed = %+v seeded=%v", provider, seeded)
	}
}

// TestLoadAppConfigTreatsMissingFileAsDefaults 全新部署第一次跑起来就该能进
// 安装向导，而不是先要求写一份 YAML。
func TestLoadAppConfigTreatsMissingFileAsDefaults(t *testing.T) {
	cfg, err := loadAppConfig(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil {
		t.Fatalf("missing config must not fail: %v", err)
	}
	if cfg.path != "" {
		t.Fatalf("path = %q, want empty so startup logs say defaults are in use", cfg.path)
	}
	if _, seeded, err := cfg.botSeedConfig(defaultOneBotEndpoint("18080")); err != nil || seeded {
		t.Fatalf("bot seeded = %v, err = %v", seeded, err)
	}
	if _, seeded, err := cfg.llmSeedConfig(); err != nil || seeded {
		t.Fatalf("llm seeded = %v, err = %v", seeded, err)
	}
}

// TestLoadAppConfigContainerLogDefaults Docker 镜像默认把日志
// 写进挂出来的目录；config.yaml 里写了 log_path 时以配置为准。
func TestLoadAppConfigContainerLogDefaults(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("DIANA_DEPLOYMENT", "docker")
	expectedLog, _ := filepath.Abs(filepath.Join("data", "logs", "diana.log"))
	cfg, err := loadAppConfig(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil || cfg.Storage.LogPath != expectedLog {
		t.Fatalf("missing config: log path = %q, err = %v", cfg.Storage.LogPath, err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("storage:\n  log_path: /srv/diana.log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadAppConfig(path)
	if err != nil || cfg.Storage.LogPath != "/srv/diana.log" {
		t.Fatalf("configured: log path = %q, err = %v", cfg.Storage.LogPath, err)
	}
	if err := os.WriteFile(path, []byte("server:\n  port: \"18080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadAppConfig(path)
	if err != nil || cfg.Storage.LogPath != expectedLog {
		t.Fatalf("unset in config: log path = %q, err = %v", cfg.Storage.LogPath, err)
	}
}

// TestLoadAppConfigRejectsBrokenYAML 配置写错必须直接报错退出，不能静默用默认值
// 顶上去——那样等于把一份没生效的配置留在机器上继续误导人。
func TestLoadAppConfigRejectsBrokenYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  port: \"18080\"\n bad indent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAppConfig(path); err == nil {
		t.Fatal("broken YAML must fail loudly")
	}
}

// TestLoadAppConfigIgnoresRetiredNapCatSection 老安装器会写 napcat.webui_url /
// webui_token。对应的登录管理删掉后这段不再有人读，但升级上来的配置里还留着，
// 不能因此启动失败。
func TestLoadAppConfigIgnoresRetiredNapCatSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "server:\n  port: \"18080\"\nnapcat:\n  webui_url: \"http://127.0.0.1:6099\"\n  webui_token: \"secret\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAppConfig(path)
	if err != nil {
		t.Fatalf("retired napcat section must not fail startup: %v", err)
	}
	if cfg.Server.Port != "18080" {
		t.Fatalf("port = %q", cfg.Server.Port)
	}
}

// 显式参数优先，否则按约定位置查找；旧环境变量不再覆盖配置。
func TestResolveConfigPathPrefersExplicitFlag(t *testing.T) {
	t.Setenv("DIANA_CONFIG", "/from/env.yaml")
	if got := resolveConfigPath([]string{"--config", "/from/flag.yaml"}); got != "/from/flag.yaml" {
		t.Fatalf("path = %q", got)
	}
	if got := resolveConfigPath([]string{"--config=/from/equals.yaml"}); got != "/from/equals.yaml" {
		t.Fatalf("path = %q", got)
	}
	if got := resolveConfigPath(nil); got == "/from/env.yaml" {
		t.Fatalf("path = %q", got)
	}
}

// TestResolveConfigPathFallsBackToDataDir Docker 只挂 /app/data：配置文件放在
// data/config.yaml 也要能找到，但工作目录里的 config.yaml（旧部署的挂载位置）优先。
func TestResolveConfigPathFallsBackToDataDir(t *testing.T) {
	t.Setenv("DIANA_CONFIG", "")
	t.Chdir(t.TempDir())
	if got := resolveConfigPath(nil); got != "" {
		t.Fatalf("empty directory: path = %q", got)
	}
	if err := os.MkdirAll("data", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataDirConfigPath, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigPath(nil); got != dataDirConfigPath {
		t.Fatalf("data dir: path = %q, want %q", got, dataDirConfigPath)
	}
	if err := os.WriteFile(defaultConfigFileName, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolveConfigPath(nil); got != defaultConfigFileName {
		t.Fatalf("working directory: path = %q, want %q", got, defaultConfigFileName)
	}
}

func TestConfigPathNearExecutableFollowsSymlink(t *testing.T) {
	installDir := t.TempDir()
	commandDir := t.TempDir()
	executable := filepath.Join(installDir, "diana")
	configPath := filepath.Join(installDir, defaultConfigFileName)
	commandPath := filepath.Join(commandDir, "diana")
	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, commandPath); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := configPathNearExecutable(commandPath); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
}

func TestOneBotFactorySelectsTransport(t *testing.T) {
	reverse := assistant.NewOneBotReverseServer(assistant.OneBotConfig{})
	httpChannel := assistant.NewOneBotHTTPChannel(assistant.OneBotConfig{})
	forwardTracker := &forwardWSOriginTracker{}
	factory := newBotChannelSetFactory(reverse, forwardTracker, httpChannel)
	profiles := []assistant.BotConfig{}
	for _, mode := range []string{"forward_ws", "http", "reverse_ws"} {
		cfg := assistant.DefaultBotConfig()
		cfg.ID, cfg.Enabled, cfg.OneBotTransport = mode, true, mode
		cfg.OneBotWSEndpoint = "ws://localhost:6700"
		cfg.OneBotHTTPURL = "http://localhost:5700"
		cfg.OneBotHTTPSecret = "http-secret"
		cfg.OneBotAccessToken = mode + "-token"
		profiles = append(profiles, cfg)
	}
	channel := factory(assistant.ProfileSet{Profiles: profiles})
	statuses := channel.(*assistant.MultiChannel).ChannelStatuses()
	if len(statuses) != 3 {
		t.Fatalf("channels=%+v", statuses)
	}
	for _, status := range statuses {
		switch status.ProfileID {
		case "forward_ws":
			if status.Endpoint != "ws://localhost:6700" {
				t.Fatalf("WS endpoint=%s", status.Endpoint)
			}
		case "http":
			if status.Endpoint != "http://localhost:5700" {
				t.Fatalf("HTTP endpoint=%s", status.Endpoint)
			}
		}
	}
	// Disabling HTTP must erase its callback credential even when WS remains.
	profiles[1].Enabled = false
	factory(assistant.ProfileSet{Profiles: profiles})
	w := httptest.NewRecorder()
	httpChannel.ServeHTTP(w, httptest.NewRequest("POST", "/onebot/v11/http", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("disabled HTTP status=%d", w.Code)
	}
}

// 控制台改用 History 路由后，/bot、/groups 这类地址是真的浏览器地址：刷新和直接
// 打开都会先打到后端。这些路径必须回 index.html，由前端自己解析（认不出来的地址
// 前端会收敛到首页），否则用户一刷新就是 404。
func TestSPAHandlerServesIndexForFrontendRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const page = "<html>console</html>"
	root := http.FS(fstest.MapFS{
		"index.html":          {Data: []byte(page)},
		"assets/index-abc.js": {Data: []byte("console.log('ok')")},
	})
	router := gin.New()
	router.NoRoute(spaHandler(root))

	for _, path := range []string{"/", "/bot", "/groups", "/plugins?settings=rss", "/provider", "/nope"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		if rec.Body.String() != page {
			t.Fatalf("%s did not return index.html", path)
		}
	}

	// 接口拼错仍然是 JSON 404，不能被前端路由兜底掩盖成一张页面。
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/typo", nil))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("api 404 = %d %q", rec.Code, rec.Body.String())
	}
}

// config.yaml 的机器人段：写了 agent_mode 就按写的来；没写时明确写着
// agent_enabled: false 的旧配置换算成安全模式，写着 true 或根本没写的按默认的标准模式。
func TestBotSeedConfigMapsLegacyAgentSwitchToMode(t *testing.T) {
	for body, want := range map[string]string{
		"bot:\n  agent_enabled: true\n":                          assistant.AgentModeStandard,
		"bot:\n  owner_id: \"10001\"\n":                          assistant.AgentModeStandard,
		"bot:\n  agent_enabled: false\n":                         assistant.AgentModeSafe,
		"bot:\n  owner_id: \"10001\"\n  agent_mode: safe\n":      assistant.AgentModeSafe,
		"bot:\n  agent_enabled: true\n  agent_mode: safe\n":      assistant.AgentModeSafe,
		"bot:\n  agent_enabled: false\n  agent_mode: standard\n": assistant.AgentModeStandard,
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadAppConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		bot, _, err := cfg.botSeedConfig(defaultOneBotEndpoint("18080"))
		if err != nil {
			t.Fatal(err)
		}
		if bot.AgentMode != want || !bot.AgentEnabled {
			t.Fatalf("%q → mode=%q enabled=%v, want %q", body, bot.AgentMode, bot.AgentEnabled, want)
		}
	}
	// 写错的模式值启动时就报错，不悄悄换成某一档。
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("bot:\n  agent_mode: Standrd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadAppConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cfg.botSeedConfig(defaultOneBotEndpoint("18080")); err == nil || !strings.Contains(err.Error(), "agent_mode") {
		t.Fatalf("写错的 agent_mode 应当报错：%v", err)
	}
}

func TestSPAHandlerMissingAssetsDoNotReturnHTML(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.NoRoute(spaHandler(http.FS(fstest.MapFS{
		"index.html": {Data: []byte("<html>app</html>")},
	})))
	for _, path := range []string{"/assets/RecordsView-old.js", "/assets/RecordsView-old.css"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html>") {
			t.Fatalf("%s: status=%d body=%q", path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: missing asset must not be cached", path)
		}
	}
}

func TestSPACompression(t *testing.T) {
	body := strings.Repeat("console.log('hello');", 200)
	router := gin.New()
	router.NoRoute(spaHandler(http.FS(fstest.MapFS{"assets/index.js": {Data: []byte(body)}})))
	fetch := func(accept, tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/assets/index.js", nil)
		req.Header.Set("Accept-Encoding", accept)
		req.Header.Set("If-None-Match", tag)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	plain := fetch("br, gzip;q=0.0", "")
	if plain.Body.String() != body || plain.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatal("原文或缓存协商错误")
	}
	zipped := fetch("br, GZip;q=0.8", plain.Header().Get("ETag"))
	if zipped.Code != 200 || zipped.Header().Get("Content-Encoding") != "gzip" || zipped.Body.Len() >= len(body) {
		t.Fatal("未返回压缩版本")
	}
	reader, err := gzip.NewReader(zipped.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != body {
		t.Fatal("解压后内容不匹配", err)
	}
	cached := fetch("gzip", zipped.Header().Get("ETag"))
	if cached.Code != 304 || cached.Body.Len() != 0 || cached.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatal("压缩版本缓存未命中")
	}
}
