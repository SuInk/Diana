// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	qqMarkdownListItem = regexp.MustCompile(`^[ \t]*([-*+]|\d+[.)])[ \t]+`)
	qqMarkdownQuote    = regexp.MustCompile(`^[ \t]*>`)
	qqMarkdownHeading  = regexp.MustCompile(`^[ \t]*#{1,6}[ \t]+`)
	qqMarkdownRule     = regexp.MustCompile(`^[ \t]*(-{3,}|\*{3,}|_{3,})[ \t]*$`)
)

// qqMarkdownLatex 认出带 LaTeX 命令的 $…$ 行内公式。只认里面有反斜杠命令的，
// 免得「$5 和 $10」这种价格被当成公式。
var qqMarkdownLatex = regexp.MustCompile(`\$\$|\$[^$\n]*\\[A-Za-z]+[^$\n]*\$`)

// qqCompactTableRowMaxWidth 是三列以上表格转成单行分项时的宽度上限（按等宽格数计）。
// 超过这个宽度改成「主项 + 四空格子项」的嵌套列表，避免在手机 QQ 气泡里折行混乱。
const qqCompactTableRowMaxWidth = 36

// qqOfficialMarkdownContent 在文本确实带 Markdown 或 LaTeX 公式时给出要发的
// markdown.content。
//
// 大白话照旧走纯文本：换成 Markdown 消息会改变气泡样式，却什么也没渲染。群友实测
// QQ 的原生 Markdown 能渲染 $…$ 和 $$…$$ 公式，官方文档没写，但只有公式的回复也
// 得走 Markdown 才看得到排版。
//
// QQ 原生 Markdown 不渲染表格；把宽表硬塞进代码块会在窄屏气泡里爆宽折行、且把
// 单元格里的加粗和链接变回字面量，所以这里先将表格转成原生 Markdown 列表，再做
// 子集降级、中文标点加粗边界修复与段落换行整理。
func qqOfficialMarkdownContent(text string) (string, bool) {
	if !platformTextHasMarkdown(text) && !qqMarkdownLatex.MatchString(text) {
		return "", false
	}
	formatted := qqFormatMarkdownTables(text)
	formatted = downgradeMarkdownFor(formatted, qqOfficialMarkdownFeatures)
	formatted = qqMarkdownFixCjkBoldBoundaries(formatted)
	return qqMarkdownLineBreaks(formatted), true
}

// qqFormatMarkdownTables 把 Markdown 表格改写成适配 QQ 窄屏气泡的原生 Markdown 列表。
// 围栏代码块里的管道符保持原样。
func qqFormatMarkdownTables(text string) string {
	if !strings.Contains(text, "|") {
		return text
	}
	masked, blocks := maskFencedCodeBlocks(text)
	converted := convertMarkdownTableRows(masked, renderQQMarkdownTable)
	for index, block := range blocks {
		converted = strings.ReplaceAll(converted, codeFencePlaceholder(index), block)
	}
	return converted
}

