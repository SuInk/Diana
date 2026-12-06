// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// decisionOnlyClient 复刻 TypeSafe System One 的行为：不生成文本，只回答带类型的题。
type decisionOnlyClient struct {
	got *llm.GenerateRequest
}

func (c decisionOnlyClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if req.Decision == nil || len(req.Decision.Questions) == 0 {
		return nil, llm.ErrDecisionRequired
	}
	if c.got != nil {
		*c.got = req
	}
	return &llm.GenerateResponse{Provider: llm.ProviderTypeSafe, Model: req.Model, Text: `{"addressed":true,"confidence":0.93}`}, nil
}

// 判断模型发一句 ping 必然被挡，而且是在出网之前——界面上看起来像"连不通"，
// 其实链路一次都没试过。连通测试要改成问它一道真题。
func TestLLMTestFallsBackToDecisionProbe(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderTypeSafe,
		APIKey:   "test-key",
		BaseURL:  "https://api.typesafe.ai",
		Model:    "jev-latest",
	})
	var got llm.GenerateRequest
	handler := NewLLMConfigHandlerWithFactory(store, func(llm.ProviderConfig) (llm.LLMClient, error) {
		return decisionOnlyClient{got: &got}, nil
	})
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader([]byte(`{"message":"海音在吗"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got.Decision == nil || len(got.Decision.Questions) != 1 {
		t.Fatalf("没有改发判断题：%#v", got.Decision)
	}
	if question := got.Decision.Questions[0]; question.Kind != llm.DecisionNoul || question.Path == "" || question.ReasonPath == "" {
		t.Fatalf("判断题不完整：%#v", question)
	}
	// 用户填的那句话要进题目，否则测的不是他关心的那条消息。
	found := false
	for _, message := range got.Messages {
		if message.Role == llm.RoleUser && message.Content == "海音在吗" {
			found = true
		}
	}
	if !found {
		t.Fatalf("测试消息没带进判断题：%#v", got.Messages)
	}
	var resp llm.GenerateResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.Text == "" {
		t.Fatalf("response = %#v", resp)
	}
}

// 分组名是用户自己起的，线上那档就叫「生图」。要测的模型等于这套配置的生图模型
// 时必须按生图测，否则拿生图模型去跑文本测试，必然失败。
func TestLLMTestPicksImageModeByModelNotGroupName(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "saved-key",
		Model:      "gpt-5.6-sol",
		ImageModel: "gpt-image-2",
	})
	var gotRequest llm.ImageGenerateRequest
	handler := NewLLMConfigHandlerWithFactory(store, func(llm.ProviderConfig) (llm.LLMClient, error) {
		return fakeImageLLMClient{request: &gotRequest}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"message":"画只猫","id":"` + store.Profiles().Profiles[0].ID + `","group":"生图","provider":"openai_compatible","model":"gpt-image-2"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotRequest.Model != "gpt-image-2" || gotRequest.Prompt != "画只猫" {
		t.Fatalf("image request = %#v", gotRequest)
	}
}

// 文本模型不能被误判成生图：同一套配置里 model 和 image_model 不一样时照常走文本。
func TestLLMTestKeepsTextModeForTextModel(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "saved-key",
		Model:      "gpt-5.6-sol",
		ImageModel: "gpt-image-2",
	})
	handler := NewLLMConfigHandlerWithFactory(store, func(llm.ProviderConfig) (llm.LLMClient, error) {
		return fakeLLMClient{}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"message":"hello","id":"` + store.Profiles().Profiles[0].ID + `","group":"生图","provider":"openai_compatible","model":"gpt-5.6-sol"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestLLMTestOpenAIDecisionsAdapter(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/decisions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var payload struct {
			Questions []struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if len(payload.Questions) != 1 || payload.Questions[0].Type != "predicate" {
			t.Errorf("questions = %+v", payload.Questions)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"model":"gpt-6-luna","answers":[{"name":"addressed","type":"predicate","probability":0.93}],"usage":{"input_tokens":100}}`))
	}))
	defer upstream.Close()
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAIDecisions, APIKey: "test-key", BaseURL: upstream.URL, Model: "gpt-6-luna"})
	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		return llm.NewClient(cfg, llm.WithHTTPClient(upstream.Client()))
	})
	rec := httptest.NewRecorder()
	testRouter(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewBufferString(`{"message":"Diana在吗"}`)))
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}
	var resp llm.GenerateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Provider != llm.ProviderOpenAIDecisions || resp.Text == "" {
		t.Fatalf("response=%+v", resp)
	}
}

