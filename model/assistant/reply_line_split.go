package assistant

import "strings"

func isReplyQuoteLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, ">") {
		return true
	}
	_, ok := matchTelegramExpandableQuotePrefix(trimmed)
	return ok
}

// splitReplyLinesKeepingLists 是「换行分条」开关打开后的切法：一行一条消息。
//
// 列表除外。连续的项目符号、编号、表格行、引用块和「短标签：内容」行是一个整体，拆成一项
// 一条就没法对照着读了；项目下面缩进的续行跟着它的项目走。引出列表的那一行（以冒号
// 结尾，或是一个小节标题）也并进列表那条，不单独挂着一句「步骤如下：」。
// 代码围栏同理整块不拆，引出它的那一行一样并进去。
func splitReplyLinesKeepingLists(text string) []string {
	return splitReplyLinesKeepingListsWithBlankLines(text, false)
}

func splitReplyLinesKeepingListsWithBlankLines(text string, preserveBlankLines bool) []string {
	masked, fences := maskFencedCodeBlocks(text)
	var out, group []string
	inBlock := false
	inQuote := false
	pendingBlank := false
	flush := func() {
		if len(group) > 0 {
			out = append(out, strings.Join(group, "\n"))
		}
		group, inBlock, inQuote, pendingBlank = nil, false, false, false
	}
	// 当前这组只有一行引导语时，后面的列表、引用或代码块并进来。
	leadsIn := func() bool {
		return !inBlock && !inQuote && len(group) == 1 && isReplyBlockLeadIn(group[0])
	}
	for _, line := range strings.Split(masked, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if preserveBlankLines && len(group) > 0 {
				pendingBlank = true
			}
			continue
		}
		line = strings.TrimRight(line, " \t")
		if _, fenced := codeFenceIndex(trimmed); fenced {
			if !leadsIn() {
				flush()
			} else if pendingBlank {
				group = append(group, "")
			}
			pendingBlank = false
			group = append(group, line)
			flush()
			continue
		}
		switch {
		case isReplyQuoteLine(trimmed):
			if !inQuote && !leadsIn() {
				flush()
			} else if pendingBlank {
				group = append(group, "")
			}
			pendingBlank = false
			group = append(group, line)
			inQuote = true
		case isStructuredReplyLine(trimmed):
			if !inBlock && !leadsIn() {
				flush()
			} else if pendingBlank {
				group = append(group, "")
			}
			pendingBlank = false
			group = append(group, line)
			inBlock = true
		case inBlock && line != trimmed:
			// 缩进续行：属于上一个列表项。
			if pendingBlank {
				group = append(group, "")
			}
			pendingBlank = false
			group = append(group, line)
		default:
			flush()
			group = append(group, line)
		}
	}
	flush()
	for index := range out {
		for fence, block := range fences {
			out[index] = strings.ReplaceAll(out[index], codeFencePlaceholder(fence), block)
		}
	}
	return out
}

// replyLineSplitPrompt 告诉模型换行到底会不会另起一条。默认模式下由 send 的
// messages 数组决定分条，换行只做气泡内排版；仅在显式开启「换行分条」时补充说明。
func replyLineSplitPrompt(limits chatSplitLimits) string {
	if limits.SingleMessage {
		return ""
	}
	if limits.LineSplit && !limits.MarkerOnly {
		if limits.PreserveBlankLines {
			return "当前开启换行分条：普通句子每次换行都会拆成单独一条发出；小标题/引导语连同紧跟的列表、表格或代码块作为一条发送（标题与列表、较长的列表项之间可空行排版）。想让几句普通话留在同一条里，就写在同一行。"
		}
		return "当前开启换行分条：同一条消息里的每个 " + notificationLineMarker + " 都会拆成单独一条发出。列表、表格和代码块内部的换行不拆，整块连同引出它的那一行作为一条发送；想让几句话留在同一条里，就写在同一行，不要用空行分段。"
	}
	return ""
}

// newlineSplitsProse 报告两句普通的话之间换行会不会拆成两条发出，判断和
// splitChatReplyKeepingPeriods 一致。仅在显式开启「换行分条」且允许多条发送时为真。
func newlineSplitsProse(limits chatSplitLimits) bool {
	return !limits.SingleMessage && limits.LineSplit && !limits.MarkerOnly
}

// isReplyBlockLeadIn 认出引出列表或代码块的那一行。
func isReplyBlockLeadIn(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	return strings.HasSuffix(line, "：") || strings.HasSuffix(line, ":") || isDocumentSectionLabel(line)
}
