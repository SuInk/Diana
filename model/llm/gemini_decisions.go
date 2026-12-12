// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/SuInk/diana/model/netguard"
)

const (
	geminiDecisionsDefaultBaseURL = "https://generativelanguage.googleapis.com"
	geminiDecisionsPath           = "/v1beta/decisions"
	geminiDecisionsDefaultModel   = "gemini-decision-1"
	geminiDecisionsMaxQuestions   = 1000
)

type geminiDecisionsClient struct {
	cfg    ProviderConfig
	client *http.Client
}

func newGeminiDecisionsClient(cfg ProviderConfig, client *http.Client) *geminiDecisionsClient {
	if client == nil {
		client = http.DefaultClient
	}
	return &geminiDecisionsClient{cfg: cfg, client: client}
}

func isGeminiDecisionModel(model string) bool {
	id := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(model), "models/"))
	return id == geminiDecisionsDefaultModel || strings.HasPrefix(id, "gemini-decision-")
}

func geminiDecisionsEndpoint(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return geminiDecisionsDefaultBaseURL + geminiDecisionsPath
	}
	if strings.HasSuffix(strings.ToLower(base), "/decisions") {
		return base
	}
	base = normalizeGeminiBaseURL(base)
	if base == "" {
		base = geminiDecisionsDefaultBaseURL
	}
	return base + geminiDecisionsPath
}

type geminiDecisionQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type geminiDecisionAnswer struct {
	Type       string   `json:"type"`
	Noul       *float64 `json:"noul"`
	Choice     *string  `json:"choice"`
	Score      *float64 `json:"score"`
	Confidence *float64 `json:"confidence"`
}

type geminiDecisionPromptFeedback struct {
	BlockReason        string `json:"block_reason"`
	BlockReasonMessage string `json:"block_reason_message"`
}

type geminiDecisionResponse struct {
	Answers        map[string]geminiDecisionAnswer `json:"answers"`
	PromptFeedback *geminiDecisionPromptFeedback   `json:"prompt_feedback"`
	Usage          struct {
		TotalInputTokens  int64 `json:"total_input_tokens"`
		TotalOutputTokens int64 `json:"total_output_tokens"`
		TotalTokens       int64 `json:"total_tokens"`
	} `json:"usage"`
}

