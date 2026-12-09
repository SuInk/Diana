package assistant

import (
	"strconv"
	"strings"
)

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
	// listOut/listNumber 记着最近一个编号列表落在 out 的哪一条、编到了几号。编号中间
	// 插了代码块或说明（「1. 先拿 ID：⏎代码⏎需要 root…⏎2. 打开…」），后面接着编号的
	// 那一项把中间这几条收回来，整组步骤一条发，不把 1 和 2、3 拆到两头。
	listOut, listNumber := -1, 0
	separator := "\n"
	if preserveBlankLines {
		separator = "\n\n"
	}
	flush := func() {
		if len(group) > 0 {
			out = append(out, strings.Join(group, "\n"))
		}
		group, inBlock, inQuote, pendingBlank = nil, false, false, false
	}
	// 当前这组只有一行引导语，或「小节标题 + 引导语」时，后面的列表、引用或代码块并进来。
	leadsIn := func() bool {
		if inBlock || inQuote {
			return false
		}
		if len(group) == 1 && isReplyBlockLeadIn(group[0]) {
			return true
		}
		return len(group) == 2 && isDocumentSectionLabel(group[0]) && isReplyBlockLeadIn(group[1])
	}
	// 当前这组只有一个小节标题时，紧跟它的非标题正文并进来，避免拆出孤零零的光杆标题气泡。
	loneHeading := func() bool {
		return !inBlock && !inQuote && len(group) == 1 && isDocumentSectionLabel(group[0])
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
		if isDocumentSectionLabel(trimmed) {
			// 新的小节另起编号，不把上一节的步骤收过来。
			listOut, listNumber = -1, 0
		}
		if _, fenced := codeFenceIndex(trimmed); fenced {
			// 列表项以冒号收尾（「1. 先拿 ID：」）时，下面的代码块是这一项的内容。
			itemLeadsIn := inBlock && isReplyBlockLeadIn(group[len(group)-1])
			if !leadsIn() && !itemLeadsIn {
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
			number, numbered := orderedReplyItemNumber(trimmed)
			continues := numbered && listNumber > 0 && number == listNumber+1
			switch {
			case !inBlock && continues && listOut >= 0:
				flush()
				group = []string{strings.Join(out[listOut:], separator)}
				out = out[:listOut]
				if preserveBlankLines {
					group = append(group, "")
				}
			case !inBlock && !leadsIn():
				flush()
			case pendingBlank:
				group = append(group, "")
			}
			if numbered && !continues {
				listOut = len(out)
			}
			if numbered {
				listNumber = number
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
		case loneHeading() && !isDocumentSectionLabel(trimmed):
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

// orderedReplyItemNumber 读出「1. …」「2、…」「3）…」这类编号行的序号。
func orderedReplyItemNumber(line string) (int, bool) {
	line = stripLeadingReplyDecorationsForStructure(line)
	digits := 0
	for digits < len(line) && line[digits] >= '0' && line[digits] <= '9' {
		digits++
	}
	if digits == 0 || digits > 3 {
		return 0, false
	}
	rest := line[digits:]
	for _, mark := range []string{".", "、", ")", "）"} {
		if strings.HasPrefix(rest, mark) && strings.TrimSpace(rest[len(mark):]) != "" {
			number, err := strconv.Atoi(line[:digits])
			return number, err == nil
		}
	}
	return 0, false
}

// replyLineSplitPrompt 告诉模型换行到底会不会另起一条：开启「换行分条」时补充说明，
// 关掉时由 send 的 messages 数组决定分条，换行只做气泡内排版。
func replyLineSplitPrompt(limits chatSplitLimits) string {
	if limits.SingleMessage {
		return ""
	}
	if limits.LineSplit && !limits.MarkerOnly {
		maxBubbles := strconv.Itoa(limits.lineSplitMaxBubbles())
		if limits.KeepMarkdownDocument {
			return "当前开启换行分条：普通闲聊句子每次换行都会拆成单独一条发出（拆出超过 " + maxBubbles + " 条时，相邻的几行会合并进同一条，一共发 " + maxBubbles + " 条）；带 Markdown 小标题或表格的结构化长文整篇留在同一条气泡里排版（想按部分拆成多条时通过 send 的 messages 数组显式分条）。想让几句普通话留在同一条里，就写在同一行。"
		}
		if limits.PreserveBlankLines {
			return "当前开启换行分条：普通句子每次换行都会拆成单独一条发出（拆出超过 " + maxBubbles + " 条时，相邻的几行会合并进同一条，一共发 " + maxBubbles + " 条）；小标题/引导语连同紧跟的列表、表格或代码块作为一条发送（标题与列表、较长的列表项之间可空行排版）。想让几句普通话留在同一条里，就写在同一行。"
		}
		return "当前开启换行分条：同一条消息里的每个 " + notificationLineMarker + " 都会拆成单独一条发出（拆出超过 " + maxBubbles + " 条时，相邻的几行会合并进同一条，一共发 " + maxBubbles + " 条）。列表、表格和代码块内部的换行不拆，整块连同引出它的那一行作为一条发送；想让几句话留在同一条里，就写在同一行，不要用空行分段。"
	}
	return ""
}

// isStructuredMarkdownDocument 判断这段消息本身是不是一篇结构化文档：带 Markdown
// 小标题、表格、单独成行的 $$ 公式块，或者两个以上整行加粗的小节名（模型在聊天里
// 常拿「**1. 牛顿三大定律**」当标题）。代码块内部不计入，普通两三句闲聊也不命中。
func isStructuredMarkdownDocument(text string) bool {
	if !strings.Contains(text, "\n") {
		return false
	}
	masked, _ := maskFencedCodeBlocks(text)
	lines := strings.Split(masked, "\n")
	labels := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if replyDocumentHeading.MatchString(trimmed) || strings.HasPrefix(trimmed, "$$") {
			return true
		}
		if isTableRow(line) && i+1 < len(lines) && tgTableSeparator.MatchString(lines[i+1]) {
			return true
		}
		if isDocumentSectionLabel(trimmed) {
			if labels++; labels >= 2 {
				return true
			}
		}
	}
	return false
}

// splitMarkdownDocumentSections 把结构化长文按小节拆开：空行后以小标题开头的段落另起
// 一条（# 标题、小节名，或「**内容**：…」这种加粗打头的段落），连同下面的列表、公式和
// 说明一起发；标题前的引言单独一条。按行拆会把小节名留在上一条末尾、公式和它的说明
// 拆散，超过条数上限时再由 mergeLineSplitPieces 合并相邻小节。代码块里的行不当标题，
// 列表项里的加粗也不算。
func splitMarkdownDocumentSections(text string, preserveBlank bool) []string {
	var sections []string
	var current []string
	flush := func() {
		body := strings.Trim(strings.Join(current, "\n"), "\n")
		if strings.TrimSpace(body) != "" {
			sections = append(sections, body)
		}
		current = nil
	}
	inFence, paragraphStart := false, true
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		}
		if !inFence && (replyDocumentHeading.MatchString(trimmed) || paragraphStart && isDocumentSectionStart(trimmed)) {
			flush()
		}
		paragraphStart = trimmed == "" && !inFence
		if trimmed == "" && !inFence && !preserveBlank {
			continue
		}
		current = append(current, line)
	}
	flush()
	return sections
}

func isDocumentSectionStart(line string) bool {
	return isDocumentSectionLabel(line) || strings.HasPrefix(line, "**") || strings.HasPrefix(line, "__")
}

// newlineSplitsProse 报告两句普通的话之间换行会不会拆成两条发出，判断和
// splitChatReplyKeepingPeriods 一致（拆出超过 lineSplitMaxBubbles 条时相邻的行会合并）。
// 开启「换行分条」（默认开）且允许多条发送时为真。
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
