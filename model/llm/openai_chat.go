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
	"strings"
	"time"
)

type openAIChatCompletionRequest struct {
	PromptCacheKey  string                        `json:"prompt_cache_key,omitempty"`
	StreamOptions   map[string]bool               `json:"stream_options,omitempty"`
	Model           string                        `json:"model"`
	Messages        []openAIChatCompletionMessage `json:"messages"`
	Temperature     *float64                      `json:"temperature,omitempty"`
	ReasoningEffort string                        `json:"reasoning_effort,omitempty"`
	Thinking        *openAIChatThinking           `json:"thinking,omitempty"`
	MaxTokens       int64                         `json:"max_tokens,omitempty"`
	Stream          bool                          `json:"stream"`
	Tools           []openAIChatTool              `json:"tools,omitempty"`
	ToolChoice      any                           `json:"tool_choice,omitempty"`
}

// openAIChatThinking 是 DeepSeek 的思考开关。它的 reasoning_effort 只认
// low/high/max，关思考要靠 thinking.type=disabled。
type openAIChatThinking struct {
	Type string `json:"type"`
}

// reasoningPlan 算出这次请求的思考参数按什么方式发，见 model_overrides.go。
func (c *openAICompatibleClient) reasoningPlan(req GenerateRequest) reasoningPlan {
	return c.cfg.reasoningPlanFor(c.cfg.Provider, c.cfg.APIFormatWithDefault(), req.Model, req.ReasoningEffort)
}

// marshalWithReasoning 序列化 Chat Completions 请求，再合并模型手动设置的思考字段。
func (c *openAICompatibleClient) marshalWithReasoning(params openAIChatCompletionRequest, req GenerateRequest) ([]byte, error) {
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return applyJSONPatch(body, c.reasoningPlan(req).patch)
}

// chatCompletionReasoning 把统一的 reasoning_effort 翻成 Chat Completions 的字段。
// DeepSeek 要改写：none 换成关闭思考；其余档位折算后同时显式打开思考，否则
// 默认不思考的模型（如 deepseek-chat）只收到档位也不会思考。其他端点原样发。
// 模型手动选了发送方式时这里什么都不发，字段由 marshalWithReasoning 合并进请求体。
func (c *openAICompatibleClient) chatCompletionReasoning(req GenerateRequest) (string, *openAIChatThinking) {
	if !c.reasoningPlan(req).auto() {
		return "", nil
	}
	if req.ReasoningEffort == "" || !isDeepSeekTarget(c.cfg, req.Model) {
		return req.ReasoningEffort, nil
	}
	if req.ReasoningEffort == "none" {
		return "", &openAIChatThinking{Type: "disabled"}
	}
	if effort, ok := deepSeekReasoningEffort[req.ReasoningEffort]; ok {
		return effort, &openAIChatThinking{Type: "enabled"}
	}
	return req.ReasoningEffort, nil
}

type openAIChatTool struct {
	Type     string                 `json:"type"`
	Function openAIChatToolFunction `json:"function"`
}

type openAIChatToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
	Strict      bool           `json:"strict,omitempty"`
}

type openAIChatCompletionMessage struct {
	Role             string               `json:"role"`
	Content          any                  `json:"content,omitempty"`
	ToolCalls        []openAIChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string               `json:"tool_call_id,omitempty"`
	ReasoningContent *string              `json:"reasoning_content,omitempty"`
}

type openAIChatToolCall struct {
	ID       string                     `json:"id"`
	Type     string                     `json:"type"`
	Function openAIChatToolCallFunction `json:"function"`
}

type openAIChatToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAIChatCompletionContentPart struct {
	Type       string                               `json:"type"`
	Text       string                               `json:"text,omitempty"`
	ImageURL   *openAIChatCompletionImageURLContent `json:"image_url,omitempty"`
	InputAudio *openAIChatCompletionInputAudio      `json:"input_audio,omitempty"`
}

type openAIChatCompletionImageURLContent struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type openAIChatCompletionInputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

