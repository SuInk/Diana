// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ReplyDecorationMode 描述群聊回复的装饰件（引用原消息、@ 发送者）由谁决定。
// 布尔开关只能表达「每条都带」或「一条都不带」，两种极端都不像真人：真人只在
// 需要指向具体某条消息或需要点名时才引用和 @。auto 把这个判断交给模型自己。
type ReplyDecorationMode string

const (
	// ReplyDecorationOn 每条群聊回复都带上该装饰件。
	ReplyDecorationOn ReplyDecorationMode = "on"
	// ReplyDecorationOff 永不带该装饰件。
	ReplyDecorationOff ReplyDecorationMode = "off"
	// ReplyDecorationAuto 运行时不自动添加，由模型在正文里自行写出引用标记或 @。
	ReplyDecorationAuto ReplyDecorationMode = "auto"
)

// normalizeReplyDecorationMode 归一化装饰件模式，没写就按 auto 处理——和
// DefaultBotConfig 的默认值保持一致，免得同一份没填的配置在两条路径上得到
// 两种行为。
func normalizeReplyDecorationMode(mode ReplyDecorationMode) ReplyDecorationMode {
	switch ReplyDecorationMode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case ReplyDecorationOff:
		return ReplyDecorationOff
	case ReplyDecorationOn:
		return ReplyDecorationOn
	default:
		return ReplyDecorationAuto
	}
}

// replyReferenceMode 返回本次生效的引用模式，未归一化的配置也能安全读取。
func replyReferenceMode(cfg BotConfig) ReplyDecorationMode {
	return normalizeReplyDecorationMode(cfg.ReplyReferenceMode)
}

// mentionUserMode 返回本次生效的 @ 模式，未归一化的配置也能安全读取。
func mentionUserMode(cfg BotConfig) ReplyDecorationMode {
	return normalizeReplyDecorationMode(cfg.MentionUserMode)
}

// replyDecorationPrompt 在 auto 模式提供引用候选，在 on/off 模式禁止模型生成引用。
// 返回值可能包含当前消息 ID，因此和实时时钟一样只能作为尾部独立 system 消息注入，
// 不能拼进人设提示词——否则那段最长的前缀每条消息都会失效一次。
// pendingEarlierMessageWindow 限定「连发」的判定窗口。隔了几分钟的两条消息
// 是两个话题,不该被绑在一轮里点名承接。
const pendingEarlierMessageWindow = 3 * time.Minute
const autoReplyReferenceBacklogMessages = 3

// autoReferenceBackloggedReply 判断生成期间群聊是否已经向后滚动太多。这里直接读
// 会话内存，不走给 LLM 用的历史条数上限；否则恰好在最拥挤、最需要引用时，触发
// 消息反而可能已被裁出上下文而判定失败。
func (r *Runtime) autoReferenceBackloggedReply(event MessageEvent) bool {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.MessageID) == "" {
		return false
	}
	r.mu.RLock()
	history := append([]MessageEvent(nil), r.history[sessionKey(event)]...)
	r.mu.RUnlock()
	found, newer := false, 0
	for _, item := range history {
		if !found {
			found = strings.TrimSpace(item.MessageID) == strings.TrimSpace(event.MessageID)
			continue
		}
		if !item.Outbound && !isNarrationHistoryEvent(item) && strings.TrimSpace(item.MessageID) != "" {
			newer++
			if newer >= autoReplyReferenceBacklogMessages {
				return true
			}
		}
	}
	// 正在生成的触发消息理论上会留在内存历史里；仍给恢复现场和极端裁剪留一个
	// 次序兜底，避免“越积压越不引用”。
	if !found {
		newer = 0
		for _, item := range history {
			if item.Outbound || isNarrationHistoryEvent(item) || strings.TrimSpace(item.MessageID) == "" {
				continue
			}
			if event.Time > 0 && item.Time >= event.Time && item.MessageID != event.MessageID {
				newer++
				if newer >= autoReplyReferenceBacklogMessages {
					return true
				}
			}
		}
	}
	return false
}

