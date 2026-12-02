// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"google.golang.org/genai"
)

// TestOpenAIResponsesInputMapsRoles 验证对应功能场景。
func TestOpenAIResponsesInputMapsRoles(t *testing.T) {
	got := openAIResponsesInput([]Message{
		{Role: RoleUser, Content: "user"},
		{Role: RoleAssistant, Content: "assistant"},
	}, nil)

	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}

	for i, want := range []string{"user", "assistant"} {
		var wire struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		data, err := json.Marshal(got[i])
		if err != nil {
			t.Fatalf("Marshal(%d) error = %v", i, err)
		}
		if err := json.Unmarshal(data, &wire); err != nil {
			t.Fatalf("Unmarshal(%d) error = %v, json = %s", i, err, data)
		}
		if wire.Role != want || wire.Content == "" {
			t.Fatalf("message[%d] = %#v; json = %s", i, wire, data)
		}
	}
}

// TestOpenAIResponsesInputMapsImageParts 验证多模态图片会进入 Responses API input_image。
func TestOpenAIResponsesInputMapsImageParts(t *testing.T) {
	got := openAIResponsesInput([]Message{
		{
			Role:    RoleUser,
			Content: "这是什么",
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "这是什么"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/image.jpg", Detail: "auto"},
			},
		},
	}, nil)

	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	var wire struct {
		Role    string `json:"role"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text,omitempty"`
			ImageURL string `json:"image_url,omitempty"`
			Detail   string `json:"detail,omitempty"`
		} `json:"content"`
	}
	data, err := json.Marshal(got[0])
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("Unmarshal error = %v, json = %s", err, data)
	}
	if wire.Role != "user" || len(wire.Content) != 2 {
		t.Fatalf("message = %#v; json = %s", wire, data)
	}
	if wire.Content[0].Type != "input_text" || wire.Content[0].Text != "这是什么" {
		t.Fatalf("text content = %#v; json = %s", wire.Content[0], data)
	}
	if wire.Content[1].Type != "input_image" || wire.Content[1].ImageURL != "https://example.com/image.jpg" || wire.Content[1].Detail != "auto" {
		t.Fatalf("image content = %#v; json = %s", wire.Content[1], data)
	}
}

