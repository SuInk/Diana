// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/llm"

	"github.com/gin-gonic/gin"
)

// TestLLMConfigHandlerGetAndPost 验证对应功能场景。
func TestLLMConfigHandlerGetAndPost(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	postBody := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","name":"主配置","group":"chat","description":"主力 OpenAI 配置","provider":"openai_compatible","api_key":"new-key-123","models":[{"id":"gpt-test"},{"id":"gpt-vision"}],"model":"gpt-test","image_model":"gpt-image-1-mini","user_agent":"codex-test/1.0","headers":{"X-Relay":"earlyso"},"temperature":0.5,"max_output_tokens":128,"timeout_ms":5000}`)
	postReq := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(postBody))
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)

	if postRec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body = %s", postRec.Code, postRec.Body.String())
	}
	current := store.Current()
	if current.Provider != llm.ProviderOpenAICompatible || current.APIKey != "new-key-123" || current.Model != "gpt-test" || len(current.Models) != 2 || current.Models[1].ID != "gpt-vision" || current.ImageModel != "gpt-image-1-mini" || current.UserAgent != "codex-test/1.0" || current.Headers["X-Relay"] != "earlyso" || current.MaxOutputTokens != 128 {
		t.Fatalf("current config = %#v", current)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/llm/config", nil)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)

	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getRec.Code, getRec.Body.String())
	}

	var payload llmConfigPayload
	if err := json.NewDecoder(getRec.Body).Decode(&payload); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if payload.Name != "主配置" || payload.Group != "chat" || payload.Description != "主力 OpenAI 配置" || payload.UpdatedAt == "" || len(payload.Models) != 2 || payload.Models[1].ID != "gpt-vision" || payload.TimeoutMS != 5000 || payload.ImageModel != "gpt-image-1-mini" || payload.UserAgent != "codex-test/1.0" || tokenLimitValue(payload.MaxOutputTokens) != 128 {
		t.Fatalf("payload = %#v", payload)
	}
	if payload.APIKey != "" || !payload.APIKeyConfigured || payload.APIKeyPreview != "new…123" {
		t.Fatalf("api key leaked or configured flag wrong: %#v", payload)
	}
	// 请求头和 api_key 同等对待：回显只保留键名，值一律清空。中转网关常用
	// x-api-key 一类的头认证，值明文回显等于把凭据发进浏览器和抓包。
	if value, ok := payload.Headers["X-Relay"]; !ok || value != "" {
		t.Fatalf("自定义请求头的值泄漏或键名丢失: %#v", payload.Headers)
	}
	if len(payload.Profiles) != 1 {
		t.Fatalf("profiles = %#v", payload.Profiles)
	}
}

func TestModelMetadataOverridesSaveReadAndLegacySave(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "key", Model: "custom-model"})
	router := testRouter(NewLLMConfigHandler(store))
	id := store.Profiles().Profiles[0].ID
	body := []byte(`{"id":"` + id + `","provider":"openai_compatible","model":"custom-model","models":[{"id":"custom-model","custom":true,"context_window_override":64000,"capabilities_override":{"input_modalities":["text","image"],"output_modalities":["text"]}},{"id":"synced-model","context_window_tokens":1000000,"context_window_override":32000,"capabilities_override":{"input_modalities":["text"],"output_modalities":["text"]}}]}`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d, body = %s", rec.Code, rec.Body.String())
	}
	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/llm/config", nil))
	var payload llmConfigPayload
	if err := json.Unmarshal(get.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Models) != 2 || !payload.Models[0].Custom || payload.Models[0].ContextWindowOverride != 64000 || len(payload.Models[0].CapabilitiesOverride.InputModalities) != 2 || payload.Models[1].ContextWindowOverride != 32000 {
		t.Fatalf("metadata lost: %#v", payload.Models)
	}
	if payload.EffectiveContextWindowTokens != 64000 || payload.ContextWindowSource != llm.ContextWindowSourceModel {
		t.Fatalf("effective window = %d/%s", payload.EffectiveContextWindowTokens, payload.ContextWindowSource)
	}
	// 旧客户端不提交 models 时保留整份模型元数据，实际切到另一个模型时使用它的窗口。
	legacy := []byte(`{"id":"` + id + `","provider":"openai_compatible","model":"synced-model"}`)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(legacy)))
	if rec.Code != http.StatusOK || store.Current().ContextWindowTokensWithDefault() != 32000 || store.Current().Models[0].CapabilitiesOverride == nil {
		t.Fatalf("legacy save lost metadata: %d, %s", rec.Code, rec.Body.String())
	}
	bad := bytes.Replace(body, []byte(`"context_window_override":64000`), []byte(`"context_window_override":-1`), 1)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(bad)))
	if rec.Code != http.StatusBadRequest || store.Current().Model != "synced-model" {
		t.Fatalf("invalid override was saved: %d, %s", rec.Code, rec.Body.String())
	}
}