// replyQuoteCandidates 是这一轮回复可以挂引用的消息，按时间从旧到新：触发消息本身，
// 加上同一个人追发并进这一轮、还没撤回的补充。auto 档把它们都列给模型，让模型挑回复
// 第一句接的那条；以前只给最晚一条，可回复第一句接的常是更早那句（生产 2026-11-12：
// 「你也是」之后追发「欲火焚身」和一张贴纸，回复「这还差不多」接的是「你也是」，
// 引用却只能挂在贴纸上）。
//
// 只有表情、没有文字的补充不当候选：那多半只是个反应，引用挂在表情下面，读的人会以为
// 在回那张表情。
func (r *Runtime) replyQuoteCandidates(ctx context.Context, event MessageEvent) []MessageEvent {
	candidates := []MessageEvent{event}
	for _, supplement := range r.directReplySupplements(ctx) {
		item := supplement.Event
		if strings.TrimSpace(item.MessageID) == "" || r.inboundTriggerRecalled(item) {
			continue
		}
		if strings.TrimSpace(historyPlainText(item)) == "" && !pendingEarlierImageOnly(item) {
			continue
		}
		candidates = append(candidates, item)
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].Time < candidates[j].Time })
	return candidates
}

// replyAnchorEvent 是 on 档程序自动引用时挂的那条：候选里最晚的一条。程序不看回复
// 内容，只能按回复回答的是合并后的整轮来挂（生产 2026-11-03：「我听到了」之后连发
// 四条点评 opus，回复讲 opus，引用的却是「我听到了」）。
func (r *Runtime) replyAnchorEvent(ctx context.Context, event MessageEvent) MessageEvent {
	candidates := r.replyQuoteCandidates(ctx, event)
	return candidates[len(candidates)-1]
}

// replyQuoteCandidateLimit 是 auto 档提示词里最多列几条引用候选，多了只留最晚的几条。
const replyQuoteCandidateLimit = 5

// replyQuoteCandidateSnippetRunes 是候选摘录的长度，够认出是哪句就行。
const replyQuoteCandidateSnippetRunes = 30

// replyQuoteCandidateLines 把可选的引用目标写成「标记：「摘录」」一行一条，交给模型挑。
func replyQuoteCandidateLines(platform string, candidates []MessageEvent) []string {
	if len(candidates) > replyQuoteCandidateLimit {
		candidates = candidates[len(candidates)-replyQuoteCandidateLimit:]
	}
	lines := make([]string, 0, len(candidates))
	for _, item := range candidates {
		id := strings.TrimSpace(item.MessageID)
		if !replyMarkerIDAcceptable(platform, id) {
			continue
		}
		snippet := truncateRunes(strings.Join(strings.Fields(historyPlainText(item)), " "), replyQuoteCandidateSnippetRunes)
		if snippet == "" {
			snippet = "[图片]"
		}
		lines = append(lines, "- "+replyMarkerFor(id)+"：「"+snippet+"」")
	}
	return lines
}

// pendingEarlierMessagesLimit 是一轮最多点名承接几条连发。
const pendingEarlierMessagesLimit = 3

