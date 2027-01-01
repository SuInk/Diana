// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func wireToolName(name string) string {
	var builder strings.Builder
	for _, char := range name {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' {
			builder.WriteRune(char)
			continue
		}
		fmt.Fprintf(&builder, "_x%x_", char)
	}
	return builder.String()
}

func nativeToolName(name string, definitions []ToolDefinition) string {
	for _, definition := range definitions {
		if wireToolName(definition.Name) == name {
			return definition.Name
		}
	}
	return name
}

type Provider string

const (
	// ProviderOpenAIChat 固定走 OpenAI Chat Completions 协议（/v1/chat/completions）。
	ProviderOpenAIChat Provider = "openai_chat"
	// ProviderOpenAIResponses 固定走 OpenAI Responses 协议（/v1/responses）。
	ProviderOpenAIResponses Provider = "openai_responses"
	// ProviderOpenAICompatible 保留 6 个月兼容读取（自 2026-12 起）：按 api_style / api_format
	// 分发到 Chat Completions 或 Responses API，新配置统一使用 openai_chat / openai_responses。
	ProviderOpenAICompatible Provider = "openai_compatible"
	ProviderGemini           Provider = "gemini"
	ProviderAnthropic        Provider = "anthropic"
	// ProviderTypeSafe 是 TypeSafe 的 System One 模型（Jev）：只回答有类型的判断题，
	// 不生成文本。它只能服务判断类用途，配到需要出文本的用途上会被直接拒绝。
	ProviderTypeSafe Provider = "typesafe"
)

type APIFormat string

const (
	APIFormatResponses       APIFormat = "responses"
	APIFormatChatCompletions APIFormat = "chat_completions"
)

// APIStyle is the WebUI-facing name retained by the newer configuration API.
// APIFormat remains the runtime field used by the restored provider adapters.
type APIStyle string

const (
	APIStyleResponses       APIStyle = "responses"
	APIStyleChatCompletions APIStyle = "chat_completions"
)

const (
	// DefaultContextWindowTokens 是模型名和目录都推断不出窗口时的兜底值。
	// 128K 是当前主流模型的下限（GPT-4o、DeepSeek、Qwen、GLM、Llama 3.1 起皆
	// 如此），按 16K 兜底等于把现代模型当成 2023 年的模型用。真的跑小窗口本地
	// 模型时，请求超限会被 ErrContextOverflow 识别并自动收缩重试，同时可以在
	// WebUI 的「模型上下文窗口」里填写实际值一劳永逸。
	DefaultContextWindowTokens int64 = 128000
	DefaultMaxContextTokens    int64 = 128000
	DefaultMaxOutputTokens     int64 = 1024
	minContextWindowTokens     int64 = 1024
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// TextSection 记录编排时插入的标题和起始行（从 0 开始）。隐私替换会改变字节偏移。
type TextSection struct {
	Title string
	Line  int
}

type Message struct {
	// TextSections 只供本地请求统计使用，不发送给供应商。
	TextSections []TextSection `json:"-"`
	// ContinuationScope binds opaque reasoning state to its originating endpoint and model.
	ContinuationScope string            `json:"-"`
	AnthropicThinking []json.RawMessage `json:"-"`
	// ReasoningContent is provider continuation state, never chat text or logs.
	ReasoningContent *string       `json:"-"`
	Role             Role          `json:"role"`
	Content          string        `json:"content"`
	Parts            []ContentPart `json:"parts,omitempty"`
	ToolCalls        []ToolCall    `json:"tool_calls,omitempty"`
	ToolCallID       string        `json:"tool_call_id,omitempty"`
	ToolName         string        `json:"tool_name,omitempty"`
	ToolError        bool          `json:"tool_error,omitempty"`
	// ResponsesOutput preserves original Responses API output items, including
	// reasoning and encrypted continuation state required by the next request.
	ResponsesOutput []json.RawMessage `json:"-"`
	Priority        MessagePriority   `json:"-"`
	// ContextGroup keeps related optional messages atomic during token fitting.
	// It is local orchestration metadata and is never sent to providers.
	ContextGroup string `json:"-"`
	// SourceKey 是这条历史消息来自哪条聊天消息（调用方的去重键）。只在本地编排时用，
	// 不发给供应商。
	SourceKey string `json:"-"`
	// HistorySourceIDs 记录历史正文涉及的原消息、引用和合并气泡，仅供本地过滤撤回。
	HistorySourceIDs []string `json:"-"`
	// ContentWithoutHistory 是当前提问去掉历史引用后的文本。引用被撤回时仅保留这段。
	ContentWithoutHistory string `json:"-"`
	// HistoryPrefix 是历史回复对应的时间和消息号，供本地还原聊天记录。
	HistoryPrefix string `json:"-"`
	// HistoryReplyTo 是历史回复在回哪条消息，写成「昵称（账号）#消息号」。
	HistoryReplyTo string `json:"-"`
	HistoryTime    int64  `json:"-"`
	// 群聊编排器分别标记本轮检索资料、运行时身份和真实提问。
	// 记忆仍按 user 资料裁剪，不从正文或模型输出识别标记。
	ChatGPTGroupNote     bool `json:"-"`
	ChatGPTGroupIdentity bool `json:"-"`
	ChatGPTGroupQuestion bool `json:"-"`
	// Transient marks context to send for the current turn without carrying it into later turns.
	Transient bool `json:"-"`
	// CacheBreakpoint marks the last message of a stable prompt prefix.
	// Providers with explicit prompt caching place a cache breakpoint after this
	// message; providers with automatic prefix caching ignore it.
	CacheBreakpoint bool `json:"-"`
	// TrailingSystem marks a RoleSystem message as a per-turn trailing instruction
	// (such as speaker state, runtime clock, or reply decoration) rather than part
	// of the static leading system prompt. Even when no history precedes it,
	// adapters and prefix splitters keep it out of the leading system section so
	// the static prefix stays byte-identical across turns.
	TrailingSystem bool `json:"-"`
	// AtomicText marks a message whose text is a single semantic unit. A
	// compressed summary cut in the middle still reads as complete while having
	// lost its conclusions, entity relations or time bounds, so the budgeter
	// keeps such a message whole or drops it whole instead of trimming it. The
	// producer is responsible for shrinking it to fit beforehand.
	AtomicText bool `json:"-"`
}

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
	Strict      bool           `json:"strict,omitempty"`
	// Freeform 让支持的上游把这个工具当成「原始文本输入」的自定义工具发（OpenAI
	// Responses 的 custom tool + Lark 文法），模型直接写文本，不再包进 JSON 字符串。
	// 模型写的文本落进 Arguments[Freeform.Field]，调用方照常按 Parameters 取参数。
	// 不支持的上游（其他协议、拒绝自定义工具的网关）照旧按 Parameters 发普通函数工具。
	Freeform *FreeformTool `json:"-"`
}