func TestMaskLLMAPIKeyKeepsMiddleHidden(t *testing.T) {
	tests := map[string]string{
		"sk-1234567890abcdef": "sk-12…cdef",
		"12345678":            "123…678",
		"短密钥":                 "短…钥",
		"x":                   "••••",
		"":                    "",
	}
	for input, want := range tests {
		if got := assistant.MaskSecretPreview(input); got != want {
			t.Fatalf("assistant.MaskSecretPreview(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestLLMAdvancedConfigRoundTripAndCompactEditorPreservation(t *testing.T) {
	advanced := llm.ProviderConfig{
		Provider:            llm.ProviderOpenAICompatible,
		APIKey:              "secret-key",
		BaseURL:             "https://chat.example.test/v1",
		APIFormat:           llm.APIFormatChatCompletions,
		Model:               "gpt-test",
		ImageModel:          "gpt-image-2",
		ImageBaseURL:        "https://image.example.test/v1",
		ImageOrigin:         "203.0.113.10:443",
		ImageTimeout:        10 * time.Minute,
		Headers:             map[string]string{"X-Relay": "preserve-me"},
		ContextWindowTokens: 200000,
		MaxContextTokens:    12000,
		Timeout:             45 * time.Second,
	}
	payload := payloadFromConfig(advanced)
	roundTrip := configFromPayload(payload)
	if roundTrip.ImageBaseURL != advanced.ImageBaseURL || roundTrip.ImageOrigin != advanced.ImageOrigin || roundTrip.ImageTimeout != advanced.ImageTimeout || roundTrip.APIFormat != advanced.APIFormat || roundTrip.ContextWindowTokens != 200000 || roundTrip.MaxContextTokens != 12000 || roundTrip.Timeout != advanced.Timeout {
		t.Fatalf("advanced round trip = %#v", roundTrip)
	}

	store := NewMemoryLLMProfileStore(advanced)
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)
	body := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","name":"主配置","provider":"openai_compatible","api_style":"chat_completions","model":"gpt-test","base_url":"https://chat.example.test/v1"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := store.Current()
	if got.ImageModel != advanced.ImageModel || got.ImageBaseURL != advanced.ImageBaseURL || got.ImageOrigin != advanced.ImageOrigin || got.ImageTimeout != advanced.ImageTimeout || got.Headers["X-Relay"] != "preserve-me" || got.ContextWindowTokens != 200000 || got.MaxContextTokens != 12000 || got.Timeout != advanced.Timeout {
		t.Fatalf("compact editor dropped advanced settings: %#v", got)
	}
}

// TestLLMConfigHandlerGetCanIncludeSecrets 验证对应功能场景。
func TestLLMConfigHandlerGetCanIncludeSecrets(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "secret-key",
		Model:    "gp5.5",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodGet, "/api/llm/config?include_secrets=true", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload llmConfigPayload
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if payload.APIKey != "secret-key" || len(payload.Profiles) != 1 || payload.Profiles[0].APIKey != "secret-key" {
		t.Fatalf("payload = %#v", payload)
	}
}

// TestLLMConfigHandlerExportIncludesAPIKeys 验证对应功能场景。
func TestLLMConfigHandlerExportIncludesAPIKeys(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "secret-key",
		Model:    "gp5.5",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodGet, "/api/llm/config/export", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload llmConfigPayload
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if payload.APIKey != "secret-key" {
		t.Fatalf("api key = %q", payload.APIKey)
	}
	if len(payload.Profiles) != 1 || payload.Profiles[0].APIKey != "secret-key" {
		t.Fatalf("profiles = %#v", payload.Profiles)
	}
}

// TestLLMConfigHandlerCreatesNamedProfile 验证对应功能场景。
// profileByName 按名字取配置。这些用例原来用 store.Current() 取「刚保存的那条」，
// 靠的是 upsertProfileSet 会把新建的设为激活。「激活配置」去掉之后，新建的配置追加
// 在列表末尾，不再自动跃到队首——要断言哪条就直接按名字取哪条。
func profileByName(t *testing.T, set llm.ProfileSet, name string) llm.Profile {
	t.Helper()
	for _, profile := range set.Profiles {
		if profile.Name == name {
			return profile
		}
	}
	t.Fatalf("配置集里没有名为 %q 的配置: %#v", name, set.Profiles)
	return llm.Profile{}
}

func TestLLMConfigHandlerCreatesNamedProfile(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	body := []byte(`{"name":"备用 Key","description":"备用 Anthropic 配置","provider":"anthropic","api_key":"valid-key-123","model":"claude-sonnet-4-5","timeout_ms":5000}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	profiles := store.Profiles()
	if len(profiles.Profiles) != 2 {
		t.Fatalf("profiles = %#v", profiles)
	}
	created := profileByName(t, profiles, "备用 Key")
	if created.Description != "备用 Anthropic 配置" || created.UpdatedAt.IsZero() || created.Config.Provider != llm.ProviderAnthropic {
		t.Fatalf("created profile = %#v", created)
	}
	// 新建的配置追加在末尾，不该把原有的第一条挤下去。
	if profiles.Profiles[0].Name == "备用 Key" {
		t.Fatalf("新建配置跃到了队首: %#v", profiles.Profiles)
	}
}

// TestLLMConfigHandlerAppliesProviderDefaults 验证对应功能场景。
func TestLLMConfigHandlerAppliesProviderDefaults(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
		return []llm.ModelInfo{{ID: llm.DefaultGeminiModel}}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"name":"Gemini","provider":"gemini","api_key":"valid-key-123"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	created := profileByName(t, store.Profiles(), "Gemini").Config
	if created.Provider != llm.ProviderGemini || created.Model != llm.DefaultGeminiModel || created.ImageModel != llm.DefaultImageModel(llm.ProviderGemini) {
		t.Fatalf("created = %#v", created)
	}
}

// TestLLMConfigHandlerDeleteProfile 验证对应功能场景。
func TestLLMConfigHandlerDeleteProfile(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	profiles := store.Profiles()
	profiles.Profiles = append(profiles.Profiles, llm.Profile{
		ID:   "secondary",
		Name: "备用",
		Config: llm.ProviderConfig{
			Provider: llm.ProviderAnthropic,
			APIKey:   "anthropic-key",
			Model:    "claude-sonnet-4-5",
		},
	})
	store.SaveProfiles(profiles)
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/config/delete", bytes.NewReader([]byte(`{"id":"secondary"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(store.Profiles().Profiles) != 1 {
		t.Fatalf("profiles = %#v", store.Profiles())
	}
}

// TestLLMConfigHandlerCloneProfile 验证对应功能场景。
func TestLLMConfigHandlerCloneProfile(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/config/clone", bytes.NewReader([]byte(`{"id":"`+store.Profiles().Profiles[0].ID+`"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	profiles := store.Profiles()
	if len(profiles.Profiles) != 2 {
		t.Fatalf("profiles = %#v", profiles)
	}
	// 副本追加在末尾，不再自动成为激活配置。
	cloned := profiles.Profiles[len(profiles.Profiles)-1]
	if cloned.Name == "默认配置" || cloned.Config.APIKey != "old-key" {
		t.Fatalf("cloned = %#v", cloned)
	}
	if cloned.Config.APIFormat != llm.APIFormatResponses {
		t.Fatalf("cloned APIFormat = %q, want %q", cloned.Config.APIFormat, llm.APIFormatResponses)
	}
}

// TestLLMConfigHandlerImportProfiles 验证对应功能场景。
func TestLLMConfigHandlerImportProfiles(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "old-key",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	// 旧版导出文件里还带着 active_profile_id，导入时应当直接忽略而不是报错。
	body := []byte(`{
	  "active_profile_id":"b",
	  "profiles":[
	    {"id":"a","name":"主配置","provider":"openai_compatible","api_key":"key-a","model":"gp5.5","timeout_ms":30000},
	    {"id":"b","name":"备用配置","provider":"anthropic","api_key":"key-b","model":"claude-sonnet-4-5","timeout_ms":30000}
	  ]
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config/import", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	// 导入按文件里的顺序落库，不再由 active_profile_id 决定谁排第一。
	current := store.Current()
	if current.Provider != llm.ProviderOpenAICompatible || current.APIKey != "key-a" {
		t.Fatalf("current = %#v", current)
	}
	profiles := store.Profiles()
	for _, profile := range profiles.Profiles {
		switch profile.ID {
		case "a":
			if profile.Config.APIFormat != llm.APIFormatResponses {
				t.Fatalf("imported OpenAI-compatible APIFormat = %q, want %q", profile.Config.APIFormat, llm.APIFormatResponses)
			}
		case "b":
			if profile.Config.APIFormat != "" {
				t.Fatalf("imported Anthropic APIFormat = %q, want empty", profile.Config.APIFormat)
			}
		}
	}
}

// TestLLMConfigHandlerRejectsInvalidConfig 验证对应功能场景。
func TestLLMConfigHandlerRejectsInvalidConfig(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader([]byte(`{"provider":"anthropic","model":"claude-sonnet-4-5"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// TestLLMConfigHandlerRejectsUnsupportedProvider 验证对应功能场景。
func TestLLMConfigHandlerRejectsUnsupportedProvider(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader([]byte(`{"provider":"unknown","api_key":"valid-key","model":"x"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// TestLLMConfigHandlerRejectsInvalidBaseURL 验证对应功能场景。
func TestLLMConfigHandlerRejectsInvalidBaseURL(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader([]byte(`{"provider":"openai_compatible","api_key":"valid-key","base_url":"api.example.com/v1","model":"gp5.5"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// TestLLMConfigHandlerRejectsShortAPIKey 验证对应功能场景。
func TestLLMConfigHandlerRejectsShortAPIKey(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	body := []byte(`{"provider":"anthropic","api_key":"short","model":"claude-sonnet-4-5"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// TestLLMConfigHandlerKeepsExistingAPIKeyWhenOmitted 验证对应功能场景。
func TestLLMConfigHandlerKeepsExistingAPIKeyWhenOmitted(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderAnthropic,
		APIKey:   "existing-key",
		Model:    "claude-sonnet-4-5",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	body := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","provider":"anthropic","model":"claude-opus-4-6","max_output_tokens":256}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := store.Current(); got.APIKey != "existing-key" || got.Model != "claude-opus-4-6" {
		t.Fatalf("stored config = %#v", got)
	}
}

// TestLLMConfigHandlerTestEndpoint 验证对应功能场景。
func TestLLMConfigHandlerTestEndpoint(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "test-key",
		Model:    "gpt-test",
	})

	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		if cfg.Model != "gpt-test" {
			t.Fatalf("factory config = %#v", cfg)
		}
		return fakeLLMClient{}, nil
	})
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader([]byte(`{"message":"hello"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp llm.GenerateResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if resp.Text != "ok: hello" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

// TestLLMConfigHandlerTestEndpointUsesPayloadConfig 验证对应功能场景。
func TestLLMConfigHandlerTestEndpointUsesPayloadConfig(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "saved-key",
		Model:    "saved-model",
	})
	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		if cfg.Model != "draft-model" || cfg.BaseURL != "https://draft.example/v1" {
			t.Fatalf("factory config = %#v", cfg)
		}
		if cfg.APIKey != "saved-key" {
			t.Fatalf("api key = %q", cfg.APIKey)
		}
		return fakeLLMClient{}, nil
	})
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader([]byte(`{"message":"hello","id":"`+store.Profiles().Profiles[0].ID+`","provider":"openai_compatible","base_url":"https://draft.example/v1","model":"draft-model"}`)))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestLLMConfigHandlerTestEndpointUsesImageGenerationForImageGroup(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:   llm.ProviderOpenAICompatible,
		APIKey:     "saved-key",
		Model:      "saved-text-model",
		ImageModel: "saved-image-model",
	})
	var gotRequest llm.ImageGenerateRequest
	handler := NewLLMConfigHandlerWithFactory(store, func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		if cfg.APIKey != "saved-key" || cfg.ImageModel != "selected-image-model" {
			t.Fatalf("factory config = %#v", cfg)
		}
		return fakeImageLLMClient{request: &gotRequest}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"message":"生成一只小猫","id":"` + store.Profiles().Profiles[0].ID + `","group":"image","provider":"openai_compatible","model":"selected-image-model"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if gotRequest.Prompt != "生成一只小猫" || gotRequest.Model != "selected-image-model" || gotRequest.N != 1 {
		t.Fatalf("image request = %#v", gotRequest)
	}
	var resp llm.ImageGenerateResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if resp.Model != "selected-image-model" || len(resp.Images) != 1 || resp.Images[0] != "data:image/png;base64,YWJjZA==" {
		t.Fatalf("image response = %#v", resp)
	}
}

// TestLLMConfigHandlerModelsEndpointKeepsExistingAPIKey 验证对应功能场景。
func TestLLMConfigHandlerModelsEndpointKeepsExistingAPIKey(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "existing-key",
		BaseURL:  "https://saved.example/v1",
		Model:    "old-model",
	})

	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(ctx context.Context, cfg llm.ProviderConfig) ([]llm.ModelInfo, error) {
		if cfg.APIKey != "existing-key" || cfg.BaseURL != "https://new.example/v1" || cfg.Model != "gp5.5" {
			t.Fatalf("model list config = %#v", cfg)
		}
		return []llm.ModelInfo{{ID: "gp5.5"}, {ID: "gpt-4o-mini"}}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","provider":"openai_compatible","base_url":"https://new.example/v1","model":"gp5.5"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload llmModelsPayload
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if len(payload.Models) != 2 || payload.Models[0].ID != "gp5.5" {
		t.Fatalf("models payload = %#v", payload)
	}
}

func TestLLMConfigHandlerModelsTimesOutSlowProvider(t *testing.T) {
	originalTimeout := llmModelListTimeout
	llmModelListTimeout = 50 * time.Millisecond
	t.Cleanup(func() { llmModelListTimeout = originalTimeout })

	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "existing-key",
		Model:    "saved-model",
	})
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(ctx context.Context, _ llm.ProviderConfig) ([]llm.ModelInfo, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	router := testRouter(handler)

	req := httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader([]byte(`{"provider":"openai_compatible","model":"saved-model"}`)))
	rec := httptest.NewRecorder()
	started := time.Now()
	router.ServeHTTP(rec, req)
	if rec.Code != statusUpstreamFailed {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("model list timeout took %s", elapsed)
	}
}

func TestLLMConfigHandlerNewDraftDoesNotReuseActiveAPIKey(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "active-secret-key",
		BaseURL:  "https://saved.example/v1",
		Model:    "saved-model",
	})
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(ctx context.Context, cfg llm.ProviderConfig) ([]llm.ModelInfo, error) {
		if cfg.APIKey != "" {
			t.Fatalf("new draft reused active api key: %q", cfg.APIKey)
		}
		return nil, llm.ErrMissingAPIKey
	})
	router := testRouter(handler)

	body := []byte(`{"provider":"openai_compatible","base_url":"https://new.example/v1","model":""}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != statusUpstreamFailed {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestLLMConfigHandlerSaveResolvesEmptyModelFromList(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "existing-key",
		BaseURL:  "https://saved.example/v1",
		Model:    "old-model",
	})
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(ctx context.Context, cfg llm.ProviderConfig) ([]llm.ModelInfo, error) {
		if cfg.APIKey != "new-api-key" || cfg.BaseURL != "https://new.example/v1" {
			t.Fatalf("model list config = %#v", cfg)
		}
		return []llm.ModelInfo{{ID: "auto-model"}, {ID: "other-model"}}, nil
	})
	router := testRouter(handler)

	body := []byte(`{"provider":"openai_compatible","api_style":"chat_completions","api_key":"new-api-key","base_url":"https://new.example/v1","model":""}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	set := store.Profiles()
	saved := set.Profiles[len(set.Profiles)-1].Config
	if saved.Model != "auto-model" || len(saved.Models) != 2 || saved.Models[1].ID != "other-model" {
		t.Fatalf("saved config = %#v, want auto-model and complete model list", saved)
	}
}

func TestLLMConfigHandlerLegacySavePreservesModels(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "existing-key",
		BaseURL:  "https://saved.example/v1",
		Models:   []llm.ModelInfo{{ID: "model-a"}, {ID: "model-b"}},
		Model:    "model-a",
	})
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	body := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","provider":"openai_compatible","base_url":"https://saved.example/v1","model":"model-b"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	current := store.Current()
	if current.Model != "model-b" || len(current.Models) != 2 {
		t.Fatalf("saved config = %#v", current)
	}
}

type fakeLLMClient struct{}

// Generate 调用当前模型 provider 生成回复。
func (fakeLLMClient) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return &llm.GenerateResponse{
		Provider: llm.ProviderOpenAICompatible,
		Model:    req.Model,
		Text:     "ok: " + req.Messages[0].Content,
	}, nil
}

type fakeImageLLMClient struct {
	request *llm.ImageGenerateRequest
}

func (fakeImageLLMClient) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return nil, fmt.Errorf("text generation should not be called for an image test")
}