func TestOpenAIInputsCanonicalizeJPEGIntegrityTrailer(t *testing.T) {
	_, dataURL, canonicalURL := jpegDataURLWithIntegrityTrailer(t)
	message := Message{Role: RoleUser, Parts: []ContentPart{{
		Type:     ContentPartImageURL,
		ImageURL: dataURL,
	}}}

	chatContent, ok := openAIChatCompletionContent(message).([]openAIChatCompletionContentPart)
	if !ok || len(chatContent) != 1 || chatContent[0].ImageURL == nil {
		t.Fatalf("chat content = %#v", chatContent)
	}
	if got := chatContent[0].ImageURL.URL; got != canonicalURL {
		t.Fatal("Chat Completions retained the JPEG integrity trailer")
	}

	responsesInput := openAIResponsesInput([]Message{message}, nil)
	if len(responsesInput) != 1 {
		t.Fatalf("Responses input len = %d, want 1", len(responsesInput))
	}
	data, err := json.Marshal(responsesInput[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Content []struct {
			ImageURL string `json:"image_url"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Content) != 1 || wire.Content[0].ImageURL != canonicalURL {
		t.Fatal("Responses retained the JPEG integrity trailer")
	}
}

func TestAudioPartsReachMultimodalProviderPayloads(t *testing.T) {
	message := Message{Role: RoleUser, Content: "判断语气", Parts: []ContentPart{
		{Type: ContentPartText, Text: "判断语气"},
		{Type: ContentPartInputAudio, AudioData: "YXVkaW8=", AudioFormat: "wav"},
	}}

	responsesInput := openAIResponsesInput([]Message{message}, nil)
	if len(responsesInput) != 2 {
		t.Fatalf("responses input len=%d, want text message plus audio item", len(responsesInput))
	}
	responseAudio, err := json.Marshal(responsesInput[1])
	if err != nil || !strings.Contains(string(responseAudio), `"type":"input_audio"`) || !strings.Contains(string(responseAudio), `"data":"YXVkaW8="`) {
		t.Fatalf("responses audio=%s err=%v", responseAudio, err)
	}

	chatContent, ok := openAIChatCompletionContent(message).([]openAIChatCompletionContentPart)
	if !ok || len(chatContent) != 2 || chatContent[1].Type != "input_audio" || chatContent[1].InputAudio == nil || chatContent[1].InputAudio.Data != "YXVkaW8=" {
		t.Fatalf("chat content=%#v", chatContent)
	}

	gemini := geminiContents([]Message{message}, nil)
	if len(gemini) != 1 || len(gemini[0].Parts) != 2 || gemini[0].Parts[1].InlineData == nil || gemini[0].Parts[1].InlineData.MIMEType != "audio/wav" || string(gemini[0].Parts[1].InlineData.Data) != "audio" {
		t.Fatalf("gemini audio=%#v", gemini)
	}
}

func TestOpenAICompatibleGenerateImageUsesImageModel(t *testing.T) {
	var gotRequest struct {
		Model      string `json:"model"`
		Prompt     string `json:"prompt"`
		Size       string `json:"size"`
		N          int    `json:"n"`
		Background string `json:"background"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotRequest); err != nil {
			t.Fatalf("Decode request error = %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"YWJjZA=="}]}`))
	}))
	defer server.Close()

	resp, err := GenerateImage(context.Background(), ProviderConfig{
		Provider:   ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	}, ImageGenerateRequest{Prompt: "画一只猫"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if gotRequest.Model != "gpt-image-2" || gotRequest.Prompt != "画一只猫" || gotRequest.Size != "1024x1024" || gotRequest.N != 1 || gotRequest.Background != "opaque" {
		t.Fatalf("request = %#v", gotRequest)
	}
	if len(resp.Images) != 1 || resp.Images[0] != "data:image/png;base64,YWJjZA==" {
		t.Fatalf("response = %#v", resp)
	}
}

func TestOpenAICompatibleEditImageUsesImageModelAndMultipart(t *testing.T) {
	var gotModel string
	var gotPrompt string
	var gotImage string
	var gotBackground string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/edits" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Fatalf("ParseMultipartForm error = %v", err)
		}
		gotModel = r.FormValue("model")
		gotPrompt = r.FormValue("prompt")
		gotBackground = r.FormValue("background")
		file, _, err := r.FormFile("image")
		if err != nil {
			t.Fatalf("FormFile(image) error = %v", err)
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatalf("ReadAll(image) error = %v", err)
		}
		gotImage = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"ZWRpdA=="}]}`))
	}))
	defer server.Close()

	resp, err := EditImage(context.Background(), ProviderConfig{
		Provider:   ProviderOpenAICompatible,
		APIKey:     "secret",
		BaseURL:    server.URL + "/v1",
		Model:      "gpt-test",
		ImageModel: "gpt-image-2",
	}, ImageEditRequest{
		Prompt: "把肤色变黑一点",
		Images: []string{"data:image/png;base64,aGVsbG8="},
	}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if gotModel != "gpt-image-2" || gotPrompt != "把肤色变黑一点" || gotImage != "hello" || gotBackground != "opaque" {
		t.Fatalf("model=%q prompt=%q image=%q background=%q", gotModel, gotPrompt, gotImage, gotBackground)
	}
	if len(resp.Images) != 1 || resp.Images[0] != "data:image/png;base64,ZWRpdA==" {
		t.Fatalf("response = %#v", resp)
	}
}

// TestGeminiContentsMapsImageParts 验证 Gemini 请求保留图片 URL 和 data URL。
func TestGeminiContentsMapsImageParts(t *testing.T) {
	got := geminiContents([]Message{
		{
			Role:    RoleUser,
			Content: "看图",
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "看图"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/a.png"},
				{Type: ContentPartImageURL, ImageURL: "data:image/webp;base64,aGVsbG8="},
			},
		},
	}, nil)

	if len(got) != 1 || len(got[0].Parts) != 3 {
		t.Fatalf("contents = %#v", got)
	}
	if got[0].Parts[0].Text != "看图" {
		t.Fatalf("text part = %#v", got[0].Parts[0])
	}
	if got[0].Parts[1].FileData == nil || got[0].Parts[1].FileData.FileURI != "https://example.com/a.png" || got[0].Parts[1].FileData.MIMEType != "image/png" {
		t.Fatalf("file part = %#v", got[0].Parts[1])
	}
	if got[0].Parts[2].InlineData == nil || got[0].Parts[2].InlineData.MIMEType != "image/webp" || string(got[0].Parts[2].InlineData.Data) != "hello" {
		t.Fatalf("inline part = %#v", got[0].Parts[2])
	}
}

// TestAnthropicMessagesMapsImageParts 验证 Anthropic 请求保留图片 URL 和 base64 图片。
func TestAnthropicMessagesMapsImageParts(t *testing.T) {
	got := anthropicMessages([]Message{
		{
			Role:    RoleUser,
			Content: "看图",
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "看图"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/a.jpg"},
				{Type: ContentPartImageURL, ImageURL: "data:image/png;base64,aGk="},
			},
		},
	}, nil)

	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	var wire struct {
		Role    string `json:"role"`
		Content []struct {
			Type   string `json:"type"`
			Text   string `json:"text,omitempty"`
			Source struct {
				Type      string `json:"type"`
				URL       string `json:"url,omitempty"`
				MediaType string `json:"media_type,omitempty"`
				Data      string `json:"data,omitempty"`
			} `json:"source,omitempty"`
		} `json:"content"`
	}
	data, err := json.Marshal(got[0])
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("Unmarshal error = %v, json = %s", err, data)
	}
	if wire.Role != "user" || len(wire.Content) != 3 {
		t.Fatalf("message = %#v; json = %s", wire, data)
	}
	if wire.Content[0].Type != "text" || wire.Content[0].Text != "看图" {
		t.Fatalf("text content = %#v; json = %s", wire.Content[0], data)
	}
	if wire.Content[1].Type != "image" || wire.Content[1].Source.Type != "url" || wire.Content[1].Source.URL != "https://example.com/a.jpg" {
		t.Fatalf("url image content = %#v; json = %s", wire.Content[1], data)
	}
	if wire.Content[2].Type != "image" || wire.Content[2].Source.Type != "base64" || wire.Content[2].Source.MediaType != "image/png" || wire.Content[2].Source.Data != "aGk=" {
		t.Fatalf("base64 image content = %#v; json = %s", wire.Content[2], data)
	}
}

// TestOpenAICompatibleDefaultsToResponsesAPI 验证对应功能场景。
func TestOpenAICompatibleDefaultsToResponsesAPI(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if gotPath != "/v1/responses" {
			t.Fatalf("path = %q, want /v1/responses", gotPath)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		if got := r.Header.Get("User-Agent"); got != DefaultOpenAICompatibleUserAgent {
			t.Fatalf("User-Agent = %q, want %q", got, DefaultOpenAICompatibleUserAgent)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"message","id":"msg_test","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello from responses","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7},"status":"completed"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:        ProviderOpenAICompatible,
		APIKey:          "test-key",
		BaseURL:         server.URL + "/v1",
		Model:           "gpt-test",
		ReasoningEffort: "high",
		MaxOutputTokens: 256,
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/responses" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["max_output_tokens"] != float64(256) || gotBody["messages"] != nil || gotBody["max_tokens"] != nil {
		t.Fatalf("request body = %#v", gotBody)
	}
	reasoning, ok := gotBody["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %#v; request body = %#v", gotBody["reasoning"], gotBody)
	}
	if resp.Text != "hello from responses" || resp.Usage.TotalTokens != 7 {
		t.Fatalf("response = %#v", resp)
	}
}

// TestOpenAICompatibleResponsesSendsSystemAsLeadingDeveloper 验证开头的 system 合成 input
// 第一条 developer 消息、不走顶层 instructions；靠后的 system 仍按原样内联成 user。
func TestOpenAICompatibleResponsesSendsSystemAsLeadingDeveloper(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"message","id":"msg_test","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4},"status":"completed"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{Provider: ProviderOpenAICompatible, APIKey: "test-key", BaseURL: server.URL + "/v1", Model: "gpt-test"}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{
		{Role: RoleSystem, Content: "规则一"},
		{Role: RoleSystem, Content: "规则二"},
		{Role: RoleUser, Content: "你好"},
		{Role: RoleSystem, Content: "尾部提醒"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["instructions"]; ok {
		t.Fatalf("request still sets top-level instructions: %#v", gotBody["instructions"])
	}
	data, _ := json.Marshal(gotBody["input"])
	var input []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(data, &input); err != nil || len(input) != 3 {
		t.Fatalf("input = %s, err = %v", data, err)
	}
	var developer []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if input[0].Role != "developer" || json.Unmarshal(input[0].Content, &developer) != nil ||
		len(developer) != 1 || developer[0].Type != "input_text" || developer[0].Text != "规则一\n\n规则二" {
		t.Fatalf("input[0] = %s %s, want developer input_text with joined system prompt", input[0].Role, input[0].Content)
	}
	if input[1].Role != "user" || input[2].Role != "user" || !strings.Contains(string(input[2].Content), "尾部提醒") {
		t.Fatalf("input = %s", data)
	}
}

func TestOpenAICompatibleResponsesNativeToolCall(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"web_search","arguments":"{\"query\":\"Diana\"}","status":"completed"}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7},"status":"completed"}`))
	}))
	defer server.Close()
	client := newOpenAICompatibleClient(ProviderConfig{Provider: ProviderOpenAICompatible, APIKey: "test", BaseURL: server.URL + "/v1", Model: "gpt-test"}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "search"}},
		Tools:    []ToolDefinition{{Name: "web_search", Parameters: map[string]any{"type": "object"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" || resp.ToolCalls[0].Arguments["query"] != "Diana" {
		t.Fatalf("response=%#v", resp)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools=%#v body=%#v", tools, gotBody)
	}
}

func TestOpenAICompatibleGenerateLabelsLocalValidationErrors(t *testing.T) {
	client := newOpenAICompatibleClient(ProviderConfig{Provider: ProviderOpenAICompatible}, http.DefaultClient)
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil || !strings.Contains(err.Error(), "llm: local request validation failed: llm: missing model") {
		t.Fatalf("error = %v, want local validation label", err)
	}
}

func TestOpenAIResponsesInputPreservesNativeOutputItems(t *testing.T) {
	input := openAIResponsesInput([]Message{
		{
			Role:      RoleAssistant,
			ToolCalls: []ToolCall{{ID: "call_1", Name: "web_search", Arguments: map[string]any{"query": "Diana"}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"opaque-state","summary":[]}`),
				json.RawMessage(`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"web_search","arguments":"{\"query\":\"Diana\"}","status":"completed"}`),
			},
		},
		{Role: RoleTool, ToolCallID: "call_1", Content: `{"results":[]}`},
	}, nil)
	if len(input) != 3 {
		t.Fatalf("input len=%d, want reasoning + function_call + function_call_output", len(input))
	}
	reasoning, _ := json.Marshal(input[0])
	functionCall, _ := json.Marshal(input[1])
	functionOutput, _ := json.Marshal(input[2])
	if !strings.Contains(string(reasoning), `"type":"reasoning"`) || !strings.Contains(string(reasoning), `"encrypted_content":"opaque-state"`) {
		t.Fatalf("reasoning item was not preserved: %s", reasoning)
	}
	if !strings.Contains(string(functionCall), `"call_id":"call_1"`) || !strings.Contains(string(functionCall), `"name":"web_search"`) {
		t.Fatalf("function call item was not preserved: %s", functionCall)
	}
	if !strings.Contains(string(functionOutput), `"type":"function_call_output"`) || !strings.Contains(string(functionOutput), `"call_id":"call_1"`) {
		t.Fatalf("function output item was not appended: %s", functionOutput)
	}
}

func TestOpenAIResponsesInputRewritesItemIDOutputsToCallID(t *testing.T) {
	// 复现 miku 上的 400：结果引用了 item id（fc_…），而 function_call 的配对键是 call_id。
	input := openAIResponsesInput([]Message{
		{
			Role:      RoleAssistant,
			ToolCalls: []ToolCall{{ID: "fc_1", Name: "web_search", Arguments: map[string]any{"query": "Diana"}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"web_search","arguments":"{}","status":"completed"}`),
			},
		},
		{Role: RoleTool, ToolCallID: "fc_1", Content: `{"results":[]}`},
	}, nil)
	if len(input) != 2 {
		t.Fatalf("input len=%d, want function_call + function_call_output", len(input))
	}
	functionOutput, _ := json.Marshal(input[1])
	if !strings.Contains(string(functionOutput), `"call_id":"call_1"`) {
		t.Fatalf("output call_id was not rewritten to the function call id: %s", functionOutput)
	}
}

func TestOpenAIResponsesInputPatchesMissingCallID(t *testing.T) {
	// 部分上游的 function_call 只有 id 没有 call_id；补上 call_id 才能和结果配对。
	input := openAIResponsesInput([]Message{
		{
			Role:      RoleAssistant,
			ToolCalls: []ToolCall{{ID: "fc_1", Name: "web_search", Arguments: map[string]any{}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"function_call","id":"fc_1","name":"web_search","arguments":"{}","status":"completed"}`),
			},
		},
		{Role: RoleTool, ToolCallID: "fc_1", Content: `{"results":[]}`},
	}, nil)
	if len(input) != 2 {
		t.Fatalf("input len=%d, want function_call + function_call_output", len(input))
	}
	functionCall, _ := json.Marshal(input[0])
	functionOutput, _ := json.Marshal(input[1])
	if !strings.Contains(string(functionCall), `"call_id":"fc_1"`) {
		t.Fatalf("function call was not patched with call_id: %s", functionCall)
	}
	if !strings.Contains(string(functionOutput), `"call_id":"fc_1"`) {
		t.Fatalf("output call_id changed unexpectedly: %s", functionOutput)
	}
}

func TestOpenAIResponsesInputDropsUnpairedFunctionItems(t *testing.T) {
	// 上下文裁剪可能剪掉配对的一半：孤儿结果和无结果的调用都不能进请求。
	input := openAIResponsesInput([]Message{
		{Role: RoleUser, Content: "hi"},
		{
			Role:      RoleAssistant,
			Content:   "先搜一下",
			ToolCalls: []ToolCall{{ID: "call_kept", Name: "web_search", Arguments: map[string]any{}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"function_call","id":"fc_kept","call_id":"call_kept","name":"web_search","arguments":"{}","status":"completed"}`),
				json.RawMessage(`{"type":"function_call","id":"fc_dropped","call_id":"call_dropped","name":"web_search","arguments":"{}","status":"completed"}`),
			},
		},
		{Role: RoleTool, ToolCallID: "call_kept", Content: `{"results":[]}`},
		{Role: RoleTool, ToolCallID: "call_orphan", Content: `{"results":[]}`},
	}, nil)
	encoded, _ := json.Marshal(input)
	if strings.Contains(string(encoded), "call_dropped") {
		t.Fatalf("function call without output was not dropped: %s", encoded)
	}
	if strings.Contains(string(encoded), "call_orphan") {
		t.Fatalf("orphan function output was not dropped: %s", encoded)
	}
	if !strings.Contains(string(encoded), "call_kept") {
		t.Fatalf("paired function call should be kept: %s", encoded)
	}
}

