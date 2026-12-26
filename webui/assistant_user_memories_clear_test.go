// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func seedMemories(t *testing.T, store interface {
	ApplyMemoryCandidates(context.Context, assistant.MemoryWriteRequest) ([]assistant.StructuredMemoryItem, error)
	UpdateUserMemory(context.Context, assistant.MessageEvent, assistant.UserMemoryUpdate) (assistant.UserMemoryProfile, error)
}, profileID, userID string, count int) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.UpdateUserMemory(ctx, assistant.MessageEvent{
		ProfileID: profileID, Kind: assistant.EventKindGroup, GroupID: "100", UserID: userID,
		SenderName: "Person", MessageID: "m-" + profileID + userID, RawMessage: "hi", Time: time.Now().Unix(),
	}, assistant.UserMemoryUpdate{}); err != nil {
		t.Fatal(err)
	}
	prefix := ""
	if profileID != "" {
		prefix = profileID + ":"
	}
	for index := 0; index < count; index++ {
		if _, err := store.ApplyMemoryCandidates(ctx, assistant.MemoryWriteRequest{
			Session: prefix + "group:100", EventKind: assistant.EventKindGroup, GroupID: "100", SubjectUserID: userID,
			SourceMessageID: "mem-" + profileID + userID + strconv.Itoa(index), SourceEventTime: time.Now(),
			Candidates: []assistant.MemoryCandidate{{
				Key: "fact." + strconv.Itoa(index), Kind: assistant.MemoryKindFact, Topic: "偏好",
				Content: "第 " + strconv.Itoa(index) + " 条", Visibility: assistant.MemoryVisibilityUser,
				Confidence: 0.95, Importance: 0.8,
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func memoryCount(t *testing.T, router http.Handler, profileID, userID string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/users/"+userID+"?profile="+profileID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body.String())
	}
	var detail assistantUserDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	return len(detail.StructuredMemories)
}

func TestClearAssistantUserMemories(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "200", 3)
	seedMemories(t, store, "tg", "200", 2)

	if got := memoryCount(t, router, "qq", "200"); got != 3 {
		t.Fatalf("清空前 = %d", got)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/assistant/users/200/memories?profile=qq", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		OK      bool  `json:"ok"`
		Cleared int64 `json:"cleared"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.Cleared != 3 {
		t.Fatalf("result = %#v", result)
	}
	if got := memoryCount(t, router, "qq", "200"); got != 0 {
		t.Fatalf("清空后还剩 %d 条", got)
	}
	// 同号账号在别的机器人名下的记忆不受影响。
	if got := memoryCount(t, router, "tg", "200"); got != 2 {
		t.Fatalf("清到了别的机器人：tg 剩 %d 条", got)
	}
}

func TestClearSingleAssistantUserMemory(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "200", 3)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/users/200?profile=qq", nil))
	var detail assistantUserDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	target := detail.StructuredMemories[0].ID

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/assistant/users/200/memories/"+target+"?profile=qq", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete one: %d %s", rec.Code, rec.Body.String())
	}
	if got := memoryCount(t, router, "qq", "200"); got != 2 {
		t.Fatalf("删一条之后剩 %d 条", got)
	}
}

// 清空不可逆，作用域留空在底层是「只匹配没有命名空间的旧记录」，不能靠猜。
func TestClearAssistantUserMemoriesRequiresProfileScope(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "200", 2)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/assistant/users/200/memories", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing scope should be rejected: %d %s", rec.Code, rec.Body.String())
	}
	if got := memoryCount(t, router, "qq", "200"); got != 2 {
		t.Fatalf("被误清了：剩 %d 条", got)
	}
}

// 删掉人员记录时，他身上的长期记忆也要一起收掉——否则控制台上人没了，机器人
// 却还记得他说过什么。
func TestDeletingUserAlsoClearsStructuredMemories(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "200", 3)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assistant/users/200?profile=qq", nil))
	var detail assistantUserDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"profile": detail.Profile})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodDelete, "/api/assistant/users/200?profile=qq", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, request)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete user: %d %s", rec.Code, rec.Body.String())
	}

	items, err := store.ListStructuredMemoriesBySubject(context.Background(), "qq", "200", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("人删了，长期记忆还剩 %d 条", len(items))
	}
}

func TestSaveAssistantUserMemory(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "201", 0)
	seedMemories(t, store, "tg", "201", 0)
	seedMemories(t, store, "qq", "202", 0)
	ctx := context.Background()
	const path = "/api/assistant/users/201/memories"
	send := func(method, url string, body any, want int) assistant.StructuredMemoryItem {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, url, bytes.NewReader(data)))
		if rec.Code != want {
			t.Fatalf("%s %s = %d %s", method, url, rec.Code, rec.Body.String())
		}
		var response struct {
			Memory assistant.StructuredMemoryItem `json:"memory"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Memory
	}
	body := map[string]any{"topic": "饮食", "content": "喜欢喝茶", "kind": "preference"}
	send("POST", path, body, 400)
	send("POST", path+"?profile=missing", body, 409)
	send("POST", path+"?profile=qq", map[string]string{"kind": "fact", "topic": "无正文"}, 400)
	body["expires_at"] = time.Now().Add(-time.Hour)
	send("POST", path+"?profile=qq", body, 400)
	until := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	body["expires_at"] = until
	first := send("POST", path+"?profile=qq", body, 200)
	if first.ID == "" || first.ScopeKey != "qq:private:201" || !first.ExpiresAt.Equal(until) || first.Version != 1 {
		t.Fatal(first)
	}
	if memoryCount(t, router, "qq", "201") != 1 || memoryCount(t, router, "tg", "201") != 0 {
		t.Fatal("个人记忆归属错误")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", path+"/"+first.ID+"/source?profile=qq", nil))
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(`"origin":"manual"`)) {
		t.Fatal(rec.Body.String())
	}
	body["visibility"] = "user"
	body["content"] = "喜欢绿茶"
	body["expires_at"] = until.Add(-time.Hour)
	send("PUT", path+"/"+first.ID+"?profile=tg", body, 409)
	send("PUT", "/api/assistant/users/202/memories/"+first.ID+"?profile=qq", body, 409)
	next := send("PUT", path+"/"+first.ID+"?profile=qq", body, 200)
	if next.ID == first.ID || next.SupersedesID != first.ID || next.Version != 2 || next.Visibility != "session" || !next.ExpiresAt.Equal(until.Add(-time.Hour)) {
		t.Fatal(next)
	}
	send("PUT", path+"/"+first.ID+"?profile=qq", body, 409)
	query := assistant.StructuredMemoryQuery{SubjectUserID: "201", Session: "qq:private:201", Now: next.ExpiresAt}
	if items, err := store.ListStructuredMemories(ctx, query); err != nil || len(items) != 0 {
		t.Fatalf("到期仍可查 %+v %v", items, err)
	}
	body["expires_at"] = nil
	last := send("PUT", path+"/"+next.ID+"?profile=qq", body, 200)
	if !last.ExpiresAt.IsZero() || memoryCount(t, router, "qq", "201") != 1 {
		t.Fatal(last)
	}
	if items, err := store.ListStructuredMemories(ctx, query); err != nil || len(items) != 1 || items[0].Content != "喜欢绿茶" {
		t.Fatal(items, err)
	}
	query.Session = "qq:group:10"
	if items, err := store.ListStructuredMemories(ctx, query); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	shared := send("POST", path+"?profile=qq", body, 200)
	if items, err := store.ListStructuredMemories(ctx, query); err != nil || len(items) != 1 || items[0].ID != shared.ID {
		t.Fatal(items, err)
	}
}

func TestManagedMemoryScopes(t *testing.T) {
	store, router := newAssistantUsersTestRouter(t)
	seedMemories(t, store, "qq", "11", 0)
	const path = "/api/assistant/memories"
	send := func(method, url, body string, code int) assistant.StructuredMemoryItem {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, url, bytes.NewBufferString(body)))
		if rec.Code != code {
			t.Fatalf("%s %s %d %s", method, url, rec.Code, rec.Body.String())
		}
		var data struct {
			Memory assistant.StructuredMemoryItem `json:"memory"`
			Items  []assistant.MemoryAddress      `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		if method == "GET" && (len(data.Items) != 1 || data.Items[0].Scope == "") {
			t.Fatal(rec.Body.String())
		}
		return data.Memory
	}
	for _, a := range []assistant.MemoryAddress{{Scope: "global"}, {Scope: "persona", Target: "builtin:default"}, {Scope: "group", Target: "23"}, {Scope: "user", Target: "11"}, {Scope: "session", Target: "private:11"}} {
		raw, _ := json.Marshal(map[string]string{"scope": a.Scope, "target": a.Target, "topic": "茶会", "kind": "fact", "content": "周六"})
		first := send("POST", path+"?profile=qq", string(raw), 200)
		if assistant.MemoryAddressOf(first) != a {
			t.Fatal(first)
		}
		send("GET", path+"?profile=qq&scope="+a.Scope, "", 200)
		send("DELETE", path+"/"+first.ID+"?profile=tg", "", 409)
		second := send("PUT", path+"/"+first.ID+"?profile=qq", `{"scope":"global","topic":"茶会","kind":"fact","content":"周日"}`, 200)
		if second.ScopeKey != first.ScopeKey || second.Version != 2 {
			t.Fatal(second)
		}
		send("PUT", path+"/"+first.ID+"?profile=qq", string(raw), 409)
		send("DELETE", path+"/"+second.ID+"?profile=qq", "", 200)
	}
}
