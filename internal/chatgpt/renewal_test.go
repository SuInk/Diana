// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func newRenewalSession(t *testing.T, transport roundTrip) *Session {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "session"))
	s.http.Transport = transport
	p := profile{
		Host: "host", Client: "issued", Owner: "owner", Subject: "subject", BotBinding: "bot",
		Tokens:  credentials{Access: "first", Refresh: "old", Scope: "resource.invoke chatgpt.tokens.use.direct"},
		Expires: time.Now().Add(time.Hour), // Local expiry alone would not trigger a refresh.
	}
	if err := s.save(p); err != nil {
		t.Fatal(err)
	}
	return s
}

func renewalRequest() llm.GenerateRequest {
	return llm.GenerateRequest{
		PromptCacheKey: "group-a",
		Messages:       []llm.Message{{Role: llm.RoleUser, Content: "hello"}},
		Tools:          []llm.ToolDefinition{{Name: "note", Description: "take notes", Freeform: &llm.FreeformTool{Field: "text"}}},
	}
}

func TestPlanEarlyUnauthorized(t *testing.T) {
	anyFailure := errors.New("any failure")
	const asJSON = "application/json; charset=utf-8"
	const expired = `{"error":{"code":"token_expired","message":"expired","type":"invalid_request_error","param":null}}`
	const complete = `event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"ok"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","model":"example","output":[],"usage":{"input_tokens":12,"output_tokens":1,"total_tokens":13}}}

`
	for _, tc := range []struct {
		name, kind, body       string
		status                 int
		wantRefresh, wantCalls int
		wantErr                error
	}{
		{"expired", asJSON, expired, 401, 1, 2, nil},
		{"still unauthorized", asJSON, expired, 401, 1, 2, anyFailure},
		{"refresh denied", asJSON, expired, 401, 1, 1, errLogin},
		{"unknown", asJSON, `{"error":{"code":"unknown","message":"token_expired"}}`, 401, 0, 1, anyFailure},
		{"revoked", asJSON, `{"error":{"code":"token_revoked"}}`, 401, 0, 1, errLogin},
		{"invalid user", asJSON, `{"error":{"code":"subscription_sharing_invalid_user"}}`, 401, 0, 1, anyFailure},
		{"usage", asJSON, `{"error":{"code":"token_expired"},"usage":{"input_tokens":10}}`, 401, 0, 1, anyFailure},
		{"zero usage", asJSON, `{"usage":{"total_tokens":0},"error":{"code":"token_expired"}}`, 401, 0, 1, anyFailure},
		{"response", asJSON, `{"error":{"code":"token_expired"},"response":{"id":"resp_example"}}`, 401, 0, 1, anyFailure},
		{"wrapped usage", asJSON, `{"error":{"code":"token_expired","message":{"usage":{"input_tokens":10}}}}`, 401, 0, 1, anyFailure},
		{"nested usage", asJSON, `{"error":{"code":"token_expired","usage":{"input_tokens":10}}}`, 401, 0, 1, anyFailure},
		{"partial output", asJSON, `{"error":{"code":"token_expired","output":"partial"}}`, 401, 0, 1, anyFailure},
		{"duplicate code", asJSON, `{"error":{"code":"token_revoked","code":"token_expired"}}`, 401, 0, 1, anyFailure},
		{"trailing data", asJSON, expired + `{"usage":{"output_tokens":1}}`, 401, 0, 1, anyFailure},
		{"oversized", asJSON, expired + strings.Repeat(" ", 64<<10), 401, 0, 1, anyFailure},
		{"custom tool fallback", asJSON, `{"error":{"code":"token_expired","message":"Unsupported custom tool"},"usage":{"input_tokens":10}}`, 401, 0, 1, anyFailure},
		{"wrong content type", "text/plain", expired, 401, 0, 1, anyFailure},
		{"malformed", asJSON, `{"error":{"code":"token_expired"}`, 401, 0, 1, anyFailure},
		{"scope", asJSON, expired, 403, 0, 1, errScope},
		{"limit", asJSON, expired, 429, 0, 1, errLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, refreshes int
			var sessionID string
			var firstBody map[string]any
			s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == tokenURL {
					refreshes++
					if r.Method != http.MethodPost || r.FormValue("grant_type") != "refresh_token" ||
						r.FormValue("refresh_token") != "old" || r.FormValue("client_id") != "issued" || r.FormValue("resource") != resource {
						t.Error("unexpected refresh grant")
					}
					if tc.wantRefresh == 1 && tc.wantCalls == 1 {
						return reply(400, "application/json", `{"error":"invalid_grant"}`)
					}
					return reply(200, "application/json", `{"access_token":"next","refresh_token":"new","expires_in":3600}`)
				}
				calls++
				var body map[string]any
				if r.Method != http.MethodPost || r.URL.String() != resource+"/responses" || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("invalid inference request")
					return reply(400, asJSON, "{}")
				}
				if calls == 1 {
					sessionID, firstBody = r.Header.Get("session-id"), body
					if r.Header.Get("Authorization") != "Bearer first" || sessionID == "" || body["prompt_cache_key"] != "group-a" {
						t.Error("unexpected initial authorization or affinity")
					}
					return reply(tc.status, tc.kind, tc.body)
				}
				if calls > 2 || refreshes != 1 || r.Header.Get("Authorization") != "Bearer next" ||
					r.Header.Get("session-id") != sessionID || !reflect.DeepEqual(body, firstBody) {
					t.Error("retry must only rotate the token, preserving the session, cache key and request body")
				}
				if tc.wantErr != nil && calls == 2 {
					return reply(401, "application/json", expired)
				}
				return reply(200, "text/event-stream", complete)
			})
			client, err := s.BotClient("bot", "example")
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.Generate(t.Context(), renewalRequest())
			if calls != tc.wantCalls || refreshes != tc.wantRefresh {
				t.Fatalf("error=%v inference requests=%d refreshes=%d", err, calls, refreshes)
			}
			if tc.wantErr == anyFailure {
				if err == nil {
					t.Fatal("expected request to fail")
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error=%v want=%v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if result == nil || result.Text != "ok" || result.Usage.TotalTokens != 13 {
					t.Fatal("missing successful response or usage after retry")
				}
				saved, err := s.read()
				if err != nil || saved.Tokens.Access != "next" || saved.Tokens.Refresh != "new" {
					t.Fatal("rotated credentials not persisted")
				}
			}
		})
	}
}

