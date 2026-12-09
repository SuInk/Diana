// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

func (r *Runtime) SetMediaStore(store *MediaStore) {
	r.mu.Lock()
	r.media = store
	r.mu.Unlock()
}

func (r *Runtime) SetLocalMediaSharer(sharer LocalMediaSharer) {
	r.mu.Lock()
	r.localMedia = sharer
	r.mu.Unlock()
	if r.plugins != nil {
		r.plugins.SetLocalMediaSharer(sharer)
	}
}

func OneBotGroupAvatarURL(groupID string) string {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return ""
	}
	escaped := url.PathEscape(groupID)
	return "https://p.qlogo.cn/gh/" + escaped + "/" + escaped + "/640"
}

func OneBotMemberAvatarURL(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	return "https://q1.qlogo.cn/g?b=qq&nk=" + url.QueryEscape(userID) + "&s=640"
}

func (r *Runtime) withFileParserVideoLimit(ctx context.Context, event MessageEvent) context.Context {
	settings := SettingValues(nil)
	if r.plugins != nil {
		_, effective, enabled := r.plugins.PluginWithSettingsForGroup(
			fileParserPluginID,
			r.pluginOverridesForEvent(event),
			r.pluginSettingOverridesForEvent(event),
		)
		if enabled {
			settings = effective
		}
	}
	return withVideoContextMaxBytes(ctx, fileParserVideoMaxBytes(settings))
}

func hasReplyCandidateImage(segments []MessageSegment) bool {
	for _, segment := range segments {
		if segment.Type == "image" && segment.Data["source_type"] != "video_frame" {
			return true
		}
	}
	return false
}

func (r *Runtime) replyRuleVoiceCQ(ctx context.Context, event MessageEvent, rule ReplyRule, reply string) (string, error) {
	if strings.TrimSpace(reply) == "" || isStandaloneRecordReply(reply) {
		return reply, nil
	}
	tool, _, ok := r.voiceTTSToolForEvent(ctx, event)
	if !ok {
		return "", fmt.Errorf("语音回复规则 %s 命中，但模型分配里没有配置语音合成", firstNonEmpty(rule.Name, rule.ID))
	}
	cq, err := synthesizeVoiceReply(ctx, tool, reply)
	if err != nil {
		return "", fmt.Errorf("语音回复规则 %s: %w", firstNonEmpty(rule.Name, rule.ID), err)
	}
	return cq, nil
}

func (r *Runtime) recordImageOperation(ctx context.Context, event MessageEvent, action string, message string, intentPrompt string, submittedPrompt string, model string, imageCount int, sourceCount int) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  action,
		Message: message,
		Actor:   oneBotEventActor(event),
		Target:  event.MessageID,
		Metadata: map[string]any{
			"group_id":      event.GroupID,
			"user_id":       event.UserID,
			"model":         model,
			"image_count":   imageCount,
			"source_count":  sourceCount,
			"prompt":        truncateRunesFromStart(submittedPrompt, 2000),
			"intent_prompt": truncateRunesFromStart(intentPrompt, 1000),
		},
	})
}

func (r *Runtime) localImageEditSourceImages(event MessageEvent) []string {
	var out []string
	out = appendImageEditSourceImages(out, availableImageURLs(event.Segments)...)
	if event.Quoted != nil {
		out = appendImageEditSourceImages(out, availableImageURLs(event.Quoted.Segments)...)
	}
	out = appendImageEditSourceImages(out, r.semanticReferenceImageURLs(context.Background(), event)...)
	if len(out) > 0 {
		return out
	}
	history := r.contextHistory(event)
	out = appendImageEditSourceImages(out, recentHistoryImageBatch(history, event)...)
	return out
}

// imageEditSourceImages 是意图路由那条路的原图解析：没有模型点名，identitySources
// 只是被 @ 成员这类兜底头像，按隐式顺序找，允许拿同一个人刚发的图兜底。
// 规则见 image_edit_source_plan.go。
func (r *Runtime) imageEditSourceImages(ctx context.Context, event MessageEvent, identitySources []string) []string {
	urls, _ := r.resolveImplicitImageEditSources(ctx, event, imageEditSourcePlan{
		DefaultIdentitySources:  identitySources,
		AllowRecentSenderImages: true,
	})
	return urls
}

// recentHistoryImageBatch 取当前发言者刚连发的那批图。
//
// 以前不看是谁发的：两分钟内谁的图都算，群里别人刚甩的表情也会被当成「刚才那张」
// 拿去改。改图只该改这个人自己刚发的图，别人的图要他引用或由模型点名。
func recentHistoryImageBatch(history []MessageEvent, event MessageEvent) []string {
	selected := recentHistoryImageIndexes(history, event.MessageID, event.UserID)
	var out []string
	for index, item := range history {
		if !selected[index] {
			continue
		}
		images := appendUniqueStrings(nil, availableImageURLs(item.Segments)...)
		if item.Quoted != nil {
			images = appendUniqueStrings(images, availableImageURLs(item.Quoted.Segments)...)
		}
		out = appendImageEditSourceImages(out, images...)
	}
	return out
}

type recentSenderImageBatchItem struct {
	MessageEvent
	images []string
}

func (r *Runtime) preparedRecentSenderImageBatch(ctx context.Context, history []MessageEvent, event MessageEvent) []recentSenderImageBatchItem {
	selected := recentHistoryImageIndexes(history, event.MessageID, event.UserID)
	var out []recentSenderImageBatchItem
	for index, item := range history {
		if !selected[index] {
			continue
		}
		prepared := r.prepareHistoricalEventImages(ctx, item)
		if historicalImageStateChanged(item, prepared) {
			r.updateHistoricalImageState(prepared)
		}
		item = prepared
		images := appendUniqueStrings(nil, availableImageURLs(item.Segments)...)
		if item.Quoted != nil {
			images = appendUniqueStrings(images, availableImageURLs(item.Quoted.Segments)...)
		}
		if len(images) > 0 {
			out = append(out, recentSenderImageBatchItem{MessageEvent: item, images: images})
		}
	}
	return out
}

