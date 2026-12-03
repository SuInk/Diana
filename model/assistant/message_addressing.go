package assistant

import (
	"strings"
)

// Target is self/other/unknown, independent of whether the bot may join in.
type MessageMention struct {
	UserID   string `json:"user_id,omitempty"`
	Username string `json:"username,omitempty"`
	// UsernameKnown distinguishes a missing observation from an explicitly absent username.
	UsernameKnown bool   `json:"username_known,omitempty"`
	Target        string `json:"target"`
}

type messageAddressing struct {
	ChatType       string           `json:"chat_type,omitempty"`
	ReplyTarget    string           `json:"reply_target"`
	ReplyMessageID string           `json:"reply_message_id,omitempty"`
	ReplyUserID    string           `json:"reply_user_id,omitempty"`
	ReplySender    string           `json:"reply_sender,omitempty"`
	Mentions       []MessageMention `json:"mentions"`
	MentionsSelf   bool             `json:"mentions_self"`
	MentionsOther  bool             `json:"mentions_other"`
}

func addressingForEvent(event MessageEvent, cfg BotConfig) messageAddressing {
	self := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	classify := func(id string) string {
		if strings.TrimSpace(id) == "" || self == "" {
			return "unknown"
		}
		if strings.TrimSpace(id) == self {
			return "self"
		}
		return "other"
	}
	out := messageAddressing{ReplyTarget: "none", Mentions: []MessageMention{}}
	switch event.Kind {
	case EventKindPrivate:
		out.ChatType = "private"
	case EventKindGroup:
		out.ChatType = "group"
	}
	for _, segment := range event.Segments {
		if segment.Type == "reply" {
			out.ReplyTarget = "unknown"
			out.ReplyMessageID = strings.TrimSpace(segment.Data["id"])
		}
	}
	if q := event.Quoted; q != nil && !q.Semantic {
		out.ReplyTarget = classify(q.UserID)
		out.ReplyMessageID = q.MessageID
		out.ReplyUserID = q.UserID
		out.ReplySender = q.SenderName
	}
	for _, mention := range event.MentionTargets {
		if mention.UserID != "" {
			mention.Target = classify(mention.UserID)
		}
		out.Mentions = append(out.Mentions, mention)
	}
	for _, segment := range event.Segments {
		if segment.Type != "at" {
			continue
		}
		id := firstNonEmpty(segment.Data["qq"], segment.Data["user_id"])
		target := classify(id)
		if id == "all" {
			target = "all"
		}
		mention := MessageMention{UserID: id, Target: target}
		if name := neutralizeIdentityMarkers(AtMentionName(segment)); name != "" && name != id {
			mention.Username = name
		}
		out.Mentions = append(out.Mentions, mention)
	}
	for _, m := range out.Mentions {
		out.MentionsSelf = out.MentionsSelf || m.Target == "self"
		out.MentionsOther = out.MentionsOther || m.Target == "other"
	}
	// QQ 官方机器人把 @ 机器人的那一段从正文里剥掉了，只在 ToMe 上留下被点名的结论。
	// 不补上的话模型看到 mentions_self=false，会把明明叫它的话当成群友闲聊而不出声。
	if event.Kind == EventKindGroup && event.ToMe && !out.MentionsSelf && NormalizePlatformID(event.Platform) == PlatformQQOfficial {
		out.Mentions = append(out.Mentions, MessageMention{UserID: self, Target: "self"})
		out.MentionsSelf = true
	}
	return out
}

const messageAddressingRule = "【当前消息的对话对象】标明会话类型（chat_type=private 一对一私聊，无需点名；group 群聊）、引用对象（reply_target=self 你 / other 他人 / none 无 / unknown 未知）与本条 @ 提及（mentions）。勿把 unknown 当自己，勿仅凭正文含“你”或 @ 断定在喊你；旁观接话时勿冒充被引用或被提及的人。"

// 这段同时附在旧版意图路由的运行时约束末尾，两处读同一个覆盖值。
var promptMessageAddressingSpec = ruleSpec("message_addressing", "引用与提及关系说明", "每轮放在历史之前的稳定头部，说明尾部「当前消息的对话对象」各字段的含义；旧版意图路由也会附上。chat_type、reply_target、mentions 这些字段名和取值由运行时生成，改动时保持原样。", messageAddressingRule)

// addressingPrompt 以紧凑键值对渲染本轮的引用与提及关系，省去冗余空字段与 JSON 语法噪音。
func addressingPrompt(event MessageEvent, cfg BotConfig) string {
	addr := addressingForEvent(event, cfg)
	if firstNonEmpty(addr.ReplyTarget, "none") == "none" && len(addr.Mentions) == 0 && !addr.MentionsSelf && !addr.MentionsOther {
		return ""
	}
	var parts []string
	if addr.ChatType != "" {
		parts = append(parts, "chat_type="+addr.ChatType)
	}
	replyPart := "reply_target=" + firstNonEmpty(addr.ReplyTarget, "none")
	var replyMeta []string
	if addr.ReplySender != "" {
		replyMeta = append(replyMeta, addr.ReplySender)
	}
	if addr.ReplyUserID != "" {
		replyMeta = append(replyMeta, "id="+addr.ReplyUserID)
	}
	if addr.ReplyMessageID != "" {
		replyMeta = append(replyMeta, "msg="+addr.ReplyMessageID)
	}
	if len(replyMeta) > 0 {
		replyPart += "(" + strings.Join(replyMeta, ", ") + ")"
	}
	parts = append(parts, replyPart)
	if addr.MentionsSelf {
		parts = append(parts, "mentions_self=true")
	}
	if addr.MentionsOther {
		parts = append(parts, "mentions_other=true")
	}
	if len(addr.Mentions) > 0 {
		items := make([]string, 0, len(addr.Mentions))
		for _, m := range addr.Mentions {
			label := m.Username
			var detail []string
			if m.UserID != "" {
				detail = append(detail, "id="+m.UserID)
			}
			if m.Target != "" {
				detail = append(detail, "target="+m.Target)
			}
			if label != "" && len(detail) > 0 {
				items = append(items, label+"("+strings.Join(detail, ", ")+")")
			} else if label != "" {
				items = append(items, label)
			} else {
				items = append(items, strings.Join(detail, ", "))
			}
		}
		parts = append(parts, "mentions=["+strings.Join(items, "; ")+"]")
	}
	return "\n【当前消息的对话对象】\n" + strings.Join(parts, "; ")
}
