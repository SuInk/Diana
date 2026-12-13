// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/agent"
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

// replyAnchorEvent 是程序自动引用时挂的那条（on 档，或 auto 档群聊积压时兜底）。
// 程序不看回复内容，只能按回复回答的是合并后的整轮来挂：默认取候选里最晚的一条
// （生产 2026-11-03：「我听到了」之后连发四条点评 opus，回复讲 opus，引用的却是
// 「我听到了」）。
//
// 但候选里有明确找机器人的消息（@、引用机器人、叫名字），而最晚那条不是时，挂在
// 最晚那条找机器人的消息上。快速追发规则不分话题，把同一个人随口对别人说的话也
// 并进这一轮（生产 2026-12-06：「@Diana 你先获取头像再那个」之后，同一人对别人说
// 「哦你们一个学校的」，回复讲头像，引用却挂在后一句上）。11-03 那轮几条都没找
// 机器人，仍按最晚一条挂。
func (r *Runtime) replyAnchorEvent(ctx context.Context, event MessageEvent) MessageEvent {
	candidates := r.replyQuoteCandidates(ctx, event)
	latest := candidates[len(candidates)-1]
	if len(candidates) == 1 || event.Kind != EventKindGroup {
		return latest
	}
	cfg := r.effectiveConfigForEvent(event)
	if addressedToSelf(latest, cfg) {
		return latest
	}
	for index := len(candidates) - 2; index >= 0; index-- {
		if addressedToSelf(candidates[index], cfg) {
			return candidates[index]
		}
	}
	return latest
}

const replyToFinalizeFieldName = "reply_to"

func offersReplyToFinalizeField(cfg BotConfig, event MessageEvent) bool {
	return event.Kind == EventKindGroup && replyReferenceMode(cfg) == ReplyDecorationAuto
}

func replyToFinalizeField() agent.FinalizeField {
	return agent.FinalizeField{
		Name:        replyToFinalizeFieldName,
		Description: "要引用的本群真实 message_id（多人插话/隔轮时填，紧接上句留空）",
	}
}

type finalizeReplyToKey struct{}

type finalizeReplyTo struct {
	mu       sync.Mutex
	targetID string
}

func withFinalizeReplyTo(ctx context.Context) (context.Context, *finalizeReplyTo) {
	holder := &finalizeReplyTo{}
	return context.WithValue(ctx, finalizeReplyToKey{}, holder), holder
}

func finalizeReplyToFromContext(ctx context.Context) *finalizeReplyTo {
	holder, _ := ctx.Value(finalizeReplyToKey{}).(*finalizeReplyTo)
	return holder
}

func (f *finalizeReplyTo) set(targetID string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.targetID = strings.TrimSpace(targetID)
	f.mu.Unlock()
}

// pending 只看有没有待挂的引用，不取走：合并转发判定要先知道，分条投递再 take。
func (f *finalizeReplyTo) pending() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.targetID != ""
}

func (f *finalizeReplyTo) take() string {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.targetID
	f.targetID = ""
	return id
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
		if isNarrationHistoryEvent(item) {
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
		// 也是那段对别人说的话（生产 2026-11-28：「@Corvo 帮我调教下」后紧跟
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

// 闲聊评分只表示可以参与。路由选中的同人连发里若另有定向消息，或用户
// 后来直接叫了机器人，整轮仍按直接对话处理。积压合并有自己的回复要求。
func optionalChatIn(event MessageEvent, cfg BotConfig, supplements []proactiveReplyCandidate) bool {
	if event.Kind != EventKindGroup || !event.chatInReply || event.routingDirected ||
		len(event.burstTargets) != 0 || addressedToSelf(event, cfg) {
		return false
	}
	for _, earlier := range event.carryOver {
		if earlier.routingDirected || addressedToSelf(earlier, cfg) {
			return false
		}
	}
	for _, candidate := range supplements {
		if candidate.Event.routingDirected || addressedToSelf(candidate.Event, cfg) {
			return false
		}
	}
	return true
}

const chatInTurnStatus = `<chat_in>
并非每一条消息都需要回复。这轮是你在旁听，先按时间看图和连发，弄清谁在跟谁说话。
别人之间的问答、截图里的题目，留给他们。你刚说过而大家没接你的话，也别追着补。只有复述、泛夸或硬凑的梗就用 <silent reason="..."/>。
真想插一句，就抓住眼前一个细节，说一句自己的反应。有人拿实际结果回应前面的说法时，留意两者的反差。直接问你的正常答。
</chat_in>`

// turnCarryOverNote 仅在同人连发未回或对方刚在和别人对话时给出承接提醒，不再逐轮下发引用/@ 教学块。
func turnCarryOverNote(cfg BotConfig, event MessageEvent, history []MessageEvent) string {
	if event.Kind == EventKindPrivate {
		return pendingEarlierMessagesPrompt(cfg, event, history)
	}
	if event.Kind != EventKindGroup {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(pendingEarlierMessagesPrompt(cfg, event, history))
	appendPromptSection(&builder, elsewherePartnerPrompt(cfg, event, history))
	return strings.TrimSpace(builder.String())
}

// pendingEarlierMessagesPrompt 点出同一个人连发、还没回的那几条，让这一轮一起接住。
func pendingEarlierMessagesPrompt(cfg BotConfig, event MessageEvent, history []MessageEvent) string {
	// 回复构建时算过的以那一份为准：它去掉了已经交给别的轮次、或者自己正在回答的消息。
	earlier := event.carryOver
	if !event.carryOverSet {
		earlier = pendingEarlierMessages(history, event, pendingEarlierMessagesLimit, cfg)
	}
	// 纯表情包不算等你回答的话：照 chatluna「一般不要对别人发的表情包进行回复」，
	// 规则写在 <rules> 里。算进来会让模型去「回答」表情包，2026-12-08 生产上回了
	// 「被捏脸的猫猫好可怜」「脸都捏扁了还一脸认命」。
	earlier = slices.DeleteFunc(slices.Clone(earlier), stickerReactionOnly)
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
		quoted = append(quoted, "“"+string(preview)+"”")
	}
	switch {
	case len(earlier) == 1 && images == 1:
		builder.WriteString("他刚发了一张图(message_id=" + strings.TrimSpace(earlier[0].MessageID) + "),你还没有回应;当前这条可能就是在说它,也可能不是。")
	case len(earlier) == 1:
		builder.WriteString("发送者刚连发了多条消息,上一条" + quoted[0] + "你还没有回复。")
	default:
		builder.WriteString("发送者刚连发了多条消息,前面的" + strings.Join(quoted, "、") + "你都还没有回复。")
	}
	if len(earlier) == 1 {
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

// stickerReactionOnly 报告这条是不是只有表情包：顺手多打的标点不算正文，
// 文字、引用、@ 或普通图片都不算。
func stickerReactionOnly(event MessageEvent) bool {
	if event.Quoted != nil || len(event.MentionTargets) > 0 {
		return false
	}
	stickers := 0
	for _, segment := range event.Segments {
		switch segment.Type {
		case "face", "mface":
			stickers++
		case "image":
			if _, ok := StickerSegmentLabel(segment); !ok {
				return false
			}
			stickers++
		case "text":
			if !onlyPunctuation(segment.Data["text"]) {
				return false
			}
		default:
			return false
		}
	}
	return stickers > 0
}

func onlyPunctuation(text string) bool {
	for _, r := range text {
		if !unicode.IsSpace(r) && !unicode.IsPunct(r) && !unicode.IsSymbol(r) {
			return false
		}
	}
	return true
}