// recentHistoryImageIndexes 选出 senderID 最近连发的一批带图消息。别人的消息不算图，
// 只当作间隔。
func recentHistoryImageIndexes(history []MessageEvent, currentMessageID, senderID string) map[int]bool {
	selected := map[int]bool{}
	started := false
	leadMessages := 0
	separatorMessages := 0
	newestImageTime := int64(0)
	senderID = strings.TrimSpace(senderID)
	for index := len(history) - 1; index >= 0; index-- {
		item := history[index]
		if strings.TrimSpace(currentMessageID) != "" && item.MessageID == currentMessageID {
			continue
		}
		imageCount := historicalStillImageCount(item)
		if strings.TrimSpace(item.botReply) != "" || item.Outbound || strings.TrimSpace(item.UserID) != senderID {
			imageCount = 0
		}
		if imageCount == 0 {
			if started {
				separatorMessages++
				if separatorMessages > recentImageBatchSeparatorMessages {
					break
				}
				continue
			}
			leadMessages++
			if leadMessages > recentImageBatchLeadMessages {
				break
			}
			continue
		}
		if started && newestImageTime > 0 && item.Time > 0 && newestImageTime-item.Time > int64(recentImageBatchWindow/time.Second) {
			break
		}
		started = true
		separatorMessages = 0
		if newestImageTime == 0 {
			newestImageTime = item.Time
		}
		selected[index] = true
	}
	return selected
}

// sourceImagesAllAttached 判断某个引用来源的图片是否都已经以原图形式附给模型。
// 取不到 URL 的分片按「没附上」处理，宁可多给一句摘要，也不要让模型对着空手猜。
func sourceImagesAllAttached(source MessageEvent, attached map[string]bool) bool {
	urls := availableImageURLs(source.Segments)
	if len(urls) == 0 {
		return false
	}
	if len(urls) != historicalStillImageCount(source) {
		return false
	}
	for _, url := range urls {
		if !attached[strings.TrimSpace(url)] {
			return false
		}
	}
	return true
}

// agentCurrentHistoricalImageReference 为当前轮被引用、但原图没能附上的来源补一段
// 文字说明。attachedImageURLs 里已经有原图的来源直接跳过：模型既看到图又看到一句
// 「尚无缓存描述」只会自相矛盾。
func (r *Runtime) agentCurrentHistoricalImageReference(ctx context.Context, event MessageEvent, attachedImageURLs []string) string {
	attached := make(map[string]bool, len(attachedImageURLs))
	for _, url := range attachedImageURLs {
		if url = strings.TrimSpace(url); url != "" {
			attached[url] = true
		}
	}
	var sources []MessageEvent
	seen := map[string]bool{}
	appendEvent := func(source MessageEvent) {
		messageID := strings.TrimSpace(source.MessageID)
		if messageID == "" || seen[messageID] || historicalStillImageCount(source) == 0 {
			return
		}
		seen[messageID] = true
		if len(attached) > 0 && sourceImagesAllAttached(source, attached) {
			return
		}
		sources = append(sources, source)
	}
	if event.Quoted != nil {
		appendEvent(quotedSourceEvent(event))
	}
	for _, messageID := range eventSemanticSourceMessageIDs(event) {
		if source, found := r.findSemanticReferenceEvent(ctx, event, messageID); found {
			appendEvent(source)
		}
	}
	if len(sources) == 0 {
		return ""
	}
	// 原图附不上时，用户问的这张图只剩文字摘要可用；摘要还没生成就当场加急等一会儿，
	// 否则模型拿到的是一句「尚无缓存描述」。
	wait := replyImageDescriptionWait
	if mode := imageTextModeFromContext(ctx); mode != nil {
		// Give an existing background request the remaining budget rather than
		// starting a duplicate foreground request after the old 45-second wait.
		wait = time.Until(mode.deadline)
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	r.awaitHistoryImageDescriptions(waitCtx, sources...)
	cancel()
	lines := make([]string, 0, len(sources))
	for _, source := range sources {
		lines = append(lines, agentImageHistoryPromptTextWithDescriptions(source, event.Time, r.historyPromptImageDescriptions(ctx, source)))
	}
	// 摘要是给理解用的，不是判断依据。没附原图不等于工具也读不到：history_media
	// 和 match_avatar 都按 message_id 自己去取原图。线上出过一次——引用一张图问
	// 「这是谁的头像」，模型看见「未附加原图」就直接收尾说匹配失败，工具一次都没调，
	// 失败原因还是照着摘要编的。
	return "【当前消息引用的历史图片仍未附加原图】\n需要看原图时调用 history_media 按 message_id 读取，不要拿下面的摘要当结论，也不要因为没附原图就说做不到。\n" + strings.Join(lines, "\n")
}

func unavailableImageSegmentCount(segments []MessageSegment) int {
	count := 0
	for _, segment := range segments {
		if segment.Type == "image" && strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
			count++
		}
	}
	return count
}

func eventWithAvailableImages(event MessageEvent) MessageEvent {
	hadImages := hasImageSegment(event.Segments)
	event.Segments = segmentsWithAvailableImages(event.Segments)
	if hadImages && !hasImageSegment(event.Segments) && strings.TrimSpace(PlainText(event.Segments)) == "" {
		event.RawMessage = rawMessageWithoutImagePlaceholders(event.RawMessage)
	}
	if event.Quoted != nil {
		quoted := *event.Quoted
		hadQuotedImages := hasImageSegment(quoted.Segments)
		quoted.Segments = segmentsWithAvailableImages(quoted.Segments)
		if hadQuotedImages && !hasImageSegment(quoted.Segments) && strings.TrimSpace(PlainText(quoted.Segments)) == "" {
			quoted.RawMessage = rawMessageWithoutImagePlaceholders(quoted.RawMessage)
		}
		event.Quoted = &quoted
	}
	return event
}

func rawMessageWithoutImagePlaceholders(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "[CQ:") {
		return strings.TrimSpace(PlainText(CQToSegments(raw)))
	}
	return strings.TrimSpace(strings.ReplaceAll(raw, "[图片]", ""))
}

func historicalImageStateChanged(before, after MessageEvent) bool {
	return imageSegmentStateChanged(before.Segments, after.Segments) ||
		(before.Quoted != nil && after.Quoted != nil && imageSegmentStateChanged(before.Quoted.Segments, after.Quoted.Segments))
}

func imageSegmentStateChanged(before, after []MessageSegment) bool {
	if len(before) != len(after) {
		return true
	}
	for index := range before {
		if before[index].Type != "image" {
			continue
		}
		for _, key := range []string{"cached_file", imageUnavailableKey, imageSourceFailedKey, imageContentSHA256Key} {
			if before[index].Data[key] != after[index].Data[key] {
				return true
			}
		}
	}
	return false
}

func (r *Runtime) updateHistoricalImageState(event MessageEvent) {
	session := sessionKey(event)
	r.mu.Lock()
	for index := range r.history[session] {
		if r.history[session][index].MessageID == event.MessageID {
			r.history[session][index] = withoutReplyRuntimeState(event)
			break
		}
	}
	r.mu.Unlock()
	r.persistMessageEvent(event)
}

