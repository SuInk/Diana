// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// ReplyTarget 记下机器人自己的一条群发言在回哪条消息。群里几个人同时说话时，只看
// 「Diana: 对」分不出是在答谁；2026-12-23 抽查主回复上下文，84% 至少有一条这样的发言。
type ReplyTarget struct {
	MessageID  string `json:"message_id"`
	UserID     string `json:"user_id,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
}

func (target *ReplyTarget) same(other *ReplyTarget) bool {
	if target == nil || other == nil {
		return target == other
	}
	return target.MessageID == other.MessageID
}

// replyTargetOf 从触发回复的事件取回复对象。私聊只有两个人，不用标；提醒这类自己拼的
// 事件没有平台消息号，也就没有回复对象。
func replyTargetOf(source MessageEvent) *ReplyTarget {
	id := strings.TrimSpace(source.MessageID)
	if source.Kind != EventKindGroup || source.Outbound || isNarrationHistoryEvent(source) ||
		strings.TrimSpace(source.UserID) == "" || !replyMarkerIDAcceptable(source.Platform, id) {
		return nil
	}
	return &ReplyTarget{MessageID: id, UserID: strings.TrimSpace(source.UserID), SenderName: strings.TrimSpace(source.SenderName)}
}

func (target *ReplyTarget) label() string {
	if target == nil {
		return ""
	}
	return formatPromptIdentity(target.SenderName, target.UserID) + "#" + target.MessageID
}

// historyReplyTarget 是历史里一条自己的发言要标的回复对象。正文已经带平台引用的不再标。
func historyReplyTarget(event MessageEvent) string {
	if len(replyReferenceIDs(event.Segments)) > 0 {
		return ""
	}
	return event.ReplyTarget.label()
}