func TestOpenAICompatibleResponsesContinuesAfterTextlessToolCall(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_final","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"message","id":"msg_final","status":"completed","role":"assistant","content":[{"type":"output_text","text":"能力查询完成","annotations":[]}]}],"status":"completed"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{
		{Role: RoleUser, Content: "群聊 Agent 有哪些能力"},
		{
			Role:      RoleAssistant,
			ToolCalls: []ToolCall{{ID: "call_1", Name: "capabilities", Arguments: map[string]any{"query": "群聊 Agent"}}},
			ResponsesOutput: []json.RawMessage{
				json.RawMessage(`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"capabilities","arguments":"{\"query\":\"群聊 Agent\"}","status":"completed"}`),
			},
		},
		{Role: RoleTool, ToolCallID: "call_1", ToolName: "capabilities", Content: `{"results":[]}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "能力查询完成" {
		t.Fatalf("response = %#v", resp)
	}
	input, ok := gotBody["input"].([]any)
	if !ok || len(input) != 3 {
		t.Fatalf("input = %#v", gotBody["input"])
	}
	functionCall, _ := input[1].(map[string]any)
	functionOutput, _ := input[2].(map[string]any)
	if functionCall["type"] != "function_call" || functionOutput["type"] != "function_call_output" {
		t.Fatalf("continuation input = %#v", input)
	}
}

func TestNativeToolMappingsForAnthropicAndGemini(t *testing.T) {
	definition := ToolDefinition{
		Name: "relationship", Description: "query relationship", Strict: true,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string"}}},
	}
	if tools := anthropicTools([]ToolDefinition{definition}); len(tools) != 1 || tools[0].OfTool == nil || tools[0].OfTool.Name != wireToolName(definition.Name) {
		t.Fatalf("anthropic tools=%#v", tools)
	}
	if tools := geminiTools([]ToolDefinition{definition}); len(tools) != 1 || len(tools[0].FunctionDeclarations) != 1 || tools[0].FunctionDeclarations[0].Name != wireToolName(definition.Name) {
		t.Fatalf("gemini tools=%#v", tools)
	}
	messages := []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call-1", Name: definition.Name, Arguments: map[string]any{"operation": "get"}}}},
		{Role: RoleTool, ToolCallID: "call-1", ToolName: definition.Name, Content: `{"favorability":10}`},
	}
	if converted := anthropicMessages(messages, []ToolDefinition{definition}); len(converted) != 2 {
		t.Fatalf("anthropic messages=%#v", converted)
	}
	if converted := geminiContents(messages, []ToolDefinition{definition}); len(converted) != 2 || converted[0].Parts[0].FunctionCall.ID != "call-1" || converted[1].Parts[0].FunctionResponse.ID != "call-1" {
		t.Fatalf("gemini messages=%#v", converted)
	}
}

func TestOpenAICompatibleResponsesOmitsUnconfiguredMaxOutputTokens(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"message","id":"msg_test","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"status":"completed"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	if _, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	if _, exists := gotBody["max_output_tokens"]; exists {
		t.Fatalf("max_output_tokens should be omitted when configured as 0: %#v", gotBody)
	}
}

func TestOpenAICompatibleChatCompletionsAPI(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("path = %q, want /v1/chat/completions", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat_test","model":"deepseek-v4-flash","choices":[{"message":{"role":"assistant","content":"chat completion ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:        ProviderOpenAICompatible,
		APIKey:          "test-key",
		BaseURL:         server.URL + "/v1",
		APIFormat:       APIFormatChatCompletions,
		Model:           "deepseek-v4-flash",
		ReasoningEffort: "high",
		MaxOutputTokens: 256,
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{
		{Role: RoleSystem, Content: "system prompt"},
		{
			Role:    RoleUser,
			Content: "看图",
			Parts: []ContentPart{
				{Type: ContentPartText, Text: "看图"},
				{Type: ContentPartImageURL, ImageURL: "https://example.com/image.jpg", Detail: "high"},
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if gotBody["model"] != "deepseek-v4-flash" || gotBody["max_tokens"] != float64(256) || gotBody["reasoning_effort"] != "high" || gotBody["stream"] != false {
		t.Fatalf("request body = %#v", gotBody)
	}
	messages, ok := gotBody["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	systemMessage, _ := messages[0].(map[string]any)
	if systemMessage["role"] != "system" || systemMessage["content"] != "system prompt" {
		t.Fatalf("system message = %#v", systemMessage)
	}
	userMessage, _ := messages[1].(map[string]any)
	parts, ok := userMessage["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("user message = %#v", userMessage)
	}
	imagePart, _ := parts[1].(map[string]any)
	imageURL, _ := imagePart["image_url"].(map[string]any)
	if imagePart["type"] != "image_url" || imageURL["url"] != "https://example.com/image.jpg" || imageURL["detail"] != "high" {
		t.Fatalf("image part = %#v", imagePart)
	}
	if resp.Model != "deepseek-v4-flash" || resp.Text != "chat completion ok" || resp.Usage.InputTokens != 9 || resp.Usage.OutputTokens != 4 || resp.Usage.TotalTokens != 13 {
		t.Fatalf("response = %#v", resp)
	}
}

func TestOpenAICompatibleChatCompletionsParsesContentArray(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model":"array-model",
			"choices":[{
				"message":{"role":"assistant","content":[
					{"type":"text","text":"array "},
					{"type":"output_text","text":{"value":"content"}},
					{"type":"reasoning","text":"internal analysis"}
				]},
				"finish_reason":"stop"
			}],
			"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}
		}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "array-model",
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "array content" || resp.Usage.TotalTokens != 5 {
		t.Fatalf("response = %#v", resp)
	}
}

func TestOpenAICompatibleChatCompletionsSSEUsesFinalMessageWithoutDuplication(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"reasoning_content":"internal analysis"}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":[{"type":"text","text":"stream "}]}}]}` + "\n\n"))
		_, _ = w.Write([]byte("event: done\n"))
		_, _ = w.Write([]byte(`data: {"done":true,"message":{"role":"assistant","content":[{"type":"text","text":"stream content"}]},"finish_reason":"stop","usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "stream-model",
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "stream content" || resp.Usage.TotalTokens != 7 {
		t.Fatalf("response = %#v", resp)
	}
}

func TestOpenAICompatibleEventStreamMergesFinalFragmentsAndSnapshots(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "message fragments",
			body: `data: {"choices":[{"message":{"content":"hello "}}]}

data: {"choices":[{"message":{"content":"world"},"finish_reason":"stop"}]}

data: [DONE]

`,
			want: "hello world",
		},
		{
			name: "message snapshot growth",
			body: `data: {"choices":[{"message":{"content":"hello"}}]}

event: done
data: {"done":true,"message":{"content":"hello world"},"finish_reason":"stop"}

data: [DONE]

`,
			want: "hello world",
		},
		{
			name: "repeated message fragments",
			body: `data: {"choices":[{"message":{"content":"哈"}}]}

data: {"choices":[{"message":{"content":"哈"},"finish_reason":"stop"}]}

data: [DONE]

`,
			want: "哈哈",
		},
		{
			name: "prefix message fragments",
			body: `data: {"choices":[{"message":{"content":"a"}}]}

data: {"choices":[{"message":{"content":"ab"},"finish_reason":"stop"}]}

data: [DONE]

`,
			want: "aab",
		},
		{
			name: "output text done fragments",
			body: `event: response.output_text.done
data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":"hello "}

event: response.output_text.done
data: {"type":"response.output_text.done","output_index":0,"content_index":1,"text":"world"}

data: [DONE]

`,
			want: "hello world",
		},
		{
			name: "output text done snapshot growth",
			body: `event: response.output_text.done
data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":"hello"}

event: response.output_text.done
data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":"hello world"}

data: [DONE]

`,
			want: "hello world",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, _, err := decodeOpenAITextEventStream(strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if text != tt.want {
				t.Fatalf("text = %q, want %q", text, tt.want)
			}
		})
	}
}

func TestOpenAICompatibleEventStreamUsesCompletedResponseOutput(t *testing.T) {
	body := `event: response.completed
data: {"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"completed output"}]}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}

data: [DONE]

`
	text, usage, err := decodeOpenAITextEventStream(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if text != "completed output" || usage.TotalTokens != 5 {
		t.Fatalf("text=%q usage=%#v", text, usage)
	}
}

func TestOpenAICompatibleEventStreamDoesNotExposeTypedReasoningEvents(t *testing.T) {
	body := `event: response.reasoning_summary_text.delta
data: {"type":"response.reasoning_summary_text.delta","delta":"private reasoning"}

event: response.reasoning_text.delta
data: {"type":"response.reasoning_text.delta","delta":"more private reasoning"}

data: [DONE]

`
	result, err := decodeOpenAITextEventStreamResult(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "" || !result.Diagnostics.ReasoningSeen {
		t.Fatalf("result = %#v, want empty text with reasoning_seen", result)
	}
}

func TestOpenAICompatibleChatCompletionsEmptyOutputHasSanitizedDiagnostics(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
	}{
		{
			name:        "json",
			contentType: "application/json",
			body:        `{"choices":[{"message":{"content":"","reasoning_content":"private chain of thought"},"finish_reason":"length"}],"usage":{"prompt_tokens":8,"completion_tokens":16,"total_tokens":24}}`,
		},
		{
			name:        "sse",
			contentType: "text/event-stream",
			body: `data: {"choices":[{"delta":{"reasoning_content":"private chain of thought"}}]}

data: {"choices":[{"delta":{},"finish_reason":"length"}],"usage":{"prompt_tokens":8,"completion_tokens":16,"total_tokens":24}}

data: [DONE]

`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			client := newOpenAICompatibleClient(ProviderConfig{
				Provider:  ProviderOpenAICompatible,
				APIKey:    "test-key",
				BaseURL:   server.URL + "/v1",
				APIFormat: APIFormatChatCompletions,
				Model:     "empty-model",
			}, server.Client())
			_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
			if err == nil {
				t.Fatal("Generate error = nil, want empty output error")
			}
			if !errors.Is(err, ErrCompletionTruncatedNoText) {
				t.Fatalf("error = %v, want ErrCompletionTruncatedNoText", err)
			}
			got := err.Error()
			for _, want := range []string{
				"output is empty",
				"finish_reason=length",
				"reasoning_seen=true",
				"input_tokens:8",
				"output_tokens:16",
				"total_tokens:24",
			} {
				if !strings.Contains(got, want) {
					t.Fatalf("error = %q, want substring %q", got, want)
				}
			}
			if strings.Contains(got, "private chain of thought") {
				t.Fatalf("error leaked reasoning body: %q", got)
			}
		})
	}
}

func TestOpenAICompatibleChatCompletionsTerminalNoTextOutcomesAreNotEmptyErrors(t *testing.T) {
	const privatePayload = "private refusal or tool payload"
	tests := []struct {
		name        string
		contentType string
		body        string
		want        string
	}{
		{
			name:        "content filter",
			contentType: "application/json",
			body:        `{"choices":[{"message":{"content":""},"finish_reason":"content_filter"}],"usage":{"total_tokens":6}}`,
			want:        "finish_reason=content_filter",
		},
		{
			name:        "refusal",
			contentType: "application/json",
			body:        `{"choices":[{"message":{"content":"","refusal":"` + privatePayload + `"},"finish_reason":"stop"}],"usage":{"total_tokens":6}}`,
			want:        "refusal_seen=true",
		},
		{
			name:        "tool calls",
			contentType: "text/event-stream",
			body: `data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"lookup","arguments":"` + privatePayload + `"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"total_tokens":6}}

data: [DONE]

`,
			want: "tool_calls_seen=true",
		},
		{
			name:        "function call",
			contentType: "text/event-stream",
			body: `data: {"choices":[{"delta":{"function_call":{"name":"lookup","arguments":"` + privatePayload + `"}}}]}

data: {"choices":[{"delta":{},"finish_reason":"function_call"}],"usage":{"total_tokens":6}}

data: [DONE]

`,
			want: "function_call_seen=true",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			client := newOpenAICompatibleClient(ProviderConfig{
				Provider:  ProviderOpenAICompatible,
				APIKey:    "test-key",
				BaseURL:   server.URL + "/v1",
				APIFormat: APIFormatChatCompletions,
				Model:     "no-text-model",
			}, server.Client())
			_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
			if !errors.Is(err, ErrCompletionHasNoText) {
				t.Fatalf("error = %v, want ErrCompletionHasNoText", err)
			}
			got := err.Error()
			if strings.Contains(got, "output is empty") {
				t.Fatalf("terminal outcome used transient marker: %q", got)
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("error = %q, want substring %q", got, tt.want)
			}
			if strings.Contains(got, privatePayload) {
				t.Fatalf("error leaked private payload: %q", got)
			}
		})
	}
}

func TestOpenAICompatibleChatCompletionsGenuinelyEmptyStopRemainsTransient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":""},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "empty-model",
	}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil || !strings.Contains(err.Error(), "output is empty") {
		t.Fatalf("error = %v, want transient empty output", err)
	}
	if errors.Is(err, ErrCompletionHasNoText) || errors.Is(err, ErrCompletionTruncatedNoText) {
		t.Fatalf("generic empty error had terminal classification: %v", err)
	}
}

func TestOpenAICompatibleChatCompletionsStreamActivityCanExceedConfiguredTimeout(t *testing.T) {
	const timeout = 120 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("response writer does not support flushing")
		}
		chunks := []string{"持", "续", "流", "式", "输", "出"}
		for index, chunk := range chunks {
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"` + chunk + `"}}]}` + "\n\n"))
			flusher.Flush()
			if index < len(chunks)-1 {
				time.Sleep(35 * time.Millisecond)
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "stream-model",
		Timeout:   timeout,
	}, server.Client())
	started := time.Now()
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed <= timeout {
		t.Fatalf("stream completed in %s, want total duration beyond %s", elapsed, timeout)
	}
	if resp.Text != "持续流式输出" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestOpenAICompatibleChatCompletionsStopsOnStreamIdleTimeout(t *testing.T) {
	const timeout = 60 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"开始"}}]}` + "\n\n"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "stream-model",
		Timeout:   timeout,
	}, server.Client())
	started := time.Now()
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil || !strings.Contains(err.Error(), "stream idle timeout") {
		t.Fatalf("error = %v, want stream idle timeout", err)
	}
	if elapsed := time.Since(started); elapsed >= 250*time.Millisecond {
		t.Fatalf("idle timeout took %s", elapsed)
	}
}

func TestOpenAICompatibleChatCompletionsStopsAtDoneWithoutWaitingForConnectionClose(t *testing.T) {
	const timeout = 80 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"完成"}}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "stream-model",
		Timeout:   timeout,
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "完成" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

func TestOpenAICompatibleChatCompletionsStopsWaitingForResponseHeaders(t *testing.T) {
	const timeout = 50 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"late"}}]}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "stream-model",
		Timeout:   timeout,
	}, server.Client())
	started := time.Now()
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil || !strings.Contains(err.Error(), "response header timeout") {
		t.Fatalf("error = %v, want response header timeout", err)
	}
	if elapsed := time.Since(started); elapsed >= 250*time.Millisecond {
		t.Fatalf("response header timeout took %s", elapsed)
	}
}

// TestOpenAICompatibleResponsesAPIAcceptsEventStream 验证部分聚合商非流式请求返回 SSE 时仍能解析文本。
func TestOpenAICompatibleResponsesAPIAcceptsEventStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("path = %q, want /v1/responses", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_text.delta\n"))
		_, _ = w.Write([]byte(`data: {"type":"response.output_text.delta","delta":"群聊"}` + "\n\n"))
		_, _ = w.Write([]byte("event: response.output_text.delta\n"))
		_, _ = w.Write([]byte(`data: {"type":"response.output_text.delta","delta":"回复正常"}` + "\n\n"))
		_, _ = w.Write([]byte("event: response.completed\n"))
		_, _ = w.Write([]byte(`data: {"type":"response.completed","response":{"usage":{"input_tokens":5,"output_tokens":6,"total_tokens":11}}}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "群聊回复正常" || resp.Usage.TotalTokens != 11 {
		t.Fatalf("response = %#v", resp)
	}
}

