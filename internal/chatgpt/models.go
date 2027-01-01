// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/SuInk/diana/model/llm"
	"github.com/google/uuid"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/ssestream"
)

type Model struct {
	Slug       string `json:"slug"`
	Name       string `json:"display_name"`
	Visibility string `json:"visibility"`
}
type Status struct {
	BotEnabled bool    `json:"bot_enabled"`
	Pending    bool    `json:"pending"`
	Connected  bool    `json:"connected"`
	Models     []Model `json:"models,omitempty"`
	Error      string  `json:"error,omitempty"`
}

func (s *Session) Status(ctx context.Context, owner string, reload bool) (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read()
	if err != nil {
		return Status{}, err
	}
	st := Status{Connected: p.Tokens.Access != ""}
	if s.pending != nil {
		st.Pending = s.pending.owner == owner
		return st, nil
	}
	if st.Connected && p.Owner != owner {
		return Status{Error: errLogin.Error()}, nil
	}
	if s.lastError != nil {
		st.Error = s.lastError.Error()
	}
	st.BotEnabled = p.BotBinding != ""
	if !st.Connected {
		return st, nil
	}
	token, err := s.token(ctx, &p, "")
	if err == nil && (reload || s.models == nil) {
		s.models, err = s.list(ctx, token)
		if errors.Is(err, errAccessExpired) {
			if token, err = s.token(ctx, &p, token); err == nil {
				s.models, err = s.list(ctx, token)
			}
		}
		if errors.Is(err, errRevoked) {
			err = s.endGrant(&p)
		}
	}
	if err != nil {
		st.Connected = p.Tokens.Access != ""
		st.BotEnabled = p.BotBinding != ""
		st.Error = err.Error()
		return st, nil
	}
	s.owner = owner
	st.Models = s.models
	return st, nil
}
func (s *Session) list(ctx context.Context, token string) ([]Model, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", resource+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, errService
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return nil, unauthorized(resp)
	}
	if resp.StatusCode == 429 {
		return nil, errLimit
	}
	var data struct {
		Models []Model `json:"models"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&data) != nil {
		return nil, errService
	}
	models := slices.DeleteFunc(data.Models, func(m Model) bool { return m.Visibility != "list" || m.Slug == "" })
	if len(models) == 0 {
		return nil, errors.New("此 ChatGPT 账户没有可用模型")
	}
	return models, nil
}

type provider struct {
	binding    string
	session    *Session
	generation uint64
	model      string
}

func (s *Session) Provider(owner, model string) (llm.LLMClient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner == "" || owner != s.owner || !slices.ContainsFunc(s.models, func(m Model) bool { return m.Slug == model }) {
		return nil, errors.New("请重新加载 ChatGPT 模型列表")
	}
	return &provider{session: s, generation: s.generation, model: model}, nil
}

type planAccess struct {
	token, sessionID, subject string
	generation                uint64
}

func (p *provider) access(ctx context.Context, routingKey string, rejected *planAccess) (planAccess, error) {
	s := p.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.binding == "" && p.generation != s.generation {
		return planAccess{}, errLogin
	}
	profile, err := s.read()
	if err != nil {
		return planAccess{}, err
	}
	if p.binding != "" && profile.BotBinding != p.binding {
		return planAccess{}, errBotDisabled
	}
	var previous string
	if rejected != nil {
		if rejected.generation != s.generation || rejected.subject != profile.Subject {
			return planAccess{}, errLogin
		}
		previous = rejected.token
	}
	token, err := s.token(ctx, &profile, previous)
	access := planAccess{token: token, subject: profile.Subject, generation: s.generation}
	if err != nil || routingKey == "" {
		return access, err
	}
	// Scope cache affinity to the installation and account, independent of token rotation.
	name := profile.Host + "\x00" + profile.Subject + "\x00" + routingKey
	access.sessionID = uuid.NewHash(sha256.New(), uuid.Nil, []byte(name), 8).String()
	return access, nil
}

func (p *provider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	client := *p.session.http
	client.Timeout = 5 * time.Minute
	key := llm.SessionRoutingKey(ctx, req)
	var rejected *planAccess
	for {
		access, err := p.access(ctx, key, rejected)
		if err != nil {
			return nil, err
		}
		result, err := llm.GenerateChatGPTPlan(ctx, &client, access.token, p.model, access.sessionID, req)
		if err == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		err = inferenceError(err)
		if errors.Is(err, errRevoked) {
			return nil, p.session.revokeIfCurrent(access)
		}
		if rejected != nil || result != nil || !errors.Is(err, errAccessExpired) {
			return nil, err
		}
		rejected = &access
	}
}

func inferenceError(err error) error {
	// HTTP 200 with an SSE error has already started. Never replay it.
	var streamErr *ssestream.StreamError
	if errors.As(err, &streamErr) {
		var event struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(streamErr.Event.Data, &event) == nil && event.Error.Code == "subscription_sharing_usage_limit_exceeded" {
			return errLimit
		}
		return errors.New("ChatGPT 响应中断，请检查模型和方案权限")
	}
	var api *openai.Error
	if errors.As(err, &api) {
		switch api.StatusCode {
		case 401:
			return unauthorized(api.Response)
		case 403:
			return errScope
		case 429:
			return errLimit
		}
	}
	return errors.New("ChatGPT 请求未完成，请检查模型和方案权限")
}

var errBotDisabled = errors.New("请在提供商页面授权机器人使用 ChatGPT 方案")

// ConfigureBots requires the local administrator who completed the OAuth flow.
// Background calls use a revocable installation binding, never a WebUI cookie.
func (s *Session) ConfigureBots(ctx context.Context, owner, model string, enable bool, persist func(llm.ProviderConfig) error) (llm.ProviderConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read()
	if err != nil {
		return llm.ProviderConfig{}, err
	}
	if owner == "" || p.Owner != owner {
		return llm.ProviderConfig{}, errLogin
	}
	if !enable {
		p.BotBinding = ""
		return llm.ProviderConfig{}, s.save(p)
	}
	if _, err = s.token(ctx, &p, ""); err != nil {
		return llm.ProviderConfig{}, err
	}
	if s.owner != owner || !slices.ContainsFunc(s.models, func(m Model) bool { return m.Slug == model }) {
		return llm.ProviderConfig{}, errors.New("请选择当前账户可用的模型")
	}
	fresh := p.BotBinding == ""
	if fresh {
		p.BotBinding = rand.Text()
	}
	cfg := llm.ProviderConfig{Provider: llm.ProviderOpenAIResponses, BaseURL: resource, ChatGPTBinding: p.BotBinding, ChatGPTSource: s, Model: model}
	for _, m := range s.models {
		cfg.Models = append(cfg.Models, llm.ModelInfo{ID: m.Slug, Name: m.Name, OutputModalities: []string{"text"}})
	}
	// Persist the route before granting background access.
	if err := persist(cfg); err != nil {
		return llm.ProviderConfig{}, err
	}
	if fresh {
		err = s.save(p)
	}
	return cfg, err
}

func (s *Session) BotsEnabled() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read()
	return p.BotBinding != "", err
}

func (s *Session) BotClient(binding, model string) (llm.LLMClient, error) {
	if binding == "" || model == "" {
		return nil, errBotDisabled
	}
	return &provider{session: s, binding: binding, model: model}, nil
}