func segmentsWithAvailableImages(segments []MessageSegment) []MessageSegment {
	out := make([]MessageSegment, 0, len(segments))
	for _, segment := range segments {
		if segment.Type == "image" && strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
			continue
		}
		out = append(out, segment)
	}
	return out
}

func appendImageEditSourceImages(out []string, images ...string) []string {
	for _, imageURL := range images {
		imageURL = strings.TrimSpace(imageURL)
		if imageURL == "" {
			continue
		}
		var seen bool
		for _, existing := range out {
			if existing == imageURL {
				seen = true
				break
			}
		}
		if seen {
			continue
		}
		out = append(out, imageURL)
	}
	return out
}

// imageRequestTimeout 是单次生图、改图请求的上限：提供商配了图片超时就用它，否则
// 和文本请求一样用统一的 5 分钟。每个候选各自计时，一个候选卡满也不耽误下一个；
// 超时不在原候选上重试，超时的那次多半照样计费。
func imageRequestTimeout(cfg llm.ProviderConfig) time.Duration {
	if timeout := cfg.ImageTimeoutWithDefault(); timeout > 0 {
		return timeout
	}
	return llmRequestTimeoutDefault
}

func (r *Runtime) generateImageWithFailover(ctx context.Context, req llm.ImageGenerateRequest) (*llm.ImageGenerateResponse, llm.ProviderConfig, error) {
	configs := r.resolveImageProviderConfigs(ctx, true)
	if len(configs) == 0 {
		return nil, llm.ProviderConfig{}, fmt.Errorf("diana: llm profile store is not configured")
	}
	if !strings.EqualFold(strings.TrimSpace(req.OutputFormat), llm.ImageFormatGIF) {
		resp, cfg, _, err := r.generateImageCandidates(ctx, req, configs, false)
		return resp, cfg, err
	}
	// 动图先交给能直接出 GIF 的模型；没有、或者都没成，再让任意图片模型画分镜精灵图，
	// 本地切帧拼 GIF（见 image_gif_sprite.go）。审核拒绝按内容判，不再换路子重试。
	var nativeErr error
	if native := animationImageConfigs(configs); len(native) > 0 {
		resp, cfg, stopped, err := r.generateImageCandidates(ctx, req, native, true)
		if err == nil || stopped || ctx.Err() != nil {
			return resp, cfg, err
		}
		nativeErr = err
	}
	sprite, layout := gifSpriteRequest(req)
	resp, cfg, _, err := r.generateImageCandidates(ctx, sprite, configs, false)
	if err != nil {
		if nativeErr != nil {
			err = fmt.Errorf("%w；直接出动图也失败：%v", err, nativeErr)
		}
		return nil, llm.ProviderConfig{}, err
	}
	if err := gifFromSpriteResponse(ctx, resp, layout, req.FrameDurationMS); err != nil {
		return nil, llm.ProviderConfig{}, err
	}
	return resp, cfg, nil
}

// generateImageCandidates 依次试候选，返回第一张成功的图。wantGIF 时拒收上游回的静图。
// stopped 表示失败原因换模型也没用（审核拒绝等），调用方不该再换别的路子重试。
func (r *Runtime) generateImageCandidates(ctx context.Context, req llm.ImageGenerateRequest, configs []llm.ProviderConfig, wantGIF bool) (*llm.ImageGenerateResponse, llm.ProviderConfig, bool, error) {
	var lastErr error
	for _, cfg := range configs {
		if err := ctx.Err(); err != nil {
			return nil, llm.ProviderConfig{}, true, err
		}
		request := req
		request.Model = cfg.ImageModelWithDefault()
		started := time.Now()
		requestCtx, cancel := context.WithTimeout(ctx, imageRequestTimeout(cfg))
		resp, err := llm.GenerateImage(requestCtx, cfg, request)
		cancel()
		duration := time.Since(started)
		r.recordImageDebugTrace(ctx, cfg, "image_generate", imageGenerateTraceRequest(request), resp, err, duration)
		r.noteRouteCall(ctx, llm.GroupImage, imageRouteProfile(cfg), err, err != nil && imageFailureStopsFailover(err))
		if err == nil {
			r.recordImageUsage(ctx, cfg, resp, "image_generate", duration)
			if wantGIF && !imageResponseIsGIF(resp) {
				// 兼容网关不认 output_format 时会照旧回 PNG：钱花了也记上，但不能当动图交差。
				lastErr = annotateImageProviderAttempt(errors.New("llm: provider returned a still image for a GIF request"), cfg)
				continue
			}
			return resp, cfg, false, nil
		}
		lastErr = annotateImageProviderAttempt(err, cfg)
		if imageFailureStopsFailover(err) {
			return nil, llm.ProviderConfig{}, true, lastErr
		}
	}
	return nil, llm.ProviderConfig{}, false, lastErr
}

// imageFailureStopsFailover 报告这次失败换模型也没用，应当直接结束。
//
// 审核拒绝（moderation_blocked）是按内容判的：拿同一段描述去下一个模型那里再试，
// 等于绕着审核找能放行的地方，多半还会再被拒，每次都要花钱。原图格式不被接受、
// 找不到原图也一样，换谁都读不了。其余的超时、5xx、限流、鉴权、参数不被支持，
// 都是这个候选自己的问题，照旧换下一个。
func imageFailureStopsFailover(err error) bool {
	switch classifyImageFailure(err, false, 0).Category {
	case "content_policy", "invalid_source", "source_missing":
		return true
	}
	return false
}

// animationImageConfigs 只留下图片模型能出动图的候选，顺序不变。
func animationImageConfigs(configs []llm.ProviderConfig) []llm.ProviderConfig {
	out := make([]llm.ProviderConfig, 0, len(configs))
	for _, cfg := range configs {
		if cfg.ImageModelSupportsAnimation() {
			out = append(out, cfg)
		}
	}
	return out
}

// imageResponseIsGIF 检查返回的图是不是真的 GIF。只认得出 data URI；上游给的是
// 远程地址时不额外下载，放行。
func imageResponseIsGIF(resp *llm.ImageGenerateResponse) bool {
	if resp == nil || len(resp.Images) == 0 {
		return false
	}
	for _, image := range resp.Images {
		image = strings.TrimSpace(image)
		if strings.HasPrefix(image, "data:") && !strings.HasPrefix(image, "data:image/gif") {
			return false
		}
	}
	return true
}

func imageGenerateTraceRequest(request llm.ImageGenerateRequest) map[string]any {
	trace := map[string]any{"model": request.Model, "prompt": request.Prompt, "size": request.Size, "n": request.N}
	if request.OutputFormat != "" {
		trace["output_format"] = request.OutputFormat
	}
	if request.FrameCount > 0 {
		trace["frame_count"] = request.FrameCount
	}
	if request.FrameDurationMS > 0 {
		trace["frame_duration_ms"] = request.FrameDurationMS
	}
	return trace
}

