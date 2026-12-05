// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiDecisionsContract(t *testing.T) {
	spec := typeSafeTestSpec()
	spec.Questions = append(spec.Questions, DecisionQuestion{
		Key:          "route",
		Kind:         DecisionChoice,
		Instructions: "选择路由",
		Options:      []DecisionOption{{Value: "reply", Description: "回复"}, {Value: "skip"}},
		Path:         "route",
	})
	inlinePNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png-bytes"))
	audioB64 := base64.StdEncoding.EncodeToString([]byte("wav-bytes"))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/decisions" || r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("unexpected request %s key=%q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		var payload struct {
			Model     string                            `json:"model"`
			Input     []map[string]any                  `json:"input"`
			Questions map[string]geminiDecisionQuestion `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Model != "gemini-decision-1" {
			t.Errorf("model = %q", payload.Model)
		}
		encoded, _ := json.Marshal(payload.Input)
		if !strings.Contains(string(encoded), "本轮回应提问") || !strings.Contains(string(encoded), `"type":"image"`) || !strings.Contains(string(encoded), `"resolution":"low"`) || !strings.Contains(string(encoded), `"type":"audio"`) {
			t.Errorf("lost evidence: %s", encoded)
		}
		if len(payload.Questions) != 3 {
			t.Fatalf("questions = %+v", payload.Questions)
		}
		rel := payload.Questions["relevance"]
		if rel.Type != "noul" {
			t.Errorf("relevance = %+v", rel)
		}
		relCrit, _ := rel.Criteria.(map[string]any)
		if relCrit["true_description"] == "" || relCrit["false_description"] == "" {
			t.Errorf("noul criteria = %+v", rel.Criteria)
		}
		routeCrit, _ := payload.Questions["route"].Criteria.(map[string]any)
		if routeCrit["reply"] != "回复" || routeCrit["skip"] != "" {
			t.Errorf("choice criteria = %+v", payload.Questions["route"].Criteria)
		}
		io.WriteString(w, `{"answers":{"route":{"type":"choice","choice":"reply","confidence":0.82},"chat_in":{"type":"score","score":1,"confidence":0.75},"relevance":{"type":"noul","noul":0.93,"confidence":0.93}},"usage":{"total_input_tokens":420,"total_output_tokens":0,"total_tokens":420}}`)
	}))
	defer server.Close()

	for _, suffix := range []string{"", "/v1beta", "/v1beta/decisions"} {
		client, err := NewClient(ProviderConfig{Provider: ProviderGeminiDecisions, APIKey: "key", BaseURL: server.URL + suffix}, WithHTTPClient(server.Client()))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Generate(context.Background(), GenerateRequest{
			Decision: spec,
			Messages: []Message{
				{Role: RoleSystem, Content: "本轮回应提问"},
				{Role: RoleUser, Parts: []ContentPart{
					{Type: ContentPartText, Text: "diana 看看"},
					{Type: ContentPartImageURL, ImageURL: inlinePNG, Detail: "low"},
					{Type: ContentPartInputAudio, AudioData: audioB64, AudioFormat: "wav"},
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Provider != ProviderGeminiDecisions || resp.Model != "gemini-decision-1" || resp.Usage.InputTokens != 420 || resp.Usage.TotalTokens != 420 {
			t.Fatalf("bad result metadata: %+v", resp)
		}
		if !strings.Contains(resp.Text, `"score":0.5`) || !strings.Contains(resp.Text, `"directed":true`) || !strings.Contains(resp.Text, `"route":"reply"`) {
			t.Fatalf("bad rendered text: %s", resp.Text)
		}
	}
}

func TestGeminiDecisionsRejectsInvalidAndBlockedResponses(t *testing.T) {
	for _, body := range []string{
		`{"answers":{}}`,
		`{"answers":{"relevance":{"type":"noul"}}}`,
		`{"answers":{"relevance":{"type":"noul","noul":1.5,"confidence":0.9}}}`,
		`{"answers":{"relevance":{"type":"choice","choice":"yes","confidence":0.9}}}`,
		`{"answers":{"other":{"type":"noul","noul":0.9,"confidence":0.9}}}`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, body)
			}))
			defer server.Close()
			client := newGeminiDecisionsClient(ProviderConfig{APIKey: "key", BaseURL: server.URL}, server.Client())
			if _, err := client.Generate(context.Background(), GenerateRequest{Decision: typeSafeTestSpec(), Messages: []Message{{Role: RoleUser, Content: "hi"}}}); err == nil {
				t.Fatalf("accepted invalid response %s", body)
			}
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"prompt_feedback":{"block_reason":"safety","block_reason_message":"blocked"}}`)
	}))
	defer server.Close()
	client := newGeminiDecisionsClient(ProviderConfig{APIKey: "key", BaseURL: server.URL}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Decision: typeSafeTestSpec(), Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	var blocked *ContentBlockedError
	if !errors.As(err, &blocked) || blocked.Provider != ProviderGeminiDecisions || blocked.Reason != "safety" {
		t.Fatalf("expected ContentBlockedError, got %v", err)
	}
}

