// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 切到其他会话时会复制聊天记录工具，附件和 PDF 页缓存由本轮调用共享。
type historyMediaState struct {
	mu          sync.Mutex
	resultParts []llm.ContentPart
}

type historyImageSelector struct {
	MessageID    string
	ImageIndexes []int
	// MediaOnly 是续读时 next_items 带回来的：这条消息的文件正文和语音转写上一页
	// 已经给过，这次只给画面。
	MediaOnly bool
}

type dianaHistoryImagesResult struct {
	Messages string `json:"messages,omitempty"`
	Action   string `json:"action"`
	Total    int    `json:"total"`

	OK         bool                      `json:"ok"`
	Requested  int                       `json:"requested"`
	Loaded     int                       `json:"loaded"`
	FocusCrops int                       `json:"focus_crops,omitempty"`
	Failed     int                       `json:"failed"`
	Media      []dianaHistoryImageStatus `json:"media"`
	Text       []string                  `json:"text,omitempty"`
	Answer     string                    `json:"answer,omitempty"`
	// HasMore/RemainingCount/NextItems 是整张分页：这次装不下的画面一张不丢，
	// 按消息列进 next_items，原样传给 items 就能接着读。
	HasMore        bool                   `json:"has_more,omitempty"`
	RemainingCount int                    `json:"remaining_count,omitempty"`
	NextItems      []historyMediaNextItem `json:"next_items,omitempty"`
	Message        string                 `json:"message"`
}

type historyMediaNextItem struct {
	MessageID    string `json:"message_id"`
	MediaIndexes []int  `json:"media_indexes"`
	MediaOnly    bool   `json:"media_only,omitempty"`
}