func renderQQMarkdownTable(rows [][]string) string {
	if len(rows) == 0 {
		return ""
	}
	headers := make([]string, len(rows[0]))
	for i, cell := range rows[0] {
		headers[i] = stripOuterMarkdownBold(cell)
	}
	if len(rows) == 1 {
		var parts []string
		for _, h := range headers {
			if h != "" {
				parts = append(parts, h)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return "- " + strings.Join(parts, " ｜ ")
	}

	dataRows := rows[1:]
	maxCols := len(headers)
	for _, row := range dataRows {
		if len(row) > maxCols {
			maxCols = len(row)
		}
	}

	// 两列表直接写成「- **第一列**：第二列」，紧凑直观。
	if maxCols <= 2 {
		out := make([]string, 0, len(dataRows))
		for _, row := range dataRows {
			first := stripOuterMarkdownBold(qqTableCell(row, 0))
			second := qqTableCell(row, 1)
			switch {
			case first != "" && second != "":
				out = append(out, "- **"+first+"**："+second)
			case first != "":
				out = append(out, "- **"+first+"**")
			case second != "":
				out = append(out, "- "+second)
			}
		}
		return strings.Join(out, "\n")
	}

	// 三列及以上按整表最宽数据行决定统一风格：短表用单行对比，宽表用四空格嵌套子项。
	compact := true
	for _, row := range dataRows {
		parts := qqTableSecondaryParts(headers, row, " ")
		if displayWidth(strings.Join(parts, " ｜ ")) > qqCompactTableRowMaxWidth {
			compact = false
			break
		}
	}

	out := make([]string, 0, len(dataRows)*maxCols)
	for _, row := range dataRows {
		first := stripOuterMarkdownBold(qqTableCell(row, 0))
		if compact {
			parts := qqTableSecondaryParts(headers, row, " ")
			switch {
			case first != "" && len(parts) > 0:
				out = append(out, "- **"+first+"**："+strings.Join(parts, " ｜ "))
			case first != "":
				out = append(out, "- **"+first+"**")
			case len(parts) > 0:
				out = append(out, "- "+strings.Join(parts, " ｜ "))
			}
			continue
		}
		parts := qqTableSecondaryParts(headers, row, "：")
		if first != "" {
			out = append(out, "- **"+first+"**")
			for _, part := range parts {
				out = append(out, "    - "+part)
			}
		} else {
			for _, part := range parts {
				out = append(out, "- "+part)
			}
		}
	}
	return strings.Join(out, "\n")
}

func qqTableCell(row []string, index int) string {
	if index < 0 || index >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[index])
}

func qqTableSecondaryParts(headers, row []string, sep string) []string {
	limit := max(len(headers), len(row))
	parts := make([]string, 0, max(0, limit-1))
	for col := 1; col < limit; col++ {
		val := qqTableCell(row, col)
		if val == "" {
			continue
		}
		header := qqTableCell(headers, col)
		if header != "" {
			parts = append(parts, header+sep+val)
		} else {
			parts = append(parts, val)
		}
	}
	return parts
}

func stripOuterMarkdownBold(cell string) string {
	cell = strings.TrimSpace(cell)
	for {
		switch {
		case len(cell) >= 4 && strings.HasPrefix(cell, "**") && strings.HasSuffix(cell, "**"):
			cell = strings.TrimSpace(cell[2 : len(cell)-2])
		case len(cell) >= 4 && strings.HasPrefix(cell, "__") && strings.HasSuffix(cell, "__"):
			cell = strings.TrimSpace(cell[2 : len(cell)-2])
		default:
			return cell
		}
	}
}

// qqMarkdownFixCjkBoldBoundaries 修复 CommonMark 在中文全角标点与汉字紧贴 ** 时
// 判定非 flanking delimiter、导致星号字面量裸露的问题（如「推荐**「VIM3」**这款」）。
// 仅在代码块和 $$ 公式块外、且确实发生边界碰撞时补单个空格，正常加粗不改动。
func qqMarkdownFixCjkBoldBoundaries(text string) string {
	if !strings.Contains(text, "**") {
		return text
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")
	inMath, fenceMarker := false, ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if marker := qqMarkdownFenceMarker(trimmed); marker != "" {
			if fenceMarker == "" {
				fenceMarker = marker
			} else if strings.HasPrefix(trimmed, fenceMarker) {
				fenceMarker = ""
			}
			continue
		}
		if fenceMarker != "" {
			continue
		}
		if strings.Count(trimmed, "$$")%2 == 1 {
			inMath = !inMath
			continue
		}
		if inMath || !strings.Contains(line, "**") {
			continue
		}
		lines[i] = fixCjkBoldBoundariesInLine(line)
	}
	return strings.Join(lines, "\n")
}

func fixCjkBoldBoundariesInLine(line string) string {
	var out strings.Builder
	out.Grow(len(line) + 8)
	i := 0
	for i < len(line) {
		rel := strings.Index(line[i:], "**")
		if rel < 0 {
			out.WriteString(line[i:])
			break
		}
		open := i + rel
		// 跳过 *** 及以上连续星号，避免拆开粗斜体或分割线。
		if (open > 0 && line[open-1] == '*') || (open+2 < len(line) && line[open+2] == '*') {
			end := open + 2
			for end < len(line) && line[end] == '*' {
				end++
			}
			out.WriteString(line[i:end])
			i = end
			continue
		}
		closeIdx := findClosingDoubleStar(line, open+2)
		if closeIdx < 0 {
			out.WriteString(line[i:])
			break
		}
		inner := line[open+2 : closeIdx]
		out.WriteString(line[i:open])
		if inner != "" {
			firstInner, _ := utf8.DecodeRuneInString(inner)
			if open > 0 && isMarkdownPunctOrSymbol(firstInner) {
				prevRune, _ := utf8.DecodeLastRuneInString(line[:open])
				if isMarkdownWordChar(prevRune) {
					out.WriteByte(' ')
				}
			}
		}
		out.WriteString("**")
		out.WriteString(inner)
		out.WriteString("**")
		after := closeIdx + 2
		if inner != "" && after < len(line) {
			lastInner, _ := utf8.DecodeLastRuneInString(inner)
			if isMarkdownPunctOrSymbol(lastInner) {
				nextRune, _ := utf8.DecodeRuneInString(line[after:])
				if isMarkdownWordChar(nextRune) {
					out.WriteByte(' ')
				}
			}
		}
		i = after
	}
	return out.String()
}

func findClosingDoubleStar(line string, start int) int {
	for pos := start; pos < len(line); {
		rel := strings.Index(line[pos:], "**")
		if rel < 0 {
			return -1
		}
		idx := pos + rel
		if (idx > start && line[idx-1] == '*') || (idx+2 < len(line) && line[idx+2] == '*') {
			end := idx + 2
			for end < len(line) && line[end] == '*' {
				end++
			}
			pos = end
			continue
		}
		if idx == start {
			return -1
		}
		return idx
	}
	return -1
}

func isMarkdownPunctOrSymbol(r rune) bool {
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func isMarkdownWordChar(r rune) bool {
	return r != utf8.RuneError && !unicode.IsSpace(r) && !isMarkdownPunctOrSymbol(r)
}

func qqMarkdownFenceMarker(trimmed string) string {
	switch {
	case strings.HasPrefix(trimmed, "```"):
		return "```"
	case strings.HasPrefix(trimmed, "~~~"):
		return "~~~"
	default:
		return ""
	}
}

// qqMarkdownLineBreaks 把相邻两行之间的单个换行补成空行，并折叠代码块外的多余连续空行。
//
// QQ 的 Markdown 按标准语义把单个换行当成段内软换行，几行话会被拼成一段；
// 列表前面紧贴正文时整个列表都不识别，水平分割线紧贴上一段会被误判成 Setext 大标题。
// 所以正文行之间一律隔一个空行，只有连续的列表项、连续的引用行、代码块和 $$ 公式块
// 内部保持原样，否则列表会被拆散、引用会断开、代码会被撑开。
func qqMarkdownLineBreaks(text string) string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines)*2)
	inMath, fenceMarker := false, ""
	prev := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		marker := qqMarkdownFenceMarker(trimmed)
		if fenceMarker != "" {
			out = append(out, line)
			if marker != "" && strings.HasPrefix(trimmed, fenceMarker) {
				fenceMarker = ""
				prev = line
			}
			continue
		}
		if inMath {
			out = append(out, line)
			if strings.Count(trimmed, "$$")%2 == 1 {
				inMath = false
				prev = line
			}
			continue
		}
		if trimmed == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			prev = ""
			continue
		}
		if prev != "" && !qqMarkdownLinesJoin(prev, line) {
			out = append(out, "")
		}
		out = append(out, line)
		if marker != "" {
			fenceMarker = marker
			prev = ""
			continue
		}
		if strings.Count(trimmed, "$$")%2 == 1 {
			inMath = true
			prev = ""
			continue
		}
		prev = line
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// qqMarkdownLinesJoin 判断两行是不是同一个块，不能在中间插空行。
func qqMarkdownLinesJoin(prev, line string) bool {
	if qqMarkdownHeading.MatchString(line) || qqMarkdownRule.MatchString(line) {
		return false
	}
	if qqMarkdownListItem.MatchString(prev) || strings.HasPrefix(prev, "  ") || strings.HasPrefix(prev, "\t") {
		// 列表项后面跟列表项或缩进的续行，仍属于同一个列表。
		if qqMarkdownListItem.MatchString(line) || strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t") {
			return true
		}
	}
	return qqMarkdownQuote.MatchString(prev) && qqMarkdownQuote.MatchString(line)
}
