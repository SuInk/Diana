// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type openAICompatibleClient struct {
	cfg             ProviderConfig
	client          openai.Client
	httpClient      *http.Client
	imageHTTPClient *http.Client
}

// newOpenAIChatClient 创建固定走 OpenAI Chat Completions 协议的客户端。
func newOpenAIChatClient(cfg ProviderConfig, httpClient *http.Client) *openAICompatibleClient {
	cfg.APIFormat = APIFormatChatCompletions
	cfg.APIStyle = APIStyleChatCompletions
	return newOpenAICompatibleClient(cfg, httpClient)
}

// newOpenAIResponsesClient 创建固定走 OpenAI Responses 协议的客户端。
func newOpenAIResponsesClient(cfg ProviderConfig, httpClient *http.Client) *openAICompatibleClient {
	cfg.APIFormat = APIFormatResponses
	cfg.APIStyle = APIStyleResponses
	return newOpenAICompatibleClient(cfg, httpClient)
}

// newOpenAICompatibleClient 创建 OpenAI 协议家族客户端。
func newOpenAICompatibleClient(cfg ProviderConfig, httpClient *http.Client) *openAICompatibleClient {
	textHTTPClient := newTextHTTPClient(httpClient, cfg)
	opts := []option.RequestOption{
		option.WithAPIKey(cfg.APIKey),
		option.WithHTTPClient(textHTTPClient),
		// Retry policy is owned by the bot/profile layer so one gateway outage does
		// not multiply the SDK's hidden retries with application-level retries.
		option.WithMaxRetries(0),
	}
	for name, value := range cfg.NormalizedHeaders() {
		opts = append(opts, option.WithHeader(name, value))
	}
	if userAgent := cfg.UserAgentWithDefault(); userAgent != "" {
		opts = append(opts, option.WithHeader("User-Agent", userAgent))
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	if cfg.Timeout > 0 {
		opts = append(opts, option.WithRequestTimeout(cfg.Timeout))
	}

	return &openAICompatibleClient{
		cfg:             cfg,
		client:          openai.NewClient(opts...),
		httpClient:      textHTTPClient,
		imageHTTPClient: newImageHTTPClient(httpClient, cfg),
	}
}

// Generate 调用 OpenAI-compatible 模型生成回复。
func (c *openAICompatibleClient) Generate(ctx context.Context, req GenerateRequest) (result *GenerateResponse, resultErr error) {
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
	req = c.withRememberedDowngrades(req)
	response, err := c.generateForAPIFormat(ctx, req)
	// 兼容网关对严格 schema、强制工具这类字段支持不一。被拒时摘掉字段重发，而
	// 不是让整轮对话失败；每个字段最多摘一次。
	applied := map[string]bool{}
	for err != nil {
		stripped, ok := downgradeFor(req, err, applied)
		if !ok {
			break
		}
		req = stripped
		response, err = c.generateForAPIFormat(ctx, req)
	}
	if err == nil {
		c.rememberSuccessfulDowngrades(req, applied)
	}
	if err != nil {
		rememberedContextLimits.learn(c.cfg, req.Model, err)
		return nil, fmt.Errorf("llm: provider request failed: %w", err)
	}
	response.Text = VisibleAssistantText(response.Text)
	if strings.TrimSpace(response.Text) == "" && len(response.ToolCalls) == 0 {
		return nil, fmt.Errorf("llm: provider output is empty (no visible text or tool calls)")
	}
	return response, nil
}

// generateDecision 让判断类请求在支持的模型上改走 /v1/decisions，见 decision_routing.go。
// handled 为 false 时照常走 Responses/Chat：模型不支持、上游没有这个接口，或输入
// Decisions 接不了。
func (c *openAICompatibleClient) generateDecision(ctx context.Context, req GenerateRequest) (*GenerateResponse, bool, error) {
	if !wantsDecision(req) || !openAISupportsDecisions(req.Model) {
		return nil, false, nil
	}
	return tryDecision(openAIDecisionsEndpoint(c.cfg.BaseURL), req.Model, false, func() (*GenerateResponse, error) {
		return newOpenAIDecisionsClient(c.cfg, c.httpClient).Generate(ctx, req)
	})
}

func (c *openAICompatibleClient) generateForAPIFormat(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	if c.cfg.APIFormatWithDefault() == APIFormatChatCompletions {
		return c.generateChatCompletion(ctx, req)
	}
	return c.generateResponse(ctx, req)
}

// Stream normalizes native text, reasoning and tool events for both OpenAI protocols.
func (c *openAICompatibleClient) Stream(ctx context.Context, req GenerateRequest) (streamEvents <-chan ChatEvent, resultErr error) {
	defer func() {
		if resultErr == nil && streamEvents != nil {
			streamEvents = scopeContinuationEvents(ctx, streamEvents, continuationScope(c.cfg, req.Model))
		}
	}()
	if resp, handled, err := c.generateDecision(ctx, req.withDefaults(c.cfg)); handled {
		if err != nil {
			return nil, err
		}
		return decisionResponseEvents(resp), nil
	}
	events, err := c.stream(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan ChatEvent, 8)
	go func() {
		defer close(out)
		defer recoverChatStreamPanic(ctx, out, "openai-compatible visible text")
		var filter VisibleTextFilter
		for event := range events {
			if event.Type == ChatEventTextDelta {
				event.Text = filter.Push(event.Text)
				if event.Text == "" {
					continue
				}
			}
			select {
			case out <- event:
			case <-ctx.Done():
				// Keep draining the producer, which may be sending its final events.
			}
		}
	}()
	return out, nil
}

func (c *openAICompatibleClient) stream(ctx context.Context, req GenerateRequest) (<-chan ChatEvent, error) {
	if c.cfg.APIFormatWithDefault() == APIFormatResponses {
		return c.streamResponses(ctx, req)
	}
	return c.streamChatCompletion(ctx, req)
}

// ManagesAttemptTimeout reports that Chat Completions uses separate response
// header and stream-idle timeouts instead of one deadline for the whole reply.
func (c *openAICompatibleClient) ManagesAttemptTimeout() bool {
	return c.cfg.APIFormatWithDefault() == APIFormatChatCompletions
}

// GenerateImage 调用 OpenAI-compatible 图片生成接口。
func (c *openAICompatibleClient) GenerateImage(ctx context.Context, req ImageGenerateRequest) (*ImageGenerateResponse, error) {
	req = imageRequestWithDefaults(req, c.cfg)
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("llm: image prompt is required")
	}
	payload := map[string]any{
		"model":  req.Model,
		"prompt": req.Prompt,
		"size":   req.Size,
		"n":      req.N,
	}
	if background := openAIImageBackground(req.Model); background != "" {
		payload["background"] = background
	}
	if format := strings.ToLower(strings.TrimSpace(req.OutputFormat)); format != "" {
		payload["output_format"] = format
		if format == ImageFormatGIF {
			if req.FrameCount > 0 {
				payload["frame_count"] = req.FrameCount
			}
			if req.FrameDurationMS > 0 {
				payload["frame_duration_ms"] = req.FrameDurationMS
			}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := c.newImageRequest(ctx, "images/generations", body)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.imageHTTPClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, openAICompatibleError(fmt.Errorf("openai-compatible images failed"), &openAIErrorCapture{statusCode: resp.StatusCode, body: string(errBody)})
	}
	images, usage, err := decodeOpenAIImagesResponse(resp.Body)
	if err != nil {
		return nil, err
	}
	return &ImageGenerateResponse{Provider: c.cfg.EffectiveProvider(), Model: req.Model, Images: images, Usage: usage}, nil
}

// EditImage 调用 OpenAI-compatible 图片编辑接口。
func (c *openAICompatibleClient) EditImage(ctx context.Context, req ImageEditRequest) (*ImageGenerateResponse, error) {
	req = imageEditRequestWithDefaults(req, c.cfg)
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("llm: image edit prompt is required")
	}
	if len(req.Images) == 0 {
		return nil, errors.New("llm: image edit requires at least one source image")
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", req.Model); err != nil {
		return nil, err
	}
	if err := writer.WriteField("prompt", req.Prompt); err != nil {
		return nil, err
	}
	if err := writer.WriteField("size", req.Size); err != nil {
		return nil, err
	}
	if err := writer.WriteField("n", fmt.Sprintf("%d", req.N)); err != nil {
		return nil, err
	}
	if background := openAIImageBackground(req.Model); background != "" {
		if err := writer.WriteField("background", background); err != nil {
			return nil, err
		}
	}
	field := imageEditFieldName(len(req.Images))
	for index, imageURL := range req.Images {
		input, err := c.imageEditInput(ctx, imageURL, index)
		if err != nil {
			return nil, err
		}
		part, err := writer.CreatePart(imageEditPartHeaderForField(field, input.filename, input.mediaType))
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(input.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	httpReq, err := c.newImageRequest(ctx, "images/edits", body.Bytes())
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.imageHTTPClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, openAICompatibleError(fmt.Errorf("openai-compatible images edit failed"), &openAIErrorCapture{statusCode: resp.StatusCode, body: string(errBody)})
	}
	images, usage, err := decodeOpenAIImagesResponse(resp.Body)
	if err != nil {
		return nil, err
	}
	return &ImageGenerateResponse{Provider: c.cfg.EffectiveProvider(), Model: req.Model, Images: images, Usage: usage}, nil
}

// openAIImageBackground 给 gpt-image 系列钉死不透明背景。不传时模型自己挑，改图
// 常出大片半透明像素，QQ 深色模式下透出底色成黑斑；Diana 从不需要透明图。
// 别的模型（dall-e、中转上的 flux 等）不认这个字段，可能直接报参数错，所以不带。
func openAIImageBackground(model string) string {
	if strings.Contains(strings.ToLower(model), "gpt-image") {
		return "opaque"
	}
	return ""
}

func imageRequestWithDefaults(req ImageGenerateRequest, cfg ProviderConfig) ImageGenerateRequest {
	if strings.TrimSpace(req.Model) == "" {
		req.Model = cfg.ImageModelWithDefault()
	}
	if strings.TrimSpace(req.Size) == "" {
		req.Size = "1024x1024"
	}
	if req.N <= 0 {
		req.N = 1
	}
	return req
}

func imageEditRequestWithDefaults(req ImageEditRequest, cfg ProviderConfig) ImageEditRequest {
	if strings.TrimSpace(req.Model) == "" {
		req.Model = cfg.ImageModelWithDefault()
	}
	if strings.TrimSpace(req.Size) == "" {
		req.Size = "1024x1024"
	}
	if req.N <= 0 {
		req.N = 1
	}
	return req
}

func decodeOpenAIImagesResponse(reader io.Reader) ([]string, Usage, error) {
	var payload struct {
		Data []struct {
			URL     string `json:"url,omitempty"`
			B64JSON string `json:"b64_json,omitempty"`
		} `json:"data"`
		Usage any `json:"usage,omitempty"`
	}
	if err := json.NewDecoder(reader).Decode(&payload); err != nil {
		return nil, Usage{}, err
	}
	images := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		if value := strings.TrimSpace(item.URL); value != "" {
			images = append(images, value)
			continue
		}
		if value := strings.TrimSpace(item.B64JSON); value != "" {
			images = append(images, "data:"+openAIBase64ImageMediaType(value)+";base64,"+value)
		}
	}
	if len(images) == 0 {
		return nil, Usage{}, errors.New("llm: image output is empty")
	}
	return images, usageFromPayload(payload.Usage), nil
}

