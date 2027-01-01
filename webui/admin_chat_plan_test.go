// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"net/http/httptest"
	"testing"
)

func TestPlanRequiresSameOriginLoopback(t *testing.T) {
	r := httptest.NewRequest("POST", "http://localhost:8080/api/assistant/admin-chat", nil)
	r.Header.Set("Origin", "http://localhost:8080")
	if localPlanRequest(r) {
		t.Fatal("remote peer")
	}
	r.RemoteAddr = "127.0.0.1:9999"
	if !localPlanRequest(r) {
		t.Fatal("local request")
	}
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	if localPlanRequest(r) {
		t.Fatal("proxy")
	}
	r.Header.Del("X-Forwarded-For")
	r.Header.Set("Origin", "https://example.org")
	if localPlanRequest(r) {
		t.Fatal("cross-origin")
	}
}

func TestPlanNeverFallsThroughToDefaultProvider(t *testing.T) {
	router, _, _, token := newAdminChatTest(t, nil)
	id := adminChatSessionID(t, router, token)
	const path = "/api/assistant/admin-chat"
	if got := adminChatRequest(router, "POST", path+"/chatgpt/login", "", "").Code; got != 401 {
		t.Fatalf("anonymous login: %d", got)
	}
	if got := adminChatRequest(router, "POST", path+"/chatgpt/login", token, "").Code; got != 403 {
		t.Fatalf("remote login: %d", got)
	}
	body := `{"session_id":"` + id + `","message":"hello","provider_id":"@chatgpt-plan","model":"example"}`
	if got := adminChatRequest(router, "POST", path, token, body).Code; got != 403 {
		t.Fatalf("remote inference: %d", got)
	}
}
