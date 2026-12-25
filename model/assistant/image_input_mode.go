// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// ImageInputMode 决定对话模型怎么看图。带图的消息始终由对话模型回答，不再整轮
// 切到视觉理解；视觉理解只做 Hermes 里 auxiliary.vision 那件事：替对话模型看图。
//
//   - auto（默认）：对话模型确认能收图时，当前消息和引用的图原样交给它，不等描述；
//     收不了图时消息里的图只给视觉理解写的描述，要看细节时对话模型调 chat_history
//     带上问题，视觉理解看图作答、只回文字（Hermes 的 vision_analyze）。两种情况下
//     历史优先复用已有描述。仍缺描述的近期普通图按本轮能力补原图或描述。
//   - text：只给描述，chat_history 也只返回描述，不再追问。
//
// 以前还有一档 off：不经过视觉理解，原图直接交给对话模型，后台描述也停掉。12-09 删掉：
// 它只顾得上当前这条消息的图，聊天记录里的图既没描述也没原图——Diana 一分钟前转的
// 九图小红书笔记，群友拿配图来问时模型一张都没看过。按原图补进历史又是每轮重发、
// 切片、限额一堆边角。存着 off 的旧配置按 auto 读（normalizeImageInputMode 的默认分支）。
//
// 描述本来就会写（后台描述队列、当前图的描述锚点），默认只给描述、不再附原图，
// 省掉和描述重复的那份 token；agent 每走一步原图还要重发一遍。
type ImageInputMode string

const (
	ImageInputModeAuto ImageInputMode = "auto"
	ImageInputModeText ImageInputMode = "text"
)

func normalizeImageInputMode(mode ImageInputMode) ImageInputMode {
	switch ImageInputMode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case ImageInputModeText:
		return ImageInputModeText
	default:
		return ImageInputModeAuto
	}
}

// imageDescriptionsInPrompt 表示这一轮消息里的图换成描述。
//
//   - 没有模型配置库（单一提供商的嵌入用法）时写描述和回答是同一个模型，描述不会
//     更便宜，照原样给图。
//   - 仅文字描述档一律换成描述。
//   - 自动档看这一轮回复会用到的对话模型：主模型和启用的备用模型都确认能收图，
//     当前消息和引用的图就原样交给它，不再先等视觉理解写描述。生产 12-09～12-10
//     QQ 带图的回复要先等描述，调模型前中位多等 21 秒；12-10 用 k3 回放同一批请求，
//     原图只让模型调用多花 1.5～2.5 秒、每张多 1.6k 左右输入 token，还省下一次带
//     思考的识图调用。有一个模型收不了图（或者清单里没标）就照旧给描述：一轮里可能
//     切到任何一个备用，图不能发给收不了图的模型。
func (r *Runtime) imageDescriptionsInPrompt(ctx context.Context, cfg BotConfig) bool {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store == nil {
		return false
	}
	if normalizeImageInputMode(cfg.ImageInputMode) == ImageInputModeText {
		return true
	}
	return !r.replyModelsAcceptImages(ctx, store)
}

// replyImagesConfirmed 报告对话模型是否确认能收图。没有模型配置库时能力未知，算没确认：
// 识图失败的说明要靠那次描述才知道（见 imageFailureNotice）。
func (r *Runtime) replyImagesConfirmed(ctx context.Context) bool {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	return store != nil && r.replyModelsAcceptImages(ctx, store)
}

// replyModelsAcceptImages 报告这一轮回复可能用到的每个对话模型都确认能直接收图。
// 回复规则指定了配置档时只看那一个。
func (r *Runtime) replyModelsAcceptImages(ctx context.Context, store LLMProfileStore) bool {
	set := store.Profiles().WithDefaults()
	var profiles []llm.Profile
	if profileID, ok := replyRuleLLMProfileID(ctx); ok {
		for _, profile := range set.Profiles {
			if strings.TrimSpace(profile.ID) == profileID {
				profiles = []llm.Profile{profile}
				break
			}
		}
	} else {
		// 和真正发请求时（runRawLLMProviderForGroup）取同一份模型分配。
		profiles = r.purposeProfiles(ctx, PurposeReply, llm.GroupChat, set)
	}
	return profilesAcceptImages(profiles)
}

