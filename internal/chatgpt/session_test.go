// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(status int, kind, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func TestRegistrationAndDeniedCallback(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "session"))
	raw, err := s.Start("first")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel("first")
	u, _ := url.Parse(raw)
	q := u.Query()
	if u.Host != "auth.openai.com" || q.Get("client_id") != dynamic || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(s.pending.verifier) {
		t.Fatal("missing login binding")
	}
	s.Cancel("other")
	callback := func(state string) int {
		resp, err := http.Get(q.Get("redirect_uri") + "?error=access_denied&state=" + state)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if callback("wrong") != 400 || callback(q.Get("state")) != 400 {
		t.Fatal("invalid callback accepted")
	}
	st, err := s.Status(t.Context(), "first", false)
	if err != nil || st.Pending || st.Connected || st.Error == "" {
		t.Fatalf("status %+v %v", st, err)
	}
	p, _ := s.read()
	if p.Host != q.Get("ext_agent_host_id") || p.Client != "" {
		t.Fatal("unexpected registration")
	}
	if err = s.finish(t.Context(), profile{Client: "issued"}, &attempt{}, url.Values{"client_id": {"changed"}, "code": {"bad"}}); !errors.Is(err, errLogin) {
		t.Fatal("client mismatch accepted")
	}
}
func TestPlanSessionAffinity(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "session"))
	p := profile{Host: "host-a", Subject: "account-a", BotBinding: "bot", Expires: time.Now().Add(time.Hour),
		Tokens: credentials{Access: "first", Scope: "resource.invoke chatgpt.tokens.use.direct"}}
	client, err := s.BotClient(p.BotBinding, "example")
	if err != nil {
		t.Fatal(err)
	}
	var sent http.Header
	var body map[string]any
	s.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		sent = r.Header.Clone()
		body = nil
		if r.URL.String() != resource+"/responses" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid request")
		}
		return reply(200, "text/event-stream", "event: response.completed\ndata: "+`{"type":"response.completed","response":{"status":"completed","model":"example","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
	})
	send := func(ctx context.Context, key, text string) string {
		t.Helper()
		if err := s.save(p); err != nil {
			t.Fatal(err)
		}
		req := llm.GenerateRequest{PromptCacheKey: key, Messages: []llm.Message{{Role: llm.RoleUser, Content: text}}}
		if _, err := client.Generate(ctx, req); err != nil {
			t.Fatal(err)
		}
		if sent.Get("Authorization") != "Bearer "+p.Tokens.Access || sent.Get("session_id") != "" {
			t.Fatal("unexpected subscription headers")
		}
		if key == "" {
			if sent.Get("session-id") != "" || body["prompt_cache_key"] != nil {
				t.Fatal("unscoped request received an affinity key")
			}
			return ""
		}
		id := sent.Get("session-id")
		if uuid.Validate(id) != nil || len(sent.Values("session-id")) != 1 || id == key {
			t.Fatal("missing or invalid session-id")
		}
		if body["prompt_cache_key"] != key || sent.Get("X-Session-Id") != key || body["store"] != false || body["stream"] != true {
			t.Fatal("changed the existing cache key or streaming settings")
		}
		return id
	}
	ctx := t.Context()
	send(ctx, "", "one-off")
	first := send(ctx, "chat-a", "hello")
	p.Tokens.Access = "rotated"
	if send(ctx, "chat-a", "next") != first || send(ctx, "chat-b", "hello") == first {
		t.Fatal("session-id must follow the conversation across token rotation")
	}
	if send(llm.WithSessionRoutingKey(ctx, "chat-a"), "shared", "audit") == send(llm.WithSessionRoutingKey(ctx, "chat-b"), "shared", "audit") {
		t.Fatal("shared prompts must not join different conversations")
	}
	p.Subject = "account-b"
	if send(ctx, "chat-a", "hello") == first {
		t.Fatal("session-id reused across accounts")
	}
}

func TestPlanRefreshAndInference(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "session"))
	p := profile{Host: "host", Owner: "first", Client: "issued", Subject: "subject", Tokens: credentials{Access: "expired", Refresh: "old", Scope: "openid"}}
	if err := s.save(p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.token(t.Context(), &p, ""); !errors.Is(err, errScope) {
		t.Fatal("identity alone allowed inference")
	}
	p.Tokens.Scope += " resource.invoke chatgpt.tokens.use.direct"
	if err := s.save(p); err != nil {
		t.Fatal(err)
	}
	var refreshes atomic.Int32
	s.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == tokenURL {
			refreshes.Add(1)
			if r.FormValue("refresh_token") != "old" || r.FormValue("resource") != resource || r.FormValue("client_id") != "issued" {
				t.Error("wrong refresh grant")
			}
			return reply(200, "application/json", `{"access_token":"fresh","refresh_token":"rotated","expires_in":3600}`)
		}
		if r.Header.Get("Authorization") != "Bearer fresh" {
			t.Error("wrong authorization")
		}
		switch r.URL.String() {
		case resource + "/models":
			return reply(200, "application/json", `{"models":[{"slug":"hidden"},{"slug":"example","visibility":"list"}]}`)
		case resource + "/responses":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != "example" || body["store"] != false || body["stream"] != true {
				t.Error("invalid plan request")
			}
			return reply(200, "text/event-stream", `event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"hello"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","model":"example","output":[{"type":"function_call","id":"fc_example","call_id":"call_example","name":"example","arguments":"{}"}]}}

`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			return reply(400, "application/json", "{}")
		}
	})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			st, err := s.Status(t.Context(), "first", false)
			if err == nil && len(st.Models) != 1 {
				err = errors.New("catalog missing")
			}
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	saved, _ := s.read()
	if refreshes.Load() != 1 || saved.Tokens.Refresh != "rotated" || time.Until(saved.Expires) < time.Minute {
		t.Fatal("refresh not serialized")
	}
	if info, err := os.Stat(s.path); err != nil || info.Mode().Perm()&0077 != 0 && os.PathSeparator == '/' {
		t.Fatal("credential permissions")
	}
	if _, err := s.Provider("first", "hidden"); err == nil {
		t.Fatal("hidden model")
	}
	if other, err := s.Status(t.Context(), "other", false); err != nil || len(other.Models) > 0 || other.Connected {
		t.Fatal("another admin session inherited access")
	}
	if _, err := s.Provider("other", "example"); err == nil {
		t.Fatal("wrong session")
	}
	client, err := s.Provider("first", "example")
	if err != nil {
		t.Fatal(err)
	}
	req := llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}
	result, err := client.Generate(t.Context(), req)
	if err != nil || result.Text != "hello" || len(result.ToolCalls) != 1 {
		t.Fatalf("response %+v %v", result, err)
	}
	if _, err := s.ConfigureBots(t.Context(), "other", "example", true, func(llm.ProviderConfig) error { return nil }); err == nil {
		t.Fatal("foreign session enabled bots")
	}
	if _, err := s.ConfigureBots(t.Context(), "first", "example", true, func(llm.ProviderConfig) error { return errors.New("save failed") }); err == nil {
		t.Fatal("ignored save failure")
	}
	if enabled, err := s.BotsEnabled(); err != nil || enabled {
		t.Fatal("failed save left a grant")
	}
	cfg, err := s.ConfigureBots(t.Context(), "first", "example", true, func(llm.ProviderConfig) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, selection, err := llm.NewProviderRegistryFromProfiles(llm.NewProfileSet(cfg))
	if err != nil {
		t.Fatal(err)
	}
	bot := llm.RegistryClient{Registry: registry, Selection: selection}
	if result, err := bot.Generate(t.Context(), req); err != nil || result.Text != "hello" || len(result.ToolCalls) != 1 {
		t.Fatalf("bot registry: %v %v", result, err)
	}
	if _, err = s.ConfigureBots(t.Context(), "first", "", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = bot.Generate(t.Context(), req); !errors.Is(err, errBotDisabled) {
		t.Fatalf("cached provider after disabling: %v", err)
	}
	s.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return reply(429, "application/json", `{"error":{"message":"limit"}}`)
	})
	if _, err := client.Generate(t.Context(), req); !errors.Is(err, errLimit) {
		t.Fatalf("limit: %v", err)
	}
	if err = s.Logout(context.Background()); err == nil {
		t.Fatal("expected revocation failure")
	}
	saved, _ = s.read()
	if saved.Client != "issued" || saved.Tokens.Access != "" {
		t.Fatal("logout")
	}
	if _, err = client.Generate(t.Context(), req); !errors.Is(err, errLogin) {
		t.Fatal("stale provider")
	}
}

// Exercise the real OIDC verifier against a local signing key and fake discovery.
func TestIssuedClientAndVerifiedIdentity(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "profile"))
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	a := &attempt{owner: "admin", nonce: "nonce", verifier: "pkce", redirect: "http://127.0.0.1:1234/auth/callback"}
	s.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case issuer + "/.well-known/openid-configuration":
			return reply(200, "application/json", `{"issuer":"https://auth.openai.com","jwks_uri":"https://auth.openai.com/keys"}`)
		case issuer + "/keys":
			return reply(200, "application/json", fmt.Sprintf(`{"keys":[{"kty":"RSA","kid":"test","alg":"RS256","n":"%s","e":"AQAB"}]}`, b64(key.N.Bytes())))
		case tokenURL:
			p, err := s.read()
			if err != nil || p.Client != "issued" || r.FormValue("client_id") != p.Client || r.FormValue("code_verifier") != a.verifier || r.FormValue("redirect_uri") != a.redirect {
				t.Error("registration or grant mismatch")
			}
			claims := fmt.Sprintf(`{"iss":"https://auth.openai.com","aud":"issued","sub":"account","exp":%d,"nonce":"nonce"}`, time.Now().Add(time.Hour).Unix())
			input := b64([]byte(`{"kid":"test","alg":"RS256"}`)) + "." + b64([]byte(claims))
			digest := sha256.Sum256([]byte(input))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				return nil, err
			}
			return reply(200, "application/json", fmt.Sprintf(`{"access_token":"access","expires_in":3600,"scope":"openid","id_token":"%s"}`, input+"."+b64(sig)))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			return reply(404, "application/json", "{}")
		}
	})
	q := url.Values{"client_id": {"issued"}, "code": {"code"}}
	if err := s.finish(t.Context(), profile{Host: "host"}, a, q); !errors.Is(err, errScope) {
		t.Fatalf("identity-only sign-in: %v", err)
	}
	p, err := s.read()
	if err != nil || p.Subject != "account" || p.Owner != "admin" {
		t.Fatal("missing verified identity")
	}
	a.nonce = "another"
	if err := s.finish(t.Context(), p, a, q); !errors.Is(err, errLogin) {
		t.Fatal("mismatched nonce accepted")
	}
}

func TestHostIDRegistrationAndRestart(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "profile")
		if legacy {
			if err := New(path).save(profile{Host: rand.Text()}); err != nil {
				t.Fatal(err)
			}
		}
		authorize := func() url.Values {
			s := New(path)
			raw, err := s.Start("admin")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel("admin")
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal("invalid authorization URL")
			}
			return u.Query()
		}
		first, second := authorize(), authorize()
		host := first.Get("ext_agent_host_id")
		if !regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(host) {
			t.Fatal("expected a UUIDv4 URN")
		}
		if host != second.Get("ext_agent_host_id") || first.Get("state") == second.Get("state") {
			t.Fatal("only the host ID should survive a fresh attempt")
		}
	}
}
