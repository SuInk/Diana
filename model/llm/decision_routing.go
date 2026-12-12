// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// 判断类请求（带 DecisionSpec 的）按模型能力自动改走 Decisions 接口，不再需要单独的
// 接入类型。做法照 LiteLLM 的模型表：一个模型可以同时支持对话和 Decisions，按这次
// 请求要什么来选接口——gpt-6-luna 聊天走 Responses/Chat，判断走 /v1/decisions；
// gemini-decision-1 只声明了 createDecision，不管什么请求都只能走 Decisions。

// openAIDecisionModels 列出支持 POST /v1/decisions 的 OpenAI 模型。OpenAI 的
// GET /v1/models 只给 id/created/owned_by，不声明能力，所以只能内置；按完整模型名
// 匹配，gpt-6-luna-healthcare、gpt-5.6-luna 这类同族模型并不支持。
var openAIDecisionModels = map[string]bool{"gpt-6-luna": true}

func openAISupportsDecisions(model string) bool {
	return openAIDecisionModels[bareModelName(model)]
}

const (
	geminiCreateDecisionMethod  = "createDecision"
	geminiGenerateContentMethod = "generateContent"
)

// geminiDecisionSupport 读 Gemini 模型清单里同步下来的 supportedGenerationMethods：
// 声明了 createDecision 就能走 Decisions，不声明 generateContent 就只能走 Decisions。
// 没同步过声明的（旧配置、手填的模型）退回按模型名认。
func geminiDecisionSupport(cfg ProviderConfig, model string) (supported, decisionOnly bool) {
	if info, ok := cfg.ModelInfoFor(model); ok && len(info.SupportedGenerationMethods) > 0 {
		supported = containsFold(info.SupportedGenerationMethods, geminiCreateDecisionMethod)
		return supported, supported && !containsFold(info.SupportedGenerationMethods, geminiGenerateContentMethod)
	}
	if isGeminiDecisionModel(model) {
		return true, true
	}
	return false, false
}

func containsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}

func wantsDecision(req GenerateRequest) bool {
	return req.Decision != nil && len(req.Decision.Questions) > 0 && len(req.Tools) == 0
}

var (
	// errDecisionEndpointMissing 表示上游没有 Decisions 接口：反代、中转站常把模型
	// 列出来却不转发 /decisions，回 404/405/501 或一张 HTML 错误页。
	errDecisionEndpointMissing = errors.New("llm: upstream has no Decisions endpoint")
	// errDecisionInputUnsupported 表示这次的输入 Decisions 接不了（工具历史、不支持的
	// 内容类型），能生成文字的模型改走文字判断即可。
	errDecisionInputUnsupported = errors.New("llm: input not supported by Decisions")
)

func decisionEndpointMissingStatus(status int) bool {
	return status == 404 || status == 405 || status == 501
}

// missingDecisionEndpoints 记住哪些「接口地址 + 模型」没有 Decisions，一天内不再
// 先试一次再退回；过期后重新探测，上游后来支持了也能自动用上。
var missingDecisionEndpoints = decisionEndpointMemory{until: map[string]time.Time{}}

const missingDecisionEndpointTTL = 24 * time.Hour

type decisionEndpointMemory struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

func (m *decisionEndpointMemory) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *decisionEndpointMemory) missing(endpoint, model string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := endpoint + "\x00" + bareModelName(model)
	until, ok := m.until[key]
	if ok && m.clock().After(until) {
		delete(m.until, key)
		return false
	}
	return ok
}

func (m *decisionEndpointMemory) remember(endpoint, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.until[endpoint+"\x00"+bareModelName(model)] = m.clock().Add(missingDecisionEndpointTTL)
}

// tryDecision 走一次 Decisions。handled 为 false 时调用方照常走文字接口：
// 上游没有这个接口，或输入 Decisions 接不了。decisionOnly 的模型没有文字接口可退，
// 错误原样返回。
func tryDecision(endpoint, model string, decisionOnly bool, call func() (*GenerateResponse, error)) (resp *GenerateResponse, handled bool, err error) {
	if !decisionOnly && missingDecisionEndpoints.missing(endpoint, model) {
		return nil, false, nil
	}
	resp, err = call()
	if err == nil || decisionOnly {
		return resp, true, err
	}
	if errors.Is(err, errDecisionEndpointMissing) {
		missingDecisionEndpoints.remember(endpoint, model)
		return nil, false, nil
	}
	if errors.Is(err, errDecisionInputUnsupported) {
		return nil, false, nil
	}
	return nil, true, err
}

// decisionResponseEvents 把一次 Decisions 结果包成流式事件，判断请求走 Stream 时用。
func decisionResponseEvents(resp *GenerateResponse) <-chan ChatEvent {
	out := make(chan ChatEvent, 2)
	if resp.Text != "" {
		out <- ChatEvent{Type: ChatEventTextDelta, Text: resp.Text}
	}
	usage := resp.Usage
	out <- ChatEvent{Type: ChatEventDone, Usage: &usage, Response: resp}
	close(out)
	return out
}
