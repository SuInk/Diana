// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenAIChatAndResponsesProvidersAreDistinct(t *testing.T) {
	chatCfg := ProviderConfig{Provider: ProviderOpenAIChat, APIKey: "sk-test-key", Model: "gpt-test"}
	if err := chatCfg.Validate(); err != nil {
		t.Fatalf("openai_chat Validate failed: %v", err)
	}
	if got := chatCfg.WithDefaults().APIFormat; got != APIFormatChatCompletions {
		t.Fatalf("openai_chat APIFormat = %q, want %q", got, APIFormatChatCompletions)
	}
	if err := (ProviderConfig{Provider: ProviderOpenAIChat, APIKey: "sk-test-key", Model: "gpt-test", APIFormat: APIFormatResponses}).Validate(); err == nil {
		t.Fatal("expected openai_chat with api_format=responses to fail validation")
	}

	respCfg := ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "sk-test-key", Model: "gpt-test"}
	if err := respCfg.Validate(); err != nil {
		t.Fatalf("openai_responses Validate failed: %v", err)
	}
	if got := respCfg.WithDefaults().APIFormat; got != APIFormatResponses {
		t.Fatalf("openai_responses APIFormat = %q, want %q", got, APIFormatResponses)
	}
	if err := (ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "sk-test-key", Model: "gpt-test", APIFormat: APIFormatChatCompletions}).Validate(); err == nil {
		t.Fatal("expected openai_responses with api_format=chat_completions to fail validation")
	}

	// Legacy openai_compatible and explicit openai_chat/openai_responses must share continuation scopes.
	legacyChat := ProviderConfig{Provider: ProviderOpenAICompatible, APIFormat: APIFormatChatCompletions, BaseURL: "https://relay.example/v1", Model: "k3"}
	explicitChat := ProviderConfig{Provider: ProviderOpenAIChat, BaseURL: "https://relay.example/v1", Model: "k3"}
	if continuationScope(legacyChat, "k3") != continuationScope(explicitChat, "k3") {
		t.Fatal("continuationScope diverged between legacy openai_compatible(chat_completions) and openai_chat")
	}
	legacyResp := ProviderConfig{Provider: ProviderOpenAICompatible, APIFormat: APIFormatResponses, BaseURL: "https://relay.example/v1", Model: "k3"}
	explicitResp := ProviderConfig{Provider: ProviderOpenAIResponses, BaseURL: "https://relay.example/v1", Model: "k3"}
	if continuationScope(legacyResp, "k3") != continuationScope(explicitResp, "k3") {
		t.Fatal("continuationScope diverged between legacy openai_compatible(responses) and openai_responses")
	}
}

func TestOpenAIChatAndResponsesClientsHitDedicatedEndpoints(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"hi from chat"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp-1","object":"response","model":"gpt-test","status":"completed","output":[{"type":"message","id":"msg-1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hi from responses"}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	chatClient, err := NewClient(ProviderConfig{Provider: ProviderOpenAIChat, APIKey: "sk-test-key", BaseURL: server.URL + "/v1", Model: "gpt-test"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("NewClient(openai_chat) failed: %v", err)
	}
	chatResp, err := chatClient.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("openai_chat Generate failed: %v", err)
	}
	if chatResp.Provider != ProviderOpenAIChat || chatResp.Text != "hi from chat" {
		t.Fatalf("openai_chat response = %+v, want provider=%q text=%q", chatResp, ProviderOpenAIChat, "hi from chat")
	}

	respClient, err := NewClient(ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "sk-test-key", BaseURL: server.URL + "/v1", Model: "gpt-test"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("NewClient(openai_responses) failed: %v", err)
	}
	respOut, err := respClient.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("openai_responses Generate failed: %v", err)
	}
	if respOut.Provider != ProviderOpenAIResponses || respOut.Text != "hi from responses" {
		t.Fatalf("openai_responses response = %+v, want provider=%q text=%q", respOut, ProviderOpenAIResponses, "hi from responses")
	}
	if len(paths) != 2 || paths[0] != "/v1/chat/completions" || paths[1] != "/v1/responses" {
		t.Fatalf("paths = %v, want [/v1/chat/completions /v1/responses]", paths)
	}
}