// openAIBase64ImageMediaType 按解码后的文件头认格式。接口不在 data 里报格式，
// 以前一律标成 image/png，指定了 output_format 的 GIF、JPEG、WebP 也被当成 PNG。
// 认不出来时仍按 PNG，那是上游的默认格式。
func openAIBase64ImageMediaType(encoded string) string {
	head := encoded
	if len(head) > 64 {
		head = head[:64]
	}
	data, err := base64.StdEncoding.DecodeString(head[:len(head)/4*4])
	if err != nil || len(data) == 0 {
		return "image/png"
	}
	if detected := http.DetectContentType(data); strings.HasPrefix(detected, "image/") {
		return detected
	}
	return "image/png"
}

type imageEditInputData struct {
	data      []byte
	mediaType string
	filename  string
}

const maxImageEditInputBytes = 20 << 20

func (c *openAICompatibleClient) imageEditInput(ctx context.Context, value string, index int) (imageEditInputData, error) {
	return imageEditInputFrom(ctx, newImageEditSource(c.cfg, c.httpClient), value, index)
}

// imageEditInputFrom 把一张源图读成字节：data URI、绝对路径的本地文件、http(s) 链接。
// 抽成包级函数是为了让 Gemini 那条生图链路用同一套输入规则——同一张图在两个提供商
// 之间换来换去时，能不能读、读成什么 MIME，不该取决于选中了谁。
func imageEditInputFrom(ctx context.Context, source imageEditSource, value string, index int) (imageEditInputData, error) {
	input, err := rawImageEditInputFrom(ctx, source, value, index)
	if err != nil {
		return imageEditInputData{}, err
	}
	return normalizeImageEditInput(input, index)
}

