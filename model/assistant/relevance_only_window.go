// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"strings"
	"time"
)

// 语义判断下闲聊关掉时，接话评分只剩一个问题：这条没 @、没引用、没点名的
// 消息是不是在跟机器人说话。机器人很久没在这个群开过口，答案几乎总是「不是」——
// 冲着它来的话会 @ 它、引用它或叫它的名字，那些走直接触发，不经过这里。为这类
// 消息每条都调一次评分模型，钱基本白花。
//
// 所以这种情况下评分只在机器人上次在本会话说话之后的一段里生效：30 分钟以内，或者它说话
// 后群里还没过 3 条消息，两个都过了才不调模型。只看时间的话，安静的群里隔一个多
// 小时有人顺着机器人那句往下问「那 xx 呢」就接不上；只看条数，热闹的群里几分钟就
// 刷过去了。过了窗口等下一次直接触发把它重新打开。闲聊开着时不受影响，评分那一路
// 本来就要看每条消息。

const (
	// relevanceOnlyActiveWindow 是闲聊关闭时，机器人在本会话说过话后仍照常评分的时长。
	relevanceOnlyActiveWindow = 30 * time.Minute
	// relevanceOnlyFollowupMessages 是机器人说话后，不论隔多久都照常评分的群消息条数。
	relevanceOnlyFollowupMessages = 3
	defaultQuickFollowupWindow    = 45 * time.Second
	defaultQuickFollowupWait      = 3 * time.Second
	// 仅 @ 和提及模式「回复后继续判断」的默认值和上限，默认沿用上面闲聊关闭时的口径。
	maxMentionFollowupMinutes  = 24 * 60
	maxMentionFollowupMessages = 50
	// 按可配置上限记录插话，避免群自定义长窗口内的插话被漏掉。
	maxQuickFollowupWindowSeconds = 300
	maxQuickFollowupWindow        = maxQuickFollowupWindowSeconds * time.Second
)

func (p ParticipationPreferences) quickFollowupTimings() (window, wait time.Duration) {
	if p.QuickFollowupDisabled {
		return 0, 0
	}
	window, wait = defaultQuickFollowupWindow, defaultQuickFollowupWait
	if p.QuickFollowupWindowSeconds > 0 {
		window = time.Duration(p.QuickFollowupWindowSeconds) * time.Second
	}
	if p.QuickFollowupWaitSeconds > 0 {
		wait = time.Duration(p.QuickFollowupWaitSeconds) * time.Second
	}
	return window, wait
}

type groupReplyTimes struct {
	last     time.Time
	bySender map[string]groupFollowup
	// unasked 是最近没人在等的回复各自的发出时间，见 aside_timing.go。
	unasked []time.Time
}

type groupFollowup struct {
	repliedAt     time.Time
	interruptedAt time.Time
}

// relevanceOnlyDormant 报告这条消息该不该因为「闲聊关着、机器人又很久没说话」
// 跳过接话评分。
func (r *Runtime) relevanceOnlyDormant(event MessageEvent, cfg BotConfig, now time.Time) bool {
	participation := cfg.chatInSettings().Participation
	if participation == nil {
		return false
	}
	if participation.chatLevel() != "off" {
		return false
	}
	return !r.botSpokeRecently(event, cfg, now, relevanceOnlyActiveWindow, relevanceOnlyFollowupMessages)
}

// mentionFollowupWindow 返回仅 @ 和提及模式下「回复后继续判断」的时长和条数；
// 没开时 ok 为 false。两个值都没填按闲聊关闭时的默认口径（30 分钟、3 条）。
func (p ParticipationPreferences) mentionFollowupWindow() (window time.Duration, messages int, ok bool) {
	if p.TriggerMode != triggerModeMention || !p.MentionFollowupEnabled {
		return 0, 0, false
	}
	if p.MentionFollowupMinutes == 0 && p.MentionFollowupMessages == 0 {
		return relevanceOnlyActiveWindow, relevanceOnlyFollowupMessages, true
	}
	return time.Duration(p.MentionFollowupMinutes) * time.Minute, p.MentionFollowupMessages, true
}

// mentionFollowupRouting 报告仅 @ 和提及模式下这条消息是否还在机器人说话后的
// 判断窗口里。在的话返回一份改成语义判断、闲聊关闭的配置：只评是不是在跟机器人说话。
func (r *Runtime) mentionFollowupRouting(event MessageEvent, cfg BotConfig, now time.Time) (BotConfig, string, bool) {
	p := cfg.participationPreferences()
	window, messages, ok := p.mentionFollowupWindow()
	if !ok || event.Kind != EventKindGroup || !r.hasProactiveReplyRouter() || !r.botSpokeRecently(event, cfg, now, window, messages) {
		return cfg, "", false
	}
	p.TriggerMode, p.ChatLevel = triggerModeSemantic, "off"
	cfg.Participation = &p
	var parts []string
	if window > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟内", int(window/time.Minute)))
	}
	if messages > 0 {
		parts = append(parts, fmt.Sprintf("之后头 %d 条", messages))
	}
	return cfg, "仅 @ 和提及：机器人说话后" + strings.Join(parts, "或") + "，继续判断是不是在跟它说话；", true
}

