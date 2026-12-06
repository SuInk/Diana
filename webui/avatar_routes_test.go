// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"
	"github.com/gin-gonic/gin"
)

// 用 Telegram 配置档建路由：头像必须由通道取回字节，不能让测试真去连腾讯的 CDN。
func newAvatarEndpointRouter(runtime BotRuntime) (*gin.Engine, *BotHandler) {
	gin.SetMode(gin.TestMode)
	telegram := assistant.DefaultBotConfig()
	telegram.ID = "tg"
	telegram.Platform = "telegram"
	handler := &BotHandler{runtime: runtime, profiles: NewMemoryBotProfileStore(telegram)}
	router := gin.New()
	handler.registerAvatarRoutes(router)
	return router, handler
}

// 地址带着当前内容的哈希时按 immutable 发：这条地址永远对应这张图，浏览器不用
// 再问。换了头像列表会给出新地址——Discord、GitHub 都是这个路数。
func TestAvatarEndpointServesImmutableWhenHashMatches(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	runtime := &avatarStubRuntime{avatar: assistant.GroupAvatar{Data: png, ContentType: "image/png"}, found: true}
	router, handler := newAvatarEndpointRouter(runtime)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/avatars/group/-1001?bot_profile_id=tg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	// 地址没带哈希：短缓存 + ETag，浏览器下次靠 ETag 拿 304。
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "must-revalidate") {
		t.Fatalf("没带哈希的地址应当要求重新校验：%q", got)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("没有 ETag，浏览器只能整张重下")
	}
	sha := strings.Trim(etag, `"`)

	// 列表接下来会带上哈希，这时才允许长缓存。
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/avatars/group/-1001?bot_profile_id=tg&v="+sha, nil))
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Fatalf("带哈希的地址没有按 immutable 发：%q", got)
	}

	// 浏览器带着 ETag 回来：回 304，不传图。
	request := httptest.NewRequest(http.MethodGet, "/api/assistant/avatars/group/-1001?bot_profile_id=tg", nil)
	request.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, request)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("没有走 304：status=%d body=%d", rec.Code, rec.Body.Len())
	}

	// 取过一次之后，列表拼地址就能带上哈希了。
	if got := handler.consoleAvatarURL(avatarKindGroup, "tg", "-1001"); !strings.Contains(got, "v="+sha) {
		t.Fatalf("列表地址没带上哈希：%q", got)
	}
}

// 没有头像、已退群、平台不支持，对前端都是一回事：404，显示占位图。
func TestAvatarEndpointRejectsUnknownKindAndMissingAvatar(t *testing.T) {
	router, _ := newAvatarEndpointRouter(&avatarStubRuntime{found: false})
	for _, path := range []string{
		"/api/assistant/avatars/group/-1001",
		"/api/assistant/avatars/banner/-1001",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d", path, rec.Code)
		}
	}
}

type memberAvatarStubRuntime struct {
	BotRuntime
	avatar     assistant.GroupAvatar
	found      bool
	gotProfile string
	gotUser    string
}

func (r *memberAvatarStubRuntime) Status() assistant.RuntimeStatus { return assistant.RuntimeStatus{} }

func (r *memberAvatarStubRuntime) CallOneBotAPI(context.Context, string, map[string]any) (map[string]any, error) {
	return map[string]any{"data": []any{}}, nil
}

func (r *memberAvatarStubRuntime) MemberAvatarForProfile(_ context.Context, profileID, userID string) (assistant.GroupAvatar, bool) {
	r.gotProfile = profileID
	r.gotUser = userID
	return r.avatar, r.found
}

func TestAvatarEndpointServesTelegramMemberAvatar(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	runtime := &memberAvatarStubRuntime{avatar: assistant.GroupAvatar{Data: png, ContentType: "image/png"}, found: true}
	router, _ := newAvatarEndpointRouter(runtime)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/avatars/member/12345?bot_profile_id=tg", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != len(png) {
		t.Fatalf("status=%d body=%d", rec.Code, rec.Body.Len())
	}
	if runtime.gotProfile != "tg" || runtime.gotUser != "12345" {
		t.Fatalf("profile=%q user=%q", runtime.gotProfile, runtime.gotUser)
	}
	if strings.Contains(rec.Body.String(), "bot-token") {
		t.Fatal("response leaked Telegram credentials")
	}
}

type profileAvatarStatusRuntime struct {
	BotRuntime
	status assistant.RuntimeStatus
}

