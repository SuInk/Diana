// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

// Anthropic 的 Messages API 把 max_tokens 列为必填，不发直接被拒；没配置时按模型
// 上限要（见 ResolveMaxOutputTokens）。代发的值超出模型上限时，报错里会写出上限，
// 按它重发一次；写不出来才退回这个各代 Claude 都接受的值。
const anthropicRejectedMaxTokensRetry int64 = 8192

var anthropicMaxTokensLimitPattern = regexp.MustCompile(`max_tokens:\s*\d+\s*>\s*(\d+)`)

const anthropicNonStreamingTimeout = 10 * time.Minute

type anthropicClient struct {
	cfg    ProviderConfig
	client anthropic.Client
}

// newAnthropicClient 创建 Anthropic provider 客户端。
func newAnthropicClient(cfg ProviderConfig, httpClient *http.Client) *anthropicClient {
	opts := []option.RequestOption{
		// 禁用环境变量默认值，确保 WebUI 当前配置就是唯一生效来源。
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(cfg.APIKey),
		option.WithHTTPClient(httpClient),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	if cfg.Timeout > 0 {
		opts = append(opts, option.WithRequestTimeout(cfg.Timeout))
	}

	return &anthropicClient{
		cfg:    cfg,
		client: anthropic.NewClient(opts...),
	}
}

// Generate 调用 Anthropic 模型生成回复。
func (c *anthropicClient) Generate(ctx context.Context, req GenerateRequest) (result *GenerateResponse, resultErr error) {
	defer func() {
		if result != nil {
			result.ContinuationScope = continuationScope(c.cfg, req.Model)
		}
	}()
	req = req.withDefaults(c.cfg)
	if messagesHaveInputAudio(req.Messages) {
		return nil, fmt.Errorf("llm: Anthropic provider does not support Diana input_audio messages")
	}
	req = applyContextBudget(req, c.cfg)
	if err := validateGenerateRequest(req); err != nil {
		return nil, fmt.Errorf("llm: local request validation failed: %w", err)
	}
	req = c.cfg.withImplicitMaxOutputTokens(ProviderAnthropic, req, true)

	system, messages := splitSystemPrompt(req.Messages)
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(req.Model),
		MaxTokens: req.MaxOutputTokens,
		Messages:  anthropicMessages(messages, req.Tools),
	}
	if system != "" {
		// Anthropic 的 system prompt 单独放在 System 字段，不能混进 Messages。
		// 工具定义和 system 是每轮都一样的稳定前缀，打上缓存断点后同一次 Agent
		// 循环里的后续请求按缓存命中计费。
		params.System = []anthropic.TextBlockParam{{Text: system, CacheControl: anthropic.NewCacheControlEphemeralParam()}}
	}
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}
	params.Tools = anthropicTools(req.Tools)
	params.ToolChoice = anthropicToolChoice(req)
	reasoningOpts := c.applyReasoning(&params, req)

	var baseOpts []option.RequestOption
	if c.cfg.Timeout <= 0 {
		// SDK 在没设超时时按 max_tokens 估算耗时，超过 21333 就拒绝非流式请求。代发的
		// 和用户填的（含单个模型的最大输出）都是上限而不是预期长度，这里给出 SDK 自己
		// 推荐的 10 分钟，和它平时的缺省一致。
		baseOpts = append(baseOpts, option.WithRequestTimeout(anthropicNonStreamingTimeout))
	}
	opts := append(slices.Clone(baseOpts), reasoningOpts...)
	resp, err := c.client.Messages.New(ctx, params, opts...)
	if firstErr := err; err != nil && c.backOffReasoning(&params, req, err, len(reasoningOpts) > 0) {
		opts = baseOpts
		resp, err = c.client.Messages.New(ctx, params, opts...)
		if err == nil && !anthropicThinkingHistoryRejected(firstErr) {
			rememberReasoningDowngrade(c.cfg, req.Model)
		}
	}
	if err != nil && req.implicitMaxOutputTokens {
		if limit, ok := anthropicMaxTokensRejection(err); ok && limit < params.MaxTokens {
			params.MaxTokens = limit
			resp, err = c.client.Messages.New(ctx, params, opts...)
		}
	}
	if err != nil {
		rememberedContextLimits.learn(c.cfg, req.Model, err)
		return nil, fmt.Errorf("llm: provider request failed: %w", err)
	}

	text := strings.TrimSpace(anthropicText(resp.Content))
	toolCalls := anthropicToolCalls(resp.Content, req.Tools)
	if text == "" && len(toolCalls) == 0 {
		return nil, fmt.Errorf("llm: anthropic response has no text")
	}

	return &GenerateResponse{
		Provider:          ProviderAnthropic,
		Model:             string(resp.Model),
		Text:              text,
		ToolCalls:         toolCalls,
		AnthropicThinking: anthropicThinkingBlocks(resp.Content),
		Usage: Usage{
			InputTokens:       resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens,
			OutputTokens:      resp.Usage.OutputTokens,
			TotalTokens:       resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens + resp.Usage.OutputTokens,
			CachedInputTokens: resp.Usage.CacheReadInputTokens,
		},
	}, nil
}

