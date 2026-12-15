// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
)

// 升级兼容：2026-12-16 起入库、内部中间格式和给模型看的 @ 与引用统一成 chatluna
// 写法 <at name='昵称'>ID</at>、<quote id='ID'/>。在这之前入库的消息里是
// <diana-at id="ID"/>、<diana-quote id="ID"/>（生产库 30 天里约 2.8 万条群消息以
// 旧引用标记开头）。不回填改写历史：消息表、全文索引和向量索引都按原文建过，改原文
// 要连带重建；读取时把旧写法换成新写法即可。按 AGENTS.md 保留到 2027-06-16，
// 届时连同 replyMarkerTokenPattern、storage 全文索引和前端 message-display.ts 里
// 认旧写法的分支一起删掉。

// legacyChatMarkerPattern 匹配入库的旧 @ 和引用标记，代码段里的照字面保留。
// @ 的 id 和 mentionMarkerPattern 一样收紧：占位符、编出来的 id 不升级，留给
// dropUnusableDianaMentions 当残骸丢掉，免得变成认不出的 <at> 原样发出去。
var legacyChatMarkerPattern = regexp.MustCompile(mentionCodeSpanAlternation + `<diana-(at) id="([A-Za-z0-9_-]{1,64})"/>|<diana-(quote) id="([^"\n]{1,200})"/>`)

// upgradeLegacyChatMarkers 把旧写法 <diana-at id/>、<diana-quote id/> 换成
// <at>ID</at>、<quote id='ID'/>。
func upgradeLegacyChatMarkers(text string) string {
	if !strings.Contains(text, "<diana-") {
		return text
	}
	return legacyChatMarkerPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		match := legacyChatMarkerPattern.FindStringSubmatch(token)
		if match[1] == "at" {
			return mentionMarkerFor(match[2])
		}
		return replyMarkerFor(match[4])
	})
}
