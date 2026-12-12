// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/genai"
)

type geminiClient struct {
	cfg    ProviderConfig
	client *genai.Client
	// httpClient 供改图时下载源图用：genai 只收字节，拿 URL 得自己取。
	httpClient *http.Client
}

const maxGeminiOutputTokens = int64(1<<31 - 1)

// newGeminiClient 创建 Gemini provider 客户端。
func newGeminiClient(cfg ProviderConfig, httpClient *http.Client) (*geminiClient, error) {
	httpOptions := genai.HTTPOptions{}
	if cfg.BaseURL != "" {
		httpOptions.BaseURL = normalizeGeminiBaseURL(cfg.BaseURL)
	}
	if cfg.Timeout > 0 {
		httpOptions.Timeout = &cfg.Timeout
	}

	// Gemini SDK 的 client 创建需要 context，但这里不做网络请求，用 background 即可。
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      cfg.APIKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPClient:  withGeminiTransport(httpClient, cfg),
		HTTPOptions: httpOptions,
	})
	if err != nil {
		return nil, err
	}

	return &geminiClient{
		cfg:        cfg,
		client:     client,
		httpClient: httpClient,
	}, nil
}

func normalizeGeminiBaseURL(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	for _, suffix := range []string{"/v1beta/models", "/v1beta"} {
		if strings.HasSuffix(strings.ToLower(base), suffix) {
			base = strings.TrimRight(base[:len(base)-len(suffix)], "/")
			break
		}
	}
	return base
}

// generateDecision 按模型清单声明的 supportedGenerationMethods 选接口，见
// decision_routing.go：只声明 createDecision 的模型（gemini-decision-1）什么请求都走
// Decisions，要生成文字时由 Decisions 适配器报「只做判断」；同时支持两者的模型只在
// 判断类请求时走 Decisions，上游没有这个接口就退回 generateContent。
func (c *geminiClient) generateDecision(ctx context.Context, req GenerateRequest) (*GenerateResponse, bool, error) {
	supported, decisionOnly := geminiDecisionSupport(c.cfg, req.Model)
	if !decisionOnly && (!supported || !wantsDecision(req)) {
		return nil, false, nil
	}
	return tryDecision(geminiDecisionsEndpoint(c.cfg.BaseURL), req.Model, decisionOnly, func() (*GenerateResponse, error) {
		return newGeminiDecisionsClient(c.cfg, c.httpClient).Generate(ctx, req)
	})
}

// Generate 调用 Gemini 模型生成回复。
func (c *geminiClient) Generate(ctx context.Context, req GenerateRequest) (result *GenerateResponse, resultErr error) {
	defer func() {
		if result != nil {
			result.ContinuationScope = continuationScope(c.cfg, req.Model)
		}
	}()
	req = req.withDefaults(c.cfg)
	if resp, handled, err := c.generateDecision(ctx, req); handled {
		return resp, err
	}
	req = applyContextBudget(req, c.cfg)
	if err := validateGenerateRequest(req); err != nil {
		return nil, fmt.Errorf("llm: local request validation failed: %w", err)
	}

	system, messages := splitSystemPrompt(req.Messages)
	config := &genai.GenerateContentConfig{}
	if system != "" {
		// Gemini 把 system instruction 放在 GenerateContentConfig，而不是普通对话消息里。
		config.SystemInstruction = genai.NewContentFromText(system, genai.RoleUser)
	}
	if req.Temperature != nil {
		temperature := float32(*req.Temperature)
		config.Temperature = &temperature
	}
	if err := setGeminiOutputTokenLimit(config, req); err != nil {
		return nil, err
	}
	config.Tools = geminiTools(req.Tools)
	if req.WebSearchGrounding {
		config.Tools = append(config.Tools, &genai.Tool{GoogleSearch: &genai.GoogleSearch{}})
	}
	config.ToolConfig = geminiToolConfig(req)
	c.applyReasoning(config, req)

	contents := geminiContents(messages, req.Tools)
	callCtx := withGeminiSessionAffinity(ctx, req.PromptCacheKey)
	resp, err := c.client.Models.GenerateContent(callCtx, req.Model, contents, config)
	if err != nil && geminiHasReasoning(config) && geminiReasoningRejected(err) {
		stripGeminiReasoning(config)
		resp, err = c.client.Models.GenerateContent(callCtx, req.Model, contents, config)
		if err == nil {
			rememberReasoningDowngrade(c.cfg, req.Model)
		}
	}
	if err != nil {
		rememberedContextLimits.learn(c.cfg, req.Model, err)
		return nil, fmt.Errorf("llm: provider request failed: %w", err)
	}
	if resp == nil {
		return nil, fmt.Errorf("llm: gemini returned an empty response")
	}
	if err := geminiContentBlock(resp); err != nil {
		return nil, err
	}

	text := strings.TrimSpace(geminiResponseText(resp))
	toolCalls := geminiToolCalls(resp, req.Tools)
	if text == "" && len(toolCalls) == 0 {
		return nil, geminiEmptyOutputError(resp, config.MaxOutputTokens)
	}

	return &GenerateResponse{
		Provider:         ProviderGemini,
		Model:            req.Model,
		Text:             text,
		ToolCalls:        toolCalls,
		GroundingSources: geminiGroundingSources(resp),
		Usage:            geminiUsage(resp),
	}, nil
}