func rawImageEditInputFrom(ctx context.Context, source imageEditSource, value string, index int) (imageEditInputData, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return imageEditInputData{}, errors.New("llm: image edit input is empty")
	}
	if input, ok := dataImageInput(value); ok {
		return imageEditInputData{
			data:      input.Data,
			mediaType: input.MediaType,
			filename:  imageEditFilename("image", input.MediaType, index),
		}, nil
	}
	if strings.HasPrefix(value, "file://") {
		value = strings.TrimPrefix(value, "file://")
	}
	if filepath.IsAbs(value) {
		return localImageEditInput(value, index)
	}
	if parsed, err := url.Parse(value); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
		return remoteImageEditInput(ctx, source, value, parsed, index)
	}
	return imageEditInputData{}, fmt.Errorf("llm: unsupported image edit input %q", value)
}

func localImageEditInput(path string, index int) (imageEditInputData, error) {
	file, err := os.Open(path)
	if err != nil {
		return imageEditInputData{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxImageEditInputBytes+1))
	if err != nil {
		return imageEditInputData{}, err
	}
	if len(data) == 0 {
		return imageEditInputData{}, errors.New("llm: local image is empty")
	}
	if len(data) > maxImageEditInputBytes {
		return imageEditInputData{}, errors.New("llm: local image is too large")
	}
	mediaType := imageContentTypeForEdit(imageMediaTypeFromPath(path), data)
	return imageEditInputData{
		data:      data,
		mediaType: mediaType,
		filename:  imageEditFilename(filepath.Base(path), mediaType, index),
	}, nil
}

