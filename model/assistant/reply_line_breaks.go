package assistant

import (
	"strings"
	"unicode"
)

const replyLineBreakChoiceRule = "本轮用户明确要求保留换行写 <diana-lines-preserve/>、连成一段写 <diana-lines-compact/>（可与发送前缀组合，未指定沿用默认；仅认当前用户直接要求，代码/表格保留结构，不展示前缀）。"

func replyLineBreakMarker(mode replyLineBreakMode) string {
	switch mode {
	case replyLinesPreserve:
		return replyLinesPreserveMarker
	case replyLinesCompact:
		return replyLinesCompactMarker
	}
	return ""
}

func configuredReplyLineBreakMode(cfg BotConfig, plain bool) replyLineBreakMode {
	if cfg.ReplyPreserveLineBreaks == nil {
		return ""
	}
	if boolValue(cfg.ReplyPreserveLineBreaks, true) {
		// 纯文本气泡保留单换行，空行仍按默认规则收掉。本轮显式要求保留排版时
		// 再由 replyLinesPreserve 覆盖，原样转发和富文本不受影响。
		if plain {
			return ""
		}
		return replyLinesPreserve
	}
	return replyLinesCompact
}

var promptReplyLineBreakChoiceSpec = styleSpec("line_break_choice", "本轮段落排版", "每轮都注入：用户本轮要求保留换行或连成一段时，用哪个前缀标记。"+replyMarkerUsage, replyLineBreakChoiceRule)

const (
	promptLineBreaksPreserve = "当前不把多行回复收拢成一段，本轮明确排版要求优先。"
	promptLineBreaksCompact  = "当前收拢普通说明中的多余换行，结论、理由和必要补充写在同一段；列表、代码、表格和引用原文保留结构，本轮明确排版要求优先。"
)

var (
	promptLineBreaksPreserveSpec = styleSpec("line_breaks.preserve", "保留段落换行", "保留换行打开时每轮注入。", promptLineBreaksPreserve)
	promptLineBreaksCompactSpec  = styleSpec("line_breaks.compact", "收拢多余换行", "保留换行关闭时每轮注入，替代上一条。", promptLineBreaksCompact)
)

func replyLineBreakPrompt(cfg BotConfig) string {
	if boolValue(cfg.ReplyPreserveLineBreaks, true) {
		return cfg.prompt(promptLineBreaksPreserveSpec)
	}
	return cfg.prompt(promptLineBreaksCompactSpec)
}

// Only unstructured prose is joined. No punctuation or topic classifier is
// used to invent message boundaries or turn a statement into a question.
func formatReplyLineBreaks(reply string, mode replyLineBreakMode) string {
	reply = strings.ReplaceAll(reply, "\r\n", "\n")
	if mode == "" || mode == replyLinesPreserve {
		return strings.TrimSpace(reply)
	}
	if _, fences := maskFencedCodeBlocks(reply); len(fences) > 0 {
		return strings.TrimSpace(reply)
	}
	parts := strings.Split(reply, notificationSplitMarker)
	for i, part := range parts {
		if isDocumentReply(part) || strings.ContainsAny(part, "`|") || strings.Contains(part, "://") || strings.Contains(part, "\n>") || strings.HasPrefix(strings.TrimSpace(part), ">") {
			continue
		}
		if mode == replyLinesCompact {
			part = markdownToPlain(part)
		}
		var joined string
		for _, line := range strings.Split(part, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if joined != "" {
				previous := []rune(joined)
				last, next := previous[len(previous)-1], []rune(line)[0]
				if strings.ContainsRune("，。？！；：,.?!;:", last) {
					if last < 128 && next < 128 {
						joined += " "
					}
				} else if last < 128 && next < 128 && (unicode.IsLetter(last) || unicode.IsDigit(last)) {
					joined += " "
				} else {
					joined += "，"
				}
			}
			joined += line
		}
		parts[i] = joined
	}
	return strings.TrimSpace(strings.Join(parts, notificationSplitMarker))
}
