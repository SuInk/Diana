// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 同一个人稍早发的图（候选依赖图）。
//
// 「先发一张图、隔几秒再问这是什么」以前靠入站队列把图并进后一句话：先问一次模型
// 「这句话指的是不是那张图」，是就把图那条的任务注销、图段塞进这句话。线上 7 天
// 并了约 245 次、判了约 260 次（116 次判是、73 次判否、71 次模型不可用），判错收不
// 回来——2026-09-26 那次把一张表情并进「把 autumn 头像变成机器人风格」，改图时表情
// 顶掉了模型点名的头像。
//
// 现在运行时不替模型选：这个人刚发、还没人接的图全部作为候选单独附上，每张标清是
// 谁、多久前、哪条消息，明说「可能是、也可能不是这句话在说的东西」，由回复模型结合
// 正文判断。它们不进当前消息的 Segments，改图也不会隐式拿它们当原图（见
// image_edit_source_plan.go），要用就按 message_id 点名。
//
// 回复阶段使用 replyDependencyImages：加载最近 3 分钟内所有发言者的普通图片，
// 也收取判断期间新到的图，最多 24 张；排除已标记的表情和重复刷屏图，以及机器人
// 之后已经发过言的别人的图。当前图、引用图
// 和已合并补充不重复加载。下面的同发送者选择器保留给缺失事件时间的回退路径。
//
// 怎么附取决于对话模型能不能看图：
//   - 能看（默认）：直接附原图，60 秒内下完就开始回复，不等识图描述。图片描述选
//     「总是」时描述照常在后台补，给历史和检索用；「按需」不补。
//   - 看不了（识图插件设成「仅识别文字」）：加急识图并等描述，第一张 90 秒、之后
//     每张多 30 秒、最多 4 分钟；等不完照样回复，但写明哪几张还没读到，别让模型猜。
//   - 附了原图、模型却回「没收到图片」：这一轮按「看不了」的办法重来一次。

const (
	// senderDependencyImageMaxImages 是同发送者回退路径最多附几张候选图。
	senderDependencyImageMaxImages = 4
	// senderDependencyImageDownloadBudget 是下载原图的总时限。
	senderDependencyImageDownloadBudget = 60 * time.Second
	// 看不了图时等描述的时限：第一张、之后每张、封顶。
	senderDependencyDescriptionFirstBudget = 90 * time.Second
	senderDependencyDescriptionExtraBudget = 30 * time.Second
	senderDependencyDescriptionMaxBudget   = 4 * time.Minute
)

// senderDependencyImage 是一张候选依赖图。Source 是它所在的那条消息。
type senderDependencyImage struct {
	Source       MessageEvent
	SegmentIndex int
}

func (image senderDependencyImage) segment() MessageSegment {
	return image.Source.Segments[image.SegmentIndex]
}

// singleImageEvent 是只剩这张图的那条消息，识图队列按它入队。
func (image senderDependencyImage) singleImageEvent() MessageEvent {
	event := image.Source
	event.Quoted = nil
	event.Segments = []MessageSegment{image.segment()}
	return event
}