// auditModelsAcceptImages 报告发送审核可能用到的每个模型都确认能收图。没有模型配置库时
// 审核和对话是同一个模型，照原样给图。
func (r *Runtime) auditModelsAcceptImages(ctx context.Context) bool {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store == nil {
		return true
	}
	group := ModelBindingGroupOf(PurposeReplySendAudit)
	if group == "" {
		group = llm.GroupIntent
	}
	return profilesAcceptImages(r.purposeProfiles(ctx, PurposeReplySendAudit, group, store.Profiles().WithDefaults()))
}

func (r *Runtime) purposeProfiles(ctx context.Context, purpose, group string, set llm.ProfileSet) []llm.Profile {
	profiles, _ := r.roleBoundProfiles(purpose, set, group, r.modelRolesForContext(ctx))
	if len(profiles) == 0 {
		profiles = llmProfilesInGroup(set, group)
	}
	if len(profiles) == 0 {
		profiles = fallbackProfilesForGroup(set, group)
	}
	return profiles
}

func profilesAcceptImages(profiles []llm.Profile) bool {
	if len(profiles) == 0 {
		return false
	}
	for _, profile := range profiles {
		if !profile.Config.ModelAcceptsImageInput(profile.Config.Model) {
			return false
		}
	}
	return true
}

// backgroundImageDescriptionEnabled 是后台描述队列的开关（界面上「图片描述：总是」）。
//
// 默认按需：只描述真要用的图，都走 explicit/加急任务，不看这个开关。对话模型看不了图时
// 是要回复时上下文里的图、翻聊天记录翻到的图和被问到的图；对话模型能看图时只剩
// chat_history 真打开看过的图，见 contextImagesStayUndescribed。以前默认
// 每张都描述，群里大半的图没人问，视觉理解的额度花在了用不上的地方；当前消息和引用
// 的图又能直接给原图，不再依赖提前写好的描述。代价是没描述过的图在语义检索、按内容
// 找图里搜不到，要的话选「总是」。
func (cfg BotConfig) backgroundImageDescriptionEnabled() bool {
	return boolValue(cfg.AutoImageDescription, false)
}

// contextImagesStayUndescribed 报告这一轮是否不为上下文里的普通图片另外写描述：图片描述选了
// 「按需」，对话模型又确认能直接看图。图刚发出来时原图已经给过模型，以后要看按 message_id
// 用 chat_history 取，不必每张先花一次识图。12-25 生产一天 329 次识图，316 次是回复时顺手
// 描述上下文里的图，多数没人再问。没有模型配置库时能力未知，照旧描述。
func (r *Runtime) contextImagesStayUndescribed(ctx context.Context, cfg BotConfig) bool {
	return !cfg.backgroundImageDescriptionEnabled() && imageTextModeFromContext(ctx) == nil &&
		normalizeImageInputMode(cfg.ImageInputMode) != ImageInputModeText && r.replyImagesConfirmed(ctx)
}

// withoutPlainImages 去掉会以原图交给对话模型的普通图片，只留表情包和视频关键帧：这两类
// 不附原图，模型只能靠描述知道内容。
func withoutPlainImages(event MessageEvent) MessageEvent {
	event.Segments = withoutPlainImageSegments(event.Segments)
	if event.Quoted != nil {
		quoted := *event.Quoted
		quoted.Segments = withoutPlainImageSegments(quoted.Segments)
		event.Quoted = &quoted
	}
	return event
}

func withoutPlainImageSegments(segments []MessageSegment) []MessageSegment {
	return slices.DeleteFunc(slices.Clone(segments), func(segment MessageSegment) bool {
		return recallStillImageSegment(segment) && !imageSegmentLooksLikeSticker(segment)
	})
}

type imageTextModeKey struct{}

// imageTextModeDescriptionBudget 只管本轮等后台描述队列交卷的时间：让一张慢图在
// 后台识完，而不是换个阶段再起一次前台识图。前台自己发起的识图不受它限制，只受
// 模型请求的单次上限约束。
const imageTextModeDescriptionBudget = 90 * time.Second

// imageTextMode 挂在这一轮回复的 ctx 上：拼消息的地方看到它就把图换成描述，
// 模型出口看到它就把漏网的图（工具返回的截图等）也换掉。
type imageTextMode struct {
	runtime *Runtime
	event   MessageEvent

	mu       sync.Mutex
	sources  map[string]string
	pending  map[string]chan struct{}
	deadline time.Time
}