func (client fakeImageLLMClient) GenerateImage(_ context.Context, req llm.ImageGenerateRequest) (*llm.ImageGenerateResponse, error) {
	if client.request != nil {
		*client.request = req
	}
	return &llm.ImageGenerateResponse{
		Provider: llm.ProviderOpenAICompatible,
		Model:    req.Model,
		Images:   []string{"data:image/png;base64,YWJjZA=="},
	}, nil
}

// testRouter 封装当前模块的 testRouter 逻辑。
func testRouter(handler *LLMConfigHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler.Register(router)
	return router
}

// 「模型默认填了 400k」的由来：WithDefaults 把推断出来的窗口写进配置对象，回显
// 时就长得像用户自己填的；用户随手一保存，这个猜测就变成了真正的设置。
// 现在窗口只认手填，回显也必须只报用户填过的值。
func TestLLMPayloadReportsOverridesSeparatelyFromEffectiveWindow(t *testing.T) {
	payload := payloadFromConfig(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "sk-test",
		Model:    "claude-sonnet-4-5",
	})
	if payload.ContextWindowTokens != nil || payload.MaxContextTokens != nil {
		t.Fatalf("没填过的值不该回显成用户设置: %v/%v", payload.ContextWindowTokens, payload.MaxContextTokens)
	}
	if payload.EffectiveContextWindowTokens != llm.DefaultContextWindowTokens {
		t.Fatalf("effective = %d", payload.EffectiveContextWindowTokens)
	}
	if payload.ContextWindowSource != llm.ContextWindowSourceFallback {
		t.Fatalf("source = %q", payload.ContextWindowSource)
	}

	// 模型清单里的窗口只当参考值展示，不参与计算，也不因为换模型而变。
	withList := llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible,
		APIKey:   "sk-test",
		Model:    "house-model",
		Models: []llm.ModelInfo{
			{ID: "house-model", ContextWindowTokens: 65536},
			{ID: "house-model-mini", ContextWindowTokens: 8192},
		},
	}
	listed := payloadFromConfig(withList)
	if listed.EffectiveContextWindowTokens != llm.DefaultContextWindowTokens {
		t.Fatalf("清单窗口混进了生效值: %d", listed.EffectiveContextWindowTokens)
	}
	if listed.CatalogContextWindowTokens != 65536 {
		t.Fatalf("参考值 = %d", listed.CatalogContextWindowTokens)
	}

	// 用户填过的值原样回显，并标明来源是用户。
	explicit := payloadFromConfig(llm.ProviderConfig{
		Provider:            llm.ProviderOpenAICompatible,
		APIKey:              "sk-test",
		Model:               "claude-sonnet-4-5",
		ContextWindowTokens: 32768,
	})
	if explicit.ContextWindowTokens == nil || *explicit.ContextWindowTokens != 32768 {
		t.Fatalf("override = %v", explicit.ContextWindowTokens)
	}
	if explicit.ContextWindowSource != llm.ContextWindowSourceUser {
		t.Fatalf("source = %q", explicit.ContextWindowSource)
	}
}