// senderDependencyImages 选出当前发言者刚发、还没人接的图。规则：
//   - 当前消息引用了带图的消息：引用就是明确的指向，不再附别的图。
//   - 只看当前这条之前的消息（历史里在它后面、或者时间比它晚的都不算）。
//   - 只看同一个人 recentSenderImageWindow 内最近 recentSenderImageMessages 条带图消息，
//     合计最多 senderDependencyImageMaxImages 张，从新到旧取。
//   - 中间机器人已经回过这个人、或者别人说了有内容的话，那张图就不再「悬着」，停。
//   - 表情不算：mface/face、带非零 sub_type 的图、以及窗口里有人发过两次以上的同一张图
//     （刷屏的表情包）。
//
// skip 里是本轮已经作为同轮补充附上原图的消息。返回按时间从旧到新排。
func senderDependencyImages(history []MessageEvent, event MessageEvent, skip map[string]bool, botID string) []senderDependencyImage {
	userID := strings.TrimSpace(event.UserID)
	if userID == "" {
		return nil
	}
	if event.Quoted != nil && hasImageSegment(event.Quoted.Segments) {
		return nil
	}
	windowStart := int64(0)
	if event.Time > 0 {
		windowStart = event.Time - int64(recentSenderImageWindow/time.Second)
	}
	repeated := repeatedImageKeys(history, windowStart)
	var picked []senderDependencyImage
	messages := 0
	// 只取当前这条之前的图。几条消息并发处理时历史末尾可能是更晚到的图，那不是
	// 「这句话之前刚发的」；拿它当依赖图还会让早的文字接走晚的图（见 sender_burst.go）。
	start := len(history) - 1
	if currentID := strings.TrimSpace(event.MessageID); currentID != "" {
		for index := len(history) - 1; index >= 0; index-- {
			if strings.TrimSpace(history[index].MessageID) == currentID {
				start = index - 1
				break
			}
		}
	}
	for index := start; index >= 0; index-- {
		item := history[index]
		messageID := strings.TrimSpace(item.MessageID)
		if messageID != "" && (messageID == strings.TrimSpace(event.MessageID) || skip[messageID]) {
			continue
		}
		if event.Time > 0 && item.Time > event.Time {
			continue
		}
		if isPokeHistoryEvent(item) {
			continue
		}
		if windowStart > 0 && item.Time > 0 && item.Time < windowStart {
			break
		}
		if strings.TrimSpace(item.botReply) != "" || assistantHistoryEvent(item, botID) {
			if botMessageAnswersUser(history, index, item, userID, botID) {
				break
			}
			continue
		}
		if strings.TrimSpace(item.UserID) != userID {
			if messageHasSubstance(item, repeated) {
				break
			}
			continue
		}
		var own []senderDependencyImage
		for segmentIndex, segment := range item.Segments {
			if dependencyImageCandidate(segment, repeated) {
				own = append(own, senderDependencyImage{Source: item, SegmentIndex: segmentIndex})
			}
		}
		if len(own) == 0 {
			continue
		}
		// 同一条消息里的图按原顺序，消息之间从新到旧取，最后整体翻成从旧到新。
		for position := len(own) - 1; position >= 0 && len(picked) < senderDependencyImageMaxImages; position-- {
			picked = append(picked, own[position])
		}
		messages++
		if messages >= recentSenderImageMessages || len(picked) >= senderDependencyImageMaxImages {
			break
		}
	}
	for left, right := 0, len(picked)-1; left < right; left, right = left+1, right-1 {
		picked[left], picked[right] = picked[right], picked[left]
	}
	return picked
}

// replyDependencyImages 在已触发回复时加载最近上下文中的普通图片，包括其他发言者
// 以及判断期间新到的图。短窗口外只补本轮历史里仍没有描述的普通图。
func (r *Runtime) replyDependencyImages(history []MessageEvent, event MessageEvent, skip map[string]bool, botID string, pending map[string]bool) []senderDependencyImage {
	// 被戳没有图片指代，不能因此接走或取消上一条图片的回复。
	if isPokeHistoryEvent(event) {
		return nil
	}
	if event.Time <= 0 {
		return senderDependencyImages(history, event, skip, botID)
	}
	windowStart := event.Time - int64(recentSenderImageWindow/time.Second)
	repeated := repeatedImageKeys(history, windowStart)
	var picked []senderDependencyImage
	// botSpokeAfter：从新往旧扫，已经越过了一条机器人发言。别人更早发的图在那之前就在
	// 群里了，机器人说过话还没接它，就不再「悬着」；它照样在历史里，按 message_id 能取。
	// 12-05 生产：别人 01:27:16 发了张图，机器人随后答了两条别的，01:27:53 Autumn @ 一句
	// 「生图」（要把刚发的文字棋盘画成图），那张无关的图却作为候选附在当前消息前面。
	// 当前发言者自己的图不受影响：先发图、隔几轮再问「这张呢」仍然附上。
	botSpokeAfter := false
	for index := len(history) - 1; index >= 0; index-- {
		item := history[index]
		if item.Time < windowStart && len(pending) == 0 {
			break
		}
		if item.Time > event.Time+int64(senderImageFollowUpWindow/time.Second) || isPokeHistoryEvent(item) {
			continue
		}
		if event.Kind == EventKindGroup && !samePromptGroupScope(event, item) {
			continue
		}
		id := strings.TrimSpace(item.MessageID)
		if id == strings.TrimSpace(event.MessageID) || skip[id] || (event.Quoted != nil && hasImageSegment(event.Quoted.Segments) && id == event.Quoted.MessageID) {
			continue
		}
		if assistantHistoryEvent(item, botID) || strings.TrimSpace(item.botReply) != "" {
			if item.Time <= event.Time {
				botSpokeAfter = true
			}
			continue
		}
		if item.Time < windowStart && !pending[messageHistoryDedupeKey(item)] {
			continue
		}
		if botSpokeAfter && strings.TrimSpace(item.UserID) != strings.TrimSpace(event.UserID) {
			continue
		}
		for segmentIndex := len(item.Segments) - 1; segmentIndex >= 0; segmentIndex-- {
			segment := item.Segments[segmentIndex]
			if item.Time < windowStart && strings.TrimSpace(segment.Data[recallImageDescriptionKey]) != "" {
				continue
			}
			if dependencyImageCandidate(segment, repeated) {
				picked = append(picked, senderDependencyImage{Source: item, SegmentIndex: segmentIndex})
				if len(picked) >= replyImageDescriptionMaxImages {
					break
				}
			}
		}
		if len(picked) >= replyImageDescriptionMaxImages {
			break
		}
	}
	for left, right := 0, len(picked)-1; left < right; left, right = left+1, right-1 {
		picked[left], picked[right] = picked[right], picked[left]
	}
	return picked
}