// generateChatCompletion 使用 Chat Completions API 生成回复。
func (c *openAICompatibleClient) generateChatCompletion(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	params := openAIChatCompletionRequest{
		PromptCacheKey: req.PromptCacheKey,
		Model:          req.Model,
		Messages:       openAIChatCompletionMessages(req.Messages, req.Tools),
		Temperature:    req.Temperature,
		MaxTokens:      req.MaxOutputTokens,
		Stream:         false,
		Tools:          openAIChatTools(req.Tools),
		ToolChoice:     openAIChatToolChoice(req),
	}
	params.ReasoningEffort, params.Thinking = c.chatCompletionReasoning(req)
	body, err := c.marshalWithReasoning(params, req)
	if err != nil {
		return nil, err
	}
	httpReq, err := c.newOpenAIRequest(ctx, "chat/completions", body, req.PromptCacheKey)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")

	resp, cancelRequest, err := c.doChatCompletionRequest(ctx, httpReq)
	if err != nil {
		return nil, err
	}
	defer cancelRequest()
	defer resp.Body.Close()
	capture := &openAIErrorCapture{}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var errBody []byte
		if err := readOpenAIResponseBodyWithIdleTimeout(ctx, resp.Body, c.cfg.Timeout, "response body", func(reader io.Reader) error {
			var readErr error
			errBody, readErr = io.ReadAll(io.LimitReader(reader, 1<<20))
			return readErr
		}); err != nil {
			return nil, err
		}
		capture.statusCode = resp.StatusCode
		capture.body = string(errBody)
		capture.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, openAICompatibleError(fmt.Errorf("openai-compatible chat completions failed"), capture)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		result, err := decodeOpenAITextEventStreamWithIdleTimeout(ctx, resp.Body, c.cfg.Timeout)
		if err != nil {
			return nil, err
		}
		if result.Text == "" {
			return nil, openAIChatCompletionTextError(result.Diagnostics)
		}
		return &GenerateResponse{Provider: ProviderOpenAIChat, Model: req.Model, Text: result.Text, Usage: result.Usage}, nil
	}

	var payload map[string]any
	if err := readOpenAIResponseBodyWithIdleTimeout(ctx, resp.Body, c.cfg.Timeout, "response body", func(reader io.Reader) error {
		return json.NewDecoder(reader).Decode(&payload)
	}); err != nil {
		return nil, err
	}
	if message := streamErrorMessage(payload); message != "" {
		return nil, errors.New(message)
	}
	result := chatCompletionResultFromPayload(payload)
	text := strings.TrimSpace(result.Text())
	toolCalls, err := openAIChatToolCallsFromPayload(payload, req.Tools)
	if err != nil {
		return nil, err
	}
	if text == "" && len(toolCalls) == 0 {
		return nil, openAIChatCompletionTextError(openAIChatCompletionDiagnostics{
			FinishReasons: result.FinishReasons,
			ReasoningSeen: result.ReasoningSeen,
			RefusalSeen:   result.RefusalSeen,
			ToolCallsSeen: result.ToolCallsSeen,
			FunctionSeen:  result.FunctionSeen,
			Usage:         usageFromPayload(payload["usage"]),
		})
	}
	return &GenerateResponse{
		Provider:         ProviderOpenAIChat,
		Model:            firstNonEmptyString(stringField(payload, "model"), req.Model),
		Text:             text,
		ToolCalls:        toolCalls,
		ReasoningContent: chatReasoningContent(payload),
		Usage:            usageFromPayload(payload["usage"]),
	}, nil
}

// doChatCompletionRequest removes http.Client's whole-request timeout and
// applies the configured timeout only while waiting for response headers.
func (c *openAICompatibleClient) doChatCompletionRequest(ctx context.Context, req *http.Request) (*http.Response, context.CancelFunc, error) {
	client := *c.httpClient
	client.Timeout = 0
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		resp, err := client.Do(req)
		return resp, func() {}, err
	}

	requestCtx, cancel := context.WithCancel(ctx)
	timerDone := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		cancel()
		close(timerDone)
	})
	resp, err := client.Do(req.Clone(requestCtx))
	if !timer.Stop() {
		<-timerDone
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, func() {}, ctxErr
		}
		return nil, func() {}, fmt.Errorf("llm: response header timeout after %s: %w", timeout, context.DeadlineExceeded)
	}
	if err != nil {
		cancel()
		return nil, func() {}, err
	}
	return resp, cancel, nil
}

func openAIChatCompletionMessages(messages []Message, definitions []ToolDefinition) []openAIChatCompletionMessage {
	out := make([]openAIChatCompletionMessage, 0, len(messages))
	messages = inlineTrailingSystemMessages(messages)
	for _, message := range messages {
		converted := openAIChatCompletionMessage{
			Role:             openAIChatCompletionRole(message.Role),
			Content:          openAIChatCompletionContent(message),
			ToolCallID:       message.ToolCallID,
			ReasoningContent: message.ReasoningContent,
		}
		for _, call := range message.ToolCalls {
			arguments, _ := json.Marshal(call.Arguments)
			converted.ToolCalls = append(converted.ToolCalls, openAIChatToolCall{
				ID: call.ID, Type: "function", Function: openAIChatToolCallFunction{Name: wireToolName(call.Name), Arguments: string(arguments)},
			})
		}
		out = append(out, converted)
	}
	return out
}

