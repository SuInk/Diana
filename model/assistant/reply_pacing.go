package assistant

import (
	"strings"
	"unicode/utf8"

	maibotreply "github.com/SuInk/diana/internal/replycomposer"
)

// 插话和被点名的回复用同一套分条规则；本轮「一条发送 / 按内容分条」另行覆盖。
func splitEventChatReply(reply string, cfg BotConfig, event MessageEvent) []string {
	limits := chatSplitLimitsForEvent(cfg, event)
	// 超出单条上限的回复由 replyLengthPlan 先规划分条，避免检查长度时
	// 临时拆开、实际发送时却拿到没有显式分界的超长原文。
	limits.SentenceSplit = !event.webChat && !event.voiceCall && (event.Kind == EventKindGroup || event.Kind == EventKindPrivate) &&
		!PlatformSupportsRichText(firstNonEmpty(event.Platform, cfg.Platform)) &&
		(cfg.MaxReplyChars <= 0 || utf8.RuneCountInString(reply) <= cfg.MaxReplyChars)
	return splitChatReply(reply, limits)
}

// Prompt construction and delivery must agree on whether a newline splits.
func chatSplitLimitsForEvent(cfg BotConfig, event MessageEvent) chatSplitLimits {
	limits := chatSplitLimitsFrom(cfg)
	limits.KeepPeriods = event.voiceCall
	if event.replyLineBreakMode != "" {
		limits.LineBreakMode = event.replyLineBreakMode
	}
	if event.replyDeliveryMode != "" {
		return replyDeliveryLimits(limits, event.replyDeliveryMode)
	}
	return limits
}

func supportsOneBotGroupTool(cfg BotConfig, event MessageEvent) bool {
	platform := NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform))
	return event.Kind == EventKindGroup && (platform == PlatformOneBotV11 || platform == PlatformTelegram || platform == PlatformQQOfficial)
}

// 先执行显式分条和自定义规则。只剩一行普通文本才需要猜分界，引用和 @ 留在首条。
func splitPlainChatLine(reply string, limits chatSplitLimits) []string {
	if limits.MarkerOnly || limits.Document || strings.ContainsAny(reply, "\r\n") {
		return []string{reply}
	}
	lead := leadingAddressMarkersLength(reply)
	body := reply[lead:]
	if isStructuredReplyLine(body) || isReplyQuoteLine(body) || isDocumentSectionLabel(body) {
		return []string{reply}
	}
	parts := maibotreply.SplitSentences(body, limits.lineSplitMaxBubbles())
	parts[0] = reply[:lead] + parts[0]
	return parts
}
