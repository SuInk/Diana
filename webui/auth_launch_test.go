// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newLaunchLoginRouter(t *testing.T) (*gin.Engine, *AuthManager, *LaunchLogin) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	manager := NewAuthManager(&memoryAuthStore{})
	if _, err := manager.Bootstrap("", "test-password"); err != nil {
		t.Fatal(err)
	}
	launch := NewLaunchLogin(manager)
	router := gin.New()
	router.Use(manager.Middleware())
	launch.Register(router)
	return router, manager, launch
}

func launchRequest(router http.Handler, token, remote, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, AuthLaunchPath+"?token="+token, nil)
	req.RemoteAddr = remote
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: authCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func launchSessionCookie(rec *httptest.ResponseRecorder) string {
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == authCookieName && cookie.MaxAge > 0 {
			return cookie.Value
		}
	}
	return ""
}

func TestLaunchLoginIssuesSessionOnceFromLoopback(t *testing.T) {
	router, manager, launch := newLaunchLoginRouter(t)
	token, err := launch.Issue()
	if err != nil {
		t.Fatal(err)
	}
	rec := launchRequest(router, token, "127.0.0.1:52000", "")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("launch response = %d %q, want redirect to /", rec.Code, rec.Header().Get("Location"))
	}
	session := launchSessionCookie(rec)
	if session == "" || !manager.Authenticate(session) {
		t.Fatalf("launch link did not log the browser in")
	}

	again := launchRequest(router, token, "127.0.0.1:52000", "")
	if launchSessionCookie(again) != "" {
		t.Fatal("a launch link must only work once")
	}
}

func TestLaunchLoginRejectsRemoteExpiredAndUnknownTokens(t *testing.T) {
	router, _, launch := newLaunchLoginRouter(t)

	remoteToken, _ := launch.Issue()
	if launchSessionCookie(launchRequest(router, remoteToken, "192.0.2.10:52000", "")) != "" {
		t.Fatal("launch link must not log in a request from another machine")
	}
	// 被外部请求试过一次的令牌也作废了，本机再用也不行。
	if launchSessionCookie(launchRequest(router, remoteToken, "127.0.0.1:52000", "")) != "" {
		t.Fatal("a launch link tried from another machine must not work afterwards")
	}

	now := time.Now()
	launch.now = func() time.Time { return now }
	expiredToken, _ := launch.Issue()
	launch.now = func() time.Time { return now.Add(authLaunchTTL + time.Second) }
	if launchSessionCookie(launchRequest(router, expiredToken, "127.0.0.1:52000", "")) != "" {
		t.Fatal("expired launch link must not log in")
	}

	if launchSessionCookie(launchRequest(router, "not-a-token", "[::1]:52000", "")) != "" {
		t.Fatal("unknown launch token must not log in")
	}
}

func TestLaunchLoginKeepsExistingSession(t *testing.T) {
	router, manager, launch := newLaunchLoginRouter(t)
	existing, err := manager.IssueSession()
	if err != nil {
		t.Fatal(err)
	}
	before := len(manager.Sessions(existing))
	token, _ := launch.Issue()
	rec := launchRequest(router, token, "[::1]:52000", existing)
	if rec.Code != http.StatusFound || launchSessionCookie(rec) != "" {
		t.Fatalf("already logged-in browser got a new session (code %d)", rec.Code)
	}
	if after := len(manager.Sessions(existing)); after != before {
		t.Fatalf("sessions = %d, want %d", after, before)
	}
}

func TestLaunchLoginCapsPendingTokens(t *testing.T) {
	_, _, launch := newLaunchLoginRouter(t)
	for range authLaunchMaxPending * 3 {
		if _, err := launch.Issue(); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(launch.pending); got > authLaunchMaxPending {
		t.Fatalf("pending launch tokens = %d, want at most %d", got, authLaunchMaxPending)
	}
}