func geminiGroundingSources(resp *genai.GenerateContentResponse) []GroundingSource {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil || resp.Candidates[0].GroundingMetadata == nil {
		return nil
	}
	chunks := resp.Candidates[0].GroundingMetadata.GroundingChunks
	if len(chunks) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(chunks))
	out := make([]GroundingSource, 0, min(len(chunks), 6))
	for _, chunk := range chunks {
		if chunk == nil || chunk.Web == nil {
			continue
		}
		uri := strings.TrimSpace(chunk.Web.URI)
		if uri == "" || seen[uri] {
			continue
		}
		seen[uri] = true
		out = append(out, GroundingSource{
			Title: strings.TrimSpace(chunk.Web.Title),
			URL:   uri,
		})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// geminiResponseText 提取首个候选里的非思考文本段，避免调用 genai.GenerateContentResponse.Text()
// 在响应同时包含 FunctionCall 等非文本段时向标准日志打印 Warning。
func geminiResponseText(resp *genai.GenerateContentResponse) string {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil || resp.Candidates[0].Content == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range resp.Candidates[0].Content.Parts {
		if part == nil || part.Thought || part.Text == "" {
			continue
		}
		b.WriteString(part.Text)
	}
	return b.String()
}

func (c *geminiClient) Stream(ctx context.Context, req GenerateRequest) (streamEvents <-chan ChatEvent, resultErr error) {
	defer func() {
		if resultErr == nil && streamEvents != nil {
			streamEvents = scopeContinuationEvents(ctx, streamEvents, continuationScope(c.cfg, req.Model))
		}
	}()
	req = req.withDefaults(c.cfg)
	if resp, handled, err := c.generateDecision(ctx, req); handled {
		if err != nil {
			return nil, err
		}
		return decisionResponseEvents(resp), nil
	}
	req = applyContextBudget(req, c.cfg)
	if err := validateGenerateRequest(req); err != nil {
		return nil, err
	}
	system, messages := splitSystemPrompt(req.Messages)
	config := &genai.GenerateContentConfig{}
	if system != "" {
		config.SystemInstruction = genai.NewContentFromText(system, genai.RoleUser)
	}
	if req.Temperature != nil {
		value := float32(*req.Temperature)
		config.Temperature = &value
	}
	if err := setGeminiOutputTokenLimit(config, req); err != nil {
		return nil, err
	}
	config.Tools = geminiTools(req.Tools)
	if req.WebSearchGrounding {
		config.Tools = append(config.Tools, &genai.Tool{GoogleSearch: &genai.GoogleSearch{}})
	}
	config.ToolConfig = geminiToolConfig(req)
	c.applyReasoning(config, req)
	contents := geminiContents(messages, req.Tools)
	ctx = withGeminiSessionAffinity(ctx, req.PromptCacheKey)
	out := make(chan ChatEvent, 4)
	go func() {
		ctx := ctx
		defer close(out)
		defer recoverChatStreamPanic(ctx, out, "gemini")
		// genai v1.61 的 sendStreamRequest 会在返回迭代器时取消自己创建的
		// timeout context。提前建立同等或更短的 deadline，让超时覆盖完整读流，
		// SDK 就不再创建那个过早取消的子 context。
		if c.cfg.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, c.cfg.Timeout)
			defer cancel()
		}
		var last Usage
		finished, emitted := false, false
		for response, err := range c.streamWithReasoningBackoff(ctx, req.Model, contents, config) {
			if err != nil {
				sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: err.Error(), ErrorCause: err})
				return
			}
			if response == nil {
				sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: "llm: gemini returned an empty stream response"})
				return
			}
			if err := geminiContentBlock(response); err != nil {
				sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: err.Error(), ErrorCode: err.Reason, ErrorCause: err})
				return
			}
			if len(response.Candidates) > 0 && response.Candidates[0] != nil {
				reason := response.Candidates[0].FinishReason
				if reason == genai.FinishReasonStop {
					finished = true
				} else if reason != "" {
					if !emitted && !geminiHasOutput(response, req.Tools) {
						err := geminiEmptyOutputError(response, config.MaxOutputTokens)
						sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: err.Error(), ErrorCause: err})
						return
					}
					sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: "llm: incomplete gemini stream: " + string(reason)})
					return
				}
			}
			if len(response.Candidates) > 0 && response.Candidates[0] != nil && response.Candidates[0].Content != nil {
				for _, part := range response.Candidates[0].Content.Parts {
					if part == nil || part.Text == "" {
						continue
					}
					event := ChatEvent{Type: ChatEventTextDelta, Text: part.Text}
					if part.Thought {
						event = ChatEvent{Type: ChatEventReasoning, Reasoning: part.Text}
					} else {
						emitted = true
					}
					if !sendChatEvent(ctx, out, event) {
						return
					}
				}
			}
			// Gemini 的函数调用整块到达，到达即发布；先报一次进度，让首 token 计时认得它。
			calls := geminiToolCalls(response, req.Tools)
			if len(calls) > 0 && !sendChatEvent(ctx, out, ChatEvent{Type: ChatEventProgress}) {
				return
			}
			for _, call := range calls {
				emitted = true
				if !sendChatEvent(ctx, out, ChatEvent{Type: ChatEventToolCall, ToolCall: &call}) {
					return
				}
			}

			if response.UsageMetadata != nil {
				last = geminiUsage(response)
			}
		}
		if !finished {
			sendChatEvent(ctx, out, ChatEvent{Type: ChatEventError, Error: "llm: gemini stream ended before completion"})
			return
		}
		sendChatEvent(ctx, out, ChatEvent{Type: ChatEventUsage, Usage: &last})
		sendChatEvent(ctx, out, ChatEvent{Type: ChatEventDone, Response: &GenerateResponse{Provider: ProviderGemini, Model: req.Model}})
	}()
	return out, nil
}