func openAIChatCompletionContent(message Message) any {
	if len(message.Parts) == 0 {
		return message.Content
	}
	parts := make([]openAIChatCompletionContentPart, 0, len(message.Parts)+1)
	hasText := false
	for _, part := range message.Parts {
		switch part.Type {
		case ContentPartText:
			if text := strings.TrimSpace(part.Text); text != "" {
				hasText = true
				parts = append(parts, openAIChatCompletionContentPart{Type: "text", Text: text})
			}
		case ContentPartImageURL:
			if imageURL := canonicalModelImageURL(part.ImageURL); imageURL != "" {
				detail := strings.ToLower(strings.TrimSpace(part.Detail))
				if detail != "low" && detail != "high" {
					detail = "auto"
				}
				parts = append(parts, openAIChatCompletionContentPart{
					Type:     "image_url",
					ImageURL: &openAIChatCompletionImageURLContent{URL: imageURL, Detail: detail},
				})
			}
		case ContentPartInputAudio:
			if data := strings.TrimSpace(part.AudioData); data != "" {
				parts = append(parts, openAIChatCompletionContentPart{
					Type:       "input_audio",
					InputAudio: &openAIChatCompletionInputAudio{Data: data, Format: normalizedInputAudioFormat(part.AudioFormat)},
				})
			}
		}
	}
	if !hasText {
		if text := strings.TrimSpace(message.Content); text != "" {
			parts = append([]openAIChatCompletionContentPart{{Type: "text", Text: text}}, parts...)
		}
	}
	if len(parts) == 0 {
		return message.Content
	}
	return parts
}

func openAIChatCompletionRole(role Role) string {
	switch role {
	case RoleSystem:
		return "system"
	case RoleAssistant:
		return "assistant"
	case RoleTool:
		return "tool"
	default:
		return "user"
	}
}

type openAIChatCompletionDiagnostics struct {
	FinishReasons []string
	ReasoningSeen bool
	RefusalSeen   bool
	ToolCallsSeen bool
	FunctionSeen  bool
	Usage         Usage
}

type openAIChatCompletionResult struct {
	DeltaText     string
	FinalText     string
	FinishReasons []string
	ReasoningSeen bool
	RefusalSeen   bool
	ToolCallsSeen bool
	FunctionSeen  bool
	ProtocolSeen  bool
}

func (r openAIChatCompletionResult) Text() string {
	return resolveOpenAIStreamText(r.DeltaText, r.FinalText)
}

func (r openAIChatCompletionResult) HasProtocolData() bool {
	return r.ProtocolSeen || r.DeltaText != "" || r.FinalText != "" || r.ReasoningSeen || r.RefusalSeen || r.ToolCallsSeen || r.FunctionSeen || len(r.FinishReasons) > 0
}

func chatCompletionResultFromPayload(root map[string]any) openAIChatCompletionResult {
	var result openAIChatCompletionResult
	if choices, ok := root["choices"].([]any); ok {
		result.ProtocolSeen = true
		for _, item := range choices {
			choice, ok := item.(map[string]any)
			if !ok {
				continue
			}
			result.FinishReasons = appendOpenAIFinishReasons(result.FinishReasons, stringField(choice, "finish_reason"))
			if delta, ok := choice["delta"].(map[string]any); ok {
				result.DeltaText += openAIContentText(delta["content"])
				result.observeNonTextPayload(delta)
			}
			if message, ok := choice["message"].(map[string]any); ok {
				result.FinalText += openAIContentText(message["content"])
				result.observeNonTextPayload(message)
			}
			if text := openAIContentText(choice["text"]); text != "" {
				result.DeltaText += text
			}
			result.observeNonTextPayload(choice)
		}
	}
	if delta, ok := root["delta"].(map[string]any); ok {
		result.ProtocolSeen = true
		result.DeltaText += openAIContentText(delta["content"])
		result.observeNonTextPayload(delta)
	}
	if message, ok := root["message"].(map[string]any); ok {
		result.ProtocolSeen = true
		result.FinalText += openAIContentText(message["content"])
		result.observeNonTextPayload(message)
	}
	result.FinishReasons = appendOpenAIFinishReasons(result.FinishReasons, stringField(root, "finish_reason"))
	result.observeNonTextPayload(root)
	return result
}

