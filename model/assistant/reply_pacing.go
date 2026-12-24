package assistant

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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
		parts := splitChatProse(body, remaining+1, len(groups) > 1)
		if len(parts) > 1 {
			parts[0] = line[:lead] + parts[0]
			groups[i] = parts
			remaining -= len(parts) - 1
		}
	}
}

// 群聊行内公式在发送前可能已转成纯文本，运算符两侧的空格仍属于公式。
var spacedMathOperator = regexp.MustCompile(`\s[\p{Sm}*/-]\s`)

// splitChatProse 每轮只选一个断点。优先拆有完整句子的长气泡，条数用尽就
// 保留其他原文。带链接、行内代码和标记的行不在这里猜测断点。
func splitChatProse(line string, limit int, explicit bool) []string {
	parts := []string{line}
	if strings.Contains(line, "://") || strings.ContainsAny(line, "`<>") || strings.Contains(line, "[CQ:") ||
		hasMathDelimiter(line) || spacedMathOperator.MatchString(line) {
		return parts
	}
	// 短消息即使有好几个句号也只拆一次，长消息每满 30 字再多给一个断点。
	limit = min(limit, max(2, 1+utf8.RuneCountInString(line)/30))
	for len(parts) < limit {
		best, score := 0, 0
		var left, right string
		for i, part := range parts {
			a, b, weight := chatProseCut(part, explicit)
			if weight > score {
				best, score, left, right = i, weight, a, b
			}
		}
		if score == 0 {
			break
		}
		parts[best] = left
		parts = slices.Insert(parts, best+1, right)
	}
	return parts
}

// 完整句子两边都要有足够的正文。已有显式分条或只能在逗号、空格处停顿时，
// 至少满 30 字才拆，且每边至少有 10 字，避免把短尾巴单发。
func chatProseCut(text string, explicit bool) (left, right string, score int) {
	chars := []rune(text)
	if len(chars) < 8 || explicit && len(chars) < 30 {
		return
	}
	// 句尾的语气符号不单独计入正文长度。
	bodyEnd := len(chars)
	for bodyEnd > 0 && (unicode.IsPunct(chars[bodyEnd-1]) || unicode.IsSymbol(chars[bodyEnd-1])) {
		bodyEnd--
	}
	pairs := map[rune]rune{
		'（': '）', '(': ')', '「': '」', '『': '』', '“': '”', '‘': '’',
		'【': '】', '[': ']', '《': '》', '"': '"',
	}
	var stack []rune
	start, end := 0, 0
	for i, ch := range chars {
		if n := len(stack); n > 0 && stack[n-1] == ch {
			stack = stack[:n-1]
			continue
		}
		if closing, ok := pairs[ch]; ok {
			stack = append(stack, closing)
			continue
		}
		if len(stack) != 0 || i+1 == len(chars) {
			continue
		}
		hard := isSentenceEnd(ch) && ch != '…'
		if !hard && ch != '，' && !unicode.IsSpace(ch) {
			continue
		}
		if isSentenceEnd(chars[i+1]) || strings.ContainsRune("!?，～", chars[i+1]) ||
			(unicode.IsSpace(ch) && i > 0 && unicode.IsSpace(chars[i-1])) {
			continue
		}
		a, b := i, i+1
		minSide := 10
		if hard {
			a++
			minSide = 4
		} else if len(chars) < 30 {
			continue
		}
		for b < len(chars) && unicode.IsSpace(chars[b]) {
			b++
		}
		shorter := min(a, bodyEnd-b)
		if shorter < minSide {
			continue
		}
		weight := shorter
		if hard {
			weight += len(chars)
		}
		if weight > score {
			start, end, score = a, b, weight
		}
	}
	if score > 0 {
		left, right = strings.TrimSpace(string(chars[:start])), string(chars[end:])
	}
	return
}
