// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// 大 SKILL.md（几百 KB 的数据工具包很常见）以前整份塞进一次结果，超过上限就只剩开头，
// 模型读不到后面的章节。现在正文翻页直接用 read 的 readTextPage，参数和结果格式与 read
// 一样；这里只放 read 没有的两样：第一页附章节目录，以及按关键词搜行号——群友没有
// grep，大文件不搜就只能一页页翻。

const (
	// skillOutlineMaxChars 限制章节目录的长度，标题太多时只列前面的。
	skillOutlineMaxChars = 4000
	// skillSearchMaxMatches 限制一次搜索列出的命中行数。
	skillSearchMaxMatches = 40
	// skillSearchLineMaxRunes 截短命中的单行，看个开头就够判断要不要跳过去读。
	skillSearchLineMaxRunes = 200
)

// skillOutline 列出代码块之外的 Markdown 标题和行号，没有标题时返回空串。
func skillOutline(content string) string {
	var out strings.Builder
	inFence := false
	for index, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(trimmed, "#") {
			continue
		}
		entry := fmt.Sprintf("%d %s\n", index+1, trimmed)
		if out.Len() > 0 && utf8.RuneCountInString(out.String())+utf8.RuneCountInString(entry) > skillOutlineMaxChars {
			out.WriteString("……（标题太多，后面的没列，用 query 搜）\n")
			break
		}
		out.WriteString(entry)
	}
	if out.Len() == 0 {
		return ""
	}
	return "章节目录（行号 标题；用 offset 跳到那一行读）：\n" + out.String() + "\n"
}

// searchSkill 在 SKILL.md 里找同时含有 query 里每个词的行（不分大小写），列出行号、所在
// 章节和截短的行文。多个词凑不到同一行时（实测模型爱一次塞「限流 重试 429 退避」），退一步
// 列出含部分词的行，含得多的排前面，免得模型以为没有、退回去一页页翻。
func searchSkill(content, query string, budget int) (string, error) {
	terms := strings.Fields(strings.ToLower(query))
	type match struct {
		line, hits    int
		section, text string
	}
	var all, partial []match
	section, inFence := "", false
	for index, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		} else if !inFence && strings.HasPrefix(trimmed, "#") {
			section = trimmed
		}
		lower := strings.ToLower(line)
		hits := 0
		for _, term := range terms {
			if strings.Contains(lower, term) {
				hits++
			}
		}
		if hits == 0 {
			continue
		}
		m := match{index + 1, hits, section, clipRunes(trimmed, skillSearchLineMaxRunes)}
		if hits == len(terms) {
			all = append(all, m)
		} else {
			partial = append(partial, m)
		}
	}
	matches, lead := all, fmt.Sprintf("SKILL.md 里含有「%s」的行：共 %d 处", query, len(all))
	if len(all) == 0 {
		if len(partial) == 0 {
			return fmt.Sprintf("SKILL.md 里没有含「%s」的行。换个关键词，或者不带 query 从头读，看章节目录。", query), nil
		}
		sort.SliceStable(partial, func(i, j int) bool { return partial[i].hits > partial[j].hits })
		matches = partial
		lead = fmt.Sprintf("SKILL.md 里没有同一行含全部「%s」的；含其中部分词的行共 %d 处，含得多的排前面", query, len(partial))
	}
	shown := min(len(matches), skillSearchMaxMatches)
	result, _, err := fitEntries(shown, budget, func(n int) (string, error) {
		var out strings.Builder
		out.WriteString(lead)
		if n < len(matches) {
			fmt.Fprintf(&out, "，下面列前 %d 处，换更具体的关键词能缩小范围", n)
		}
		out.WriteString("。用 offset 跳到行号读那一段。\n\n")
		for _, m := range matches[:n] {
			if m.section != "" && m.section != m.text {
				fmt.Fprintf(&out, "%d（%s）: %s\n", m.line, m.section, m.text)
			} else {
				fmt.Fprintf(&out, "%d: %s\n", m.line, m.text)
			}
		}
		return out.String(), nil
	})
	return result, err
}

func clipRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}