func (r *profileAvatarStatusRuntime) Status() assistant.RuntimeStatus { return r.status }

func TestConfigPayloadGetsLocalTelegramAvatarURL(t *testing.T) {
	runtime := &profileAvatarStatusRuntime{status: assistant.RuntimeStatus{Channels: []assistant.ChannelStatus{{ProfileID: "tg", Platform: assistant.PlatformTelegram, SelfID: "12345"}}}}
	handler := &BotHandler{runtime: runtime}
	payload := assistant.ConfigPayload{
		ID:       "tg",
		Platform: assistant.PlatformTelegram,
		Profiles: []assistant.ConfigPayload{
			{ID: "qq", Platform: assistant.PlatformOneBotV11, BotAccount: "10001"},
			{ID: "custom", Platform: assistant.PlatformTelegram, BotAccount: "22222", AvatarURL: "/custom-avatar.png"},
			{ID: "tg", Platform: assistant.PlatformTelegram},
		},
	}
	got := handler.withConsoleProfileAvatars(payload)
	if got.AvatarURL != "/api/assistant/avatars/member/12345?bot_profile_id=tg" {
		t.Fatalf("focused avatar URL = %q", got.AvatarURL)
	}
	if got.Profiles[0].AvatarURL != "/api/assistant/avatars/member/10001?bot_profile_id=qq" {
		t.Fatalf("OneBot avatar URL = %q", got.Profiles[0].AvatarURL)
	}
	if got.Profiles[1].AvatarURL != "/custom-avatar.png" {
		t.Fatalf("configured avatar URL was replaced: %q", got.Profiles[1].AvatarURL)
	}
	if got.Profiles[2].AvatarURL != "/api/assistant/avatars/member/12345?bot_profile_id=tg" {
		t.Fatalf("Telegram avatar URL = %q", got.Profiles[2].AvatarURL)
	}
	for _, avatarURL := range []string{got.AvatarURL, got.Profiles[0].AvatarURL, got.Profiles[1].AvatarURL, got.Profiles[2].AvatarURL} {
		if strings.Contains(avatarURL, "api.telegram.org") || strings.Contains(avatarURL, "bot-token") {
			t.Fatalf("avatar URL leaked upstream credentials: %q", avatarURL)
		}
	}
}

// 旧版前端把推出来的 QQ 头像地址存回了 Telegram 机器人的配置，后台一直显示别人的
// 头像。这类地址要按当前账号重新算。
func TestConfigPayloadReplacesStaleDerivedAvatarURL(t *testing.T) {
	runtime := &profileAvatarStatusRuntime{status: assistant.RuntimeStatus{Channels: []assistant.ChannelStatus{{ProfileID: "tg", Platform: assistant.PlatformTelegram, SelfID: "12345"}}}}
	handler := &BotHandler{runtime: runtime}
	payload := assistant.ConfigPayload{
		ID: "tg",
		Profiles: []assistant.ConfigPayload{
			{ID: "tg", Platform: assistant.PlatformTelegram, BotAccount: "54321", AvatarURL: assistant.OneBotMemberAvatarURL("31295")},
			{ID: "qq", Platform: assistant.PlatformOneBotV11, BotAccount: "10001", AvatarURL: assistant.OneBotMemberAvatarURL("31295")},
			{ID: "old", Platform: assistant.PlatformTelegram, AvatarURL: "/api/assistant/avatars/member/777?bot_profile_id=old"},
		},
	}
	got := handler.withConsoleProfileAvatars(payload)
	if got.Profiles[0].AvatarURL != "/api/assistant/avatars/member/12345?bot_profile_id=tg" {
		t.Fatalf("Telegram avatar URL = %q", got.Profiles[0].AvatarURL)
	}
	if got.Profiles[1].AvatarURL != "/api/assistant/avatars/member/10001?bot_profile_id=qq" {
		t.Fatalf("OneBot avatar URL = %q", got.Profiles[1].AvatarURL)
	}
	if got.Profiles[2].AvatarURL != "" {
		t.Fatalf("avatar without account should fall back to placeholder, got %q", got.Profiles[2].AvatarURL)
	}
}

