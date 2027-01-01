// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// buildReplyContext 是主聊天拼消息的入口。各层只提供自己的内容，顺序和缓存断点在这里定。
// 权威插件接管时不启动预取，也不混入普通历史、记忆和候选图。
// 网关续接历史后的最终顺序见下方 assembleReplyTranscript，本轮正文见 renderReplyTurn。
func (r *Runtime) buildReplyContext(ctx context.Context, event MessageEvent, in *replyContextInput) (*replyContext, error) {
	gateway := in.registry != nil && chatGatewayActive(ctx)
	out := &replyContext{
		event: event, dependencyIndex: -1,
		chatIn: gateway && len(backlogReplyTurnFromContext(ctx)) == 0 && event.chatInReply,
	}

	// 1. 人设和稳定历史。当前轮的补充消息单独渲染，不在历史里重复。
	head, stableTail, tail := r.replySystemSections(event, in, gateway)
	messages := []llm.Message{{Role: llm.RoleSystem, Content: head, Priority: llm.MessagePrioritySystem}}
	var candidates []proactiveReplyCandidate
	var threadState string
	if in.preload != nil {
		in.preload.wait()
		threadState = in.preload.threadState
		candidates = r.replyTurnCandidates(ctx)
		out.chatIn = out.chatIn && optionalChatIn(event, in.cfg, candidates)
		history, dependency, lateMediaNotes := r.replyHistoryContext(ctx, event, in, gateway, candidates)
		out.dependency = dependency
		messages = append(messages, history...)
		messages = markStablePromptPrefix(messages)
		if lateMediaNotes != "" {
			var sourceIDs []string
			for _, m := range history {
				sourceIDs = append(sourceIDs, m.HistorySourceIDs...)
			}
			messages = append(messages, llm.Message{
				HistorySourceIDs: sourceIDs,
				Role:             llm.RoleUser,
				Content:          lateMediaNotes,
				Priority:         llm.MessagePriorityMemory,
				AtomicText:       true,
				Transient:        true,
			})
		}
	}

	// 2. 每轮变化的背景和系统尾部。
	reference := r.semanticReferenceContextBlock(ctx, event)
	background, threadUsage, recompressed := r.replyBackground(ctx, event, in, gateway, reference)
	messages = append(messages, background...)
	messages = appendStableTail(messages, stableTail)
	if tail != "" {
		messages = append(messages, trailingReplySystem(tail))
	}

	// 3. 同轮追发、候选图和引用来源。保留候选图的位置，视觉拒答时只替换这几条。
	turn, rendered := r.replyTurnMessages(ctx, event, in, candidates, out.chatIn)
	messages = append(messages, turn...)
	if images := r.senderDependencyMessages(ctx, event, out.dependency); len(images) > 0 {
		out.dependencyIndex, out.dependencyCount = len(messages), len(images)
		messages = append(messages, images...)
	}
	sources := r.semanticReferenceContext(ctx, event)
	if source := semanticReferenceContextMessage(sources); !runtimeLLMMessageEmpty(source) {
		source.HistorySourceIDs = eventSemanticSourceMessageIDs(event)
		messages = append(messages, source)
	}

	// 4. 时钟、待答事项、本轮状态、当前消息（含媒体）和一次性提示。
	current, calendar, err := r.currentReplyMessage(ctx, in, out, gateway, &sources, rendered, messages)
	if err != nil {
		return nil, err
	}
	// 拼当前消息时又收到直接找机器人的补充，或有补充只能接在触发消息正文里：触发消息
	// 不能再挪进聊天记录，不然要回答的话会跟着沉下去。
	if !out.chatIn || len(filterUnrenderedTurnCandidates(out.supplements, rendered)) > 0 {
		for i := range messages {
			if messages[i].ContextGroup == transcriptChatGroup {
				messages[i].ContextGroup = transcriptTurnGroup
			}
		}
	}
	if calendar.Content != "" {
		messages = append(messages, calendar)
	}
	if carry := r.replyCarryNote(ctx, in, out); carry != "" {
		messages = append(messages, trailingReplySystem("<burst_carry>\n"+carry+"\n</burst_carry>"))
	}
	mood := r.moodStatusForConfig(in.cfg, event.ProfileID)
	if status := turnStatusMessage(ctx, in.registry, mood, threadState, retiredSocialFeatureStatus(in.text)); status.Content != "" {
		messages = append(messages, status)
	}
	messages = append(messages, current)
	if hint := r.turnHint(out, gateway, in); hint != "" {
		messages = append(messages, llm.Message{
			Role: llm.RoleUser, Content: hint, Priority: llm.MessagePriorityCurrent,
			Transient: true, AtomicText: true,
		})
	}

	out.messages = messages
	r.recordTemporaryMemoryContext(ctx, out.event, in.cfg, messages, in.preload)
	r.recordPromptContextBudget(ctx, out.event, in.cfg, messages, in.history, reference, sources, recompressed, []contextLayerUsage{threadUsage})
	return out, nil
}