// botSpokeRecently 报告机器人上次在本会话说话是否在 window 以内，或者之后还没过
// messages 条消息（当前这条不算）。两个值为 0 的那一项不算。
func (r *Runtime) botSpokeRecently(event MessageEvent, cfg BotConfig, now time.Time, window time.Duration, messages int) bool {
	// 先看回复发出时记下的时间，它不受上下文条数限制：热闹的群里几分钟就能把机器人
	// 那句挤出最近历史。内存里没有（刚重启）或已经过期时再从历史里找，提醒这类不走
	// 回复流程的发言也在里面。
	if window > 0 {
		r.mu.RLock()
		last := r.groupReplies[chatInCooldownKey(event)].last
		r.mu.RUnlock()
		if !last.IsZero() && now.Sub(last) <= window {
			return true
		}
	}
	last, since, ok := r.lastBotReplyInHistory(event, cfg)
	if !ok {
		return false
	}
	return messages > 0 && since < messages || window > 0 && !last.IsZero() && now.Sub(last) <= window
}

// lastBotReplyInHistory 在本会话最近历史里找机器人最后一句话，返回它的时间（历史
// 没记时间时为零值）和它后面又过了几条消息，当前这条不算。判定口径和
// lastBotReplyAt 一致。
func (r *Runtime) lastBotReplyInHistory(event MessageEvent, cfg BotConfig) (time.Time, int, bool) {
	botID := firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(event.SelfID))
	history, _ := r.sessionContextHistory(event)
	since := 0
	for i := len(history) - 1; i >= 0; i-- {
		item := history[i]
		if strings.TrimSpace(item.MessageID) != "" && item.MessageID == event.MessageID {
			continue
		}
		if strings.TrimSpace(item.botReply) == "" && !assistantHistoryEvent(item, botID) {
			since++
			continue
		}
		if item.Time <= 0 {
			return time.Time{}, since, true
		}
		return time.Unix(item.Time, 0), since, true
	}
	return time.Time{}, since, false
}

// markGroupReplied 只记录真正发出去的群回复。同群可能同时回复多人，按人保留追问窗口内的回复时间。
func (r *Runtime) markGroupReplied(event MessageEvent) {
	if event.Kind != EventKindGroup {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.groupReplies == nil {
		r.groupReplies = make(map[string]groupReplyTimes)
	}
	key := chatInCooldownKey(event)
	replies := r.groupReplies[key]
	replies.last = time.Now()
	for sender, followup := range replies.bySender {
		if replies.last.Sub(followup.repliedAt) > maxQuickFollowupWindow {
			delete(replies.bySender, sender)
		}
	}
	if sender := strings.TrimSpace(event.UserID); sender != "" {
		if replies.bySender == nil {
			replies.bySender = make(map[string]groupFollowup)
		}
		replies.bySender[sender] = groupFollowup{repliedAt: replies.last}
	}
	if event.chatInReply {
		replies.unasked = append(recentUnasked(replies.unasked, replies.last), replies.last)
	} else {
		replies.unasked = nil
	}
	r.groupReplies[key] = replies
}

// 在入队前记录其他真人首次插话的时间。不能等评分时再看最后发言人：
// 图片处理等步骤会让先到的消息后进入评分，原发言人再次开口也不能抹掉中间的插话。
func (r *Runtime) noteGroupInterruption(event MessageEvent) {
	sender := strings.TrimSpace(event.UserID)
	if event.Kind != EventKindGroup || sender == "" || event.BackfillHistoryOnly || event.Outbound || event.selfSent {
		return
	}
	now := time.Now()
	key := chatInCooldownKey(event)
	r.mu.RLock()
	last := r.groupReplies[key].last
	r.mu.RUnlock()
	if last.IsZero() || now.Sub(last) > maxQuickFollowupWindow || r.isSelfMessage(event) || r.senderKnownAsBot(event) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	bySender := r.groupReplies[key].bySender
	for user, followup := range bySender {
		if user == sender || now.Before(followup.repliedAt) || (event.Time > 0 && event.Time < followup.repliedAt.Unix()) {
			continue
		}
		if followup.interruptedAt.IsZero() || now.Before(followup.interruptedAt) {
			followup.interruptedAt = now
			bySender[user] = followup
		}
	}
}

func (r *Runtime) recentGroupFollowup(event MessageEvent, botID string, now time.Time, window time.Duration) bool {
	if event.Quoted != nil || eventHasSegmentType(event, "reply") || mentionsSomeoneElseFor(event, botID) {
		return false
	}
	r.mu.RLock()
	followup, ok := r.groupReplies[chatInCooldownKey(event)].bySender[strings.TrimSpace(event.UserID)]
	r.mu.RUnlock()
	arrived := now
	if probe := event.backlogProbe; probe != nil && !probe.EnqueuedAt.IsZero() {
		arrived = probe.EnqueuedAt
	}
	if !ok || (!followup.interruptedAt.IsZero() && !arrived.Before(followup.interruptedAt)) {
		return false
	}
	// 平台时间精确到秒。排队到回复后才处理的旧消息不算追问。
	at := followup.repliedAt
	return (event.Time <= 0 || event.Time >= at.Unix()) && !arrived.Before(at) && arrived.Sub(at) <= window
}