// applyReasoning 折算思考参数，并把模型手动设置的自定义字段放进 ExtraBody（SDK
// 逐层合并进请求体）；这个端点和模型已经学到不认时都不发。
func (c *geminiClient) applyReasoning(config *genai.GenerateContentConfig, req GenerateRequest) {
	if reasoningDowngradeRemembered(c.cfg, req.Model) {
		return
	}
	plan := c.cfg.reasoningPlanFor(ProviderGemini, "", req.Model, req.ReasoningEffort)
	if plan.mode != ReasoningModeCustomOnly {
		config.ThinkingConfig = geminiThinkingConfig(req.Model, req.ReasoningEffort)
	}
	if len(plan.patch) > 0 {
		config.HTTPOptions = &genai.HTTPOptions{ExtraBody: plan.patch}
	}
}

func geminiHasReasoning(config *genai.GenerateContentConfig) bool {
	return config.ThinkingConfig != nil || config.HTTPOptions != nil
}

// stripGeminiReasoning 去掉思考参数和自定义字段，退避时用。
func stripGeminiReasoning(config *genai.GenerateContentConfig) {
	config.ThinkingConfig = nil
	config.HTTPOptions = nil
}

// streamWithReasoningBackoff 在上游拒了思考参数时摘掉它们重开一次流。被拒的请求
// 第一下就带着错误回来，那时还什么都没输出，重开对调用方是透明的。
func (c *geminiClient) streamWithReasoningBackoff(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {
		first := true
		for response, err := range c.streamContentOnce(ctx, model, contents, config) {
			if first && err != nil && geminiHasReasoning(config) && geminiReasoningRejected(err) {
				stripGeminiReasoning(config)
				remembered := false
				for retried, retryErr := range c.streamContentOnce(ctx, model, contents, config) {
					if !remembered && retryErr == nil {
						rememberReasoningDowngrade(c.cfg, model)
						remembered = true
					}
					if !yield(retried, retryErr) {
						return
					}
				}
				return
			}
			first = false
			if !yield(response, err) {
				return
			}
		}
	}
}

