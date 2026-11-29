package assistant

import (
	"encoding/json"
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

const messageAddressingRule = "addressing 是平台会话类型、引用与提及关系。chat_type=private 表示一对一私聊（消息都是直接发给你的，mentions_self=false 属正常），chat_type=group 表示群聊。reply_target=self 表示回复你，other 表示回复其他人，none 表示没有直接引用，unknown 表示无法确认；mentions 的 target 同理。不要把未知当成自己，也不要仅凭正文含 @ 或‘你’断定在喊你。允许旁观接话不代表你是原对话对象；参与别人的对话时，不要冒充被引用者或被提及者。引用别人但另有明确提及自己时，结合用户完整请求判断。"

// 这段同时附在旧版意图路由的运行时约束末尾，两处读同一个覆盖值。
var promptMessageAddressingSpec = ruleSpec("message_addressing", "引用与提及关系说明", "每轮放在历史之前的稳定头部，说明尾部「当前消息的对话对象」各字段的含义；旧版意图路由也会附上。chat_type、reply_target、mentions 这些字段名和取值由运行时生成，改动时保持原样。", messageAddressingRule)

// addressingPrompt 只放本轮的引用与提及数据；字段说明逐字不变，在头部（promptMessageAddressingSpec）。
func addressingPrompt(event MessageEvent, cfg BotConfig) string {
	body, _ := json.Marshal(addressingForEvent(event, cfg))
	return "\n【当前消息的对话对象】\n" + string(body)
}
