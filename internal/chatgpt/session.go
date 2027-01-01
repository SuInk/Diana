// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package chatgpt implements Sign in with ChatGPT for local admin chat and explicitly authorized bots.
package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	issuer   = "https://auth.openai.com"
	resource = "https://api.openai.com/v1"
	tokenURL = issuer + "/api/accounts/oauth/token"
	dynamic  = "dynamic_agent_client"
)

var (
	errLogin   = errors.New("请重新使用 ChatGPT 登录")
	errScope   = errors.New("尚未授权使用 ChatGPT 方案，请重新授权")
	errService = errors.New("无法连接 ChatGPT，请稍后重试")
	errStorage = errors.New("无法安全读写 ChatGPT 登录信息")
	errLimit   = errors.New("ChatGPT 使用受限，请在 ChatGPT 设置中查看用量")
)

type credentials struct {
	Access   string `json:"access_token"`
	Refresh  string `json:"refresh_token"`
	ID       string `json:"id_token"`
	Scope    string `json:"scope"`
	Lifetime int    `json:"expires_in"`
}
type profile struct {
	BotBinding                   string
	Host, Client, Subject, Owner string
	Tokens                       credentials
	Expires                      time.Time
}
type Session struct {
	mu         sync.Mutex
	path       string
	http       *http.Client
	pending    *attempt
	lastError  error
	models     []Model
	generation uint64
	owner      string
}

func New(path string) *Session {
	return &Session{path: path, http: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (s *Session) read() (profile, error) {
	var p profile
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil || json.Unmarshal(data, &p) != nil || p.Host == "" {
		return profile{}, errStorage
	}
	return p, nil
}
func (s *Session) save(p profile) error {
	dir := filepath.Dir(s.path)
	if os.MkdirAll(dir, 0700) != nil {
		return errStorage
	}
	f, err := os.CreateTemp(dir, ".chatgpt-*")
	if err != nil {
		return errStorage
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(p)
	if f.Close() != nil || err != nil || os.Rename(f.Name(), s.path) != nil {
		return errStorage
	}
	return nil
}
func (s *Session) exchange(ctx context.Context, p *profile, form url.Values, nonce string) error {
	form.Set("client_id", p.Client)
	form.Set("resource", resource)
	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return errService
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return errService
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		return errLimit
	}
	if resp.StatusCode == 400 || resp.StatusCode == 401 {
		if form.Get("grant_type") == "refresh_token" {
			return s.refreshFailure(p, resp.Body)
		}
		return errLogin
	}
	var t credentials
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&t) != nil || t.Access == "" || t.Lifetime <= 0 {
		return errService
	}
	if nonce != "" || t.ID != "" {
		provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.http), issuer)
		if err != nil {
			return errService
		}
		id, err := provider.Verifier(&oidc.Config{ClientID: p.Client}).Verify(ctx, t.ID)
		if err != nil || id.Subject == "" || (nonce != "" && id.Nonce != nonce) || (p.Subject != "" && p.Subject != id.Subject) {
			return errLogin
		}
		p.Subject = id.Subject
	}
	if nonce == "" {
		if t.Refresh == "" {
			t.Refresh = p.Tokens.Refresh
		}
		if t.Scope == "" {
			t.Scope = p.Tokens.Scope
		}
		if t.ID == "" {
			t.ID = p.Tokens.ID
		}
	}
	p.Tokens = t
	p.Expires = time.Now().Add(time.Duration(t.Lifetime) * time.Second)
	return s.save(*p)
}
func permitted(t credentials) bool {
	scopes := strings.Fields(t.Scope)
	return slices.Contains(scopes, "chatgpt.tokens.use.direct") && slices.Contains(scopes, "resource.invoke")
}

// Caller holds mu and has read the current profile. If another request has
// already replaced the rejected token, reuse its replacement.
func (s *Session) token(ctx context.Context, p *profile, rejected string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if p.Tokens.Access == "" {
		return "", errLogin
	}
	if !permitted(p.Tokens) {
		return "", errScope
	}
	if rejected != "" && p.Tokens.Access != rejected {
		if !p.Expires.After(time.Now()) {
			return "", errAccessExpired
		}
		return p.Tokens.Access, nil
	}
	if rejected != "" || time.Until(p.Expires) < time.Minute {
		if p.Tokens.Refresh == "" {
			return "", errLogin
		}
		if err := s.exchange(ctx, p, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {p.Tokens.Refresh}}, ""); err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if p.Tokens.Access == rejected {
			return "", errAccessExpired
		}
		if !permitted(p.Tokens) {
			return "", errScope
		}
	}
	return p.Tokens.Access, nil
}

// Keep the installation and issued client registration for sign-in.
func (s *Session) clearGrant(p *profile) error {
	p.BotBinding = ""
	p.Owner = ""
	p.Tokens = credentials{}
	p.Expires = time.Time{}
	if p.Host == "" {
		return nil
	}
	if err := s.save(*p); err != nil {
		return err
	}
	s.generation++
	s.models = nil
	s.owner = ""
	s.lastError = nil
	return nil
}

func (s *Session) Logout(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	p, err := s.read()
	if err != nil {
		return err
	}
	refresh := p.Tokens.Refresh
	if err := s.clearGrant(&p); err != nil {
		return err
	}
	if refresh == "" {
		return nil
	}
	failed := errors.New("本机已退出，请在 ChatGPT 设置中撤销连接")
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.http), issuer)
	var metadata struct {
		URL string `json:"revocation_endpoint"`
	}
	if err != nil || provider.Claims(&metadata) != nil || !strings.HasPrefix(metadata.URL, issuer+"/") {
		return failed
	}
	form := url.Values{"token": {refresh}, "token_type_hint": {"refresh_token"}, "client_id": {p.Client}}
	req, err := http.NewRequestWithContext(ctx, "POST", metadata.URL, strings.NewReader(form.Encode()))
	if err != nil {
		return failed
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return failed
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return failed
	}
	return nil
}
