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

// qqOfficialMarkdownContent 在文本确实带 Markdown 或 LaTeX 公式时给出要发的
// markdown.content。
//
// 大白话照旧走纯文本：换成 Markdown 消息会改变气泡样式，却什么也没渲染。群友实测
// QQ 的原生 Markdown 能渲染 $…$ / $$…$$ 公式和标准 GFM 表格，官方文档没写，但只有
// 公式或表格的回复也走 Markdown 才能看到排版；发送前做子集降级、中文标点加粗边界
// 修复与段落换行整理（表格行之间不插空行、表格前后补空行）。
func qqOfficialMarkdownContent(text string) (string, bool) {
	if !platformTextHasMarkdown(text) && !qqMarkdownLatex.MatchString(text) {
		return "", false
	}
	formatted := downgradeMarkdownFor(text, qqOfficialMarkdownFeatures)
	formatted = qqMarkdownFixCjkBoldBoundaries(formatted)
	return qqMarkdownLineBreaks(formatted), true
}

// qqMarkdownTableLine 认出 Markdown 表格行（含分隔行），避免在表行之间插空行拆散表格。
func qqMarkdownTableLine(line string) bool {
	return isTableRow(line) || tgTableSeparator.MatchString(line)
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
	if qqMarkdownTableLine(prev) && qqMarkdownTableLine(line) {
		return true
	}
	if qqMarkdownListItem.MatchString(prev) || strings.HasPrefix(prev, "  ") || strings.HasPrefix(prev, "\t") {
		// 列表项后面跟列表项或缩进的续行，仍属于同一个列表。
		if qqMarkdownListItem.MatchString(line) || strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t") {
			return true
		}
	}
	return qqMarkdownQuote.MatchString(prev) && qqMarkdownQuote.MatchString(line)
}