func TestOpenAICompatibleChatStreamPreservesToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body openAIChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/chat/completions" || !body.Stream || len(body.Tools) != 2 {
			t.Errorf("unexpected tool request: %s %+v", r.URL.Path, body)
		}
		writeChatEvents(w,
			`{"model":"mimo-test","choices":[{"index":0,"delta":{"reasoning_content":"private reasoning","tool_calls":[{"index":0,"id":"call_1","function":{"name":"diagnostic_x2e_echo","arguments":"{\"text\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","function":{"name":"agent_finalize","arguments":"{\"silent\":true}"}},{"index":0,"function":{"arguments":"\"hello\"}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":101,"completion_tokens":45,"total_tokens":146}}`,
		)
	}))
	defer server.Close()
	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible, APIKey: "test-key", BaseURL: server.URL + "/v1",
		Model: "mimo-test", APIFormat: APIFormatChatCompletions,
	}, server.Client())
	events, err := client.Stream(context.Background(), GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "echo hello"}},
		Tools: []ToolDefinition{
			{Name: "diagnostic.echo", Parameters: map[string]any{"type": "object"}},
			{Name: "agent_finalize", Parameters: map[string]any{"type": "object"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls []*ToolCall
	var usage Usage
	done := false
	// 工具调用要等参数齐了才发布，参数片段到达时先报进度（首 token 计时靠它），
	// 每个调用各报一次、带上到目前为止的参数（草稿预览靠它读 send 的正文）。
	progressBeforeCalls := 0
	inputs := map[string]ToolInputProgress{}
	for event := range events {
		switch event.Type {
		case ChatEventError:
			t.Fatal(event.Error)
		case ChatEventProgress:
			if len(calls) == 0 {
				progressBeforeCalls++
			}
			if event.ToolInput != nil {
				inputs[event.ToolInput.ID] = *event.ToolInput
			}
		case ChatEventToolCall:
			calls = append(calls, event.ToolCall)
		case ChatEventUsage:
			usage = *event.Usage
		case ChatEventDone:
			done = true
		}
	}
	if len(calls) != 2 {
		t.Fatalf("tool calls = %#v", calls)
	}
	if progressBeforeCalls != 3 {
		t.Fatalf("progress events before tool calls = %d, want one per call fragment", progressBeforeCalls)
	}
	if got := inputs["call_1"]; got.Name != "diagnostic.echo" || got.Arguments != `{"text":"hello"}` {
		t.Fatalf("call_1 input progress = %+v", got)
	}
	if got := inputs["call_2"]; got.Name != "agent_finalize" || got.Arguments != `{"silent":true}` {
		t.Fatalf("call_2 input progress = %+v", got)
	}
	if calls[0].ID != "call_1" || calls[0].Name != "diagnostic.echo" || calls[0].Arguments["text"] != "hello" || calls[1].ID != "call_2" || calls[1].Name != "agent_finalize" || calls[1].Arguments["silent"] != true {
		t.Fatalf("tool calls changed: %+v %+v", calls[0], calls[1])
	}
	if !done || usage.TotalTokens != 146 {
		t.Fatalf("done=%v usage=%+v", done, usage)
	}
}

func TestOpenAICompatibleResponsesStreamRecoversFunctionNameFromOutputItem(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_item.added\n"))
		_, _ = w.Write([]byte(`data: {"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"agent_finalize","arguments":"","status":"in_progress"}}` + "\n\n"))
		_, _ = w.Write([]byte("event: response.function_call_arguments.done\n"))
		// 复现 Sub2API：done 事件有完整参数，但缺少标准要求的 name。
		_, _ = w.Write([]byte(`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"sequence_number":2,"arguments":"{\"content\":\"完成\"}"}` + "\n\n"))
		_, _ = w.Write([]byte("event: response.completed\n"))
		_, _ = w.Write([]byte(`data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp_1","object":"response","created_at":1,"model":"gpt-test","output":[],"status":"completed","usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	events, err := client.Stream(context.Background(), GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "finish"}},
		Tools:    []ToolDefinition{{Name: "agent_finalize", Parameters: map[string]any{"type": "object"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var call *ToolCall
	for event := range events {
		if event.Type == ChatEventError {
			t.Fatalf("stream error: %s", event.Error)
		}
		if event.Type == ChatEventToolCall {
			call = event.ToolCall
		}
	}
	if call == nil || call.Name != "agent_finalize" || call.Arguments["content"] != "完成" {
		t.Fatalf("tool call = %#v", call)
	}
}

// 参数片段的进度事件带上调用 ID、工具名和到目前为止的参数，草稿预览据此在 send
// 收完之前读出正文。
func TestOpenAICompatibleResponsesStreamReportsToolInputProgress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, data := range []string{
			`{"type":"response.output_item.added","output_index":0,"sequence_number":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"send","arguments":"","status":"in_progress"}}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"sequence_number":2,"delta":"{\"text\":\"你"}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"sequence_number":3,"delta":"好\"}"}`,
			`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_1","object":"response","created_at":1,"model":"gpt-test","output":[{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"send","arguments":"{\"text\":\"你好\"}"}],"status":"completed","usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}}`,
		} {
			_, _ = w.Write([]byte("data: " + data + "\n\n"))
		}
	}))
	defer server.Close()
	client := newOpenAICompatibleClient(ProviderConfig{Provider: ProviderOpenAICompatible, APIKey: "test-key", BaseURL: server.URL + "/v1", Model: "gpt-test"}, server.Client())
	events, err := client.Stream(context.Background(), GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Tools:    []ToolDefinition{{Name: "send", Parameters: map[string]any{"type": "object"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []ToolInputProgress
	for event := range events {
		if event.Type == ChatEventError {
			t.Fatalf("stream error: %s", event.Error)
		}
		if event.Type == ChatEventProgress && event.ToolInput != nil {
			got = append(got, *event.ToolInput)
		}
	}
	want := []ToolInputProgress{{ID: "fc_1", Name: "send", Arguments: `{"text":"你`}, {ID: "fc_1", Name: "send", Arguments: `{"text":"你好"}`}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("tool input progress = %+v", got)
	}
}

// TestOpenAICompatibleResponsesAPIAcceptsChatCompletionEventStream 验证兼容 Chat Completions 风格 SSE。
func TestOpenAICompatibleResponsesAPIAcceptsChatCompletionEventStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"chat "}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"stream"}}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	resp, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "chat stream" {
		t.Fatalf("Text = %q", resp.Text)
	}
}

