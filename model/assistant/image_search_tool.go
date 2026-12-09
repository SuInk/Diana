// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

const (
	dianaImageSearchToolName        = "image_search"
	imageRecognitionKindImageSearch = "image_search"
	imageSearchCacheTTL             = 7 * 24 * time.Hour
	imageSearchTimeout              = 35 * time.Second
	imageSearchSystemPrompt         = "你是通用视觉识别与溯源助手。直接观察图片中的界面布局、配色、图标、字体、产品外观、地标、角色或画面特征，并结合联网搜索核验后给出简洁、克制的结论。先给最可能的判断及关键视觉依据，若有高度相似的同类备选一并列出；拿不准就明确说明不确定，不要编造。中文作答，控制在 250 字以内，不用 Markdown 标题。"
)

type dianaImageSearchTool struct {
	runtime *Runtime
	event   MessageEvent
}

func newDianaImageSearchTool(runtime *Runtime, event MessageEvent) *dianaImageSearchTool {
	return &dianaImageSearchTool{runtime: runtime, event: event}
}

func (t *dianaImageSearchTool) Name() string { return dianaImageSearchToolName }

func (t *dianaImageSearchTool) Description() string {
	return `自动通用识图与溯源：把聊天里的原图交给带原生联网核验的视觉模型识别。` +
		`认 App 截图、商品、硬件、地标、人物、梗图、番剧或作品出处拿不准时直接用，不要把画面上的零散文字凑成 web 搜索。`
}

func (t *dianaImageSearchTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"message_id":  toolStringParam("图片消息 ID（省略为当前/引用图）"),
		"image_index": toolIntParam("第几张图，默认 1", 1, 8),
		"question":    toolStringParam("想确认的问题（如什么软件/产品/出处）"),
	})
}

type dianaImageSearchResult struct {
	OK        bool                  `json:"ok"`
	MessageID string                `json:"message_id,omitempty"`
	Backend   string                `json:"backend,omitempty"`
	Answer    string                `json:"answer,omitempty"`
	Sources   []llm.GroundingSource `json:"sources,omitempty"`
	Cached    bool                  `json:"cached,omitempty"`
	Message   string                `json:"message,omitempty"`
}

func (t *dianaImageSearchTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana image search: runtime is not configured")
	}
	messageID := strings.TrimSpace(configToolString(input, "message_id"))
	index := 1
	if n, ok := positiveIntValue(input["image_index"]); ok {
		index = min(max(n, 1), 8)
	}
	question := strings.TrimSpace(configToolString(input, "question"))

	imageBytes, resolvedID, err := resolveChatImageBytes(ctx, t.runtime, t.event, messageID, index)
	if err != nil {
		return marshalImageSearchResult(dianaImageSearchResult{
			OK:      false,
			Message: err.Error(),
		}), nil
	}

	sum := sha256.Sum256(imageBytes)
	digest := hex.EncodeToString(sum[:])
	cacheKey := imageSearchCacheKey(digest, question)
	if cached, ok := t.loadCached(ctx, cacheKey); ok {
		cached.Cached = true
		cached.MessageID = firstNonEmpty(resolvedID, cached.MessageID)
		return marshalImageSearchResult(cached), nil
	}

	runCtx, cancel := context.WithTimeout(ctx, imageSearchTimeout)
	defer cancel()

	answer, sources, backend, err := t.runGroundedVision(runCtx, imageBytes, question)
	if err != nil || strings.TrimSpace(answer) == "" {
		msg := "识图失败，未能识别图片内容。"
		if err != nil {
			msg = "识图失败：" + err.Error()
		}
		return marshalImageSearchResult(dianaImageSearchResult{
			OK:        false,
			MessageID: resolvedID,
			Message:   msg,
		}), nil
	}

	res := dianaImageSearchResult{
		OK:        true,
		MessageID: resolvedID,
		Backend:   backend,
		Answer:    strings.TrimSpace(answer),
		Sources:   sources,
	}
	t.saveCached(ctx, cacheKey, digest, res)
	return marshalImageSearchResult(res), nil
}