func withImageTextMode(ctx context.Context, r *Runtime, event MessageEvent) context.Context {
	return context.WithValue(ctx, imageTextModeKey{}, &imageTextMode{
		runtime: r, event: event,
		sources: make(map[string]string), pending: make(map[string]chan struct{}),
		deadline: time.Now().Add(imageTextModeDescriptionBudget),
	})
}

func imageTextModeFromContext(ctx context.Context) *imageTextMode {
	if ctx == nil {
		return nil
	}
	mode, _ := ctx.Value(imageTextModeKey{}).(*imageTextMode)
	return mode
}

const imageTextModeHeading = "下面这些图没有附原图，内容由视觉模型描述，可能有误或漏掉细节。描述只用来理解图片，不要原样复述给用户；描述够用就直接答，要确认图里某处细节（小字、数量、位置）再调用 chat_history。描述里说的是哪个角色、哪部作品、哪个人，只是视觉模型的猜测，常把同画风的角色认错：回复要点名图里是谁、出自哪里，或者对方在问、在纠正这一点时，先调用 chat_history 带着问题看原图；群友说的和描述对不上时以群友为准，别拿描述去反驳。"

var promptImageTextModeSpec = registerPrompt(PromptSpec{
	Key:     "media.image_text_mode",
	Group:   PromptGroupMedia,
	Title:   "图片描述段头",
	Usage:   "图片交付方式为自动或仅文字描述时，消息里的每张图都换成视觉理解写的描述，这句放在描述前面，告诉对话模型它没看到原图、要看细节该怎么办。",
	Default: imageTextModeHeading,
})

// segmentDescription 取一张消息图的描述：段上带的、缓存里按内容哈希存的，都没有就
// 当场让视觉理解模型看一次并存回缓存。和后台描述队列用同一个哈希、同一份缓存，
// 同一张图不会因为走了两条路被识别两次。
func (m *imageTextMode) segmentDescription(ctx context.Context, segment MessageSegment) string {
	if description := strings.TrimSpace(segment.Data[recallImageDescriptionKey]); description != "" {
		return description
	}
	store := m.runtime.recallImageDescriptionStore()
	hash, hashed := imageSegmentContentSHA256(segment)
	if store != nil && hashed {
		if record, found, err := loadImageDescription(ctx, store, hash, func() bool { return imageSegmentIsGIF(segment) }); err == nil && found && strings.TrimSpace(record.Description) != "" {
			return strings.TrimSpace(record.Description)
		}
	}
	sources := availableImageURLs([]MessageSegment{segment})
	if len(sources) == 0 {
		return ""
	}
	description := m.sourceDescription(ctx, sources[0])
	if description == "" {
		return ""
	}
	if store != nil && hashed {
		saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = store.SaveImageDescription(saveCtx, ImageDescriptionRecord{ContentSHA256: hash, Description: description, SourceSession: sessionKey(m.event), SourceMessageID: m.event.MessageID, Source: "vision", Version: recallImageDescriptionVersion})
		cancelSave()
	}
	return description
}

// sourceDescription 给没有消息段的图（语义引用、插件附图、视频关键帧、工具截图）
// 取描述。同一轮里 agent 每一步都会重发整段消息，结果记在本轮，不重复识别。
func (m *imageTextMode) sourceDescription(ctx context.Context, source string) string {
	sourceKey := sha256Hex(source)
	m.mu.Lock()
	cached, found := m.sources[sourceKey]
	m.mu.Unlock()
	if found {
		return cached
	}
	callCtx := ctx
	// Normalize file/HTTP sources to the same data URL used by the model fallback.
	// Cache failures too, so the output adapter cannot start a second vision call.
	ready := llmReadyImageURLs(callCtx, []string{source})
	if len(ready) == 0 {
		return ""
	}
	source = ready[0]
	key := sha256Hex(source)
	m.mu.Lock()
	description, ok := m.sources[key]
	if ok {
		m.sources[sourceKey] = description
		m.mu.Unlock()
		return description
	}
	if done, found := m.pending[key]; found {
		m.mu.Unlock()
		select {
		case <-done:
			m.mu.Lock()
			description = m.sources[key]
			m.mu.Unlock()
			return description
		case <-callCtx.Done():
			return ""
		}
	}
	if callCtx.Err() != nil {
		m.mu.Unlock()
		return ""
	}
	done := make(chan struct{})
	m.pending[key] = done
	m.mu.Unlock()
	description, err := m.runtime.budgetImageDescription(callCtx, m.event, source)
	if err != nil {
		log.Printf("diana image text mode: describe source failed: message_id=%s err=%v", m.event.MessageID, err)
		description = ""
	}
	description = strings.TrimSpace(description)
	m.mu.Lock()
	m.sources[key] = description
	m.sources[sourceKey] = description
	delete(m.pending, key)
	close(done)
	m.mu.Unlock()
	return description
}