func TestPlanCatalogEarlyUnauthorized(t *testing.T) {
	const expired = `{"error":{"code":"access_token_expired"}}`
	for _, tc := range []struct {
		name, body string
		wantCalls  int
		success    bool
	}{
		{"expired", expired, 2, true},
		{"still unauthorized", expired, 2, false},
		{"revoked", `{"error":{"code":"token_revoked"}}`, 1, false},
		{"missing code", `{"detail":"expired"}`, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, refreshes int
			s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == tokenURL {
					refreshes++
					return reply(200, "application/json", `{"access_token":"next","expires_in":3600}`)
				}
				calls++
				if r.Method != http.MethodGet || r.URL.String() != resource+"/models" {
					t.Error("unexpected catalog request")
				}
				if calls == 1 {
					return reply(401, "application/json", tc.body)
				}
				if r.Header.Get("Authorization") != "Bearer next" {
					t.Error("stale catalog token")
				}
				if !tc.success && calls == 2 {
					return reply(401, "application/json", expired)
				}
				return reply(200, "application/json", `{"models":[{"slug":"example","visibility":"list"}]}`)
			})
			st, err := s.Status(t.Context(), "owner", true)
			if err != nil || (st.Error == "") != tc.success || (len(st.Models) == 1) != tc.success || calls != tc.wantCalls || refreshes != tc.wantCalls-1 {
				t.Fatalf("error=%v status=%s models=%d calls=%d refreshes=%d", err, st.Error, len(st.Models), calls, refreshes)
			}
			if tc.name == "revoked" && (st.Connected || st.BotEnabled || st.Error != errLogin.Error()) {
				t.Fatal("revoked grant remained active")
			}
		})
	}
}

func TestPlanInvalidUserKeepsOnlyDiagnosticID(t *testing.T) {
	for _, id := range []string{"req_example", "private value"} {
		calls := 0
		s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
			calls++
			resp, err := reply(401, "application/json", `{"error":{"code":"subscription_sharing_invalid_user","message":"private message"}}`)
			resp.Header.Set("X-Request-Id", id)
			return resp, err
		})
		st, err := s.Status(t.Context(), "owner", true)
		if err != nil || calls != 1 || !st.Connected || !st.BotEnabled ||
			!strings.Contains(st.Error, "subscription_sharing_invalid_user") || strings.Contains(st.Error, "private") ||
			strings.Contains(st.Error, "req_example") != (id == "req_example") {
			t.Fatal("unexpected subscriber identity diagnostic or changed grant")
		}
	}
}

func TestPlanStreamErrorNeverReplays(t *testing.T) {
	const partial = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"
	const expired = "event: error\ndata: " + `{"type":"error","error":{"code":"token_expired","message":"private upstream message"}}` + "\n\n"
	const limit = "event: error\ndata: " + `{"type":"error","error":{"code":"subscription_sharing_usage_limit_exceeded","message":"private upstream message"}}` + "\n\n"
	for _, tc := range []struct {
		name, stream string
		limit        bool
	}{
		{"expired before text", expired, false},
		{"expired after text", partial + expired, false},
		{"interrupted", partial, false},
		{"subscription limit", partial + limit, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != resource+"/responses" {
					t.Error("unexpected refresh")
				}
				return reply(200, "text/event-stream", tc.stream)
			})
			client, err := s.BotClient("bot", "example")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Generate(t.Context(), renewalRequest())
			if err == nil || calls != 1 || strings.Contains(err.Error(), "private upstream message") || errors.Is(err, errLimit) != tc.limit {
				t.Fatalf("expected one sanitized failure, calls=%d error=%v", calls, err)
			}
		})
	}
}