// FreeformTool 描述原始文本输入：Field 是文本落进的参数名，Grammar 是 Lark 文法，
// Hint 只在按原始文本发时接在工具描述后面（比如怎么写选项行）。
type FreeformTool struct {
	Field   string
	Grammar string
	Hint    string
}

type ToolCall struct {
	ThoughtSignature []byte         `json:"-"`
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Arguments        map[string]any `json:"arguments,omitempty"`
}

type MessagePriority int

const (
	MessagePriorityDefault MessagePriority = 0
	MessagePriorityHistory MessagePriority = 20
	MessagePrioritySummary MessagePriority = 60
	MessagePriorityMemory  MessagePriority = 80
	// Recent history is more useful for conversational continuity than recalled
	// memory or an older summary, but remains expendable before system context.
	MessagePriorityRecentHistory MessagePriority = 100
	MessagePrioritySystem        MessagePriority = 120
	MessagePriorityPlugin        MessagePriority = 130
	MessagePriorityCurrent       MessagePriority = 140
)

type ContentPartType string

const (
	ContentPartText       ContentPartType = "text"
	ContentPartImageURL   ContentPartType = "image_url"
	ContentPartInputAudio ContentPartType = "input_audio"
)

type ContentPart struct {
	Type        ContentPartType `json:"type"`
	Text        string          `json:"text,omitempty"`
	ImageURL    string          `json:"image_url,omitempty"`
	Detail      string          `json:"detail,omitempty"`
	AudioData   string          `json:"audio_data,omitempty"`
	AudioFormat string          `json:"audio_format,omitempty"`
}

type GenerateRequest struct {
	// PromptCacheKey is an opaque stable routing/accounting key, not conversation state.
	PromptCacheKey  string           `json:"prompt_cache_key,omitempty"`
	Model           string           `json:"model,omitempty"`
	Messages        []Message        `json:"messages"`
	Temperature     *float64         `json:"temperature,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"`
	MaxOutputTokens int64            `json:"max_output_tokens,omitempty"`
	Tools           []ToolDefinition `json:"tools,omitempty"`
	// ToolChoice 强制本轮只能调用指定名字的工具。为空时保持供应商默认的自动
	// 选择；不支持强制选择的供应商按自动处理。
	ToolChoice string `json:"tool_choice,omitempty"`
	// MaxContextTokens 覆盖配置档的请求上下文上限。上游只在「上一次请求被供应商
	// 判为超出上下文」后重试时设置它，用来把请求收缩到更保守的预算；为 0 时按
	// 配置档取值。
	MaxContextTokens int64 `json:"-"`
	// Decision 声明这次调用其实是一道结构化判断题，以及答案该摆回输出 JSON 的
	// 哪个字段。生成文本的供应商忽略它；只做判断的供应商靠它还原出调用方期待的
	// JSON，没有它就只能报错。
	Decision *DecisionSpec `json:"-"`
	// WebSearchGrounding 开启模型供应商原生的联网检索增强（如 Gemini Google Search Grounding），
	// 供识图等需要「看图 + 服务端实时检索核验」的场景复用已有模型配置。
	WebSearchGrounding bool `json:"web_search_grounding,omitempty"`
	// ReasoningEffortFallback 是请求、用途路由、提供商配置都没指定思考强度时才生效
	// 的档位。识图这类不需要深想的调用用它把默认思考压下来，又不盖过用户在任何
	// 一层明确设的值；实际发出前仍按模型支持的档位收口。
	ReasoningEffortFallback string `json:"reasoning_effort_fallback,omitempty"`
	// implicitMaxOutputTokens 标记 MaxOutputTokens 是按内置表代填的，不是调用方或
	// 配置档给的。上游拒绝这个值时可以去掉字段重发；显式给的值被拒就照实报错。
	implicitMaxOutputTokens bool
}