func remoteImageEditInput(ctx context.Context, source imageEditSource, value string, parsed *url.URL, index int) (imageEditInputData, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, value, nil)
	if err != nil {
		return imageEditInputData{}, err
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	if source.sameOrigin(parsed) {
		for name, values := range source.headers {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	httpClient := source.clientFor(parsed)
	resp, err := httpClient.Do(req)
	if err != nil {
		return imageEditInputData{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return imageEditInputData{}, fmt.Errorf("llm: image download failed: status=%d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageEditInputBytes+1))
	if err != nil {
		return imageEditInputData{}, err
	}
	if len(data) == 0 {
		return imageEditInputData{}, errors.New("llm: downloaded image is empty")
	}
	if len(data) > maxImageEditInputBytes {
		return imageEditInputData{}, errors.New("llm: downloaded image is too large")
	}
	mediaType := imageContentTypeForEdit(resp.Header.Get("Content-Type"), data)
	return imageEditInputData{
		data:      data,
		mediaType: mediaType,
		filename:  imageEditFilename(filepath.Base(parsed.Path), mediaType, index),
	}, nil
}

// imageEditFieldName 是源图在 multipart 里的字段名。多张图必须用数组写法 image[]：
// OpenAI 官方接口对重复的 image 直接 400 duplicate_parameter，而 sub2api 这类网关
// 两种写法都收。一张图仍用 image，和以前发出去的请求一模一样。
func imageEditFieldName(count int) string {
	if count > 1 {
		return "image[]"
	}
	return "image"
}

func imageEditPartHeaderForField(field, filename, mediaType string) textproto.MIMEHeader {
	header := make(textproto.MIMEHeader)
	filename = strings.ReplaceAll(filename, `"`, "")
	if strings.TrimSpace(filename) == "" {
		filename = "image.png"
	}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, filename))
	header.Set("Content-Type", mediaType)
	return header
}

func imageEditFilename(base string, mediaType string, index int) string {
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == "/" {
		base = fmt.Sprintf("image-%d", index+1)
	}
	if filepath.Ext(base) != "" {
		return base
	}
	switch strings.ToLower(mediaType) {
	case "image/jpeg":
		return base + ".jpg"
	case "image/webp":
		return base + ".webp"
	case "image/gif":
		return base + ".gif"
	default:
		return base + ".png"
	}
}

func imageContentTypeForEdit(header string, body []byte) string {
	if mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(header)); err == nil && strings.HasPrefix(mediaType, "image/") {
		return mediaType
	}
	if len(body) > 0 {
		detected := http.DetectContentType(body)
		if strings.HasPrefix(detected, "image/") {
			return detected
		}
	}
	return "image/png"
}

// deepSeekReasoningEffort 把统一档位折算成 DeepSeek 认的三档，和它文档里的
// 兼容映射一致；自己折算是为了不依赖网关或旧版本的隐式兼容。
var deepSeekReasoningEffort = map[string]string{
	"minimal": "low",
	"low":     "low",
	"medium":  "high",
	"high":    "high",
	"xhigh":   "high",
	"max":     "max",
	"ultra":   "max",
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// sessionAffinityHeaders 是中转网关用来做会话亲和的请求头。
//
// 缓存命中靠前缀逐字节匹配，但缓存状态存在具体某台上游机器上：请求得落到持有
// 那份缓存的机器才读得到。prompt_cache_key 是 OpenAI 的 body 字段，中转网关未必
// 读它——sub2api 的调度就是先查这几个请求头、再回落到 body 的 prompt_cache_key，
// 两样都没有时才按内容推导，而内容推导会被工具定义和首条消息的变化带偏。
//
// 值和 prompt_cache_key 用同一个哈希：它已经脱敏，不含群号和用户名，也不随同群
// 发言者或工具加载变化。只发会话类请求；图片这类无状态端点不带。
var sessionAffinityHeaders = []string{"X-Session-Affinity", "X-Session-Id", "X-Conversation-Id"}

// sessionAffinityRequestOptions 给 SDK 路径补同样的头。客户端级的自定义头在构造
// 时就烘进去了，所以这里同样跳过用户配过的名字。
func (c *openAICompatibleClient) sessionAffinityRequestOptions(key string) []option.RequestOption {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	names := c.sessionAffinityHeaderNames()
	opts := make([]option.RequestOption, 0, len(names))
	for _, name := range names {
		opts = append(opts, option.WithHeader(name, key))
	}
	return opts
}

// sessionAffinityHeaderNames 去掉用户已经在配置档里显式写过的同名头：那是部署方
// 对自己网关的了解，不该被我们覆盖。
func sessionAffinityHeaderNames(cfg ProviderConfig) []string {
	configured := normalizeHeaders(cfg.NormalizedHeaders())
	names := make([]string, 0, len(sessionAffinityHeaders))
	for _, name := range sessionAffinityHeaders {
		if _, ok := configured[http.CanonicalHeaderKey(name)]; ok {
			continue
		}
		names = append(names, name)
	}
	return names
}

func (c *openAICompatibleClient) sessionAffinityHeaderNames() []string {
	return sessionAffinityHeaderNames(c.cfg)
}

func (c *openAICompatibleClient) newOpenAIRequest(ctx context.Context, endpoint string, body []byte, sessionAffinity string) (*http.Request, error) {
	return c.newOpenAIRequestWithBaseURL(ctx, c.cfg.BaseURL, endpoint, body, sessionAffinity)
}

func (c *openAICompatibleClient) newImageRequest(ctx context.Context, endpoint string, body []byte) (*http.Request, error) {
	return c.newOpenAIRequestWithBaseURL(ctx, c.cfg.ImageBaseURLWithDefault(), endpoint, body, "")
}

func (c *openAICompatibleClient) newOpenAIRequestWithBaseURL(ctx context.Context, configuredBaseURL string, endpoint string, body []byte, sessionAffinity string) (*http.Request, error) {
	baseURL := strings.TrimSpace(configuredBaseURL)
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	requestURL, err := joinOpenAICompatibleURL(baseURL, endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	// 先写会话亲和头，再写配置档里的自定义头：同名时以部署方配置的为准。
	if sessionAffinity = strings.TrimSpace(sessionAffinity); sessionAffinity != "" {
		for _, name := range c.sessionAffinityHeaderNames() {
			req.Header.Set(name, sessionAffinity)
		}
	}
	for name, value := range normalizeHeaders(c.cfg.NormalizedHeaders()) {
		req.Header.Set(name, value)
	}
	if userAgent := c.cfg.UserAgentWithDefault(); strings.TrimSpace(userAgent) != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	return req, nil
}

func newTextHTTPClient(base *http.Client, cfg ProviderConfig) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	client := *base
	if cfg.Timeout > 0 {
		client.Timeout = cfg.Timeout
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = openAISSETransport{base: transport}
	return &client
}

func newImageHTTPClient(base *http.Client, cfg ProviderConfig) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	client := *base
	if timeout := cfg.ImageTimeoutWithDefault(); timeout > 0 {
		client.Timeout = timeout
	}
	origin := strings.TrimSpace(cfg.ImageOrigin)
	if origin == "" {
		return &client
	}

	inner := base.Transport
	limits, _ := inner.(*requestLimitTransport)
	if limits != nil {
		inner = limits.base
	}
	transport := cloneHTTPTransport(inner)
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network string, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, origin)
	}
	client.Transport = transport
	if limits != nil {
		rewrapped := *limits
		rewrapped.base = transport
		client.Transport = &rewrapped
	}
	return &client
}

func cloneHTTPTransport(roundTripper http.RoundTripper) *http.Transport {
	if roundTripper == nil {
		return http.DefaultTransport.(*http.Transport).Clone()
	}
	if transport, ok := roundTripper.(*http.Transport); ok {
		return transport.Clone()
	}
	return http.DefaultTransport.(*http.Transport).Clone()
}

type openAITextEventStreamResult struct {
	Text        string
	Usage       Usage
	Diagnostics openAIChatCompletionDiagnostics
}

type openAIStreamEventResult struct {
	DeltaText          string
	DeltaTextKey       string
	FinalText          string
	FinalTextKey       string
	FinalTextAggregate bool
	Usage              Usage
	FinishReasons      []string
	ReasoningSeen      bool
	RefusalSeen        bool
	ToolCallsSeen      bool
	FunctionSeen       bool
}

type openAIStreamTextPart struct {
	key  string
	text string
}

type openAIStreamTextAccumulator struct {
	parts []openAIStreamTextPart
}

func (a *openAIStreamTextAccumulator) append(key string, text string) {
	if text == "" {
		return
	}
	part := a.part(key)
	part.text += text
}

func (a *openAIStreamTextAccumulator) applySnapshot(key string, text string) {
	if text == "" {
		return
	}
	part := a.part(key)
	part.text = reconcileOpenAITextSnapshot(part.text, text)
}

func (a *openAIStreamTextAccumulator) applyGlobalSnapshot(text string) {
	if text == "" {
		return
	}
	merged := reconcileOpenAITextSnapshot(a.text(), text)
	a.parts = []openAIStreamTextPart{{key: "default", text: merged}}
}

func (a *openAIStreamTextAccumulator) part(key string) *openAIStreamTextPart {
	if key == "" {
		key = "default"
	}
	for index := range a.parts {
		if a.parts[index].key == key {
			return &a.parts[index]
		}
	}
	a.parts = append(a.parts, openAIStreamTextPart{key: key})
	return &a.parts[len(a.parts)-1]
}

func (a *openAIStreamTextAccumulator) text() string {
	var builder strings.Builder
	for _, part := range a.parts {
		builder.WriteString(part.text)
	}
	return builder.String()
}

func decodeOpenAITextEventStream(reader io.Reader) (string, Usage, error) {
	result, err := decodeOpenAITextEventStreamResult(reader)
	return result.Text, result.Usage, err
}

func decodeOpenAITextEventStreamResult(reader io.Reader) (openAITextEventStreamResult, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var textAccumulator openAIStreamTextAccumulator
	var usage Usage
	var finishReasons []string
	var reasoningSeen bool
	var refusalSeen bool
	var toolCallsSeen bool
	var functionSeen bool
	var eventName string
	var dataLines []string
	result := func() openAITextEventStreamResult {
		text := strings.TrimSpace(textAccumulator.text())
		return openAITextEventStreamResult{
			Text:  text,
			Usage: usage,
			Diagnostics: openAIChatCompletionDiagnostics{
				FinishReasons: finishReasons,
				ReasoningSeen: reasoningSeen,
				RefusalSeen:   refusalSeen,
				ToolCallsSeen: toolCallsSeen,
				FunctionSeen:  functionSeen,
				Usage:         usage,
			},
		}
	}
	flush := func() (bool, error) {
		if len(dataLines) == 0 {
			eventName = ""
			return false, nil
		}
		data := strings.TrimSpace(strings.Join(dataLines, "\n"))
		eventName = strings.TrimSpace(eventName)
		dataLines = nil
		if data == "" {
			return false, nil
		}
		if data == "[DONE]" {
			return true, nil
		}
		eventResult, err := textFromOpenAIStreamEvent(eventName, []byte(data))
		if err != nil {
			return false, err
		}
		textAccumulator.append(eventResult.DeltaTextKey, eventResult.DeltaText)
		if strings.TrimSpace(eventResult.FinalText) != "" {
			switch {
			case !eventResult.FinalTextAggregate:
				textAccumulator.append(eventResult.FinalTextKey, eventResult.FinalText)
			case eventResult.FinalTextKey == "":
				textAccumulator.applyGlobalSnapshot(eventResult.FinalText)
			default:
				textAccumulator.applySnapshot(eventResult.FinalTextKey, eventResult.FinalText)
			}
		}
		if hasOpenAIUsage(eventResult.Usage) {
			usage = eventResult.Usage
		}
		finishReasons = appendOpenAIFinishReasons(finishReasons, eventResult.FinishReasons...)
		reasoningSeen = reasoningSeen || eventResult.ReasoningSeen
		refusalSeen = refusalSeen || eventResult.RefusalSeen
		toolCallsSeen = toolCallsSeen || eventResult.ToolCallsSeen
		functionSeen = functionSeen || eventResult.FunctionSeen
		eventName = ""
		return false, nil
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			done, err := flush()
			if err != nil {
				return openAITextEventStreamResult{}, err
			}
			if done {
				return result(), nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(rest))
		}
	}
	if err := scanner.Err(); err != nil {
		return openAITextEventStreamResult{}, err
	}
	_, err := flush()
	if err != nil {
		return openAITextEventStreamResult{}, err
	}
	return result(), nil
}