func (r *Runtime) editImageWithFailover(ctx context.Context, req llm.ImageEditRequest) (*llm.ImageGenerateResponse, llm.ProviderConfig, error) {
	configs := r.resolveImageProviderConfigs(ctx, true)
	if len(configs) == 0 {
		return nil, llm.ProviderConfig{}, fmt.Errorf("diana: llm profile store is not configured")
	}
	var lastErr error
	for _, cfg := range configs {
		if err := ctx.Err(); err != nil {
			return nil, llm.ProviderConfig{}, err
		}
		request := req
		request.Model = cfg.ImageModelWithDefault()
		started := time.Now()
		requestCtx, cancel := context.WithTimeout(ctx, imageRequestTimeout(cfg))
		resp, err := llm.EditImage(requestCtx, cfg, request)
		cancel()
		duration := time.Since(started)
		r.recordImageDebugTrace(ctx, cfg, "image_edit", map[string]any{"model": request.Model, "prompt": request.Prompt, "size": request.Size, "n": request.N, "image_count": len(request.Images)}, resp, err, duration)
		r.noteRouteCall(ctx, llm.GroupImage, imageRouteProfile(cfg), err, err != nil && imageFailureStopsFailover(err))
		if err == nil {
			r.recordImageUsage(ctx, cfg, resp, "image_edit", duration)
			return resp, cfg, nil
		}
		lastErr = annotateImageProviderAttempt(err, cfg)
		if imageFailureStopsFailover(err) {
			break
		}
	}
	return nil, llm.ProviderConfig{}, lastErr
}

// recordImageUsage 把生图、改图的调用记进用量。它们不走文本 provider 链，装饰器
// 记不到；按张计费的中转不报 token，这时仍记一次调用并标 usage_missing。
func (r *Runtime) recordImageUsage(ctx context.Context, cfg llm.ProviderConfig, resp *llm.ImageGenerateResponse, purpose string, duration time.Duration) {
	if resp == nil {
		return
	}
	var event MessageEvent
	if state := llmUsageFromContext(ctx); state != nil {
		event = state.event
	}
	provider := resp.Provider
	if provider == "" {
		provider = cfg.Provider
	}
	model := firstNonEmpty(resp.Model, cfg.ImageModelWithDefault())
	r.recordLLMUsage(ctx, event, provider, model, resp.Usage, purpose, duration, 0)
}

func messagesContainImages(messages []llm.Message) bool {
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Type == llm.ContentPartImageURL {
				return true
			}
		}
	}
	return false
}

func messagesContainAudio(messages []llm.Message) bool {
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Type == llm.ContentPartInputAudio && strings.TrimSpace(part.AudioData) != "" {
				return true
			}
		}
	}
	return false
}

func videoOnlyMessage(event MessageEvent, fallback string) bool {
	if len(event.Segments) > 0 {
		hasVideo := false
		for _, segment := range event.Segments {
			switch segment.Type {
			case "video":
				hasVideo = true
			case "file":
				if !videoFileSegment(segment) {
					return false
				}
				hasVideo = true
			case "text":
				if strings.TrimSpace(segment.Data["text"]) != "" {
					return false
				}
			case "at", "reply", "image":
				// 允许 @/引用/图片跟视频一起出现，只要没有正文就不触发 LLM。
			default:
				return false
			}
		}
		return hasVideo
	}
	raw := strings.TrimSpace(firstNonEmpty(event.RawMessage, fallback))
	if raw == "" {
		return false
	}
	if strings.Contains(raw, "[CQ:video") {
		return videoOnlyMessage(MessageEvent{Segments: CQToSegments(raw)}, "")
	}
	return strings.TrimSpace(strings.ReplaceAll(raw, "[视频]", "")) == ""
}

func appendUniqueForwardMedia(segments, media []MessageSegment) []MessageSegment {
	out := append([]MessageSegment(nil), segments...)
	for _, candidate := range media {
		duplicate := false
		for _, existing := range out {
			if existing.Data["forward_id"] == candidate.Data["forward_id"] &&
				existing.Data["source_message_id"] == candidate.Data["source_message_id"] &&
				mediaSegmentsMatch(existing, candidate) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			out = append(out, candidate)
		}
	}
	return out
}

func forwardMediaSegmentsFromOneBotData(data map[string]any, forwardID string) []MessageSegment {
	if len(data) == 0 {
		return nil
	}
	nodes := firstNonNil(data["messages"], data["message"], data["forward"])
	var out []MessageSegment
	collectForwardMediaSegments(nodes, forwardMediaSource{ForwardID: forwardID}, 0, &out)
	return out
}

func collectForwardMediaSegments(value any, source forwardMediaSource, depth int, out *[]MessageSegment) {
	if value == nil || depth > 4 {
		return
	}
	switch item := value.(type) {
	case []any:
		for _, entry := range item {
			collectForwardMediaSegments(entry, source, depth, out)
		}
		return
	case []map[string]any:
		for _, entry := range item {
			collectForwardMediaSegments(entry, source, depth, out)
		}
		return
	case map[string]any:
		collectForwardMediaMap(item, source, depth, out)
		return
	case []MessageSegment:
		for _, segment := range item {
			appendForwardMediaSegment(segment, source, out)
		}
		return
	}

	segments := messageSegmentsFromAny(value)
	for _, segment := range segments {
		appendForwardMediaSegment(segment, source, out)
	}
}

func collectForwardMediaMap(node map[string]any, source forwardMediaSource, depth int, out *[]MessageSegment) {
	typeName := strings.ToLower(stringFromAny(node["type"]))
	data, _ := node["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	if typeName == "image" || typeName == "video" || typeName == "file" {
		if segment, ok := messageSegmentFromMap(node); ok {
			appendForwardMediaSegment(segment, source, out)
		}
		return
	}
	if typeName == "node" {
		source = forwardMediaSourceFromMap(source, node)
		source = forwardMediaSourceFromMap(source, data)
		content := firstNonNil(data["content"], data["message"], node["message"])
		collectForwardMediaSegments(content, source, depth+1, out)
		if nested := firstNonNil(data["messages"], data["forward"], node["messages"]); nested != nil {
			collectForwardMediaSegments(nested, source, depth+1, out)
		}
		return
	}
	if typeName == "forward" {
		collectForwardMediaSegments(firstNonNil(data["content"], data["message"], data["messages"]), source, depth+1, out)
		return
	}

	// Some clients return full OneBot message objects for received merged forwards,
	// while go-cqhttp-style implementations may return node segments.
	source = forwardMediaSourceFromMap(source, node)
	collectForwardMediaSegments(firstNonNil(node["message"], node["content"]), source, depth+1, out)
	if nested := firstNonNil(node["messages"], node["forward"]); nested != nil {
		collectForwardMediaSegments(nested, source, depth+1, out)
	}
}