// pendingEarlierMessages 找出发送者紧挨着当前消息之前、机器人还没回过的那几条，最多
// limit 条，按时间从旧到新排。追发合并或连发交接之后回复只有一条，视觉上没有任何锚点
// 指向前面几条，发的人会觉得被跳过了；找到之后提示模型先承接它们。遇到别人发言、
// 机器人发言或者一条既没字也没图的消息就停，不算连发。
//
// 只发了一张图、没有文字的那条也算：图文合并去掉以后，「先发图、再说话」是两条
// 消息，前一条正是这种。表情不算，那多半只是个反应。
func pendingEarlierMessages(history []MessageEvent, event MessageEvent, limit int, configs ...BotConfig) []MessageEvent {
	if limit <= 0 {
		return nil
	}
	var cfg BotConfig
	if len(configs) > 0 {
		cfg = configs[0]
	}
	currentID := strings.TrimSpace(event.MessageID)
	var picked []MessageEvent
	anchorTime := event.Time
	// 从当前消息在历史里的位置往前看。几条消息并发处理时，历史末尾可能是比当前这条
	// 更晚到的消息，它不是「之前连发没回的」。
	start := len(history) - 1
	if currentID != "" {
		for index := len(history) - 1; index >= 0; index-- {
			if strings.TrimSpace(history[index].MessageID) == currentID {
				start = index - 1
				break
			}
		}
	}
	for index := start; index >= 0; index-- {
		item := history[index]
		if strings.TrimSpace(item.MessageID) == currentID && currentID != "" {
			continue
		}
		// 回复用的历史未必含当前这条；比它晚到的消息同样不算。
		if event.Time > 0 && item.Time > event.Time {
			continue
		}
		if item.crossGroupContext || isNarrationHistoryEvent(item) {
			continue
		}
		// 紧挨着的上一条不是同一个人的入站消息,就没有「连发未回」这回事。
		if item.Outbound || strings.TrimSpace(item.UserID) != strings.TrimSpace(event.UserID) {
			break
		}
		if anchorTime > 0 && item.Time > 0 && anchorTime-item.Time > int64(pendingEarlierMessageWindow/time.Second) {
			break
		}
		// 回复别人或 @ 别人的那条是在跟别人聊，紧跟在它后面、同样没点名机器人的追发
		// 也是那段对别人说的话（生产 2026-11-28：「@Griseo 帮我调教下」后紧跟
		// 「我把仓库权限给你」），一并舍弃；若后面已有明确点名或回复机器人的消息，则从那条起保留。
		if addressedToOther(item, cfg) {
			for len(picked) > 0 && !addressedToSelf(picked[len(picked)-1], cfg) {
				picked = picked[:len(picked)-1]
			}
			break
		}
		if strings.TrimSpace(historyPlainText(item)) == "" && !pendingEarlierImageOnly(item) {
			break
		}
		picked = append(picked, item)
		if item.Time > 0 {
			anchorTime = item.Time
		}
	}
	if len(picked) > limit {
		picked = picked[:limit]
	}
	for left, right := 0, len(picked)-1; left < right; left, right = left+1, right-1 {
		picked[left], picked[right] = picked[right], picked[left]
	}
	return picked
}

// addressedToOther 判断这条消息是不是在回复或 @ 机器人以外的人，且没有同时 @ 机器人。
func addressedToOther(item MessageEvent, cfg BotConfig) bool {
	addressing := addressingForEvent(item, cfg)
	if addressing.MentionsSelf || addressing.ReplyTarget == "self" {
		return false
	}
	return addressing.ReplyTarget == "other" || addressing.MentionsOther
}

// addressedToSelf 判断这条连发消息本身是否明确指向机器人（@、引用、ToMe 或命中触发称呼）。
func addressedToSelf(item MessageEvent, cfg BotConfig) bool {
	addressing := addressingForEvent(item, cfg)
	if addressing.MentionsSelf || addressing.ReplyTarget == "self" || item.ToMe {
		return true
	}
	if len(cfg.GroupTriggers) > 0 && len(matchedGroupAliases(item, cfg, item.RawMessage)) > 0 {
		return true
	}
	return false
}

// pendingEarlierImageOnly 判断这条没有文字的消息是不是一条正经的图(不是表情)。
func pendingEarlierImageOnly(item MessageEvent) bool {
	for _, segment := range item.Segments {
		if dependencyImageCandidate(segment, nil) {
			return true
		}
	}
	return false
}

