// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

const (
	// 暂停时长在这个区间里随机取，不再固定三十分钟：固定值等于给对方一个精确的
	// 时刻表，而且每次都一样的「恰好三十分钟」本身就很像机器。
	replySuppressionMarker            = "<diana-ignore-user/>"
	replyRefusalMarker                = "<diana-refuse/>"
	replyRefusalWindow                = 30 * time.Minute
	botReplyLoopWindow                = 30 * time.Minute
	botReplyLoopAIConfidenceThreshold = 0.90
	// botReplyLoopPurposelessConfidenceThreshold 是「这串来回没有目的」的计数门槛。这一问
	// 只对已知是机器人的账号发（见 replyAuditNeed），真人不受它影响，所以不用和「没内容」
	// 一样卡在 0.90：判断模型判「没目的」时的把握多在 0.65–0.9，2026-12-10 那段和 QQ 官方
	// 机器人来回二十分钟的循环回放十次，判「没目的」的八次里只有一次过 0.90，暂停永远攒不够。
	botReplyLoopPurposelessConfidenceThreshold = 0.65
	replyRefusalAuditConfidence                = 0.90
)

var replySuppressionAccountPattern = regexp.MustCompile(`[1-9][0-9]{4,13}`)

var errReplySuppressedBeforeSend = errors.New("diana: reply suppressed before send")

// errReplyLoopDetected 表示发送前审核认定这一来一回已经在空转，且累计次数够了。
// 这条回复因此不发出去，暂停也从这一刻起生效。
var errReplyLoopDetected = errors.New("chatbot: reply loop detected before send")

type replySuppressionSendGuardKey struct{}

type replySuppressionOutboundGateKey struct{}

type replySuppressionOutboundGate struct {
	mu   sync.Mutex
	refs int
}

type replyControlIntent struct {
	RefuseCurrent       bool
	SuppressCurrentUser bool
	DeliveryMode        replyDeliveryMode
	LineBreakMode       replyLineBreakMode
}

