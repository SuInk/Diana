// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode"
)

// 模型把控制标记写成什么样没法穷举：<diana-single/> 少一层括号、
// diana-reply 丢了前缀写成 [reply:...]，每次都是线上漏出来才补一种写法。所以
// 发送前最后再按「长得像标记」清一遍，不管它原本想表达什么：
//
//   - 双层方括号 [[任何东西]]：正文里几乎不会有人这么写。
//   - [英文键:值]，值里没有空白：[reply:...]、[foo-id=123] 这类。值里带空格的
//     「[Note: 记得带伞]」是正文，不动。
//   - [全大写_下划线]：[DIANA_REPLY_SINGLE]、[REFUSE_CURRENT] 这类。
//
// 2026-10-30 回看生产 30 天的消息：机器人自己漏出去的有 [DIANA_REPLY_SINGLE]、
// [[/DIANA_REPLY_SINGLE]]、[DAIAN_REPLY_SINGLE] 这几种，群友贴进来的还有 [reply:...]，都在
// 这三类里。[agent_finalize:正文…] 也漏过，括号里是正文，只去外壳，见 unwrapWrappedReply。
//
// 标签写法 <diana-…>：分条、换行留给后面消费，其余认不出的整个删掉；
// 不带 diana- 前缀的尖括号（群友贴的 HTML、泛型，以及 @ 和引用的 <at>、<quote/>）不动。
//
// 全角【】同样处理。这些放过：网址和 Markdown 链接；OneBot 的 [CQ:…] 段；脱敏占位符 [REDACTED_*]（给人看的）；
// 代码块和行内代码。它只兜底，能解析的标记应该在前面就被消费掉。
var leakedControlMarkerPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`\[\[[^\[\]\n]{1,200}\]\]` +
	`|[\[【][ \t]*/?[ \t]*([A-Za-z][A-Za-z0-9_-]{0,40})[ \t]*[:：=][ \t]*[^\]】\s]{0,200}[ \t]*[\]】]` +
	`|[\[【][ \t]*/?[ \t]*[A-Z][A-Z0-9]*_[A-Z0-9_]+[ \t]*[\]】]` +
	// 标签写法：只认 diana- 打头的，群友贴的 HTML、泛型这类尖括号一律不碰。
	`|<[ \t]*/?[ \t]*diana-[a-z-]+[^<>\n]{0,200}>`)

// 整条回复被包成「[agent_finalize:正文]」时，外壳去掉、正文照发。只认整条最开头
// 的英文键，结尾的右括号可有可无（线上那条就没写完）。
var wrappedReplyPattern = regexp.MustCompile(`(?s)^[ \t\r\n]*[\[【][ \t]*([A-Za-z][A-Za-z0-9_-]{0,40})[ \t]*[:：=][ \t]*(.*?)[ \t\r\n]*[\]】]?[ \t\r\n]*$`)

func unwrapWrappedReply(text string) string {
	match := wrappedReplyPattern.FindStringSubmatch(text)
	if match == nil || strings.ContainsAny(match[2], "[]【】") || !containsHan(match[2]) {
		return text
	}
	switch strings.ToLower(match[1]) {
	case "cq", "diana-at", "diana-reply", "http", "https", "ftp", "mailto":
		return text
	}
	return match[2]
}

func containsHan(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0
}

func isConsumableDianaTag(token string) bool {
	return token == notificationSplitMarker || token == notificationLineMarker
}

// 历史行前缀「[12-19 20:59:53 #381722]」和当前消息头「[2026-12-19 20:59:53（UTC+08:00）
// 星期六 #m_…]」是运行时给模型看的，聊天正文里不会有人这么写。2026-12-19 线上漏过一次：
// 模型在正文末尾自己补了一行「[12-19 20:59:53 #m_…] 对应的回复已完成。」，像是给这一轮
// 写的完成记录，别名还原后连真实消息号一起发进了群。
var leakedHistoryPrefixPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`\[(?:\d{4}-)?\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:[ \t（(][^\]\n]{0,60})?\]`)

// stripLeakedHistoryPrefixes 去掉模型写进正文的历史行前缀。行首的是模型照历史格式起头，
// 后面还是正文，只删前缀；跟在正文后面的是它自己补的记录行，连同到行尾的内容一起删。
func stripLeakedHistoryPrefixes(text string) string {
	if !strings.Contains(text, "[") {
		return text
	}
	var builder strings.Builder
	last := 0
	for _, bounds := range leakedHistoryPrefixPattern.FindAllStringIndex(text, -1) {
		if bounds[0] < last || isMentionCodeSpan(text[bounds[0]:bounds[1]]) {
			continue
		}
		lineStart := strings.LastIndexByte(text[:bounds[0]], '\n') + 1
		end := bounds[1]
		if strings.TrimSpace(text[lineStart:bounds[0]]) != "" {
			if newline := strings.IndexByte(text[end:], '\n'); newline >= 0 {
				end += newline
			} else {
				end = len(text)
			}
		}
		builder.WriteString(strings.TrimRight(text[last:bounds[0]], " \t"))
		last = end
		if lineStart == bounds[0] {
			last += len(text[last:]) - len(strings.TrimLeft(text[last:], " \t"))
		}
	}
	if last == 0 {
		return text
	}
	builder.WriteString(text[last:])
	return strings.TrimSpace(builder.String())
}