func (r *openAIChatCompletionResult) observeNonTextPayload(values map[string]any) {
	r.ReasoningSeen = r.ReasoningSeen || openAIReasoningSeen(values)
	r.RefusalSeen = r.RefusalSeen || openAIRefusalSeen(values)
	r.ToolCallsSeen = r.ToolCallsSeen || openAIToolCallsSeen(values)
	r.FunctionSeen = r.FunctionSeen || openAIFunctionCallSeen(values)
}

func openAIChatCompletionTextError(diagnostics openAIChatCompletionDiagnostics) error {
	if diagnostics.hasTerminalNoTextOutcome() {
		return &openAICompletionHasNoTextError{diagnostics: diagnostics}
	}
	if diagnostics.hasTruncatedNoTextOutcome() {
		return &openAICompletionTruncatedNoTextError{diagnostics: diagnostics}
	}
	return emptyOpenAIChatCompletionError(diagnostics)
}

func (d openAIChatCompletionDiagnostics) hasTerminalNoTextOutcome() bool {
	if d.RefusalSeen || d.ToolCallsSeen || d.FunctionSeen {
		return true
	}
	for _, reason := range d.FinishReasons {
		switch reason {
		case "content_filter", "tool_calls", "function_call":
			return true
		}
	}
	return false
}

func (d openAIChatCompletionDiagnostics) hasTruncatedNoTextOutcome() bool {
	if d.ReasoningSeen {
		return true
	}
	for _, reason := range d.FinishReasons {
		switch reason {
		case "length", "max_tokens":
			return true
		}
	}
	return false
}

func emptyOpenAIChatCompletionError(diagnostics openAIChatCompletionDiagnostics) error {
	return &openAICompletionEmptyError{diagnostics: diagnostics}
}

func formatOpenAIChatCompletionDiagnostics(diagnostics openAIChatCompletionDiagnostics) string {
	finishReason := "none"
	if len(diagnostics.FinishReasons) > 0 {
		finishReason = strings.Join(diagnostics.FinishReasons, ",")
	}
	return fmt.Sprintf(
		"(finish_reason=%s reasoning_seen=%t refusal_seen=%t tool_calls_seen=%t function_call_seen=%t usage={input_tokens:%d output_tokens:%d total_tokens:%d})",
		finishReason,
		diagnostics.ReasoningSeen,
		diagnostics.RefusalSeen,
		diagnostics.ToolCallsSeen,
		diagnostics.FunctionSeen,
		diagnostics.Usage.InputTokens,
		diagnostics.Usage.OutputTokens,
		diagnostics.Usage.TotalTokens,
	)
}

// openAIChatToolChoice 生成 Chat Completions 的 tool_choice。第三方兼容网关对该
// 字段支持不一，因此只在明确指定工具时才发送。
func openAIChatToolChoice(req GenerateRequest) any {
	name := strings.TrimSpace(req.ToolChoice)
	if len(req.Tools) == 0 || name == "" {
		return nil
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": wireToolName(name)}}
}

func openAIChatTools(definitions []ToolDefinition) []openAIChatTool {
	tools := make([]openAIChatTool, 0, len(definitions))
	for _, definition := range strictToolDefinitions(definitions) {
		tools = append(tools, openAIChatTool{Type: "function", Function: openAIChatToolFunction{
			Name: wireToolName(definition.Name), Description: definition.Description, Parameters: definition.Parameters, Strict: definition.Strict,
		}})
	}
	return tools
}

func openAIChatToolCallsFromPayload(payload map[string]any, definitions []ToolDefinition) ([]ToolCall, error) {
	choices, _ := payload["choices"].([]any)
	var calls []ToolCall
	for _, choice := range choices {
		choiceMap, _ := choice.(map[string]any)
		message, _ := choiceMap["message"].(map[string]any)
		rawCalls, _ := message["tool_calls"].([]any)
		for _, rawCall := range rawCalls {
			callMap, _ := rawCall.(map[string]any)
			function, _ := callMap["function"].(map[string]any)
			name, _ := function["name"].(string)
			if strings.TrimSpace(name) == "" {
				continue
			}
			arguments := map[string]any{}
			if value := function["arguments"]; value != nil {
				encoded, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("llm: tool arguments must be a JSON string")
				}
				if strings.TrimSpace(encoded) != "" {
					if err := json.Unmarshal([]byte(encoded), &arguments); err != nil || arguments == nil {
						return nil, fmt.Errorf("llm: invalid tool arguments for %s", name)
					}
				}
			}
			id, _ := callMap["id"].(string)
			calls = append(calls, ToolCall{ID: id, Name: nativeToolName(name, definitions), Arguments: arguments})
		}
	}
	return calls, nil
}