func (c *anthropicClient) Stream(ctx context.Context, req GenerateRequest) (streamEvents <-chan ChatEvent, resultErr error) {
	defer func() {
		if resultErr == nil && streamEvents != nil {
			streamEvents = scopeContinuationEvents(ctx, streamEvents, continuationScope(c.cfg, req.Model))
		}
	}()
	req = applyContextBudget(req.withDefaults(c.cfg), c.cfg)
	if messagesHaveInputAudio(req.Messages) {
		return nil, fmt.Errorf("llm: Anthropic provider does not support Diana input_audio messages")
	}
	if err := validateGenerateRequest(req); err != nil {
		return nil, err
	}
	req = c.cfg.withImplicitMaxOutputTokens(ProviderAnthropic, req, true)
	system, messages := splitSystemPrompt(req.Messages)
	params := anthropic.MessageNewParams{Model: anthropic.Model(req.Model), MaxTokens: req.MaxOutputTokens, Messages: anthropicMessages(messages, req.Tools), Tools: anthropicTools(req.Tools), ToolChoice: anthropicToolChoice(req)}
	if system != "" {
		params.System = []anthropic.TextBlockParam{{Text: system, CacheControl: anthropic.NewCacheControlEphemeralParam()}}
	}
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}
	reasoningOpts := c.applyReasoning(&params, req)
	stream := c.client.Messages.NewStreaming(ctx, params, reasoningOpts...)
	// SDK 在 NewStreaming 里就发出请求，HTTP 层的拒绝此刻已经在 Err 里，还没输出
	// 任何事件，可以透明地摘掉思考参数重发。
	if err := stream.Err(); err != nil && c.backOffReasoning(&params, req, err, len(reasoningOpts) > 0) {
		stream.Close()
		stream = c.client.Messages.NewStreaming(ctx, params)
		if stream.Err() == nil && !anthropicThinkingHistoryRejected(err) {
			rememberReasoningDowngrade(c.cfg, req.Model)
		}
	}
	out := make(chan ChatEvent, 8)
	go func() {
		defer close(out)
		defer recoverChatStreamPanic(ctx, out, "anthropic")
		defer stream.Close()
		var message anthropic.Message
		complete := false
		emit := func(e ChatEvent) bool { return sendChatEvent(ctx, out, e) }
		fail := func(err error) { emit(ChatEvent{Type: ChatEventError, Error: err.Error(), ErrorCause: err}) }
		for stream.Next() {
			event := stream.Current()
			if err := message.Accumulate(event); err != nil {
				fail(err)
				return
			}
			switch event.Type {
			case "content_block_start":
				if event.ContentBlock.Type == "text" && event.ContentBlock.Text != "" {
					if !emit(ChatEvent{Type: ChatEventTextDelta, Text: event.ContentBlock.Text}) {
						return
					}
				}
				if event.ContentBlock.Type == "tool_use" && !emit(ChatEvent{Type: ChatEventProgress}) {
					return
				}
			case "content_block_delta":
				if event.Delta.Text != "" {
					if !emit(ChatEvent{Type: ChatEventTextDelta, Text: event.Delta.Text}) {
						return
					}
				}
				if event.Delta.Thinking != "" {
					if !emit(ChatEvent{Type: ChatEventReasoning, Reasoning: event.Delta.Thinking}) {
						return
					}
				}
				if event.Delta.PartialJSON != "" {
					progress := ChatEvent{Type: ChatEventProgress}
					if index := int(event.Index); index >= 0 && index < len(message.Content) && message.Content[index].Type == "tool_use" {
						block := message.Content[index]
						progress.ToolInput = &ToolInputProgress{ID: block.ID, Name: nativeToolName(block.Name, req.Tools), Arguments: string(block.Input)}
					}
					if !emit(progress) {
						return
					}
				}
			case "message_stop":
				complete = true
			}
		}
		if err := stream.Err(); err != nil {
			fail(err)
			return
		}
		if !complete {
			fail(fmt.Errorf("llm: anthropic stream ended before completion"))
			return
		}
		if message.StopReason == "max_tokens" {
			fail(fmt.Errorf("llm: anthropic stream reached max_tokens"))
			return
		}
		for _, block := range message.Content {
			if block.Type != "tool_use" {
				continue
			}
			var args map[string]any
			if err := json.Unmarshal(block.Input, &args); err != nil || args == nil {
				fail(fmt.Errorf("llm: invalid anthropic tool arguments"))
				return
			}
		}
		for _, call := range anthropicToolCalls(message.Content, req.Tools) {
			if !emit(ChatEvent{Type: ChatEventToolCall, ToolCall: &call}) {
				return
			}
		}
		usage := Usage{InputTokens: message.Usage.InputTokens + message.Usage.CacheReadInputTokens + message.Usage.CacheCreationInputTokens, OutputTokens: message.Usage.OutputTokens, CachedInputTokens: message.Usage.CacheReadInputTokens}
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
		if !emit(ChatEvent{Type: ChatEventUsage, Usage: &usage}) {
			return
		}
		emit(ChatEvent{Type: ChatEventDone, Response: &GenerateResponse{Provider: ProviderAnthropic, Model: string(message.Model), AnthropicThinking: anthropicThinkingBlocks(message.Content)}})
	}()
	return out, nil
}