func resolveOpenAIStreamText(deltaText string, finalText string) string {
	return strings.TrimSpace(reconcileOpenAITextSnapshot(deltaText, finalText))
}

func reconcileOpenAITextSnapshot(current string, snapshot string) string {
	switch {
	case snapshot == "":
		return current
	case current == "":
		return snapshot
	case strings.HasPrefix(snapshot, current):
		return snapshot
	case strings.HasPrefix(current, snapshot):
		return current
	default:
		return current + snapshot
	}
}

type openAIActivityReader struct {
	reader   io.Reader
	activity chan<- struct{}
}

func (r openAIActivityReader) Read(buffer []byte) (int, error) {
	n, err := r.reader.Read(buffer)
	if n > 0 {
		select {
		case r.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

func readOpenAIResponseBodyWithIdleTimeout(
	ctx context.Context,
	body io.ReadCloser,
	timeout time.Duration,
	timeoutKind string,
	read func(io.Reader) error,
) error {
	if timeout <= 0 {
		return read(body)
	}

	activity := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		defer recoverBackgroundLLMPanic(done, timeoutKind+" reader")
		done <- read(openAIActivityReader{reader: body, activity: activity})
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-activity:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
		case <-timer.C:
			_ = body.Close()
			return fmt.Errorf("llm: %s idle timeout after %s: %w", timeoutKind, timeout, context.DeadlineExceeded)
		case <-ctx.Done():
			_ = body.Close()
			return ctx.Err()
		}
	}
}

func decodeOpenAITextEventStreamWithIdleTimeout(ctx context.Context, body io.ReadCloser, timeout time.Duration) (openAITextEventStreamResult, error) {
	var result openAITextEventStreamResult
	err := readOpenAIResponseBodyWithIdleTimeout(ctx, body, timeout, "stream", func(reader io.Reader) error {
		var decodeErr error
		result, decodeErr = decodeOpenAITextEventStreamResult(reader)
		return decodeErr
	})
	if err != nil {
		// 空闲超时或取消时读取协程可能还在往 result 里写（关掉 body 之后它才会从
		// 阻塞读里出来），这时去读 result 是数据竞争。出错时调用方本来也不用它。
		return openAITextEventStreamResult{}, err
	}
	return result, nil
}

func textFromOpenAIStreamEvent(eventName string, data []byte) (openAIStreamEventResult, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return openAIStreamEventResult{}, fmt.Errorf("llm: decode openai-compatible event stream: %w", err)
	}
	if errMessage := streamErrorMessage(root); errMessage != "" {
		return openAIStreamEventResult{}, errors.New(errMessage)
	}
	eventType := stringField(root, "type")
	if eventName == "" {
		eventName = eventType
	}
	eventName = strings.ToLower(strings.TrimSpace(eventName))
	usage := usageFromPayload(root["usage"])
	switch eventName {
	case "response.output_text.delta":
		return openAIStreamEventResult{DeltaText: openAIContentText(root["delta"]), DeltaTextKey: openAIResponseTextKey(root), Usage: usage}, nil
	case "response.output_text.done":
		text := firstOpenAIContentText(root, "text", "output_text")
		if key := openAIResponseTextKey(root); key != "" {
			return openAIStreamEventResult{FinalText: text, FinalTextKey: key, FinalTextAggregate: true, Usage: usage}, nil
		}
		return openAIStreamEventResult{DeltaText: text, Usage: usage}, nil
	case "response.completed":
		return openAIStreamEventResult{FinalText: textFromCompletedResponse(root), FinalTextAggregate: true, Usage: usageFromCompletedResponse(root)}, nil
	case "response.failed", "error":
		if msg := streamErrorMessage(root); msg != "" {
			return openAIStreamEventResult{}, errors.New(msg)
		}
	}
	if strings.HasPrefix(eventName, "response.reasoning") {
		return openAIStreamEventResult{ReasoningSeen: true, Usage: usage}, nil
	}
	if strings.HasPrefix(eventName, "response.refusal") {
		return openAIStreamEventResult{RefusalSeen: true, Usage: usage}, nil
	}
	if strings.HasPrefix(eventName, "response.") {
		return openAIStreamEventResult{Usage: usage}, nil
	}
	completion := chatCompletionResultFromPayload(root)
	if completion.HasProtocolData() {
		deltaText := completion.DeltaText
		finalText := completion.FinalText
		finalAggregate := openAIStreamEventIsFinal(eventName, root)
		if !finalAggregate {
			deltaText += finalText
			finalText = ""
		}
		return openAIStreamEventResult{
			DeltaText:          deltaText,
			FinalText:          finalText,
			FinalTextAggregate: finalAggregate,
			Usage:              usage,
			FinishReasons:      completion.FinishReasons,
			ReasoningSeen:      completion.ReasoningSeen,
			RefusalSeen:        completion.RefusalSeen,
			ToolCallsSeen:      completion.ToolCallsSeen,
			FunctionSeen:       completion.FunctionSeen,
		}, nil
	}
	return openAIStreamEventResult{DeltaText: firstOpenAIContentText(root, "delta", "text", "output_text"), Usage: usage}, nil
}