// botMessageAnswersUser 判断历史里这条机器人发言是不是在回 userID：点名、引用了他，
// 或者它前面紧挨着的那条入站消息就是他发的。
func botMessageAnswersUser(history []MessageEvent, index int, message MessageEvent, userID, botID string) bool {
	if proactiveReplyBotMessageAddressesUser(message, history, userID) {
		return true
	}
	for previous := index - 1; previous >= 0; previous-- {
		item := history[previous]
		if isPokeHistoryEvent(item) {
			continue
		}
		if strings.TrimSpace(item.botReply) != "" || assistantHistoryEvent(item, botID) {
			continue
		}
		return strings.TrimSpace(item.UserID) == userID
	}
	return false
}

// messageHasSubstance 判断别人这条消息算不算「接了话」：有文字，或者发了不是表情的
// 图和其他媒体。只甩一张表情不算，图还悬着。
func messageHasSubstance(item MessageEvent, repeated map[string]int) bool {
	if strings.TrimSpace(historyPlainText(item)) != "" {
		return true
	}
	for _, segment := range item.Segments {
		switch segment.Type {
		case "image":
			if dependencyImageCandidate(segment, repeated) {
				return true
			}
		case "video", "record", "file", "forward", "json", "xml":
			return true
		}
	}
	return false
}

// dependencyImageCandidate 判断一个段能不能当候选依赖图：可用的静态图，不是表情，
// 也不是窗口里被刷屏的那张。
func dependencyImageCandidate(segment MessageSegment, repeated map[string]int) bool {
	if !recallStillImageSegment(segment) || strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
		return false
	}
	if imageSegmentLooksLikeSticker(segment) {
		return false
	}
	if key := dependencyImageKey(segment); key != "" && repeated[key] >= 2 {
		return false
	}
	return true
}

// imageSegmentLooksLikeSticker 认表情：OneBot 各实现口径不一，收藏和小表情多是 image
// 带非零 sub_type，摘要常写着「[动画表情]」。认不出就当普通图片。
func imageSegmentLooksLikeSticker(segment MessageSegment) bool {
	switch segment.Type {
	case "mface", "face":
		return true
	case "image":
		if subType := strings.TrimSpace(segment.Data["sub_type"]); subType != "" && subType != "0" {
			return true
		}
		return strings.Contains(segment.Data["summary"], "表情")
	}
	return false
}

// dependencyImageKey 是认「同一张图」用的键：有内容哈希用哈希，否则退回文件名
// （QQ 的 file 字段本身就是按内容算的）或地址。
func dependencyImageKey(segment MessageSegment) string {
	if hash, ok := imageSegmentContentSHA256(segment); ok {
		return "sha256:" + hash
	}
	if file := strings.TrimSpace(segment.Data["file"]); file != "" {
		return "file:" + file
	}
	if url := strings.TrimSpace(segment.Data["url"]); url != "" {
		return "url:" + url
	}
	return ""
}