// botFollowUpWindow 限定「紧接着的下一句」的判定窗口。隔了几分钟再问就是重新
// 起了个话头,不该按补充处理。
const botFollowUpWindow = 3 * time.Minute

// botJustAnsweredSender 判断机器人上一句说的就是在回这个人:历史里最新的一条是
// 机器人的发言,而它前面紧挨着的入站消息来自当前发言者。这一轮就是同一段对话的
// 下一句,不是新开一个话头。
//
// 这件事运行时算得出来,别让模型从一段排好序的文本里猜(和 otherSpeakersBefore
// 同一个理由)。
//
// 这一档只管「上一条已经回完了」的情况。上一条还在生成中时历史里本来就没有它,
// 那属于另一条路:新来的直呼会把还没开口的那一轮打断(inboundTriggerSuperseded),
// 由新的一轮一并回答,再靠 pendingEarlierMessage 承接前一条。两条路互斥——
// 历史最新一条是机器人发言才走这里,是同一个人的入站消息才走那里。
func botJustAnsweredSender(history []MessageEvent, event MessageEvent) bool {
	senderID := strings.TrimSpace(event.UserID)
	if senderID == "" {
		return false
	}
	currentID := strings.TrimSpace(event.MessageID)
	index := len(history) - 1
	for ; index >= 0; index-- {
		item := history[index]
		if item.crossGroupContext || isNarrationHistoryEvent(item) {
			continue
		}
		if currentID != "" && strings.TrimSpace(item.MessageID) == currentID {
			continue
		}
		break
	}
	if index < 0 {
		return false
	}
	last := history[index]
	if !last.Outbound {
		return false
	}
	if event.Time > 0 && last.Time > 0 && event.Time-last.Time > int64(botFollowUpWindow/time.Second) {
		return false
	}
	// 机器人上一句在回谁,看它前面紧挨着的那条入站消息是谁发的。
	// 同时记下本轮连续发出的出站消息 ID 和紧贴在前的同一发送者入站消息 ID：
	// 若当前消息显式引用了这之外的更早消息，说明对方切回了旧话头，不再算「紧接着上一条」。
	relatedIDs := map[string]struct{}{}
	for ; index >= 0; index-- {
		item := history[index]
		if item.crossGroupContext || isNarrationHistoryEvent(item) {
			continue
		}
		if !item.Outbound {
			break
		}
		if id := strings.TrimSpace(item.MessageID); id != "" {
			relatedIDs[id] = struct{}{}
		}
	}
	if index < 0 || strings.TrimSpace(history[index].UserID) != senderID {
		return false
	}
	for ; index >= 0; index-- {
		item := history[index]
		if item.crossGroupContext || isNarrationHistoryEvent(item) {
			continue
		}
		if item.Outbound || strings.TrimSpace(item.UserID) != senderID {
			break
		}
		if id := strings.TrimSpace(item.MessageID); id != "" {
			relatedIDs[id] = struct{}{}
		}
	}
	if quotedID := explicitQuotedMessageID(event); quotedID != "" {
		if len(relatedIDs) > 0 {
			if _, ok := relatedIDs[quotedID]; !ok {
				return false
			}
		} else if event.Quoted != nil && !event.Quoted.Semantic {
			if group := strings.TrimSpace(event.Quoted.GroupID); group != "" && strings.TrimSpace(event.GroupID) != "" && group != strings.TrimSpace(event.GroupID) {
				return false
			}
			botID := strings.TrimSpace(firstNonEmpty(event.SelfID, last.SelfID, last.UserID))
			quotedUser := strings.TrimSpace(event.Quoted.UserID)
			if quotedUser != "" && botID != "" && quotedUser != botID && quotedUser != senderID {
				return false
			}
		}
	}
	return true
}

