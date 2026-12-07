// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/genai"
)

const responsesCompletedSSE = "event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"

// captureOpenAIRequest 发一次请求（流式或非流式），返回上游收到的请求体。
func captureOpenAIRequest(t *testing.T, cfg ProviderConfig, req GenerateRequest, stream bool) map[string]any {
	t.Helper()
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, "/responses") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(responsesCompletedSSE))
			return
		}
		if stream {
			writeChatEvents(w, `{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	cfg.APIKey, cfg.BaseURL = "key", server.URL
	client := newOpenAICompatibleClient(cfg, server.Client())
	if req.Messages == nil {
		req.Messages = []Message{{Role: RoleUser, Content: "hi"}}
	}
	if stream {
		events, err := client.Stream(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		for event := range events {
			if event.Type == ChatEventError {
				t.Fatal(event.Error)
			}
		}
	} else if _, err := client.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	return body
}

func jsonOf(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// 手动选了发送方式的模型按它发，不再按模型名猜；每档自定义 JSON 逐层合并，
// null 删掉键。流式和非流式走同一套。
func TestModelReasoningModeChatCompletions(t *testing.T) {
	cases := []struct {
		name   string
		model  ModelInfo
		effort string
		want   map[string]string // 顶层键 → 期望的 JSON，"absent" 表示不该出现
	}{
		{
			name:   "thinking type enabled",
			model:  ModelInfo{ID: "glm-5", ReasoningMode: ReasoningModeThinkingType},
			effort: "high",
			want:   map[string]string{"thinking": `{"type":"enabled"}`, "reasoning_effort": "absent"},
		},
		{
			name:   "thinking type none disables",
			model:  ModelInfo{ID: "glm-5", ReasoningMode: ReasoningModeThinkingType},
			effort: "none",
			want:   map[string]string{"thinking": `{"type":"disabled"}`, "reasoning_effort": "absent"},
		},
		{
			name:   "enable thinking with per-effort budget",
			model:  ModelInfo{ID: "qwen3", ReasoningMode: ReasoningModeEnableThinking, ReasoningParams: map[string]json.RawMessage{"low": json.RawMessage(`{"thinking_budget":1024}`)}},
			effort: "low",
			want:   map[string]string{"enable_thinking": "true", "thinking_budget": "1024", "reasoning_effort": "absent"},
		},
		{
			name:   "deepseek name no longer overrides explicit mode",
			model:  ModelInfo{ID: "deepseek-v4", ReasoningMode: ReasoningModeEffort},
			effort: "medium",
			want:   map[string]string{"reasoning_effort": `"medium"`, "thinking": "absent"},
		},
		{
			name:   "custom json merges into thinking and deletes with null",
			model:  ModelInfo{ID: "kimi", ReasoningMode: ReasoningModeThinkingType, ReasoningParams: map[string]json.RawMessage{"max": json.RawMessage(`{"thinking":{"budget_tokens":32000},"temperature":null}`)}},
			effort: "max",
			want:   map[string]string{"thinking": `{"budget_tokens":32000,"type":"enabled"}`, "temperature": "absent"},
		},
		{
			name:   "custom only sends just the json",
			model:  ModelInfo{ID: "gw", ReasoningMode: ReasoningModeCustomOnly, ReasoningParams: map[string]json.RawMessage{"high": json.RawMessage(`{"extra_body":{"reasoning":true}}`)}},
			effort: "high",
			want:   map[string]string{"extra_body": `{"reasoning":true}`, "reasoning_effort": "absent", "thinking": "absent"},
		},
		{
			name:   "auto keeps deepseek folding",
			model:  ModelInfo{ID: "deepseek-v4"},
			effort: "medium",
			want:   map[string]string{"reasoning_effort": `"high"`, "thinking": `{"type":"enabled"}`},
		},
		{
			name:   "no effort sends no custom json",
			model:  ModelInfo{ID: "qwen3", ReasoningMode: ReasoningModeEnableThinking, ReasoningParams: map[string]json.RawMessage{"low": json.RawMessage(`{"thinking_budget":1024}`)}},
			effort: "",
			want:   map[string]string{"enable_thinking": "absent", "thinking_budget": "absent"},
		},
	}
	temperature := 0.7
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				cfg := ProviderConfig{Provider: ProviderOpenAIChat, Model: tc.model.ID, Models: []ModelInfo{tc.model}, ReasoningEffort: tc.effort, Temperature: &temperature}
				body := captureOpenAIRequest(t, cfg, GenerateRequest{}, stream)
				for key, want := range tc.want {
					value, ok := body[key]
					if want == "absent" {
						if ok {
							t.Fatalf("%s = %s, want absent (body %s)", key, jsonOf(value), jsonOf(body))
						}
						continue
					}
					if got := jsonOf(value); got != want {
						t.Fatalf("%s = %s, want %s (body %s)", key, got, want, jsonOf(body))
					}
				}
			})
		}
	}
}

// Responses 协议按 reasoning.effort 发，自定义 JSON 和它逐层合并而不是整个覆盖。
func TestModelReasoningModeResponses(t *testing.T) {
	model := ModelInfo{ID: "gpt-x", ReasoningMode: ReasoningModeEffort, ReasoningParams: map[string]json.RawMessage{"high": json.RawMessage(`{"reasoning":{"summary":"auto"}}`)}}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			cfg := ProviderConfig{Provider: ProviderOpenAIResponses, Model: model.ID, Models: []ModelInfo{model}, ReasoningEffort: "high"}
			body := captureOpenAIRequest(t, cfg, GenerateRequest{}, stream)
			if got := jsonOf(body["reasoning"]); got != `{"effort":"high","summary":"auto"}` {
				t.Fatalf("reasoning = %s", got)
			}
		})
	}
}

// 选了上游不认的字段被 400 拒时，和自动方式一样摘掉思考参数重发。
func TestModelReasoningCustomFieldBacksOff(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		if _, ok := body["enable_thinking"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown field enable_thinking"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	model := ModelInfo{ID: "backoff-model", ReasoningMode: ReasoningModeEnableThinking}
	client := newOpenAICompatibleClient(ProviderConfig{Provider: ProviderOpenAIChat, APIKey: "key", BaseURL: server.URL, Model: model.ID, Models: []ModelInfo{model}, ReasoningEffort: "high"}, server.Client())
	if _, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	if _, ok := bodies[1]["enable_thinking"]; ok {
		t.Fatalf("retry still sends enable_thinking: %s", jsonOf(bodies[1]))
	}
}

// Anthropic 上显式选的方式盖过按模型名认代，自定义 JSON 叠在上面。
func TestModelReasoningModeAnthropic(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"relay","content":[{"type":"text","text":"好"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer server.Close()
	// relay-claude 认不出代，自动时会走 adaptive；这里手动指定预算式思考。
	model := ModelInfo{ID: "relay-claude", ReasoningMode: ReasoningModeAnthropicBudget, MaxOutputTokensOverride: 40000, ReasoningParams: map[string]json.RawMessage{"high": json.RawMessage(`{"metadata":{"user_id":"u1"}}`)}}
	client := newAnthropicClient(ProviderConfig{Provider: ProviderAnthropic, APIKey: "test", BaseURL: server.URL, Model: model.ID, Models: []ModelInfo{model}, ReasoningEffort: "high"}, server.Client())
	if _, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if got := jsonOf(body["thinking"]); got != `{"budget_tokens":16384,"type":"enabled"}` {
		t.Fatalf("thinking = %s", got)
	}
	if _, ok := body["output_config"]; ok {
		t.Fatalf("budget mode should not send output_config: %s", jsonOf(body))
	}
	if got := jsonOf(body["metadata"]); got != `{"user_id":"u1"}` {
		t.Fatalf("metadata = %s", got)
	}
	if got := body["max_tokens"]; got != float64(40000) {
		t.Fatalf("max_tokens = %v, want the model override 40000", got)
	}
}

// Gemini 只有自动和「只发自定义 JSON」两种；自定义字段走 ExtraBody，退避时一并去掉。
func TestModelReasoningGeminiExtraBody(t *testing.T) {
	model := ModelInfo{ID: "gemini-3-flash", ReasoningMode: ReasoningModeCustomOnly, ReasoningParams: map[string]json.RawMessage{"low": json.RawMessage(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":256}}}`)}}
	client := &geminiClient{cfg: ProviderConfig{Provider: ProviderGemini, Model: model.ID, Models: []ModelInfo{model}}}
	config := &genai.GenerateContentConfig{}
	client.applyReasoning(config, GenerateRequest{Model: model.ID, ReasoningEffort: "low"})
	if config.ThinkingConfig != nil {
		t.Fatalf("custom only should not send thinkingConfig: %+v", config.ThinkingConfig)
	}
	if config.HTTPOptions == nil || jsonOf(config.HTTPOptions.ExtraBody) != `{"generationConfig":{"thinkingConfig":{"thinkingBudget":256}}}` {
		t.Fatalf("extra body = %+v", config.HTTPOptions)
	}
	if !geminiHasReasoning(config) {
		t.Fatal("custom body should count as reasoning for back-off")
	}
	stripGeminiReasoning(config)
	if geminiHasReasoning(config) {
		t.Fatal("strip should drop custom body")
	}
}