func openAIStreamEventIsFinal(eventName string, root map[string]any) bool {
	if done, ok := root["done"].(bool); ok && done {
		return true
	}
	switch eventName {
	case "done", "final", "message.done", "completion.done":
		return true
	default:
		return false
	}
}

func openAIResponseTextKey(root map[string]any) string {
	outputIndex, outputOK := openAIStreamIndex(root["output_index"])
	contentIndex, contentOK := openAIStreamIndex(root["content_index"])
	if !outputOK && !contentOK {
		return ""
	}
	return "response:" + outputIndex + ":" + contentIndex
}

func openAIStreamIndex(value any) (string, bool) {
	switch value := value.(type) {
	case float64:
		return fmt.Sprintf("%.0f", value), true
	case string:
		if value = strings.TrimSpace(value); value != "" {
			return value, true
		}
	}
	return "-", false
}

func streamErrorMessage(root map[string]any) string {
	if message := stringField(root, "message"); message != "" {
		return message
	}
	if errPayload, ok := root["error"].(map[string]any); ok {
		if message := stringField(errPayload, "message"); message != "" {
			return message
		}
	}
	if response, ok := root["response"].(map[string]any); ok {
		if errPayload, ok := response["error"].(map[string]any); ok {
			if message := stringField(errPayload, "message"); message != "" {
				return message
			}
		}
	}
	return ""
}

func usageFromCompletedResponse(root map[string]any) Usage {
	if response, ok := root["response"].(map[string]any); ok {
		if usage := usageFromPayload(response["usage"]); usage.TotalTokens > 0 || usage.InputTokens > 0 || usage.OutputTokens > 0 {
			return usage
		}
	}
	return usageFromPayload(root["usage"])
}