// TestOpenAICompatibleResponsesAPIErrorIncludesRootJSONBody 验证对应功能场景。
func TestOpenAICompatibleResponsesAPIErrorIncludesRootJSONBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("path = %q, want /v1/responses", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"MODEL_DENIED","type":"permission_error","message":"model is not enabled for this key"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil {
		t.Fatal("Generate error = nil, want forbidden error")
	}
	got := err.Error()
	for _, want := range []string{"llm: provider request failed", "403 Forbidden", "MODEL_DENIED", "permission_error", "model is not enabled"} {
		if !strings.Contains(got, want) {
			t.Fatalf("error = %q, want substring %q", got, want)
		}
	}
}

func TestOpenAICompatibleResponsesAPIUnsupportedEndpointHasCompatibilityHint(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("path = %q, want /v1/responses", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"unknown endpoint"}}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}})
	if err == nil {
		t.Fatal("Generate error = nil, want unsupported endpoint error")
	}
	got := err.Error()
	for _, want := range []string{"404 Not Found", "Responses API", "select Chat Completions", "/chat/completions"} {
		if !strings.Contains(got, want) {
			t.Fatalf("error = %q, want substring %q", got, want)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests=%d, want exactly 1 without protocol fallback", got)
	}
}

func TestOpenAICompatibleResponsesAPIDoesNotRetryInsideSDK(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"detail":"temporary upstream failure"}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-test",
	}, server.Client())
	if _, err := client.Generate(context.Background(), GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hello"}}}); err == nil {
		t.Fatal("Generate error = nil, want bad gateway error")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests=%d, want exactly 1", got)
	}
}

// TestListOpenAICompatibleModelsUsesModelEndpoint 验证对应功能场景。
func TestListOpenAICompatibleModelsUsesModelEndpoint(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if gotPath != "/v1/model" {
			t.Fatalf("path = %q, want /v1/model", gotPath)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Fatalf("Authorization = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != DefaultOpenAICompatibleUserAgent {
			t.Fatalf("User-Agent = %q, want %q", got, DefaultOpenAICompatibleUserAgent)
		}
		if got := r.Header.Get("X-Relay"); got != "example-relay" {
			t.Fatalf("X-Relay = %q, want example-relay", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"example-chat-model","object":"model","owned_by":"example-relay"},{"id":"gpt-4o-mini"}]}`))
	}))
	defer server.Close()

	models, err := ListModels(context.Background(), ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "example-chat-model",
		Headers:  map[string]string{"X-Relay": "example-relay"},
	}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/model" {
		t.Fatalf("path = %q", gotPath)
	}
	if len(models) != 2 || models[0].ID != "example-chat-model" || models[0].OwnedBy != "example-relay" {
		t.Fatalf("models = %#v", models)
	}
}

// TestListOpenAICompatibleModelsFallsBackToModelsEndpoint 验证对应功能场景。
func TestListOpenAICompatibleModelsFallsBackToModelsEndpoint(t *testing.T) {
	paths := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v1/model" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			return
		}
		if r.URL.Path != "/v1/models" {
			t.Fatalf("path = %q, want /v1/models", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":["example-chat-model","gpt-4o-mini"]}`))
	}))
	defer server.Close()

	models, err := ListModels(context.Background(), ProviderConfig{
		Provider: ProviderOpenAICompatible,
		APIKey:   "test-key",
		BaseURL:  server.URL + "/v1",
		Model:    "example-chat-model",
	}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "/v1/model" || paths[1] != "/v1/models" {
		t.Fatalf("paths = %#v", paths)
	}
	if len(models) != 2 || models[0].ID != "example-chat-model" {
		t.Fatalf("models = %#v", models)
	}
}

// TestGeminiContentsMapsAssistantToModel 验证对应功能场景。
func TestGeminiContentsMapsAssistantToModel(t *testing.T) {
	got := geminiContents([]Message{
		{Role: RoleUser, Content: "hello"},
		{Role: RoleAssistant, Content: "hi"},
	}, nil)

	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Role != "user" {
		t.Fatalf("first role = %q, want user", got[0].Role)
	}
	if got[1].Role != "model" {
		t.Fatalf("second role = %q, want model", got[1].Role)
	}
}