// 手动选的档位对所有协议生效，档位按最近的更高档收口。
func TestModelReasoningEffortsOverrideClamps(t *testing.T) {
	cfg := ProviderConfig{Provider: ProviderAnthropic, Models: []ModelInfo{{ID: "claude-x", ReasoningEffortsOverride: []string{"high", "none", "low"}}}}.WithDefaults()
	if got := cfg.SupportedReasoningEfforts("claude-x"); jsonOf(got) != `["none","low","high"]` {
		t.Fatalf("supported = %v", got)
	}
	if got := cfg.ResolveReasoningEffort("claude-x", "medium"); got != "high" {
		t.Fatalf("medium resolves to %q, want high", got)
	}
	if got := cfg.ResolveReasoningEffort("claude-other", "medium"); got != "medium" {
		t.Fatalf("other model resolves to %q, want untouched", got)
	}
}

// 单个模型的最大输出优先于提供商统一设置；最大输入只收紧这一个模型的预算。
func TestModelTokenOverrides(t *testing.T) {
	cfg := ProviderConfig{Provider: ProviderOpenAIChat, Model: "small-input", MaxOutputTokens: 4000, Models: []ModelInfo{{ID: "small-input", MaxInputTokensOverride: 2048, MaxOutputTokensOverride: 9000}}}
	if limit, source := cfg.ResolveMaxOutputTokens("small-input"); limit != 9000 || source != MaxOutputTokensSourceUser {
		t.Fatalf("model limit = %d (%s)", limit, source)
	}
	if limit, _ := cfg.ResolveMaxOutputTokens("other"); limit != 4000 {
		t.Fatalf("other model limit = %d, want provider 4000", limit)
	}
	if got := (GenerateRequest{Model: "small-input"}).withDefaults(cfg).MaxOutputTokens; got != 9000 {
		t.Fatalf("request max output = %d", got)
	}
	long := GenerateRequest{Model: "small-input", MaxOutputTokens: 100, Messages: []Message{
		{Role: RoleUser, Content: strings.Repeat("旧消息", 3000)},
		{Role: RoleAssistant, Content: "好"},
		{Role: RoleUser, Content: "现在的问题"},
	}}
	fitted := applyContextBudget(long, cfg)
	if estimated := estimateMessagesTokens(fitted.Messages); estimated > 2048 {
		t.Fatalf("input after budget = %d tokens, want <= 2048", estimated)
	}
	cfg.Model = "other"
	if kept := applyContextBudget(GenerateRequest{Model: "other", Messages: long.Messages}, cfg); len(kept.Messages) != 3 || estimateMessagesTokens(kept.Messages) <= 2048 {
		t.Fatalf("other model should keep its full budget")
	}
}