const videoFramesQuestion = "这些是同一段视频按时间顺序抽出的关键帧。按先后说清这段视频在拍什么、发生了什么动作和变化，能认出的人物、角色、物体直接点名，完整抄录清晰可辨的字幕和画面文字。"

// framesDescription 把一段视频的关键帧一次交给视觉理解，按时间顺序描述整段内容。
// 同一轮里 agent 每一步都会重拼消息，结果记在本轮，不重复识别。拿不到描述返回空，
// 调用方照原样把关键帧附给对话模型。
func (m *imageTextMode) framesDescription(ctx context.Context, frames []string) string {
	key := "frames:" + sha256Hex(strings.Join(frames, "\n"))
	m.mu.Lock()
	description, ok := m.sources[key]
	m.mu.Unlock()
	if !ok {
		parts := make([]llm.ContentPart, 0, len(frames))
		for _, ready := range llmReadyImageURLs(ctx, frames) {
			parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: ready, Detail: "auto"})
		}
		if len(parts) > 0 {
			answer, err := m.runtime.askImages(ctx, m.event, parts, videoFramesQuestion)
			if err != nil {
				log.Printf("diana image text mode: describe video frames failed: message_id=%s err=%v", m.event.MessageID, err)
			}
			description = strings.TrimSpace(answer)
		}
		m.mu.Lock()
		m.sources[key] = description
		m.mu.Unlock()
	}
	if description == "" {
		return ""
	}
	return "【视频关键帧内容，由视觉模型按时间顺序描述，可能有误】" + description
}

// describeAll 并发取一组描述，顺序和输入一致。
func describeAll[T any](items []T, describe func(T) string) []string {
	out := make([]string, len(items))
	var wg sync.WaitGroup
	limit := make(chan struct{}, recallImageDescriptionConcurrency)
	for index, item := range items {
		wg.Add(1)
		go func(index int, item T) {
			defer wg.Done()
			defer recoverGoroutinePanic("image text mode description")
			limit <- struct{}{}
			defer func() { <-limit }()
			out[index] = describe(item)
		}(index, item)
	}
	wg.Wait()
	return out
}