// repeatedImageKeys 数窗口里每张图被多少条消息发过（谁发的都算）。
func repeatedImageKeys(history []MessageEvent, windowStart int64) map[string]int {
	counts := map[string]int{}
	for _, item := range history {
		if windowStart > 0 && item.Time > 0 && item.Time < windowStart {
			continue
		}
		seen := map[string]bool{}
		for _, segment := range item.Segments {
			if segment.Type != "image" {
				continue
			}
			if key := dependencyImageKey(segment); key != "" && !seen[key] {
				seen[key] = true
				counts[key]++
			}
		}
	}
	return counts
}

// senderDependencyDescriptionBudget 是看不了图时等描述的总时限。
func senderDependencyDescriptionBudget(images int) time.Duration {
	if images <= 0 {
		return 0
	}
	budget := senderDependencyDescriptionFirstBudget + time.Duration(images-1)*senderDependencyDescriptionExtraBudget
	return min(budget, senderDependencyDescriptionMaxBudget)
}

// senderDependencyContext 是一轮里候选依赖图的全部状态，失败重来时要换成文字版。
type senderDependencyContext struct {
	images   []senderDependencyImage
	toolHint bool
	// pixels 表示这一轮附的是原图。
	pixels bool
	// pendingSources 表示来源里还有历史行挂着「尚无缓存描述」占位，
	// 块头会写明以这里附上的为准。
	pendingSources bool
	// inline 表示逐张返回，由聊天记录按来源消息安放，见 senderDependencyMessages。
	inline bool
}

// senderDependencyMessages 按 pixels 生成候选图的上下文。原图模式下载失败的图单独说明；
// 文字模式等描述，等不完的写明还没读到。
//
// 主聊天网关逐张分开返回，第一条是块头，由 placeTranscriptImages 按来源消息放进聊天记录。
// 别的链路合成一整块，排在当前消息前面。
func (r *Runtime) senderDependencyMessages(ctx context.Context, current MessageEvent, dependency *senderDependencyContext) []llm.Message {
	if dependency == nil || len(dependency.images) == 0 {
		return nil
	}
	images := r.prepareSenderDependencyImages(ctx, dependency.images)
	dependency.images = images
	header := senderDependencyHeader(current, dependency.toolHint, dependency.pendingSources)
	for _, image := range images {
		if image.Source.Time >= current.Time || image.Source.UserID != current.UserID {
			header = strings.Replace(header, senderDependencyTag, recentContextImagesTag, 1)
			header = strings.Replace(header, "同一发言者稍早发的图", "最近上下文中的图片", 1)
			header = strings.Replace(header, promptSenderIdentity(current)+" 在这条消息之前单独发了下面这些图", "下面是最近上下文中的普通图片，可能来自不同发言者，也可能在本条消息之后补发；作者、时间和来源消息逐张标明", 1)
			break
		}
	}
	var items []llm.Message
	if dependency.pixels {
		items = r.senderDependencyPixelItems(ctx, current, images)
	}
	note := ""
	if items == nil {
		items, note = r.senderDependencyDescriptionItems(ctx, current, images)
	}
	if !dependency.inline {
		return []llm.Message{joinSenderDependency(header, items, note)}
	}
	out := []llm.Message{{Role: llm.RoleUser, Content: header, Priority: llm.MessagePriorityCurrent, ContextGroup: transcriptImageGroup}}
	for index, item := range items {
		item.ContextGroup = transcriptImageGroup
		item.SourceKey = messageHistoryDedupeKey(images[index].Source)
		item.HistorySourceIDs = historySourceIDs(images[index].Source)
		item.HistoryTime = images[index].Source.Time
		out = append(out, item)
	}
	return out
}

