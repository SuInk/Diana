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
	if len(runes) < 10 || alreadySplit && len(runes) < minPauseReplyRunes {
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
		switch r {
		case '。', '！', '？', '!', '?', '；', ';':
			ends = append(ends, i+1)
		case '，', ',', ' ':
			if r == '，' || unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, next) {
				pauses = append(pauses, pause{cut: i + 1, chars: chars})
			}
		}
	}
	if !han || len(stack) > 0 {
		return whole
	}
	// 优先在句末分开。只有较长的一整句才在逗号或汉字间的空格处停顿。
	cuts := ends
	if len(ends) == 0 && len(runes) >= minPauseReplyRunes {
		// 弱停顿最多分两条，标点和空白不计入两侧的最短正文。
		limit = min(limit, 2)
		for _, p := range pauses {
			if p.chars >= minPauseSideChars && chars-p.chars >= minPauseSideChars {
				cuts = append(cuts, p.cut)
			}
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
			if cut-start < 5 || len(runes)-cut < 4 {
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

func absDistance(a, b int) int {
	if a < b {
		return b - a
	}
	return a - b
}