// ReplySuppression is a restart-safe temporary refusal to answer one chat user.
type ReplySuppression struct {
	UserID           string    `json:"user_id"`
	GroupID          string    `json:"group_id,omitempty"`
	TriggerMessageID string    `json:"trigger_message_id,omitempty"`
	Reason           string    `json:"reason,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	Until            time.Time `json:"until"`
}

type botReplyLoopHit struct {
	MessageID       string
	QuotedMessageID string
	TriggerKind     string
	Confidence      float64
	ObservedAt      time.Time
}

type botReplyLoopState struct {
	UserID string
	Hits   []botReplyLoopHit
}

type replyRefusalHit struct {
	MessageKey string
	ObservedAt time.Time
}

type replyRefusalState struct {
	Hits []replyRefusalHit
}

type botReplyLoopCandidate struct {
	TriggerKind     string
	QuotedMessageID string
}

type botReplyLoopAIDecision struct {
	// MeaninglessLoop 覆盖「这一来一回已经没有任何实质内容」的情况：双方都只在应付彼此，机器人却还在一条条认真回。判据见分类器提示词。
	MeaninglessLoop bool `json:"meaningless_loop"`
	// PurposelessLoop 是「回得很密、而且这一连串来回没有明确任务」：漫无目的地互相接戏、
	// 续剧情、斗嘴。下棋报步、解题、一起做事且在推进的不算。
	PurposelessLoop bool    `json:"purposeless_loop"`
	Confidence      float64 `json:"confidence"`
	Reason          string  `json:"reason"`
}

// counts 决定这次结论算不算一次空转。只有「没内容」「没目的」才算。「没目的」只在
// 对方被标记为机器人时才会问（见 replyAuditNeed），所以实际上也只对机器人计数。
//
// 以前还让审核判「对方是不是自动应答的 AI」，只记录不计数；线上 7 天一次都没判出来，
// 连刷了上百条晚安的那台 AI 也没有，已经删掉。认机器人只看管理员标记。
// 「机器人在复读自己」那项也删了：它按全群最近几条回复比，换个人问同一件事、
// 连续发图都会被当成复读整条吞掉。
func (decision botReplyLoopAIDecision) counts() bool {
	if !decision.MeaninglessLoop && !decision.PurposelessLoop {
		return false
	}
	return decision.confident()
}

func (decision botReplyLoopAIDecision) confident() bool {
	// 两项各有各的门槛（见 loopDecision）；判中了「没目的」时，总置信度可以是它那档。
	threshold := botReplyLoopAIConfidenceThreshold
	if decision.PurposelessLoop {
		threshold = botReplyLoopPurposelessConfidenceThreshold
	}
	return decision.Confidence >= threshold && decision.Confidence <= 1
}

func consumeReplyControlIntent(reply string) (string, replyControlIntent) {
	reply, deliveryMode, lines := consumeReplyFormatting(reply)
	// 拒答标志参与计数但不展示；账号处置标志仅保留旧版兼容解码。
	intent := replyControlIntent{
		RefuseCurrent:       strings.Contains(reply, replyRefusalMarker),
		SuppressCurrentUser: strings.Contains(reply, replySuppressionMarker),
		DeliveryMode:        deliveryMode,
		LineBreakMode:       lines,
	}
	reply = strings.ReplaceAll(reply, replyRefusalMarker, "")
	reply = strings.ReplaceAll(reply, replySuppressionMarker, "")
	reply = strings.TrimSpace(reply)
	return reply, intent
}

// markdownPlain 必须一路传到 normalizeReply：OneBot v11 不渲染 Markdown，标志断在这里
// 会让 cfg.MarkdownToPlain 形同虚设，** 之类的标记直接漏进聊天窗口。
func normalizeReplyPreservingControlIntent(reply string, maxRunes int, markdownPlain ...bool) string {
	reply, intent := consumeReplyControlIntent(reply)
	reply = normalizeReply(reply, maxRunes, markdownPlain...)
	return restoreReplyControlIntent(reply, intent)
}

func restoreReplyControlIntent(reply string, intent replyControlIntent) string {
	if intent.RefuseCurrent {
		reply += replyRefusalMarker
	}
	if intent.SuppressCurrentUser {
		reply += replySuppressionMarker
	}
	return replyDeliveryMarker(intent.DeliveryMode) + replyLineBreakMarker(intent.LineBreakMode) + reply
}

func withReplySuppressionSendGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, replySuppressionSendGuardKey{}, true)
}

func replySuppressionSendGuardEnabled(ctx context.Context) bool {
	guarded, _ := ctx.Value(replySuppressionSendGuardKey{}).(bool)
	return guarded
}

func withReplySuppressionOutboundGateHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, replySuppressionOutboundGateKey{}, true)
}

func replySuppressionOutboundGateHeld(ctx context.Context) bool {
	held, _ := ctx.Value(replySuppressionOutboundGateKey{}).(bool)
	return held
}

func (r *Runtime) withReplySuppressionOutboundGate(ctx context.Context, event MessageEvent, run func(context.Context) error) error {
	if replySuppressionOutboundGateHeld(ctx) {
		return run(ctx)
	}
	userID := strings.TrimSpace(event.UserID)
	if r == nil || userID == "" {
		return run(withReplySuppressionOutboundGateHeld(ctx))
	}
	r.replyOutboundGateMu.Lock()
	if r.replyOutboundGates == nil {
		r.replyOutboundGates = map[string]*replySuppressionOutboundGate{}
	}
	gate := r.replyOutboundGates[userID]
	if gate == nil {
		gate = &replySuppressionOutboundGate{}
		r.replyOutboundGates[userID] = gate
	}
	gate.refs++
	r.replyOutboundGateMu.Unlock()
	gate.mu.Lock()
	defer func() {
		gate.mu.Unlock()
		r.replyOutboundGateMu.Lock()
		gate.refs--
		if gate.refs == 0 && r.replyOutboundGates[userID] == gate {
			delete(r.replyOutboundGates, userID)
		}
		r.replyOutboundGateMu.Unlock()
	}()
	return run(withReplySuppressionOutboundGateHeld(ctx))
}

func (r *Runtime) loadReplySuppressions(ctx context.Context, store ReplySuppressionStore, now time.Time) error {
	if r == nil {
		return nil
	}
	var loaded []ReplySuppression
	if store != nil {
		items, _, err := store.LoadReplySuppressions(ctx)
		if err != nil {
			return err
		}
		loaded = items
	}
	r.replySuppressMu.Lock()
	defer r.replySuppressMu.Unlock()
	r.replySuppressions = store
	r.replySuppressByUser = make(map[string]ReplySuppression, len(loaded))
	for _, item := range loaded {
		item.UserID = strings.TrimSpace(item.UserID)
		if item.UserID == "" || !item.Until.After(now) {
			continue
		}
		r.replySuppressByUser[item.UserID] = item
	}
	return nil
}

func (r *Runtime) activateReplySuppression(event MessageEvent, reason string, now time.Time) (ReplySuppression, bool) {
	if r == nil {
		return ReplySuppression{}, false
	}
	var item ReplySuppression
	var activated bool
	_ = r.withReplySuppressionOutboundGate(context.Background(), event, func(context.Context) error {
		item, activated = r.activateReplySuppressionWithinOutboundGate(event, reason, now)
		return nil
	})
	return item, activated
}

func (r *Runtime) activateReplySuppressionWithinOutboundGate(event MessageEvent, reason string, now time.Time) (ReplySuppression, bool) {
	item, ok := r.newReplySuppression(event, reason, now)
	if !ok {
		return ReplySuppression{}, false
	}
	userID := item.UserID
	r.replySuppressMu.Lock()
	if r.replySuppressByUser == nil {
		r.replySuppressByUser = map[string]ReplySuppression{}
	}
	if existing, ok := r.replySuppressByUser[userID]; ok && existing.Until.After(item.CreatedAt) {
		r.replySuppressMu.Unlock()
		return existing, false
	}
	r.replySuppressByUser[userID] = item
	persistErr := r.persistReplySuppressionsLocked()
	r.replySuppressMu.Unlock()
	r.resetBotReplyLoopUser(userID)
	r.resetReplyRefusalUser(userID)
	r.resetPrivateClosingUser(userID)
	r.recordReplySuppression(event, item, "response_suppression_activated", "已限制该用户触发机器人回复", persistErr)
	return item, true
}

// replySuppressionEnabled 是临时响应屏蔽的总开关，默认开。
func replySuppressionEnabled(cfg BotConfig) bool {
	return boolValue(cfg.ReplySuppressionEnabled, true)
}

// 下面几项 0 表示没配过，用默认值；超出范围的钳回范围内。
func replySuppressionMinMinutes(cfg BotConfig) int {
	return optionalIntOrDefault(cfg.ReplySuppressionMinMinutes, defaultReplySuppressionMinMinutes, maxReplySuppressionMinutes)
}

func replySuppressionMaxMinutes(cfg BotConfig) int {
	return max(replySuppressionMinMinutes(cfg), optionalIntOrDefault(cfg.ReplySuppressionMaxMinutes, defaultReplySuppressionMaxMinutes, maxReplySuppressionMinutes))
}

func botReplyLoopThreshold(cfg BotConfig) int {
	return optionalIntOrDefault(cfg.BotReplyLoopThreshold, defaultBotReplyLoopThreshold, maxReplySuppressionThreshold)
}

func replyRefusalThreshold(cfg BotConfig) int {
	return optionalIntOrDefault(cfg.ReplyRefusalThreshold, defaultReplyRefusalThreshold, maxReplySuppressionThreshold)
}

func optionalIntOrDefault(value, fallback, maximum int) int {
	if value <= 0 {
		return fallback
	}
	return min(value, maximum)
}

// randomReplySuppressionDuration 在配置的时长范围里取一个随机时长。用 math/rand 就够：
// 这不是安全边界，只是不想每次都停一样久。
func randomReplySuppressionDuration(cfg BotConfig) time.Duration {
	minimum := time.Duration(replySuppressionMinMinutes(cfg)) * time.Minute
	spread := time.Duration(replySuppressionMaxMinutes(cfg))*time.Minute - minimum
	if spread <= 0 {
		return minimum
	}
	return minimum + time.Duration(rand.Int63n(int64(spread)+1))
}

func (r *Runtime) newReplySuppression(event MessageEvent, reason string, now time.Time) (ReplySuppression, bool) {
	cfg := r.effectiveConfigForEvent(event)
	userID := strings.TrimSpace(event.UserID)
	if userID == "" || cfg.IsManagerEvent(event) || userID == strings.TrimSpace(cfg.BotAccount) || !replySuppressionEnabled(cfg) {
		return ReplySuppression{}, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	return ReplySuppression{
		UserID:           userID,
		GroupID:          strings.TrimSpace(event.GroupID),
		TriggerMessageID: strings.TrimSpace(event.MessageID),
		Reason:           truncateRunesFromStart(strings.TrimSpace(reason), 240),
		CreatedAt:        now,
		Until:            now.Add(randomReplySuppressionDuration(cfg)),
	}, true
}

func (r *Runtime) activeReplySuppression(event MessageEvent, now time.Time) (ReplySuppression, bool) {
	if r == nil {
		return ReplySuppression{}, false
	}
	cfg := r.effectiveConfigForEvent(event)
	userID := strings.TrimSpace(event.UserID)
	// 总开关关着时已有的屏蔽也不拦：管理员关掉它，就是不想再有人被晾着。
	if userID == "" || cfg.IsManagerEvent(event) || !replySuppressionEnabled(cfg) {
		return ReplySuppression{}, false
	}
	r.replySuppressMu.Lock()
	defer r.replySuppressMu.Unlock()
	item, ok := r.replySuppressByUser[userID]
	if !ok {
		return ReplySuppression{}, false
	}
	if !item.Until.After(now) {
		delete(r.replySuppressByUser, userID)
		return ReplySuppression{}, false
	}
	return item, true
}

func (r *Runtime) clearReplySuppression(event MessageEvent, userID string) (ReplySuppression, bool) {
	userID = strings.TrimSpace(userID)
	if r == nil || userID == "" {
		return ReplySuppression{}, false
	}
	r.replySuppressMu.Lock()
	item, ok := r.replySuppressByUser[userID]
	if ok {
		delete(r.replySuppressByUser, userID)
	}
	persistErr := r.persistReplySuppressionsLocked()
	r.replySuppressMu.Unlock()
	r.resetBotReplyLoopUser(userID)
	r.resetReplyRefusalUser(userID)
	if ok {
		r.recordReplySuppression(event, item, "response_suppression_released", "主人已解除用户响应限制", persistErr)
	}
	return item, ok
}

func (r *Runtime) botReplyLoopCandidate(event MessageEvent, text string) (botReplyLoopCandidate, bool) {
	if r == nil {
		return botReplyLoopCandidate{}, false
	}
	cfg := r.effectiveConfigForEvent(event)
	userID := strings.TrimSpace(event.UserID)
	botID := firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))
	// 主人同样进入判断：空转和身份无关，主人也会跟机器人互相说废话。真正不能对
	// 主人做的是暂停，那一层由 replyAuditNeed 的 LoopSuppress 单独控制。
	if userID == "" || botID == "" || userID == botID {
		return botReplyLoopCandidate{}, false
	}
	switch event.Kind {
	case EventKindGroup:
		if r.isGroupDisabled(strings.TrimSpace(event.ProfileID), event.GroupID) {
			return botReplyLoopCandidate{}, false
		}
	case EventKindPrivate:
		// 私聊没有「群被停用」这一层，也没有触发词那一套：一条私聊天然就是在跟
		// 机器人说话。以前这里直接按事件类型挡掉，于是那 57 条私聊里的空转判断
		// 一次都没跑过——判据本身（一来一回都没有内容且重复了好几轮）在私聊里
		// 同样成立，挡掉它没有道理。
		//
		// 但要跟着同一道时间门：空转说的是「这一来一回」，机器人刚才没说过话就
		// 谈不上空转，私聊里的第一句也不该为此多付一次模型调用。
		if !r.privateFollowUpAuditDue(event, time.Now()) {
			return botReplyLoopCandidate{}, false
		}
	default:
		return botReplyLoopCandidate{}, false
	}
	// routingDirected 和「引用了机器人那条」在这里是同一件事的两种形态：都表示这条
	// 消息冲着机器人来。结构形态（@、引用、名字）以外还要认语义形态，否则相关度
	// 分支放行的回复永远进不了空转判断——2026-09-20 深夜 20003 群里就是这样：
	// 另一台机器人和 Diana 互道晚安刷了十几轮，每条评分都是「在跟机器人说话：是」，
	// 但正文里既没有 @ 也没有名字，bot_reply_loop_classification 从 23:56 起就再没
	// 跑过一次，回复密度计数自然也一直是空的。
	directBotFollowup := eventRepliesToBot(event, cfg) || event.routingDirected
	if strings.TrimSpace(readableEventText(event, text)) == "" || (!directBotFollowup && !r.shouldHandleChat(event, text)) {
		return botReplyLoopCandidate{}, false
	}
	if r.shouldHandleResolver(event, text) {
		return botReplyLoopCandidate{}, false
	}
	if event.Kind == EventKindPrivate {
		return botReplyLoopCandidate{TriggerKind: "private"}, true
	}
	if event.Quoted != nil && strings.TrimSpace(event.Quoted.UserID) == botID {
		return botReplyLoopCandidate{TriggerKind: "quote", QuotedMessageID: strings.TrimSpace(event.Quoted.MessageID)}, true
	}
	for _, mentionedID := range mentionedUserIDs(event.Segments) {
		if strings.TrimSpace(mentionedID) == botID {
			return botReplyLoopCandidate{TriggerKind: "mention"}, true
		}
	}
	if strings.Contains(event.RawMessage, "[CQ:at,qq="+botID+"]") {
		return botReplyLoopCandidate{TriggerKind: "mention"}, true
	}
	if len(matchedGroupAliases(event, cfg, text)) > 0 {
		return botReplyLoopCandidate{TriggerKind: "alias"}, true
	}
	if event.ToMe {
		return botReplyLoopCandidate{TriggerKind: "direct"}, true
	}
	// 结构上找不到触发点，但评分模型认定对方在跟机器人说话。单独一种 trigger_kind：
	// 这一支的判据来自模型而不是消息本身，日志里要能和 mention/quote/alias 分开看。
	if event.routingDirected {
		return botReplyLoopCandidate{TriggerKind: "directed"}, true
	}
	return botReplyLoopCandidate{}, false
}

// botReplyLoopEvidence 是判断空转要用的近期上下文。它跟着发送前审核一起发出去，
// 不再单独占一次模型调用（见 auditReplyBeforeSend）。
type botReplyLoopEvidence struct {
	// RecentExchange 是机器人和当前发送者最近的来回，从早到晚一行一条，写法同主回复
	// 历史（时间、消息号、昵称（账号））。以前拆成「对方最近几句」「机器人最近几句」两张清单，谁接了谁、
	// 隔多久、来回了几轮都看不出来：2026-12-10 早上和另一台机器人四十秒一来一回接了
	// 二十分钟，审核每次只看得出「这一句还有内容」，二十四次判中一次。
	RecentExchange []string
}

const botReplyLoopExchangeLimit = 12

// collectBotReplyLoopEvidence 取机器人和同一发送者最近的来回。空转是「一来一回都
// 没有内容、而且重复了好几轮」，只看单条看不出来。
func (r *Runtime) collectBotReplyLoopEvidence(event MessageEvent, history []MessageEvent) botReplyLoopEvidence {
	cfg := r.effectiveConfigForEvent(event)
	botID := firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))
	botName := "本人"
	for _, alias := range botAliasesForEvent(event, cfg) {
		if alias = strings.TrimSpace(alias); alias != "" {
			botName = alias
			break
		}
	}
	senderID := strings.TrimSpace(event.UserID)
	none := messageAddressing{ReplyTarget: "none"}
	// 行的写法和接话评分的对话稿、主回复的历史一致：「[时间 #消息号] 昵称（账号）[you]: 正文」。
	render := proactiveReplyPayload{BotAccount: botID, CurrentTime: event.Time, Location: profileLocation(event.ProfileID), Platform: event.Platform}
	var lines []string
	for i := len(history) - 1; i >= 0 && len(lines) < botReplyLoopExchangeLimit; i-- {
		item := history[i]
		if item.MessageID != "" && item.MessageID == event.MessageID {
			continue
		}
		age := proactiveReplyMessageAge(event.Time, item.Time)
		switch {
		case strings.TrimSpace(item.botReply) != "" || assistantHistoryEvent(item, botID):
			if text := strings.TrimSpace(firstNonEmpty(item.botReply, historyPlainText(item))); text != "" {
				lines = append(lines, render.transcriptLine(transcriptEntry{Time: item.Time, Age: age, MessageID: item.MessageID, Sender: firstNonEmpty(strings.TrimSpace(item.SenderName), botName), Self: true, Addressing: none, Text: truncateRunesFromStart(text, 300)}))
			}
		case strings.TrimSpace(item.UserID) == senderID:
			if text := strings.TrimSpace(historyPlainText(item)); text != "" {
				lines = append(lines, render.transcriptLine(transcriptEntry{Time: item.Time, Age: age, MessageID: item.MessageID, Sender: item.SenderNameOrID(), UserID: item.UserID, OtherBot: r.senderKnownAsBot(item), Addressing: none, Text: truncateRunesFromStart(text, 400)}))
			}
		}
	}
	reverseStrings(lines)
	return botReplyLoopEvidence{RecentExchange: lines}
}

func reverseStrings(items []string) {
	for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
		items[left], items[right] = items[right], items[left]
	}
}

// botReplyLoopAtThreshold 报告这一轮再判中一次空转就会达到暂停阈值：只有这一轮的
// 空转判断会拦下当前这条，前面几轮判中也只是计数。
func (r *Runtime) botReplyLoopAtThreshold(event MessageEvent, now time.Time) bool {
	key := botReplyLoopKey(event, strings.TrimSpace(event.UserID))
	threshold := botReplyLoopThreshold(r.effectiveConfigForEvent(event))
	observedAt := now
	if event.Time > 0 {
		observedAt = time.Unix(event.Time, 0)
	}
	r.botReplyLoopMu.Lock()
	defer r.botReplyLoopMu.Unlock()
	hits := 0
	for _, hit := range r.botReplyLoopByKey[key].Hits {
		if age := observedAt.Sub(hit.ObservedAt); age >= 0 && age <= botReplyLoopWindow {
			hits++
		}
	}
	return hits+1 >= threshold
}

func (r *Runtime) registerBotReplyLoopDecision(event MessageEvent, candidate botReplyLoopCandidate, decision botReplyLoopAIDecision, now time.Time) (int, string, bool) {
	userID := strings.TrimSpace(event.UserID)
	key := botReplyLoopKey(event, userID)
	threshold := botReplyLoopThreshold(r.effectiveConfigForEvent(event))
	observedAt := now
	if event.Time > 0 {
		observedAt = time.Unix(event.Time, 0)
	}
	r.botReplyLoopMu.Lock()
	if r.botReplyLoopByKey == nil {
		r.botReplyLoopByKey = map[string]botReplyLoopState{}
	}
	state := r.botReplyLoopByKey[key]
	state.UserID = userID
	hits := state.Hits[:0]
	for _, hit := range state.Hits {
		age := observedAt.Sub(hit.ObservedAt)
		if age >= 0 && age <= botReplyLoopWindow {
			hits = append(hits, hit)
		}
	}
	if !decision.counts() {
		state.Hits = hits
		if len(hits) == 0 {
			delete(r.botReplyLoopByKey, key)
		} else {
			r.botReplyLoopByKey[key] = state
		}
		r.botReplyLoopMu.Unlock()
		return len(hits), "", false
	}
	messageID := strings.TrimSpace(event.MessageID)
	for _, hit := range hits {
		if messageID != "" && hit.MessageID == messageID {
			state.Hits = hits
			r.botReplyLoopByKey[key] = state
			r.botReplyLoopMu.Unlock()
			return len(hits), "", false
		}
	}
	hits = append(hits, botReplyLoopHit{
		MessageID:       messageID,
		QuotedMessageID: candidate.QuotedMessageID,
		TriggerKind:     candidate.TriggerKind,
		Confidence:      decision.Confidence,
		ObservedAt:      observedAt,
	})
	if len(hits) < threshold {
		state.Hits = hits
		r.botReplyLoopByKey[key] = state
		r.botReplyLoopMu.Unlock()
		return len(hits), "", false
	}
	delete(r.botReplyLoopByKey, key)
	r.botReplyLoopMu.Unlock()
	reason := fmt.Sprintf("空转检测：%d 分钟内累计 %d 次高置信度空转（无内容或无目的的来回），本次置信度 %.2f", int(botReplyLoopWindow/time.Minute), len(hits), decision.Confidence)
	return len(hits), reason, true
}

func (r *Runtime) recordBotReplyLoopClassification(ctx context.Context, event MessageEvent, candidate botReplyLoopCandidate, decision botReplyLoopAIDecision, hitCount int, raw string, classifyErr error, suppressionAllowed bool) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	threshold := botReplyLoopThreshold(r.effectiveConfigForEvent(event))
	entry := applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "bot_reply_loop_classification",
		Message: "模型已完成空转判断",
		Actor:   oneBotEventActor(event),
		Target:  event.MessageID,
		Metadata: map[string]any{
			"group_id": event.GroupID, "user_id": event.UserID, "trigger_kind": candidate.TriggerKind,
			"meaningless_loop": decision.MeaninglessLoop,
			"purposeless_loop": decision.PurposelessLoop,
			"confidence":       decision.Confidence,
			"reason":           decision.Reason, "counted": decision.counts(), "hit_count": hitCount,
			"threshold": threshold, "window_minutes": int(botReplyLoopWindow / time.Minute),
			"suppression_allowed": suppressionAllowed,
		},
	}
	if hitCount >= threshold && !suppressionAllowed {
		entry.Message = "已累计到空转阈值，但当前发言者不适用暂停，仅记录"
	}
	if classifyErr != nil {
		entry.Kind = applog.KindError
		entry.Level = applog.LevelError
		entry.Message = "空转判断失败，已放行消息"
		entry.Detail = classifyErr.Error()
		entry.Metadata["raw"] = truncateRunesFromStart(strings.TrimSpace(raw), 240)
	}
	_ = writer.AppendLog(ctx, entry)
}

func botReplyLoopKey(event MessageEvent, userID string) string {
	return sessionKey(event) + "\x00" + strings.TrimSpace(userID)
}

func (r *Runtime) resetBotReplyLoopUser(userID string) {
	if r == nil || strings.TrimSpace(userID) == "" {
		return
	}
	r.resetReplyDensityUser(userID)
	r.botReplyLoopMu.Lock()
	for key, state := range r.botReplyLoopByKey {
		if state.UserID == userID {
			delete(r.botReplyLoopByKey, key)
		}
	}
	r.botReplyLoopMu.Unlock()
}

func (r *Runtime) registerReplyRefusal(event MessageEvent, now time.Time) (int, string, bool) {
	if r == nil {
		return 0, "", false
	}
	cfg := r.effectiveConfigForEvent(event)
	userID := strings.TrimSpace(event.UserID)
	if userID == "" || cfg.IsManagerEvent(event) || userID == strings.TrimSpace(cfg.BotAccount) {
		return 0, "", false
	}
	if now.IsZero() {
		now = time.Now()
	}
	messageKey := sessionKey(event) + "\x00" + strings.TrimSpace(event.MessageID)
	r.replyRefusalMu.Lock()
	if r.replyRefusalByUser == nil {
		r.replyRefusalByUser = map[string]replyRefusalState{}
	}
	state := r.replyRefusalByUser[userID]
	hits := state.Hits[:0]
	for _, hit := range state.Hits {
		age := now.Sub(hit.ObservedAt)
		if age >= 0 && age <= replyRefusalWindow {
			hits = append(hits, hit)
		}
	}
	if strings.TrimSpace(event.MessageID) != "" {
		for _, hit := range hits {
			if hit.MessageKey == messageKey {
				state.Hits = hits
				r.replyRefusalByUser[userID] = state
				r.replyRefusalMu.Unlock()
				return len(hits), "", false
			}
		}
	}
	hits = append(hits, replyRefusalHit{MessageKey: messageKey, ObservedAt: now})
	if len(hits) < replyRefusalThreshold(cfg) {
		state.Hits = hits
		r.replyRefusalByUser[userID] = state
		r.replyRefusalMu.Unlock()
		return len(hits), "", false
	}
	state.Hits = hits
	r.replyRefusalByUser[userID] = state
	r.replyRefusalMu.Unlock()
	reason := fmt.Sprintf("通用拒答：%d 分钟内累计 %d 次已成功发送的当前消息拒答", int(replyRefusalWindow/time.Minute), len(hits))
	return len(hits), reason, true
}

func (r *Runtime) resetReplyRefusalUser(userID string) {
	if r == nil || strings.TrimSpace(userID) == "" {
		return
	}
	r.replyRefusalMu.Lock()
	delete(r.replyRefusalByUser, strings.TrimSpace(userID))
	r.replyRefusalMu.Unlock()
}

func (r *Runtime) applyReplyControlAfterSend(ctx context.Context, event MessageEvent, reply string, intent replyControlIntent) {
	if !replySuppressionOutboundGateHeld(ctx) {
		_ = r.withReplySuppressionOutboundGate(ctx, event, func(gatedCtx context.Context) error {
			r.applyReplyControlAfterSend(gatedCtx, event, reply, intent)
			return nil
		})
		return
	}
	now := time.Now()
	r.recordReplyDensitySend(event, now)
	if intent.SuppressCurrentUser {
		r.activateReplySuppressionWithinOutboundGate(event, reply, now)
		return
	}
	if !intent.RefuseCurrent {
		return
	}
	if _, blocked := r.activeReplySuppression(event, now); blocked {
		return
	}
	if cfg := r.effectiveConfigForEvent(event); !replySuppressionEnabled(cfg) {
		return
	}
	_, reason, thresholdReached := r.registerReplyRefusal(event, now)
	if !thresholdReached {
		return
	}
	item, ok := r.newReplySuppression(event, reason, now)
	if !ok {
		return
	}
	// 暂停先生效，再提示。原先顺序反着：通知发失败就直接 return，暂停跟着一起不生效，
	// 攒够了次数却还在继续回。提示发不出去不该影响暂停。
	r.activateReplySuppressionWithinOutboundGate(event, reason, now)
	hintBase := withReplySuppressionOutboundGateHeld(withReplySuppressionSendGuard(context.Background()))
	hintCtx := hintBase
	r.sendReplyPauseHint(hintCtx, event, item)
}

func (r *Runtime) persistReplySuppressionsLocked() error {
	if r.replySuppressions == nil {
		return nil
	}
	items := make([]ReplySuppression, 0, len(r.replySuppressByUser))
	for _, item := range r.replySuppressByUser {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Until.Before(items[j].Until) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.replySuppressions.SaveReplySuppressions(ctx, items)
}

// 暂停时提示一句，但这句必须由人设生成，不能是写死的模板。
//
// 以前三处各有一条硬编码：「为避免机器人互相循环，已暂停响应此账号约 30 分钟，期间
// 不再接续消息。」「短时间内已累计拒绝 N 次请求，现暂停响应此账号…」「为避免继续
// 自动循环，我会暂停响应此账号约 30 分钟」。它们读起来像系统弹窗，而且把「账号」
// 「响应」「暂停」这套后台词汇直接倒进群聊。现在统一走 generateReplyPauseHint，由主
// 模型带人设写一句自然的话；写不出来就什么都不发——宁可不说，也不要退回模板。
//
// 提示里不说具体多久：时长本来就是 10 到 30 分钟之间随机的（见
// randomReplySuppressionDuration），报一个精确数字既不准，也正是那股机器味的来源。
func (r *Runtime) sendReplyPauseHint(ctx context.Context, event MessageEvent, item ReplySuppression) {
	hint, err := r.generateReplyPauseHint(ctx, event)
	if err != nil || hint == "" {
		r.recordReplySuppressionNotice(event, item, false, err, nil)
		return
	}
	msg := OutgoingMessage{Text: hint}
	if event.Kind == EventKindGroup {
		msg.GroupID = event.GroupID
	} else {
		msg.UserID = event.UserID
	}
	sendErr := r.sendOutgoing(ctx, event, msg)
	r.recordReplySuppressionNotice(event, item, true, nil, sendErr)
}

const replyPauseHintPrompt = `用你自己的语气说一句话，告诉对方你接下来一段时间不接话了。
要求：
1. 就是随口提一句，像人要去忙别的了那样，不是系统通知。
2. 不要说具体停多久，不要出现暂停、响应、账号、循环、检测这类词。
3. 不要解释原因，不要责怪对方，不要说教。
4. 只输出一句自然中文纯文本，不得使用 @、账号、昵称、引用、CQ 码、Markdown、表情或引号。
5. 最多 30 个汉字。`

// 输出只过 sanitizeReplyPauseHint 这道闸，不按格式解析，所以整段都能改；
// 但那几个后台词汇照样会被拦，改掉第 2 条只会让提示更常发不出去。
var promptReplyPauseHintSpec = registerPrompt(PromptSpec{
	Key:     "audit.pause_hint",
	Group:   PromptGroupAudit,
	Title:   "收声提示",
	Usage:   "机器人决定暂时不接某人的话时（空转、连续拒答等），按人设说一句要去忙了。含暂停、响应、账号、循环、检测、系统、@ 或 CQ 码的结果会被丢掉，这时什么都不发。",
	Default: replyPauseHintPrompt,
})

func (r *Runtime) generateReplyPauseHint(ctx context.Context, event MessageEvent) (string, error) {
	ctx = withLLMUsagePurpose(withLLMUsageContext(ctx, event), "reply_suppression_notice")
	messages := r.withUserFacingPersona(event, []llm.Message{
		{Role: llm.RoleSystem, Content: r.effectiveConfigForEvent(event).prompt(promptReplyPauseHintSpec)},
		{Role: llm.RoleUser, Content: "现在说这一句。"},
	})
	callCtx := ctx
	// 和其他提示改写一样走后台生成。runLLMProvider 按对话分组取，对话那一档总有
	// 绑定，会盖过用途归属。
	raw, err := r.runLLMProviderForGroup(callCtx, llm.GroupBackground, func(client LLMProvider) (string, error) {
		resp, err := client.Generate(callCtx, llm.GenerateRequest{Messages: messages})
		if err != nil {
			return "", err
		}
		return resp.Text, nil
	})
	if err != nil {
		return "", err
	}
	hint := sanitizeReplyPauseHint(raw)
	if hint == "" {
		return "", fmt.Errorf("收声提示为空或含有不该出现的内容")
	}
	return hint, nil
}

// sanitizeReplyPauseHint 拦掉点名、账号和后台词汇：这句话要读起来像人随口说的，
// 漏出「暂停响应此账号」里的任何一个词都会立刻把它打回系统通知。
func sanitizeReplyPauseHint(raw string) string {
	if strings.Contains(raw, "@") || strings.Contains(raw, "[CQ:") || replySuppressionAccountPattern.MatchString(raw) {
		return ""
	}
	// 中文引号一起剥掉：提示词里写了不要加引号，模型照样常给「」括起来，留着就成了
	// 一句被引述的话，不是它自己在说。
	raw = strings.Trim(strings.TrimSpace(raw), "`\"' 「」“”‘’")
	raw = PlainText(CQToSegments(raw))
	raw = normalizeChatWhitespace(raw)
	for _, banned := range []string{"暂停", "响应", "账号", "循环", "检测", "系统"} {
		if strings.Contains(raw, banned) {
			return ""
		}
	}
	if len([]rune(raw)) > 30 {
		return ""
	}
	return strings.TrimSpace(raw)
}