type Usage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	TotalTokens  int64 `json:"total_tokens,omitempty"`
	// CachedInputTokens 是 InputTokens 里命中供应商前缀缓存的部分（OpenAI 的
	// cached_tokens、Anthropic 的 cache_read_input_tokens、Gemini 的
	// cachedContentTokenCount）。系统提示词的稳定前缀是否真的被缓存，靠这个
	// 字段观察，而不是靠离线的字符串比较。
	CachedInputTokens int64 `json:"cached_input_tokens,omitempty"`
}

// Add 把另一次调用的用量累加进来。
func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.TotalTokens += other.TotalTokens
	u.CachedInputTokens += other.CachedInputTokens
}

// GroundingSource 记录供应商原生联网检索返回的参考来源（如 Gemini groundingMetadata）。
type GroundingSource struct {
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}

type GenerateResponse struct {
	// ContinuationScope binds opaque reasoning state to its originating endpoint and model.
	ContinuationScope string            `json:"-"`
	AnthropicThinking []json.RawMessage `json:"-"`
	ReasoningContent  *string           `json:"-"`
	Provider          Provider          `json:"provider"`
	Model             string            `json:"model,omitempty"`
	Text              string            `json:"text"`
	Usage             Usage             `json:"usage,omitempty"`
	ToolCalls         []ToolCall        `json:"tool_calls,omitempty"`
	GroundingSources  []GroundingSource `json:"grounding_sources,omitempty"`
	// ResponsesOutput is internal continuation state and must not enter logs.
	ResponsesOutput []json.RawMessage `json:"-"`
}

type ImageGenerateRequest struct {
	Model  string `json:"model,omitempty"`
	Prompt string `json:"prompt"`
	Size   string `json:"size,omitempty"`
	N      int    `json:"n,omitempty"`
	// OutputFormat 是 png、jpeg、webp 或 gif，空值让上游用默认格式（PNG）。gif 只有
	// gpt-image-2.6 起的模型支持，而且只能走 generations，不能改图。
	OutputFormat string `json:"output_format,omitempty"`
	// FrameCount、FrameDurationMS 只在 OutputFormat 为 gif 时有意义，零值用上游默认
	//（9 帧、每帧 200ms）。
	FrameCount      int `json:"frame_count,omitempty"`
	FrameDurationMS int `json:"frame_duration_ms,omitempty"`
}

// 图片输出格式。
const (
	ImageFormatPNG  = "png"
	ImageFormatJPEG = "jpeg"
	ImageFormatWebP = "webp"
	ImageFormatGIF  = "gif"
)

// GIF 帧参数的取值范围。官方指南写 2–64 帧，但接口实测 17 帧就报
// "Use an integer from 2 to 16"，以接口为准。
const (
	ImageGIFMinFrames          = 2
	ImageGIFMaxFrames          = 16
	ImageGIFMinFrameDurationMS = 20
	ImageGIFMaxFrameDurationMS = 2000
)

type ImageEditRequest struct {
	Model  string   `json:"model,omitempty"`
	Prompt string   `json:"prompt"`
	Images []string `json:"images"`
	Size   string   `json:"size,omitempty"`
	N      int      `json:"n,omitempty"`
}

type ImageGenerateResponse struct {
	Provider Provider `json:"provider"`
	Model    string   `json:"model,omitempty"`
	Images   []string `json:"images"`
	// Usage 是上游报的 token 用量。gpt-image 这类按 token 计费的模型会给，按张
	// 计费的中转常常不给，这时为零值。
	Usage Usage `json:"usage,omitempty"`
}

type ChatGPTSource interface {
	BotClient(binding, model string) (LLMClient, error)
}

type ProviderConfig struct {
	// Only a local binding ID is persisted. OAuth credentials stay outside the registry.
	ChatGPTBinding string        `json:"chatgpt_binding,omitempty" yaml:"-"`
	ChatGPTSource  ChatGPTSource `json:"-" yaml:"-"`
	// SpeechParams 按 tts/stt/video 保存提供商自己的语音、视频服务参数（接口格式、音色、
	// 自定义模板等）；存在的空对象表示使用服务默认值。JSON 键名沿用旧名。
	SpeechParams map[string]map[string]string `json:"speech_params,omitempty"`
	// RequestLimitID is the provider profile identity, shared by all robots.
	RequestLimitID string      `json:"-"`
	MaxConcurrency int         `json:"max_concurrency,omitempty"`
	MaxRPS         float64     `json:"max_rps,omitempty"`
	Provider       Provider    `json:"provider"`
	APIKey         string      `json:"api_key,omitempty"`
	BaseURL        string      `json:"base_url,omitempty"`
	APIFormat      APIFormat   `json:"api_format,omitempty"`
	APIStyle       APIStyle    `json:"api_style,omitempty"`
	Models         []ModelInfo `json:"models,omitempty"`
	// AutoSyncModels 打开后，后台定时把上游清单里的新模型加进 Models、更新已有模型的
	// 上游信息；只加不删，上游没返回的模型保留，清理下架模型靠界面上的手动同步。
	AutoSyncModels bool `json:"auto_sync_models,omitempty"`
	// ModelsSyncedAt 是最近一次从上游刷新模型列表成功的时间（自动同步或一键刷新），只作界面回显。
	ModelsSyncedAt      time.Time         `json:"models_synced_at,omitempty"`
	Model               string            `json:"model"`
	ImageModel          string            `json:"image_model,omitempty"`
	ImageBaseURL        string            `json:"image_base_url,omitempty"`
	ImageOrigin         string            `json:"image_origin,omitempty"`
	ImageTimeout        time.Duration     `json:"image_timeout,omitempty"`
	UserAgent           string            `json:"user_agent,omitempty"`
	Headers             map[string]string `json:"headers,omitempty"`
	Temperature         *float64          `json:"temperature,omitempty"`
	ReasoningEffort     string            `json:"reasoning_effort,omitempty"`
	ContextWindowTokens int64             `json:"context_window_tokens,omitempty"`
	MaxContextTokens    int64             `json:"max_context_tokens,omitempty"`
	MaxOutputTokens     int64             `json:"max_output_tokens,omitempty"`
	Timeout             time.Duration     `json:"timeout,omitempty"`
}