// 清空输入框要能真的清掉。以前 payload 是 int64，「清空」和「没提交这个字段」都
// 是 0，于是填过的窗口再也删不掉。
func TestLLMPayloadDistinguishesClearedFromUnsubmitted(t *testing.T) {
	existing := llm.ProviderConfig{
		Provider:            llm.ProviderOpenAICompatible,
		APIKey:              "sk-test",
		Model:               "claude-sonnet-4-5",
		ContextWindowTokens: 32768,
		MaxContextTokens:    16384,
	}
	cleared := llmConfigPayload{Provider: llm.ProviderOpenAICompatible, Model: "claude-sonnet-4-5"}
	zero := int64(0)
	cleared.ContextWindowTokens = &zero
	cleared.MaxContextTokens = &zero
	merged := mergeUnsubmittedLLMConfig(cleared, configFromPayload(cleared), existing)
	if merged.ContextWindowTokens != 0 || merged.MaxContextTokens != 0 {
		t.Fatalf("清空没生效: %d/%d", merged.ContextWindowTokens, merged.MaxContextTokens)
	}

	untouched := llmConfigPayload{Provider: llm.ProviderOpenAICompatible, Model: "claude-sonnet-4-5"}
	kept := mergeUnsubmittedLLMConfig(untouched, configFromPayload(untouched), existing)
	if kept.ContextWindowTokens != 32768 || kept.MaxContextTokens != 16384 {
		t.Fatalf("没提交的字段应当保留旧值: %d/%d", kept.ContextWindowTokens, kept.MaxContextTokens)
	}
}