// assembleReplyTranscript 是主聊天网关实际发送的消息顺序。transcript_context.go
// 负责算出能续接哪些轮次、哪些资料要更新，以及失败时回滚到哪里。
//
// images 是最近聊天里的图：能对上本轮聊天记录某一行的，紧跟在那一行后面；对不上的
// 单独成块接在聊天记录后面。当前消息始终排在它们后面。
func assembleReplyTranscript(head, stable []llm.Message, images transcriptImages, transient []llm.Message, human llm.Message, tail []llm.Message) []llm.Message {
	out := append([]llm.Message(nil), head...)
	// 常驻块紧跟 system：系统那几段并成一条接在开头的 system 后面，资料那几段并成一条
	// user（来自群聊记忆，只当资料，不升成 system）。
	var stableSystem, stableData []string
	for _, message := range stable {
		if message.Role == llm.RoleSystem {
			stableSystem = append(stableSystem, message.Content)
		} else {
			stableData = append(stableData, message.Content)
		}
	}
	if len(stableSystem) > 0 {
		out = append(out, llm.Message{Role: llm.RoleSystem, Content: strings.Join(stableSystem, "\n\n"), Priority: llm.MessagePrioritySystem})
	}
	if len(stableData) > 0 {
		out = append(out, llm.Message{Role: llm.RoleUser, Content: "# " + replyStableTitle + "\n" + strings.Join(stableData, "\n\n"), Priority: llm.MessagePriorityMemory, AtomicText: true})
	}
	// 本轮才有的块（日历、本轮状态、会话便签、记忆线索）每轮都变。「# 最近消息」逐轮只往
	// 后追加，是整条请求里最长的可复用前缀，所以先单独发一条，本轮块接在它后面，当前消息
	// 仍是最后一条 user。12-19 生产上本轮块夹在常驻资料和聊天记录之间，主回复每轮只
	// 命中人设和工具那 12K，聊天记录全按未缓存计费。
	//
	// 召回和补录的旧消息也单独一条。12-21 生产上它们和当前消息挤在同一条 user 里，别人
	// 几小时前的一句「怎么办」紧挨着当前消息，像是这次要答的问题。
	background := slices.ContainsFunc(human.TextSections, func(section llm.TextSection) bool {
		return section.Title == replyBackgroundTitle
	})
	if len(transient) > 0 || background || !images.empty() {
		recent, rest, ok := cutReplySection(human, replyRecentTitle)
		if ok && recent.Content != "# "+replyRecentTitle {
			recent.Priority = llm.MessagePriorityRecentHistory
			recent.Parts = images.recentParts()
			out = append(out, recent)
			human = rest
		} else if ok {
			human = rest // 还没有聊天记录，空标题不用发
		}
	}
	if images.block != nil {
		out = append(out, *images.block)
	}
	out = append(out, transient...)
	if recalled, rest, ok := cutReplySection(human, replyBackgroundTitle); ok {
		out = append(out, recalled)
		human = rest
	}
	out = append(out, human)
	return append(out, tail...)
}

// cutReplySection 从 renderReplyTurn 排好的正文里拆出开头那一节，标题不符或后面没有
// 别的内容时不拆。图片留在后一条，和拆之前一样排在全部文字后面。
func cutReplySection(human llm.Message, title string) (llm.Message, llm.Message, bool) {
	sections := human.TextSections
	if len(sections) < 2 || sections[0].Title != title || sections[0].Line != 0 {
		return llm.Message{}, human, false
	}
	cut := sections[1].Line
	lines := strings.SplitAfter(human.Content, "\n")
	if cut <= 0 || cut >= len(lines) {
		return llm.Message{}, human, false
	}
	section := llm.Message{
		Role: llm.RoleUser, Priority: human.Priority, AtomicText: true,
		Content:      strings.TrimRight(strings.Join(lines[:cut], ""), "\n"),
		TextSections: []llm.TextSection{sections[0]},
	}
	rest := human
	rest.Content = strings.Join(lines[cut:], "")
	rest.TextSections = make([]llm.TextSection, 0, len(sections)-1)
	for _, section := range sections[1:] {
		section.Line -= cut
		rest.TextSections = append(rest.TextSections, section)
	}
	if len(rest.Parts) > 0 {
		rest.Parts = append([]llm.ContentPart(nil), rest.Parts...)
		if rest.Parts[0].Type == llm.ContentPartText {
			rest.Parts[0].Text = rest.Content
		}
	}
	return section, rest, true
}