// message 是 llmMessageFromEventWithImageDetail 在只给描述时的版本：每张图换成一行
// 描述。消息自己的图（含引用）按原图逐张描述，不按长图切块、GIF 分镜之后的碎片描述。
// 描述拿不到的图退回附原图——没看图就答是最不能接受的；原图也读不到时照原来的
// 规则报读取失败，由调用方拦下这一轮。
func (m *imageTextMode) message(ctx context.Context, event MessageEvent, text string, extraImageURLs []string, detail string) (llm.Message, []error) {
	text = strings.TrimSpace(text)
	segments := append([]MessageSegment(nil), event.Segments...)
	if event.Quoted != nil {
		segments = append(segments, event.Quoted.Segments...)
	}
	var images []MessageSegment
	for _, segment := range segments {
		if segment.Type == "image" && len(availableImageURLs([]MessageSegment{segment})) > 0 {
			images = append(images, segment)
		}
	}
	var extras []string
	for _, source := range extraImageURLs {
		if source = strings.TrimSpace(source); source != "" {
			extras = append(extras, source)
		}
	}
	if len(images)+len(extras) == 0 {
		return llm.Message{Role: llm.RoleUser, Content: text}, nil
	}
	descriptions := describeAll(images, func(segment MessageSegment) string { return m.segmentDescription(ctx, segment) })
	descriptions = append(descriptions, describeAll(extras, func(source string) string { return m.sourceDescription(ctx, source) })...)

	overrides := promptOverridesFromContext(ctx)
	if imageOnlyPrompt(text, event) {
		if len(descriptions) == 1 {
			text = overrides.text(promptNoteImageOnlySingleSpec)
		} else {
			text = overrides.render(promptNoteImageOnlyMultiSpec, map[string]string{"images": itoa(len(descriptions))})
		}
	}
	ownImages := 0
	for _, segment := range event.Segments {
		if segment.Type == "image" && len(availableImageURLs([]MessageSegment{segment})) > 0 {
			ownImages++
		}
	}
	var lines []string
	seen := map[string]int{}
	var fallback []string
	for index, description := range descriptions {
		// 这一轮自己带的表情包和聊天记录一个写法：描述填进正文里的 <sticker message_id=…>，
		// 不进下面的图片描述段。那一段的段头是「描述够用就直接答」，是给要看的图用的；
		// 表情包放进去，模型就把画面当成要回应的内容（2026-12-09 线上回了「配这张心虚
		// 假笑表情就很贴」）。引用的表情包多半是在问这张图，照旧列在描述段里。
		if index < ownImages && description != "" {
			if _, sticker := StickerSegmentLabel(images[index]); sticker {
				text = inlineCurrentStickerDescription(text, event.MessageID, images[index], description)
				continue
			}
		}
		number := len(lines) + 1
		switch {
		case description == "":
			description = "（视觉模型没能描述这张图，原图附在消息后面，直接看原图）"
			if index < len(images) {
				fallback = append(fallback, availableImageURLs([]MessageSegment{images[index]})...)
			} else {
				fallback = append(fallback, extras[index-len(images)])
			}
		case seen[description] > 0:
			description = fmt.Sprintf("（和图片%d是同一张）", seen[description])
		default:
			seen[description] = number
		}
		label := "图片"
		if index < len(images) {
			if _, sticker := StickerSegmentLabel(images[index]); sticker {
				label = "表情包"
			}
		}
		lines = append(lines, fmt.Sprintf("%s%d：%s", label, number, description))
	}
	if len(lines) > 0 {
		block := append([]string{"<image_descriptions>", overrides.text(promptImageTextModeSpec)}, lines...)
		block = append(block, "</image_descriptions>")
		text = strings.TrimSpace(text + "\n\n" + strings.Join(block, "\n"))
	}
	if len(fallback) == 0 {
		return llm.Message{Role: llm.RoleUser, Content: text}, nil
	}
	groups, failures := loadLLMImageURLGroupsDetailed(ctx, fallback)
	parts := []llm.ContentPart{{Type: llm.ContentPartText, Text: text}}
	for _, imageURL := range flattenLLMImageGroups(dedupeLLMImageGroups(groups)) {
		parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: detail})
	}
	return llm.Message{Role: llm.RoleUser, Content: text, Parts: parts}, failures
}