// TestAnthropicMessagesMapsRoles 验证对应功能场景。
func TestAnthropicMessagesMapsRoles(t *testing.T) {
	got := anthropicMessages([]Message{
		{Role: RoleSystem, Content: "system"},
		{Role: RoleUser, Content: "hello"},
		{Role: RoleAssistant, Content: "hi"},
	}, nil)

	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].Role != "user" {
		t.Fatalf("system fallback role = %q, want user", got[0].Role)
	}
	if got[1].Role != "user" {
		t.Fatalf("user role = %q, want user", got[1].Role)
	}
	if got[2].Role != "assistant" {
		t.Fatalf("assistant role = %q, want assistant", got[2].Role)
	}
}
func TestForcedToolChoiceReachesEveryProvider(t *testing.T) {
	definition := ToolDefinition{Name: "agent_finalize", Description: "finish", Parameters: map[string]any{"type": "object"}}
	req := GenerateRequest{Tools: []ToolDefinition{definition}, ToolChoice: definition.Name}

	choice := anthropicToolChoice(req)
	if choice.OfTool == nil || choice.OfTool.Name != wireToolName(definition.Name) {
		t.Fatalf("anthropic tool choice=%#v", choice)
	}
	if auto := anthropicToolChoice(GenerateRequest{Tools: req.Tools}); auto.OfAuto == nil {
		t.Fatalf("anthropic default tool choice=%#v", auto)
	}

	config := geminiToolConfig(req)
	if config == nil || config.FunctionCallingConfig == nil ||
		config.FunctionCallingConfig.Mode != "ANY" ||
		len(config.FunctionCallingConfig.AllowedFunctionNames) != 1 ||
		config.FunctionCallingConfig.AllowedFunctionNames[0] != wireToolName(definition.Name) {
		t.Fatalf("gemini tool config=%#v", config)
	}
	if auto := geminiToolConfig(GenerateRequest{Tools: req.Tools}); auto != nil {
		t.Fatalf("gemini default tool config=%#v", auto)
	}

	responseChoice := openAIResponseToolChoice(req)
	if responseChoice.OfFunctionTool == nil || responseChoice.OfFunctionTool.Name != wireToolName(definition.Name) {
		t.Fatalf("responses tool choice=%#v", responseChoice)
	}
	chatChoice, _ := openAIChatToolChoice(req).(map[string]any)
	function, _ := chatChoice["function"].(map[string]any)
	if chatChoice["type"] != "function" || function["name"] != wireToolName(definition.Name) {
		t.Fatalf("chat tool choice=%#v", chatChoice)
	}
	if auto := openAIChatToolChoice(GenerateRequest{Tools: req.Tools}); auto != nil {
		t.Fatalf("chat default tool choice=%#v", auto)
	}
}

func TestAnthropicCachesStablePrefix(t *testing.T) {
	tools := anthropicTools([]ToolDefinition{
		{Name: "lookup", Parameters: map[string]any{"type": "object"}},
		{Name: "agent_finalize", Parameters: map[string]any{"type": "object"}},
	})
	if len(tools) != 2 {
		t.Fatalf("tools=%#v", tools)
	}
	if tools[1].OfTool.CacheControl.Type != "ephemeral" {
		t.Fatalf("last tool must carry the cache breakpoint: %#v", tools[1].OfTool.CacheControl)
	}
	if tools[0].OfTool.CacheControl.Type == "ephemeral" {
		t.Fatalf("cache breakpoint must sit on the last tool only: %#v", tools[0].OfTool.CacheControl)
	}

	converted := anthropicMessages([]Message{
		{Role: RoleUser, Content: "第一轮"},
		{Role: RoleAssistant, Content: "第一轮回复", CacheBreakpoint: true},
		{Role: RoleUser, Content: "第二轮"},
	}, nil)
	if len(converted) != 3 {
		t.Fatalf("messages=%#v", converted)
	}
	if control := converted[1].Content[0].GetCacheControl(); control == nil || control.Type != "ephemeral" {
		t.Fatalf("marked message cache control=%#v", converted[1].Content[0])
	}
	if control := converted[2].Content[0].GetCacheControl(); control != nil && control.Type == "ephemeral" {
		t.Fatalf("unmarked message must not be cached: %#v", converted[2].Content[0])
	}
}

// TestTrailingSystemMessagesStayInPlace 覆盖前缀缓存的关键约束：历史之后的 system
// 消息（时钟、发言者身份）必须留在原位，而不是被并进开头的 system 字段。
func TestTrailingSystemMessagesStayInPlace(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: "人设"},
		{Role: RoleUser, Content: "历史 1"},
		{Role: RoleAssistant, Content: "回复 1"},
		{Role: RoleSystem, Content: "当前运行时钟：2026-09-03 12:00:00"},
		{Role: RoleUser, Content: "当前消息"},
	}
	system, chat := splitSystemPrompt(messages)
	if system != "人设" {
		t.Fatalf("system = %q", system)
	}

	converted := anthropicMessages(chat, nil)
	if len(converted) != 4 {
		t.Fatalf("anthropic messages=%#v", converted)
	}
	clock := converted[2]
	if clock.Role != anthropic.MessageParamRoleUser {
		t.Fatalf("anthropic inline system role=%q", clock.Role)
	}
	if text := clock.Content[0].OfText; text == nil || !strings.HasPrefix(text.Text, inlineSystemPromptPrefix) || !strings.Contains(text.Text, "当前运行时钟") {
		t.Fatalf("anthropic inline system text=%#v", clock.Content[0])
	}

	contents := geminiContents(chat, nil)
	if len(contents) != 4 || contents[2].Role != genai.RoleUser || !strings.HasPrefix(contents[2].Parts[0].Text, inlineSystemPromptPrefix) {
		t.Fatalf("gemini contents=%#v", contents)
	}

	input := openAIResponsesInput(chat, nil)
	if len(input) != 4 {
		t.Fatalf("responses input=%#v", input)
	}
	// 历史之后的 system 会被 OpenAI 兼容链路提到队首，把改动过的时钟又放回前缀里，
	// 历史因此每轮作废（实测见 inlineTrailingSystemMessages）。这里必须落成带标记的
	// user 消息，位置不动。
	encoded, err := json.Marshal(input[2])
	if err != nil {
		t.Fatal(err)
	}
	// JSON 会把前缀里的换行转义，所以只比对标记本身。
	marker := strings.TrimSpace(inlineSystemPromptPrefix)
	if strings.Contains(string(encoded), `"role":"system"`) || !strings.Contains(string(encoded), marker) {
		t.Fatalf("responses inline system item=%s", encoded)
	}

	chatMessages := openAIChatCompletionMessages(messages, nil)
	if len(chatMessages) != 5 {
		t.Fatalf("chat completion messages=%#v", chatMessages)
	}
	if chatMessages[0].Role != "system" || chatMessages[0].Content != "人设" {
		t.Fatalf("leading system must stay a system message: %#v", chatMessages[0])
	}
	if chatMessages[3].Role != "user" || chatMessages[3].Content != inlineSystemPromptPrefix+"当前运行时钟：2026-09-03 12:00:00" {
		t.Fatalf("trailing system message=%#v", chatMessages[3])
	}
	// 转换不得改动调用方的切片：探针和预算层还会再读一遍同一批消息。
	if messages[3].Role != RoleSystem {
		t.Fatalf("caller messages were mutated: %#v", messages[3])
	}
}

// TestTrailingSystemMessagesStayOutOfLeadingSystemWithoutHistory 验证在无历史、无前置
// volatile 消息的首轮里，显式标为 TrailingSystem 的逐轮系统提示（发言者状态、时钟）
// 不会被并进开头的静态 system 段，保证各适配层首轮与续接轮的静态前缀逐字一致。
func TestTrailingSystemMessagesStayOutOfLeadingSystemWithoutHistory(t *testing.T) {
	messages := []Message{
		{Role: RoleSystem, Content: "固定协议"},
		{Role: RoleSystem, Content: "固定人设"},
		{Role: RoleSystem, Content: "当前发言者：路人甲", TrailingSystem: true},
		{Role: RoleSystem, Content: "当前运行时钟：2026-09-03 12:00:00", TrailingSystem: true},
		{Role: RoleUser, Content: "当前消息"},
	}
	system, chat := splitSystemPrompt(messages)
	if system != "固定协议\n\n固定人设" {
		t.Fatalf("system = %q", system)
	}
	if len(chat) != 3 || chat[0].Content != "当前发言者：路人甲" || chat[1].Content != "当前运行时钟：2026-09-03 12:00:00" || chat[2].Content != "当前消息" {
		t.Fatalf("chat = %#v", chat)
	}
	inlined := inlineTrailingSystemMessages(messages)
	if inlined[0].Role != RoleSystem || inlined[1].Role != RoleSystem {
		t.Fatalf("leading system messages altered: %#v", inlined[:2])
	}
	if inlined[2].Role != RoleUser || !strings.HasPrefix(inlined[2].Content, inlineSystemPromptPrefix) {
		t.Fatalf("first trailing system not inlined: %#v", inlined[2])
	}
	if inlined[3].Role != RoleUser || !strings.HasPrefix(inlined[3].Content, inlineSystemPromptPrefix) {
		t.Fatalf("second trailing system not inlined: %#v", inlined[3])
	}
}

