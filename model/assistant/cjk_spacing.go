// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode"
)

// 模型写中文时习惯在中英文、数字之间加空格（「玩 HFT 真的」「3 天」），群里的真人
// 几乎都不加：2026-12-08 在 miku 上统计近三天的 Telegram 群消息，一位群友 705 条里
// 中英文之间加空格的只有 11 处、不加的 390 处，Diana 同期是 3398 处对 89 处。
// 提示词里写「不要加空格」管不住，模型从训练数据里带来的习惯很强，所以发送前直接去掉。

// cjkSpacingCodePattern 匹配代码块和行内代码，里面的空格原样保留。
var cjkSpacingCodePattern = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~|`[^`\n]*`")

// collapseCJKLatinSpaces 去掉汉字和英文字母、数字之间的空格。代码里的不动；
// 网址、@用户名、#话题后面的空格也不动，粘上汉字后链接、提及和话题标签会认错范围。
func collapseCJKLatinSpaces(text string) string {
	if !strings.ContainsAny(text, " \t") {
		return text
	}
	var builder strings.Builder
	last := 0
	for _, bounds := range cjkSpacingCodePattern.FindAllStringIndex(text, -1) {
		builder.WriteString(collapseCJKLatinSpacesPlain(text[last:bounds[0]]))
		builder.WriteString(text[bounds[0]:bounds[1]])
		last = bounds[1]
	}
	builder.WriteString(collapseCJKLatinSpacesPlain(text[last:]))
	return builder.String()
}

func collapseCJKLatinSpacesPlain(text string) string {
	runes := []rune(text)
	out := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); {
		if runes[i] != ' ' && runes[i] != '\t' {
			out = append(out, runes[i])
			i++
			continue
		}
		end := i
		for end < len(runes) && (runes[end] == ' ' || runes[end] == '\t') {
			end++
		}
		if i > 0 && end < len(runes) && cjkLatinGap(runes[:i], runes[end:]) {
			i = end
			continue
		}
		out = append(out, runes[i:end]...)
		i = end
	}
	return string(out)
}

// cjkLatinGap 判断空格左右是不是一边汉字、一边英文字母或数字，且两边都不是网址、
// @用户名、#话题这类不能和汉字粘在一起的词。
func cjkLatinGap(before, after []rune) bool {
	left, right := before[len(before)-1], after[0]
	switch {
	case unicode.Is(unicode.Han, left) && isASCIIAlnumRune(right):
		return !protectedSpacingWord(wordAfter(after))
	case isASCIIAlnumRune(left) && unicode.Is(unicode.Han, right):
		return !protectedSpacingWord(wordBefore(before))
	}
	return false
}

func isASCIIAlnumRune(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func wordBefore(runes []rune) string {
	start := len(runes)
	for start > 0 && !unicode.IsSpace(runes[start-1]) && !unicode.Is(unicode.Han, runes[start-1]) {
		start--
	}
	return string(runes[start:])
}

func wordAfter(runes []rune) string {
	end := 0
	for end < len(runes) && !unicode.IsSpace(runes[end]) && !unicode.Is(unicode.Han, runes[end]) {
		end++
	}
	return string(runes[:end])
}

func protectedSpacingWord(word string) bool {
	lower := strings.ToLower(word)
	return strings.Contains(lower, "://") || strings.HasPrefix(lower, "www.") ||
		strings.ContainsAny(word, "@#")
}