func replyDecorationPrompt(cfg BotConfig, event MessageEvent, history []MessageEvent) string {
	if event.Kind == EventKindPrivate {
		// 私聊没有引用和 @ 的概念，但连发同样会被取代（sender_burst.go），
		// 承接前几条的提示照样要给。
		return pendingEarlierMessagesPrompt(cfg, event, history)
	}
	if event.Kind != EventKindGroup {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(pendingEarlierMessagesPrompt(cfg, event, history))
	appendPromptSection(&builder, elsewherePartnerPrompt(cfg, event, history))
	justAnswered := botJustAnsweredSender(history, event)
	if justAnswered {
		appendPromptSection(&builder, "你上一条回的就是这个人,这一轮是同一段对话的下一句:接着上一条往下说,"+
			"已经讲过的结论不要再重讲一遍,只补上这一条问到的新东西;这一条没问到新东西就短一句带过。")
	}
	quote := mentionQuoteNone
	switch replyReferenceMode(cfg) {
	case ReplyDecorationOn:
		quote = mentionQuoteAutomatic
		appendPromptSection(&builder, "本轮由程序自动引用当前消息，你只输出正文，不要生成或复制任何引用控制标记，也不要自行选择引用 ID。历史里的引用标记仅表示已有消息关系。")
	case ReplyDecorationOff:
		appendPromptSection(&builder, "本轮关闭引用消息，你只输出正文，不要生成或复制任何引用控制标记。历史里的引用标记仅表示已有消息关系。")
	case ReplyDecorationAuto:
		// 平台感知：QQ 官方等平台的 MessageID 不是纯数字，数字校验会把这些平台上
		// 的提示词全部拦掉，auto 档就永远不会教模型自己写引用（见 replyMarkerIDAcceptable）。
		// 同一个人追发并进来时把几条都列出来，由模型挑回复第一句接的那条，见 replyQuoteCandidates。
		const quoteRules = "整段标记必须写在最开头，正文里不要出现。引用标识只能逐字复制本轮提供的候选，不能猜测、补写或拼接；不能确认目标就省略标记。"
		if lines := replyQuoteCandidateLines(event.Platform, event.replyQuoteCandidates); len(lines) > 1 {
			quote = mentionQuoteByModel
			appendPromptSection(&builder, "本次是否引用原消息由你自己决定：话题跳转、隔了几轮才回应、或群里同时有多个话题时，在回复最开头写一个引用标记；正常一问一答、连续对话时不要引用。"+
				"这一轮对方连着发了几条，候选按时间从旧到新：\n"+strings.Join(lines, "\n")+
				"\n要引用就挑你回复第一句接的那一条，不要默认挑最后一条。"+quoteRules)
		} else if messageID := strings.TrimSpace(event.MessageID); replyMarkerIDAcceptable(event.Platform, messageID) {
			quote = mentionQuoteByModel
			appendPromptSection(&builder, "本次是否引用原消息由你自己决定：话题跳转、隔了几轮才回应、或群里同时有多个话题时，在回复最开头写 "+
				replyMarkerFor(messageID)+" 来指向当前这条消息；正常一问一答、连续对话时不要引用。"+quoteRules)
		}
	}
	if mentionUserMode(cfg) == ReplyDecorationAuto {
		if NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform)) == PlatformQQOfficial {
			// 官方群里的 @ 点不开对方资料，回复又已经挂在对方消息下面，点名没有用处。
			appendPromptSection(&builder, "本次不要 @ 发送者：QQ 官方机器人的回复已经关联在对方那条消息下面，@ 也点不开对方资料，开头再写一个名字只会显得生硬。")
		} else if userID := strings.TrimSpace(event.UserID); userID != "" {
			appendPromptSection(&builder, mentionDecorationRule(userID, otherSpeakersBefore(history, event), justAnswered, quote))
		}
	}
	return strings.TrimSpace(builder.String())
}

