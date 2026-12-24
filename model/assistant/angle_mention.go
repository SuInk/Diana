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
	return strings.TrimSpace(plainTextWithOptions(segments, plainTextOptions{readableAt: true, renderReply: func(string) string { return "" }})), segments
}

// 聊天记录里的 @ 照 chatluna-character 写成 <at name='昵称'>ID</at>
// （src/utils/messages.ts：filteredBuffer.push(`<at name='${name}'>${element.attrs.id}</at>`)），
// 模型回复里写的 <at>ID</at> 也照它（src/utils/elements.ts 的 case 'at'）当成真正的 @ 发出去。
//
// 以前记录里写的是「@昵称（ID）」，像正文又像格式：2026-12-08 生产上模型照抄成
// 「@昵称（别名）」，别名还原后把账号当正文发进了群。写成标签以后，照抄出来的就是一个 @。

// historyAtMentionPattern 匹配 AtMentionText 入库时写下的「@昵称（ID）」。只认全角括号，
// 那是 AtMentionText 自己的写法。有 at 段的正文已经直接写成 <at> 标签（promptPlainText、
// segmentAtTags），这里只给只剩纯文字的旧记录兜底。
var historyAtMentionPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`@([^@\n（）()<>]{1,32}?)（([A-Za-z0-9_-]{1,64})）`)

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
		name := strings.ReplaceAll(strings.TrimSpace(match[1]), "'", "’")
		return "<at name='" + name + "'>" + match[2] + "</at>"
	})
}

// chatAtTag 是带昵称的 <at name='昵称'>账号</at>。昵称里的单引号和尖括号换成全角，
// 免得截断属性或被当成标签。
func chatAtTag(userID, name string) string {
	userID = strings.TrimSpace(userID)
	name = strings.NewReplacer("'", "’", "<", "＜", ">", "＞").Replace(strings.TrimSpace(name))
	if name == "" {
		return mentionMarkerFor(userID)
	}
	return "<at name='" + name + "'>" + userID + "</at>"
}

// segmentAtTags 把已经拼好的当前消息正文里的「@昵称（账号）」「@账号」换成 <at> 标签。
// 当前消息的正文是上游清洗过的（去了触发词等），没法从 at 段重新生成，这里按 at 段里
// 的账号精确去找：括号里必须正好是这个账号，昵称自带括号也不会拆错。
func segmentAtTags(text string, segments []MessageSegment) string {
	if !strings.Contains(text, "@") {
		return text
	}
	done := map[string]bool{}
	for _, segment := range segments {
		qq := strings.TrimSpace(segment.Data["qq"])
		if segment.Type != "at" || qq == "" || qq == "all" || done[qq] {
			continue
		}
		done[qq] = true
		quoted := regexp.QuoteMeta(qq)
		pattern := regexp.MustCompile(mentionCodeSpanAlternation + `@(?:([^@\n<>]{1,64}?)（` + quoted + `）|` + quoted + `(?:[^A-Za-z0-9_-]|$))`)
		text = pattern.ReplaceAllStringFunc(text, func(token string) string {
			if isMentionCodeSpan(token) {
				return token
			}
			match := pattern.FindStringSubmatch(token)
			if match[1] != "" {
				return chatAtTag(qq, match[1])
			}
			// 「@账号」后面带出来的那个字符原样留下。
			return chatAtTag(qq, AtMentionName(segment)) + strings.TrimPrefix(token, "@"+qq)
		})
	}
	return text
}

// historyChatlunaTags 整理交给模型的聊天记录文字：入库的旧写法换成新写法（见
// upgradeLegacyChatMarkers），再把旧记录里的「@昵称（ID）」写成 <at> 标签。模型只见
// 一种 @ 和一种引用。
func historyChatlunaTags(text string) string {
	return historyAtTags(upgradeLegacyChatMarkers(text))
}

// atTagPattern 匹配回复里的 <at>ID</at>、<at name='昵称'>ID</at>（单双引号都认）。
// 标签里不一定是 ID：2026-12-17 线上模型写了 <at>昵称～</at>，只认 ID 的写法匹配不上，
// 整个标签原样发进了群里。所以标签内容放宽到任意一行文字，再由 normalizeAtTags 分辨。
var atTagPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`<at(?:\s+name\s*=\s*(?:'([^'\n]*)'|"([^"\n]*)"))?\s*>([^<>\n]{1,64}?)</at>`)

var atTagIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// normalizeAtTags 把回复里的 <at> 标签换成提及标记。ID 认不出时不 @，只留下昵称，
// 免得句子少一截；连昵称也没有就整个丢掉，连同后面给它分隔用的那个空格。
func normalizeAtTags(text string, acceptable func(string) bool) string {
	return normalizeAtTagsWithNames(text, acceptable, nil)
}

// normalizeAtTagsWithNames 同 normalizeAtTags，另外认标签里写成昵称的 <at>昵称</at>：
// byName 能把昵称对上唯一的账号就照样 @，对不上就只留昵称。
func normalizeAtTagsWithNames(text string, acceptable func(string) bool, byName func(string) (string, bool)) string {
	if !strings.Contains(text, "<at") {
		return text
	}
	var builder strings.Builder
	last, dropped := 0, false
	for _, bounds := range atTagPattern.FindAllStringSubmatchIndex(text, -1) {
		token := text[bounds[0]:bounds[1]]
		if isMentionCodeSpan(token) {
			continue
		}
		match := atTagPattern.FindStringSubmatch(token)
		builder.WriteString(text[last:bounds[0]])
		last = bounds[1]
		content := strings.TrimSpace(match[3])
		if acceptable(content) {
			builder.WriteString(mentionMarkerFor(content))
			continue
		}
		name := strings.TrimSpace(firstNonEmpty(match[1], match[2]))
		if name == "" && content != "" && !atTagIDPattern.MatchString(content) {
			name = content // 标签里写的是昵称，不是 ID
		}
		if name != "" && byName != nil {
			if id, ok := byName(name); ok && acceptable(id) {
				builder.WriteString(mentionMarkerFor(id))
				continue
			}
		}
		if name != "" {
			builder.WriteString(name)
			continue
		}
		dropped = true
		if last < len(text) && text[last] == ' ' {
			last++
		}
	}
	builder.WriteString(text[last:])
	if dropped {
		return strings.TrimSpace(builder.String())
	}
	return builder.String()
}

// uniqueParticipantByName 按昵称反查账号。先认大小写完全一致的，没有再忽略大小写；
// 昵称撞了的不认，免得 @ 错人。
func uniqueParticipantByName(names map[string]string) func(string) (string, bool) {
	sameCase := make(map[string]string, len(names))
	folded := make(map[string]string, len(names))
	// 撞名的记成空账号。
	add := func(byName map[string]string, key, id string) {
		if prev, ok := byName[key]; ok && prev != id {
			id = ""
		}
		byName[key] = id
	}
	for id, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		add(sameCase, name, id)
		add(folded, strings.ToLower(name), id)
	}
	return func(name string) (string, bool) {
		name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@"))
		id, ok := sameCase[name]
		if !ok {
			id = folded[strings.ToLower(name)]
		}
		return id, id != ""
	}
}