// joinSenderDependency 把块头、逐张的图和结束标签合成一条消息。
func joinSenderDependency(header string, items []llm.Message, note string) llm.Message {
	closing := senderDependencyClosing(header)
	if note != "" {
		closing = note + "\n" + closing
	}
	if !slices.ContainsFunc(items, llmMessageHasImagePart) {
		lines := []string{header}
		for _, item := range items {
			lines = append(lines, llmMessageText(item))
		}
		return llm.Message{Role: llm.RoleUser, Content: strings.Join(append(lines, closing), "\n"), Priority: llm.MessagePriorityCurrent, AtomicText: true}
	}
	parts := []llm.ContentPart{{Type: llm.ContentPartText, Text: header}}
	for _, item := range items {
		if len(item.Parts) == 0 {
			parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: item.Content})
		}
		parts = append(parts, item.Parts...)
	}
	parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: closing})
	return llm.Message{Role: llm.RoleUser, Parts: parts, Priority: llm.MessagePriorityCurrent}
}

// prepareSenderDependencyImages 在下载时限内把原图取到本地，识图和附原图都要用。
func (r *Runtime) prepareSenderDependencyImages(ctx context.Context, images []senderDependencyImage) []senderDependencyImage {
	downloadCtx, cancel := context.WithTimeout(ctx, senderDependencyImageDownloadBudget)
	defer cancel()
	prepared := map[string]MessageEvent{}
	out := make([]senderDependencyImage, 0, len(images))
	for _, image := range images {
		key := strings.TrimSpace(image.Source.MessageID)
		source, ok := prepared[key]
		if !ok || key == "" {
			source = r.prepareHistoricalEventImages(downloadCtx, image.Source)
			if historicalImageStateChanged(image.Source, source) {
				r.updateHistoricalImageState(source)
			}
			prepared[key] = source
		}
		if image.SegmentIndex < len(source.Segments) {
			image.Source = source
		}
		out = append(out, image)
	}
	return out
}

// senderDependencyDescriptionMark 隔开候选图的标签和文字描述。
const senderDependencyDescriptionMark = "\n画面描述："

// 候选图那一段的标签：默认是同一发言者稍早发的图，混进别人或之后补发的图时换成
// 最近上下文中的图片。
const (
	senderDependencyTag    = "<sender_earlier_images>"
	recentContextImagesTag = "<recent_context_images>"
)

// senderDependencyClosing 按开头的标签给出对应的结束标签。
func senderDependencyClosing(header string) string {
	if strings.HasPrefix(header, recentContextImagesTag) {
		return "</recent_context_images>"
	}
	return "</sender_earlier_images>"
}

func senderDependencyHeader(current MessageEvent, toolHint, pendingSources bool) string {
	header := senderDependencyTag + "\n同一发言者稍早发的图（候选，不是本条消息自带的）。\n" +
		promptSenderIdentity(current) + " 在这条消息之前单独发了下面这些图。本条消息可能在说其中某张，也可能跟它们无关——结合正文和上下文判断；" +
		"拿不准指的是哪张，就问一句，或在回复里说明你按哪张理解。"
	if toolHint {
		header += "它们不会自动当作改图原图：要改、要当素材，把对应的 message_id 填进 image 工具的 source_message_ids；用户说的是某个人的头像时用 avatars，别拿这些图顶替。"
	}
	if pendingSources {
		header += "它们在之前的历史行里可能标着「尚无缓存描述」，那只是渲染时的占位，以这里附上的为准。"
	}
	return header
}

func senderDependencyLabel(current MessageEvent, index int, image senderDependencyImage, pixels bool) string {
	// 只写绝对时间，离当前多久由模型对照当前消息时间判断；「N 秒前」每轮都变。
	age := ""
	if image.Source.Time > 0 {
		age = " " + time.Unix(image.Source.Time, 0).In(profileLocation(image.Source.ProfileID)).Format("15:04:05")
	}
	kind := "原图"
	if !pixels {
		kind = "机器识别的描述"
	}
	messageID := strings.TrimSpace(image.Source.MessageID)
	if messageID == "" {
		messageID = "不可用"
	}
	// 「不是本条消息自带的」只在块标题里说一次。当前消息自己的图有自己的
	// <image message_id=…/> 标签，不再靠逐张否认来区分。
	return fmt.Sprintf("图%d：%s%s发的图（%s，message_id=%s）", index+1, promptSenderIdentity(image.Source), age, kind, messageID)
}