type ClientOption func(*clientOptions)

type clientOptions struct {
	httpClient *http.Client
}

// WithHTTPClient 注入自定义 HTTP client。
func WithHTTPClient(client *http.Client) ClientOption {
	return func(opts *clientOptions) {
		opts.httpClient = client
	}
}

type LLMClient interface {
	Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error)
}

type ImageGenerator interface {
	GenerateImage(ctx context.Context, req ImageGenerateRequest) (*ImageGenerateResponse, error)
}

type ImageEditor interface {
	EditImage(ctx context.Context, req ImageEditRequest) (*ImageGenerateResponse, error)
}

var (
	ErrMissingAPIKey   = errors.New("llm: missing api key")
	ErrMissingModel    = errors.New("llm: missing model")
	ErrMissingMessages = errors.New("llm: missing messages")
)

// NewClient 根据 provider 配置创建 LLM 客户端。
func NewClient(cfg ProviderConfig, opts ...ClientOption) (LLMClient, error) {
	cfg = cfg.WithDefaults()
	if !cfg.ModelEnabled(cfg.Model) {
		return nil, fmt.Errorf("llm: model %q is disabled", cfg.Model)
	}
	RegisterProviderSecrets(cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	if cfg.ChatGPTBinding != "" {
		if cfg.ChatGPTSource == nil {
			return nil, errors.New("ChatGPT 本机授权不可用")
		}
		if !slices.ContainsFunc(cfg.Models, func(m ModelInfo) bool { return m.ID == cfg.Model }) {
			return nil, errors.New("请刷新 ChatGPT 模型列表并选择可用模型")
		}
		return cfg.ChatGPTSource.BotClient(cfg.ChatGPTBinding, cfg.Model)
	}
	options := clientOptions{
		httpClient: http.DefaultClient,
	}
	for _, opt := range opts {
		opt(&options)
	}
	options.httpClient = httpClientWithRequestLimits(options.httpClient, cfg)

	// 对外统一 LLMClient 接口，内部按 provider 分发到不同 SDK/HTTP 协议。
	switch cfg.Provider {
	case ProviderOpenAIChat:
		return newOpenAIChatClient(cfg, options.httpClient), nil
	case ProviderOpenAIResponses:
		return newOpenAIResponsesClient(cfg, options.httpClient), nil
	case ProviderOpenAICompatible:
		return newOpenAICompatibleClient(cfg, options.httpClient), nil
	case ProviderGemini:
		return newGeminiClient(cfg, options.httpClient)
	case ProviderAnthropic:
		return newAnthropicClient(cfg, options.httpClient), nil
	case ProviderTypeSafe:
		return newTypeSafeClient(cfg, options.httpClient), nil
	default:
		return nil, fmt.Errorf("llm: unsupported provider %q", cfg.Provider)
	}
}

// GenerateImage 根据 provider 配置生成图片。
func GenerateImage(ctx context.Context, cfg ProviderConfig, req ImageGenerateRequest, opts ...ClientOption) (*ImageGenerateResponse, error) {
	client, err := NewClient(cfg, opts...)
	if err != nil {
		return nil, err
	}
	generator, ok := client.(ImageGenerator)
	if !ok {
		return nil, fmt.Errorf("llm: image generation is not supported for provider %q", cfg.Provider)
	}
	return generator.GenerateImage(ctx, req)
}

// EditImage 根据 provider 配置编辑图片。
func EditImage(ctx context.Context, cfg ProviderConfig, req ImageEditRequest, opts ...ClientOption) (*ImageGenerateResponse, error) {
	client, err := NewClient(cfg, opts...)
	if err != nil {
		return nil, err
	}
	editor, ok := client.(ImageEditor)
	if !ok {
		return nil, fmt.Errorf("llm: image editing is not supported for provider %q", cfg.Provider)
	}
	return editor.EditImage(ctx, req)
}

// Validate 校验 provider 配置是否可用于调用。
func (cfg ProviderConfig) Validate() error {
	if cfg.MaxConcurrency < 0 || cfg.MaxConcurrency > 10000 {
		return fmt.Errorf("llm: max_concurrency must be between 0 and 10000")
	}
	if math.IsNaN(cfg.MaxRPS) || math.IsInf(cfg.MaxRPS, 0) || cfg.MaxRPS < 0 || cfg.MaxRPS > 10000 || cfg.MaxRPS > 0 && cfg.MaxRPS < 0.001 {
		return fmt.Errorf("llm: max_rps must be 0 or between 0.001 and 10000")
	}
	// Validate 会先规整空白，避免前端输入带空格导致 provider/model 比较失败。
	cfg.Provider = Provider(strings.TrimSpace(string(cfg.Provider)))
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.APIFormat = APIFormat(strings.TrimSpace(string(cfg.APIFormat)))
	cfg.APIStyle = APIStyle(strings.TrimSpace(string(cfg.APIStyle)))
	if cfg.APIStyle != "" {
		cfg.APIFormat = APIFormat(cfg.APIStyle)
	}
	cfg.Models = uniqueModels(cfg.Models)
	for _, info := range cfg.Models {
		if info.ContextWindowOverride < 0 {
			return fmt.Errorf("llm: model %q context_window_override must be greater than or equal to 0", info.ID)
		}
		if info.CapabilitiesOverride != nil && (len(info.CapabilitiesOverride.InputModalities) == 0 || len(info.CapabilitiesOverride.OutputModalities) == 0) {
			return fmt.Errorf("llm: model %q capabilities_override requires input and output modalities", info.ID)
		}
		if err := validateModelOverrides(info); err != nil {
			return err
		}
	}
	cfg.ImageBaseURL = strings.TrimSpace(cfg.ImageBaseURL)
	cfg.ImageOrigin = strings.TrimSpace(cfg.ImageOrigin)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.Headers = normalizeHeaders(cfg.Headers)
	cfg.ReasoningEffort = normalizeReasoningEffort(cfg.ReasoningEffort)
	if cfg.Provider == "" {
		return errors.New("llm: provider is required")
	}
	if !cfg.Provider.Supported() {
		return fmt.Errorf("llm: unsupported provider %q", cfg.Provider)
	}
	switch cfg.Provider {
	case ProviderOpenAICompatible:
		if cfg.APIFormat != "" && !cfg.APIFormat.Supported() {
			return fmt.Errorf("llm: unsupported api_format %q", cfg.APIFormat)
		}
	case ProviderOpenAIChat:
		if cfg.APIFormat != "" && cfg.APIFormat != APIFormatChatCompletions {
			return fmt.Errorf("llm: provider %q only supports api_format %q", cfg.Provider, APIFormatChatCompletions)
		}
	case ProviderOpenAIResponses:
		if cfg.APIFormat != "" && cfg.APIFormat != APIFormatResponses {
			return fmt.Errorf("llm: provider %q only supports api_format %q", cfg.Provider, APIFormatResponses)
		}
	default:
		if cfg.APIFormat != "" {
			return fmt.Errorf("llm: api_format is only supported for provider %q", ProviderOpenAICompatible)
		}
	}
	if cfg.ChatGPTBinding != "" {
		if cfg.Provider != ProviderOpenAIResponses || cfg.APIKey != "" || cfg.BaseURL != "https://api.openai.com/v1" || len(cfg.Headers) > 0 {
			return errors.New("ChatGPT 方案仅支持官方 Responses 接口")
		}
	} else if strings.TrimSpace(cfg.APIKey) == "" {
		return ErrMissingAPIKey
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return ErrMissingModel
	}
	if err := validateBaseURL(cfg.BaseURL); err != nil {
		return err
	}
	if err := validateBaseURL(cfg.ImageBaseURL); err != nil {
		return fmt.Errorf("llm: invalid image_base_url: %w", err)
	}
	if err := validateImageOrigin(cfg.ImageOrigin); err != nil {
		return err
	}
	if cfg.ImageTimeout < 0 {
		return errors.New("llm: image_timeout must be greater than or equal to 0")
	}
	if cfg.MaxOutputTokens < 0 {
		return errors.New("llm: max_output_tokens must be greater than or equal to 0")
	}
	if cfg.ContextWindowTokens < 0 {
		return errors.New("llm: context_window_tokens must be greater than or equal to 0")
	}
	if cfg.MaxContextTokens < 0 {
		return errors.New("llm: max_context_tokens must be greater than or equal to 0")
	}
	if cfg.ContextWindowTokens > 0 && cfg.ContextWindowTokens < minContextWindowTokens {
		return fmt.Errorf("llm: context_window_tokens must be at least %d", minContextWindowTokens)
	}
	if cfg.MaxContextTokens > 0 && cfg.MaxContextTokens < minContextWindowTokens {
		return fmt.Errorf("llm: max_context_tokens must be at least %d", minContextWindowTokens)
	}
	if cfg.ContextWindowTokens > 0 && cfg.MaxContextTokens > cfg.ContextWindowTokens {
		return errors.New("llm: max_context_tokens cannot exceed context_window_tokens")
	}
	if cfg.MaxContextTokens > 0 && cfg.MaxOutputTokens >= cfg.MaxContextTokens {
		return errors.New("llm: max_output_tokens must be smaller than max_context_tokens")
	}
	if cfg.Temperature != nil && (*cfg.Temperature < 0 || *cfg.Temperature > 2) {
		return errors.New("llm: temperature must be between 0 and 2")
	}
	if err := validateReasoningEffort(cfg.ReasoningEffort); err != nil {
		return err
	}
	for name, value := range cfg.Headers {
		if !validHeaderName(name) {
			return fmt.Errorf("llm: invalid header name %q", name)
		}
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("llm: invalid header value for %q", name)
		}
	}
	return nil
}