func textFromCompletedResponse(root map[string]any) string {
	response, ok := root["response"].(map[string]any)
	if !ok {
		return ""
	}
	if text := firstOpenAIContentText(response, "output_text"); text != "" {
		return text
	}
	output, ok := response["output"].([]any)
	if !ok {
		return ""
	}
	var builder strings.Builder
	for _, item := range output {
		message, ok := item.(map[string]any)
		if !ok || strings.ToLower(strings.TrimSpace(stringField(message, "type"))) != "message" {
			continue
		}
		builder.WriteString(openAIContentText(message["content"]))
	}
	return builder.String()
}

func usageFromPayload(payload any) Usage {
	values, ok := payload.(map[string]any)
	if !ok {
		return Usage{}
	}
	usage := Usage{
		InputTokens:  int64Field(values, "input_tokens", "prompt_tokens"),
		OutputTokens: int64Field(values, "output_tokens", "completion_tokens"),
		TotalTokens:  int64Field(values, "total_tokens"),
	}
	// chat completions 把缓存命中放在 prompt_tokens_details 里，responses 格式
	// 则叫 input_tokens_details；两种都认，取到哪个算哪个。
	for _, key := range []string{"prompt_tokens_details", "input_tokens_details"} {
		if details, ok := values[key].(map[string]any); ok {
			if cached := int64Field(details, "cached_tokens"); cached > 0 {
				usage.CachedInputTokens = cached
				break
			}
		}
	}
	return usage
}

func openAIContentText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var builder strings.Builder
		for _, part := range value {
			switch part := part.(type) {
			case string:
				builder.WriteString(part)
			case map[string]any:
				builder.WriteString(openAIContentPartText(part))
			}
		}
		return builder.String()
	case map[string]any:
		return openAIContentPartText(value)
	default:
		return ""
	}
}

func openAIContentPartText(part map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(stringField(part, "type"))) {
	case "", "text", "output_text":
	default:
		return ""
	}
	if text := openAITextValue(part["text"]); text != "" {
		return text
	}
	return openAITextValue(part["content"])
}

func openAITextValue(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case map[string]any:
		return firstOpenAIContentText(value, "value", "text")
	case []any:
		return openAIContentText(value)
	default:
		return ""
	}
}

func firstOpenAIContentText(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if text := openAIContentText(values[key]); text != "" {
			return text
		}
	}
	return ""
}

func openAIReasoningSeen(values map[string]any) bool {
	for _, key := range []string{"reasoning_content", "reasoning", "thinking"} {
		if openAIPayloadHasValue(values[key]) {
			return true
		}
	}
	if parts, ok := values["content"].([]any); ok {
		for _, item := range parts {
			part, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(stringField(part, "type"))) {
			case "reasoning", "reasoning_content", "thinking":
				if openAIPayloadHasValue(part) {
					return true
				}
			}
		}
	}
	return false
}

func openAIRefusalSeen(values map[string]any) bool {
	if openAIPayloadHasValue(values["refusal"]) {
		return true
	}
	parts, ok := values["content"].([]any)
	if !ok {
		return false
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if !ok || strings.ToLower(strings.TrimSpace(stringField(part, "type"))) != "refusal" {
			continue
		}
		if openAIPayloadHasValue(part) {
			return true
		}
	}
	return false
}

func openAIToolCallsSeen(values map[string]any) bool {
	return openAIPayloadHasValue(values["tool_calls"]) || openAIContentPartTypeSeen(values, "tool_call", "tool_calls")
}

func openAIFunctionCallSeen(values map[string]any) bool {
	return openAIPayloadHasValue(values["function_call"]) || openAIContentPartTypeSeen(values, "function_call")
}

func openAIContentPartTypeSeen(values map[string]any, types ...string) bool {
	parts, ok := values["content"].([]any)
	if !ok {
		return false
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if !ok || !openAIPayloadHasValue(part) {
			continue
		}
		partType := strings.ToLower(strings.TrimSpace(stringField(part, "type")))
		for _, wanted := range types {
			if partType == wanted {
				return true
			}
		}
	}
	return false
}

func openAIPayloadHasValue(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(value) != ""
	case []any:
		for _, item := range value {
			if openAIPayloadHasValue(item) {
				return true
			}
		}
		return false
	case map[string]any:
		for _, item := range value {
			if openAIPayloadHasValue(item) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func hasOpenAIUsage(usage Usage) bool {
	return usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.TotalTokens > 0
}

func appendOpenAIFinishReasons(existing []string, values ...string) []string {
	for _, value := range values {
		value = normalizedOpenAIFinishReason(value)
		if value == "" {
			continue
		}
		found := false
		for _, current := range existing {
			if current == value {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, value)
		}
	}
	return existing
}

func normalizedOpenAIFinishReason(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "stop", "length", "content_filter", "tool_calls", "function_call", "max_tokens", "error", "cancelled":
		return strings.ToLower(strings.TrimSpace(value))
	case "":
		return ""
	default:
		return "other"
	}
}

// ErrCompletionHasNoText marks a successful terminal model outcome that does
// not contain user-facing text, such as a refusal or tool call.
var ErrCompletionHasNoText = errors.New("llm: completion has no user-facing text")

// ErrCompletionEmpty marks an unexplained empty Chat Completions result that
// may be retried once and then failed over to another profile.
var ErrCompletionEmpty = errors.New("llm: chat completion output is unexpectedly empty")

// ErrCompletionTruncatedNoText marks an empty completion that should skip a
// repeat attempt on the same model but may be retried through profile failover.
var ErrCompletionTruncatedNoText = errors.New("llm: completion exhausted output before user-facing text")

type openAICompletionHasNoTextError struct {
	diagnostics openAIChatCompletionDiagnostics
}

func (e *openAICompletionHasNoTextError) Error() string {
	return "llm: openai-compatible chat completions completed without text " + formatOpenAIChatCompletionDiagnostics(e.diagnostics)
}

func (e *openAICompletionHasNoTextError) Unwrap() error {
	return ErrCompletionHasNoText
}

type openAICompletionTruncatedNoTextError struct {
	diagnostics openAIChatCompletionDiagnostics
}

func (e *openAICompletionTruncatedNoTextError) Error() string {
	return "llm: openai-compatible chat completions output is empty after truncation " + formatOpenAIChatCompletionDiagnostics(e.diagnostics)
}

func (e *openAICompletionTruncatedNoTextError) Unwrap() error {
	return ErrCompletionTruncatedNoText
}

type openAICompletionEmptyError struct {
	diagnostics openAIChatCompletionDiagnostics
}

func (e *openAICompletionEmptyError) Error() string {
	return "llm: openai-compatible chat completions output is empty " + formatOpenAIChatCompletionDiagnostics(e.diagnostics)
}

func (e *openAICompletionEmptyError) Unwrap() error {
	return ErrCompletionEmpty
}

func normalizedInputAudioFormat(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "mp3") {
		return "mp3"
	}
	return "wav"
}