// applyReasoning 写入思考参数，返回模型手动设置的自定义字段（逐键写进请求体的
// SDK 选项）；这个端点和模型已经学到不认这些参数时都不发。
func (c *anthropicClient) applyReasoning(params *anthropic.MessageNewParams, req GenerateRequest) []option.RequestOption {
	if reasoningDowngradeRemembered(c.cfg, req.Model) {
		return nil
	}
	plan := c.cfg.reasoningPlanFor(ProviderAnthropic, "", req.Model, req.ReasoningEffort)
	if plan.mode != ReasoningModeCustomOnly {
		applyAnthropicReasoning(params, req, plan.mode)
	}
	var opts []option.RequestOption
	for _, op := range flattenJSONPatch(plan.patch) {
		if op.del {
			opts = append(opts, option.WithJSONDel(op.path))
		} else {
			opts = append(opts, option.WithJSONSet(op.path, op.value))
		}
	}
	return opts
}

// backOffReasoning 在上游拒了思考参数时把它们摘掉，报告是否值得重发。开思考时
// 去掉的 temperature 也还原回来。hasCustom 表示还带着自定义思考字段，调用方重发时
// 一并去掉。
func (c *anthropicClient) backOffReasoning(params *anthropic.MessageNewParams, req GenerateRequest, err error, hasCustom bool) bool {
	if !anthropicReasoningRejected(err) {
		return false
	}
	if !stripAnthropicReasoning(params) && !hasCustom {
		return false
	}
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}
	return true
}

