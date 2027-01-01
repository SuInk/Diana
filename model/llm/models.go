// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"

	"github.com/SuInk/diana/model/netguard"
)

// OpenAI-compatible backends do not share a universal model name. The model
// must come from the backend list or an explicit user selection.
const DefaultOpenAICompatibleModel = ""

// modelListResponseLimit 是模型列表响应的读取上限。OpenRouter 这类聚合站一次返回
// 几百个模型、每个都带描述和定价，原来的 1 MiB 截断后只会报 JSON 解析失败。
const modelListResponseLimit = 16 << 20
const DefaultGeminiModel = "gemini-3.7-flash"
const DefaultAnthropicModel = "claude-sonnet-5"
const DefaultTypeSafeModel = typeSafeDefaultModel

// DefaultOpenAICompatibleUserAgent 是配置档没填 User-Agent 时发出去的客户端标识。
//
// 以前这里写死 "codex-cli/0.142.0"，冒充官方 Codex CLI。伪装有两处代价。一是版本号
// 只能是常量：上游哪天按最低版本卡，这个值就过期了，而表现是一个看不出所以然的
// 拒绝，没人会第一时间想到是 UA 里的版本号。二是订阅转发网关普遍按「originator 精确
// 匹配 + User-Agent 子串匹配」双因子认客户端（sub2api 的 AllowedClientEntry 明确
// 拒绝只有单因子的配置），只伪装 UA 本来就是半套。
//
// 改成自报家门，格式跟 pi 一致（它发的是 "pi (darwin 24.6.0; arm64)"）：产品名加
// 平台和架构，不带版本号，所以不存在过期。
//
// 确实需要冒充特定客户端的部署，在配置档里填 User-Agent 覆盖它即可；配套的
// originator 之类走自定义请求头。两者都不需要改代码。
var DefaultOpenAICompatibleUserAgent = buildDefaultUserAgent()

func buildDefaultUserAgent() string {
	return fmt.Sprintf("diana (%s; %s)", runtime.GOOS, runtime.GOARCH)
}