func TestUpsertProfileConfigDropsDerivedAvatarURL(t *testing.T) {
	set := assistant.ProfileSet{Profiles: []assistant.BotConfig{{ID: "tg", Platform: assistant.PlatformTelegram, AvatarURL: assistant.OneBotMemberAvatarURL("31295")}}}
	next, err := upsertProfileConfig(set, assistant.BotConfig{ID: "tg", AvatarURL: "/api/assistant/avatars/member/12345?bot_profile_id=tg"})
	if err != nil {
		t.Fatal(err)
	}
	if next.Profiles[0].AvatarURL != "" {
		t.Fatalf("derived avatar URL persisted: %q", next.Profiles[0].AvatarURL)
	}
	next, err = upsertProfileConfig(set, assistant.BotConfig{ID: "tg", AvatarURL: "https://example.com/me.png"})
	if err != nil {
		t.Fatal(err)
	}
	if next.Profiles[0].AvatarURL != "https://example.com/me.png" {
		t.Fatalf("custom avatar URL dropped: %q", next.Profiles[0].AvatarURL)
	}
}

// 机器人头像的哈希过了校验期也照发旧的，后台回源校验完再换新地址：过期就退回不带
// 哈希的地址的话，左上角头像每隔几小时就要重新下载一遍。
func TestProfileAvatarURLKeepsStaleHashWhileRefreshing(t *testing.T) {
	first := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1}
	second := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 2}
	runtime := &memberAvatarStubRuntime{avatar: assistant.GroupAvatar{Data: first, ContentType: "image/png"}, found: true}
	router, handler := newAvatarEndpointRouter(runtime)
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	handler.avatarStore().now = func() time.Time { return now }

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/avatars/member/12345?bot_profile_id=tg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	key := avatarCacheKey(avatarKindMember, "tg", "12345")
	if got := handler.consoleProfileAvatarURL("tg", "12345"); !strings.Contains(got, "v="+avatarContentSHA(first)) {
		t.Fatalf("fresh avatar URL = %q", got)
	}

	now = now.Add(avatarRecheckInterval + time.Minute)
	runtime.avatar = assistant.GroupAvatar{Data: second, ContentType: "image/png"}
	if got := handler.consoleProfileAvatarURL("tg", "12345"); !strings.Contains(got, "v="+avatarContentSHA(first)) {
		t.Fatalf("stale avatar URL should keep the old hash, got %q", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if sha, stale := handler.avatarStore().knownSHA(key); sha == avatarContentSHA(second) && !stale {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background refresh did not pick up the new avatar")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := handler.consoleProfileAvatarURL("tg", "12345"); !strings.Contains(got, "v="+avatarContentSHA(second)) {
		t.Fatalf("refreshed avatar URL = %q", got)
	}
}

// QQ 官方机器人只有 openid：头像按「这台机器人的 AppID + openid」拼，数字 QQ 号
// 照旧走 OneBot，空 profile 兜底认成官方机器人时也不能把 QQ 号的头像弄丢。
func TestRemoteAvatarURLForQQOfficialMembers(t *testing.T) {
	const openID = "0123456789ABCDEF0123456789ABCDEF"
	official := assistant.DefaultBotConfig()
	official.ID, official.Platform, official.QQAppID = "qq", assistant.PlatformQQOfficial, "10001"
	onebot := assistant.DefaultBotConfig()
	onebot.ID, onebot.Platform = "ob", assistant.PlatformOneBotV11
	handler := &BotHandler{profiles: NewMemoryBotProfileStoreFromSet(assistant.ProfileSet{Profiles: []assistant.BotConfig{official, onebot}})}

	want := "https://q.qlogo.cn/qqapp/10001/" + openID + "/640"
	for _, profileID := range []string{"qq", ""} {
		if got := handler.remoteAvatarURL(avatarKindMember, profileID, openID); got != want {
			t.Fatalf("profile %q: avatar = %q, want %q", profileID, got, want)
		}
	}
	if got := handler.remoteAvatarURL(avatarKindMember, "", "10002"); got != assistant.OneBotMemberAvatarURL("10002") {
		t.Fatalf("QQ number avatar with empty profile = %q", got)
	}
	if got := handler.remoteAvatarURL(avatarKindGroup, "qq", openID); got != "" {
		t.Fatalf("QQ official group avatar has no known address, got %q", got)
	}
}

// 混着 Telegram 机器人时，空 profile 认不出数字 ID 是 QQ 号还是 Telegram 用户 ID，
// 拿去 qlogo 会配上默认企鹅或陌生人的头像，宁可不给地址。
func TestRemoteAvatarURLDoesNotGuessQQWithTelegramBots(t *testing.T) {
	onebot := assistant.DefaultBotConfig()
	onebot.ID, onebot.Platform = "ob", assistant.PlatformOneBotV11
	telegram := assistant.DefaultBotConfig()
	telegram.ID, telegram.Platform = "tg", assistant.PlatformTelegram
	handler := &BotHandler{profiles: NewMemoryBotProfileStoreFromSet(assistant.ProfileSet{Profiles: []assistant.BotConfig{onebot, telegram}})}

	if got := handler.remoteAvatarURL(avatarKindMember, "", "12345"); got != "" {
		t.Fatalf("empty profile with a Telegram bot should not guess qlogo, got %q", got)
	}
	if got := handler.remoteAvatarURL(avatarKindMember, "tg", "12345"); got != "" {
		t.Fatalf("Telegram member must not use qlogo, got %q", got)
	}
	if got := handler.remoteAvatarURL(avatarKindMember, "ob", "12345"); got != assistant.OneBotMemberAvatarURL("12345") {
		t.Fatalf("OneBot member avatar = %q", got)
	}
}

// 头像缓存只在进程内：重启后的头一次配置响应原本拿不到哈希，地址跟浏览器缓存的
// 那张对不上，每次升级都要重新下载。配置接口先把机器人头像取一遍，地址就带上 v=。
func TestGetConfigWarmsProfileAvatarHash(t *testing.T) {
	body := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 3}
	runtime := &memberAvatarStubRuntime{avatar: assistant.GroupAvatar{Data: body, ContentType: "image/png"}, found: true}
	telegram := assistant.DefaultBotConfig()
	telegram.ID = "tg"
	telegram.Platform = assistant.PlatformTelegram
	telegram.BotAccount = "12345"
	handler := &BotHandler{runtime: runtime, profiles: NewMemoryBotProfileStore(telegram)}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/assistant/config", handler.getConfig)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	want := "v=" + avatarContentSHA(body)
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("配置响应的机器人头像没带哈希 %s：%s", want, rec.Body.String())
	}
}