func TestLoadedContractsStayAfterStablePrefixOnWire(t *testing.T) {
	for _, shape := range []string{"history", "no_history", "current_only"} {
		t.Run(shape, func(t *testing.T) {
			messages := []Message{{Role: RoleSystem, Content: "fixed-agent", Priority: MessagePrioritySystem}}
			wantSystem := "fixed-agent"
			if shape != "current_only" {
				messages = append(messages, Message{Role: RoleSystem, Content: "fixed-persona", Priority: MessagePrioritySystem})
				wantSystem += "\n\nfixed-persona"
			}
			if shape == "history" {
				messages = append(messages,
					Message{Role: RoleUser, Content: "history-question"},
					Message{Role: RoleAssistant, Content: "history-answer", CacheBreakpoint: true})
			}
			messages = append(messages,
				Message{Role: RoleUser, Content: inlineSystemPromptPrefix + "loaded-contract-alpha", Priority: MessagePrioritySystem},
				Message{Role: RoleSystem, Content: "runtime-clock", Priority: MessagePrioritySystem},
				Message{Role: RoleUser, Content: "current-input", Priority: MessagePriorityCurrent, CacheBreakpoint: true})
			original, _ := json.Marshal(messages)
			system, chat := splitSystemPrompt(messages)
			if system != wantSystem {
				t.Fatalf("contracts were hoisted into system: %q", system)
			}
			for name, convert := range map[string]func([]Message) any{
				"anthropic":        func(input []Message) any { _, chat := splitSystemPrompt(input); return anthropicMessages(chat, nil) },
				"gemini":           func(input []Message) any { _, chat := splitSystemPrompt(input); return geminiContents(chat, nil) },
				"responses":        func(input []Message) any { _, chat := splitSystemPrompt(input); return openAIResponsesInput(chat, nil) },
				"chat_completions": func(input []Message) any { return openAIChatCompletionMessages(input, nil) },
			} {
				t.Run(name, func(t *testing.T) {
					wire, err := json.Marshal(convert(messages))
					if err != nil {
						t.Fatal(err)
					}
					wantOrder := []string{"loaded-contract-alpha", "runtime-clock", "current-input"}
					if shape == "history" {
						wantOrder = append([]string{"history-question", "history-answer"}, wantOrder...)
					}
					previous := -1
					for _, marker := range wantOrder {
						index := strings.Index(string(wire), marker)
						if index <= previous {
							t.Fatalf("wire order lost at %q: %s", marker, wire)
						}
						previous = index
					}
					if strings.Count(string(wire), strings.TrimSpace(inlineSystemPromptPrefix)) != 2 {
						t.Fatalf("contract/clock inline markers missing or duplicated: %s", wire)
					}
					changed := append([]Message(nil), messages...)
					changed[len(changed)-3].Content = inlineSystemPromptPrefix + "loaded-contract-beta"
					next, err := json.Marshal(convert(changed))
					if err != nil {
						t.Fatal(err)
					}
					beforeTail := strings.Index(string(wire), "loaded-contract-alpha")
					afterTail := strings.Index(string(next), "loaded-contract-beta")
					if beforeTail < 0 || afterTail < 0 || string(wire[:beforeTail]) != string(next[:afterTail]) {
						t.Fatal("changing contracts invalidated stable wire prefix")
					}
				})
			}
			converted := anthropicMessages(chat, nil)
			if shape == "history" {
				if control := converted[1].Content[0].GetCacheControl(); control == nil || control.Type != "ephemeral" {
					t.Fatal("stable history cache breakpoint lost on wire")
				}
			}
			tail := converted[len(converted)-3]
			control := tail.Content[0].GetCacheControl()
			if tail.Role != anthropic.MessageParamRoleUser || (control != nil && control.Type == "ephemeral") {
				t.Fatalf("contract must be an uncached user tail: %#v", tail)
			}
			if after, _ := json.Marshal(messages); string(after) != string(original) {
				t.Fatal("adapters mutated caller messages")
			}
		})
	}
}

func TestStrictToolSchemaRewritesOptionalArguments(t *testing.T) {
	plain := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"content":    map[string]any{"type": "string"},
			"task_state": map[string]any{"type": "string", "enum": []string{"pending"}},
			"claims": map[string]any{"type": "array", "items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string"},
				},
				"required":             []string{"id"},
				"additionalProperties": false,
			}},
		},
		"required":             []string{"claims"},
		"additionalProperties": false,
	}
	strict := strictToolSchema(plain)

	if names := schemaRequiredNames(strict); len(names) != 3 {
		t.Fatalf("strict schema must require every property: %#v", names)
	}
	properties, _ := strict["properties"].(map[string]any)
	content, _ := properties["content"].(map[string]any)
	types, _ := content["type"].([]any)
	if len(types) != 2 || types[0] != "string" || types[1] != "null" {
		t.Fatalf("optional property was not widened: %#v", content)
	}
	taskState, _ := properties["task_state"].(map[string]any)
	enum, _ := taskState["enum"].([]any)
	if len(enum) != 2 || enum[0] != "pending" || enum[1] != nil {
		t.Fatalf("widened enum must admit null: %#v", taskState)
	}
	// Nested item schemas are rewritten too, otherwise the array elements stay
	// outside the grammar.
	claims, _ := properties["claims"].(map[string]any)
	items, _ := claims["items"].(map[string]any)
	if names := schemaRequiredNames(items); len(names) != 2 {
		t.Fatalf("array items were not rewritten: %#v", items)
	}
	// The caller's schema must not be mutated: other providers keep seeing the
	// genuinely optional form.
	if names := schemaRequiredNames(plain); len(names) != 1 {
		t.Fatalf("original schema was mutated: %#v", plain)
	}
}

func TestOpenAICompatibleRetriesOnceWhenGatewayRejectsStrictTools(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		requests = append(requests, body)
		tools, _ := body["tools"].([]any)
		first, _ := tools[0].(map[string]any)
		function, _ := first["function"].(map[string]any)
		if function["strict"] == true {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema: strict is not supported","type":"invalid_request_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat_test","model":"test","choices":[{"message":{"role":"assistant","content":"降级后仍然可用"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "test",
	}, server.Client())
	request := GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Tools: []ToolDefinition{{
			Name:   "agent_finalize",
			Strict: true,
			Parameters: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{"content": map[string]any{"type": "string"}},
				"additionalProperties": false,
			},
		}},
	}
	resp, err := client.Generate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "降级后仍然可用" || len(requests) != 2 {
		t.Fatalf("response=%#v requests=%d", resp, len(requests))
	}

	// The downgrade is remembered, so the next turn does not pay for the
	// rejected attempt again.
	if _, err := client.Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 3 {
		t.Fatalf("strict downgrade was not remembered: requests=%d", len(requests))
	}
	last, _ := requests[2]["tools"].([]any)
	lastTool, _ := last[0].(map[string]any)
	lastFunction, _ := lastTool["function"].(map[string]any)
	if lastFunction["strict"] == true {
		t.Fatalf("strict was sent again after the downgrade: %#v", lastFunction)
	}
}

func TestDeferredExecuteEnvelopeRoundTripsAcrossProviders(t *testing.T) {
	definition := ToolDefinition{Name: "tools_execute", Parameters: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "input": map[string]any{"type": "object"}}}}
	definitions := []ToolDefinition{definition}
	for _, failed := range []bool{false, true} {
		messages := []Message{
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call-584", Name: "tools_execute", Arguments: map[string]any{"name": "mcp__demo__strict", "input": map[string]any{"chartType": 3}}}}},
			{Role: RoleTool, ToolCallID: "call-584", ToolName: "tools_execute", ToolError: failed, Content: "tool observation"},
		}
		conversions := map[string]any{
			"chat":      openAIChatCompletionMessages(messages, definitions),
			"responses": openAIResponsesInput(messages, definitions),
			"gemini":    geminiContents(messages, definitions),
			"anthropic": anthropicMessages(messages, definitions),
		}
		for provider, converted := range conversions {
			t.Run(fmt.Sprintf("%s/error=%v", provider, failed), func(t *testing.T) {
				raw, err := json.Marshal(converted)
				if err != nil {
					t.Fatal(err)
				}
				text := string(raw)
				if strings.Count(text, "call-584") != 2 || !strings.Contains(text, wireToolName("tools_execute")) || !strings.Contains(text, "mcp__demo__strict") || !strings.Contains(text, "chartType") {
					t.Fatalf("envelope or pairing lost: %s", text)
				}
			})
		}
	}
}

// 思考模式的模型（deepseek-reasoner 一类）只接受 tool_choice=auto，强制指定收尾
// 工具会被 400 拒掉。降级重发一次，并记住这个端点。
func TestOpenAICompatibleRetriesOnceWhenGatewayRejectsForcedToolChoice(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		if body["tool_choice"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Thinking mode does not support this tool_choice","type":"invalid_request_error","code":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chat_test","model":"test","choices":[{"message":{"role":"assistant","content":"降级后仍然可用"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "test",
	}, server.Client())
	request := GenerateRequest{
		Messages:   []Message{{Role: RoleUser, Content: "hi"}},
		ToolChoice: "agent_finalize",
		Tools: []ToolDefinition{{
			Name:       "agent_finalize",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{"content": map[string]any{"type": "string"}}},
		}},
	}
	resp, err := client.Generate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "降级后仍然可用" || len(requests) != 2 {
		t.Fatalf("response=%#v requests=%d", resp, len(requests))
	}
	if requests[1]["tool_choice"] != nil {
		t.Fatalf("tool_choice was not dropped on retry: %#v", requests[1]["tool_choice"])
	}
	if tools, _ := requests[1]["tools"].([]any); len(tools) != 1 {
		t.Fatalf("tools were dropped along with tool_choice: %#v", requests[1]["tools"])
	}

	if _, err := client.Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 3 || requests[2]["tool_choice"] != nil {
		t.Fatalf("the tool_choice downgrade was not remembered: requests=%d", len(requests))
	}
}

// 普通的 400 不该被当成 tool_choice 被拒，否则会白白多发一次请求。
func TestOpenAICompatibleKeepsForcedToolChoiceOnUnrelatedBadRequest(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"context length exceeded","type":"invalid_request_error"}}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "test",
	}, server.Client())
	_, err := client.Generate(context.Background(), GenerateRequest{
		Messages:   []Message{{Role: RoleUser, Content: "hi"}},
		ToolChoice: "agent_finalize",
		Tools:      []ToolDefinition{{Name: "agent_finalize", Parameters: map[string]any{"type": "object"}}},
	})
	if err == nil {
		t.Fatal("Generate error = nil, want the upstream 400")
	}
	if requests != 1 {
		t.Fatalf("requests=%d, want no tool_choice downgrade", requests)
	}
}

