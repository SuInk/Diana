// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/SuInk/diana/model/llm"
	"github.com/openai/openai-go/v3"
)

type Model struct {
	Slug       string `json:"slug"`
	Name       string `json:"display_name"`
	Visibility string `json:"visibility"`
}
type Status struct {
	Pending   bool    `json:"pending"`
	Connected bool    `json:"connected"`
	Models    []Model `json:"models,omitempty"`
	Error     string  `json:"error,omitempty"`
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
	if !st.Connected {
		return st, nil
	}
	token, err := s.token(ctx, p)
	if err != nil {
		st.Error = err.Error()
		return st, nil
	}
	if reload || s.models == nil {
		s.models = nil
		models, err := s.list(ctx, token)
		if err != nil {
			st.Error = err.Error()
			return st, nil
		}
		s.models = models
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
		return nil, errLogin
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
	return &provider{s, s.generation, model}, nil
}

func (p *provider) access(ctx context.Context) (string, error) {
	s := p.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.generation != s.generation {
		return "", errLogin
	}
	profile, err := s.read()
	if err != nil {
		return "", err
	}
	return s.token(ctx, profile)
}
func (p *provider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	token, err := p.access(ctx)
	if err != nil {
		return nil, err
	}
	client := *p.session.http
	client.Timeout = 5 * time.Minute
	result, err := llm.GenerateChatGPTPlan(ctx, &client, token, p.model, req)
	if err == nil {
		return result, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var api *openai.Error
	if errors.As(err, &api) {
		switch api.StatusCode {
		case 401:
			return nil, errLogin
		case 403:
			return nil, errScope
		case 429:
			return nil, errLimit
		}
	}
	return nil, errors.New("ChatGPT 请求未完成，请检查模型和方案权限")
}
