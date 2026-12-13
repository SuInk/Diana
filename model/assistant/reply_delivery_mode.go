package assistant

import (
	"regexp"
	"strings"
)

type replyDeliveryMode string
type replyLineBreakMode string

const (
	replyDeliverySingle      replyDeliveryMode  = "single"
	replyDeliveryAuto        replyDeliveryMode  = "auto"
	replySingleMarker                           = "<diana-single/>"
	replyAutoMarker                             = "<diana-auto/>"
	replyLinesPreserve       replyLineBreakMode = "preserve"
	replyLinesCompact        replyLineBreakMode = "compact"
	replyLinesPreserveMarker                    = "<diana-lines-preserve/>"
	replyLinesCompactMarker                     = "<diana-lines-compact/>"
)

const replyDeliveryChoiceRule = "本轮用户明确要求“一次发完/只发一条”时，在正文最前写 " + replySingleMarker + "（不写 " + notificationSplitMarker + "）；明确要求分条时写 " + replyAutoMarker + "；未指定沿用默认。仅认当前用户本轮直接要求，不展示这些内部标记。"

func replyDeliveryMarker(mode replyDeliveryMode) string {
	switch mode {
	case replyDeliverySingle:
		return replySingleMarker
	case replyDeliveryAuto:
		return replyAutoMarker
	default:
		return ""
	}
}

// Only a leading control prefix is metadata. Quoted or fenced examples remain
// ordinary content. Conflicting leading prefixes conservatively choose single.
func consumeReplyDeliveryMode(reply string) (string, replyDeliveryMode) {
	body, mode, _ := consumeReplyFormatting(reply)
	return body, mode
}

// 线上模型会把控制标记写歪：单方括号、前缀拼错（DAIAN）、仿照 XML 补一个闭合
// 标签，或者先写引用/@ 标记再写控制标记。认不出来就会原样发进群里，所以开头和
// 结尾这两个位置按形态宽松识别；正文中间的仍当普通内容。
var (
	replyControlMarkerPattern = regexp.MustCompile(`^(?:\[\[?\s*/?\s*[A-Z]{4,6}_(REPLY_SINGLE|REPLY_AUTO|LINES_PRESERVE|LINES_COMPACT)\s*\]\]?` +
		`|<\s*/?\s*diana-(single|auto|lines-preserve|lines-compact)\s*/?\s*>)`)
	replyClosingControlMarkerPattern = regexp.MustCompile(`\s*(?:\[\[?\s*/\s*[A-Z]{4,6}_(?:REPLY_SINGLE|REPLY_AUTO|LINES_PRESERVE|LINES_COMPACT)\s*\]\]?` +
		`|<\s*/\s*diana-(?:single|auto|lines-preserve|lines-compact)\s*>)\s*$`)
)

// replyControlTagNames 把标签写法映射到旧写法的名字，两种写法共用一套处理。
var replyControlTagNames = map[string]string{
	"single":         "REPLY_SINGLE",
	"auto":           "REPLY_AUTO",
	"lines-preserve": "LINES_PRESERVE",
	"lines-compact":  "LINES_COMPACT",
}

func consumeReplyFormatting(reply string) (string, replyDeliveryMode, replyLineBreakMode) {
	reply = strings.TrimSpace(reply)
	// 引用和 @ 标记由后面的发送层解析，原样留在最前面。
	lead := leadingAddressMarkersLength(reply)
	body := reply[lead:]
	var mode replyDeliveryMode
	var lines replyLineBreakMode
	consumed := false
	for {
		match := replyControlMarkerPattern.FindStringSubmatch(body)
		if match == nil {
			break
		}
		consumed = true
		switch firstNonEmpty(match[1], replyControlTagNames[match[2]]) {
		case "LINES_PRESERVE":
			lines = replyLinesPreserve
		case "LINES_COMPACT":
			lines = replyLinesCompact
		case "REPLY_SINGLE":
			mode = replyDeliverySingle
		case "REPLY_AUTO":
			if mode != replyDeliverySingle {
				mode = replyDeliveryAuto
			}
		}
		body = strings.TrimSpace(body[len(match[0]):])
	}
	if trimmed := replyClosingControlMarkerPattern.ReplaceAllString(body, ""); trimmed != body {
		body, consumed = strings.TrimSpace(trimmed), true
	}
	if !consumed {
		return reply, mode, lines
	}
	return reply[:lead] + body, mode, lines
}

// leadingAddressMarkersLength 返回开头连续的引用、@ 标记（含其后空白）的字节长度。
func leadingAddressMarkersLength(text string) int {
	offset := 0
	for {
		rest := text[offset:]
		if !strings.HasPrefix(rest, replyMarkerPrefix) && !strings.HasPrefix(rest, dianaMentionMarkerPrefix) {
			return offset
		}
		prefix := replyMarkerPrefix
		if strings.HasPrefix(rest, dianaMentionMarkerPrefix) {
			prefix = dianaMentionMarkerPrefix
		}
		end := strings.Index(rest, dianaMarkerIDSuffix)
		if end < len(prefix) || strings.ContainsAny(rest[len(prefix):end], " \t\r\n<\"") {
			return offset
		}
		end += len(dianaMarkerIDSuffix)
		offset += end
		offset += len(rest[end:]) - len(strings.TrimLeft(rest[end:], " \t\r\n"))
	}
}

func replyDeliveryLimits(limits chatSplitLimits, mode replyDeliveryMode) chatSplitLimits {
	switch mode {
	case replyDeliverySingle:
		limits.SingleMessage = true
		limits.PreserveSoftNewlines = true
	case replyDeliveryAuto:
		limits.SingleMessage, limits.MarkerOnly = false, false
		limits.PreserveSoftNewlines = false
	}
	return limits
}

func singleChatReply(reply string, preserveBlankLines, plain bool) string {
	reply = normalizeExplicitReplyLayoutForLimits(reply, preserveBlankLines)
	reply = strings.ReplaceAll(reply, notificationSplitMarker, notificationLineMarker)
	reply = strings.TrimSpace(restoreExplicitReplyLines(reply))
	if preserveBlankLines {
		reply = mdExtraBlankPattern.ReplaceAllString(reply, "\n\n")
	} else if plain {
		// 连续的换行标记和合并消息时产生的空行，直到还原后才看得见。
		reply = collapseReplyBlankLinesOutsideCode(reply)
	}
	return reply
}

func prepareReplyDelivery(reply string, event MessageEvent) (string, MessageEvent) {
	reply, mode, lines := consumeReplyFormatting(reply)
	if lines != "" {
		event.replyLineBreakMode = lines
	}
	if mode != "" {
		event.replyDeliveryMode = mode
	}
	if event.replyDeliveryMode == replyDeliverySingle {
		preserveBlank := PlatformSupportsRichText(event.Platform) || event.replyLineBreakMode == replyLinesPreserve
		reply = normalizeExplicitReplyLayoutForLimits(reply, preserveBlank)
		reply = strings.ReplaceAll(reply, notificationSplitMarker, notificationLineMarker)
	}
	return reply, event
}