type ModelInfo struct {
	CanonicalModelID string   `json:"canonical_model_id,omitempty"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	// 只读：不看手动设置时的目录档位，读配置时现算，见 CatalogReasoningEfforts。
	CatalogReasoningEfforts []string `json:"catalog_reasoning_efforts,omitempty"`
	Disabled                bool     `json:"disabled,omitempty"`
	ID                      string   `json:"id"`
	Name                    string   `json:"name,omitempty"`
	Object                  string   `json:"object,omitempty"`
	OwnedBy                 string   `json:"owned_by,omitempty"`
	Created                 int64    `json:"created,omitempty"`
	InputModalities         []string `json:"input_modalities,omitempty"`
	OutputModalities        []string `json:"output_modalities,omitempty"`
	ContextWindowTokens     int64    `json:"context_window_tokens,omitempty"`
	MaxInputTokens          int64    `json:"max_input_tokens,omitempty"`
	MaxOutputTokens         int64    `json:"max_output_tokens,omitempty"`
	// SupportedGenerationMethods 是 Gemini 模型清单声明的调用方法（generateContent、
	// createDecision 等），据此判断判断类请求能不能、要不要走 Decisions 接口。
	SupportedGenerationMethods []string `json:"supported_generation_methods,omitempty"`
	// 本地补充的模型和手动覆盖值独立于上游清单，重新同步时仍须保留。
	Custom                bool               `json:"custom,omitempty"`
	ContextWindowOverride int64              `json:"context_window_override,omitempty"`
	CapabilitiesOverride  *ModelCapabilities `json:"capabilities_override,omitempty"`
	// 以下是单个模型的手动设置，见 model_overrides.go。都只按完整模型 ID 匹配，
	// 同步模型清单时和上面两项一样保留。
	MaxInputTokensOverride   int64                      `json:"max_input_tokens_override,omitempty"`
	MaxOutputTokensOverride  int64                      `json:"max_output_tokens_override,omitempty"`
	ReasoningEffortsOverride []string                   `json:"reasoning_efforts_override,omitempty"`
	ReasoningMode            string                     `json:"reasoning_mode,omitempty"`
	ReasoningParams          map[string]json.RawMessage `json:"reasoning_params,omitempty"`
}

type ModelCapabilities struct {
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

// DefaultModel 返回 provider 对应的默认文本模型。
func DefaultModel(provider Provider) string {
	switch provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		return DefaultOpenAICompatibleModel
	case ProviderGemini:
		return DefaultGeminiModel
	case ProviderAnthropic:
		return DefaultAnthropicModel
	case ProviderTypeSafe:
		return DefaultTypeSafeModel
	default:
		return ""
	}
}

// ModelPresets 返回 provider 的本地模型预设。
// ModelPresets 不再向界面暴露内置模型。模型列表只能来自上游实时同步或用户手填，
// 否则默认值会被误解为已经验证可用。
func ModelPresets(provider Provider) []ModelInfo {
	return nil
}

// ListModels 读取指定 provider 的可用模型列表。
func ListModels(ctx context.Context, cfg ProviderConfig, opts ...ClientOption) ([]ModelInfo, error) {
	cfg = cfg.WithDefaults()
	if cfg.ChatGPTBinding != "" {
		return cfg.Models, nil
	}
	RegisterProviderSecrets(cfg)
	options := clientOptions{
		httpClient: http.DefaultClient,
	}
	for _, opt := range opts {
		opt(&options)
	}
	// 拉模型列表和发请求走同一套凭据，否则「测试连接通了但列不出模型」。
	options.httpClient = httpClientWithRequestLimits(options.httpClient, cfg)

	switch cfg.Provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		// OpenAI-compatible 供应商差异最大，必须实时请求后端模型列表。
		return listOpenAICompatibleModels(ctx, cfg, options.httpClient)
	case ProviderGemini:
		return listGeminiModels(ctx, cfg, options.httpClient)
	case ProviderAnthropic:
		return listAnthropicModels(ctx, cfg, options.httpClient)
	case ProviderTypeSafe:
		// System One 接口没有模型列表端点。jev-latest 会跟着上游滚动，固定版本号
		// 需要时在界面里手填。
		return []ModelInfo{{ID: typeSafeDefaultModel, Name: "Jev（最新）", OwnedBy: "typesafe"}}, nil
	default:
		return nil, fmt.Errorf("llm: model listing is not supported for provider %q", cfg.Provider)
	}
}

func listGeminiModels(ctx context.Context, cfg ProviderConfig, client *http.Client) ([]ModelInfo, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, ErrMissingAPIKey
	}
	baseURL := normalizeGeminiBaseURL(cfg.BaseURL)
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com"
	}
	models := make([]ModelInfo, 0, 32)
	seen := map[string]bool{}
	pageToken := ""
	for page := 0; page < 100; page++ {
		endpoint := strings.TrimRight(baseURL, "/") + "/v1beta/models?pageSize=1000"
		if pageToken != "" {
			endpoint += "&pageToken=" + url.QueryEscape(pageToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		if apiKey := strings.TrimSpace(cfg.APIKey); apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}
		if userAgent := cfg.UserAgentWithDefault(); userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		for key, value := range cfg.NormalizedHeaders() {
			req.Header.Set(key, value)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, modelListHTTPError{statusCode: resp.StatusCode, requestURL: endpoint, contentType: resp.Header.Get("Content-Type"), body: string(body)}
		}
		var payload struct {
			Models []struct {
				Name             string   `json:"name"`
				DisplayName      string   `json:"displayName"`
				InputTokenLimit  int64    `json:"inputTokenLimit"`
				OutputTokenLimit int64    `json:"outputTokenLimit"`
				SupportedMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, modelListDecodeError{requestURL: endpoint, statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body), cause: err}
		}
		for _, item := range payload.Models {
			id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			models = append(models, ModelInfo{ID: id, Name: strings.TrimSpace(item.DisplayName), Object: "model", OwnedBy: "google", ContextWindowTokens: item.InputTokenLimit, MaxInputTokens: item.InputTokenLimit, MaxOutputTokens: item.OutputTokenLimit, SupportedGenerationMethods: item.SupportedMethods})
		}
		pageToken = strings.TrimSpace(payload.NextPageToken)
		if pageToken == "" {
			break
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("llm: Gemini model list response has no models")
	}
	return models, nil
}

// anthropicModelListMaxPages 限制翻页次数：上游一直回 has_more 时不能无限请求下去。
const anthropicModelListMaxPages = 20

// listAnthropicModels 读取 Anthropic 原生协议的 GET /v1/models。
//
// 官方接口和 sub2api 这类 Claude 中转都提供这个端点。以前这里直接报「无法实时同步」，
// 接口按上游失败回 502，套了反向代理的部署常把 502 的正文换成代理自己的错误页，
// 用户只看到一句「后端出错（HTTP 502）」，连「请手动添加」的提示都看不到。
//
// 路径跟 SDK 拼 /v1/messages 的方式一致：BaseURL 是不带 /v1 的根地址。
func listAnthropicModels(ctx context.Context, cfg ProviderConfig, httpClient *http.Client) ([]ModelInfo, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, ErrMissingAPIKey
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}
	endpoint, err := joinOpenAICompatibleURL(baseURL, "v1/models")
	if err != nil {
		return nil, err
	}
	models := make([]ModelInfo, 0, 32)
	afterID := ""
	for page := 0; page < anthropicModelListMaxPages; page++ {
		query := url.Values{"limit": {"1000"}}
		if afterID != "" {
			query.Set("after_id", afterID)
		}
		requestURL := endpoint + "?" + query.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("anthropic-version", "2023-06-01")
		if apiKey := strings.TrimSpace(cfg.APIKey); apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		if userAgent := cfg.UserAgentWithDefault(); userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		for name, value := range cfg.NormalizedHeaders() {
			req.Header.Set(name, value)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := netguard.ReadResponseBody(resp, modelListResponseLimit)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return nil, modelListHTTPError{statusCode: resp.StatusCode, requestURL: requestURL, contentType: resp.Header.Get("Content-Type"), body: string(body)}
		}
		// 中转站有的回 Anthropic 格式（data + has_more），有的回 OpenAI 格式，
		// 都走通用解析；翻页字段只有 Anthropic 格式才有。
		pageModels, err := decodeOpenAICompatibleModels(body)
		if err != nil {
			if page > 0 {
				break
			}
			return nil, modelListDecodeError{requestURL: requestURL, statusCode: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: string(body), cause: err}
		}
		for i := range pageModels {
			if pageModels[i].OwnedBy == "" {
				pageModels[i].OwnedBy = "anthropic"
			}
		}
		models = append(models, pageModels...)
		var paging struct {
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		_ = json.Unmarshal(body, &paging)
		next := strings.TrimSpace(paging.LastID)
		if !paging.HasMore || next == "" || next == afterID {
			break
		}
		afterID = next
	}
	return uniqueModels(models), nil
}

// listOpenAICompatibleModels 从 OpenAI-compatible 后端读取模型列表。
func listOpenAICompatibleModels(ctx context.Context, cfg ProviderConfig, httpClient *http.Client) ([]ModelInfo, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, ErrMissingAPIKey
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}

	primary, err := requestOpenAICompatibleModels(ctx, httpClient, baseURL, "model", cfg.APIKey, cfg.UserAgentWithDefault(), cfg.NormalizedHeaders())
	if err == nil {
		return primary, nil
	}
	if !isModelListFallbackError(err) {
		return nil, err
	}
	// Some gateways use /model while the standard endpoint is /models. A
	// malformed success response is also a useful signal to try the standard
	// endpoint because reverse proxies often return an HTML page for /model.
	return requestOpenAICompatibleModels(ctx, httpClient, baseURL, "models", cfg.APIKey, cfg.UserAgentWithDefault(), cfg.NormalizedHeaders())
}

// requestOpenAICompatibleModels 请求指定模型列表 endpoint。
func requestOpenAICompatibleModels(ctx context.Context, httpClient *http.Client, baseURL, endpoint, apiKey, userAgent string, headers map[string]string) ([]ModelInfo, error) {
	requestURL, err := joinOpenAICompatibleURL(baseURL, endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	for name, value := range normalizeHeaders(headers) {
		req.Header.Set(name, value)
	}
	if strings.TrimSpace(userAgent) != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := netguard.ReadResponseBody(resp, modelListResponseLimit)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		// 保留响应 body，前端/日志能看到上游拒绝模型列表请求的真实原因。
		return nil, modelListHTTPError{
			statusCode:  resp.StatusCode,
			requestURL:  req.URL.String(),
			contentType: resp.Header.Get("Content-Type"),
			body:        string(body),
		}
	}

	models, err := decodeOpenAICompatibleModels(body)
	if err != nil {
		return nil, modelListDecodeError{
			requestURL:  req.URL.String(),
			statusCode:  resp.StatusCode,
			contentType: resp.Header.Get("Content-Type"),
			body:        string(body),
			cause:       err,
		}
	}
	return uniqueModels(models), nil
}

// joinOpenAICompatibleURL 拼接 OpenAI-compatible BaseURL 和 endpoint。
func joinOpenAICompatibleURL(baseURL, endpoint string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", fmt.Errorf("llm: invalid base url: %w", err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("llm: invalid base url %q", baseURL)
	}
	// BaseURL 可能已经包含 /v1，拼接 endpoint 时保留路径但清掉 query/fragment。
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/" + strings.TrimLeft(endpoint, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

type modelListHTTPError struct {
	statusCode  int
	requestURL  string
	contentType string
	body        string
}

// Error 返回模型列表 HTTP 错误文本。
func (e modelListHTTPError) Error() string {
	return fmt.Sprintf(
		"模型列表请求失败\n请求：GET %s\n状态：%d %s\n响应类型：%s\n响应：%s",
		e.requestURL,
		e.statusCode,
		http.StatusText(e.statusCode),
		firstNonEmptyModelDetail(e.contentType, "未知"),
		responsePreview(e.body),
	)
}

type modelListDecodeError struct {
	requestURL  string
	statusCode  int
	contentType string
	body        string
	cause       error
}

func (e modelListDecodeError) Error() string {
	return fmt.Sprintf(
		"模型列表响应无法解析\n请求：GET %s\n状态：%d %s\n响应类型：%s\n解析错误：%v\n响应：%s",
		e.requestURL,
		e.statusCode,
		http.StatusText(e.statusCode),
		firstNonEmptyModelDetail(e.contentType, "未知"),
		e.cause,
		responsePreview(e.body),
	)
}

// isModelListFallbackError 判断模型列表错误是否可以尝试备用 endpoint。
func isModelListFallbackError(err error) bool {
	if _, ok := err.(modelListDecodeError); ok {
		return true
	}
	httpErr, ok := err.(modelListHTTPError)
	return ok && (httpErr.statusCode == http.StatusNotFound || httpErr.statusCode == http.StatusMethodNotAllowed)
}

func responsePreview(body string) string {
	const limit = 600
	body = strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	if body == "" {
		return "（空响应）"
	}
	runes := []rune(body)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return body
}

func firstNonEmptyModelDetail(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// decodeOpenAICompatibleModels 解码 OpenAI-compatible 模型列表响应。
func decodeOpenAICompatibleModels(body []byte) ([]ModelInfo, error) {
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("llm: decode model list: %w", err)
	}

	models := modelInfosFromPayload(payload)
	if len(models) == 0 {
		return nil, fmt.Errorf("llm: model list response has no models")
	}
	return models, nil
}

// modelInfosFromPayload 从任意响应结构中提取模型列表。
func modelInfosFromPayload(payload any) []ModelInfo {
	switch value := payload.(type) {
	case []any:
		return modelInfosFromArray(value)
	case map[string]any:
		// 兼容 OpenAI 标准 data，也兼容一些聚合商返回 models/model/model_list。
		for _, key := range []string{"data", "models", "model", "model_list"} {
			if nested, ok := value[key]; ok {
				if models := modelInfosFromPayload(nested); len(models) > 0 {
					return models
				}
			}
		}
		if model := modelInfoFromPayload(value); model.ID != "" {
			return []ModelInfo{model}
		}
	}
	return nil
}

// modelInfosFromArray 从数组响应中提取模型列表。
func modelInfosFromArray(items []any) []ModelInfo {
	out := make([]ModelInfo, 0, len(items))
	for _, item := range items {
		model := modelInfoFromPayload(item)
		if model.ID != "" {
			out = append(out, model)
		}
	}
	return out
}

// modelInfoFromPayload 从单个响应项中提取模型信息。
func modelInfoFromPayload(payload any) ModelInfo {
	switch value := payload.(type) {
	case string:
		// 有些后端直接返回 ["model-a","model-b"]。
		return ModelInfo{ID: value}
	case map[string]any:
		model := ModelInfo{
			ID:                  stringField(value, "id", "model", "name"),
			Name:                stringField(value, "name", "display_name"),
			Object:              stringField(value, "object"),
			OwnedBy:             stringField(value, "owned_by", "ownedBy", "owner"),
			Created:             int64Field(value, "created", "created_at"),
			InputModalities:     stringSliceField(value, "input_modalities", "inputModalities"),
			OutputModalities:    stringSliceField(value, "output_modalities", "outputModalities"),
			ContextWindowTokens: int64Field(value, "context_window_tokens", "context_window", "context_length", "max_context_length"),
			MaxInputTokens:      int64Field(value, "max_input_tokens", "input_token_limit"),
			MaxOutputTokens:     int64Field(value, "max_output_tokens", "output_token_limit"),
		}
		// models.dev uses modalities.input/output while OpenRouter-style catalogs
		// commonly put input_modalities/output_modalities under architecture.
		for _, capabilities := range []map[string]any{
			nestedObject(value, "modalities"),
			nestedObject(value, "architecture"),
		} {
			if capabilities == nil {
				continue
			}
			if len(model.InputModalities) == 0 {
				model.InputModalities = stringSliceField(capabilities, "input", "input_modalities", "inputModalities")
			}
			if len(model.OutputModalities) == 0 {
				model.OutputModalities = stringSliceField(capabilities, "output", "output_modalities", "outputModalities")
			}
		}
		if limit := nestedObject(value, "limit", "limits"); limit != nil {
			if model.ContextWindowTokens == 0 {
				model.ContextWindowTokens = int64Field(limit, "context", "context_window", "context_window_tokens")
			}
			if model.MaxInputTokens == 0 {
				model.MaxInputTokens = int64Field(limit, "input", "max_input_tokens")
			}
			if model.MaxOutputTokens == 0 {
				model.MaxOutputTokens = int64Field(limit, "output", "max_output_tokens")
			}
		}
		if model.ID == model.Name {
			model.Name = ""
		}
		return model
	default:
		return ModelInfo{}
	}
}

func nestedObject(values map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		if value, ok := values[key].(map[string]any); ok {
			return value
		}
	}
	return nil
}

// stringField 从 map 中按候选 key 读取字符串字段。
func stringField(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// stringSliceField 从模型目录的常见字段读取并规整模态列表。
func stringSliceField(values map[string]any, keys ...string) []string {
	for _, key := range keys {
		switch value := values[key].(type) {
		case []any:
			items := make([]string, 0, len(value))
			for _, item := range value {
				if text, ok := item.(string); ok {
					items = append(items, text)
				}
			}
			if normalized := normalizeModalities(items); len(normalized) > 0 {
				return normalized
			}
		case []string:
			if normalized := normalizeModalities(value); len(normalized) > 0 {
				return normalized
			}
		case string:
			if normalized := normalizeModalities(strings.FieldsFunc(value, func(r rune) bool {
				return r == ',' || r == ';'
			})); len(normalized) > 0 {
				return normalized
			}
		}
	}
	return nil
}

func normalizeModalities(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// int64Field 从 map 中按候选 key 读取 int64 字段。
func int64Field(values map[string]any, keys ...string) int64 {
	for _, key := range keys {
		switch value := values[key].(type) {
		case float64:
			return int64(value)
		case int64:
			return value
		case json.Number:
			parsed, _ := value.Int64()
			return parsed
		}
	}
	return 0
}

// uniqueModels 按模型 ID 去重并保持原顺序。
func uniqueModels(models []ModelInfo) []ModelInfo {
	seen := make(map[string]struct{}, len(models))
	out := make([]ModelInfo, 0, len(models))
	for _, model := range models {
		model.ID = strings.TrimSpace(model.ID)
		model.Name = strings.TrimSpace(model.Name)
		model.Object = strings.TrimSpace(model.Object)
		model.OwnedBy = strings.TrimSpace(model.OwnedBy)
		model.InputModalities = normalizeModalities(model.InputModalities)
		model.OutputModalities = normalizeModalities(model.OutputModalities)
		if model.CapabilitiesOverride != nil {
			model.CapabilitiesOverride = &ModelCapabilities{
				InputModalities:  normalizeModalities(model.CapabilitiesOverride.InputModalities),
				OutputModalities: normalizeModalities(model.CapabilitiesOverride.OutputModalities),
			}
		}
		model = normalizeModelOverrides(model)
		if model.ID == "" {
			continue
		}
		if _, ok := seen[model.ID]; ok {
			continue
		}
		// 保留后端原顺序，只去掉重复 ID，前端下拉展示更接近供应商返回。
		seen[model.ID] = struct{}{}
		out = append(out, model)
	}
	return out
}

// SyncModelList 用上游清单刷新已保存的模型列表，和前端 syncModelMetadata 同一套规则：
// 上游返回的模型按上游信息更新，但沿用本地的停用、手动添加和覆盖值；上游不再返回的
// 模型只有带本地设置的才保留，其余视为下架移除。
func SyncModelList(synced, stored []ModelInfo) []ModelInfo {
	previous := make(map[string]ModelInfo, len(stored))
	for _, model := range stored {
		previous[model.ID] = model
	}
	result := make([]ModelInfo, 0, len(synced)+len(stored))
	seen := make(map[string]bool, len(synced)+len(stored))
	for _, model := range synced {
		if model.ID == "" || seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		saved := previous[model.ID]
		model.Custom = saved.Custom
		model.Disabled = saved.Disabled
		model.ContextWindowOverride = saved.ContextWindowOverride
		model.CapabilitiesOverride = saved.CapabilitiesOverride
		result = append(result, model)
	}
	for _, model := range stored {
		if seen[model.ID] {
			continue
		}
		if model.Disabled || model.Custom || model.ContextWindowOverride > 0 || model.CapabilitiesOverride != nil {
			seen[model.ID] = true
			result = append(result, model)
		}
	}
	return result
}