const (
	replyStableTitle     = "常驻资料"
	replyRecentTitle     = "最近消息"
	replyBackgroundTitle = "记忆与背景"
	replyHintsTitle      = "提示"
	replyLastTitle       = "最后消息"
)

// renderReplyTurn 统一排版本轮的 user 正文。只记录模板生成的标题，聊天正文也可能有同名标题。
func renderReplyTurn(lastText string, lines, background, hints []string) llm.Message {
	var b strings.Builder
	sections := make([]llm.TextSection, 0, 4)
	line := 0
	write := func(title, body string) {
		if b.Len() > 0 {
			b.WriteString("\n\n")
			line += 2
		}
		sections = append(sections, llm.TextSection{Title: title, Line: line})
		b.WriteString("# " + title + "\n")
		b.WriteString(body)
		line += 1 + strings.Count(body, "\n")
	}
	write(replyRecentTitle, strings.Join(lines, "\n\n"))
	if len(background) > 0 {
		write(replyBackgroundTitle, "<recalled_context>\n"+strings.Join(background, "\n\n")+"\n</recalled_context>")
	}
	if len(hints) > 0 {
		write(replyHintsTitle, strings.Join(hints, "\n\n"))
	}
	write(replyLastTitle, lastText)
	return llm.Message{Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent, Content: b.String(), TextSections: sections}
}

type replyContextInput struct {
	cfg                  BotConfig
	text                 string
	relationship         RelationshipPolicy
	proactive            bool
	history, chatHistory []MessageEvent
	plugins              []PluginResponse
	registry             *agent.ToolRegistry
	preload              *promptContextPreload
	previous             *replyTurnRecord
	grounding            string
	// describeImages 当场要一份描述，最多等 replyImageGroundingWaitBudget。对话模型确认
	// 能收图（imagesConfirmed）且原图附全时不调用。
	describeImages  func(context.Context) asyncImageGrounding
	imagesConfirmed bool
}

type asyncImageGrounding struct {
	segments    []MessageSegment
	description string
}

type replyContext struct {
	event           MessageEvent
	messages        []llm.Message
	dependency      *senderDependencyContext
	dependencyIndex int
	dependencyCount int
	supplements     []proactiveReplyCandidate
	chatIn, poke    bool
}

func (r *Runtime) replySystemSections(event MessageEvent, in *replyContextInput, gateway bool) (head, stableTail, tail string) {
	if gateway {
		head, tail = r.chatGatewaySystemPromptParts(event, in.plugins, in.cfg, in.relationship)
	} else {
		head, tail = r.buildSystemPromptParts(event, in.plugins, in.proactive, in.relationship, in.registry != nil, in.registry, false)
		tail = joinPromptSections(tail, r.replyMentionPrompt(in.cfg, event, in.history))
	}
	tail = joinPromptSections(tail, r.speakerNotePrompt(event))
	return head, stableTail, tail
}

func trailingReplySystem(text string) llm.Message {
	return llm.Message{Role: llm.RoleSystem, Content: text, Priority: llm.MessagePrioritySystem, TrailingSystem: true}
}

// appendStableTail 把尾部的常驻段作为单独一条 system 消息接上，见 stableTail。
func appendStableTail(messages []llm.Message, stableTail string) []llm.Message {
	if strings.TrimSpace(stableTail) == "" {
		return messages
	}
	return append(messages, llm.Message{
		Role:           llm.RoleSystem,
		Content:        stableTail,
		Priority:       llm.MessagePrioritySystem,
		TrailingSystem: true,
		ContextGroup:   transcriptStableGroup + "tail",
	})
}