func (r *Runtime) recordReplySuppressionNotice(event MessageEvent, item ReplySuppression, llmGenerated bool, generationErr, sendErr error) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	action := "response_suppression_notice_sent"
	message := "响应限制提示已发送"
	kind := applog.KindOperation
	level := applog.LevelInfo
	detail := ""
	if sendErr != nil {
		action = "response_suppression_notice_failed"
		message = "响应限制提示发送失败"
		kind = applog.KindError
		level = applog.LevelError
		detail = sendErr.Error()
	}
	metadata := map[string]any{
		"group_id": item.GroupID, "user_id": item.UserID, "until": item.Until,
		"trigger_message_id": item.TriggerMessageID, "llm_generated": llmGenerated,
	}
	if generationErr != nil {
		metadata["generation_error"] = generationErr.Error()
	}
	logCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind: kind, Level: level, Action: action, Message: message, Detail: detail,
		Actor: oneBotEventActor(event), Target: item.UserID, Metadata: metadata,
	})
}

func (r *Runtime) recordReplySuppression(event MessageEvent, item ReplySuppression, action, message string, operationErr error) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	kind := applog.KindOperation
	level := applog.LevelInfo
	detail := ""
	if operationErr != nil {
		kind = applog.KindError
		level = applog.LevelError
		detail = operationErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind: kind, Level: level, Action: action, Message: message, Detail: detail,
		Actor: oneBotEventActor(event), Target: item.UserID,
		Metadata: map[string]any{
			"group_id": item.GroupID, "user_id": item.UserID, "until": item.Until,
			"trigger_message_id": item.TriggerMessageID, "reason": item.Reason,
		},
	})
}

func (r *Runtime) recordReplySuppressionBlocked(event MessageEvent, item ReplySuppression) {
	r.recordReplySuppression(event, item, "response_suppression_blocked", "响应限制已拦截用户消息", nil)
}