type dianaHistoryImageStatus struct {
	MessageID  string `json:"message_id"`
	ImageIndex int    `json:"media_index,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
}

// withImageInput 按这一轮的图片交付方式切换工具的形态。
func (t *dianaChatHistoryTool) withImageInput(currentDescribed bool, mode ImageInputMode) *dianaChatHistoryTool {
	t.currentDescribed = currentDescribed
	t.imageMode = normalizeImageInputMode(mode)
	return t
}

// asksVision 是自动档：带着问题让视觉理解看图作答。
func (t *dianaChatHistoryTool) asksVision() bool {
	return t.currentDescribed && t.imageMode == ImageInputModeAuto
}

// describesOnly 是仅文字描述档：只回描述，不再看图。
func (t *dianaChatHistoryTool) describesOnly() bool {
	return t.currentDescribed && t.imageMode == ImageInputModeText
}

func (t *dianaChatHistoryTool) mediaProperties() map[string]any {
	properties := map[string]any{
		"file_index":    toolIntParam("消息内文件序号，从 1 起：读正文，或配合 media_indexes 指定看哪个 PDF；只转 MD 加预览图用 send 的 files 传 message_id 和 as=markdown", 1, 1000),
		"start_line":    toolIntParam("文件正文续读：从第几行起，按返回的续读说明传", 1, 100000000),
		"media_indexes": map[string]any{"type": "array", "description": "配合 message_id：画面序号，从 1 起，省略为全部；没有图片的 PDF 按页码把这几页当图片看", "items": map[string]any{"type": "integer", "minimum": 1}},

		// 不设条数上限：一次装不下就按整张分页，结果里的 next_items 和这里同形，原样传回即可。
		"items": describedParam("逐条指定画面序号，与批量消息 ID 二选一；续读时保留会话参数，传上次返回的 next_items", map[string]any{
			"type": "array",
			"items": toolObjectSchema([]string{"message_id"}, map[string]any{
				"message_id":    toolStringParam("消息 ID"),
				"media_indexes": map[string]any{"type": "array", "description": "画面序号，从 1 起，省略为全部", "items": map[string]any{"type": "integer", "minimum": 1}},
				"media_only":    toolBoolParam("续读时原样传回：这条消息的文件正文和转写已经给过"),
			}),
		}),
		"detail": toolEnumParam("细节档位，认小字用 high", "auto", "low", "high"),
	}
	if t.asksVision() {
		properties["question"] = toolStringParam("要看哪里、问什么，只问画面本身（谁、什么字、什么状态），群聊里在聊什么不用它解读；省略则返回完整描述")
	}
	return properties
}

// 先用发起人的身份校验，再切换到消息所在的会话。不能用目标私聊的对方充当请求人。
func (t *dianaChatHistoryTool) mediaScope(ctx context.Context, input map[string]any) (MessageEvent, bool, error) {
	profile := strings.TrimSpace(configToolString(input, "profile_id"))
	group := strings.TrimSpace(configToolString(input, "group_id"))
	user := strings.TrimSpace(configToolString(input, "private_chat_user_id"))
	if group != "" && user != "" {
		return MessageEvent{}, false, fmt.Errorf("group_id 和 private_chat_user_id 只能传一个")
	}
	if profile != "" && profile != strings.TrimSpace(t.event.ProfileID) {
		if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
			return MessageEvent{}, false, fmt.Errorf("读其他机器人的会话只有机器人主人能用")
		}
		target, err := t.ownedHistoryTarget(ctx, input)
		return target.event, true, err
	}
	var scoped *dianaChatHistoryTool
	var err error
	switch {
	case user != "":
		scoped, _, err = t.privateChatScoped(ctx, input)
	case group != "":
		scoped, err = t.groupHistoryScoped(ctx, input)
	default:
		return t.event, profile != "" || configToolString(input, "scope") == "current", nil
	}
	if err != nil {
		return MessageEvent{}, false, err
	}
	if scoped == t {
		return t.event, true, nil
	}
	// 切会话时不携带原消息的图片、引用和语义来源。
	e := scoped.event
	return MessageEvent{ProfileID: e.ProfileID, ContextNamespace: e.ContextNamespace, Platform: e.Platform, SelfID: e.SelfID, Kind: e.Kind, GroupID: e.GroupID, UserID: e.UserID}, true, nil
}

func historyMediaOptions(input map[string]any) bool {
	for _, key := range []string{"items", "media_indexes", "file_index", "start_line", "detail", "question"} {
		if input[key] != nil {
			return true
		}
	}
	return false
}

func (t *dianaChatHistoryTool) readMedia(ctx context.Context, input map[string]any) (string, error) {
	for _, key := range []string{"file_index", "start_line"} {
		if value, exists := input[key]; exists && value != nil {
			if n, err := groupToolInteger(value); err != nil || n <= 0 {
				return "", fmt.Errorf("%s 不是有效的正整数", key)
			}
		}
	}
	scope, pinned, err := t.mediaScope(ctx, input)
	if err != nil {
		return "", err
	}
	selectors, err := historyImageSelectors(input, scope, t.currentDescribed)
	if err != nil {
		return "", err
	}
	if (input["file_index"] != nil || input["start_line"] != nil) && len(selectors) != 1 {
		return "", fmt.Errorf("file_index、start_line 每次只指定一条消息，再用 file_index 选择文件")
	}
	detail := normalizeHistoryImageDetail(configToolString(input, "detail"))
	result := dianaHistoryImagesResult{Action: "ids", Total: len(selectors), Media: make([]dianaHistoryImageStatus, 0)}
	var loaded []historyLoadedImage
	// deferred 是这一页装不下、没有下载的画面，原样列进 next_items。
	var deferred []historyLoadedImage
	var files []historyFileSource
	budget := agent.ToolOutputBudget(ctx)
	if budget <= 0 {
		budget = agent.ToolOutputMaxChars
	}
	// 画面作为附件交给模型时和文字共用一个单次上限：上限按满篇中文折成 token，每张图
	// 按请求预算的口径估 token（high 档 8192），下载前先按档位估，装不下的就不下载。
	tokenLimit := llm.EstimateTextTokens(strings.Repeat("中", budget))
	countImages := !t.describesOnly()
	attachedTokens := int64(0)
	estimate := historyImageTokenCost([]llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: "estimate", Detail: detail}})

	var foundEvents []MessageEvent
	var missing []string
	direct := !historyMediaOptions(input)
	originalCount := len(selectors)
	followed := make(map[string]bool, len(selectors))
	for _, selector := range selectors {
		followed[selector.MessageID] = true
	}
	for position := 0; position < len(selectors); position++ {
		selector := selectors[position]
		source, found, persistState := t.findMediaSource(ctx, scope, selector.MessageID, pinned)
		if !found {
			missing = append(missing, selector.MessageID)
			reason := "当前会话和你能读的其他群、私聊里都找不到这条消息（同一个编号落在多个会话里时也无法确定是哪条）。其他机器人的消息请带 profile_id 和 group_id 或 private_chat_user_id"
			if pinned {
				reason = "指定会话里找不到这条消息，请核对机器人、会话和消息 ID"
			}
			result.Requested++
			result.Failed++
			result.Media = append(result.Media, dianaHistoryImageStatus{
				MessageID: selector.MessageID,
				Status:    "failed",
				Error:     reason,
			})
			continue
		}
		if direct && position < originalCount {
			foundEvents = append(foundEvents, source)
		}
		original := source
		source = cloneHistoricalImageEvent(source)
		// 仅按消息 ID 读取视频时才下载并抽帧。
		if hasVideoSegment(source.Segments) || (source.Quoted != nil && hasVideoSegment(source.Quoted.Segments)) {
			source = t.runtime.prepareRequestedVideoFrames(ctx, source)
		}
		textSegments := append([]MessageSegment(nil), source.Segments...)
		if source.Quoted != nil {
			textSegments = append(textSegments, source.Quoted.Segments...)
		}
		if !selector.MediaOnly {
			result.Text = append(result.Text, historicalAudioDescriptions(textSegments)...)
			files = append(files, historyFileSources(selector.MessageID, source)...)
		}
		images := historicalToolImageRefs(source)
		if len(images) == 0 && len(selector.ImageIndexes) > 0 {
			// 没有图片、指定了序号：消息里的 PDF 按页码当画面看。
			session, isPDF, err := t.openMessagePDF(ctx, scope, selector.MessageID, source, intFromAny(input["file_index"]))
			if isPDF {
				if err != nil {
					result.Requested++
					result.Failed++
					result.Media = append(result.Media, dianaHistoryImageStatus{MessageID: selector.MessageID, Status: "failed", Error: "PDF 打不开：" + err.Error()})
					continue
				}
				pages := session.PageCount()
				for _, page := range selector.ImageIndexes {
					if page < 1 || page > pages {
						result.Requested++
						result.Failed++
						result.Media = append(result.Media, dianaHistoryImageStatus{MessageID: selector.MessageID, ImageIndex: page, MediaType: "pdf_page", Status: "failed", Error: fmt.Sprintf("PDF 共 %d 页，没有这一页", pages)})
						continue
					}
					if countImages && (len(deferred) > 0 || (len(loaded) > 0 && attachedTokens+estimate > tokenLimit)) {
						deferred = append(deferred, historyLoadedImage{messageID: selector.MessageID, index: page, mediaPos: -1})
						continue
					}
					result.Requested++
					jpeg, err := session.RenderJPEG(ctx, page-1)
					if err != nil {
						result.Failed++
						result.Media = append(result.Media, dianaHistoryImageStatus{MessageID: selector.MessageID, ImageIndex: page, MediaType: "pdf_page", Status: "failed", Error: "这一页渲染失败：" + err.Error()})
						continue
					}
					imageURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)
					imageParts := highDetailImageParts(imageURL, detail)
					if countImages {
						attachedTokens += historyImageTokenCost(imageParts)
					}
					loaded = append(loaded, historyLoadedImage{messageID: selector.MessageID, index: page, segment: MessageSegment{Type: "image", Data: map[string]string{"url": imageURL}}, parts: imageParts, mediaPos: len(result.Media)})
					result.Media = append(result.Media, dianaHistoryImageStatus{MessageID: selector.MessageID, ImageIndex: page, MediaType: "pdf_page", Status: "loaded"})
				}
				_ = session.Close()
				continue
			}
		}
		if len(images) == 0 && len(historicalNonImageMediaDescriptions(textSegments)) == 0 {
			// 「发张图，接着问这是什么」那句文字本身不带图，图在它问的那条媒体消息里。
			// 模型拿这句话的 ID 来取图时，顺着找过去，而不是报没有图。
			if sources := unfollowedSemanticSources(source, followed); len(sources) > 0 {
				for _, sourceID := range sources {
					selectors = append(selectors, historyImageSelector{MessageID: sourceID})
				}
				continue
			}
			if direct && telegramOversizedMediaReason(source) == "" && !hasVideoSegment(source.Segments) {
				continue
			}
			result.Requested++
			result.Failed++
			result.Media = append(result.Media, dianaHistoryImageStatus{
				MessageID: selector.MessageID,
				Status:    "failed",
				Error:     firstNonEmpty(telegramOversizedMediaReason(source), "消息中没有原始图片或按需提取的视频关键帧"),
			})
			continue
		}
		indexes, invalid := selectedHistoryImageIndexes(len(images), selector.ImageIndexes)
		for _, index := range invalid {
			result.Requested++
			result.Failed++
			result.Media = append(result.Media, dianaHistoryImageStatus{
				MessageID:  selector.MessageID,
				ImageIndex: index,
				Status:     "failed",
				Error:      "图片序号不存在",
			})
		}
		for _, index := range indexes {
			if countImages && (len(deferred) > 0 || (len(loaded) > 0 && attachedTokens+estimate > tokenLimit)) {
				deferred = append(deferred, historyLoadedImage{messageID: selector.MessageID, index: index, mediaPos: -1})
				continue
			}
			result.Requested++
			ref := images[index-1]
			segment := ref.segment
			mediaType := historicalToolImageMediaType(segment)
			if strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
				result.Failed++
				result.Media = append(result.Media, dianaHistoryImageStatus{
					MessageID:  selector.MessageID,
					ImageIndex: index,
					MediaType:  mediaType,
					Status:     "failed",
					Error:      "原始图片已失效或无法恢复",
				})
				continue
			}
			segment = t.runtime.prepareHistoricalImageSegment(ctx, source, ref)
			setHistoricalStillImageSegment(&source, ref, segment)
			if strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
				result.Failed++
				result.Media = append(result.Media, dianaHistoryImageStatus{
					MessageID:  selector.MessageID,
					ImageIndex: index,
					MediaType:  mediaType,
					Status:     "failed",
					Error:      "原始图片已失效或无法恢复",
				})
				continue
			}
			imageSources := availableImageURLs([]MessageSegment{segment})
			ready, complete := loadLLMImageURLs(ctx, imageSources)
			if !complete || len(ready) == 0 {
				result.Failed++
				result.Media = append(result.Media, dianaHistoryImageStatus{
					MessageID:  selector.MessageID,
					ImageIndex: index,
					MediaType:  mediaType,
					Status:     "failed",
					Error:      "原始图片读取或编码失败",
				})
				continue
			}
			imageParts := make([]llm.ContentPart, 0, len(ready))
			if len(ready) == 1 {
				imageParts = highDetailImageParts(ready[0], detail)
			} else {
				for _, imageURL := range ready {
					imageParts = append(imageParts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: detail})
				}
			}
			if countImages {
				attachedTokens += historyImageTokenCost(imageParts)
			}
			loaded = append(loaded, historyLoadedImage{messageID: selector.MessageID, index: index, segment: segment, parts: imageParts, mediaPos: len(result.Media)})
			result.Media = append(result.Media, dianaHistoryImageStatus{
				MessageID:  selector.MessageID,
				ImageIndex: index,
				MediaType:  mediaType,
				Status:     "loaded",
			})
		}
		if persistState && historicalImageStateChanged(original, source) {
			t.runtime.updateHistoricalImageState(source)
		}
		t.runtime.enqueueHistoryImageDescriptionsNow(source)
	}

	if direct && len(foundEvents) > 0 {
		ids := t.idsResult(ctx, foundEvents, missing)
		ids.GroupID = scope.GroupID
		if len(loaded) == 0 && len(files) == 0 && len(result.Text) == 0 && result.Failed == len(missing) {
			return t.marshalResult(ctx, ids)
		}
		ids.currentGroupID = t.event.GroupID
		result.Messages = chatHistoryLines(ids.Items, ids)
		ctx = agent.WithToolOutputBudget(ctx, max(1, budget-utf8.RuneCountInString(result.Messages)))
	}
	result.Text = append(result.Text, t.historyFileTexts(ctx, scope, files, input)...)
	if len(loaded) == 0 && len(deferred) == 0 && len(result.Text) == 0 {
		return "", fmt.Errorf("历史媒体读取失败：请求的媒体均不可用（%s）", historyImageFailureSummary(result.Media))
	}
	result, kept := t.historyMediaPage(ctx, result, loaded, deferred, budget, tokenLimit)
	var parts []llm.ContentPart
	if !t.describesOnly() {
		for _, item := range kept {
			parts = append(parts, item.parts...)
		}
	}
	if t.asksVision() && len(parts) > 0 {
		answer, err := t.runtime.askImages(ctx, t.event, parts, configToolString(input, "question"))
		if err != nil {
			return "", fmt.Errorf("历史媒体看图失败：%w", err)
		}
		result.Answer = answer
		result.Message = historyMediaVisionAnswerMessage(result.Loaded) + historyMediaFailedNotice(result) + historyMediaRemainingNotice(result)
		parts = nil
	}
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	t.setResultParts(parts)
	return string(body), nil
}

// historyMediaPage 照 Pi 的做法把读到的画面装进单次结果上限：从前往后按整张收，
// 收下一张会让结果超出上限就停，剩下的连同没下载的 deferred 按消息列进 next_items，
// 不缩短描述、不丢图；至少收一张，免得一张大图或大描述永远读不出来。附件画面按
// historyImageTokenCost 计入 tokenLimit，结果 JSON 同时不超过 budget 字。
//
// 以前一次最多 8 张，第 9 张起标成 skipped 计入失败，模型常把没看到的当成读不出来。
func (t *dianaChatHistoryTool) historyMediaPage(ctx context.Context, base dianaHistoryImagesResult, loaded, deferred []historyLoadedImage, budget int, tokenLimit int64) (dianaHistoryImagesResult, []historyLoadedImage) {
	var mode *imageTextMode
	if t.describesOnly() {
		mode = imageTextModeFromContext(ctx)
	}
	all := append(append([]historyLoadedImage(nil), loaded...), deferred...)
	descriptions := make([]string, 0, len(loaded))
	best := t.historyMediaRender(base, all, 0, nil)
	kept := 0
	imageTokens := int64(0)
	for keep := 1; keep <= len(loaded); keep++ {
		item := loaded[keep-1]
		if t.describesOnly() {
			description := ""
			if mode != nil {
				description = mode.segmentDescription(ctx, item.segment)
			}
			if description == "" {
				description = "（未能识别出这张图的内容，不要猜它画了什么）"
			}
			descriptions = append(descriptions, fmt.Sprintf("message_id=%s 第%d张：%s", item.messageID, item.index, description))
		} else {
			imageTokens += historyImageTokenCost(item.parts)
		}
		page := t.historyMediaRender(base, all, keep, descriptions)
		if keep > 1 {
			body, err := json.Marshal(page)
			if err == nil && (utf8.RuneCount(body) > budget || llm.EstimateTextTokens(string(body))+imageTokens > tokenLimit) {
				break
			}
		}
		best, kept = page, keep
	}
	return best, loaded[:kept]
}

// historyImageTokenCost 是这些附件在请求预算里占的 token，和编排请求时同一个估算。
func historyImageTokenCost(parts []llm.ContentPart) int64 {
	return llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser, Parts: parts}) - llm.EstimateMessageTokens(llm.Message{Role: llm.RoleUser})
}

// historyMediaRender 填好只交回 loaded[:keep] 时的计数、画面状态、续读参数和说明。
func (t *dianaChatHistoryTool) historyMediaRender(base dianaHistoryImagesResult, loaded []historyLoadedImage, keep int, descriptions []string) dianaHistoryImagesResult {
	page := base
	page.OK = true
	dropped := make(map[int]bool, len(loaded)-keep)
	for _, item := range loaded[keep:] {
		// 没下载的画面（mediaPos<0）本来就不在 media 里。
		if item.mediaPos >= 0 {
			dropped[item.mediaPos] = true
		}
	}
	page.Media = make([]dianaHistoryImageStatus, 0, len(base.Media)-len(dropped))
	for position, status := range base.Media {
		if !dropped[position] {
			page.Media = append(page.Media, status)
		}
	}
	page.Loaded = keep
	page.FocusCrops = 0
	for _, item := range loaded[:keep] {
		page.FocusCrops += max(0, len(item.parts)-1)
	}
	page.Text = append(append([]string(nil), base.Text...), descriptions...)
	page.RemainingCount = len(loaded) - keep
	page.HasMore = page.RemainingCount > 0
	page.NextItems = nil
	positions := make(map[string]int)
	for _, item := range loaded[keep:] {
		position, found := positions[item.messageID]
		if !found {
			position = len(page.NextItems)
			positions[item.messageID] = position
			// 这条消息的文件正文和转写已经在这一页给过，续读只要画面。
			page.NextItems = append(page.NextItems, historyMediaNextItem{MessageID: item.messageID, MediaOnly: true})
		}
		page.NextItems[position].MediaIndexes = append(page.NextItems[position].MediaIndexes, item.index)
	}
	if t.describesOnly() && keep > 0 {
		page.FocusCrops = 0
		page.Message = fmt.Sprintf("已取得 %d 张历史图片或视频关键帧的文字描述，在 text 里；描述由视觉模型写成，可能有误。", keep)
	} else {
		page.Message = fmt.Sprintf("已读取 %d 张历史图片或视频关键帧和 %d 条文件/语音文字信息。", keep, len(base.Text))
		if keep > 0 {
			page.Message += " 真实画面已附加到本次工具观察，请逐张查看后再回答；不要把摘要当成真实画面细节。"
		}
		if page.FocusCrops > 0 {
			page.Message += fmt.Sprintf(" 为了保留小人像和小字细节，已另附加 %d 张原图局部裁剪。", page.FocusCrops)
		}
	}
	page.Message += historyMediaFailedNotice(page) + historyMediaRemainingNotice(page)
	return page
}

func historyMediaFailedNotice(result dianaHistoryImagesResult) string {
	if result.Failed == 0 {
		return ""
	}
	return fmt.Sprintf(" 另有 %d 张读取失败，禁止推测其内容。", result.Failed)
}

func historyMediaRemainingNotice(result dianaHistoryImagesResult) string {
	if !result.HasMore {
		return ""
	}
	return fmt.Sprintf(" 单次结果上限 %d 字，本次按整张交回 %d 张，另有 %d 张没装下（不是读取失败）：保留会话参数，把 next_items 原样传给 items 接着读；没读完之前不要说看过了全部。", agent.ToolOutputMaxChars, result.Loaded, result.RemainingCount)
}

type historyFileSource struct {
	messageID string
	groupID   string
	index     int
	segment   MessageSegment
}

func historyFileSources(messageID string, event MessageEvent) []historyFileSource {
	var files []historyFileSource
	add := func(groupID string, segments []MessageSegment) {
		for _, segment := range segments {
			if segment.Type == "file" {
				files = append(files, historyFileSource{messageID: messageID, groupID: groupID, index: len(files) + 1, segment: segment})
			}
		}
	}
	add(event.GroupID, event.Segments)
	if event.Quoted != nil {
		add(firstNonEmpty(event.Quoted.GroupID, event.GroupID), event.Quoted.Segments)
	}
	return files
}

func historyFileSummaries(files []historyFileSource) []string {
	lines := make([]string, 0, len(files))
	for _, file := range files {
		lines = append(lines, fmt.Sprintf("message_id=%s %s", file.messageID, historicalFileDescription(file.index, file.segment, true)))
	}
	return lines
}

// 默认只读消息已有的文件摘要。只有明确指定文件或行，才交给解析插件。
func (t *dianaChatHistoryTool) historyFileTexts(ctx context.Context, scope MessageEvent, files []historyFileSource, option map[string]any) []string {
	if len(files) == 0 {
		return nil
	}
	// file_index 配 media_indexes 是看 PDF 的页，画面已经附上，不再给「正文尚未解析」的摘要。
	if option["file_index"] != nil && option["media_indexes"] != nil && option["start_line"] == nil {
		return nil
	}
	if option["file_index"] == nil && option["start_line"] == nil {
		return historyFileSummaries(files)
	}
	index := max(1, intFromAny(option["file_index"]))
	if index > len(files) {
		return []string{fmt.Sprintf("没有找到文件序号 %d", index)}
	}
	file := files[index-1]
	plugin, settings, enabled := t.runtime.pluginWithSettingsForEvent(fileParserPluginID, scope)
	parser, _ := plugin.(*FileParserPlugin)
	if !enabled || parser == nil {
		return historyFileSummaries(files[index-1 : index])
	}
	found := collectFileRefs(PluginRequest{Event: MessageEvent{ProfileID: scope.ProfileID, Platform: scope.Platform, GroupID: file.groupID, Segments: []MessageSegment{file.segment}}})
	if len(found) != 1 {
		return historyFileSummaries(files[index-1 : index])
	}
	ref := found[0]
	ref.MessageID, ref.FileIndex = file.messageID, file.index
	maxBytes := settings.Bytes(fileParserSettingMaxFileBytes, parser.maxBytes)
	channel, _, err := t.runtime.outboundChannelForEvent(scope)
	if err != nil {
		channel = nil
	}
	budget := max(1, toolResultBudget(ctx)-historyFileResultReserve)
	result := parser.parseRefLines(ctx, channel, ref, maxBytes, max(1, intFromAny(option["start_line"])), budget)
	body := result.Context
	return []string{strings.TrimSpace(fileContentNotice), fmt.Sprintf("message_id=%s 文件%d\n%s", file.messageID, file.index, body)}
}

// historyFileResultReserve 是读文件时给说明行、续读提示和其他结果字段留的字数。
const historyFileResultReserve = 2_000

type historyLoadedImage struct {
	messageID string
	index     int
	segment   MessageSegment
	// parts 是这张图交给模型的附件（high 档可能另带局部裁剪），mediaPos 是它在
	// 结果 media 里的位置，分页时整张一起留下或一起挪到下一页。
	parts    []llm.ContentPart
	mediaPos int
}

// unfollowedSemanticSources 取出这条消息指向、还没读过的来源消息，并记成已读，
// 免得两条消息互相指着绕圈。
func unfollowedSemanticSources(event MessageEvent, followed map[string]bool) []string {
	var sources []string
	for _, sourceID := range eventSemanticSourceMessageIDs(event) {
		sourceID = strings.TrimSpace(sourceID)
		if sourceID == "" || followed[sourceID] {
			continue
		}
		followed[sourceID] = true
		sources = append(sources, sourceID)
	}
	return sources
}

func (t *dianaChatHistoryTool) findSourceEvent(ctx context.Context, messageID string) (MessageEvent, bool, bool) {
	return t.findMediaSource(ctx, t.event, messageID, false)
}

func (t *dianaChatHistoryTool) findMediaSource(ctx context.Context, scope MessageEvent, messageID string, pinned bool) (MessageEvent, bool, bool) {
	messageID = strings.TrimSpace(messageID)
	stored, storedFound := t.runtime.findSemanticReferenceEvent(ctx, scope, messageID)
	if pinned && (scope.ProfileID != t.event.ProfileID || sessionKey(scope) != sessionKey(t.event)) {
		return stored, storedFound, false
	}
	if t.event.Quoted != nil && strings.TrimSpace(t.event.Quoted.MessageID) == messageID {
		quoted := t.event.Quoted
		source := MessageEvent{
			Platform:         t.event.Platform,
			ProfileID:        t.event.ProfileID,
			ContextNamespace: t.event.ContextNamespace,
			Kind:             t.event.Kind,
			GroupID:          firstNonEmpty(quoted.GroupID, t.event.GroupID),
			UserID:           firstNonEmpty(quoted.UserID, t.event.UserID),
			MessageID:        quoted.MessageID,
			RawMessage:       quoted.RawMessage,
			Segments:         quoted.Segments,
			SenderName:       quoted.SenderName,
		}
		// The quote carried by this turn is the freshest OneBot payload. Merge it
		// with the persisted copy so a stable local cache remains the first fallback.
		if historicalEventHasCurrentImagePayload(source) {
			fresh := eventWithFreshHistoricalImagePayload(source)
			if storedFound {
				return mergeFreshHistoricalImagePayload(stored, fresh), true, true
			}
			return fresh, true, false
		}
	}
	if storedFound {
		return stored, true, true
	}
	// 当前这条的图在提示词里只有描述，模型回头要看原图时它可能还没进历史。
	if t.currentDescribed && strings.TrimSpace(t.event.MessageID) == messageID {
		return cloneHistoricalImageEvent(t.event), true, false
	}
	if pinned {
		return MessageEvent{}, false, false
	}
	// scope=all 检索到的别的群或私聊里的消息：可见性和 around 同一口径。不回写状态，
	// 免得把那边的媒体状态记到当前会话。
	if source, found := t.runtime.findMessageOutsideSession(ctx, t.event, messageID); found {
		return source, true, false
	}
	return MessageEvent{}, false, false
}

func mergeFreshHistoricalImagePayload(stored, fresh MessageEvent) MessageEvent {
	merged := cloneHistoricalImageEvent(stored)
	storedRefs := historicalToolImageRefs(merged)
	for imageIndex, freshRef := range historicalToolImageRefs(fresh) {
		freshSegment := freshRef.segment
		if imageIndex >= len(storedRefs) {
			merged.Segments = append(merged.Segments, freshSegment)
			continue
		}
		storedRef := storedRefs[imageIndex]
		data := cloneSegmentData(storedRef.segment.Data)
		stableCachedFile := normalizedLocalImagePath(data["cached_file"])
		stableHash := strings.ToLower(strings.TrimSpace(data[imageContentSHA256Key]))
		for index := 1; index <= 8; index++ {
			delete(data, fmt.Sprintf("%s%d", imageResolvedSourceKey, index))
		}
		for key, value := range freshSegment.Data {
			data[key] = value
		}
		if stableCachedFile != "" {
			data["cached_file"] = stableCachedFile
		}
		if validSHA256(stableHash) {
			data[imageContentSHA256Key] = stableHash
		}
		delete(data, imageUnavailableKey)
		delete(data, imageSourceFailedKey)
		storedRef.segment.Data = data
		setHistoricalStillImageSegment(&merged, storedRef, storedRef.segment)
	}
	return merged
}

func eventWithFreshHistoricalImagePayload(event MessageEvent) MessageEvent {
	event = cloneHistoricalImageEvent(event)
	for index, segment := range event.Segments {
		if !historyDescribableImageSegment(segment) || (firstImageSource(segment) == "" && strings.TrimSpace(segment.Data["file"]) == "") {
			continue
		}
		data := cloneSegmentData(segment.Data)
		delete(data, imageUnavailableKey)
		delete(data, imageSourceFailedKey)
		event.Segments[index].Data = data
	}
	return event
}

func historicalEventHasCurrentImagePayload(event MessageEvent) bool {
	for _, ref := range historicalToolImageRefs(event) {
		if firstImageSource(ref.segment) != "" || strings.TrimSpace(ref.segment.Data["file"]) != "" {
			return true
		}
	}
	return false
}

func historyImageFailureSummary(statuses []dianaHistoryImageStatus) string {
	parts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		label := "message_id=" + status.MessageID
		if status.ImageIndex > 0 {
			label += fmt.Sprintf(" media_index=%d", status.ImageIndex)
		}
		parts = append(parts, label+": "+firstNonEmpty(status.Error, "读取失败"))
	}
	if len(parts) == 0 {
		return "没有可读取的图片"
	}
	return strings.Join(parts, "；")
}

func (t *dianaChatHistoryTool) ToolResultParts(string) []llm.ContentPart {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]llm.ContentPart(nil), t.resultParts...)
}

func (t *dianaChatHistoryTool) setResultParts(parts []llm.ContentPart) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resultParts = append([]llm.ContentPart(nil), parts...)
}

func historyImageSelectors(input map[string]any, event MessageEvent, includeCurrent bool) ([]historyImageSelector, error) {
	var selectors []historyImageSelector
	if rawItems, ok := input["items"]; ok {
		items, ok := rawItems.([]any)
		if !ok {
			return nil, fmt.Errorf("items 必须是数组")
		}
		for _, rawItem := range items {
			item, ok := rawItem.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("items 中每一项都必须是对象")
			}
			messageID := strings.TrimSpace(configToolString(item, "message_id"))
			if messageID == "" {
				return nil, fmt.Errorf("items 中的 message_id 不能为空")
			}
			indexes, err := positiveIntegerList(item["media_indexes"])
			if err != nil {
				return nil, fmt.Errorf("message_id=%s 的 media_indexes: %w", messageID, err)
			}
			mediaOnly, _ := item["media_only"].(bool)
			selectors = append(selectors, historyImageSelector{MessageID: messageID, ImageIndexes: indexes, MediaOnly: mediaOnly})
		}
	}
	if len(selectors) == 0 {
		for _, messageID := range stringListFromAny(input["ids"]) {
			selectors = append(selectors, historyImageSelector{MessageID: messageID})
		}
		if messageID := strings.TrimSpace(configToolString(input, "message_id")); messageID != "" {
			indexes, err := positiveIntegerList(input["media_indexes"])
			if err != nil {
				return nil, fmt.Errorf("media_indexes: %w", err)
			}
			selectors = append(selectors, historyImageSelector{MessageID: messageID, ImageIndexes: indexes})
		}
	}
	if len(selectors) == 0 {
		if includeCurrent && hasImageSegment(event.Segments) {
			selectors = append(selectors, historyImageSelector{MessageID: event.MessageID})
		}
		for _, messageID := range eventSemanticSourceMessageIDs(event) {
			selectors = append(selectors, historyImageSelector{MessageID: messageID})
		}
		if event.Quoted != nil && strings.TrimSpace(event.Quoted.MessageID) != "" {
			selectors = append(selectors, historyImageSelector{MessageID: event.Quoted.MessageID})
		}
	}
	selectors = mergeHistoryImageSelectors(selectors)
	if len(selectors) == 0 {
		return nil, fmt.Errorf("需要 message_id、ids 或 items；当前消息也没有可用引用")
	}
	return selectors, nil
}

func mergeHistoryImageSelectors(selectors []historyImageSelector) []historyImageSelector {
	positions := make(map[string]int)
	out := make([]historyImageSelector, 0, len(selectors))
	for _, selector := range selectors {
		selector.MessageID = strings.TrimSpace(selector.MessageID)
		if selector.MessageID == "" {
			continue
		}
		position, found := positions[selector.MessageID]
		if !found {
			positions[selector.MessageID] = len(out)
			out = append(out, selector)
			continue
		}
		if len(out[position].ImageIndexes) == 0 || len(selector.ImageIndexes) == 0 {
			out[position].ImageIndexes = nil
			continue
		}
		out[position].ImageIndexes = uniqueSortedPositiveIntegers(append(out[position].ImageIndexes, selector.ImageIndexes...))
	}
	return out
}

func stringListFromAny(value any) []string {
	var out []string
	switch items := value.(type) {
	case []any:
		for _, item := range items {
			if text := strings.TrimSpace(stringFromAny(item)); text != "" {
				out = append(out, text)
			}
		}
	case []string:
		for _, item := range items {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
	case string:
		if items = strings.TrimSpace(items); items != "" {
			out = append(out, items)
		}
	}
	return uniqueNonEmptyStrings(out...)
}

func positiveIntegerList(value any) ([]int, error) {
	if value == nil {
		return nil, nil
	}
	var raw []any
	switch items := value.(type) {
	case []any:
		raw = items
	case []int:
		for _, item := range items {
			raw = append(raw, item)
		}
	default:
		raw = []any{value}
	}
	values := make([]int, 0, len(raw))
	for _, item := range raw {
		value := intFromAny(item)
		if value <= 0 {
			return nil, fmt.Errorf("必须使用从 1 开始的正整数序号")
		}
		values = append(values, value)
	}
	return uniqueSortedPositiveIntegers(values), nil
}

func uniqueSortedPositiveIntegers(values []int) []int {
	seen := make(map[int]bool, len(values))
	out := make([]int, 0, len(values))
	for _, value := range values {
		if value <= 0 || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Ints(out)
	return out
}

func selectedHistoryImageIndexes(count int, requested []int) (selected, invalid []int) {
	if len(requested) == 0 {
		selected = make([]int, count)
		for index := range selected {
			selected[index] = index + 1
		}
		return selected, nil
	}
	for _, index := range requested {
		if index > count {
			invalid = append(invalid, index)
			continue
		}
		selected = append(selected, index)
	}
	return selected, invalid
}

func historicalStillImageSegments(event MessageEvent) []MessageSegment {
	refs := historicalStillImageRefs(event)
	segments := make([]MessageSegment, 0, len(refs))
	for _, ref := range refs {
		segments = append(segments, ref.segment)
	}
	return segments
}

func cloneHistoricalImageEvent(event MessageEvent) MessageEvent {
	event.Segments = cloneMessageSegments(event.Segments)
	if event.Quoted != nil {
		quoted := *event.Quoted
		quoted.Segments = cloneMessageSegments(quoted.Segments)
		event.Quoted = &quoted
	}
	return event
}

func cloneMessageSegments(segments []MessageSegment) []MessageSegment {
	out := make([]MessageSegment, len(segments))
	for index, segment := range segments {
		out[index] = MessageSegment{Type: segment.Type, Data: cloneSegmentData(segment.Data)}
	}
	return out
}

type historicalStillImageRef struct {
	segment      MessageSegment
	segmentIndex int
	quoted       bool
}

func historicalStillImageRefs(event MessageEvent) []historicalStillImageRef {
	return historicalImageRefsMatching(event, recallStillImageSegment)
}

func historicalToolImageRefs(event MessageEvent) []historicalStillImageRef {
	return historicalImageRefsMatching(event, historyDescribableImageSegment)
}

func historicalImageRefsMatching(event MessageEvent, matches func(MessageSegment) bool) []historicalStillImageRef {
	var refs []historicalStillImageRef
	appendImages := func(items []MessageSegment, quoted bool) {
		for segmentIndex, segment := range items {
			if matches(segment) {
				refs = append(refs, historicalStillImageRef{segment: segment, segmentIndex: segmentIndex, quoted: quoted})
			}
		}
	}
	appendImages(event.Segments, false)
	if event.Quoted != nil {
		appendImages(event.Quoted.Segments, true)
	}
	return refs
}

func historicalToolImageMediaType(segment MessageSegment) string {
	if strings.EqualFold(strings.TrimSpace(segment.Data["source_type"]), "video_frame") {
		return "video_frame"
	}
	return "image"
}

func (r *Runtime) prepareHistoricalImageSegment(ctx context.Context, event MessageEvent, ref historicalStillImageRef) MessageSegment {
	item := event
	if ref.quoted && event.Quoted != nil {
		item.GroupID = firstNonEmpty(event.Quoted.GroupID, event.GroupID)
		item.UserID = firstNonEmpty(event.Quoted.UserID, event.UserID)
		item.MessageID = event.Quoted.MessageID
	}
	item.Segments = []MessageSegment{ref.segment}
	item.Quoted = nil
	prepared := r.prepareHistoricalImageSegments(ctx, item, item.Segments)
	if len(prepared) != 1 {
		return ref.segment
	}
	return prepared[0]
}

func setHistoricalStillImageSegment(event *MessageEvent, ref historicalStillImageRef, segment MessageSegment) {
	if event == nil {
		return
	}
	if ref.quoted {
		if event.Quoted != nil && ref.segmentIndex >= 0 && ref.segmentIndex < len(event.Quoted.Segments) {
			event.Quoted.Segments[ref.segmentIndex] = segment
		}
		return
	}
	if ref.segmentIndex >= 0 && ref.segmentIndex < len(event.Segments) {
		event.Segments[ref.segmentIndex] = segment
	}
}

func normalizeHistoryImageDetail(detail string) string {
	switch strings.ToLower(strings.TrimSpace(detail)) {
	case "low", "high":
		return strings.ToLower(strings.TrimSpace(detail))
	default:
		return "auto"
	}
}

// historyMediaVisionAnswerMessage 提醒模型 answer 只是帮它看懂图：群友都看过原图，
// 照着 answer 复述画面、再给玩笑话下结论，回复就成了看图报告。
func historyMediaVisionAnswerMessage(loaded int) string {
	return fmt.Sprintf("视觉模型看了 %d 张历史图片或视频关键帧，回答在 answer 里，只是帮你看懂图，也可能看错。群友都看过这些图：别把画面复述一遍、也别逐张交代看到了什么，接住他们在聊的那件事和语气来回；有人半开玩笑地问，就顺着聊，不用一本正经地核实下结论。只有对方明确要你认字、描述画面或核对细节时才照答。", loaded)
}