func TestLLMTestGeminiDecisionsAdapter(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1beta/decisions" || r.Header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("path = %s key = %q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		var payload struct {
			Questions map[string]struct {
				Type string `json:"type"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if len(payload.Questions) != 1 || payload.Questions["addressed"].Type != "noul" {
			t.Errorf("questions = %+v", payload.Questions)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"answers":{"addressed":{"type":"noul","noul":0.95,"confidence":0.95}},"usage":{"total_input_tokens":80,"total_output_tokens":0,"total_tokens":80}}`))
	}))
	defer upstream.Close()
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderGeminiDecisions, APIKey: "test-key", BaseURL: upstream.URL, Model: "gemini-decision-1"})
	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		return llm.NewClient(cfg, llm.WithHTTPClient(upstream.Client()))
	})
	rec := httptest.NewRecorder()
	testRouter(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewBufferString(`{"message":"Diana在吗"}`)))
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}
	var resp llm.GenerateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Provider != llm.ProviderGeminiDecisions || resp.Text == "" {
		t.Fatalf("response=%+v", resp)
	}
}

func TestLLMTestGeminiNativeProviderWithDecisionModel(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1beta/decisions" || r.Header.Get("x-goog-api-key") != "test-key" {
			t.Errorf("path = %s key = %q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"answers":{"addressed":{"type":"noul","noul":0.92,"confidence":0.92}},"usage":{"total_input_tokens":75,"total_output_tokens":0,"total_tokens":75}}`))
	}))
	defer upstream.Close()
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderGemini, APIKey: "test-key", BaseURL: upstream.URL, Model: "gemini-decision-1"})
	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		return llm.NewClient(cfg, llm.WithHTTPClient(upstream.Client()))
	})
	rec := httptest.NewRecorder()
	testRouter(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewBufferString(`{"message":"Diana在吗"}`)))
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", rec.Code, calls, rec.Body.String())
	}
	var resp llm.GenerateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Provider != llm.ProviderGeminiDecisions || resp.Text == "" {
		t.Fatalf("response=%+v", resp)
	}
}

type recordingLLMClient struct {
	got *llm.GenerateRequest
}

func (c recordingLLMClient) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	*c.got = req
	return &llm.GenerateResponse{Text: "红色的圆"}, nil
}

// 视觉测试必须真的带图：只发文字的话，不认图的通道也能回一句，测了等于没测。
func TestLLMTestVisionModeAttachesProbeImage(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "saved-key", Model: "vision-model"})
	var got llm.GenerateRequest
	handler := NewLLMConfigHandlerWithFactory(store, func(llm.ProviderConfig) (llm.LLMClient, error) {
		return recordingLLMClient{got: &got}, nil
	})
	rec := httptest.NewRecorder()
	testRouter(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewBufferString(`{"message":"图里是什么？","mode":"vision"}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(got.Messages) != 1 || len(got.Messages[0].Parts) != 2 {
		t.Fatalf("messages = %#v", got.Messages)
	}
	parts := got.Messages[0].Parts
	if parts[0].Type != llm.ContentPartText || parts[0].Text != "图里是什么？" {
		t.Fatalf("text part = %#v", parts[0])
	}
	if parts[1].Type != llm.ContentPartImageURL || !strings.HasPrefix(parts[1].ImageURL, "data:image/png;base64,") {
		t.Fatalf("image part = %#v", parts[1])
	}
}