func (r *Runtime) replyHistoryContext(ctx context.Context, event MessageEvent, in *replyContextInput, gateway bool, turnCandidates []proactiveReplyCandidate) ([]llm.Message, *senderDependencyContext, string) {
	cfg, replyHistory, chatHistory := in.cfg, in.history, in.chatHistory
	var dependency *senderDependencyContext
	// 实体索引和媒体索引排在历史之后、缓存断点之前：它们随窗口滑动才变，放在历史
	// 前面时一变就从第一条断掉整段历史；挪到尾部，变化只断它们自己这一块。
	var indexBlocks []llm.Message
	if index := in.preload.memoryEntityIndex; index != "" {
		indexBlocks = append(indexBlocks, llm.Message{
			Role: llm.RoleUser, Content: index, Priority: llm.MessagePriorityMemory,
			AtomicText: true, ContextGroup: transcriptStableGroup + "entity_index",
			HistorySourceIDs: in.preload.memoryEntitySourceIDs,
		})
	}
	if in.relationship.allowsAgentTools() && !gateway {
		if index := renderDurableMediaIndex(ctx, in.preload.mediaIndex, replyHistory); index != "" {
			indexBlocks = append(indexBlocks, llm.Message{
				Role: llm.RoleUser, Content: index, Priority: llm.MessagePriorityHistory, AtomicText: true,
			})
		}
	}
	turnMessageIDs := make(map[string]bool, len(turnCandidates))
	for _, candidate := range turnCandidates {
		if messageID := strings.TrimSpace(candidate.Event.MessageID); messageID != "" && messageID != event.MessageID {
			turnMessageIDs[messageID] = true
		}
	}
	// 已触发回复就先加载最近上下文里的普通图片，不限发送者；
	// 逐张标明来源作为候选（agent 和非 agent 都一样）。
	// 接话判断和回复准备期间可能又收到补图，不能沿用入站时的旧快照。
	latestEvent := event
	latestEvent.replyHistoryLoaded = false
	latestHistory, _ := r.sessionContextHistory(latestEvent)
	dependencyHistory := mergeMessageHistory(replyHistory, latestHistory, len(replyHistory)+len(latestHistory))
	stableHistory, lateMediaNotes := r.stableGroupHistory(ctx, event, cfg, chatHistory, true, r.withLaterSenderMessages(turnMessageIDs, chatHistory, event))
	// 模型实际可见的历史里只有占位时，不能指望后台识图刚好赶在本轮前完成。
	// 用渲染后的来源键限定补图范围，不从长时记忆或别的会话取图。
	pending := make(map[string]bool)
	// unseen 是还要补原图的那部分。不写描述时占位会一直在，机器人发过言的那几轮已经看过
	// 原图，再按占位补就成了每次回复都重发同一批旧图，所以只补它上次发言之后的。
	unseen := pending
	onceOnly := r.contextImagesStayUndescribed(ctx, cfg)
	if onceOnly {
		unseen = make(map[string]bool)
	}
	visible := stableHistory
	if gateway {
		visible = visible[max(0, len(visible)-transcriptRecentLimit(cfg)):]
	}
	for _, message := range visible {
		if onceOnly && message.Role == llm.RoleAssistant {
			clear(unseen)
			continue
		}
		if message.SourceKey != "" && strings.Contains(message.Content, ">"+historyImageDescriptionPending+"</image>") {
			pending[message.SourceKey] = true
			unseen[message.SourceKey] = true
		}
	}
	botID := firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))
	if images := r.replyDependencyImages(dependencyHistory, event, turnMessageIDs, botID, unseen); len(images) > 0 {
		dependency = &senderDependencyContext{images: images, toolHint: true, pixels: imageTextModeFromContext(ctx) == nil, inline: gateway}
		// 历史行保留占位，不再按轮改写：附了原图还同时看到「尚无缓存描述」的矛盾，
		// 由依赖图块头一句话解释掉，原地改行会在窗口中间断前缀缓存。
		for _, image := range images {
			if pending[messageHistoryDedupeKey(image.Source)] {
				dependency.pendingSources = true
				break
			}
		}
		// 仅合并短时间内的追发。补看历史图片不能取消原消息的回复。
		recent := images
		for len(recent) > 0 && recent[0].Source.Time < event.Time-int64(recentSenderImageWindow/time.Second) {
			recent = recent[1:]
		}
		r.supersedeDependencyImageTurns(ctx, event, recent)
	}
	return append(stableHistory, indexBlocks...), dependency, lateMediaNotes
}