func forwardMediaSourceFromMap(source forwardMediaSource, data map[string]any) forwardMediaSource {
	sender, _ := data["sender"].(map[string]any)
	source.MessageID = firstNonEmpty(stringFromAny(data["message_id"]), stringFromAny(data["message_seq"]), source.MessageID)
	source.GroupID = firstNonEmpty(stringFromAny(data["group_id"]), source.GroupID)
	source.UserID = firstNonEmpty(stringFromAny(data["user_id"]), stringFromAny(data["uin"]), stringFromAny(sender["user_id"]), source.UserID)
	source.Name = firstNonEmpty(
		stringFromAny(data["name"]),
		stringFromAny(data["nickname"]),
		stringFromAny(sender["card"]),
		stringFromAny(sender["nickname"]),
		source.Name,
	)
	return source
}

func appendForwardMediaSegment(segment MessageSegment, source forwardMediaSource, out *[]MessageSegment) {
	if segment.Type != "image" && segment.Type != "video" && segment.Type != "file" {
		return
	}
	segment.Data = cloneSegmentData(segment.Data)
	segment.Data["forward_id"] = source.ForwardID
	if source.MessageID != "" {
		segment.Data["source_message_id"] = source.MessageID
	}
	if source.GroupID != "" {
		segment.Data["source_group_id"] = source.GroupID
	}
	if source.UserID != "" {
		segment.Data["source_user_id"] = source.UserID
	}
	if source.Name != "" {
		segment.Data["forward_sender_name"] = source.Name
	}
	*out = append(*out, segment)
}

// historicalMediaSummary 把媒体计数压成「图片×2、语音×1」这种只列非零项的短句。
func historicalMediaSummary(imageCount, videoCount, videoFrameCount, audioCount, fileCount int) string {
	parts := make([]string, 0, 5)
	for _, item := range []struct {
		label string
		count int
	}{
		{"图片", imageCount},
		{"视频", videoCount},
		{"视频关键帧", videoFrameCount},
		{"语音", audioCount},
		{"文件", fileCount},
	} {
		if item.count > 0 {
			parts = append(parts, item.label+"×"+itoa(item.count))
		}
	}
	return strings.Join(parts, "、")
}

func historicalStillImageCount(event MessageEvent) int {
	return len(historicalStillImageSegments(event))
}

func historicalMediaCount(event MessageEvent) int {
	return historicalStillImageCount(event) + historicalVideoCount(event) + historicalVideoFrameCount(event) + historicalAudioCount(event) + historicalFileCount(event)
}

func historicalVideoCount(event MessageEvent) int {
	count := 0
	countSegments := func(segments []MessageSegment) {
		for _, segment := range segments {
			if segment.Type == "video" || (segment.Type == "file" && videoFileSegment(segment)) {
				count++
			}
		}
	}
	countSegments(event.Segments)
	if event.Quoted != nil {
		countSegments(event.Quoted.Segments)
	}
	return count
}

func historicalVideoFrameCount(event MessageEvent) int {
	count := 0
	countSegments := func(segments []MessageSegment) {
		for _, segment := range segments {
			if segment.Type == "image" && strings.EqualFold(strings.TrimSpace(segment.Data["source_type"]), "video_frame") {
				count++
			}
		}
	}
	countSegments(event.Segments)
	if event.Quoted != nil {
		countSegments(event.Quoted.Segments)
	}
	return count
}

func historicalAudioCount(event MessageEvent) int {
	return historicalSegmentCount(event, func(segment MessageSegment) bool { return segment.Type == "record" })
}

// historyImageCachedDescriptions 只同步读取已有缓存；缺失描述只进入后台队列，
// 不在每轮常规回复的关键路径里等待识图网络调用。
func (r *Runtime) historyImageCachedDescriptions(ctx context.Context, event MessageEvent) []string {
	return r.historyImageDescriptionsFor(ctx, event, false)
}

// historyPromptImageDescriptions 是拼进对话历史的版本：自己发过的表情包不带简介。
// 表情包简介是给检索写的（潜台词、适合什么场合发），放进历史里，模型下一轮就会
// 回头解释自己刚发的图——线上出过「你让我发表情，我倒发了张钻被窝求贴贴的」。
// historyImageDescriptionPending 是图还没描述完时摘要的占位。带着它的历史条目不进
// 稳定缓存，见 stableGroupHistory。
const historyImageDescriptionPending = "尚无缓存描述"

func (r *Runtime) historyPromptImageDescriptions(ctx context.Context, event MessageEvent) []string {
	return r.historyImageDescriptionsFor(ctx, event, true)
}

func (r *Runtime) historyImageDescriptionsFor(ctx context.Context, event MessageEvent, hideOwnStickers bool) []string {
	r.enqueueHistoryImageDescriptions(event)
	segments := append([]MessageSegment(nil), event.Segments...)
	own := 0
	if hideOwnStickers && event.Outbound {
		own = len(segments)
	}
	if event.Quoted != nil {
		segments = append(segments, event.Quoted.Segments...)
	}
	return r.historyImageSegmentDescriptions(ctx, segments, own)
}

func (r *Runtime) historyImageCachedSegmentDescriptions(ctx context.Context, segments []MessageSegment) []string {
	return r.historyImageSegmentDescriptions(ctx, segments, 0)
}