func TestProviderSaveDropsReasoningEffort(t *testing.T) {
	existing := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "deepseek-v4-flash", ReasoningEffort: "none"}
	payload := llmConfigPayload{Provider: llm.ProviderOpenAICompatible, Model: "deepseek-v4-flash"}
	if got := mergeUnsubmittedLLMConfig(payload, configFromPayload(payload), existing).ReasoningEffort; got != "" {
		t.Fatalf("提供商不再保存思考强度, got %q", got)
	}
}

type stubBotProfileSource struct {
	set assistant.ProfileSet
}

func (s stubBotProfileSource) Profiles() assistant.ProfileSet { return s.set }

// 窗口是配置级的，所以这一页只报一个数；但要说清楚这套配置正被谁的哪个用途、
// 按哪个模型使用——改它会一起影响它们。
func TestLLMPayloadListsModelRoleBindings(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "sk-test", Model: "big-model"})
	if err := store.SaveProfiles(llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "main", Name: "主配置", Group: "default", Config: llm.ProviderConfig{
				Provider: llm.ProviderOpenAICompatible, APIKey: "sk-test", Model: "big-model",
				Models: []llm.ModelInfo{
					{ID: "big-model", ContextWindowTokens: 400000},
					{ID: "small-model", ContextWindowTokens: 32000},
				},
			}},
			{ID: "vision", Name: "视觉配置", Group: "vision", Config: llm.ProviderConfig{
				Provider: llm.ProviderOpenAICompatible, APIKey: "sk-test", Model: "see-model",
				Models: []llm.ModelInfo{{ID: "see-model", ContextWindowTokens: 128000}},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	handler := NewLLMConfigHandler(store)
	handler.SetBotProfileSource(stubBotProfileSource{set: assistant.ProfileSet{
		Profiles: []assistant.BotConfig{{
			ID: "bot-1", Name: "Diana",
			ModelRoles: map[string]assistant.ModelRole{
				// 对话按配置直接绑定，而且选的不是这套配置的默认模型。
				"chat": {ProfileID: "main", Model: "small-model"},
				// 视觉理解按分组绑定。
				"vision": {Group: "vision", Model: "see-model"},
				// 语音合成不选模型也算在用：不少语音接口没有模型这一说。
				"tts": {ProfileID: "main"},
			},
		}},
	}})

	payload := handler.profileSetPayload(handler.store.Profiles())
	main := payload.Profiles[0]
	if main.ID != "main" {
		t.Fatalf("unexpected profile order: %+v", payload.Profiles)
	}
	// 没手填过窗口，生效值就是兜底常量；清单里的 400000 只作参考值。
	if main.EffectiveContextWindowTokens != llm.DefaultContextWindowTokens {
		t.Fatalf("effective window = %d", main.EffectiveContextWindowTokens)
	}
	if main.CatalogContextWindowTokens != 400000 {
		t.Fatalf("catalog reference = %d", main.CatalogContextWindowTokens)
	}
	if len(main.RoleBindings) != 2 {
		t.Fatalf("role bindings = %+v", main.RoleBindings)
	}
	if tts := main.RoleBindings[1]; tts.Role != "tts" || tts.RoleLabel != "语音合成" || tts.Model != "" {
		t.Fatalf("tts binding = %+v", tts)
	}
	binding := main.RoleBindings[0]
	if binding.Role != "chat" || binding.RoleLabel != "对话" || binding.BotName != "Diana" {
		t.Fatalf("binding = %+v", binding)
	}
	// 报的是这个用途实际绑定的模型，不是配置的默认模型。
	if binding.Model != "small-model" {
		t.Fatalf("binding = %+v", binding)
	}

	vision := payload.Profiles[1]
	if len(vision.RoleBindings) != 1 || vision.RoleBindings[0].Role != "vision" {
		t.Fatalf("group binding = %+v", vision.RoleBindings)
	}
	if vision.RoleBindings[0].Model != "see-model" {
		t.Fatalf("group binding = %+v", vision.RoleBindings[0])
	}
}

// 没有注入机器人配置集时不编造引用关系。
func TestLLMPayloadWithoutBotSourceHasNoBindings(t *testing.T) {
	handler := NewLLMConfigHandler(NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "sk-test", Model: "big-model",
	}))
	payload := handler.profileSetPayload(handler.store.Profiles())
	if len(payload.Profiles[0].RoleBindings) != 0 {
		t.Fatalf("bindings = %+v", payload.Profiles[0].RoleBindings)
	}
}

