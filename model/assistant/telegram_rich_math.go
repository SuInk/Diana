// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strconv"
	"strings"
)

// Telegram 富消息原生排版 LaTeX：段落里的行内公式和独立的公式块都是
// "mathematical_expression"。goldmark 不认 $…$，而且会把公式里的 _、*、\ 当成
// 强调和转义吃掉，所以解析前先把公式换成私用区占位符，渲染时再换回公式节点。
const (
	tgMathOpen  = ''
	tgMathClose = ''
)

// telegramRichExtractMath 把正文里的公式换成占位符，返回替换后的 Markdown 和
// 每个占位符对应的原文（含定界符，进代码时原样还回去）与公式本体。
//
// 单独成行的 $$…$$（可跨行）改写成 ```math 代码块，渲染器把它当公式块；
// 行内的 $…$、$$…$$ 换成占位符。代码块和行内代码里的美元符号不动。
func telegramRichExtractMath(markdown string) (string, []telegramRichMath, bool) {
	return extractReplyMath(markdown, true)
}

func hasMathDelimiter(text string) bool {
	return strings.Contains(text, "$") || strings.Contains(text, `\(`) || strings.Contains(text, `\[`)
}

// Telegram 的块公式要经过 Markdown 解析，截图则把块公式和行内公式一样留在原位。
func extractReplyMath(markdown string, displayAsCode bool) (string, []telegramRichMath, bool) {
	if strings.ContainsRune(markdown, tgMathOpen) || strings.ContainsRune(markdown, tgMathClose) {
		return "", nil, false
	}
	var maths []telegramRichMath
	lines := strings.Split(markdown, "\n")
	out := make([]string, 0, len(lines))
	fence := ""
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			out = append(out, line)
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if marker := telegramFenceMarker(trimmed); marker != "" {
			fence = marker
			out = append(out, line)
			continue
		}
		open, close := "$$", "$$"
		if !displayAsCode && strings.HasPrefix(trimmed, `\[`) {
			open, close = `\[`, `\]`
		}
		if strings.HasPrefix(trimmed, open) {
			if expr, end, ok := displayMathBetween(lines, i, open, close); ok {
				if displayAsCode {
					indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
					out = append(out, indent+"```math", indent+expr, indent+"```")
				} else {
					source := strings.Join(lines[i:end+1], "\n")
					out = append(out, storeReplyMath(&maths, source, expr))
				}
				i = end
				continue
			}
		}
		out = append(out, telegramInlineMath(line, &maths, !displayAsCode))
	}
	return strings.Join(out, "\n"), maths, true
}

type telegramRichMath struct {
	source     string
	expression string
}

func telegramFenceMarker(trimmed string) string {
	for _, ch := range []string{"`", "~"} {
		if strings.HasPrefix(trimmed, ch+ch+ch) {
			n := len(trimmed) - len(strings.TrimLeft(trimmed, ch))
			return strings.Repeat(ch, n)
		}
	}
	return ""
}

// displayMathBetween 只认独立成行的公式块，闭合标记后还有正文时交给行内处理。
func displayMathBetween(lines []string, start int, open, close string) (string, int, bool) {
	first := strings.TrimPrefix(strings.TrimSpace(lines[start]), open)
	if idx := strings.Index(first, close); idx >= 0 {
		expr := strings.TrimSpace(first[:idx])
		if expr == "" || strings.TrimSpace(first[idx+len(close):]) != "" {
			return "", 0, false
		}
		return expr, start, true
	}
	body := []string{first}
	for j := start + 1; j < len(lines) && j < start+64; j++ {
		trimmed := strings.TrimSpace(lines[j])
		if idx := strings.Index(trimmed, close); idx >= 0 {
			if strings.TrimSpace(trimmed[idx+len(close):]) != "" {
				return "", 0, false
			}
			body = append(body, trimmed[:idx])
			expr := strings.TrimSpace(strings.Join(body, "\n"))
			if expr == "" {
				return "", 0, false
			}
			return expr, j, true
		}
		if trimmed == "" {
			return "", 0, false
		}
		body = append(body, lines[j])
	}
	return "", 0, false
}