func anthropicThinkingBlocks(content []anthropic.ContentBlockUnion) []json.RawMessage {
	var out []json.RawMessage
	for _, block := range content {
		if block.Type == "thinking" || block.Type == "redacted_thinking" {
			raw, _ := json.Marshal(block.ToParam())
			out = append(out, raw)
		}
	}
	return out
}

func messagesHaveInputAudio(messages []Message) bool {
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Type == ContentPartInputAudio && strings.TrimSpace(part.AudioData) != "" {
				return true
			}
		}
	}
	return false
}

// anthropicMessages 将通用消息转换为 Anthropic messages。
func anthropicMessages(messages []Message, definitions []ToolDefinition) []anthropic.MessageParam {
	out := make([]anthropic.MessageParam, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == RoleSystem {
			// 开头的 system 已经被 splitSystemPrompt 取走，走到这里的是历史之后的
			// 补充指令（时钟、发言者身份等）。Anthropic 没有中途 system 角色，落成
			// 带标记的 user 文本，位置不动，前面的历史前缀因此保持可缓存。
			msg = inlineSystemMessage(msg)
		}
		blocks := anthropicContentBlocks(msg)
		if msg.Role == RoleAssistant && len(msg.ToolCalls) > 0 {
			blocks = blocks[:0]
			for _, call := range msg.ToolCalls {
				blocks = append(blocks, anthropic.NewToolUseBlock(call.ID, call.Arguments, wireToolName(call.Name)))
			}
		}
		if msg.Role == RoleAssistant && len(msg.AnthropicThinking) > 0 {
			thinking := make([]anthropic.ContentBlockParamUnion, 0, len(msg.AnthropicThinking))
			for _, raw := range msg.AnthropicThinking {
				var state struct {
					Type      string `json:"type"`
					Signature string `json:"signature"`
					Data      string `json:"data"`
				}
				if json.Unmarshal(raw, &state) != nil ||
					!(state.Type == "thinking" && strings.TrimSpace(state.Signature) != "" ||
						state.Type == "redacted_thinking" && strings.TrimSpace(state.Data) != "") {
					continue
				}
				var block anthropic.ContentBlockParamUnion
				if json.Unmarshal(raw, &block) == nil {
					thinking = append(thinking, block)
				}
			}
			blocks = append(thinking, blocks...)
		}
		if msg.Role == RoleTool {
			blocks = []anthropic.ContentBlockParamUnion{anthropic.NewToolResultBlock(msg.ToolCallID, msg.Content, false)}
		}
		if msg.CacheBreakpoint && len(blocks) > 0 {
			if control := blocks[len(blocks)-1].GetCacheControl(); control != nil {
				*control = anthropic.NewCacheControlEphemeralParam()
			}
		}
		if msg.Role == RoleAssistant {
			out = append(out, anthropic.NewAssistantMessage(blocks...))
			continue
		}
		out = append(out, anthropic.NewUserMessage(blocks...))
	}
	return out
}

func anthropicTools(definitions []ToolDefinition) []anthropic.ToolUnionParam {
	tools := make([]anthropic.ToolUnionParam, 0, len(definitions))
	for _, definition := range strictToolDefinitions(definitions) {
		schema := anthropic.ToolInputSchemaParam{ExtraFields: definition.Parameters}
		tool := anthropic.ToolUnionParamOfTool(schema, wireToolName(definition.Name))
		tool.OfTool.Description = param.NewOpt(definition.Description)
		tool.OfTool.Strict = param.NewOpt(definition.Strict)
		tools = append(tools, tool)
	}
	if len(tools) > 0 {
		// 工具定义排在缓存层级最前面，最后一个工具上的断点覆盖整个工具块。
		tools[len(tools)-1].OfTool.CacheControl = anthropic.NewCacheControlEphemeralParam()
	}
	return tools
}

