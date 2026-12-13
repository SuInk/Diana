// SPDX-License-Identifier: GPL-3.0-only
// Adapted from MaiBot's response splitter. See NOTICE.md.
package replycomposer

import (
	"strings"
	"unicode"
)

const (
	minPauseReplyRunes = 30
	minPauseSideChars  = 10
)

var closingMarks = map[rune]rune{
	'「': '」', '『': '』', '“': '”', '‘': '’', '"': '"', '《': '》', '〈': '〉', '【': '】',
	'（': '）', '(': ')', '[': ']', '{': '}', '〔': '〕',
}

// SplitSentences 给单行闲聊断句，最多三条。已有分条时只处理达到长句阈值的正文。
// 预览、长度检查、实际发送会多次处理同一段话，因此不用随机数选择断点。
func SplitSentences(text string, limit int, alreadySplit bool) []string {
	whole := []string{text}
	if limit < 2 || strings.ContainsAny(text, "\n\r`<>|") || strings.Contains(text, "://") || strings.Contains(text, "**") {
		return whole
	}
	runes := []rune(text)
	if alreadySplit && len(runes) < minPauseReplyRunes {
		return whole
	}
	var stack []rune
	var ends []int
	type pause struct{ cut, chars int }
	var pauses []pause
	chars := 0
	han := false
	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			chars++
		}
		if n := len(stack); n > 0 && stack[n-1] == r {
			stack = stack[:n-1]
			continue
		}
		if close, ok := closingMarks[r]; ok {
			stack = append(stack, close)
			continue
		}
		if len(stack) > 0 {
			continue
		}
		if unicode.Is(unicode.Han, r) {
			han = true
			continue
		}
		if i == 0 || i+1 == len(runes) {
			continue
		}
		next := runes[i+1]
		if strings.ContainsRune("。！？!?；;…，,", next) {
			continue
		}
		// “？...”一起留在前一句，单个英文句点（如 .NET）不影响前面的断点。
		if next == '.' && (r == '.' || i+3 < len(runes) && runes[i+2] == '.' && runes[i+3] == '.') {
			continue
		}
		switch r {
		case '。', '！', '？', '!', '?', '；', ';':
			if (r == '!' || r == '！') && isNameExclamation(runes, i) {
				continue
			}
			if len(runes) >= 10 {
				ends = append(ends, i+1)
			}
		case '…', '.':
			// 只在整串末尾停顿。单个英文句点和两个点都不算省略号。
			if r == '…' || i >= 2 && runes[i-1] == '.' && runes[i-2] == '.' {
				pauses = append(pauses, pause{cut: i + 1, chars: chars})
			}
		case '，', ',', ' ':
			if r == '，' || unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, next) {
				pauses = append(pauses, pause{cut: i + 1, chars: chars})
			}
		}
	}
	if !han || len(stack) > 0 {
		return whole
	}
	// 优先在句末分开。省略号可以分开短句，逗号和汉字间的空格只拆长句。
	cuts := ends
	minLeft := 5
	if len(ends) == 0 {
		// 弱停顿最多分两条，标点和空白不计入两侧的最短正文。
		limit = min(limit, 2)
		var ellipses []int
		for _, p := range pauses {
			if mark := runes[p.cut-1]; mark == '…' || mark == '.' {
				// “嗯……我去看看”可以拆成两条，句首只有省略号时不拆。
				if p.chars > 0 && chars-p.chars >= 4 {
					ellipses = append(ellipses, p.cut)
				}
			} else if len(runes) >= minPauseReplyRunes && p.chars >= minPauseSideChars && chars-p.chars >= minPauseSideChars {
				cuts = append(cuts, p.cut)
			}
		}
		// 单条闲聊优先在省略号处换气。模型已分条时保留原有长句断点。
		if len(ellipses) > 0 && (!alreadySplit || len(cuts) == 0) {
			cuts = ellipses
			minLeft = 1
		}
	}
	if len(cuts) == 0 {
		return whole
	}
	count := min(3, limit, len(cuts)+1)
	if len(runes) < 32 {
		count = 2
	}
	var out []string
	start := 0
	for left := count; left > 1; left-- {
		target := start + (len(runes)-start)/left
		best := -1
		for _, cut := range cuts {
			if cut-start < minLeft || len(runes)-cut < 4 {
				continue
			}
			if best < 0 || absDistance(cut, target) < absDistance(best, target) {
				best = cut
			}
		}
		if best < 0 {
			break
		}
		piece := strings.TrimRight(string(runes[start:best]), " ，,；;")
		if strings.TrimSpace(piece) == "" {
			return whole
		}
		out = append(out, piece)
		start = best
		for start < len(runes) && unicode.IsSpace(runes[start]) {
			start++
		}
	}
	if start == len(runes) {
		return whole
	}
	return append(out, string(runes[start:]))
}

// 「MyGO!!!!!的歌」「Yahoo! 的邮箱」里的感叹号属于名字，不能把「的」甩到下一条。
func isNameExclamation(runes []rune, i int) bool {
	next := i + 1
	for next < len(runes) && unicode.IsSpace(runes[next]) {
		next++
	}
	if next == len(runes) || runes[next] != '的' {
		return false
	}
	for i >= 0 && (runes[i] == '!' || runes[i] == '！') {
		i--
	}
	return i >= 0 && unicode.Is(unicode.Latin, runes[i])
}

func absDistance(a, b int) int {
	if a < b {
		return b - a
	}
	return a - b
}