// 历史里机器人自己的行，时间后面是「Diana（10000）[you] 回复 晴天（50001）#12: 」。照抄时
// 只去掉时间的话，回复对象的账号和消息号会跟着正文发出去。[you] 只由运行时写，见
// identityMarkerNeutralizer。
var leakedOwnSpeakerPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`(?m:^)[^\n\[\]:：\x60]{1,80}\[you\](?:[ \t]*回复[ \t][^\n]{0,120}?#[^\s:：]+)?[ \t]*[:：][ \t]*`)

func stripLeakedOwnSpeaker(text string) string {
	if !strings.Contains(text, historySenderTagBot) {
		return text
	}
	return leakedOwnSpeakerPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		return ""
	})
}

// 别人的历史行没有 [you]，模型抄的时候还可能省掉时间：2026-12-24 线上把
// 「晴天（50001）#12: 原话」整行发进了群，账号和消息号都露了出来。只清行首这一截，正文照发。
//
// 「昵称（账号）: 」单独出现可能是正经在列名单，所以得同时带着历史行的时间或消息号才算照抄。
const leakedSpeakerIdentity = `[^\n\[\]\x60]{1,80}（[0-9A-Za-z_@.-]{4,80}）(?:\[(?:bot|you)\])?(?:[ \t]*回复[ \t][^\n]{0,120}?)?`

var leakedSpeakerPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`(?m:^)[ \t]*(?:\[(?:\d{4}-)?\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:[ \t（(][^\]\n]{0,60})?\][ \t]*` + leakedSpeakerIdentity + `[ \t]*(?:#[^\s:：]+)?` +
	`|` + leakedSpeakerIdentity + `[ \t]*#[^\s:：]+)[ \t]*[:：][ \t]*`)

func stripLeakedSpeaker(text string) string {
	if !strings.Contains(text, "（") {
		return text
	}
	return leakedSpeakerPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		return ""
	})
}

func stripLeakedControlMarkers(text string) string {
	text = stripLeakedSpeaker(text)
	if !strings.ContainsAny(text, "[【<") {
		return text
	}
	text = stripLeakedHistoryPrefixes(text)
	text = stripLeakedOwnSpeaker(text)
	text = unwrapWrappedReply(text)
	var builder strings.Builder
	last := 0
	for _, bounds := range leakedControlMarkerPattern.FindAllStringSubmatchIndex(text, -1) {
		token := text[bounds[0]:bounds[1]]
		if isMentionCodeSpan(token) {
			continue
		}
		// 标准的 @、引用、分条、换行标签留给后面的发送步骤消费。
		if isConsumableDianaTag(token) {
			continue
		}
		// 脱敏占位符（[REDACTED_URL] 这类）是故意给人看的，告诉对方这里有东西被遮了。
		if strings.Contains(token, "REDACTED") {
			continue
		}
		// [https://…](…) 这种拿网址当链接文字的 Markdown 链接，线上真发过。
		if bounds[1] < len(text) && text[bounds[1]] == '(' {
			continue
		}
		// 值里有汉字说明括号里装的是正文，删了就丢话；ID 和标记参数都不会有汉字。
		// 包住整条回复的已经在 unwrapWrappedReply 去过外壳。
		if bounds[2] >= 0 && containsHan(token) {
			continue
		}
		if bounds[2] >= 0 {
			switch strings.ToLower(text[bounds[2]:bounds[3]]) {
			case "cq", "diana-at", "http", "https", "ftp", "mailto":
				continue
			}
		}
		// 标记两边的空格只留一个：「fufu [MSG_ID:1]』」删完是「fufu』」。
		before := text[last:bounds[0]]
		last = bounds[1]
		if last < len(text) && text[last] == ' ' {
			last++
		} else {
			before = strings.TrimSuffix(before, " ")
		}
		builder.WriteString(before)
	}
	if last == 0 {
		return text
	}
	builder.WriteString(text[last:])
	return strings.TrimSpace(builder.String())
}

// 隐藏运行时注入和工具调用块。先于分条和表情解析，防止块内文本被独立发送或触发动作。
// 模型流式输出是累积文本，尚未闭合的块先隐藏，闭合后的正文下一帧就能显示。
var runtimeBlockToken = regexp.MustCompile(chatGatewayCodePattern +
	`(?i)<(/?)(tool_calls?|function_calls|minimax:tool_call|tool_status|interjections|image_descriptions|research_guidance)\s*(/?)>`)

func stripRuntimeBlocks(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	var b strings.Builder
	last := 0
	var stack []string
	for _, m := range runtimeBlockToken.FindAllStringSubmatchIndex(text, -1) {
		if m[2] < 0 {
			continue
		} // 代码示例
		if len(stack) == 0 {
			b.WriteString(text[last:m[0]])
		}
		name := text[m[4]:m[5]]
		if m[2] != m[3] {
			if n := len(stack); n > 0 && strings.EqualFold(stack[n-1], name) {
				stack = stack[:n-1]
			}
		} else if m[6] == m[7] {
			stack = append(stack, name)
		}
		last = m[1]
	}
	if last == 0 {
		return text
	}
	if len(stack) == 0 {
		b.WriteString(text[last:])
	}
	return b.String()
}