func TestValidateModelOverrides(t *testing.T) {
	base := ProviderConfig{Provider: ProviderOpenAIChat, APIKey: "key", Model: "m"}
	for _, tc := range []struct {
		name  string
		model ModelInfo
		want  string
	}{
		{name: "unknown mode", model: ModelInfo{ID: "m", ReasoningMode: "magic"}, want: "reasoning_mode"},
		{name: "params not object", model: ModelInfo{ID: "m", ReasoningParams: map[string]json.RawMessage{"high": json.RawMessage(`[1]`)}}, want: "JSON object"},
		{name: "params unknown effort", model: ModelInfo{ID: "m", ReasoningParams: map[string]json.RawMessage{"turbo": json.RawMessage(`{"a":1}`)}}, want: "unsupported effort"},
		{name: "output fills window", model: ModelInfo{ID: "m", ContextWindowOverride: 8000, MaxOutputTokensOverride: 8000}, want: "smaller than"},
		{name: "input over window", model: ModelInfo{ID: "m", ContextWindowOverride: 8000, MaxInputTokensOverride: 9000}, want: "cannot exceed"},
		{name: "valid", model: ModelInfo{ID: "m", ReasoningMode: ReasoningModeThinkingType, ReasoningEffortsOverride: []string{"none", "high"}, ReasoningParams: map[string]json.RawMessage{"High": json.RawMessage(` {"x":1} `)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.Models = []ModelInfo{tc.model}
			err := cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

// 自定义 JSON 的键里带点号等 sjson 特殊字符时要转义，不能被拆成嵌套路径。
func TestApplyJSONPatchEscapesKeys(t *testing.T) {
	body, err := applyJSONPatch([]byte(`{"a":{"keep":1}}`), map[string]any{"x.y": 1, "a": map[string]any{"b": "c"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"a":{"keep":1,"b":"c"},"x.y":1}` {
		t.Fatalf("body = %s", body)
	}
}