// historyImageSegmentDescriptions 给每张图一行摘要。平台标成表情包的图写作「表情包」，
// 让模型知道那是一句语气、不是要它点评的画面；前 ownSegments 段是机器人自己发的，
// 其中的表情包只带一句画面，不带简介里的潜台词，见 ownStickerHistoryLine。
//
// 描述和语音转写都原样给全文。以前截到 400 字、截了也不说，模型把半截描述当成全部，
// 回头问「图里还有什么」只能瞎补。
func (r *Runtime) historyImageSegmentDescriptions(ctx context.Context, segments []MessageSegment, ownSegments int) []string {
	store := r.recallImageDescriptionStore()
	var lines []string
	imageIndex := 0
	videoFrameIndex := 0
	for position, segment := range segments {
		if !historyDescribableImageSegment(segment) {
			continue
		}
		videoFrame := strings.EqualFold(strings.TrimSpace(segment.Data["source_type"]), "video_frame")
		label := "图片"
		index := 0
		sticker := false
		if videoFrame {
			videoFrameIndex++
			label = "视频关键帧"
			index = videoFrameIndex
		} else {
			imageIndex++
			index = imageIndex
			if _, ok := StickerSegmentLabel(segment); ok {
				label = "表情包"
				if position < ownSegments {
					lines = append(lines, ownStickerHistoryLine(index, ownStickerPicture(ctx, store, segment)))
					continue
				}
				sticker = true
			}
		}
		description := strings.TrimSpace(segment.Data[recallImageDescriptionKey])
		if description == "" && store != nil {
			if hash, ok := imageSegmentContentSHA256(segment); ok {
				if record, found, err := loadImageDescription(ctx, store, hash, func() bool { return imageSegmentIsGIF(segment) }); err == nil && found {
					description = strings.TrimSpace(record.Description)
				} else if err != nil {
					log.Printf("diana history image description cache load failed: %v", err)
				}
			}
		}
		if sticker {
			lines = append(lines, historyStickerLine(description))
			continue
		}
		if description == "" {
			lines = append(lines, fmt.Sprintf("%s%d摘要=%s", label, index, historyImageDescriptionPending))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s%d摘要=%s", label, index, compactRecallImageDescription(description)))
	}
	lines = append(lines, historicalNonImageMediaDescriptions(segments)...)
	return lines
}

// historyStickerPending 是别人发的表情包还没有描述时的写法；补上 message_id 后是
// <sticker message_id=…/>，historyStickerPendingPattern 两种都认。
const historyStickerPending = "<sticker/>"

var historyStickerPendingPattern = regexp.MustCompile(`<sticker(?: message_id=[^>]*)?/>`)

// historyStickerLine 是别人发的表情包在聊天记录里的写法：照 chatluna-character
// （src/utils/messages.ts 把表情包写成 <sticker>…</sticker>）标明这是一张表情包、
// 不是要点评的图，里面放画面描述；message_id 由 historyImageTag 补上。
func historyStickerLine(description string) string {
	if description = compactRecallImageDescription(strings.TrimSpace(description)); description == "" {
		return historyStickerPending
	}
	return "<sticker>" + description + "</sticker>"
}

// ownStickerPictureMaxRunes 是自己发的表情包在历史里带的画面描述上限。
const ownStickerPictureMaxRunes = 40

// ownStickerHistoryLine 是机器人自己发的表情包在历史里的那一行。以前只写「你自己发的表情包」，
// 不带简介（#1244：简介写的是潜台词和适用场合，带上后模型下一轮会回头解释自己的表情）。
// 可它就不知道自己刚发的是哪张，配错了图还接着说「这张就是群友刚发的」（2026-12-06 线上）。
// 现在只带简介的第一句画面，截短，照旧叮嘱发出去就算说完了。
func ownStickerHistoryLine(index int, picture string) string {
	if picture == "" {
		return fmt.Sprintf("表情包%d=你自己发的表情包，发出去就算说完了", index)
	}
	return fmt.Sprintf("表情包%d=你自己发的表情包（画面：%s），发出去就算说完了", index, picture)
}

// ownStickerPicture 取这张表情包缓存描述的第一句当画面，取不到返回空。
func ownStickerPicture(ctx context.Context, store ImageDescriptionStore, segment MessageSegment) string {
	description := strings.TrimSpace(segment.Data[recallImageDescriptionKey])
	if description == "" && store != nil {
		if hash, ok := imageSegmentContentSHA256(segment); ok {
			if record, found, err := loadImageDescription(ctx, store, hash, func() bool { return imageSegmentIsGIF(segment) }); err == nil && found {
				description = strings.TrimSpace(record.Description)
			}
		}
	}
	return firstStickerSentence(description, ownStickerPictureMaxRunes)
}

// firstStickerSentence 取描述的第一句（到句号、感叹号、问号或换行），超长截到 limit 个字。
func firstStickerSentence(description string, limit int) string {
	description = strings.TrimSpace(description)
	if cut := strings.IndexAny(description, "。！？!?\n"); cut >= 0 {
		description = description[:cut]
	}
	description = strings.Trim(strings.TrimSpace(description), "，,；;")
	return truncateRunesPlain(description, limit)
}

func historicalNonImageMediaDescriptions(segments []MessageSegment) []string {
	lines := historicalAudioDescriptions(segments)
	fileIndex := 0
	for _, segment := range segments {
		if segment.Type == "file" {
			fileIndex++
			lines = append(lines, historicalFileDescription(fileIndex, segment))
		}
	}
	return lines
}

func historicalAudioDescriptions(segments []MessageSegment) []string {
	lines := make([]string, 0)
	audioIndex := 0
	for _, segment := range segments {
		if segment.Type != "record" {
			continue
		}
		audioIndex++
		transcript := strings.TrimSpace(segment.Data[voiceSTTTranscriptKey])
		if transcript == "" {
			lines = append(lines, fmt.Sprintf("语音%d摘要=尚无可用转写", audioIndex))
			continue
		}
		lines = append(lines, fmt.Sprintf("语音%d转写=%s", audioIndex, strings.Join(strings.Fields(transcript), " ")))
	}
	return lines
}

func historicalFileDescription(index int, segment MessageSegment) string {
	name := strings.TrimSpace(firstNonEmpty(segment.Data["name"], segment.Data["filename"], segment.Data["fileName"], segment.Data["file"]))
	if name == "" {
		name = "未命名文件"
	}
	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	if format == "" {
		format = "未知"
	}
	description := strings.TrimSpace(firstNonEmpty(segment.Data["summary"], segment.Data["description"], segment.Data["parsed_text"], segment.Data["content"]))
	line := fmt.Sprintf("文件%d摘要=文件名：%s；格式：%s", index, name, format)
	if description != "" {
		line += "；内容摘要：" + strings.Join(strings.Fields(description), " ")
	} else if isSupportedFileName(name) || isSniffableFileName(name, segment.Data["size"]) {
		line += "；正文尚未解析"
	} else {
		line += "；当前格式不支持正文解析"
	}
	return line
}

// videoFailureReason 补上兜底文案：拿不到具体原因时也不能把这句写成空的，
// 否则提示词会变成「原因：把这个原因告诉用户」。
func videoFailureReason(reason string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed + " "
	}
	return "未知，日志里也没有更多线索。 "
}