func TestPlanConcurrentExpiryRotatesOnce(t *testing.T) {
	var rejected, refreshed, replayed atomic.Int32
	bothSent := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == tokenURL {
			refreshed.Add(1)
			return reply(200, "application/json", `{"access_token":"next","refresh_token":"rotated","expires_in":3600}`)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer first":
			if rejected.Add(1) == 2 {
				close(bothSent)
			}
			select {
			case <-bothSent:
				return reply(401, "application/json", `{"error":{"code":"access_token_expired"}}`)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "Bearer next":
			replayed.Add(1)
			return reply(200, "text/event-stream", "event: response.completed\ndata: "+`{"type":"response.completed","response":{"status":"completed","model":"example","output":[]}}`+"\n\n")
		default:
			return nil, errors.New("unexpected credential")
		}
	})
	client, err := s.BotClient("bot", "example")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := client.Generate(ctx, renewalRequest())
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if rejected.Load() != 2 || refreshed.Load() != 1 || replayed.Load() != 2 {
		t.Fatalf("rejected=%d refreshed=%d replayed=%d", rejected.Load(), refreshed.Load(), replayed.Load())
	}
}

func TestPlanLateRejection(t *testing.T) {
	for _, event := range []string{"cancel", "disable bot", "new login", "different account", "late revocation"} {
		t.Run(event, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var s *Session
			calls := 0
			s = newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 || r.URL.String() != resource+"/responses" {
					return nil, errors.New("unexpected request")
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				p, err := s.read()
				if err != nil {
					return nil, err
				}
				code := "token_expired"
				switch event {
				case "cancel":
					cancel()
				case "disable bot":
					p.BotBinding = ""
				case "new login":
					s.generation++
				case "different account":
					p.Subject = "other"
				case "late revocation":
					p.Tokens.Access = "replacement"
					code = "token_revoked"
				}
				if err := s.save(p); err != nil {
					return nil, err
				}
				return reply(401, "application/json", `{"error":{"code":"`+code+`"}}`)
			})
			client, err := s.BotClient("bot", "example")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Generate(ctx, renewalRequest()); err == nil || calls != 1 {
				t.Fatalf("late rejection caused another request: calls=%d err=%v", calls, err)
			}
			if p, err := s.read(); err != nil || event == "late revocation" && p.Tokens.Access != "replacement" {
				t.Fatal("late revocation invalidated a replacement token")
			}
		})
	}
}

func TestPlanRefreshRecovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"invalid grant", 400, `{"error":"invalid_grant"}`, errLogin},
		{"reused", 401, `{"error":{"code":"refresh_token_reused"}}`, errLogin},
		{"expired refresh", 400, `{"error":"refresh_token_expired"}`, errLogin},
		{"client", 400, `{"error":"invalid_client"}`, errClient},
		{"unknown", 401, `{"detail":"expired"}`, errUnauthorized},
		{"temporary", 503, `{"error":"invalid_grant"}`, errService},
		{"unchanged", 200, `{"access_token":"first","expires_in":3600}`, errAccessExpired},
		{"scope removed", 200, `{"access_token":"next","scope":"openid","expires_in":3600}`, errScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, refreshes int
			s := newRenewalSession(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == tokenURL {
					refreshes++
					return reply(tc.status, "application/json", tc.body)
				}
				calls++
				return reply(401, "application/json", `{"error":{"code":"access_token_expired"}}`)
			})
			st, err := s.Status(t.Context(), "owner", true)
			if err != nil || st.Error != tc.want.Error() || calls != 1 || refreshes != 1 {
				t.Fatalf("status=%s error=%v calls=%d refreshes=%d", st.Error, err, calls, refreshes)
			}
			p, err := s.read()
			if err != nil || p.Client != "issued" || p.Host != "host" || p.Subject != "subject" {
				t.Fatal("lost the original registration")
			}
			if tc.want == errLogin {
				if st.Connected || st.BotEnabled || p.Tokens != (credentials{}) || p.BotBinding != "" || p.Owner != "" || !p.Expires.IsZero() {
					t.Fatal("terminal refresh error left an active grant")
				}
			} else if !st.Connected || !st.BotEnabled || p.Tokens.Refresh != "old" || p.BotBinding != "bot" {
				t.Fatal("non-terminal error destroyed the grant")
			}
		})
	}
}