type openAIErrorCapture struct {
	statusCode int
	body       string
	retryAfter time.Duration
}

// openAICompatibleError 规范化 OpenAI-compatible 请求错误。
// openAIRequestError 保留上游状态码以便判断降级，渲染出的文案和原来完全一致。
// retryAfter 是上游 Retry-After 头给的等待时间，没给时为 0，不进文案。
type openAIRequestError struct {
	statusCode int
	detail     string
	retryAfter time.Duration
}

func (e *openAIRequestError) Error() string {
	return "llm: openai-compatible request failed: " + e.detail
}

func (e *openAIRequestError) retryAfterHint() time.Duration { return e.retryAfter }

func openAICompatibleError(err error, capture *openAIErrorCapture) error {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) {
		statusCode := apiErr.StatusCode
		if statusCode == 0 && apiErr.Response != nil {
			statusCode = apiErr.Response.StatusCode
		}
		body := strings.TrimSpace(apiErr.RawJSON())
		if body == "" && capture != nil {
			body = capture.body
		}
		var retryAfter time.Duration
		if apiErr.Response != nil {
			retryAfter = parseRetryAfter(apiErr.Response.Header.Get("Retry-After"))
		}
		if retryAfter == 0 && capture != nil {
			retryAfter = capture.retryAfter
		}
		// 聚合商错误格式差异很大，统一压成 status/code/type/message/body 便于前端展示。
		return &openAIRequestError{statusCode: statusCode, detail: formatOpenAIStatusError(statusCode, apiErr.Code, apiErr.Type, apiErr.Message, body), retryAfter: retryAfter}
	}
	if capture != nil && capture.statusCode >= http.StatusBadRequest {
		return &openAIRequestError{statusCode: capture.statusCode, detail: formatOpenAIStatusError(capture.statusCode, "", "", "", capture.body), retryAfter: capture.retryAfter}
	}
	return err
}

// formatOpenAIStatusError 格式化 OpenAI-compatible HTTP 错误。
func formatOpenAIStatusError(statusCode int, code, typ, message, body string) string {
	if looksLikeCloudflareBlock(body) {
		// Cloudflare HTML 页对普通用户没帮助，直接转成可读原因。
		return openAIStatusLabel(statusCode) + ": Cloudflare blocked the API request before it reached the upstream service"
	}
	body = compactErrorBody(body)
	if code == "" && typ == "" && message == "" {
		// 有些 SDK 错误没有字段，但 body 里有 {"error":{...}}，再尝试解析一次。
		code, typ, message = openAIErrorFieldsFromBody(body)
	}

	details := make([]string, 0, 4)
	if code != "" {
		details = append(details, "code="+code)
	}
	if typ != "" {
		details = append(details, "type="+typ)
	}
	if message != "" {
		details = append(details, "message="+message)
	}
	if body != "" && len(details) == 0 {
		details = append(details, "body="+body)
	}
	if len(details) == 0 {
		return openAIStatusLabel(statusCode)
	}
	return openAIStatusLabel(statusCode) + ": " + strings.Join(details, "; ")
}

// looksLikeCloudflareBlock 判断错误页面是否像 Cloudflare 拦截。
func looksLikeCloudflareBlock(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "<title>attention required!") && strings.Contains(lower, "cloudflare")
}

// openAIStatusLabel 将 HTTP 状态码转换为可读标签。
func openAIStatusLabel(statusCode int) string {
	if statusCode <= 0 {
		return "request failed"
	}
	if text := http.StatusText(statusCode); text != "" {
		return fmt.Sprintf("%d %s", statusCode, text)
	}
	return fmt.Sprintf("%d", statusCode)
}

// compactErrorBody 压缩并截断上游错误响应体。
func compactErrorBody(body string) string {
	body = strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	const maxRunes = 1000
	runes := []rune(body)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return body
}

// openAIErrorFieldsFromBody 从 JSON 错误响应中提取 code/type/message。
func openAIErrorFieldsFromBody(body string) (string, string, string) {
	var root struct {
		Code    string          `json:"code"`
		Type    string          `json:"type"`
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		return "", "", ""
	}
	if len(root.Error) > 0 {
		var nested struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(root.Error, &nested); err == nil {
			if root.Code == "" {
				root.Code = nested.Code
			}
			if root.Type == "" {
				root.Type = nested.Type
			}
			if root.Message == "" {
				root.Message = nested.Message
			}
		}
	}
	return root.Code, root.Type, root.Message
}