// inlineCurrentStickerDescription 把正文里这张表情包的 <sticker message_id=…/> 占位换成
// <sticker message_id=…>描述</sticker>；正文里没有占位（非极简模式）就在末尾补一行。
func inlineCurrentStickerDescription(text, messageID string, segment MessageSegment, description string) string {
	id := firstNonEmpty(strings.TrimSpace(segment.Data["source_message_id"]), strings.TrimSpace(messageID))
	// 占位可能在追发的 JSON 字符串里，描述里的英文双引号和反斜杠换掉，免得把 JSON 截断。
	description = strings.NewReplacer(`"`, "'", `\`, "/").Replace(compactRecallImageDescription(description))
	filled := currentImageTagWithBody(id, segment, description)
	if placeholder := currentImageTag(id, segment); id != "" && strings.Contains(text, placeholder) {
		return strings.Replace(text, placeholder, filled, 1)
	}
	return strings.TrimSpace(text + "\n" + filled)
}

// replaceImageParts 是模型出口的兜底：拼消息时换不到的图（工具返回的截图、插件
// 附图、依赖图兜底）在这里逐张换成描述；识别失败的原图保留，不能重复阻塞回复。
func (m *imageTextMode) replaceImageParts(ctx context.Context, messages []llm.Message) []llm.Message {
	if !messagesContainImages(messages) {
		return messages
	}
	type position struct{ message, part int }
	var positions []position
	var sources []string
	for mi, message := range messages {
		for pi, part := range message.Parts {
			if part.Type == llm.ContentPartImageURL && strings.TrimSpace(part.ImageURL) != "" {
				positions = append(positions, position{mi, pi})
				sources = append(sources, part.ImageURL)
			}
		}
	}
	descriptions := describeAll(sources, func(source string) string { return m.sourceDescription(ctx, source) })
	out := append([]llm.Message(nil), messages...)
	touched := map[int]bool{}
	for index, pos := range positions {
		if !touched[pos.message] {
			out[pos.message].Parts = append([]llm.ContentPart(nil), out[pos.message].Parts...)
			touched[pos.message] = true
		}
		message := &out[pos.message]
		description := descriptions[index]
		if description == "" {
			// 描述拿不到就留着原图，让对话模型自己看，不能让它对着一张没看过的图作答。
			continue
		}
		replacement := "【一张图片的文字描述，替代原图；由视觉模型生成，可能有误】" + description
		// 消息只有图段时正文还在 Content 里，第一个文本段得带上它，否则适配器只发段会丢正文。
		hasText := false
		for _, part := range message.Parts {
			hasText = hasText || part.Type == llm.ContentPartText && strings.TrimSpace(part.Text) != ""
		}
		if !hasText && strings.TrimSpace(message.Content) != "" {
			replacement = message.Content + "\n" + replacement
		}
		message.Parts[pos.part] = llm.ContentPart{Type: llm.ContentPartText, Text: replacement}
	}
	return out
}

func firstImageTextMode(contexts ...context.Context) *imageTextMode {
	for _, ctx := range contexts {
		if mode := imageTextModeFromContext(ctx); mode != nil {
			return mode
		}
	}
	return nil
}

const imageQuestionPurpose = "image_question"

var promptImageQuestionSystemSpec = registerPrompt(PromptSpec{
	Key:     "media.image_question.system",
	Group:   PromptGroupMedia,
	Title:   "看图问答 · 要求",
	Usage:   "图片交付方式为自动时，对话模型调 chat_history 带着问题来问，视觉理解按这段要求看图作答，回答以文字交回。",
	Default: "你替一个看不到图片的对话模型看图。只根据图片回答它的问题：看得见的直接说，能认出的主体直接点名，拿不准写最可能的判断并注明疑似，看不清的就说看不清，不要编。问题涉及图中文字时完整抄录原文。不要回答图片之外的问题，不要使用 Markdown。",
})

const defaultImageQuestion = "描述这些画面的内容，完整抄录清晰可辨的文字。"

// visionReasoningEffortFallback 是识图调用在请求、视觉路由、提供商配置都没设思考
// 强度时的档位。看图写描述不需要深想：生产里视觉跟随对话模型 devin/swe-2 时，
// 默认思考让单张识图在出第一个字前就花 7 秒多（p50，占整次 11 秒的大头）。用户
// 在视觉路由上明确选了档位就以用户的为准。
const visionReasoningEffortFallback = "low"

// askImages 把图交给视觉理解模型看，按问题作答，只回文字。
func (r *Runtime) askImages(ctx context.Context, event MessageEvent, images []llm.ContentPart, question string) (string, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		question = defaultImageQuestion
	}
	parts := append([]llm.ContentPart{{Type: llm.ContentPartText, Text: question}}, images...)
	request := llm.GenerateRequest{ReasoningEffortFallback: visionReasoningEffortFallback, Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: r.effectiveConfigForEvent(event).prompt(promptImageQuestionSystemSpec)},
		{Role: llm.RoleUser, Content: question, Parts: parts},
	}}
	callCtx := withLLMUsagePurpose(withLLMUsageContext(ctx, event), imageQuestionPurpose)
	return r.runLLMProviderForGroup(callCtx, llm.GroupVision, func(client LLMProvider) (string, error) {
		response, err := client.Generate(callCtx, request)
		if err != nil {
			return "", err
		}
		answer := strings.TrimSpace(response.Text)
		if answer == "" {
			return "", fmt.Errorf("vision model returned an empty answer")
		}
		if VisionDescriptionRefused(answer) {
			return "", newVisionNotDeliveredError(response.Model, answer)
		}
		return answer, nil
	})
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