func (r *Runtime) replyBackground(ctx context.Context, event MessageEvent, in *replyContextInput, gateway bool, reference semanticReferencePromptContext) ([]llm.Message, contextLayerUsage, bool) {
	background := pluginContextMessages(ctx, in.plugins)
	if reference.Block != "" {
		background = append(background, llm.Message{Role: llm.RoleUser, Content: reference.Block, Priority: llm.MessagePriorityPlugin, HistorySourceIDs: eventSemanticSourceMessageIDs(event)})
	}
	p := in.preload
	if p == nil {
		return background, contextLayerUsage{}, false
	}
	add := func(text string, priority llm.MessagePriority, transient bool, sourceIDs ...string) {
		if text != "" {
			background = append(background, llm.Message{
				Role: llm.RoleUser, Content: text, Priority: priority, AtomicText: true, Transient: transient,
				HistorySourceIDs: sourceIDs,
			})
		}
	}
	if in.previous != nil && !gateway {
		add(consecutiveReplyContext(*in.previous, event, r.messageSentAt(event)), llm.MessagePriorityPlugin, false)
	}
	add(p.worldBookContext, llm.MessagePriorityMemory, false)
	add(p.selfFactContext, llm.MessagePriorityMemory, false)
	hasWalletTool := false
	if in.registry != nil {
		_, hasWalletTool = in.registry.Get(dianaWalletToolName)
	}
	if !hasWalletTool {
		add(p.walletContext, llm.MessagePriorityMemory, false)
	}
	add(p.notebookContext, llm.MessagePriorityMemory, false)
	// 记忆线索和跨群核对结果只供本轮使用，不能随历史传给下一位发言者。
	add(p.memoryCueContext, llm.MessagePriorityMemory, true, p.memoryCueSourceIDs...)
	add(p.forwardedOpinion, llm.MessagePriorityMemory, true)
	if earlier := renderEarlierHistoryRecall(ctx, event, in.cfg, p.earlierHistory); earlier != "" {
		add(earlier, llm.MessagePriorityMemory, false, historySourceIDs(p.earlierHistory...)...)
	}

	window := r.promptContextWindowTokens(event, in.cfg)
	thread, usage := replyThreadContext(p.sessionThread, window)
	var threadSources []string
	if p.sessionThreadMemory != nil {
		if id := memoryGroupSourceID(event, *p.sessionThreadMemory); id != "" {
			threadSources = []string{id}
		}
	}
	add(thread, llm.MessagePrioritySummary, true, threadSources...)
	add(r.replyLinkPolicyContext(event), llm.MessagePriorityMemory, false)
	const summaryPrefix = "<earlier_summary>\n较早上下文压缩摘要，仅用于理解背景，不要直接回复摘要。\n"
	budget := contextShareBudget(window, compressedSummaryTokenShare) - llm.EstimateTextTokens(summaryPrefix)
	summary, recompressed := r.promptContextSummary(event, p.sessionThread, budget)
	if summary != "" {
		add(summaryPrefix+summary+"\n</earlier_summary>", llm.MessagePrioritySummary, false)
	}
	return background, usage, recompressed
}

func replyThreadContext(sessionThread string, window int64) (string, contextLayerUsage) {
	var threadUsage contextLayerUsage
	if thread := strings.TrimSpace(sessionThread); thread != "" {
		threadBudget := sessionThreadBudget(window) - llm.EstimateTextTokens(sessionThreadPromptPrefix)
		// 便签只有一条，没有排序阶段：候选就是它本身，装不下只会被截短。
		threadUsage = contextLayerUsage{
			Layer:           "session_thread",
			Budget:          threadBudget,
			CandidateItems:  1,
			CandidateTokens: llm.EstimateTextTokens(thread),
			RankedItems:     1,
			RankedTokens:    llm.EstimateTextTokens(thread),
			Reason:          contextLayerReasonFits,
		}
		if thread = fitSessionThreadToBudget(thread, threadBudget); thread != "" {
			threadUsage.SelectedItems = 1
			threadUsage.SelectedTokens = llm.EstimateTextTokens(thread)
			if threadUsage.SelectedTokens < threadUsage.CandidateTokens {
				threadUsage.Reason = contextLayerReasonBudget
			}
			return sessionThreadPromptPrefix + thread + sessionThreadPromptSuffix, threadUsage
		}
	}
	return "", threadUsage
}

func (r *Runtime) replyTurnMessages(ctx context.Context, event MessageEvent, in *replyContextInput, turnCandidates []proactiveReplyCandidate, chatIn bool) ([]llm.Message, map[string]bool) {
	cfg, replyHistory := in.cfg, in.history
	var messages []llm.Message
	renderedTurnIDs := make(map[string]bool, len(turnCandidates))
	for _, candidate := range turnCandidates {
		mid := strings.TrimSpace(candidate.Event.MessageID)
		if mid == "" || mid == event.MessageID || renderedTurnIDs[mid] {
			continue
		}
		candidateEvent := r.prepareHistoricalEventImages(ctx, candidate.Event)
		candidateEvent = r.enrichAtMentionNames(ctx, candidateEvent, replyHistory...)
		// Supplements can fall outside replyHistory or arrive after its
		// privacy scope was created. Register the actual rendered event
		// before exposing its sender identity to the provider.
		if scope := identityPrivacyScopeFromContext(ctx); scope != nil {
			scope.registerEvent(candidateEvent)
		}
		skippedImages := unavailableImageSegmentCount(candidateEvent.Segments)
		candidateEvent = eventWithAvailableImages(candidateEvent)
		candidateText := proactiveTurnPromptText(candidateEvent, candidate.Text, chatIn, cfg.PromptOverrides)
		if imageTextModeFromContext(ctx) == nil && hasImageSegment(candidateEvent.Segments) {
			if description := r.messageImageDescriptionText(ctx, candidateEvent); description != "" {
				candidateText += "\n" + cfg.prompt(promptImageGroundingSpec) + "\n" + description
			} else if r.contextImagesStayUndescribed(ctx, cfg) {
				r.enqueueHistoryImageDescriptionsWithPolicy(withoutPlainImages(candidateEvent), true, true)
			} else {
				r.enqueueHistoryImageDescriptionsWithPolicy(candidateEvent, true, true)
			}
		}
		if skippedImages > 0 {
			candidateText += fmt.Sprintf("\n【图片读取提示】该条历史补充中有 %d 张图片已失效并被单独跳过，不要推测其内容。", skippedImages)
		}
		turnMessage, turnImagesComplete := llmMessageFromEventWithImagesForContextDetailed(
			withPromptOverrides(ctx, cfg.PromptOverrides),
			candidateEvent,
			candidateText,
			nil,
		)
		if !turnImagesComplete {
			continue
		}
		turnMessage.Priority = llm.MessagePriorityCurrent
		turnMessage.ContextGroup = transcriptTurnGroup
		if chatInTurnAsHistory(chatIn, cfg.PromptOverrides) {
			turnMessage.ContextGroup = transcriptChatGroup
		}
		turnMessage.HistoryTime = candidateEvent.Time
		turnMessage.SourceKey = messageHistoryDedupeKey(candidateEvent)
		turnMessage.HistorySourceIDs = historySourceIDs(candidateEvent)
		if runtimeLLMMessageEmpty(turnMessage) {
			continue
		}
		messages = append(messages, turnMessage)
		renderedTurnIDs[mid] = true
	}
	return messages, renderedTurnIDs
}

