// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 群聊触发称呼只做结构判断：词边界、是否在网址或路径里，以及是否被引号整个括起来
// （括起来通常是在引述这个词本身）。
//
// 裸子串匹配只能回答「这条消息里有没有出现这个称呼」，但群里出现称呼有两种截然
// 不同的情况：叫它（「diana 帮我看看」）和谈论它（「diana 刚才那句话好怪」）。
// 区分两者是语义问题，以前靠三张中文词表在代码里判，本项目不允许用关键词判断意图，
// 那段判断已经删除；也不再提供按句首句尾位置收紧的档位——位置同样分不清叫它和谈论
// 它，还会漏掉句中呼叫。要恢复这层区分，正确做法是让主动回复路由来判：它的输入里
// 本来就有 bot_aliases 和完整上下文，并会给出 directed_at_bot。

// aliasQuotePairs 是把称呼整个括起来时的引号对，括起来通常是在引述这个词本身。
var aliasQuotePairs = map[rune]rune{
	'“':  '”',
	'「':  '」',
	'『':  '』',
	'《':  '》',
	'"':  '"',
	'\'': '\'',
}

// matchedAliasesInText 返回按当前模式判定为「在叫机器人」的称呼。
func matchedAliasesInText(text string, aliases []string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	// 称呼不分大小写：配了 diana，群里喊 Diana、DIANA 也算。返回的仍是配置里的原写法。
	folded := strings.ToLower(text)
	matched := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		if aliasTriggers(folded, strings.ToLower(alias)) {
			matched = appendUniqueStrings(matched, alias)
		}
	}
	return matched
}

// aliasTriggers 判断称呼在这条消息里的任意一次出现是否构成呼叫。
func aliasTriggers(text, alias string) bool {
	for offset := 0; ; {
		index := strings.Index(text[offset:], alias)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(alias)
		offset = start + 1
		before, after := text[:start], text[end:]
		if !aliasHasWordBoundary(alias, before, after) {
			continue
		}
		if isASCIIWord(alias) && aliasInsideURLOrPath(text, start, end) {
			continue
		}
		if aliasIsQuoted(before, after) {
			continue
		}
		if aliasIsHashTag(before) {
			continue
		}
		return true
	}
}

// aliasHasWordBoundary 拦住 ASCII 称呼粘在更长单词或网址里的情况，例如 diana
// 不应该被 dianabc 或 example.com/diana2 命中。非 ASCII 称呼没有词边界概念。
func aliasHasWordBoundary(alias, before, after string) bool {
	if !isASCIIWord(alias) {
		return true
	}
	if last, size := utf8.DecodeLastRuneInString(before); size > 0 && isASCIIWordRune(last) {
		return false
	}
	if next, size := utf8.DecodeRuneInString(after); size > 0 && isASCIIWordRune(next) {
		return false
	}
	return true
}

// aliasIsHashTag 报告这次出现是否紧跟在 # 后面。#diana 是口令或话题标签，不是在叫机器人。
func aliasIsHashTag(before string) bool {
	last, size := utf8.DecodeLastRuneInString(before)
	return size > 0 && (last == '#' || last == '＃')
}

// aliasIsQuoted 报告这次出现是否被引号整个括起来。
func aliasIsQuoted(before, after string) bool {
	open, size := utf8.DecodeLastRuneInString(before)
	if size == 0 {
		return false
	}
	closing, ok := aliasQuotePairs[open]
	if !ok {
		return false
	}
	next, size := utf8.DecodeRuneInString(after)
	return size > 0 && next == closing
}

func isASCIIWord(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if !isASCIIWordRune(char) {
			return false
		}
	}
	return true
}

func isASCIIWordRune(char rune) bool {
	return char < utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsDigit(char) || char == '_')
}

// aliasInsideURLOrPath 判断位于 text[start:end] 的 ASCII 称呼是不是网址、域名、邮箱或
// 路径的一部分，例如 github.com/suink/diana、https://example.com/diana、diana.dev、
// foo@diana.com、/srv/diana。这类出现不是在呼叫机器人。
func aliasInsideURLOrPath(text string, start, end int) bool {
	before, after := text[:start], text[end:]
	if len(before) > 0 {
		prev := before[len(before)-1]
		if (prev == '.' || prev == '@') && len(before) >= 2 && isASCIIWordRune(rune(before[len(before)-2])) {
			return true
		}
	}
	if len(after) > 0 {
		next := after[0]
		if (next == '.' || next == '@') && len(after) >= 2 && isASCIIWordRune(rune(after[1])) {
			return true
		}
	}
	left := start
	for left > 0 && isASCIIURLTokenByte(text[left-1]) {
		left--
	}
	right := end
	for right < len(text) && isASCIIURLTokenByte(text[right]) {
		right++
	}
	token := strings.Trim(text[left:right], ".,;:!?()[]<>\"'")
	if token == "" || len(token) == end-start {
		return false
	}
	if strings.Contains(token, "://") {
		return true
	}
	if slash := strings.IndexByte(token, '/'); slash > 0 && looksLikeDomainHost(token[:slash]) {
		return true
	}
	if strings.HasPrefix(token, "/") || strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") || strings.Count(token, "/") >= 2 {
		return true
	}
	return false
}

func isASCIIURLTokenByte(b byte) bool {
	if b >= utf8.RuneSelf {
		return false
	}
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '.', '-', '_', '~', '/', ':', '?', '#', '&', '=', '%', '+', '@':
		return true
	}
	return false
}

// looksLikeDomainHost 判断不含路径的 host 段是否像域名（如 github.com、docs.example.co.uk）。
func looksLikeDomainHost(host string) bool {
	if colon := strings.LastIndexByte(host, ':'); colon > 0 {
		port := host[colon+1:]
		allDigits := len(port) > 0
		for i := 0; i < len(port); i++ {
			if port[i] < '0' || port[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			host = host[:colon]
		}
	}
	if !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for i := 0; i < len(label); i++ {
			b := label[i]
			if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if len(tld) < 2 || len(tld) > 24 {
		return false
	}
	for i := 0; i < len(tld); i++ {
		b := tld[i]
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
			return false
		}
	}
	return true
}