// 事件页「全部机器人」视图下请求 scope 为空，群头像要按群自己所属的机器人拼，
// 否则代理认不出 Telegram 群，会拿群号去 qlogo。
func TestEventGroupAvatarUsesGroupOwnProfile(t *testing.T) {
	telegram := assistant.DefaultBotConfig()
	telegram.ID, telegram.Platform = "tg", assistant.PlatformTelegram
	handler := &BotHandler{profiles: NewMemoryBotProfileStore(telegram)}

	items := handler.namedEventGroups(context.Background(), "", []storage.InboundEventGroup{{GroupID: "-10012345", BotProfileID: "tg"}})
	if len(items) != 1 || !strings.Contains(items[0].AvatarURL, "bot_profile_id=tg") {
		t.Fatalf("group avatar should carry the group's own profile: %+v", items)
	}
}

// Telegram 离线且持久化里的 bot_account 还残留旧机器人 ID 时，推头像应优先使用
// 当前 Bot Token 对应的机器人 ID，不把旧机器人的头像再翻出来。
func TestProfileAvatarPrefersTelegramTokenBotIDOverStaleBotAccount(t *testing.T) {
	telegram := assistant.DefaultBotConfig()
	telegram.ID = "tg"
	telegram.Platform = assistant.PlatformTelegram
	telegram.BotAccount = "1002009004"
	telegram.TelegramBotToken = "1002009001:AANewToken_456"
	handler := &BotHandler{
		runtime:  &profileAvatarStatusRuntime{status: assistant.RuntimeStatus{Channels: []assistant.ChannelStatus{{ProfileID: "tg", Platform: assistant.PlatformTelegram, Connected: false, SelfID: ""}}}},
		profiles: NewMemoryBotProfileStoreFromSet(assistant.ProfileSet{Profiles: []assistant.BotConfig{telegram}}),
	}
	payload := assistant.PayloadFromProfileSet(handler.profiles.Profiles(), "tg")
	got := handler.withConsoleProfileAvatars(payload)
	want := "/api/assistant/avatars/member/1002009001?bot_profile_id=tg"
	if got.AvatarURL != want || len(got.Profiles) != 1 || got.Profiles[0].AvatarURL != want {
		t.Fatalf("avatar URL = %q (profile=%q), want %q", got.AvatarURL, got.Profiles[0].AvatarURL, want)
	}
}