// pendingEarlierMessagesPrompt 点出同一个人连发、还没回的那几条，让这一轮一起接住。
func pendingEarlierMessagesPrompt(cfg BotConfig, event MessageEvent, history []MessageEvent) string {
	// 回复构建时算过的以那一份为准：它去掉了已经交给别的轮次、或者自己正在回答的消息。
	earlier := event.carryOver
	if !event.carryOverSet {
		earlier = pendingEarlierMessages(history, event, pendingEarlierMessagesLimit, cfg)
	}
	if len(earlier) == 0 {
		return ""
	}
	var builder strings.Builder
	var quoted []string
	images := 0
	for _, item := range earlier {
		preview := []rune(strings.TrimSpace(historyPlainText(item)))
		if len(preview) > 40 {
			preview = append(preview[:40], '…')
		}
		if len(preview) == 0 {
			images++
			quoted = append(quoted, "一张图(message_id="+strings.TrimSpace(item.MessageID)+")")
			continue
		}
		quoted = append(quoted, "「"+string(preview)+"」")
	}
	switch {
	case len(earlier) == 1 && images == 1:
		builder.WriteString("他刚发了一张图(message_id=" + strings.TrimSpace(earlier[0].MessageID) + "),你还没有回应;当前这条可能就是在说它,也可能不是。")
	case len(earlier) == 1:
		builder.WriteString("发送者刚连发了多条消息,上一条" + quoted[0] + "你还没有回复。")
	default:
		builder.WriteString("发送者刚连发了多条消息,前面的" + strings.Join(quoted, "、") + "你都还没有回复。")
	}
	currentText := strings.TrimSpace(readableEventText(event, ""))
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	if bareWakeMention(event, currentText, botID, cfg.GroupTriggers) {
		builder.WriteString("当前这条只是再次叫你一声,应把它理解为催你回应上一条:直接自然回答上一条的实质内容,不要另外输出“在的”“怎么了”“你喊我有什么事”等唤醒回应,也不要在回答前后重复打招呼。")
	} else if len(earlier) == 1 {
		builder.WriteString("这一轮把它们一起接住:先明确回应那一条,再回应当前这条,别让对方觉得前一条被跳过。")
		if event.Kind != EventKindPrivate {
			builder.WriteString("如果那一条明显是在跟别人聊、不是对你说的,只当背景理解,不用专门回应。")
		}
	} else {
		builder.WriteString("这一轮只发一份回复,把它们一起接住:前面几条和当前这条合起来理解,别让对方觉得有哪条被跳过。")
		if event.Kind != EventKindPrivate {
			builder.WriteString("其中明显是在跟别人聊、不是对你说的,只当背景理解,不用专门回应。")
		}
	}
	return builder.String()
}

// 「该不该 @」原先整条交给模型判断：提示词说「多人同时说话需要点名时才写 @」,
// 而模型看不出群有多热闹——它拿到的是一段已经排好序的历史,谁在跟谁说话、隔了
// 多久,都得从文本里猜。猜不准就一律不 @,实际表现是该点名的时候也不点。
//
// 插话人数是运行时算得出来的,那就别让模型猜:这里把它数出来写进提示词,规则挂在
// 这个数上。判断仍然由模型做（写不写 @ 是语气问题）,但它依据的是事实而不是印象。
const (
	// mentionCrowdWindow 是「刚才这段时间」的长度。再往前就不影响当下这句话
	// 该不该点名了。
	mentionCrowdWindow = 5 * time.Minute
	// mentionCrowdLookback 限制回溯条数,免得在刷屏群里把整段历史都数一遍。
	mentionCrowdLookback = 20
)