func (r *Runtime) currentReplyMessage(ctx context.Context, in *replyContextInput, out *replyContext, gatewayMode bool, sources *semanticReferenceContext, renderedTurnIDs map[string]bool, messages []llm.Message) (llm.Message, llm.Message, error) {
	cfg, event, cleanText := in.cfg, out.event, in.text
	var calendar llm.Message
	// 显式引用和语义引用都优先附原图，已在前面消息里出现的图片只发一次。
	semanticImages, skippedSemanticImages, semanticImageErr := r.semanticReferenceImageURLsDetailed(ctx, event)
	if semanticImageErr != nil {
		return llm.Message{}, calendar, semanticImageErr
	}
	contextImageURLs := semanticImages
	sources.AttachedImageCount = len(semanticImages)
	if skippedSemanticImages > 0 {
		event.imageContextNotice = fmt.Sprintf("有 %d 张历史来源图片已失效并被跳过；不要推测这些图片的内容。", skippedSemanticImages)
	}
	contextImageURLs = appendUniqueStrings(contextImageURLs, pluginImageURLs(in.plugins)...)
	var attachedImageSources []string
	var contextImagesComplete bool
	contextImageURLs, attachedImageSources, contextImagesComplete = loadLLMImageURLsWithSources(ctx, contextImageURLs)
	if !contextImagesComplete {
		event.imageContextNotice = "有历史或插件来源图片已失效并被单独跳过；不要推测这些图片的内容。"
	}
	contextImageURLs = withoutMessageImageURLs(contextImageURLs, messages)
	var replyNow time.Time
	if boolValue(cfg.PromptInjectTime, true) {
		replyNow = r.replyClockNow(cfg, event)
	}
	// 只取一次快照：媒体和文字用同一批补充，且读到的这批记成本版已覆盖。
	out.supplements = r.directReplySupplementsForPrompt(ctx)
	backlog := backlogReplyTurnFromContext(ctx)
	media := append(append([]proactiveReplyCandidate(nil), out.supplements...), backlog...)
	sourcesForMedia := directReplySupplementEvents(media)
	if gatewayMode {
		// 已经单独渲染的图片跟随各自的消息排序，别再按补充到达顺序挂到触发图后面。
		// 视频、语音等仍需当前消息处理，迟到或没有单独渲染的图片也在这里兜底。
		for i, source := range sourcesForMedia {
			if renderedTurnIDs[strings.TrimSpace(source.MessageID)] {
				sourcesForMedia[i].Segments = slices.DeleteFunc(slices.Clone(source.Segments), func(s MessageSegment) bool { return s.Type == "image" })
			}
		}
	}
	messageEvent := attachInboundTurnMedia(event, sourcesForMedia)
	currentAnnotation := promptAnnotation{
		BotID:        firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount)),
		WakeGuidance: cfg.prompt(promptWakeOnlySpec),
		TriggerWords: cfg.GroupTriggers,
		Overrides:    cfg.PromptOverrides,
		Now:          replyNow,
	}
	var currentText string
	if gatewayMode {
		if !replyNow.IsZero() {
			calendar = chatGatewayCalendar(chatGatewayMessageTime(event, replyNow))
		}
		currentText = chatGatewayCurrentMessageText(event, cleanText, *sources, currentAnnotation)
	} else {
		currentText = currentPromptTextWithSemanticContext(event, cleanText, *sources, currentAnnotation)
	}
	unrenderedSupplements := filterUnrenderedTurnCandidates(out.supplements, renderedTurnIDs)
	unrenderedBacklog := filterUnrenderedTurnCandidates(backlog, renderedTurnIDs)
	// 拼独立消息之后还可能收到直接找机器人的补充。
	out.chatIn = out.chatIn && optionalChatIn(event, cfg, out.supplements)
	currentText = updatedReplyRequestText(currentText, r.pendingReplyRequestContexts(unrenderedSupplements, event), out.chatIn)
	currentText = backlogReplyRequestText(currentText, event, unrenderedBacklog)
	// 只为「确实没取到原图」的引用来源补一句文字摘要；原图已经附上的不再重复描述，
	// 否则模型会同时看到图和一句「尚无缓存描述」，自相矛盾。
	if reference := r.agentCurrentHistoricalImageReference(ctx, event, replyImageSources(ctx, messageEvent, attachedImageSources, contextImageURLs)); reference != "" {
		currentText += "\n\n" + reference
	}
	if annotation := r.avatarMatchAnnotation(ctx, event); annotation != "" {
		currentText += "\n\n" + annotation
	}
	if captionedImageNoteApplies(event) {
		currentText += "\n\n" + cfg.prompt(promptNoteCaptionedImageSpec)
	}
	currentMessage, currentImageFailures := llmMessageFromEventWithVideoFramesDiagnostics(withPromptOverrides(ctx, cfg.PromptOverrides), messageEvent, currentText, contextImageURLs)
	if len(currentImageFailures) > 0 {
		return llm.Message{}, calendar, newImageMediaUnavailableError(currentImageFailures)
	}
	if voiceCfg, enabled := r.voiceSTTConfigForEvent(ctx, event); enabled {
		voiceParts, notice := r.voiceSourceAnalysisParts(ctx, messageEvent, cleanText, voiceCfg)
		if notice != "" {
			currentMessage = appendLLMMessageText(currentMessage, notice)
		}
		if len(voiceParts) > 0 {
			if len(currentMessage.Parts) == 0 && strings.TrimSpace(currentMessage.Content) != "" {
				currentMessage.Parts = append(currentMessage.Parts, llm.ContentPart{Type: llm.ContentPartText, Text: currentMessage.Content})
			}
			currentMessage.Parts = append(currentMessage.Parts, voiceParts...)
		}
	}

	currentMessage = in.appendImageGrounding(ctx, &event, currentMessage)
	currentMessage.Priority = llm.MessagePriorityCurrent
	currentMessage.HistoryTime = event.Time
	currentMessage.SourceKey = messageHistoryDedupeKey(event)
	if gatewayMode && event.Kind == EventKindGroup {
		// 当前触发本身按原规则处理；它引用的旧消息则与历史一样受撤回限制。
		ids := appendReferenceIDs(nil, event)
		for _, item := range sourcesForMedia {
			ids = appendReferenceIDs(ids, item)
		}
		if len(ids) > 0 {
			currentMessage.HistorySourceIDs = ids
			source := event
			source.Quoted, source.recentTextReference = nil, nil
			setEventSemanticSourceMessageIDs(&source, nil)
			source.Segments = nil
			plain := chatGatewayCurrentMessageText(source, cleanText, semanticReferenceContext{}, currentAnnotation)
			plain = updatedReplyRequestText(plain, r.pendingReplyRequestContexts(withoutSupplementQuotes(unrenderedSupplements), event), out.chatIn)
			currentMessage.ContentWithoutHistory = backlogReplyRequestText(plain, event, withoutSupplementQuotes(unrenderedBacklog))
		}
	}
	out.event = event
	return currentMessage, calendar, nil
}