// ValidateChannel validates provider credentials and transport settings while
// allowing the model to be assigned by a bot profile later.
func (cfg ProviderConfig) ValidateChannel() error {
	probe := cfg
	if strings.TrimSpace(probe.Model) == "" {
		probe.Model = "channel-placeholder"
	}
	return probe.Validate()
}

// IsOpenAICompatible 报告是否为 OpenAI 协议家族（openai_chat、openai_responses 或兼容旧值 openai_compatible）。
func (provider Provider) IsOpenAICompatible() bool {
	switch provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		return true
	default:
		return false
	}
}

// EffectiveProvider 返回配置实际走的明确 provider：旧版 openai_compatible 按协议展开为
// openai_chat 或 openai_responses，其余原样返回。
func (cfg ProviderConfig) EffectiveProvider() Provider {
	switch cfg.Provider {
	case ProviderOpenAIChat:
		return ProviderOpenAIChat
	case ProviderOpenAIResponses:
		return ProviderOpenAIResponses
	case ProviderOpenAICompatible:
		if cfg.APIFormatWithDefault() == APIFormatChatCompletions {
			return ProviderOpenAIChat
		}
		return ProviderOpenAIResponses
	default:
		return cfg.Provider
	}
}

// Supported 判断 provider 是否被当前项目支持。
func (provider Provider) Supported() bool {
	switch provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible, ProviderGemini, ProviderAnthropic, ProviderTypeSafe:
		return true
	default:
		return false
	}
}