func storeReplyMath(maths *[]telegramRichMath, source, expr string) string {
	index := len(*maths)
	*maths = append(*maths, telegramRichMath{source: source, expression: expr})
	return string(tgMathOpen) + strconv.Itoa(index) + string(tgMathClose)
}

// telegramInlineMath 替换一行里的行内公式，跳过反引号包住的行内代码。
func telegramInlineMath(line string, maths *[]telegramRichMath, brackets bool) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] == '`' {
			n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			ticks := line[i : i+n]
			if end := strings.Index(line[i+n:], ticks); end >= 0 {
				b.WriteString(line[i : i+n+end+n])
				i += n + end + n
				continue
			}
			b.WriteString(ticks)
			i += n
			continue
		}
		if line[i] == '\\' && i+1 < len(line) {
			if brackets && line[i+1] == '(' {
				if end := strings.Index(line[i+2:], `\)`); end > 0 {
					b.WriteString(storeReplyMath(maths, line[i:i+end+4], line[i+2:i+end+2]))
					i += end + 4
					continue
				}
			}
			b.WriteString(line[i : i+2])
			i += 2
			continue
		}
		if line[i] == '$' {
			if expr, size, ok := telegramInlineMathAt(line[i:]); ok {
				b.WriteString(storeReplyMath(maths, line[i:i+size], expr))
				i += size
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

// telegramInlineMathAt 判断 s 开头的 $ 是否开启一个公式，沿用 Pandoc 的规则：
// 开头的 $ 后面紧跟非空白，闭合的 $ 前面紧挨非空白、后面不是数字。这样
// 「$5 和 $10」「$400-600K」这类价格不会被当成公式。
func telegramInlineMathAt(s string) (string, int, bool) {
	if strings.HasPrefix(s, "$$") {
		end := strings.Index(s[2:], "$$")
		if end < 0 {
			return "", 0, false
		}
		expr := strings.TrimSpace(s[2 : 2+end])
		return expr, 2 + end + 2, expr != ""
	}
	if len(s) < 3 || s[1] == ' ' || s[1] == '\t' {
		return "", 0, false
	}
	for j := 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '$':
			if s[j-1] == ' ' || s[j-1] == '\t' || j == 1 {
				return "", 0, false
			}
			if j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9' {
				return "", 0, false
			}
			return s[1:j], j + 1, true
		}
	}
	return "", 0, false
}

// telegramRichRestoreMath 把占位符换回公式原文，用在代码和链接地址这类要逐字
// 保留的地方。
func telegramRichRestoreMath(text string, maths []telegramRichMath) string {
	if len(maths) == 0 || !strings.ContainsRune(text, tgMathOpen) {
		return text
	}
	var b strings.Builder
	for _, part := range telegramSplitMath(text, maths) {
		if m, ok := part.(telegramRichMath); ok {
			b.WriteString(m.source)
		} else {
			b.WriteString(part.(string))
		}
	}
	return b.String()
}

// telegramSplitMath 把文本切成普通字符串和 telegramRichMath。
func telegramSplitMath(text string, maths []telegramRichMath) []any {
	var parts []any
	for {
		open := strings.IndexRune(text, tgMathOpen)
		if open < 0 {
			break
		}
		closeAt := strings.IndexRune(text[open:], tgMathClose)
		if closeAt < 0 {
			break
		}
		idx, err := strconv.Atoi(text[open+len(string(tgMathOpen)) : open+closeAt])
		if err != nil || idx < 0 || idx >= len(maths) {
			break
		}
		if open > 0 {
			parts = append(parts, text[:open])
		}
		parts = append(parts, maths[idx])
		text = text[open+closeAt+len(string(tgMathClose)):]
	}
	if text != "" {
		parts = append(parts, text)
	}
	return parts
}

// telegramRichHasMath 判断富消息里有没有公式：有公式就值得走 sendRichMessage，
// entities 路径只能把 LaTeX 原样摆出来。
func telegramRichHasMath(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if v["type"] == "mathematical_expression" {
			return true
		}
		for _, child := range v {
			if telegramRichHasMath(child) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if telegramRichHasMath(child) {
				return true
			}
		}
	}
	return false
}