// 输出上限没有输入框，界面要如实说明默认模型实际发多少、这个数从哪来。
func TestLLMPayloadReportsEffectiveMaxOutputTokens(t *testing.T) {
	for _, item := range []struct {
		name       string
		cfg        llm.ProviderConfig
		want       int64
		wantSource llm.MaxOutputTokensSource
	}{
		{"Gemini 没填就不发", llm.ProviderConfig{Provider: llm.ProviderGemini, APIKey: "k", Model: "house-gemini-low"}, 0, llm.MaxOutputTokensSourceProvider},
		{"Anthropic 必填，按封顶", llm.ProviderConfig{Provider: llm.ProviderAnthropic, APIKey: "k", Model: "relay-claude"}, llm.DefaultOutputTokenCeiling, llm.MaxOutputTokensSourceDefault},
		{"Responses 不发", llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "k", Model: "gpt-5.5"}, 0, llm.MaxOutputTokensSourceProvider},
		{"用户填的值", llm.ProviderConfig{Provider: llm.ProviderGemini, APIKey: "k", Model: "gemini-3.8-flash-low", MaxOutputTokens: 4096}, 4096, llm.MaxOutputTokensSourceUser},
	} {
		t.Run(item.name, func(t *testing.T) {
			payload := payloadFromConfig(item.cfg)
			if payload.EffectiveMaxOutputTokens != item.want || payload.MaxOutputTokensSource != item.wantSource {
				t.Fatalf("effective = %d, %q; want %d, %q", payload.EffectiveMaxOutputTokens, payload.MaxOutputTokensSource, item.want, item.wantSource)
			}
		})
	}
}