// anthropicToolChoice 把统一的 ToolChoice 语义翻译成 Anthropic 参数：空值保持
// auto，指定工具名时强制本轮只调用该工具。
func anthropicToolChoice(req GenerateRequest) anthropic.ToolChoiceUnionParam {
	if len(req.Tools) == 0 {
		return anthropic.ToolChoiceUnionParam{}
	}
	if name := strings.TrimSpace(req.ToolChoice); name != "" {
		return anthropic.ToolChoiceUnionParam{OfTool: &anthropic.ToolChoiceToolParam{
			Name: wireToolName(name),
		}}
	}
	return anthropic.ToolChoiceUnionParam{OfAuto: &anthropic.ToolChoiceAutoParam{}}
}

func anthropicToolCalls(content []anthropic.ContentBlockUnion, definitions []ToolDefinition) []ToolCall {
	var calls []ToolCall
	for _, block := range content {
		if block.Type != "tool_use" || strings.TrimSpace(block.Name) == "" {
			continue
		}
		arguments := map[string]any{}
		_ = json.Unmarshal(block.Input, &arguments)
		calls = append(calls, ToolCall{ID: block.ID, Name: nativeToolName(block.Name, definitions), Arguments: arguments})
	}
	return calls
}

func anthropicContentBlocks(msg Message) []anthropic.ContentBlockParamUnion {
	if len(msg.Parts) == 0 {
		return []anthropic.ContentBlockParamUnion{anthropic.NewTextBlock(messageTextContent(msg))}
	}

	blocks := make([]anthropic.ContentBlockParamUnion, 0, len(msg.Parts)+1)
	hasText := false
	for _, part := range msg.Parts {
		switch part.Type {
		case ContentPartText:
			text := strings.TrimSpace(part.Text)
			if text == "" {
				continue
			}
			hasText = true
			blocks = append(blocks, anthropic.NewTextBlock(text))
		case ContentPartImageURL:
			input, ok := imageInputFromURL(part.ImageURL)
			if !ok {
				continue
			}
			if input.EncodedData != "" {
				blocks = append(blocks, anthropic.NewImageBlockBase64(input.MediaType, input.EncodedData))
				continue
			}
			blocks = append(blocks, anthropic.NewImageBlock(anthropic.URLImageSourceParam{URL: input.URL}))
		}
	}
	if !hasText {
		if text := strings.TrimSpace(msg.Content); text != "" {
			blocks = append([]anthropic.ContentBlockParamUnion{anthropic.NewTextBlock(text)}, blocks...)
		}
	}
	if len(blocks) == 0 {
		return []anthropic.ContentBlockParamUnion{anthropic.NewTextBlock(messageTextContent(msg))}
	}
	return blocks
}

// anthropicText 从 Anthropic 响应块中拼接文本。
func anthropicText(blocks []anthropic.ContentBlockUnion) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			// 当前只消费文本块，工具/图片等块先忽略，避免把结构化内容直接拼给聊天通道。
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// anthropicMaxTokensRejection 认出「max_tokens 超出模型上限」的 400，返回可以重发的
// 上限。报错形如 max_tokens: 65536 > 64000, which is the maximum allowed number of
// output tokens for claude-opus-4-5。
func anthropicMaxTokensRejection(err error) (int64, bool) {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return 0, false
	}
	text := apiErr.Error()
	if !strings.Contains(strings.ToLower(text), "max_tokens") {
		return 0, false
	}
	if match := anthropicMaxTokensLimitPattern.FindStringSubmatch(text); match != nil {
		if limit, parseErr := strconv.ParseInt(match[1], 10, 64); parseErr == nil && limit > 0 {
			return limit, true
		}
	}
	return anthropicRejectedMaxTokensRetry, true
}
