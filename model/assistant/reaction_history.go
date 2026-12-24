// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// 机器人贴的表情进会话历史。以前贴成功只写操作日志，下一轮的模型看不到：2026-12-24
// 群里让机器人贴 ㊗️，它贴上了，一分钟后被问起却说没贴成。
//
// 和戳一戳一样记成旁白，不算发言。贴表情比戳人频繁得多，所以旁白只给主回复和历史检索看：
// 接话评分、冷场和收尾这些旁路按「最近几条是谁说的」判断，读历史时先滤掉
// （见 withoutReactionHistory），贴一下不会被当成机器人刚说过话或有人接了话。
const (
	reactionHistorySubType  = "bot_reaction"
	reactionHistoryIDPrefix = "local-reaction-"
	reactionHistoryHead     = "[贴表情] "
)

func isReactionHistoryEvent(event MessageEvent) bool {
	return event.SubType == reactionHistorySubType && (event.Kind == EventKindGroup || event.Kind == EventKindPrivate)
}

// withoutReactionHistory 返回去掉贴表情旁白的历史，没有旁白时原样返回。
func withoutReactionHistory(history []MessageEvent) []MessageEvent {
	if !slices.ContainsFunc(history, isReactionHistoryEvent) {
		return history
	}
	kept := make([]MessageEvent, 0, len(history))
	for _, item := range history {
		if !isReactionHistoryEvent(item) {
			kept = append(kept, item)
		}
	}
	return kept
}

// rememberSentReaction 把贴成功的表情记进会话历史。source 是触发这一轮的事件，label 是
// 贴了什么（见 reactionLabel）。
func (r *Runtime) rememberSentReaction(source MessageEvent, targetID, label string) {
	source = r.withOutboundHistoryNamespace(source)
	cfg := r.effectiveConfigForEvent(source)
	selfID := firstNonEmpty(strings.TrimSpace(source.SelfID), strings.TrimSpace(cfg.BotAccount), "bot")
	text := reactionHistoryHead + "给 " + r.reactionTargetSender(source, targetID, selfID) + " 的 #" + targetID + " 贴了 " + label
	event := MessageEvent{
		Platform:         source.Platform,
		ProfileID:        source.ProfileID,
		ContextNamespace: source.ContextNamespace,
		Kind:             EventKindPrivate,
		SubType:          reactionHistorySubType,
		Time:             r.outboundEventTime(source, 0),
		SelfID:           selfID,
		// 私聊的会话键跟着对方走，UserID 得留着对方的；群里按发言人记。
		UserID:      source.UserID,
		TargetID:    targetID,
		MessageID:   reactionHistoryIDPrefix + uuid.NewString(),
		MessageType: "private",
		RawMessage:  text,
		Segments:    []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
		SenderName:  firstNonEmpty(strings.TrimSpace(cfg.Name), "Diana"),
		Outbound:    true,
	}
	if source.Kind == EventKindGroup {
		event.Kind = EventKindGroup
		event.GroupID = source.GroupID
		event.UserID = selfID
		event.MessageType = "group"
	}
	r.remember(event)
}

// reactionTargetSender 是被贴的那条消息的发送者称呼，机器人自己的写「自己」。
func (r *Runtime) reactionTargetSender(source MessageEvent, targetID, selfID string) string {
	name, userID := "", ""
	if strings.TrimSpace(source.MessageID) == targetID {
		name, userID = source.SenderName, source.UserID
	} else if source.Quoted != nil && strings.TrimSpace(source.Quoted.MessageID) == targetID {
		name, userID = source.Quoted.SenderName, source.Quoted.UserID
	} else {
		r.mu.RLock()
		history := r.history[sessionKey(source)]
		for i := len(history) - 1; i >= 0; i-- {
			if strings.TrimSpace(history[i].MessageID) != targetID {
				continue
			}
			name, userID = history[i].SenderName, history[i].UserID
			if history[i].Outbound {
				userID = selfID
			}
			break
		}
		r.mu.RUnlock()
	}
	name, userID = strings.TrimSpace(name), strings.TrimSpace(userID)
	switch {
	case userID != "" && userID == selfID:
		return "自己"
	case name == "" && userID == "":
		return "对方"
	}
	return formatPromptIdentity(name, userID)
}

// reactionHistoryPromptText 给主回复看的那一行旁白。
func reactionHistoryPromptText(event MessageEvent) string {
	text := strings.TrimPrefix(strings.TrimSpace(PlainText(event.Segments)), strings.TrimSpace(reactionHistoryHead))
	return historyLinePrefix(event) + reactionHistoryHead + "你 " + strings.TrimSpace(text)
}

// reactionLabel 把贴出去的表情写成看得懂的样子：QQ 的数字 ID 换回 emoji 或表情名。
func reactionLabel(raw, sent string) string {
	if raw = strings.TrimSpace(raw); raw != "" && !isNumericReactionID(raw) {
		return raw
	}
	if !isNumericReactionID(sent) {
		return sent
	}
	if code, err := strconv.ParseInt(sent, 10, 32); err == nil && isEmojiRune(rune(code)) {
		return string(rune(code))
	}
	var names []string
	for name, id := range oneBotReactionEmojiIDs {
		if id == sent {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "QQ 表情 " + sent
	}
	return slices.Min(names)
}
