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
		!PlatformSupportsRichText(firstNonEmpty(event.Platform, cfg.Platform))
	limits.SentenceMaxChars = cfg.MaxReplyChars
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

// 先给显式分条和换行留出位置，再用剩余条数拆单行闲聊。多行内容沿用原来的排版，
// 模型已经分过条时只拆长句，避免把短短的几句接话继续拆碎。
func splitPlainChatLines(groups [][]string, limits chatSplitLimits) {
	remaining := limits.lineSplitMaxBubbles()
	for _, group := range groups {
		remaining -= len(group)
	}
	for i, group := range groups {
		if remaining <= 0 {
			break
		}
		if len(group) != 1 || strings.ContainsAny(group[0], "\r\n") {
			continue
		}
		line := group[0]
		lead := leadingAddressMarkersLength(line)
		body := line[lead:]
		if limits.SentenceMaxChars > 0 && utf8.RuneCountInString(body) > limits.SentenceMaxChars {
			continue
		}
		// 冒号结尾的引导语和小节标题都保持完整，避免再从中间的逗号拆开。
		if isStructuredReplyLine(body) || isReplyQuoteLine(body) || isReplyBlockLeadIn(body) {
			continue
		}
		parts := maibotreply.SplitSentences(body, remaining+1, len(groups) > 1)
		if len(parts) > 1 {
			parts[0] = line[:lead] + parts[0]
			groups[i] = parts
			remaining -= len(parts) - 1
		}
	}
}