// 被拒的字段不止一个时，梯子按顺序逐个摘掉，每个字段只摘一次：N 个被拒字段
// 最多 N 次重试，不会重发没变过的请求，也不会绕圈。
func TestOpenAICompatibleChainsParameterDowngrades(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		if body["tool_choice"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Thinking mode does not support this tool_choice","type":"invalid_request_error"}}`))
			return
		}
		tools, _ := body["tools"].([]any)
		first, _ := tools[0].(map[string]any)
		function, _ := first["function"].(map[string]any)
		if function["strict"] == true {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid schema: strict is not supported","type":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chat_test","model":"test","choices":[{"message":{"role":"assistant","content":"两级降级后仍然可用"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	client := newOpenAICompatibleClient(ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "test",
	}, server.Client())
	request := GenerateRequest{
		Messages:   []Message{{Role: RoleUser, Content: "hi"}},
		ToolChoice: "agent_finalize",
		Tools: []ToolDefinition{{
			Name:       "agent_finalize",
			Strict:     true,
			Parameters: map[string]any{"type": "object", "properties": map[string]any{"content": map[string]any{"type": "string"}}, "additionalProperties": false},
		}},
	}
	resp, err := client.Generate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "两级降级后仍然可用" || len(requests) != 3 {
		t.Fatalf("response=%#v requests=%d, want one retry per rejected field", resp, len(requests))
	}

	// 两条结论都被记住了，下一轮一次就过。
	if _, err := client.Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 4 {
		t.Fatalf("the downgrades were not remembered: requests=%d", len(requests))
	}
}

// 每回复一条消息都会新建一遍 client，所以降级结论必须记在进程级：同一端点同一
// 模型的下一个 client 直接按降级后的请求发，不再重复吃 400；换个模型则重新学。
func TestParameterDowngradeIsRememberedAcrossClients(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("Decode request body error = %v", err)
		}
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		if body["tool_choice"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Thinking mode does not support this tool_choice","type":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chat_test","model":"test","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "thinking-model",
	}
	request := GenerateRequest{
		Messages:   []Message{{Role: RoleUser, Content: "hi"}},
		ToolChoice: "agent_finalize",
		Tools:      []ToolDefinition{{Name: "agent_finalize", Parameters: map[string]any{"type": "object"}}},
	}
	if _, err := newOpenAICompatibleClient(cfg, server.Client()).Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 {
		t.Fatalf("requests=%d, want the rejected attempt plus the downgraded retry", len(requests))
	}

	// 新 client，同一端点同一模型：一次就过。
	if _, err := newOpenAICompatibleClient(cfg, server.Client()).Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 3 || requests[2]["tool_choice"] != nil {
		t.Fatalf("a fresh client paid for the rejection again: requests=%d", len(requests))
	}

	// 同端点的另一个模型不继承结论：限制是模型级的。
	otherModel := cfg
	otherModel.Model = "chat-model"
	if _, err := newOpenAICompatibleClient(otherModel, server.Client()).Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 5 || requests[3]["tool_choice"] == nil {
		t.Fatalf("another model inherited the downgrade: requests=%d", len(requests))
	}
}

// 严格模式那条只能按状态码判定，会把无关的 400 也认领走。结论要等降级真的救回
// 请求之后才记住，否则一次上下文超限就会把这个端点的严格模式永久停掉。
func TestFailedDowngradeIsNotRemembered(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"context length exceeded","type":"invalid_request_error"}}`))
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider:  ProviderOpenAICompatible,
		APIKey:    "test-key",
		BaseURL:   server.URL + "/v1",
		APIFormat: APIFormatChatCompletions,
		Model:     "test",
	}
	request := GenerateRequest{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Tools: []ToolDefinition{{
			Name:       "agent_finalize",
			Strict:     true,
			Parameters: map[string]any{"type": "object", "additionalProperties": false},
		}},
	}
	// 第一次：被无关的 400 拖着摘了一次 strict，重试仍然失败。
	if _, err := newOpenAICompatibleClient(cfg, server.Client()).Generate(context.Background(), request); err == nil {
		t.Fatal("Generate error = nil, want the upstream 400")
	}
	if requests != 2 {
		t.Fatalf("requests=%d, want the original attempt plus one downgraded retry", requests)
	}

	// 降级没救回来，所以什么都不该记住：下一个 client 仍然按严格模式发。
	requests = 0
	if _, err := newOpenAICompatibleClient(cfg, server.Client()).Generate(context.Background(), request); err == nil {
		t.Fatal("Generate error = nil, want the upstream 400")
	}
	if requests != 2 {
		t.Fatalf("a failed downgrade was remembered: requests=%d", requests)
	}
}

func TestOpenAIImageBackgroundOnlyForGPTImageModels(t *testing.T) {
	for model, want := range map[string]string{
		"gpt-image-2":          "opaque",
		"openai/GPT-Image-1.5": "opaque",
		"dall-e-3":             "",
		"flux-kontext-pro":     "",
	} {
		if got := openAIImageBackground(model); got != want {
			t.Fatalf("openAIImageBackground(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestResponsesInputBoundsToolCallIDs(t *testing.T) {
	// 生产历史中的 Devin ID：dv_ + Base64(tools_execute:0#<32 位标识>)。
	const productionID = "dv_dG9vbHNfZXhlY3V0ZTowIzNlYTNlMTg2NzRjNTQ2NGU5MDAzMTVjMjM1NzMyOGYy"
	for _, id := range []string{"call_short", strings.Repeat("x", 48), strings.Repeat("x", 49), strings.Repeat("x", 64), productionID, strings.Repeat("x", 64) + "a", strings.Repeat("x", 64) + "b"} {
		for _, mode := range []string{"tool_calls", "native", "item_alias", "missing_call_id"} {
			t.Run(fmt.Sprintf("%s/%s", mode, id), func(t *testing.T) {
				call := Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: id, Name: "lookup", Arguments: map[string]any{}}}}
				resultID := id
				if mode != "tool_calls" {
					itemID := "fc_example"
					raw := map[string]any{"type": "function_call", "id": itemID, "call_id": id, "name": "lookup", "arguments": "{}", "status": "completed"}
					if mode == "item_alias" {
						resultID = itemID
					}
					if mode == "missing_call_id" {
						delete(raw, "call_id")
						raw["id"] = id
					}
					encoded, err := json.Marshal(raw)
					if err != nil {
						t.Fatal(err)
					}
					call.ResponsesOutput = []json.RawMessage{encoded}
				}
				messages := []Message{call, {Role: RoleTool, ToolCallID: resultID, Content: "result"}}
				original, _ := json.Marshal(messages)
				input := openAIResponsesInput(messages, nil)
				if len(input) != 2 {
					t.Fatalf("lost pair: %#v", input)
				}
				var ids []string
				for _, item := range input {
					b, err := json.Marshal(item)
					if err != nil {
						t.Fatal(err)
					}
					var v map[string]any
					if err := json.Unmarshal(b, &v); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, v["call_id"].(string))
				}
				if ids[0] != ids[1] || len(ids[0]) > 48 || ids[0] == "" {
					t.Fatalf("invalid pair IDs: %v", ids)
				}
				if len(id) <= 48 && ids[0] != id {
					t.Fatalf("short ID changed: %q", ids[0])
				}
				if len(id) > 48 && len(ids[0]) != 48 {
					t.Fatalf("mapped ID length = %d, want 48", len(ids[0]))
				}
				again, _ := json.Marshal(openAIResponsesInput(messages, nil))
				first, _ := json.Marshal(input)
				if string(again) != string(first) {
					t.Fatal("mapping is not stable")
				}
				after, _ := json.Marshal(messages)
				if string(after) != string(original) {
					t.Fatal("input history was mutated")
				}
			})
		}
	}
	if responsesFunctionCallID(strings.Repeat("x", 64)+"a") == responsesFunctionCallID(strings.Repeat("x", 64)+"b") {
		t.Fatal("IDs sharing a long prefix collided")
	}
}

func TestToolRequestsDoNotDisableParallelToolCalls(t *testing.T) {
	tools := []ToolDefinition{{Name: "lookup", Parameters: map[string]any{"type": "object"}}}

	// Anthropic: 不再强制关闭 parallel tool use。
	for _, choice := range []string{"", "lookup"} {
		data, err := json.Marshal(anthropicToolChoice(GenerateRequest{Tools: tools, ToolChoice: choice}))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "disable_parallel_tool_use") {
			t.Fatalf("choice=%q unexpectedly disabled parallel tool use: %s", choice, data)
		}
	}

	// OpenAI-compatible Chat Completions（非流式与流式）和 Responses API 都不再强制发送 parallel_tool_calls:false。
	var capturedBodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capturedBodies = append(capturedBodies, string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			if stream, _ := req["stream"].(bool); stream {
				writeChatEvents(w, `{"model":"test","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_1","model":"test","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	req := GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}, Tools: tools}
	chatClient, err := NewClient(ProviderConfig{Provider: ProviderOpenAICompatible, APIKey: "k", Model: "test", BaseURL: server.URL + "/v1", APIFormat: APIFormatChatCompletions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chatClient.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	stream, err := chatClient.(*openAICompatibleClient).Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for range stream {
	}
	respClient, err := NewClient(ProviderConfig{Provider: ProviderOpenAICompatible, APIKey: "k", Model: "test", BaseURL: server.URL + "/v1", APIFormat: APIFormatResponses})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := respClient.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(capturedBodies) != 3 {
		t.Fatalf("captured %d requests, want 3", len(capturedBodies))
	}
	for i, body := range capturedBodies {
		if strings.Contains(body, "parallel_tool_calls") {
			t.Fatalf("request %d unexpectedly sent parallel_tool_calls: %s", i, body)
		}
	}
}