// streamContentOnce 发一次流式请求，把读流时断掉的原因交回调用方。
//
// genai 读流遇到读错误（连接断开、请求被取消）不会交给调用方：它在迭代器末尾用标准库
// log 打一行「Error <err>」，然后当作流正常结束。线上日志里那些没头没尾的
// 「Error context canceled」就是这么来的——看不出是哪次请求，而调用方主动放弃的请求
// 本来也不该记成错误；调用方这边只看到「stream ended before completion」，不知道为什么。
// withGeminiTransport 在传输层把读错误记下、对 SDK 报 io.EOF，SDK 就不再打那
// 行日志；这里读完再带上模型名交回去。取消仍然是 errors.Is(err, context.Canceled)，
// 上层照处理取消的老路走，不会被当成上游故障。
func (c *geminiClient) streamContentOnce(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error] {
	return func(yield func(*genai.GenerateContentResponse, error) bool) {
		recorder := &geminiStreamReadRecorder{}
		streamCtx := context.WithValue(ctx, geminiStreamReadRecorderKey{}, recorder)
		for response, err := range c.client.Models.GenerateContentStream(streamCtx, model, contents, config) {
			if err != nil {
				// 读断在一行中间时，SDK 会拿半行去解析、报「invalid stream chunk」；
				// 真正的原因是读错误，换成它。
				if readErr := recorder.err(); readErr != nil {
					err = geminiStreamReadFailure(model, readErr)
				}
				yield(nil, err)
				return
			}
			if !yield(response, nil) {
				return
			}
		}
		if readErr := recorder.err(); readErr != nil {
			yield(nil, geminiStreamReadFailure(model, readErr))
		}
	}
}

func geminiStreamReadFailure(model string, err error) error {
	return fmt.Errorf("llm: gemini stream read failed (model=%s): %w", model, err)
}

// geminiStreamReadRecorderKey 把一次流式请求的 recorder 挂在请求 ctx 上，传输层按它
// 认出哪些响应体要接管：没挂的（非流式调用、改图下载）原样放行。
type geminiStreamReadRecorderKey struct{}

// geminiStreamReadRecorder 记下流式响应体第一次读失败的原因。
type geminiStreamReadRecorder struct {
	mu    sync.Mutex
	first error
}

func (r *geminiStreamReadRecorder) record(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.first == nil {
		r.first = err
	}
}

func (r *geminiStreamReadRecorder) err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.first
}

// geminiSessionAffinityKey 把单次请求的会话亲和键挂在 ctx 上，传输层据此补上
// sessionAffinityHeaders，让经中转网关转发的 Gemini 会话落到同一上游节点以保隐式缓存。
type geminiSessionAffinityKey struct{}

func withGeminiSessionAffinity(ctx context.Context, key string) context.Context {
	key = strings.TrimSpace(key)
	if ctx == nil || key == "" {
		return ctx
	}
	return context.WithValue(ctx, geminiSessionAffinityKey{}, key)
}

// withGeminiTransport 给 genai 用的 HTTP 客户端套一层传输：在出站请求上补齐会话亲和头
// 与配置档自定义头，并在流式读响应体时整理 SSE / 接管读错误（见 streamContentOnce）。
// 传进来的客户端（凭据注入、限流等）原样保留在底下，只是多包一层；nil 时用标准传输。
func withGeminiTransport(client *http.Client, cfg ProviderConfig) *http.Client {
	wrapped := &http.Client{}
	if client != nil {
		*wrapped = *client
	}
	base := wrapped.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	wrapped.Transport = geminiTransport{
		base:                base,
		affinityHeaderNames: sessionAffinityHeaderNames(cfg),
		configuredHeaders:   normalizeHeaders(cfg.NormalizedHeaders()),
	}
	return wrapped
}

type geminiTransport struct {
	base                http.RoundTripper
	affinityHeaderNames []string
	configuredHeaders   map[string]string
}