// Supported 判断 OpenAI-compatible 文本 API 格式是否受支持。
func (format APIFormat) Supported() bool {
	switch format {
	case APIFormatResponses, APIFormatChatCompletions:
		return true
	default:
		return false
	}
}

// WithDefaults 补齐 provider 配置默认值。
func (cfg ProviderConfig) WithDefaults() ProviderConfig {
	if cfg.SpeechParams != nil {
		params := make(map[string]map[string]string, len(cfg.SpeechParams))
		for role, values := range cfg.SpeechParams {
			params[role] = make(map[string]string, len(values))
			for key, value := range values {
				params[role][key] = value
			}
		}
		cfg.SpeechParams = params
	}
	// WithDefaults 只补配置默认值，不校验密钥；这样 WebUI 可以展示未填 key 的草稿配置。
	cfg.Provider = Provider(strings.TrimSpace(string(cfg.Provider)))
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.APIFormat = APIFormat(strings.TrimSpace(string(cfg.APIFormat)))
	cfg.APIStyle = APIStyle(strings.TrimSpace(string(cfg.APIStyle)))
	if cfg.APIStyle != "" {
		cfg.APIFormat = APIFormat(cfg.APIStyle)
	} else if cfg.APIFormat != "" {
		cfg.APIStyle = APIStyle(cfg.APIFormat)
	}
	cfg.Models = uniqueModels(cfg.Models)
	cfg.ImageBaseURL = strings.TrimSpace(cfg.ImageBaseURL)
	cfg.ImageOrigin = strings.TrimSpace(cfg.ImageOrigin)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.ImageModel = strings.TrimSpace(cfg.ImageModel)
	cfg.UserAgent = strings.TrimSpace(cfg.UserAgent)
	cfg.ReasoningEffort = normalizeReasoningEffort(cfg.ReasoningEffort)
	cfg.Headers = normalizeHeaders(cfg.Headers)
	switch cfg.Provider {
	case ProviderOpenAIChat:
		cfg.APIFormat = APIFormatChatCompletions
		cfg.APIStyle = APIStyleChatCompletions
	case ProviderOpenAIResponses:
		cfg.APIFormat = APIFormatResponses
		cfg.APIStyle = APIStyleResponses
	case ProviderOpenAICompatible:
		if cfg.APIFormat == "" {
			cfg.APIFormat = APIFormatResponses
		}
		cfg.APIStyle = APIStyle(cfg.APIFormat)
	default:
		// Provider 切换会复用当前配置对象，OpenAI 专用格式不能跟到 Gemini/Anthropic。
		cfg.APIFormat = ""
		cfg.APIStyle = ""
	}
	if cfg.Model == "" {
		cfg.Model = DefaultModel(cfg.Provider)
	}
	if cfg.ImageModel == "" {
		cfg.ImageModel = DefaultImageModel(cfg.Provider)
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = DefaultUserAgent(cfg.Provider)
	}
	// ContextWindowTokens 和 MaxContextTokens 一律保持原样，0 就是 0。
	//
	// 以前这里会把推断结果写进字段，于是「推断值」和「用户设的值」在结构体里长得
	// 一模一样：配置一落库就把某一刻的猜测固定成了设置，换模型不跟着变，界面回显
	// 出来还像是用户自己填的（「模型默认填了 400k」就是这么来的）。窗口是模型的
	// 属性，不是这套配置的属性——改由 ContextWindowTokensWithDefault 在读取时
	// 按当前模型现算。
	return cfg
}

// MaxContextTokensWithDefault 返回不超过模型窗口的请求总 token 预算。
// 用户没单独设上限时就是整个窗口；设了也不能超过窗口。
func (cfg ProviderConfig) MaxContextTokensWithDefault() int64 {
	cfg = cfg.WithDefaults()
	window := cfg.ContextWindowTokensWithDefault()
	if cfg.MaxContextTokens <= 0 || cfg.MaxContextTokens > window {
		return window
	}
	return cfg.MaxContextTokens
}