func forwardVideoFrameManifest(event MessageEvent) string {
	segments := event.Segments
	if event.Quoted != nil {
		segments = append(append([]MessageSegment(nil), segments...), event.Quoted.Segments...)
	}
	type source struct {
		name, messageID string
		frames          int
	}
	order := make([]string, 0, 2)
	sources := map[string]*source{}
	for _, segment := range segments {
		if segment.Type != "image" || segment.Data["source_type"] != "video_frame" || strings.TrimSpace(segment.Data["forward_id"]) == "" {
			continue
		}
		key := strings.Join([]string{segment.Data["forward_id"], segment.Data["source_message_id"], segment.Data["video_index"]}, "\x00")
		if sources[key] == nil {
			order = append(order, key)
			sources[key] = &source{name: strings.TrimSpace(segment.Data["forward_sender_name"]), messageID: strings.TrimSpace(segment.Data["source_message_id"])}
		}
		sources[key].frames++
	}
	if len(order) == 0 {
		return ""
	}
	var lines []string
	for index, key := range order {
		item := sources[key]
		label := fmt.Sprintf("视频节点 %d", index+1)
		if item.name != "" {
			label += "，发送者 " + item.name
		}
		if item.messageID != "" {
			label += "，源消息 " + item.messageID
		}
		lines = append(lines, fmt.Sprintf("%s，已附加 %d 张画面。", label, item.frames))
	}
	return "\n" + strings.Join(lines, "\n") + "\n"
}

func hasVideoSegment(segments []MessageSegment) bool {
	for _, segment := range segments {
		if videoFileSegment(segment) {
			return true
		}
	}
	return false
}

func pluginImageURLs(responses []PluginResponse) []string {
	var out []string
	for _, resp := range responses {
		out = append(out, resp.ImageURLs...)
	}
	return out
}

func withoutMessageImageURLs(imageURLs []string, messages []llm.Message) []string {
	seen := map[string]bool{}
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Type == llm.ContentPartImageURL && strings.TrimSpace(part.ImageURL) != "" {
				seen[part.ImageURL] = true
			}
		}
	}
	filtered := make([]string, 0, len(imageURLs))
	for _, imageURL := range imageURLs {
		if imageURL = strings.TrimSpace(imageURL); imageURL != "" && !seen[imageURL] {
			filtered = append(filtered, imageURL)
		}
	}
	return filtered
}

// resolveOutgoingLocalImages 把消息里的本地图片路径换成桥能访问的共享 URL。
// 视频早有这层转换(prepareResolverVideoDelivery),图片一直漏着:X 图片下载
// 到宿主机临时目录后,绝对路径被直接塞进转发节点,桥运行在容器或另一台机器
// 上时根本读不到——合并转发、暂存、散装三条路挨个失败,重试耗尽后整条事件
// 被丢弃。换不成时保留原路径,桥与宿主同机的部署行为不变。
func (r *Runtime) resolveOutgoingLocalImages(msg OutgoingMessage) OutgoingMessage {
	if len(msg.ImageURLs) == 0 && len(msg.Segments) == 0 {
		return msg
	}
	// 只有走桥的 OneBot v11 需要分享地址。其余通道都由本进程自己读字节上传
	// （Telegram 走 multipart、QQ 官方分片上传、微信和 iMessage 直接读本地文件），
	// 分享地址指向 127.0.0.1，它们下载时走公网客户端、会被 SSRF 防护拒掉，
	// 表情包和本地图片一张都发不出去。
	if !IsOneBotPlatform(msg.Platform) {
		return r.unshareOutgoingMedia(msg)
	}
	// 图片消息段（例如按 QQ 表情包形式发的 sub_type=1）里的本地路径同样要换成分享地址：
	// 接入端多跑在容器里，读不到宿主机上的文件。
	var segments []MessageSegment
	for index, segment := range msg.Segments {
		if segment.Type != "image" {
			continue
		}
		path := localMediaPath(segment.Data["file"])
		if path == "" {
			continue
		}
		sharedURL, ok := r.shareLocalMedia(path)
		if !ok {
			continue
		}
		if segments == nil {
			segments = append([]MessageSegment(nil), msg.Segments...)
		}
		data := cloneSegmentData(segment.Data)
		data["file"] = sharedURL
		delete(data, "cached_file")
		segments[index].Data = data
	}
	if segments != nil {
		msg.Segments = segments
	}
	if len(msg.ImageURLs) == 0 {
		return msg
	}
	resolved := make([]string, 0, len(msg.ImageURLs))
	changed := false
	for _, imageURL := range msg.ImageURLs {
		if path := localMediaPath(imageURL); path != "" {
			if sharedURL, ok := r.shareLocalMedia(path); ok {
				resolved = append(resolved, sharedURL)
				changed = true
				continue
			}
		}
		resolved = append(resolved, imageURL)
	}
	if changed {
		msg.ImageURLs = resolved
	}
	return msg
}

// unshareOutgoingMedia 把消息里已经换成分享地址的媒体还原成本地路径。分享地址
// 可能在知道目标平台前就生成了（例如历史图片、转发素材），它指向 127.0.0.1 这类
// 回环地址，自己读字节上传的通道（QQ 官方等）用公网客户端下载会被 SSRF 防护拒掉。
func (r *Runtime) unshareOutgoingMedia(msg OutgoingMessage) OutgoingMessage {
	r.mu.RLock()
	resolver, _ := r.localMedia.(LocalMediaPathResolver)
	r.mu.RUnlock()
	if resolver == nil {
		return msg
	}
	unshare := func(sources []string) []string {
		var out []string
		for index, source := range sources {
			path, ok := resolver.ResolveSharedPath(source)
			if !ok {
				continue
			}
			if out == nil {
				out = append([]string(nil), sources...)
			}
			out[index] = path
		}
		if out == nil {
			return sources
		}
		return out
	}
	msg.ImageURLs = unshare(msg.ImageURLs)
	msg.VideoURLs = unshare(msg.VideoURLs)
	msg.AudioURLs = unshare(msg.AudioURLs)
	return msg
}

// recordSentMessage 把发出去的消息记进本轮的出站概览。发给桥的图片早已换成分享
// 地址，那个地址十分钟就过期、主机名还是桥视角的（比如 host.docker.internal），
// 原样记下的话，WebUI 事件详情过一会儿就认不回文件也拉不到图，机器人发的表情包
// 全成了「图片不可用」。这里先还原成本地路径再记。
func (r *Runtime) recordSentMessage(ctx context.Context, msg OutgoingMessage) {
	turn := outboundTurnFromContext(ctx)
	if turn == nil {
		return
	}
	msg = r.unshareOutgoingMedia(msg)
	msg.Segments = r.unshareImageSegments(msg.Segments)
	turn.recordSentMessage(msg)
}