func (t geminiTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	affinity, _ := req.Context().Value(geminiSessionAffinityKey{}).(string)
	if affinity != "" || len(t.configuredHeaders) > 0 {
		req = req.Clone(req.Context())
		if affinity != "" {
			for _, name := range t.affinityHeaderNames {
				req.Header.Set(name, affinity)
			}
		}
		for name, value := range t.configuredHeaders {
			req.Header.Set(name, value)
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	recorder, _ := req.Context().Value(geminiStreamReadRecorderKey{}).(*geminiStreamReadRecorder)
	// 非 2xx 的响应体是 SDK 拿去拼 APIError 的，读错了就让它照常报出来。
	if recorder == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, nil
	}
	resp.Body = &geminiStreamBody{closer: resp.Body, reader: bufio.NewReader(resp.Body), recorder: recorder}
	return resp, nil
}

// geminiStreamBody 把流式响应体按 SSE 规范整理成 genai 认得的样子再交给它。
//
// genai（截至 v1.77.0）按空行切事件，每个事件只看第一个冒号前的字段名，只认 data，
// 其余一律报「invalid stream chunk」。中转网关常在流里夹 `: ping` 心跳注释、
// event:/id: 字段，或把一份 data 拆成多行，按规范这些都合法，SDK 却会断流。这里像
// openAISSEDecoder 那样按规范解析出整个事件：跳过注释和 event/id/retry，多行 data
// 用换行拼起来，再以一行 `data: ...` 交给 SDK。不认识的行原样转交，上游直接吐的
// 错误 JSON 仍由 SDK 认成 APIError。
type geminiStreamBody struct {
	closer   io.Closer
	reader   *bufio.Reader
	recorder *geminiStreamReadRecorder
	data     bytes.Buffer // 当前事件拼好的 data
	raw      bytes.Buffer // 当前事件里不认识、原样转交的行
	pending  []byte
	done     bool
}

func (b *geminiStreamBody) Read(p []byte) (int, error) {
	for len(b.pending) == 0 {
		if b.done {
			return 0, io.EOF
		}
		line, err := b.reader.ReadBytes('\n')
		if err != nil {
			b.done = true
			if !errors.Is(err, io.EOF) {
				b.recorder.record(err)
			}
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			b.pending = b.dispatch("\n\n")
		} else {
			b.addLine(line)
		}
		if b.done && len(b.pending) == 0 {
			// 流尾没有空行收尾（含读断的半个事件）：照原样交出去，SDK 在 EOF 时
			// 会解析最后这段；半截 JSON 报的错由 streamContentOnce 换成读错误。
			b.pending = b.dispatch("")
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

func (b *geminiStreamBody) addLine(line []byte) {
	name, value, found := bytes.Cut(line, []byte(":"))
	if !found {
		name = line
		value = nil
	}
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	switch string(name) {
	case "":
		// 冒号开头是注释，网关的心跳就是这种。
	case "event", "id", "retry":
	case "data":
		if len(value) == 0 {
			return
		}
		if b.data.Len() > 0 {
			b.data.WriteByte('\n')
		}
		b.data.Write(value)
	default:
		if b.raw.Len() > 0 {
			b.raw.WriteByte('\n')
		}
		b.raw.Write(line)
	}
}

// dispatch 交出当前事件并清空；只有注释、字段的事件什么也不交，免得多出的空行
// 被 SDK 拼进下一个事件。
func (b *geminiStreamBody) dispatch(terminator string) []byte {
	defer func() {
		b.data.Reset()
		b.raw.Reset()
	}()
	var out []byte
	switch {
	case b.data.Len() > 0:
		out = append([]byte("data: "), b.data.Bytes()...)
	case b.raw.Len() > 0:
		out = bytes.Clone(b.raw.Bytes())
	default:
		return nil
	}
	return append(out, terminator...)
}

func (b *geminiStreamBody) Close() error {
	return b.closer.Close()
}

// setGeminiOutputTokenLimit 写入调用方或配置档给的输出上限；没给就不发。
func setGeminiOutputTokenLimit(config *genai.GenerateContentConfig, req GenerateRequest) error {
	if req.MaxOutputTokens <= 0 {
		return nil
	}
	value, err := geminiOutputTokenLimit(req.MaxOutputTokens)
	if err != nil {
		return err
	}
	config.MaxOutputTokens = value
	return nil
}

func geminiContentBlock(response *genai.GenerateContentResponse) *ContentBlockedError {
	if feedback := response.PromptFeedback; feedback != nil {
		switch feedback.BlockReason {
		case genai.BlockedReasonSafety, genai.BlockedReasonBlocklist, genai.BlockedReasonProhibitedContent, genai.BlockedReasonImageSafety:
			return &ContentBlockedError{Provider: ProviderGemini, Stage: "prompt", Reason: string(feedback.BlockReason), Message: feedback.BlockReasonMessage}
		}
	}
	for _, candidate := range response.Candidates {
		if candidate == nil {
			continue
		}
		switch candidate.FinishReason {
		case genai.FinishReasonSafety, genai.FinishReasonBlocklist, genai.FinishReasonProhibitedContent, genai.FinishReasonSPII, genai.FinishReasonImageSafety, genai.FinishReasonImageProhibitedContent:
			return &ContentBlockedError{Provider: ProviderGemini, Stage: "candidate", Reason: string(candidate.FinishReason)}
		}
	}
	return nil
}

// geminiEmptyOutputError 解释一次既没有正文也没有工具调用的结果。最常见的是
// MAX_TOKENS：模型把整份文件写进工具参数，写到一半撞上输出上限，Gemini 会把残缺的
// 调用整段丢掉，只剩一个空 text part。诊断里带上本次实际发出的上限（unset 表示
// 代填值被拒后去掉了字段，由网关决定），才看得出该调大哪边。
// 截断和 OpenAI 那边用同一个哨兵：同一模型原样重发还会截在同一处，交给降级链。
func geminiEmptyOutputError(response *genai.GenerateContentResponse, maxOutputTokens int32) error {
	reason := "none"
	if len(response.Candidates) > 0 && response.Candidates[0] != nil {
		if value := strings.TrimSpace(string(response.Candidates[0].FinishReason)); value != "" {
			reason = value
		}
	}
	limit := "unset"
	if maxOutputTokens > 0 {
		limit = strconv.FormatInt(int64(maxOutputTokens), 10)
	}
	usage := geminiUsage(response)
	diagnostics := fmt.Sprintf("(finish_reason=%s max_output_tokens=%s usage={input_tokens:%d output_tokens:%d})",
		reason, limit, usage.InputTokens, usage.OutputTokens)
	if reason == string(genai.FinishReasonMaxTokens) {
		return fmt.Errorf("llm: gemini output hit the max output token limit before any text or complete tool call %s: %w", diagnostics, ErrCompletionTruncatedNoText)
	}
	return fmt.Errorf("llm: gemini response has no text %s", diagnostics)
}

func geminiHasOutput(response *genai.GenerateContentResponse, definitions []ToolDefinition) bool {
	if len(geminiToolCalls(response, definitions)) > 0 {
		return true
	}
	if len(response.Candidates) == 0 || response.Candidates[0] == nil || response.Candidates[0].Content == nil {
		return false
	}
	for _, part := range response.Candidates[0].Content.Parts {
		if part != nil && !part.Thought && part.Text != "" {
			return true
		}
	}
	return false
}

func geminiUsage(response *genai.GenerateContentResponse) Usage {
	if response == nil || response.UsageMetadata == nil {
		return Usage{}
	}
	metadata := response.UsageMetadata
	return Usage{
		InputTokens:       int64(metadata.PromptTokenCount),
		OutputTokens:      int64(metadata.CandidatesTokenCount),
		TotalTokens:       int64(metadata.TotalTokenCount),
		CachedInputTokens: int64(metadata.CachedContentTokenCount),
	}
}

func geminiOutputTokenLimit(value int64) (int32, error) {
	if value < 0 || value > maxGeminiOutputTokens {
		return 0, fmt.Errorf("llm: Gemini max_output_tokens must be between 0 and %d", maxGeminiOutputTokens)
	}
	return int32(value), nil
}

// geminiContents 将通用消息转换为 Gemini content。
func geminiContents(messages []Message, definitions []ToolDefinition) []*genai.Content {
	out := make([]*genai.Content, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == RoleAssistant && len(msg.ToolCalls) > 0 {
			parts := make([]*genai.Part, 0, len(msg.ToolCalls))
			for _, call := range msg.ToolCalls {
				part := genai.NewPartFromFunctionCall(wireToolName(call.Name), call.Arguments)
				part.FunctionCall.ID = call.ID
				part.ThoughtSignature = call.ThoughtSignature
				parts = append(parts, part)
			}
			out = append(out, &genai.Content{Role: genai.RoleModel, Parts: parts})
			continue
		}
		if msg.Role == RoleTool {
			part := genai.NewPartFromFunctionResponse(wireToolName(msg.ToolName), map[string]any{"output": msg.Content})
			part.FunctionResponse.ID = msg.ToolCallID
			out = append(out, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{part}})
			continue
		}
		if msg.Role == RoleSystem {
			// 历史之后的补充指令：Gemini 只有开头的 systemInstruction，这里落成
			// 带标记的 user 文本，保持位置不动（理由见 splitSystemPrompt）。
			msg = inlineSystemMessage(msg)
		}
		var role genai.Role = genai.RoleUser
		if msg.Role == RoleAssistant {
			// Gemini SDK 用 model 表示 assistant 历史消息。
			role = genai.RoleModel
		}
		out = append(out, geminiContent(msg, role))
	}
	return out
}

func geminiTools(definitions []ToolDefinition) []*genai.Tool {
	if len(definitions) == 0 {
		return nil
	}
	declarations := make([]*genai.FunctionDeclaration, 0, len(definitions))
	for _, definition := range definitions {
		declarations = append(declarations, &genai.FunctionDeclaration{
			Name: wireToolName(definition.Name), Description: definition.Description, ParametersJsonSchema: definition.Parameters,
		})
	}
	return []*genai.Tool{{FunctionDeclarations: declarations}}
}

// geminiToolConfig 在指定 ToolChoice 时把函数调用模式收紧到该工具，Gemini 因此
// 只能返回这一个函数调用；为空时保持默认的自动选择。
func geminiToolConfig(req GenerateRequest) *genai.ToolConfig {
	name := strings.TrimSpace(req.ToolChoice)
	if len(req.Tools) == 0 || name == "" {
		return nil
	}
	return &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{
		Mode:                 genai.FunctionCallingConfigModeAny,
		AllowedFunctionNames: []string{wireToolName(name)},
	}}
}

func geminiToolCalls(response *genai.GenerateContentResponse, definitions []ToolDefinition) []ToolCall {
	var calls []ToolCall
	if len(response.Candidates) == 0 || response.Candidates[0] == nil || response.Candidates[0].Content == nil {
		return calls
	}
	for _, part := range response.Candidates[0].Content.Parts {
		if part == nil || part.FunctionCall == nil {
			continue
		}
		call := part.FunctionCall
		if strings.TrimSpace(call.Name) == "" {
			continue
		}
		calls = append(calls, ToolCall{ID: call.ID, Name: nativeToolName(call.Name, definitions), Arguments: call.Args, ThoughtSignature: part.ThoughtSignature})
	}
	return calls
}

func geminiContent(msg Message, role genai.Role) *genai.Content {
	if len(msg.Parts) == 0 {
		return genai.NewContentFromText(messageTextContent(msg), role)
	}

	parts := make([]*genai.Part, 0, len(msg.Parts)+1)
	hasText := false
	for _, part := range msg.Parts {
		switch part.Type {
		case ContentPartText:
			text := strings.TrimSpace(part.Text)
			if text == "" {
				continue
			}
			hasText = true
			parts = append(parts, genai.NewPartFromText(text))
		case ContentPartImageURL:
			input, ok := imageInputFromURL(part.ImageURL)
			if !ok {
				continue
			}
			if len(input.Data) > 0 {
				parts = append(parts, genai.NewPartFromBytes(input.Data, input.MediaType))
				continue
			}
			parts = append(parts, genai.NewPartFromURI(input.URL, input.MediaType))
		case ContentPartInputAudio:
			data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(part.AudioData))
			if err != nil || len(data) == 0 {
				continue
			}
			parts = append(parts, genai.NewPartFromBytes(data, "audio/"+normalizedInputAudioFormat(part.AudioFormat)))
		}
	}
	if !hasText {
		if text := strings.TrimSpace(msg.Content); text != "" {
			parts = append([]*genai.Part{genai.NewPartFromText(text)}, parts...)
		}
	}
	if len(parts) == 0 {
		return genai.NewContentFromText(messageTextContent(msg), role)
	}
	return genai.NewContentFromParts(parts, role)
}