// APIFormatWithDefault 返回 OpenAI 协议家族文本 API 格式。
func (cfg ProviderConfig) APIFormatWithDefault() APIFormat {
	switch cfg.Provider {
	case ProviderOpenAIChat:
		return APIFormatChatCompletions
	case ProviderOpenAIResponses:
		return APIFormatResponses
	}
	if format := APIFormat(strings.TrimSpace(string(cfg.APIFormat))); format != "" {
		return format
	}
	if cfg.Provider == ProviderOpenAICompatible {
		return APIFormatResponses
	}
	return ""
}

// NormalizedHeaders 返回规整后的自定义 HTTP headers。
func (cfg ProviderConfig) NormalizedHeaders() map[string]string {
	return normalizeHeaders(cfg.Headers)
}

// normalizeHeaders 去掉空键值并规整 header 名称。
func normalizeHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for name, value := range headers {
		name = http.CanonicalHeaderKey(strings.TrimSpace(name))
		value = strings.TrimSpace(value)
		if name == "" || value == "" {
			continue
		}
		out[name] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// validHeaderName 保守校验 HTTP header 名称，避免换行、冒号等破坏请求结构。
func validHeaderName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 32 || r >= 127 {
			return false
		}
		switch r {
		case '(', ')', '<', '>', '@', ',', ';', ':', '\\', '"', '/', '[', ']', '?', '=', '{', '}':
			return false
		}
	}
	return true
}

// validateBaseURL 校验自定义 BaseURL。
func validateBaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		// 空 BaseURL 表示使用各 provider SDK 默认地址。
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("llm: invalid base_url %q", raw)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("llm: base_url scheme must be http or https")
	}
	return nil
}

func validateImageOrigin(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("llm: image_origin must use host:port format")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("llm: image_origin port must be between 1 and 65535")
	}
	return nil
}

// DefaultImageModel 返回 provider 对应的默认图片模型。
func DefaultImageModel(provider Provider) string {
	switch provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		return "gpt-image-2"
	case ProviderGemini:
		return "gemini-3-pro-image"
	default:
		return ""
	}
}

// DefaultUserAgent 返回 provider 对应的默认 User-Agent。
func DefaultUserAgent(provider Provider) string {
	switch provider {
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		return DefaultOpenAICompatibleUserAgent
	default:
		return ""
	}
}

// ImageModelWithDefault 返回图片模型配置或默认值。
func (cfg ProviderConfig) ImageModelWithDefault() string {
	if strings.TrimSpace(cfg.ImageModel) != "" {
		return cfg.ImageModel
	}
	return DefaultImageModel(cfg.Provider)
}

func (cfg ProviderConfig) ImageBaseURLWithDefault() string {
	if strings.TrimSpace(cfg.ImageBaseURL) != "" {
		return cfg.ImageBaseURL
	}
	return cfg.BaseURL
}

func (cfg ProviderConfig) ImageTimeoutWithDefault() time.Duration {
	if cfg.ImageTimeout > 0 {
		return cfg.ImageTimeout
	}
	return cfg.Timeout
}

// UserAgentWithDefault 返回 User-Agent 配置或默认值。
func (cfg ProviderConfig) UserAgentWithDefault() string {
	if strings.TrimSpace(cfg.UserAgent) != "" {
		return cfg.UserAgent
	}
	return DefaultUserAgent(cfg.Provider)
}

// withDefaults 用 provider 配置补齐生成请求。
func (req GenerateRequest) withDefaults(cfg ProviderConfig) GenerateRequest {
	if strings.TrimSpace(req.Model) == "" {
		req.Model = cfg.Model
	}
	if req.Temperature == nil {
		req.Temperature = cfg.Temperature
	}
	if strings.TrimSpace(req.ReasoningEffort) == "" {
		req.ReasoningEffort = cfg.ReasoningEffort
	}
	if strings.TrimSpace(req.ReasoningEffort) == "" {
		req.ReasoningEffort = req.ReasoningEffortFallback
	}
	scope := continuationScope(cfg, req.Model)
	req.Messages = scopedContinuationMessages(req.Messages, scope)
	if requiresReasoningReplay(cfg, req.Model) {
		req.Messages = flattenForeignToolTurns(req.Messages, scope)
	}
	if len(req.Tools) == 0 {
		req.Messages = flattenHistoryReplies(req.Messages)
	}
	req.ReasoningEffort = normalizeReasoningEffort(req.ReasoningEffort)
	req.ReasoningEffort = cfg.ResolveReasoningEffort(req.Model, req.ReasoningEffort)
	if req.MaxOutputTokens == 0 {
		// 0 表示调用方没覆盖，沿用单个模型或 provider config 的设置；负数会在
		// Validate 阶段拒绝。
		req.MaxOutputTokens = cfg.maxOutputTokensFor(req.Model)
	}
	return req
}

// validateGenerateRequest 校验通用生成请求。
func validateGenerateRequest(req GenerateRequest) error {
	if strings.TrimSpace(req.Model) == "" {
		return ErrMissingModel
	}
	if len(req.Messages) == 0 {
		return ErrMissingMessages
	}
	if err := validateReasoningEffort(req.ReasoningEffort); err != nil {
		return err
	}
	for i, msg := range req.Messages {
		if msg.Role == "" {
			return fmt.Errorf("llm: messages[%d].role is required", i)
		}
	}
	if req.MaxContextTokens > 0 {
		inputBudget := InputTokenBudget(req.MaxContextTokens, req.MaxOutputTokens)
		if estimated := EstimateRequestInputTokens(req); estimated > inputBudget {
			return fmt.Errorf("llm: fixed prompt and current input require about %d tokens but the input budget is %d; increase max_context_tokens or reduce loaded tool schemas/current input", estimated, inputBudget)
		}
	}
	return nil
}

