// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"
)

func newAssistantUsersTestRouter(t *testing.T) (*storage.SQLiteStore, http.Handler) {
	t.Helper()
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runtime := assistant.NewRuntime(assistant.DefaultBotConfig(), fakeChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, nil)
	handler := NewBotHandlerWithFactory(context.Background(), runtime, func(assistant.BotConfig) assistant.Channel {
		return fakeChannel{}
	})
	handler.SetSQLiteStore(store)
	return store, botTestRouter(handler)
}

func TestAssistantUsersListAndDetail(t *testing.T) {
	ctx := context.Background()
	store, router := newAssistantUsersTestRouter(t)

	events := []assistant.MessageEvent{
		{Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10001", SenderName: "小明", MessageID: "m1", RawMessage: "我最喜欢打羽毛球了", Time: 1_700_000_000},
		{Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10002", SenderName: "阿花", MessageID: "m2", RawMessage: "下周要去上海出差", Time: 1_700_000_100},
	}
	for _, event := range events {
		if _, err := store.UpdateUserMemory(ctx, event, assistant.UserMemoryUpdate{}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.UpdateUserMemory(ctx, events[1], assistant.UserMemoryUpdate{
		Administrative: true,
		PortraitTraits: []assistant.UserPortraitTrait{{Field: assistant.PortraitFieldOccupation, Value: "工程师", Source: assistant.PortraitSourceStated}},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/assistant/users", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp assistantUsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 2 || len(listResp.Users) != 2 {
		t.Fatalf("total=%d users=%d, want 2/2", listResp.Total, len(listResp.Users))
	}
	// 最近更新的在最前，且列表不携带记忆正文，只带条数。
	if listResp.Users[0].UserID != "10002" {
		t.Fatalf("first user=%s, want 10002", listResp.Users[0].UserID)
	}
	if listResp.Users[0].Memories != nil {
		t.Fatalf("list should omit memory bodies, got %#v", listResp.Users[0].Memories)
	}
	if listResp.Users[0].PortraitCount != 1 || listResp.Users[0].Portrait != nil {
		t.Fatalf("list should only include portrait count, got %#v", listResp.Users[0])
	}
	if listResp.Users[0].MemoryCount != 1 {
		t.Fatalf("memory_count=%d, want 1", listResp.Users[0].MemoryCount)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/assistant/users?q=小明", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 1 || len(listResp.Users) != 1 || listResp.Users[0].UserID != "10001" {
		t.Fatalf("filtered result=%#v, want only 10001", listResp.Users)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/assistant/users/10002", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail assistantUserDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Profile.UserID != "10002" || detail.Profile.DisplayName != "阿花" {
		t.Fatalf("profile=%#v", detail.Profile)
	}
	if len(detail.Profile.Portrait) != 1 || detail.Profile.Portrait[0].Value != "工程师" {
		t.Fatalf("portrait=%#v", detail.Profile.Portrait)
	}
	if len(detail.Profile.Memories) != 1 || detail.Profile.Memories[0].Text != "下周要去上海出差" {
		t.Fatalf("memories=%#v", detail.Profile.Memories)
	}
}

// 人员页的「长期记忆」要显示门控器写出来的结构化记忆，而不是原始发言缓冲。两者
// 条数分别记账：memory_count 是缓冲，structured_memory_count 才是长期记忆。
func TestAssistantUsersCarryStructuredMemories(t *testing.T) {
	ctx := context.Background()
	store, router := newAssistantUsersTestRouter(t)

	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10001", SenderName: "小明",
		MessageID: "m1", RawMessage: "我最喜欢打羽毛球了", Time: 1_700_000_000,
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyMemoryCandidates(ctx, assistant.MemoryWriteRequest{
		SubjectUserID:   "10001",
		SubjectName:     "小明",
		Session:         "group:20001",
		EventKind:       assistant.EventKindGroup,
		GroupID:         "20001",
		SourceMessageID: "m1",
		SourceEventTime: time.Unix(1_700_000_000, 0),
		Candidates: []assistant.MemoryCandidate{{
			Key: "preference.sport", Kind: assistant.MemoryKindPreference, Topic: "运动偏好",
			Content: "小明喜欢打羽毛球", SourceType: assistant.MemorySourceExplicit,
			Confidence: 0.95, Importance: 0.7, Visibility: assistant.MemoryVisibilityUser,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/assistant/users", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp assistantUsersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Users) != 1 {
		t.Fatalf("users=%#v", listResp.Users)
	}
	if listResp.Users[0].StructuredMemoryCount != 1 || listResp.Users[0].MemoryCount != 1 {
		t.Fatalf("counts structured=%d raw=%d", listResp.Users[0].StructuredMemoryCount, listResp.Users[0].MemoryCount)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/assistant/users/10001", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail assistantUserDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.StructuredMemories) != 1 || detail.StructuredMemories[0].Content != "小明喜欢打羽毛球" {
		t.Fatalf("structured memories=%#v", detail.StructuredMemories)
	}
	if detail.StructuredMemories[0].Topic != "运动偏好" {
		t.Fatalf("topic=%q", detail.StructuredMemories[0].Topic)
	}
	// 原始发言缓冲还在，只是改口叫「最近发言」，留给排查。
	if len(detail.Profile.Memories) != 1 || detail.Profile.Memories[0].Text != "我最喜欢打羽毛球了" {
		t.Fatalf("recent messages=%#v", detail.Profile.Memories)
	}
}

// 一条结构化记忆都没有的人照常返回，长期记忆是空列表而不是 null。
func TestAssistantUserWithoutStructuredMemoriesReturnsEmptyList(t *testing.T) {
	ctx := context.Background()
	store, router := newAssistantUsersTestRouter(t)
	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10001", SenderName: "小明",
		MessageID: "m1", RawMessage: "在的", Time: 1_700_000_000,
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/assistant/users/10001", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"structured_memories":[]`) {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestAssistantUsersNotFoundAndNoStore(t *testing.T) {
	_, router := newAssistantUsersTestRouter(t)
	req := httptest.NewRequest(http.MethodGet, "/api/assistant/users/99999", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", rec.Code)
	}

	runtime := assistant.NewRuntime(assistant.DefaultBotConfig(), fakeChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, nil)
	handler := NewBotHandlerWithFactory(context.Background(), runtime, func(assistant.BotConfig) assistant.Channel {
		return fakeChannel{}
	})
	bare := botTestRouter(handler)
	req = httptest.NewRequest(http.MethodGet, "/api/assistant/users", nil)
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503 when sqlite is missing", rec.Code)
	}
}

func TestAssistantUserNamesResolvesFromLocalProfiles(t *testing.T) {
	ctx := context.Background()
	store, router := newAssistantUsersTestRouter(t)

	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10001", SenderName: "小明", MessageID: "m1", RawMessage: "在的", Time: 1_700_000_000,
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}
	// 没有 SenderName 的人，画像里的 DisplayName 会退化成用户 ID 本身。
	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10002", MessageID: "m2", RawMessage: "嗯", Time: 1_700_000_100,
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}
	// QQ 官方机器人只给 openid，主人账号填的就是它，也要能回显昵称。
	const openID = "0123456789ABCDEF0123456789ABCDEF"
	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20002", UserID: openID, SenderName: "小红", MessageID: "m3", RawMessage: "早", Time: 1_700_000_200,
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}

	// abc 不是数字直接被丢掉，10002 只有退化名字，10009 从没出现过：三个都不该有昵称。
	req := httptest.NewRequest(http.MethodGet, "/api/assistant/user-names?ids=10001,10002,10009,abc,10001,"+openID, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp assistantUserNamesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Names["10001"] != "小明" {
		t.Fatalf("names[10001]=%q, want 小明", resp.Names["10001"])
	}
	if resp.Names[openID] != "小红" {
		t.Fatalf("names[%s]=%q, want 小红", openID, resp.Names[openID])
	}
	if len(resp.Names) != 2 {
		t.Fatalf("names=%v, want only 10001 and the openid", resp.Names)
	}
}

func TestParseUserNameLookupIDsDedupesAndCaps(t *testing.T) {
	ids := parseUserNameLookupIDs(" 10001, 10001 ,10002,\n10003\t,abc,, 10004 ,0123456789ABCDEF0123456789ABCDEF,0123456789ABCDEF0123456789ABCDEG")
	want := []string{"10001", "10002", "10003", "10004", "0123456789ABCDEF0123456789ABCDEF"}
	if len(ids) != len(want) {
		t.Fatalf("ids=%v, want %v", ids, want)
	}
	for index, id := range want {
		if ids[index] != id {
			t.Fatalf("ids=%v, want %v", ids, want)
		}
	}

	raw := make([]string, 0, userNameLookupLimit*2)
	for index := 0; index < userNameLookupLimit*2; index++ {
		raw = append(raw, strconv.Itoa(20000+index))
	}
	if got := parseUserNameLookupIDs(strings.Join(raw, ",")); len(got) != userNameLookupLimit {
		t.Fatalf("len=%d, want %d", len(got), userNameLookupLimit)
	}
}

// 混着多个平台时，属于某一台机器人的接口不带 profile 直接 400：猜平台会把
// Telegram ID 当 QQ 号，拿回默认头像或陌生人的昵称，看着像对的，漏传就藏住了。
func TestProfileScopedEndpointsRejectMissingProfileInMixedDeployment(t *testing.T) {
	store, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	onebot := assistant.DefaultBotConfig()
	onebot.ID, onebot.Platform = "ob", assistant.PlatformOneBotV11
	telegram := assistant.DefaultBotConfig()
	telegram.ID, telegram.Platform = "tg", assistant.PlatformTelegram

	paths := []string{
		"/api/assistant/groups/-10012345/wordcloud?range=7d",
		"/api/assistant/user-names?ids=12345",
	}
	serve := func(profiles ...assistant.BotConfig) http.Handler {
		runtime := assistant.NewRuntime(assistant.DefaultBotConfig(), fakeChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, nil)
		handler := NewBotHandlerWithFactory(context.Background(), runtime, func(assistant.BotConfig) assistant.Channel { return fakeChannel{} })
		handler.profiles = NewMemoryBotProfileStoreFromSet(assistant.ProfileSet{Profiles: profiles})
		handler.SetSQLiteStore(store)
		return botTestRouter(handler)
	}
	mixed, single := serve(onebot, telegram), serve(onebot)
	for _, path := range paths {
		rec := httptest.NewRecorder()
		mixed.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mixed deployment without profile %s: status=%d, want 400", path, rec.Code)
		}
		rec = httptest.NewRecorder()
		mixed.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"&profile=tg", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("mixed deployment with profile %s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		single.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("single-platform deployment without profile %s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}
