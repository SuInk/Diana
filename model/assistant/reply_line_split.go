package assistant

import (
	"strconv"
	"strings"
	"unicode/utf8"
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
		return len(group) == 2 && isReplyHeadingLine(group[0]) && isReplyBlockLeadIn(group[1])
	}
	// 当前这组只有一个小节标题时，紧跟它的非标题正文并进来，避免拆出孤零零的光杆标题气泡。
	loneHeading := func() bool {
		return !inBlock && !inQuote && len(group) == 1 && isReplyHeadingLine(group[0])
	}
	lines := strings.Split(masked, "\n")
	var sections map[int]int
	if !preserveBlankLines {
		sections = numberedComparisonSections(lines)
	}
	skipUntil := 0
	for i, line := range lines {
		if i < skipUntil {
			continue
		}
		if end := sections[i]; end > i {
			if !leadsIn() {
				flush()
			}
			group = append(group, lines[i:end]...)
			flush()
			listOut, listNumber = -1, 0
			skipUntil = end
			continue
		}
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
			case !preserveBlankLines && inBlock && continues && i+1 < len(lines) &&
				replyBulletMarker(group[len(group)-1]) != 0 && replyBulletMarker(lines[i+1]) != 0:
				// 纯文本里两节各有自己的子项，按节发。普通连续编号仍整组一条。
				flush()
				listOut = len(out)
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
		case inBlock && !pendingBlank && (isTitledListItem(group[len(group)-1]) || !preserveBlankLines && continuesNumberedSections(lines, i-1)):
			// 「1. **标题**」下面紧跟的一行是这一项的正文，不缩进也跟着它走。
			group = append(group, line)
		case inBlock && isBareReplyLabel(trimmed) && nextReplyLineIsStructured(lines, i):
			// 列表里的「Pros：」「缺点：」带出下一组子项，是这一项的小标题，不是列表结束。
			if pendingBlank {
				group = append(group, "")
			}
			pendingBlank = false
			group = append(group, line)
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

// 相邻编号下各有“型号：说明”时按小节发。普通步骤和单独一项不改变分组。
// 型号常带价位、版本和括号，局部允许比一般标签更长，避免放宽闲聊的判定。
func numberedComparisonSections(lines []string) map[int]int {
	var sections map[int]int
	prev, prevEnd, prevNum := -1, -1, 0
	for i, line := range lines {
		num, ok := orderedReplyItemNumber(line)
		if !ok {
			continue
		}
		end := i + 1
		for end < len(lines) {
			row := strings.TrimSpace(lines[end])
			if _, numbered := orderedReplyItemNumber(row); numbered || strings.HasPrefix(row, replyMarkerPrefix) {
				break
			}
			pos := strings.IndexAny(row, "：:")
			if pos <= 0 || strings.HasPrefix(row[pos:], "://") || len([]rune(row[:pos])) > 48 {
				break
			}
			if strings.ContainsAny(row[:pos], replyLabelSentencePunctuation) || strings.TrimSpace(strings.TrimLeft(row[pos:], "：:")) == "" {
				break
			}
			end++
		}
		if end == i+1 {
			continue
		}
		if prev >= 0 && num == prevNum+1 && strings.TrimSpace(strings.Join(lines[prevEnd:i], "")) == "" {
			if sections == nil {
				sections = make(map[int]int)
			}
			sections[prev], sections[i] = prevEnd, end
		}
		prev, prevEnd, prevNum = i, end, num
	}
	return sections
}

// joinDanglingReplyParts 把分开了就读不下去的相邻两条并回一条。分条的边界有两种来源：
// 模型写的 <diana-message/>，和主聊天里空行分段转成的显式分条（见
// chatGatewayNormalizeReply）；两种之后都不再跨条合并，所以悬着的在这里接上：
//
//	前一条以小节标题收尾                               和下一条并，标题不单独挂着
//	前一条以冒号收尾，下一条以列表、代码块或引用开头   并，冒号是在引出这份清单；
//	                                                   后面是普通的话就不并，「它重
//	                                                   而且底子不合适：」本身是一句话
//	下一条的列表接着前一条的列表往下（编号续上、同种项目符号）  并，一份清单不拆两头
//
// 下一条以引用标记开头的是在回另一个人，不并。12-10 Telegram 上「关键内容：」单独一条、
// 四个编号小节各占一条；同一天「它重而且底子不合适：」后面模型写了分条标记，列表被
// 拆到下一条。
func joinDanglingReplyParts(parts []string, preserveBlank bool) []string {
	separator := "\n"
	if preserveBlank {
		separator = "\n\n"
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		if n := len(out); n > 0 && replyPartsBelongTogether(out[n-1], part) {
			out[n-1] += separator + part
			continue
		}
		out = append(out, part)
	}
	return out
}

func replyPartsBelongTogether(previous, next string) bool {
	head := strings.TrimSpace(firstLine(next))
	if strings.HasPrefix(head, replyMarkerPrefix) {
		return false
	}
	tail := strings.TrimSpace(lastLine(previous))
	if isDocumentSectionLabel(tail) {
		return true
	}
	if isReplyBlockLeadIn(tail) && isMarkdownBlockEdge(head) {
		// 「区别在这里：⏎⏎日票：…⏎⏎月票：…」已经分好段。
		// 只把第一段接回引导语会破坏并列关系。同段内的紧凑清单仍按行分组。
		// 只在识别时去掉加粗，避免把 **日票** 的星号当成项目符号。
		label := mdBoldPattern.ReplaceAllString(head, "$1$2")
		if isLabeledReplyLine(label) && !isListReplyLine(label) && !isReplyQuoteLine(label) {
			return false
		}
		return true
	}
	return continuesReplyList(previous, head)
}

// continuesReplyList 报告以 head 开头的下一条是否接着 previous 里最后一个列表项往下：
// 编号正好加一，或者两边是同一种项目符号。
func continuesReplyList(previous, head string) bool {
	lines := strings.Split(previous, "\n")
	for index := len(lines) - 1; index >= 0; index-- {
		line := lines[index]
		if line != strings.TrimLeft(line, " \t") || !isListReplyLine(line) {
			continue
		}
		if number, numbered := orderedReplyItemNumber(head); numbered {
			last, ok := orderedReplyItemNumber(line)
			return ok && number == last+1
		}
		marker := replyBulletMarker(head)
		return marker != 0 && marker == replyBulletMarker(line)
	}
	return false
}

// replyBulletMarker 取出项目符号行的符号（- * + •），不是项目符号行返回 0。
func replyBulletMarker(line string) rune {
	line = stripLeadingReplyDecorationsForStructure(line)
	for _, marker := range []rune{'-', '*', '+', '•'} {
		if rest, ok := strings.CutPrefix(line, string(marker)+" "); ok && strings.TrimSpace(rest) != "" {
			return marker
		}
	}
	return 0
}

// 纯文本会去掉整行加粗。连续的「编号标题、正文、下一编号标题」中，
// 最后一项没有后续编号帮它收回正文，按前一项的排版保留紧跟的一行。
func continuesNumberedSections(lines []string, i int) bool {
	if i < 2 || lines[i-1] != strings.TrimSpace(lines[i-1]) || lines[i-1] == "" {
		return false
	}
	if _, numbered := orderedReplyItemNumber(lines[i-1]); numbered {
		return false
	}
	n, ok := orderedReplyItemNumber(lines[i])
	if !ok {
		return false
	}
	prev, ok := orderedReplyItemNumber(lines[i-2])
	return ok && n == prev+1
}

// isBareReplyLabel 认出只有冒号前一个短标签、没有内容、也不是半句话的行：「Pros：」
// 「缺点：」「正文：」。列表里它是不带编号的小标题：12-15 一条手柄推荐按「1. 产品⏎Pros：
// ⏎1. …⏎Cons：⏎1. …⏎2. 下一款」写，每个 Pros/Cons 都被当成列表结束另起一条，再按条数
// 上限两两硬并，切点落在各款产品中间。
func isBareReplyLabel(line string) bool {
	line = stripLeadingReplyDecorationsForStructure(line)
	label, ok := strings.CutSuffix(line, "：")
	if !ok {
		label, ok = strings.CutSuffix(line, ":")
	}
	label = strings.TrimSpace(mdBoldPattern.ReplaceAllString(label, "$1$2"))
	if !ok || label == "" || utf8.RuneCountInString(label) > structuredReplyLabelMaxRunes {
		return false
	}
	return !strings.ContainsAny(label, replyLabelSentencePunctuation+"：:")
}

// replyHeadingLabelMaxRunes 限定单独一行就当小标题用的空标签有多长：「正文：」「注意事项：」
// 是标题，「但它重而且底子不合适：」是一句话，后面的话可以另起一条。
const replyHeadingLabelMaxRunes = 6

// isReplyHeadingLine 认出带出下文的标题行：Markdown 标题、整行加粗，或「正文：」这种
// 很短的空标签。12-15 一份 Issue 草稿按「标题：…⏎正文：⏎对…做审阅时…」写，「正文：」
// 单独发成了一条。
func isReplyHeadingLine(line string) bool {
	if isDocumentSectionLabel(line) {
		return true
	}
	label := strings.TrimRight(strings.TrimSpace(line), "：:")
	return isBareReplyLabel(line) && utf8.RuneCountInString(label) <= replyHeadingLabelMaxRunes
}

// nextReplyLineIsStructured 报告第 index 行之后的第一个非空行是不是列表项。
func nextReplyLineIsStructured(lines []string, index int) bool {
	for _, line := range lines[index+1:] {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return isStructuredReplyLine(trimmed)
		}
	}
	return false
}

// isTitledListItem 认出整项只是一个加粗小标题的编号行（「1. **能力确实跨过了门槛**」）：
// 模型常这样写，正文另起一行、不缩进。12-10 Telegram 上最后一项的正文因此被拆成单独一条。
func isTitledListItem(line string) bool {
	if line != strings.TrimLeft(line, " \t") {
		return false
	}
	if _, numbered := orderedReplyItemNumber(line); !numbered {
		return false
	}
	rest := strings.TrimLeft(stripLeadingReplyDecorationsForStructure(line), "0123456789")
	for _, mark := range []string{".", "、", ")", "）"} {
		if strings.HasPrefix(rest, mark) {
			rest = strings.TrimSpace(rest[len(mark):])
			break
		}
	}
	return strings.HasPrefix(rest, "**") && strings.HasSuffix(rest, "**") && isDocumentSectionLabel(rest)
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
