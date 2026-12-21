// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ownHistoryLaughPattern = regexp.MustCompile(`[wW]{3,}`)

// stripOwnHistoryLaugh 去掉机器人自己历史发言里的 www。模型照着自己的旧发言说话，
// 句尾挂一次就越抄越多：2026-12-21 用生产输入回放，15 个闲聊场景几乎每条都带 www，
// 去掉历史里自己的 www 后只剩 5/30，单改人设没有明显变化。只改给模型看的那份，存储和
// 已发出的消息不动，别人的发言也不动。
//
// 网址、账号名、代码里的 www 不是笑声，照留；整条只有 www 时也照留，免得剩一行空话。
func stripOwnHistoryLaugh(text string) string {
	if !ownHistoryLaughPattern.MatchString(text) {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			lines[i] = stripLaughInLine(line)
		}
	}
	cleaned := strings.TrimSpace(strings.Join(lines, "\n"))
	if cleaned == "" {
		return text
	}
	return cleaned
}

func stripLaughInLine(line string) string {
	var out strings.Builder
	last := 0
	for _, span := range ownHistoryLaughPattern.FindAllStringIndex(line, -1) {
		before, after := line[:span[0]], line[span[1]:]
		prev, _ := utf8.DecodeLastRuneInString(before)
		next, _ := utf8.DecodeRuneInString(after)
		if joinsLaughToWord(prev) || joinsLaughToWord(next) || strings.Count(before, "`")%2 == 1 {
			continue
		}
		out.WriteString(line[last:span[0]])
		// 夹在两句中间的 www 兼作停顿，直接删掉两句会粘在一起。
		if (unicode.IsLetter(prev) || unicode.IsNumber(prev)) && (unicode.IsLetter(next) || unicode.IsNumber(next)) {
			out.WriteByte(' ')
		}
		last = span[1]
	}
	if last == 0 {
		return line
	}
	out.WriteString(line[last:])
	return strings.TrimRight(out.String(), " \t")
}

// joinsLaughToWord 报告 www 旁边这个字符是否说明它是网址、账号名或单词的一部分。
func joinsLaughToWord(char rune) bool {
	return char < utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsDigit(char) || strings.ContainsRune("./_-@", char))
}