// resolveChatImageBytes 按「指定 message_id → 当前消息自带图 → 引用消息/语义指代来源」
// 顺序取出图片原字节。识图溯源和浏览器上传图片共用，只认得当前会话里的消息。
func resolveChatImageBytes(ctx context.Context, runtime *Runtime, event MessageEvent, messageID string, index int) ([]byte, string, error) {
	if messageID == "" {
		if data, err := loadImageBytesFromSegments(ctx, event.Segments, index); err == nil {
			return data, strings.TrimSpace(event.MessageID), nil
		}
		if event.Quoted != nil && strings.TrimSpace(event.Quoted.MessageID) != "" {
			messageID = strings.TrimSpace(event.Quoted.MessageID)
		} else {
			for _, id := range eventSemanticSourceMessageIDs(event) {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					messageID = trimmed
					break
				}
			}
		}
		if messageID == "" {
			return nil, "", fmt.Errorf("当前消息和引用里没有图片；要识别更早的图，请先通过 search(action=\"chat\") 找到对应 message_id 再传进来")
		}
	}

	source, found, persistState := newDianaHistoryImagesTool(runtime, event).findSourceEvent(ctx, messageID)
	if !found {
		return nil, "", fmt.Errorf("当前会话里找不到消息 %s", messageID)
	}
	original := cloneHistoricalImageEvent(source)
	source = cloneHistoricalImageEvent(source)
	refs := historicalStillImageRefs(source)
	if len(refs) == 0 {
		return nil, "", fmt.Errorf("消息 %s 里没有图片", messageID)
	}
	if index < 1 || index > len(refs) {
		return nil, "", fmt.Errorf("消息 %s 里只有 %d 张图，没有第 %d 张", messageID, len(refs), index)
	}
	ref := refs[index-1]
	segment := runtime.prepareHistoricalImageSegment(ctx, source, ref)
	setHistoricalStillImageSegment(&source, ref, segment)
	if persistState && historicalImageStateChanged(original, source) {
		runtime.updateHistoricalImageState(source)
	}
	data, err := loadImageBytesFromSegments(ctx, []MessageSegment{segment}, 1)
	if err != nil {
		return nil, "", fmt.Errorf("消息 %s 的原图已失效或读取失败", messageID)
	}
	return data, messageID, nil
}

func loadImageBytesFromSegments(ctx context.Context, segments []MessageSegment, index int) ([]byte, error) {
	sources := availableImageURLs(segments)
	if index < 1 || index > len(sources) {
		return nil, fmt.Errorf("image search: no image at index %d", index)
	}
	ready, complete := loadLLMImageURLs(ctx, sources[index-1:index])
	if !complete || len(ready) == 0 {
		return nil, fmt.Errorf("image search: image could not be loaded")
	}
	data, err := imageDataURLBytes(ready[0])
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (t *dianaImageSearchTool) runGroundedVision(ctx context.Context, imageBytes []byte, question string) (string, []llm.GroundingSource, string, error) {
	mimeType := http.DetectContentType(imageBytes)
	if !strings.HasPrefix(mimeType, "image/") {
		mimeType = "image/png"
	}
	dataURL := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(imageBytes)
	userPrompt := "请识别这张图片中的核心对象、软件界面、商品、人物、作品或来源，说明关键视觉依据。"
	if question != "" {
		userPrompt = "用户想确认：" + question + "\n请直接结合画面视觉特征与联网核验给出判断和依据。"
	}
	req := llm.GenerateRequest{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: imageSearchSystemPrompt, Priority: llm.MessagePrioritySystem},
			{
				Role:     llm.RoleUser,
				Priority: llm.MessagePriorityCurrent,
				Parts: []llm.ContentPart{
					{Type: llm.ContentPartText, Text: userPrompt},
					{Type: llm.ContentPartImageURL, ImageURL: dataURL},
				},
			},
		},
		ReasoningEffortFallback: "low",
		MaxOutputTokens:         800,
	}

	// 优先自动复用已配置的 Gemini 多模态模型 + 原生 Google Search Grounding（零额外第三方 Key）。
	if client, modelName, ok := t.selectGeminiGroundingClient(); ok {
		gReq := req
		gReq.Model = modelName
		gReq.WebSearchGrounding = true
		resp, err := client.Generate(ctx, gReq)
		if err == nil && resp != nil && strings.TrimSpace(resp.Text) != "" {
			return resp.Text, resp.GroundingSources, "gemini_grounding:" + modelName, nil
		}
		// 若中转代理不支持 google_search 工具，自动退回纯多模态看图再试一次。
		gReq.WebSearchGrounding = false
		if resp2, err2 := client.Generate(ctx, gReq); err2 == nil && resp2 != nil && strings.TrimSpace(resp2.Text) != "" {
			return resp2.Text, nil, "gemini_vision:" + modelName, nil
		}
	}

	// 未配置 Gemini 时，自动回落到当前机器人的视觉理解/对话模型组直接看原图。
	var outResp *llm.GenerateResponse
	_, err := t.runtime.runLLMProviderForGroup(ctx, llm.GroupVision, func(client LLMProvider) (string, error) {
		r, callErr := client.Generate(ctx, req)
		if callErr != nil {
			return "", callErr
		}
		outResp = r
		if r == nil {
			return "", nil
		}
		return r.Text, nil
	})
	if err != nil {
		return "", nil, "", err
	}
	if outResp == nil {
		return "", nil, "", fmt.Errorf("vision model returned empty response")
	}
	return outResp.Text, outResp.GroundingSources, "vision:" + outResp.Model, nil
}