// unshareImageSegments 把图片消息段里的分享地址还原成本地路径，换不回的保持原样。
func (r *Runtime) unshareImageSegments(segments []MessageSegment) []MessageSegment {
	r.mu.RLock()
	resolver, _ := r.localMedia.(LocalMediaPathResolver)
	r.mu.RUnlock()
	if resolver == nil {
		return segments
	}
	var out []MessageSegment
	for index, segment := range segments {
		if !strings.EqualFold(strings.TrimSpace(segment.Type), "image") {
			continue
		}
		path, ok := resolver.ResolveSharedPath(segment.Data["file"])
		if !ok {
			continue
		}
		if out == nil {
			out = append([]MessageSegment(nil), segments...)
		}
		data := cloneSegmentData(segment.Data)
		data["file"] = path
		out[index].Data = data
	}
	if out == nil {
		return segments
	}
	return out
}

func (r *Runtime) shareLocalMedia(path string) (string, bool) {
	r.mu.RLock()
	sharer := r.localMedia
	r.mu.RUnlock()
	if sharer == nil {
		return "", false
	}
	return sharer.Share(path, resolverLocalMediaTTL)
}

func resolverVideoUploadNotice(upload resolverVideoUpload) string {
	if upload.SizeMB > 0 {
		return fmt.Sprintf("解析视频 %.1f MB，已改用文件发送，请稍等...", upload.SizeMB)
	}
	return "解析视频已改用文件发送，请稍等..."
}

func resolverPluginResponseVideoURLs(resp PluginResponse, messages []OutgoingMessage) []string {
	out := append([]string(nil), resp.VideoURLs...)
	for _, msg := range messages {
		out = append(out, msg.VideoURLs...)
	}
	return dedupeStrings(out)
}

func (r *Runtime) uploadResolverVideoFile(ctx context.Context, event MessageEvent, upload resolverVideoUpload) error {
	platform, err := r.outboundPlatformForEvent(event)
	if err != nil {
		return err
	}
	if !IsOneBotPlatform(platform) {
		event.Platform = platform
		return r.sendOutgoing(ctx, event, routeOutgoingToEvent(event, OutgoingMessage{VideoURLs: []string{upload.Path}}))
	}
	if r.channel == nil {
		return fmt.Errorf("diana: channel is not configured")
	}
	file := upload.Path
	// 桥可能运行在容器或另一台机器上，宿主机路径对它不可见；能生成共享
	// URL 时优先传 URL，桥端会自行下载后再上传。
	if sharedURL, ok := r.shareLocalMedia(upload.Path); ok {
		file = sharedURL
	}
	params := map[string]any{
		"file": file,
		"name": upload.Name,
	}
	action := "upload_private_file"
	if event.Kind == EventKindGroup {
		groupID, err := strconv.ParseInt(event.GroupID, 10, 64)
		if err != nil {
			return fmt.Errorf("diana: invalid group id %q", event.GroupID)
		}
		action = "upload_group_file"
		params["group_id"] = groupID
	} else {
		userID, err := strconv.ParseInt(event.UserID, 10, 64)
		if err != nil {
			return fmt.Errorf("diana: invalid user id %q", event.UserID)
		}
		params["user_id"] = userID
	}
	if blockedErr := r.blockedGroupSendError(event); blockedErr != nil {
		return blockedErr
	}
	// 群文件和私聊文件不走 send_*_msg，但投递审计、同一轮重跑去重和消息历史要和普通
	// 消息一样记：不记的话 WebUI 的投递记录里看不到这个文件，模型下一轮读历史也不知道
	// 自己已经把文件发出去了。
	fileMsg := routeOutgoingToEvent(event, OutgoingMessage{Segments: []MessageSegment{{
		Type: "file",
		Data: map[string]string{"name": upload.Name},
	}}})
	stepKey, replayedMessageID, alreadyDelivered := r.claimOutboundStep(ctx, resolverUploadFingerprint(action, event, upload))
	if alreadyDelivered {
		outboundTurnFromContext(ctx).recordSentMessageID(replayedMessageID)
		return nil
	}
	turnID := outboundTurnID(ctx)
	r.recordInboundDelivery(turnID, event, OutboundDeliveryGenerated, "", "")
	r.recordInboundDelivery(turnID, event, OutboundDeliverySendAttempted, "", "")
	result, err := r.executeOutboundCall(ctx, event, action, func(callCtx context.Context) (map[string]any, error) {
		return r.callOneBotAPIForEvent(callCtx, event, action, params)
	})
	if err != nil {
		r.recordInboundDelivery(turnID, event, OutboundDeliveryFailed, "", err.Error())
		return err
	}
	messageID := apiMessageID(result)
	r.recordInboundDelivery(turnID, event, OutboundDeliveryAcknowledged, messageID, "")
	r.recordOutboundStep(ctx, stepKey, messageID)
	r.recordSentMessage(ctx, fileMsg)
	outboundTurnFromContext(ctx).recordSentMessageID(messageID)
	if outboundContextRememberEnabled(ctx) {
		r.rememberOutgoingWithMessageIDAndTime(ctx, event, fileMsg, messageID, apiMessageTime(result))
	}
	return nil
}

// resolverUploadFingerprint 是文件上传在出站步骤账本里的指纹：同一轮重跑时同名、同大小
// 的文件已经传过就不再传第二遍。
func resolverUploadFingerprint(action string, event MessageEvent, upload resolverVideoUpload) string {
	size := int64(-1)
	if info, err := os.Stat(upload.Path); err == nil {
		size = info.Size()
	}
	return strings.Join([]string{
		"action=" + action,
		"platform=" + event.Platform,
		"profile=" + event.ProfileID,
		"group=" + event.GroupID,
		"user=" + event.UserID,
		"name=" + upload.Name,
		"size=" + strconv.FormatInt(size, 10),
	}, "\n")
}

func appendHistoryImageSegments(segments []MessageSegment, imageURLs []string) []MessageSegment {
	for _, imageURL := range imageURLs {
		imageURL = strings.TrimSpace(imageURL)
		if imageURL == "" {
			continue
		}
		segments = append(segments, MessageSegment{
			Type: "image",
			Data: map[string]string{"file": imageURL},
		})
	}
	return segments
}

// annotateImageProviderAttempt 给图片接口的失败标上提供商和模型。图片配置档链只留
// 最后一个错误，不标的话运行日志里只剩一句「EOF」，看不出是哪个模型、哪条线路断的。
func annotateImageProviderAttempt(err error, cfg llm.ProviderConfig) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var existing llmProviderAttemptError
	if errors.As(err, &existing) {
		return err
	}
	attempt := llmProviderAttemptError{provider: cfg.Provider, model: cfg.ImageModelWithDefault(), cause: err}
	if attempt.label() == "" {
		return err
	}
	return attempt
}