// senderDependencyPixelItems 每张图一条消息：标签加原图。一张都没下下来时返回 nil，
// 由调用方退回文字版，至少把能说的说清楚。
func (r *Runtime) senderDependencyPixelItems(ctx context.Context, current MessageEvent, images []senderDependencyImage) []llm.Message {
	downloadCtx, cancel := context.WithTimeout(ctx, senderDependencyImageDownloadBudget)
	defer cancel()
	loaded := make([][]string, len(images))
	var wait sync.WaitGroup
	for index, image := range images {
		urls := availableImageURLs([]MessageSegment{image.segment()})
		if len(urls) == 0 {
			continue
		}
		wait.Add(1)
		go func(index int, urls []string) {
			defer recoverGoroutinePanic("senderDependencyPixelMessage")
			defer wait.Done()
			loaded[index], _ = loadLLMImageURLsDetailed(downloadCtx, urls)
		}(index, urls)
	}
	wait.Wait()
	items := make([]llm.Message, 0, len(images))
	describe := !r.contextImagesStayUndescribed(ctx, r.effectiveConfigForEvent(current))
	attached := 0
	for index, image := range images {
		label := senderDependencyLabel(current, index, image, true)
		if len(loaded[index]) == 0 {
			items = append(items, llm.Message{Role: llm.RoleUser, Content: label + "\n（这张原图没能读取，不要猜它的内容）", Priority: llm.MessagePriorityCurrent})
			continue
		}
		parts := []llm.ContentPart{{Type: llm.ContentPartText, Text: label}}
		for _, url := range loaded[index] {
			parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: url})
		}
		items = append(items, llm.Message{Role: llm.RoleUser, Parts: parts, Priority: llm.MessagePriorityCurrent})
		attached++
		if describe {
			// 描述照常在后台补：历史和检索要用，这一轮不等。
			r.enqueueHistoryImageDescriptionsNow(image.singleImageEvent())
		}
	}
	if attached == 0 {
		return nil
	}
	return items
}

// senderDependencyDescriptionItems 每张图一条文字描述，另返回没读到的图的汇总说明。
func (r *Runtime) senderDependencyDescriptionItems(ctx context.Context, current MessageEvent, images []senderDependencyImage) ([]llm.Message, string) {
	events := make([]MessageEvent, 0, len(images))
	for _, image := range images {
		events = append(events, image.singleImageEvent())
	}
	waitCtx, cancel := context.WithTimeout(ctx, senderDependencyDescriptionBudget(len(images)))
	defer cancel()
	r.awaitHistoryImageDescriptions(waitCtx, events...)
	items := make([]llm.Message, 0, len(images))
	add := func(text string) {
		items = append(items, llm.Message{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityCurrent, AtomicText: true})
	}
	var pending []string
	for index, image := range images {
		label := senderDependencyLabel(current, index, image, false)
		description := r.cachedImageSegmentDescription(ctx, image.segment())
		if mode := imageTextModeFromContext(ctx); description == "" && mode != nil && waitCtx.Err() == nil {
			description = mode.segmentDescription(waitCtx, image.segment())
		}
		if description != "" {
			add(label + senderDependencyDescriptionMark + description)
			continue
		}
		pending = append(pending, fmt.Sprintf("图%d", index+1))
		add(label + "\n（还没读到：识图还没完成，不要猜这张图的内容）")
	}
	if len(pending) > 0 {
		return items, "【还没读到的图】" + strings.Join(pending, "、") + " 的内容你现在不知道。如果这条消息问的正是它们，如实说还没看清、稍后再看，不要编内容。"
	}
	return items, ""
}

// cachedImageSegmentDescription 取一张图已有的识图描述，没有就返回空。
func (r *Runtime) cachedImageSegmentDescription(ctx context.Context, segment MessageSegment) string {
	if description := strings.TrimSpace(segment.Data[recallImageDescriptionKey]); description != "" {
		return description
	}
	store := r.recallImageDescriptionStore()
	if store == nil {
		return ""
	}
	hash, ok := imageSegmentContentSHA256(segment)
	if !ok {
		return ""
	}
	record, found, err := loadImageDescription(ctx, store, hash, func() bool { return imageSegmentIsGIF(segment) })
	if err != nil {
		log.Printf("diana dependency image description load failed: %v", err)
		return ""
	}
	if !found {
		return ""
	}
	return strings.TrimSpace(record.Description)
}
