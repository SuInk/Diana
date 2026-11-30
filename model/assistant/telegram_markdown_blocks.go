// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
)

var (
	// tgListItemPattern 拆出列表行的缩进、项目符号，以及可选的待办框。
	tgListItemPattern = regexp.MustCompile(`^([ \t]*)([-*+])[ \t]+(\[([ xX])\][ \t]+)?`)
	// tgOrderedListItemPattern 认出有序列表行（1. / 2) 等），与无序列表共用长条目分段规则。
	tgOrderedListItemPattern = regexp.MustCompile(`^([ \t]*)\d+[.)][ \t]+`)
	// tgVisibleLinkPattern 用于估算列表项可见字数，扣掉加粗、删除线和链接地址。
	tgVisibleLinkPattern = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]+\)`)
	// tgTableSeparator 认表格的第二行：|---|:--:|---|，它是「上一行是表头」的唯一凭据。
	tgTableSeparator = regexp.MustCompile(`^[ \t]*\|?[ \t]*:?-{2,}:?[ \t]*(\|[ \t]*:?-{2,}:?[ \t]*)+\|?[ \t]*$`)
)

// telegramLongListItemRunes 是普通消息里给列表项之间自动留白的字数阈值。
// Telegram 普通消息的「• 」没有悬挂缩进，单条超过一行半（约 36 字）又紧挨下一条时，
// 折行会和下一条圆点贴在同一左边界，读起来像一整堵文字墙。
const telegramLongListItemRunes = 36

// spaceTelegramMarkdownBlocks 在多句长列表与前后文之间、以及顶层长列表项之间补上空行。
// 短清单（如三步操作、待办勾选项、多级短目录）保持紧凑，不额外拉开。
func spaceTelegramMarkdownBlocks(text string) string {
	if !strings.Contains(text, "\n") {
		return text
	}
	lines := strings.Split(text, "\n")
	type listSpan struct {
		start, end int
		topStarts  []int
		longItem   bool
	}
	classifyListLine := func(line string) (isItem bool, depth int, body string) {
		if m := tgListItemPattern.FindStringSubmatch(line); m != nil {
			return true, listIndentDepth(m[1]), line[len(m[0]):]
		}
		if m := tgOrderedListItemPattern.FindStringSubmatch(line); m != nil {
			return true, listIndentDepth(m[1]), line[len(m[0]):]
		}
		return false, 0, ""
	}
	visibleRunes := func(s string) int {
		s = tgVisibleLinkPattern.ReplaceAllString(s, "$1")
		s = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "").Replace(s)
		return len([]rune(strings.TrimSpace(s)))
	}

	var spans []listSpan
	for i := 0; i < len(lines); {
		isItem, depth, body := classifyListLine(lines[i])
		if !isItem {
			i++
			continue
		}
		span := listSpan{start: i, end: i}
		currentRunes := 0
		if depth == 0 {
			span.topStarts = append(span.topStarts, i)
			currentRunes = visibleRunes(body)
		}
		j := i + 1
		for j < len(lines) {
			trimmed := strings.TrimSpace(lines[j])
			if trimmed == "" {
				if j+1 < len(lines) {
					if nextItem, _, _ := classifyListLine(lines[j+1]); nextItem {
						j++
						continue
					}
				}
				break
			}
			nextItem, nextDepth, nextBody := classifyListLine(lines[j])
			if nextItem {
				if nextDepth == 0 {
					if currentRunes >= telegramLongListItemRunes {
						span.longItem = true
					}
					span.topStarts = append(span.topStarts, j)
					currentRunes = visibleRunes(nextBody)
				} else {
					currentRunes += visibleRunes(nextBody)
				}
				span.end = j
				j++
				continue
			}
			if lines[j] != strings.TrimLeft(lines[j], " \t") {
				currentRunes += visibleRunes(trimmed)
				span.end = j
				j++
				continue
			}
			break
		}
		if currentRunes >= telegramLongListItemRunes {
			span.longItem = true
		}
		spans = append(spans, span)
		i = span.end + 1
	}
	if len(spans) == 0 {
		return text
	}

	insertBefore := make(map[int]bool)
	for _, span := range spans {
		if !span.longItem || len(span.topStarts) < 2 {
			continue
		}
		if span.start > 0 && strings.TrimSpace(lines[span.start-1]) != "" {
			insertBefore[span.start] = true
		}
		for _, idx := range span.topStarts[1:] {
			if idx > 0 && strings.TrimSpace(lines[idx-1]) != "" {
				insertBefore[idx] = true
			}
		}
		if span.end+1 < len(lines) && strings.TrimSpace(lines[span.end+1]) != "" {
			insertBefore[span.end+1] = true
		}
	}
	if len(insertBefore) == 0 {
		return text
	}
	out := make([]string, 0, len(lines)+len(insertBefore))
	for i, line := range lines {
		if insertBefore[i] {
			out = append(out, "")
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// tgListBullets 按嵌套层级换符号。Telegram 不认 Markdown 的缩进列表，光靠前导空格
// 在手机上几乎看不出层级；换个符号比缩进更能表达「这条挂在上一条底下」。
var tgListBullets = []string{"•", "◦", "▪"}

// normalizeListLines 把 Markdown 列表整理成 Telegram 能直接显示的样子：
// 项目符号按层级区分，待办框换成实心方框。
func normalizeListLines(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		match := tgListItemPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		marker := tgListBullets[listIndentDepth(match[1])%len(tgListBullets)]
		if match[3] != "" {
			// 待办项用 ☐/☑ 而不是留着 [ ]/[x]：后者在聊天窗口里就是一对方括号，
			// 看不出是个勾选框。
			marker = "☐"
			if strings.EqualFold(match[4], "x") {
				marker = "☑"
			}
		}
		lines[index] = strings.Repeat("  ", listIndentDepth(match[1])) + marker + " " + line[len(match[0]):]
	}
	return strings.Join(lines, "\n")
}

// listIndentDepth 把缩进折算成嵌套层级：一个 Tab 记一级，每两个空格记一级。
func listIndentDepth(indent string) int {
	depth, spaces := 0, 0
	for _, r := range indent {
		if r == '\t' {
			depth++
			continue
		}
		spaces++
	}
	return depth + spaces/2
}

// convertMarkdownTables 把 Markdown 表格换成等宽块。
//
// Telegram 没有表格 entity，原样发出去就是一行行竖线和减号。等宽块是唯一还能让列
// 对齐的表达：把单元格按列宽补齐，再交给调用方登记成 pre。emit 返回顶位用的占位符。
func convertMarkdownTables(text string, emit func(body string) string, formatCell ...func(string) string) string {
	return convertMarkdownTableRows(text, func(rows [][]string) string {
		if len(formatCell) > 0 {
			for _, row := range rows {
				for column, cell := range row {
					row[column] = formatCell[0](cell)
				}
			}
		}
		return emit(renderTableBlock(rows))
	})
}

func convertMarkdownTableRows(text string, emit func(rows [][]string) string) string {
	if !strings.Contains(text, "|") {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	for index := 0; index < len(lines); index++ {
		// 表格至少要有表头和分隔行，否则一句带竖线的普通话也会被吃掉。
		if !isTableRow(lines[index]) || index+1 >= len(lines) || !tgTableSeparator.MatchString(lines[index+1]) {
			out = append(out, lines[index])
			continue
		}
		rows := [][]string{splitTableRow(lines[index])}
		cursor := index + 2
		for cursor < len(lines) && isTableRow(lines[cursor]) {
			rows = append(rows, splitTableRow(lines[cursor]))
			cursor++
		}
		out = append(out, emit(rows))
		index = cursor - 1
	}
	return strings.Join(out, "\n")
}

// isTableRow 判断这一行是不是表格行。要求两侧有竖线之外还至少夹着一个，
// 免得把「今天 | 明天」这种随手写的竖线当成表格。
func isTableRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2
}

func splitTableRow(row string) []string {
	trimmed := strings.TrimSpace(row)
	trimmed = strings.TrimSuffix(strings.TrimPrefix(trimmed, "|"), "|")
	cells := strings.Split(trimmed, "|")
	for index := range cells {
		cells[index] = strings.TrimSpace(cells[index])
	}
	return cells
}

// renderTableBlock 把解析好的单元格排成等宽表格，表头下面补一条分隔线。
func renderTableBlock(rows [][]string) string {
	columns := 0
	for _, row := range rows {
		if len(row) > columns {
			columns = len(row)
		}
	}
	widths := make([]int, columns)
	for _, row := range rows {
		for index, cell := range row {
			if width := displayWidth(cell); width > widths[index] {
				widths[index] = width
			}
		}
	}

	render := func(row []string) string {
		parts := make([]string, 0, columns)
		for index := 0; index < columns; index++ {
			cell := ""
			if index < len(row) {
				cell = row[index]
			}
			parts = append(parts, cell+strings.Repeat(" ", widths[index]-displayWidth(cell)))
		}
		return strings.TrimRight(strings.Join(parts, "  "), " ")
	}

	out := make([]string, 0, len(rows)+1)
	for index, row := range rows {
		out = append(out, render(row))
		if index > 0 {
			continue
		}
		// 表头和正文之间补一条横线，长度按整表算，读起来才像张表。
		total := 0
		for _, width := range widths {
			total += width
		}
		out = append(out, strings.Repeat("─", total+2*(columns-1)))
	}
	return strings.Join(out, "\n")
}

// displayWidth 按等宽字体里实际占几格算宽度。中日韩文字、全角标点和 emoji 占两格，
// 按 rune 数补空格的话中文列会整体偏左。
func displayWidth(text string) int {
	width := 0
	for _, r := range text {
		if isWideRune(r) {
			width += 2
			continue
		}
		width++
	}
	return width
}

func isWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115F, // 韩文字母
		r >= 0x2E80 && r <= 0xA4CF, // 汉字、假名、部首
		r >= 0xAC00 && r <= 0xD7A3, // 韩文音节
		r >= 0xF900 && r <= 0xFAFF, // 兼容汉字
		r >= 0xFE30 && r <= 0xFE6F, // 兼容形式
		r >= 0xFF00 && r <= 0xFF60, // 全角
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1FAFF, // emoji
		r >= 0x20000 && r <= 0x3FFFD: // 扩展汉字
		return true
	}
	return false
}

// preserveMarkdownTableLines 将已确认表格及其边界的真实换行转成排版标记。
// 普通聊天的真实换行仍按原协议收拢，但表格不能被拼成「|. |」。
func preserveMarkdownTableLines(text string) string {
	lines := strings.Split(text, "\n")
	protected := make([]bool, len(lines))
	inFence := false
	for i := 0; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			inFence = !inFence
			continue
		}
		if inFence || !isTableRow(lines[i]) || i+1 >= len(lines) || !tgTableSeparator.MatchString(lines[i+1]) {
			continue
		}
		protected[i], protected[i+1] = true, true
		i += 2
		for i < len(lines) && isTableRow(lines[i]) {
			protected[i] = true
			i++
		}
		i--
	}
	var out strings.Builder
	for i, line := range lines {
		if i > 0 {
			if protected[i-1] || protected[i] {
				out.WriteString(notificationLineMarker)
			} else {
				out.WriteByte('\n')
			}
		}
		out.WriteString(line)
	}
	return out.String()
}
