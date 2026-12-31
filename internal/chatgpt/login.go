// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

type attempt struct {
	owner, state, nonce, verifier, redirect string
	listener                                net.Listener
	timer                                   *time.Timer
}

func (s *Session) stop() {
	if a := s.pending; a != nil {
		a.timer.Stop()
		a.listener.Close()
		s.pending = nil
	}
}
func (s *Session) Cancel(owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && s.pending.owner == owner {
		s.stop()
	}
}
func (s *Session) Start(owner string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		return "", errors.New("已有 ChatGPT 登录请求，请等待或取消")
	}
	p, err := s.read()
	if err != nil {
		return "", err
	}
	// The initial implementation persisted a bare rand.Text value before
	// registration. Replace only unregistered legacy IDs, keeping valid URNs.
	if p.Host == "" || (p.Client == "" && !strings.HasPrefix(p.Host, "urn:")) {
		p.Host = uuid.New().URN()
		if err = s.save(p); err != nil {
			return "", err
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", errors.New("无法启动本机登录回调")
	}
	a := &attempt{owner: owner, state: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), listener: l, redirect: "http://" + l.Addr().String() + "/auth/callback"}
	s.pending = a
	s.lastError = nil
	a.timer = time.AfterFunc(5*time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pending == a {
			s.stop()
			s.lastError = errors.New("登录超时，请重试")
		}
	})
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != "GET" || r.Host != l.Addr().String() || r.URL.Path != "/auth/callback" || r.URL.Query().Get("state") != a.state {
			http.Error(w, "Invalid callback", 400)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pending != a {
			http.Error(w, "Expired", 410)
			return
		}
		s.stop()
		// A concurrent request may have rotated the refresh token.
		current, err := s.read()
		if err == nil {
			err = s.finish(r.Context(), current, a, r.URL.Query())
		}
		s.lastError = err
		if s.lastError != nil {
			http.Error(w, s.lastError.Error(), 400)
			return
		}
		w.Write([]byte("ChatGPT connected. Return to Diana."))
	})}
	server.SetKeepAlivesEnabled(false)
	go server.Serve(l)
	q := url.Values{
		"client_id":             {p.Client},
		"ext_agent_host_id":     {p.Host},
		"response_type":         {"code"},
		"redirect_uri":          {a.redirect},
		"scope":                 {"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"},
		"resource":              {resource},
		"state":                 {a.state},
		"nonce":                 {a.nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(a.verifier)},
	}
	if p.Client == "" {
		q.Set("client_id", dynamic)
		q.Set("agent_name_hint", "Diana")
	}
	return issuer + "/api/accounts/authorize?" + q.Encode(), nil
}
func (s *Session) finish(ctx context.Context, p profile, a *attempt, q url.Values) error {
	if q.Get("error") != "" || q.Get("code") == "" {
		return errors.New("ChatGPT 登录未获授权")
	}
	id := q.Get("client_id")
	if p.Client == "" {
		if id == "" || id == dynamic {
			return errLogin
		}
		p.Client = id
		if err := s.save(p); err != nil {
			return err
		}
	} else if id != "" && id != p.Client {
		return errLogin
	}
	p.Owner = a.owner
	if err := s.exchange(ctx, &p, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "code_verifier": {a.verifier}, "redirect_uri": {a.redirect}}, a.nonce); err != nil {
		return err
	}
	s.generation++
	s.models = nil
	if !permitted(p.Tokens) {
		return errScope
	}
	return nil
}