// 输出上限没提交就保留旧值，提交 0 才是改回「按模型上限」。以前它是普通整数，
// 界面一保存就把通过 API 设过的值清成 0。
func TestLLMConfigHandlerMaxOutputTokensOmittedKeepsValue(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:        llm.ProviderAnthropic,
		APIKey:          "existing-key",
		Model:           "claude-sonnet-4-5",
		MaxOutputTokens: 4096,
	})
	router := testRouter(NewLLMConfigHandler(store))
	id := store.Profiles().Profiles[0].ID
	post := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader([]byte(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}
	post(`{"id":"` + id + `","provider":"anthropic","model":"claude-sonnet-4-5"}`)
	if got := store.Current().MaxOutputTokens; got != 4096 {
		t.Fatalf("omitted field changed the stored limit to %d", got)
	}
	post(`{"id":"` + id + `","provider":"anthropic","model":"claude-sonnet-4-5","max_output_tokens":0}`)
	if got := store.Current().MaxOutputTokens; got != 0 {
		t.Fatalf("explicit 0 kept the stored limit %d", got)
	}
}

func TestLLMConfigSaveKeepsDisabledModelsAndChoosesEnabledDefault(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "existing-key", BaseURL: "https://saved.example/v1", Model: "off"})
	router := testRouter(NewLLMConfigHandler(store))
	body := []byte(`{"id":"` + store.Profiles().Profiles[0].ID + `","provider":"openai_compatible","base_url":"https://saved.example/v1","models":[{"id":"off","disabled":true},{"id":"on"}]}`)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	saved := store.Current()
	if saved.Model != "on" || len(saved.Models) != 2 || !saved.Models[0].Disabled {
		t.Fatalf("saved config=%+v", saved)
	}
	if !payloadFromConfig(saved).Models[0].Disabled {
		t.Fatal("disabled flag lost in response")
	}
}