// otherSpeakersBefore 数出当前消息之前那一小段里,除发送者和机器人之外还有几个
// 不同的人说过话。跨群带进来的上下文不算——那不是这个群里的插话。
func otherSpeakersBefore(history []MessageEvent, event MessageEvent) int {
	senderID := strings.TrimSpace(event.UserID)
	currentID := strings.TrimSpace(event.MessageID)
	speakers := make(map[string]struct{})
	scanned := 0
	for index := len(history) - 1; index >= 0 && scanned < mentionCrowdLookback; index-- {
		item := history[index]
		if item.crossGroupContext || isNarrationHistoryEvent(item) {
			continue
		}
		if currentID != "" && strings.TrimSpace(item.MessageID) == currentID {
			continue
		}
		if event.Time > 0 && item.Time > 0 && event.Time-item.Time > int64(mentionCrowdWindow/time.Second) {
			break
		}
		scanned++
		if item.Outbound {
			continue
		}
		userID := strings.TrimSpace(item.UserID)
		if userID == "" || userID == senderID {
			continue
		}
		speakers[userID] = struct{}{}
	}
	return len(speakers)
}

// mentionQuoteAvailability 是这一轮能不能用引用回复来指明回谁。引用在 QQ 和
// Telegram 上本身就会提醒被引用的人，能引用时再在开头 @ 一遍就是重复点名。
type mentionQuoteAvailability int

const (
	mentionQuoteNone mentionQuoteAvailability = iota
	// mentionQuoteByModel：auto 档给了引用候选，由模型决定写不写引用标记。
	mentionQuoteByModel
	// mentionQuoteAutomatic：on 档，发送层每条都会引用当前消息。
	mentionQuoteAutomatic
)

// mentionDecorationRule 按插话人数给出这一轮的 @ 规则。
//
// 写法用平台中立的提及标记,和「群聊真实提及规则」那段一致。同一件事在相邻两段
// 提示词里有两种拼法,模型本来就容易犹豫;而且 CQ 码是 OneBot 方言,Telegram 群里
// 教它只会把字面量发出去（见 mention_marker.go）。
//
// 热闹时以前一律让模型在开头 @ 发送者。多机器人的 Telegram 群几乎永远「还有别人
// 在说话」,于是约一半回复开头都挂着 @（生产 2026-11-04：317 条里 159 条）。能引用
// 时改为用引用指明回谁,@ 只留给引用不可用的时候。
func mentionDecorationRule(userID string, otherSpeakers int, justAnswered bool, quote mentionQuoteAvailability) string {
	mention := mentionMarkerFor(userID)
	// 「上一条刚回过 TA」以前是写在多人档尾巴上的一句除外条件,由模型自己从历史里
	// 认。它是运行时算得出来的事实,而且这是唯一一档答案确定的情况——刚回过就是
	// 不该再 @,不是语气问题,所以直接说死,不再当成选择题。
	if justAnswered {
		return "本次不要 @ 发送者:你上一条回的就是 TA,这句是紧接着的补充,再 @ 一次等于把同一个人连叫两遍。"
	}
	if otherSpeakers == 0 {
		return "本次是否 @ 发送者由你自己决定：刚才这段时间里群里只有 TA 在说话,你们是一对一在接话,不用 @；" +
			"只有隔了很久才回、对方可能已经走开时才写 " + mention + "。"
	}
	crowd := "刚才这段时间里群里除了 TA 还有 " + strconv.Itoa(otherSpeakers) + " 个人在说话"
	switch quote {
	case mentionQuoteAutomatic:
		return "本次不要 @ 发送者：" + crowd + ",但程序会引用 TA 的消息,引用本身就会提醒 TA,再 @ 一遍是重复点名。"
	case mentionQuoteByModel:
		return "本次不要在开头 @ 发送者：" + crowd + ",要让 TA 知道这句是回 TA 的,就用上面的引用标记指向 TA 的消息——引用本身就会提醒 TA,再 @ 一遍是重复点名。" +
			"只有隔了很久才回、对方可能已经走开时才写 " + mention + "。"
	}
	return "本次是否 @ 发送者由你自己决定：" + crowd + ",这种时候在回复最开头写 " + mention + " 点名,对方才知道这句是回 TA 的。"
}
