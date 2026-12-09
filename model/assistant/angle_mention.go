// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
)

var angleMentionPattern = regexp.MustCompile(mentionCodeSpanAlternation + `<@!?([A-Za-z0-9_-]{1,64})>`)

// Only platform mention tokens are consumed; HTML, comparisons and code stay literal.
func normalizeAngleMentions(text string, acceptable func(string) bool) string {
	return angleMentionPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		id := angleMentionPattern.FindStringSubmatch(token)[1]
		if acceptable(id) {
			return mentionMarkerFor(id)
		}
		return ""
	})
}

func qqOfficialMentionSegments(text, quotedID string) (string, []MessageSegment) {
	var segments []MessageSegment
	if quotedID = strings.TrimSpace(quotedID); quotedID != "" {
		segments = append(segments, MessageSegment{Type: "reply", Data: map[string]string{"id": quotedID}})
	}
	appendText := func(body string) {
		if body != "" {
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": body}})
		}
	}
	last := 0
	for _, bounds := range angleMentionPattern.FindAllStringSubmatchIndex(text, -1) {
		if bounds[2] < 0 { // Protected code, not a platform mention.
			continue
		}
		appendText(text[last:bounds[0]])
		segments = append(segments, MessageSegment{Type: "at", Data: map[string]string{"qq": text[bounds[2]:bounds[3]]}})
		last = bounds[1]
	}
	if last == 0 {
		return text, platformTextSegments(text, quotedID)
	}
	appendText(text[last:])
	// RawMessage is display text; the segments retain the actual targets.
	return strings.TrimSpace(plainTextWithOptions(segments, plainTextOptions{renderReply: func(string) string { return "" }})), segments
}

// 聊天记录里的 @ 照 chatluna-character 写成 <at name='昵称'>ID</at>
// （src/utils/messages.ts：filteredBuffer.push(`<at name='${name}'>${element.attrs.id}</at>`)），
// 模型回复里写的 <at>ID</at> 也照它（src/utils/elements.ts 的 case 'at'）当成真正的 @ 发出去。
//
// 以前记录里写的是「@昵称（ID）」，像正文又像格式：2026-12-08 生产上模型照抄成
// 「@昵称（别名）」，别名还原后把账号当正文发进了群。写成标签以后，照抄出来的就是一个 @。

// historyAtMentionPattern 匹配 AtMentionText 入库时写下的「@昵称（ID）」。只认全角括号，
// 那是 AtMentionText 自己的写法。ID 是紧挨着的最后一对括号：昵称自己带全角括号时
// （群名片「Diana（bot）」），前面几对算昵称。以前只取第一对，12-10 生产把
// 「@Diana（bot）（ID）」拆成了 <at name='Diana'>bot</at>（ID），@ 的人成了「bot」。
var historyAtMentionPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`@([^@\n（）()<>]{1,32}?)((?:（[^@\n（）()<>]{1,32}）)*)（([A-Za-z0-9_-]{1,64})）`)

// historyAtTags 把聊天记录里的「@昵称（ID）」换成 <at name='昵称'>ID</at>。
func historyAtTags(text string) string {
	if !strings.Contains(text, "@") {
		return text
	}
	return historyAtMentionPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		match := historyAtMentionPattern.FindStringSubmatch(token)
		name := strings.ReplaceAll(strings.TrimSpace(match[1]+match[2]), "'", "’")
		return "<at name='" + name + "'>" + match[3] + "</at>"
	})
}

// chatMentionTag 是给模型看的 @ 写法，和聊天记录、回复里的一致。内部和出站仍用
// <diana-at id/>，模型那边只见 <at>。
func chatMentionTag(userID string) string {
	return "<at>" + strings.TrimSpace(userID) + "</at>"
}

// chatQuoteTag 是给模型看的引用写法：chatluna-character 出站时把引用写成
// h('quote', { id })，即 <quote id='…'/>。回复里模型照抄回来时由 normalizeDianaMarkup
// 的宽松标签规则（looseDianaIDTag）认回内部的 <diana-quote id/>。
func chatQuoteTag(messageID string) string {
	return "<quote id='" + strings.TrimSpace(messageID) + "'/>"
}

// historyDianaMarkerPattern 匹配内部的 @ 和引用标记，代码段里的照字面保留。
var historyDianaMarkerPattern = regexp.MustCompile(mentionCodeSpanAlternation + `<diana-(at|quote) id="([^"\n]{1,200})"/>`)

// historyChatlunaTags 把交给模型的文字里内部的 <diana-at id/>、<diana-quote id/> 换成
// chatluna 的 <at>ID</at>、<quote id='ID'/>，再把「@昵称（ID）」写成 <at> 标签。
// 存储、事件页和出站都还用内部标记，只在给模型看的这一层换写法：模型只见一种 @ 和
// 一种引用，不会把 <diana-…> 当成另一套语法学去。
func historyChatlunaTags(text string) string {
	if strings.Contains(text, "<diana-") {
		text = historyDianaMarkerPattern.ReplaceAllStringFunc(text, func(token string) string {
			if isMentionCodeSpan(token) {
				return token
			}
			match := historyDianaMarkerPattern.FindStringSubmatch(token)
			if match[1] == "at" {
				return chatMentionTag(match[2])
			}
			return chatQuoteTag(match[2])
		})
	}
	return historyAtTags(text)
}

// atTagPattern 匹配回复里的 <at>ID</at>、<at name='昵称'>ID</at>（单双引号都认）。
var atTagPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`<at(?:\s+name\s*=\s*(?:'([^'\n]*)'|"([^"\n]*)"))?\s*>\s*([A-Za-z0-9_-]{1,64})\s*</at>`)

// normalizeAtTags 把回复里的 <at> 标签换成提及标记。ID 认不出时不 @，只留下昵称，
// 免得句子少一截；连昵称也没有就整个丢掉。
func normalizeAtTags(text string, acceptable func(string) bool) string {
	if !strings.Contains(text, "<at") {
		return text
	}
	return atTagPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		match := atTagPattern.FindStringSubmatch(token)
		if acceptable(match[3]) {
			return mentionMarkerFor(match[3])
		}
		return strings.TrimSpace(firstNonEmpty(match[1], match[2]))
	})
}