func TestGeminiDecisionsErrors(t *testing.T) {
	client := newGeminiDecisionsClient(ProviderConfig{}, nil)
	if _, err := client.Generate(context.Background(), GenerateRequest{}); !errors.Is(err, ErrDecisionRequired) {
		t.Fatal(err)
	}
	if _, err := client.Generate(context.Background(), GenerateRequest{Decision: typeSafeTestSpec(), Tools: []ToolDefinition{{Name: "search"}}}); !errors.Is(err, ErrDecisionRequired) {
		t.Fatal(err)
	}
	if _, err := client.Generate(context.Background(), GenerateRequest{Decision: typeSafeTestSpec(), Messages: []Message{{Role: RoleUser, Content: "hi"}}}); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":"rate limited"}`)
	}))
	defer server.Close()
	client = newGeminiDecisionsClient(ProviderConfig{APIKey: "key", BaseURL: server.URL}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Decision: typeSafeTestSpec(), Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatal(err)
	}
}

func TestGeminiDecisionsRegistryRoundTrip(t *testing.T) {
	registry, err := RegistryFromDocument(ProviderRegistryDocument{
		Version:   1,
		Providers: []ProviderDefinition{{ID: "gdecisions", Protocol: ProtocolGeminiDecisions, Enabled: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if registry.Document().Providers[0].Protocol != ProtocolGeminiDecisions || protocolForConfig(ProviderConfig{Provider: ProviderGeminiDecisions}) != ProtocolGeminiDecisions {
		t.Fatal("protocol lost")
	}
}

func TestGeminiDecisionsListsOnlyDecisionModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("bad model request: %s", r.URL.Path)
		}
		io.WriteString(w, `{"models":[{"name":"models/gemini-decision-1","displayName":"Gemini Decision 1","inputTokenLimit":262144},{"name":"models/gemini-4-hydrogen","displayName":"Gemini 4 Hydrogen"}]}`)
	}))
	defer server.Close()
	models, err := ListModels(context.Background(), ProviderConfig{Provider: ProviderGeminiDecisions, APIKey: "key", BaseURL: server.URL + "/v1beta/decisions"}, WithHTTPClient(server.Client()))
	if err != nil || len(models) != 1 || models[0].ID != "gemini-decision-1" {
		t.Fatalf("models=%+v err=%v", models, err)
	}
}

func TestGeminiNativeClientRoutesDecisionModels(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1beta/decisions" || r.Header.Get("x-goog-api-key") != "key" {
			t.Errorf("unexpected request %s key=%q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		io.WriteString(w, `{"answers":{"relevance":{"type":"noul","noul":0.91,"confidence":0.91},"chat_in":{"type":"score","score":1,"confidence":0.8}},"usage":{"total_input_tokens":120,"total_output_tokens":0,"total_tokens":120}}`)
	}))
	defer server.Close()

	client, err := NewClient(ProviderConfig{Provider: ProviderGemini, APIKey: "key", BaseURL: server.URL, Model: "gemini-decision-1"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	// 无 DecisionSpec 的文本请求直接返回 ErrDecisionRequired，不误打 generateContent。
	if _, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}}); !errors.Is(err, ErrDecisionRequired) {
		t.Fatalf("expected ErrDecisionRequired, got %v", err)
	}
	resp, err := client.Generate(context.Background(), GenerateRequest{
		Decision: typeSafeTestSpec(),
		Messages: []Message{{Role: RoleUser, Content: "diana 在吗"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || resp.Provider != ProviderGeminiDecisions || !strings.Contains(resp.Text, `"directed":true`) {
		t.Fatalf("calls=%d resp=%+v", calls, resp)
	}
	streamable := client.(interface {
		Stream(context.Context, GenerateRequest) (<-chan ChatEvent, error)
	})
	events, err := streamable.Stream(context.Background(), GenerateRequest{
		Decision: typeSafeTestSpec(),
		Messages: []Message{{Role: RoleUser, Content: "diana 在吗"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotDone bool
	for ev := range events {
		if ev.Type == ChatEventDone && ev.Response != nil && strings.Contains(ev.Response.Text, `"directed":true`) {
			gotDone = true
		}
	}
	if !gotDone || calls != 2 {
		t.Fatalf("stream failed: gotDone=%v calls=%d", gotDone, calls)
	}
}

func TestGeminiDecisionsInputRejectsUnsupportedEvidence(t *testing.T) {
	for _, messages := range [][]Message{
		nil,
		{{Role: RoleTool, Content: "tool result"}},
		{{Role: RoleSystem, Parts: []ContentPart{{Type: ContentPartImageURL, ImageURL: "https://example.com/image.png"}}}},
		{{Role: RoleUser, Parts: []ContentPart{{Type: ContentPartImageURL, ImageURL: "not-a-url"}}}},
		{{Role: RoleUser, Parts: []ContentPart{{Type: ContentPartInputAudio, AudioData: "!!!not-base64"}}}},
	} {
		if _, err := geminiDecisionInput(messages); err == nil {
			t.Fatalf("accepted %+v", messages)
		}
	}
}

func TestGeminiDecisionsSystemInputReplacesVerboseSystemPrompt(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: "VERY LONG CHAT SYSTEM PROMPT WITH DUPLICATE CRITERIA"},
		{Role: RoleUser, Content: "对话上下文"},
	}
	blocks, err := geminiDecisionInputWithSystem(messages, "当前角色：Diana")
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want 2", blocks)
	}
	if blocks[0]["text"] != "system：当前角色：Diana" {
		t.Fatalf("blocks[0] = %#v", blocks[0])
	}
	if blocks[1]["text"] != "user：对话上下文" {
		t.Fatalf("blocks[1] = %#v", blocks[1])
	}
}