// annotateReplyMessage 在当前消息里只写一次来源计数、媒体状态、重试说明和引用。
// 主聊天也标注单条来源，直连模式仅在多条来源时说明数量。
func annotateReplyMessage(text string, event MessageEvent, sourceContext semanticReferenceContext, overrides PromptOverrides, showSources bool) string {
	if showSources {
		counts := map[string]string{
			"sources":      itoa(sourceContext.RequestedSourceCount),
			"text_sources": itoa(sourceContext.TextSourceCount),
			"images":       itoa(sourceContext.AttachedImageCount),
			"missing":      itoa(sourceContext.MissingSourceCount),
		}
		switch {
		case sourceContext.TextSourceCount > 0 && sourceContext.AttachedImageCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesTextImagesSpec, counts)
		case sourceContext.AttachedImageCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesImagesSpec, counts)
		case sourceContext.TextSourceCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesTextSpec, counts)
		default:
			text += "\n\n" + overrides.render(promptNoteSourcesRecordsSpec, counts)
		}
		if sourceContext.MissingSourceCount > 0 {
			text += overrides.render(promptNoteSourcesMissingSpec, counts)
		}
	}
	if notice := strings.TrimSpace(event.imageContextNotice); notice != "" {
		text += "\n\n【媒体状态】" + notice
	}
	if notice := strings.TrimSpace(event.retryNotice); notice != "" {
		text += "\n\n【重试】" + notice
	}
	quotedCoveredBySemanticBlock := event.Quoted != nil && event.Quoted.Semantic && len(eventSemanticSourceMessageIDs(event)) > 0
	if quoted := eventQuotePromptText(event); quoted != "" && !quotedCoveredBySemanticBlock {
		text += "\n\n" + quoted
	}
	if reference := recentTextReferencePrompt(event.recentTextReference); reference != "" {
		text += "\n\n" + reference
	}
	return segmentAtTags(text, event.Segments)
}