func TestLLMConfigDecoratesSavedReasoningCapabilities(t *testing.T) {
	cfg := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, BaseURL: "https://private.example/v1", Model: "gpt-6.1-sol", ReasoningEffort: "none", Models: []llm.ModelInfo{{ID: "gpt-6.1-sol"}}}
	payload := payloadFromConfig(cfg)
	if len(payload.Models) != 1 || len(payload.Models[0].ReasoningEfforts) == 0 || payload.Models[0].ReasoningEfforts[0] != "low" {
		t.Fatalf("missing reasoning metadata: %+v", payload.Models)
	}
	if cfg.Models[0].ReasoningEfforts != nil || cfg.ReasoningEffort != "none" {
		t.Fatal("read mutated saved config")
	}
}

func TestLLMSpeechParamsRoundTripAndPartialUpdates(t *testing.T) {
	existing := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "breeze-tts-2", SpeechParams: map[string]map[string]string{
		"tts": {"api": "breeze", "voice": "voc_test", "language": "zh"}, "stt": {},
	}}
	payload := payloadFromConfig(existing)
	roundTrip := configFromPayload(payload)
	if roundTrip.SpeechParams["tts"]["voice"] != "voc_test" {
		t.Fatalf("lost speech params: %#v", roundTrip.SpeechParams)
	}
	// 空服务对象必须落库，表示使用提供商默认值，而不是重新继承旧机器人参数。
	data, err := json.Marshal(roundTrip)
	if err != nil {
		t.Fatal(err)
	}
	var restored llm.ProviderConfig
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if _, ok := restored.SpeechParams["stt"]; !ok {
		t.Fatal("empty configured STT lost after serialization")
	}
	untouched := llmConfigPayload{Provider: existing.Provider, Model: existing.Model}
	kept := mergeUnsubmittedLLMConfig(untouched, configFromPayload(untouched), existing)
	if kept.SpeechParams["tts"]["voice"] != "voc_test" {
		t.Fatal("old client erased speech settings")
	}
	cleared := untouched
	cleared.SpeechParams = map[string]map[string]string{}
	got := mergeUnsubmittedLLMConfig(cleared, configFromPayload(cleared), existing)
	if len(got.SpeechParams) != 0 {
		t.Fatal("explicit clear was ignored")
	}
	roundTrip.SpeechParams["tts"]["voice"] = "changed"
	if existing.SpeechParams["tts"]["voice"] != "voc_test" {
		t.Fatal("editing config mutated stored speech params")
	}
}

func TestLLMConfigHandlerPreservesSecretsWhenSwitchingOpenAIProtocol(t *testing.T) {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:  llm.ProviderOpenAICompatible,
		APIFormat: llm.APIFormatResponses,
		APIKey:    "saved-openai-key",
		BaseURL:   "https://relay.example/v1",
		Model:     "k3",
		Models:    []llm.ModelInfo{{ID: "k3"}},
		Headers:   map[string]string{"X-Relay": "keep-me"},
	})
	id := store.Profiles().Profiles[0].ID
	handler := NewLLMConfigHandler(store)
	router := testRouter(handler)

	// Switch legacy openai_compatible(responses) -> explicit openai_chat without resending api_key.
	body := []byte(`{"id":"` + id + `","provider":"openai_chat","base_url":"https://relay.example/v1","model":"k3"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("switch to openai_chat status = %d, body = %s", rec.Code, rec.Body.String())
	}
	saved := store.Current()
	if saved.Provider != llm.ProviderOpenAIChat || saved.APIFormat != llm.APIFormatChatCompletions {
		t.Fatalf("saved provider/format = %q/%q, want openai_chat/chat_completions", saved.Provider, saved.APIFormat)
	}
	if saved.APIKey != "saved-openai-key" || saved.Headers["X-Relay"] != "keep-me" || len(saved.Models) != 1 {
		t.Fatalf("expected api_key, headers, and models preserved on protocol switch, got %#v", saved)
	}

	// Switch openai_chat -> openai_responses without resending api_key.
	body2 := []byte(`{"id":"` + id + `","provider":"openai_responses","base_url":"https://relay.example/v1","model":"k3"}`)
	req2 := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader(body2))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("switch to openai_responses status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	saved2 := store.Current()
	if saved2.Provider != llm.ProviderOpenAIResponses || saved2.APIFormat != llm.APIFormatResponses {
		t.Fatalf("saved2 provider/format = %q/%q, want openai_responses/responses", saved2.Provider, saved2.APIFormat)
	}
	if saved2.APIKey != "saved-openai-key" {
		t.Fatalf("expected api_key preserved on switch back to openai_responses, got %q", saved2.APIKey)
	}
}