// selectGeminiGroundingClient 从已配置的 LLM Profile 中自动挑选最适合做「看图 + 原生 Google Search」
// 的 Gemini 多模态模型，避开 decision / embedding / 纯生图模型，无需用户单独配置识图槽位。
func (t *dianaImageSearchTool) selectGeminiGroundingClient() (LLMProvider, string, bool) {
	t.runtime.mu.RLock()
	store := t.runtime.llmStore
	registry := t.runtime.llmRegistry
	cfgFactory := t.runtime.llmCfgFactory
	t.runtime.mu.RUnlock()
	if store == nil {
		return nil, "", false
	}
	set := store.Profiles().WithDefaults()
	byID := make(map[string]llm.Profile, len(set.Profiles))
	for _, p := range set.Profiles {
		byID[strings.TrimSpace(p.ID)] = p
	}
	cfg := t.runtime.effectiveConfigForEvent(t.event)

	type candidate struct {
		profile llm.Profile
		model   string
	}
	var candidates []candidate
	addCandidate := func(profileID, model string) {
		p, ok := byID[strings.TrimSpace(profileID)]
		if !ok || p.Config.Provider != llm.ProviderGemini {
			return
		}
		m := strings.TrimSpace(model)
		if m == "" {
			m = strings.TrimSpace(p.Config.Model)
		}
		if !isGeminiVisionGroundingModel(m) {
			return
		}
		candidates = append(candidates, candidate{profile: p, model: m})
	}

	// 1. 优先看当前机器人已配的 vision / chat 角色及其 fallbacks 里的 Gemini 模型。
	for _, roleKey := range []string{llm.GroupVision, llm.GroupChat} {
		role, ok := cfg.ModelRoles[roleKey]
		if !ok {
			continue
		}
		addCandidate(role.ProfileID, role.Model)
		for _, fb := range role.Fallbacks {
			if fb.Disabled {
				continue
			}
			addCandidate(fb.ProfileID, fb.Model)
		}
	}
	// 2. 其次扫描所有已配置的 Gemini Profile（优先带默认或可用多模态模型）。
	for _, p := range set.Profiles {
		if p.Config.Provider != llm.ProviderGemini {
			continue
		}
		addCandidate(p.ID, p.Config.Model)
		for _, m := range p.Config.Models {
			if isGeminiVisionGroundingModel(m.ID) {
				addCandidate(p.ID, m.ID)
				break
			}
		}
	}

	for _, c := range candidates {
		providerCfg := c.profile.Config
		providerCfg.Model = c.model
		if registry != nil {
			client := llm.RegistryClient{
				Registry:  registry,
				Selection: normalizeRegistrySelection(registry, c.profile.ID, c.model),
			}
			return client, c.model, true
		}
		var (
			client LLMProvider
			err    error
		)
		if cfgFactory != nil {
			client, err = cfgFactory(providerCfg)
		} else {
			client, err = llm.NewClient(providerCfg)
		}
		if err == nil && client != nil {
			return client, c.model, true
		}
	}
	return nil, "", false
}

func isGeminiVisionGroundingModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	for _, excluded := range []string{"decision", "embedding", "imagen", "-image", "veo", "tts", "audio", "live"} {
		if strings.Contains(m, excluded) {
			return false
		}
	}
	return strings.Contains(m, "gemini")
}

func imageSearchCacheKey(digest, question string) string {
	normQ := strings.ToLower(strings.TrimSpace(question))
	sum := sha256.Sum256([]byte(imageRecognitionKindImageSearch + "|" + digest + "|" + normQ))
	return hex.EncodeToString(sum[:])
}

func (t *dianaImageSearchTool) loadCached(ctx context.Context, cacheKey string) (dianaImageSearchResult, bool) {
	store := t.runtime.imageRecognitionStore()
	if store == nil {
		return dianaImageSearchResult{}, false
	}
	record, found, err := store.LoadImageRecognition(ctx, cacheKey)
	if err != nil || !found || strings.TrimSpace(record.Text) == "" {
		return dianaImageSearchResult{}, false
	}
	if record.CreatedAt > 0 && time.Since(time.Unix(record.CreatedAt, 0)) > imageSearchCacheTTL {
		return dianaImageSearchResult{}, false
	}
	var res dianaImageSearchResult
	if err := json.Unmarshal([]byte(record.Text), &res); err != nil || !res.OK {
		return dianaImageSearchResult{}, false
	}
	return res, true
}

func (t *dianaImageSearchTool) saveCached(ctx context.Context, cacheKey, digest string, res dianaImageSearchResult) {
	store := t.runtime.imageRecognitionStore()
	if store == nil {
		return
	}
	payload, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = store.SaveImageRecognition(ctx, ImageRecognitionRecord{
		CacheKey:      cacheKey,
		ContentSHA256: digest,
		Kind:          imageRecognitionKindImageSearch,
		Backend:       dianaImageSearchToolName,
		Text:          string(payload),
		CreatedAt:     time.Now().Unix(),
	})
}

func marshalImageSearchResult(res dianaImageSearchResult) string {
	b, err := json.Marshal(res)
	if err != nil {
		return `{"ok":false,"message":"识图结果序列化失败"}`
	}
	return string(b)
}