// replyImagesAttached 报告这条消息和它引用的图是不是都作为原图附上了，动图、表情也算。
func replyImagesAttached(event MessageEvent, message llm.Message) bool {
	segments := event.Segments
	if event.Quoted != nil {
		segments = append(append([]MessageSegment(nil), segments...), event.Quoted.Segments...)
	}
	count := imageSegmentCount(segments)
	return count > 0 && len(availableImageURLs(segments)) == count && llmMessageImagePartCount(message) >= count
}

func (in *replyContextInput) appendImageGrounding(ctx context.Context, event *MessageEvent, currentMessage llm.Message) llm.Message {
	// 仅摘要模式下描述已经替换原图写进消息里了。
	if imageTextModeFromContext(ctx) != nil {
		return currentMessage
	}
	currentImageGrounding := in.grounding
	if currentImageGrounding == "" && in.describeImages != nil && !(in.imagesConfirmed && replyImagesAttached(*event, currentMessage)) {
		res := in.describeImages(ctx)
		if len(res.segments) > 0 {
			event.Segments = res.segments
		}
		currentImageGrounding = strings.TrimSpace(res.description)
		if currentImageGrounding != "" {
			event.replyAuditImageContext = currentImageGrounding
		}
	}
	if currentImageGrounding != "" {
		// 审核仍用上面收集的描述。原图齐全时让主回复直接看图，避免重复注入视觉模型的措辞。
		// 引用图和补充媒体也可能占用图片段，不能仅凭有附件就丢掉缺图的描述。
		images := historicalStillImageSegments(*event)
		if len(images) > 0 && llmMessageImagePartCount(currentMessage) >= len(images) && len(availableImageURLs(images)) == len(images) {
			return currentMessage
		}
		return appendLLMMessageText(currentMessage, in.cfg.prompt(promptImageGroundingSpec)+"\n"+currentImageGrounding)
	}
	if notice := imageFailureNotice(*event, llmMessageHasImagePart(currentMessage), in.cfg); notice != "" {
		return appendLLMMessageText(currentMessage, notice)
	}
	return currentMessage
}

func (r *Runtime) replyCarryNote(ctx context.Context, in *replyContextInput, out *replyContext) string {
	event, cfg, replyHistory := out.event, in.cfg, in.history
	// 戳一戳没有正文，不能接管上一条消息，也不能按被戳时的历史把排队期间
	// 已经答完的问题再标成待答。普通连发点名的和接管的仍是同一批。
	out.poke = isPokeHistoryEvent(event)
	var carryNote string
	if !out.poke {
		event.carryOver, event.carryOverSet = r.claimCarryOver(ctx, event, replyHistory), true
		// 旁听时连发原话已经在最近消息里，不再列成待答问题。
		out.chatIn = out.chatIn && optionalChatIn(event, cfg, nil)
		if !out.chatIn {
			carryNote = turnCarryOverNote(cfg, event, replyHistory)
		}
	}
	event.replyQuoteCandidates = r.replyQuoteCandidates(ctx, event)

	out.event = event
	return carryNote
}

func (r *Runtime) turnHint(out *replyContext, gateway bool, in *replyContextInput) string {
	if out.poke && gateway {
		return r.pokeTurnHint(out.event, in.history, in.cfg)
	}
	if out.chatIn {
		return chatInTurnStatus
	}
	return ""
}

// 开始搜索时，拼消息时还在排队的图片可能已有识图结果。只取本轮的图，
// 不等待、不重新识图，也不把聊天记录或先前猜测交给搜索工具。
func (r *Runtime) lookupImageNotes(ctx context.Context, event MessageEvent) func(context.Context) string {
	if imageTextModeFromContext(ctx) != nil || r.recallImageDescriptionStore() == nil {
		return nil
	}
	media := attachInboundTurnMedia(event, directReplySupplementEvents(r.replyTurnCandidates(ctx)))
	if !hasImageSegment(media.Segments) {
		return nil
	}
	return func(callCtx context.Context) string {
		return r.messageImageDescriptionText(callCtx, media)
	}
}