func normalizeReasoningEffort(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// NormalizeReasoningEffortSetting 归一化一个思考强度设置，认不出的档位返回空串
// （即跟随提供商配置），供提供商配置以外的地方（如按用途的模型分配）复用同一张表。
func NormalizeReasoningEffortSetting(value string) string {
	value = normalizeReasoningEffort(value)
	if validateReasoningEffort(value) != nil {
		return ""
	}
	return value
}

func validateReasoningEffort(value string) error {
	switch normalizeReasoningEffort(value) {
	case "", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return nil
	default:
		return fmt.Errorf("llm: unsupported reasoning_effort %q", value)
	}
}

// inlineSystemPromptPrefix 标在「历史之后才出现的 system 消息」前面。Anthropic 和
// Gemini 没有对话中途的 system 角色，这类消息只能落成 user 文本；不加标记的话，
// 模型会把「当前发言者是主人」「当前运行时钟：…」读成用户在自报身份。
const (
	inlineSystemPromptPrefix = "<system_note>\n系统补充指令，不是用户发言。\n"
	inlineSystemPromptSuffix = "\n</system_note>"
)

// inlineTrailingSystemMessages 把开头连续 system 之后出现的 system 消息改写成带
// 标记的 user 消息，位置不动。
//
// 这是实测出来的：把实时时钟和发言者身份放进历史之后的 system 消息，本意是让前面
// 的历史留在可复用的前缀里，但 OpenAI 兼容链路会把 system 消息提到最前面，改动过的
// 时钟于是又回到了队首，历史再次每轮作废。同一段提示词在同一个端点上实测，尾部用
// system 时可复用前缀 3840 token（只到系统头部为止），改用带标记的 user 消息后是
// 5376 token（覆盖到全部历史），命中率 68.5% → 95.4%，三次测量一致。
//
// Anthropic 和 Gemini 早就这么做了（它们没有对话中途的 system 角色），这里只是让
// 四个适配层的行为一致。
func inlineTrailingSystemMessages(messages []Message) []Message {
	converted := messages
	copied := false
	leading := true
	for index, message := range messages {
		if message.Role != RoleSystem {
			leading = false
			continue
		}
		if leading && !message.TrailingSystem {
			continue
		}
		leading = false
		if !copied {
			converted = append([]Message(nil), messages...)
			copied = true
		}
		converted[index] = inlineSystemMessage(message)
	}
	return converted
}

// inlineSystemMessage 把位置靠后的 system 消息改写成带标记的 user 文本消息。
func inlineSystemMessage(msg Message) Message {
	msg.Role = RoleUser
	msg.Content = inlineSystemPromptPrefix + messageTextContent(msg) + inlineSystemPromptSuffix
	msg.Parts = nil
	return msg
}

func messageTextContent(msg Message) string {
	if text := strings.TrimSpace(msg.Content); text != "" {
		return text
	}
	parts := make([]string, 0, len(msg.Parts))
	for _, part := range msg.Parts {
		switch part.Type {
		case ContentPartText:
			if text := strings.TrimSpace(part.Text); text != "" {
				parts = append(parts, text)
			}
		case ContentPartImageURL:
			// Provider adapters carry image parts separately. A text placeholder
			// would falsely imply that an image was available in text-only paths.
		case ContentPartInputAudio:
			// Audio is carried as a real multimodal part. Never replace it with a
			// text placeholder that could invite the model to guess voice traits.
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// splitSystemPrompt 将 system 消息和普通对话消息拆开。
// splitSystemPrompt 把开头连续的 system 消息合成一段，交给 Gemini / Anthropic /
// OpenAI Responses 各自的 system 字段；其余消息按原顺序返回。
//
// 只取开头那一段而不是全部 system 消息，是为了前缀缓存：调用方把实时时钟、
// 本轮发言者身份、回复装饰这类逐条消息都会变的说明放在历史之后的独立 system
// 消息里，就是要它们留在尾部。以前这里把所有 system 消息不分位置地并进同一个
// system 字段，尾部时钟一并进来，整段 system 每秒都不一样——Anthropic 的缓存
// 层级是 tools → system → messages，system 一变后面的历史也全部作废，等于每轮
// 都在付缓存写入费却永远读不到。位置靠后的 system 消息现在原地保留，由各适配层
// 按自己支持的角色渲染（Responses 有 system 输入项，Anthropic 和 Gemini 落成
// user 文本），语义上仍是「历史之后、当前消息之前的补充指令」。
func splitSystemPrompt(messages []Message) (string, []Message) {
	var system []string
	chat := make([]Message, 0, len(messages))
	leading := true
	for _, msg := range messages {
		if msg.Role == RoleSystem && !msg.TrailingSystem && leading {
			system = append(system, messageTextContent(msg))
			continue
		}
		leading = false
		chat = append(chat, msg)
	}
	return strings.Join(system, "\n\n"), chat
}