func (c *geminiDecisionsClient) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	req = req.withDefaults(c.cfg)
	if len(req.Tools) > 0 || req.Decision == nil || len(req.Decision.Questions) == 0 {
		return nil, ErrDecisionRequired
	}
	if err := req.Decision.Validate(); err != nil {
		return nil, err
	}
	if len(req.Decision.Questions) > geminiDecisionsMaxQuestions {
		return nil, fmt.Errorf("llm: Gemini Decisions supports at most %d questions", geminiDecisionsMaxQuestions)
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = geminiDecisionsDefaultModel
	}
	if strings.TrimSpace(c.cfg.APIKey) == "" {
		return nil, ErrMissingAPIKey
	}

	input, err := geminiDecisionInputWithSystem(req.Messages, req.Decision.SystemInput)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errDecisionInputUnsupported, err)
	}

	questions := make(map[string]geminiDecisionQuestion, len(req.Decision.Questions))
	for _, q := range req.Decision.Questions {
		wire := geminiDecisionQuestion{
			Type:         string(q.Kind),
			Instructions: strings.TrimSpace(q.Instructions),
		}
		switch q.Kind {
		case DecisionNoul:
			criteria := map[string]string{}
			if text := strings.TrimSpace(q.TrueCriteria); text != "" {
				criteria["true_description"] = text
			}
			if text := strings.TrimSpace(q.FalseCriteria); text != "" {
				criteria["false_description"] = text
			}
			if len(criteria) > 0 {
				wire.Criteria = criteria
			}
		case DecisionChoice:
			criteria := make(map[string]string, len(q.Options))
			for _, option := range q.Options {
				criteria[option.Value] = strings.TrimSpace(option.Description)
			}
			wire.Criteria = criteria
		case DecisionScore:
			wire.Criteria = q.Levels
		}
		questions[q.Key] = wire
	}

	payload := map[string]any{
		"model":     strings.TrimPrefix(strings.TrimSpace(req.Model), "models/"),
		"input":     input,
		"questions": questions,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiDecisionsEndpoint(c.cfg.BaseURL), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-goog-api-key", strings.TrimSpace(c.cfg.APIKey))
	if userAgent := c.cfg.UserAgentWithDefault(); userAgent != "" {
		request.Header.Set("User-Agent", userAgent)
	}
	for name, value := range c.cfg.Headers {
		request.Header.Set(name, value)
	}

	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("llm: provider request failed: %w", err)
	}
	defer response.Body.Close()

	raw, err := netguard.ReadResponseBody(response, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("llm: provider response read failed: %w", err)
	}
	if decisionEndpointMissingStatus(response.StatusCode) {
		return nil, fmt.Errorf("%w: status %d: %s", errDecisionEndpointMissing, response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("llm: provider request failed with status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("%w: response is not JSON", errDecisionEndpointMissing)
	}

	var decoded geminiDecisionResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("llm: invalid Gemini Decisions response: %w", err)
	}
	if decoded.PromptFeedback != nil && strings.TrimSpace(decoded.PromptFeedback.BlockReason) != "" {
		return nil, &ContentBlockedError{
			Provider: ProviderGemini,
			Stage:    "prompt",
			Reason:   strings.TrimSpace(decoded.PromptFeedback.BlockReason),
			Message:  strings.TrimSpace(decoded.PromptFeedback.BlockReasonMessage),
		}
	}

	expected := make(map[string]DecisionQuestion, len(req.Decision.Questions))
	for _, q := range req.Decision.Questions {
		expected[q.Key] = q
	}
	answers := make(map[string]DecisionAnswer, len(decoded.Answers))
	for key, a := range decoded.Answers {
		q, ok := expected[key]
		if !ok {
			return nil, fmt.Errorf("llm: unexpected Gemini decision answer %q", key)
		}
		answer := DecisionAnswer{Kind: q.Kind}
		valid := false
		switch q.Kind {
		case DecisionNoul:
			valid = a.Type == "noul" && decisionNumberInRange(a.Noul, 0, 1)
			if valid {
				answer.Noul = *a.Noul
				if decisionNumberInRange(a.Confidence, 0, 1) {
					answer.Confidence = *a.Confidence
				}
			}
		case DecisionChoice:
			if a.Type == "choice" && a.Choice != nil && decisionNumberInRange(a.Confidence, 0, 1) {
				for _, option := range q.Options {
					if option.Value == *a.Choice {
						valid = true
					}
				}
				answer.Choice, answer.Confidence = *a.Choice, *a.Confidence
			}
		case DecisionScore:
			valid = a.Type == "score" && decisionNumberInRange(a.Score, 0, float64(len(q.Levels)-1)) && decisionNumberInRange(a.Confidence, 0, 1)
			if valid {
				answer.Score, answer.Confidence = *a.Score, *a.Confidence
			}
		}
		if !valid {
			return nil, fmt.Errorf("llm: invalid Gemini decision answer %q (%s)", key, a.Type)
		}
		answers[key] = answer
	}

	text, err := req.Decision.RenderDecisionAnswers(answers)
	if err != nil {
		return nil, err
	}
	usage := Usage{
		InputTokens:  decoded.Usage.TotalInputTokens,
		OutputTokens: decoded.Usage.TotalOutputTokens,
		TotalTokens:  decoded.Usage.TotalTokens,
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	return &GenerateResponse{
		Provider:          ProviderGemini,
		Model:             req.Model,
		Text:              text,
		Usage:             usage,
		ContinuationScope: continuationScope(c.cfg, req.Model),
	}, nil
}

// geminiDecisionInput 把系统提示词和对话消息整理成共享的 DecisionInputContent 序列。
// Gemini Decisions 的 input 对整批题目只做一次前缀编码，系统规则和图片/音频放进这里
// 既不丢信息，也不用按题重复计费。
func geminiDecisionInput(messages []Message) ([]map[string]any, error) {
	return geminiDecisionInputWithSystem(messages, "")
}

func geminiDecisionInputWithSystem(messages []Message, systemOverride string) ([]map[string]any, error) {
	systemOverride = strings.TrimSpace(systemOverride)
	blocks := make([]map[string]any, 0, len(messages)+1)
	if systemOverride != "" {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": "system：" + systemOverride,
		})
	}
	for _, msg := range messages {
		if len(msg.ToolCalls) > 0 || msg.Role == RoleTool {
			return nil, fmt.Errorf("llm: Gemini Decisions adapter does not support tool history")
		}
		role := string(msg.Role)
		if role != "user" && role != "system" && role != "developer" && role != "assistant" {
			return nil, fmt.Errorf("llm: unsupported Gemini Decisions role %q", role)
		}
		if systemOverride != "" && (role == "system" || role == "developer") {
			continue
		}
		if text := messageTextContent(msg); text != "" {
			blocks = append(blocks, map[string]any{
				"type": "text",
				"text": role + "：" + text,
			})
		}
		for _, part := range msg.Parts {
			switch part.Type {
			case ContentPartText:
			case ContentPartImageURL:
				if role != "user" {
					return nil, fmt.Errorf("llm: Gemini Decisions images require user messages")
				}
				img, ok := imageInputFromURL(part.ImageURL)
				if !ok {
					return nil, fmt.Errorf("llm: invalid Gemini Decisions image input")
				}
				block := map[string]any{"type": "image"}
				if len(img.Data) > 0 {
					block["data"] = base64.StdEncoding.EncodeToString(img.Data)
				} else {
					block["uri"] = img.URL
				}
				if img.MediaType != "" {
					block["mime_type"] = img.MediaType
				}
				if res := geminiDecisionResolution(part.Detail); res != "" {
					block["resolution"] = res
				}
				blocks = append(blocks, block)
			case ContentPartInputAudio:
				if role != "user" {
					return nil, fmt.Errorf("llm: Gemini Decisions audio requires user messages")
				}
				encoded := strings.TrimSpace(part.AudioData)
				if encoded == "" {
					return nil, fmt.Errorf("llm: empty Gemini Decisions audio data")
				}
				if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
					return nil, fmt.Errorf("llm: invalid Gemini Decisions audio base64: %w", err)
				}
				blocks = append(blocks, map[string]any{
					"type":      "audio",
					"data":      encoded,
					"mime_type": "audio/" + normalizedInputAudioFormat(part.AudioFormat),
				})
			default:
				return nil, fmt.Errorf("llm: unsupported Gemini Decisions content %q", part.Type)
			}
		}
	}
	if len(blocks) == 0 {
		return nil, ErrMissingMessages
	}
	return blocks, nil
}

func geminiDecisionResolution(detail string) string {
	switch strings.ToLower(strings.TrimSpace(detail)) {
	case "low", "medium", "high", "ultra_high":
		return strings.ToLower(strings.TrimSpace(detail))
	default:
		return ""
	}
}
