// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// 极简主聊天的最终回复是纯文本。以前表情包和贴表情只能靠专门调一次 send 的
// sticker/reaction 字段，模型很少为此多走一步，情绪就落到了正文 emoji 上。这里让纯文本
// 里直接写 <sticker>关键词</sticker> 和 <react emoji="ID"/>（参照 ChatLuna 的内联
// <emoji>/<sticker>），收尾时摘出来交给原有的 finalizeSticker / finalizeReaction，
// 不多一轮模型调用。
var (
	chatGatewayStickerTagPattern     = regexp.MustCompile(`(?is)<sticker\b[^>]*>(.*?)</sticker\s*>`)
	chatGatewayStickerOpenTailRegex  = regexp.MustCompile(`(?is)<sticker\b[^>]*>[^<]*$`)
	chatGatewayReactTagPattern       = regexp.MustCompile(`(?is)<react\b([^>]*?)/?>(?:\s*</react\s*>)?`)
	chatGatewayExpressionAttrPattern = regexp.MustCompile(`(?i)\b(emoji|id)\s*=\s*["']?([^"'\s/>]+)`)
	chatGatewayAnyTagPattern         = regexp.MustCompile(`<[^>]*>`)
	chatGatewayInlineCodePattern     = regexp.MustCompile("`[^`\n]*`")
	// 贴纸短 ID 的裸写法；只认本轮给模型看过的，边界在 bareStickerShortIDAt 里判。
	chatGatewayBareStickerIDPattern = regexp.MustCompile(`(?i)s_[0-9a-z]{5}`)
)

type chatGatewayExpressions struct {
	sticker        string
	stickerBefore  bool
	reaction       string
	reactionTarget string
}

// extractChatGatewayExpressions 摘掉代码块和行内代码以外的 <sticker> 与 <react> 标签，返回
// 剩下的正文和第一处表情包、第一处贴表情。表情包写在任何正文之前就算「先甩图」。
//
// 行内代码里的标签是在讲写法，不是要发：2026-12-11 线上一个 bot 向群友解释「回消息时写
// `<sticker>…</sticker>`」，标签被摘掉只剩一对空反引号，那张表情包还真发了出去。
func extractChatGatewayExpressions(text string) (string, chatGatewayExpressions) {
	var found chatGatewayExpressions
	if !strings.Contains(text, "<") {
		return text, found
	}
	segments := strings.Split(text, "```")
	sawText := false
	for i := range segments {
		if i%2 == 1 {
			sawText = sawText || strings.TrimSpace(segments[i]) != ""
			continue
		}
		segments[i] = outsideInlineCode(segments[i], &sawText, func(part string) string {
			return extractChatGatewayExpressionSegment(part, &found, &sawText)
		})
	}
	return strings.Join(segments, "```"), found
}

// outsideInlineCode 只对行内代码（同一行里成对的反引号，和 legacyLayoutTokens 一个口径）以外的
// 部分调用 fn；行内代码原样保留并算作正文。
func outsideInlineCode(segment string, sawText *bool, fn func(string) string) string {
	var builder strings.Builder
	last := 0
	for _, loc := range chatGatewayInlineCodePattern.FindAllStringIndex(segment, -1) {
		builder.WriteString(fn(segment[last:loc[0]]))
		builder.WriteString(segment[loc[0]:loc[1]])
		*sawText = *sawText || strings.TrimSpace(segment[loc[0]+1:loc[1]-1]) != ""
		last = loc[1]
	}
	if last == 0 {
		return fn(segment)
	}
	builder.WriteString(fn(segment[last:]))
	return builder.String()
}

func extractChatGatewayExpressionSegment(segment string, found *chatGatewayExpressions, sawText *bool) string {
	if !strings.Contains(segment, "<") {
		*sawText = *sawText || strings.TrimSpace(segment) != ""
		return segment
	}
	if loc := chatGatewayStickerTagPattern.FindStringSubmatchIndex(segment); loc != nil && found.sticker == "" {
		found.sticker = strings.TrimSpace(segment[loc[2]:loc[3]])
		found.stickerBefore = !*sawText && strings.TrimSpace(chatGatewayAnyTagPattern.ReplaceAllString(segment[:loc[0]], "")) == ""
	}
	segment = chatGatewayStickerTagPattern.ReplaceAllString(segment, "")
	for _, match := range chatGatewayReactTagPattern.FindAllStringSubmatch(segment, -1) {
		if found.reaction != "" {
			break
		}
		for _, attr := range chatGatewayExpressionAttrPattern.FindAllStringSubmatch(match[1], -1) {
			switch strings.ToLower(attr[1]) {
			case "emoji":
				found.reaction = strings.TrimSpace(attr[2])
			case "id":
				found.reactionTarget = strings.TrimSpace(attr[2])
			}
		}
		if found.reaction == "" {
			found.reactionTarget = ""
		}
	}
	segment = chatGatewayReactTagPattern.ReplaceAllString(segment, "")
	*sawText = *sawText || strings.TrimSpace(chatGatewayAnyTagPattern.ReplaceAllString(segment, "")) != ""
	return segment
}

// stripChatGatewayExpressionsForPreview 给流式预览用：模型还没写完的 <sticker> 也先藏起来。
func stripChatGatewayExpressionsForPreview(text string) string {
	text, _ = extractChatGatewayExpressions(text)
	return chatGatewayStickerOpenTailRegex.ReplaceAllString(text, "")
}

// applyChatGatewayExpressions 把正文里的内联标记转成收尾字段。send 已经填过的字段不覆盖；
// 这一轮没提供的字段（插件关了、平台不支持贴表情）只摘标签不投递。
//
// shownStickers 是这一轮给模型看过的贴纸短 ID。模型有时把短 ID 裸写在正文里、不套
// <sticker>（2026-12-08 线上一晚漏了 4 条，如「…场面一度失控哈哈st_1037a0c9」，还有整条
// 只有 ID 的）：看过的 ID 同样当表情包摘出，本轮已有表情包就只删不发。没看过的不碰，
// s_ 加 5 位字母数字可能就是正文。
func applyChatGatewayExpressions(resp *agent.Response, offered []agent.FinalizeField, shownStickers map[string]bool) *agent.Response {
	if resp == nil {
		return nil
	}
	text, found := extractChatGatewayExpressions(resp.Text)
	if found.sticker == "" {
		var bareID string
		var bareBefore bool
		text, bareID, bareBefore = extractBareStickerShortIDs(text, shownStickers)
		found.sticker, found.stickerBefore = bareID, bareBefore
	} else {
		text, _, _ = extractBareStickerShortIDs(text, shownStickers)
	}
	if text == resp.Text {
		return resp
	}
	merged := *resp
	merged.Text = text
	fields := make(map[string]string, len(resp.FinalizeFields)+3)
	for k, v := range resp.FinalizeFields {
		fields[k] = v
	}
	if found.sticker != "" && finalizeFieldOffered(offered, stickerFinalizeFieldName) && strings.TrimSpace(fields[stickerFinalizeFieldName]) == "" {
		fields[stickerFinalizeFieldName] = found.sticker
		fields[stickerOrderFieldName] = stickerOrderAfter
		if found.stickerBefore {
			fields[stickerOrderFieldName] = stickerOrderBefore
		}
	}
	if found.reaction != "" && finalizeFieldOffered(offered, reactionFinalizeFieldName) && strings.TrimSpace(fields[reactionFinalizeFieldName]) == "" {
		fields[reactionFinalizeFieldName] = found.reaction
		if found.reactionTarget != "" {
			fields[reactionTargetFinalizeFieldName] = found.reactionTarget
		}
	}
	if len(fields) > 0 {
		merged.FinalizeFields = fields
	}
	return &merged
}

// stripBareStickerShortIDs 是发送前的兜底：代码块外裸写的、本轮给模型看过的短 ID 删掉，
// 不管走的是极简主聊天还是完整 Agent 的 send。能当表情包发的在 applyChatGatewayExpressions 里已经摘过。
func stripBareStickerShortIDs(text string, shownStickers map[string]bool) string {
	text, _, _ = extractBareStickerShortIDs(text, shownStickers)
	return text
}

// extractBareStickerShortIDs 删掉代码块外裸写的、shownStickers 里有的短 ID，返回剩下的正文、
// 第一个 ID，以及它前面是否还没有正文（先甩图）。
func extractBareStickerShortIDs(text string, shownStickers map[string]bool) (string, string, bool) {
	if len(shownStickers) == 0 || !strings.Contains(strings.ToLower(text), stickerShortIDPrefix) {
		return text, "", false
	}
	var first string
	var firstBefore bool
	segments := strings.Split(text, "```")
	sawText := false
	for i := range segments {
		if i%2 == 1 {
			sawText = sawText || strings.TrimSpace(segments[i]) != ""
			continue
		}
		segment := segments[i]
		var builder strings.Builder
		last := 0
		for _, loc := range chatGatewayBareStickerIDPattern.FindAllStringIndex(segment, -1) {
			id := strings.ToLower(segment[loc[0]:loc[1]])
			if loc[0] < last || !shownStickers[id] || !bareStickerShortIDAt(segment, loc[0], loc[1]) {
				continue
			}
			before := segment[last:loc[0]]
			if first == "" {
				first = id
				firstBefore = !sawText && strings.TrimSpace(chatGatewayAnyTagPattern.ReplaceAllString(before, "")) == ""
			}
			// 两边的空格只留一个：「提示呗 s_… 好」删完是「提示呗 好」。
			last = loc[1]
			if last < len(segment) && segment[last] == ' ' {
				last++
			} else {
				before = strings.TrimSuffix(before, " ")
			}
			builder.WriteString(before)
		}
		if last > 0 {
			builder.WriteString(segment[last:])
			segment = builder.String()
			segments[i] = segment
		}
		sawText = sawText || strings.TrimSpace(chatGatewayAnyTagPattern.ReplaceAllString(segment, "")) != ""
	}
	return strings.Join(segments, "```"), first, firstBefore
}

// bareStickerShortIDAt 判断 segment[start:end] 是不是独立的短 ID：前后不能紧挨英文字母、
// 数字或下划线（is_k3f9a、s_k3f9ab 都不算），也不在网址、路径和行内代码里。
func bareStickerShortIDAt(segment string, start, end int) bool {
	if start > 0 {
		prev := segment[start-1]
		if isASCIIWordByte(prev) || strings.IndexByte("/.-=?&#%@:+~`\\", prev) >= 0 {
			return false
		}
	}
	if end < len(segment) {
		next := segment[end]
		if isASCIIWordByte(next) || next == '`' {
			return false
		}
	}
	tokenStart := strings.LastIndexAny(segment[:start], " \t\r\n") + 1
	token := strings.ToLower(segment[tokenStart:start])
	return !strings.Contains(token, "://") && !strings.HasPrefix(token, "www.")
}

func isASCIIWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func finalizeFieldOffered(fields []agent.FinalizeField, name string) bool {
	for _, field := range fields {
		if field.Name == name {
			return true
		}
	}
	return false
}

// chatGatewayExpressionRules 是写进主聊天 head 的内联标记说明，只随配置、平台和私聊/群聊变。
func (r *Runtime) chatGatewayExpressionRules(event MessageEvent) []string {
	var rules []string
	if r != nil {
		if _, _, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event); enabled {
			// 旧写法「rather than emoji…Skip it when nothing fits」偏劝退，又没有目录可挑：
			// 生产 2026-12-06 主回复 111 次只写了 1 次 <sticker>（12/02 前每天二三十张）。
			// 改成像群友一样主动用，并指向尾部的 <sticker_catalog>。
			rules = append(rules, "像普通群友一样用表情包：闲聊时常发一张来回应（笑、震惊、无语、可爱、被夸时得意、安慰人），文字没什么可补充时，一张表情包就可以是整条回复。写 <sticker>s_ID</sticker>，ID 取自 <sticker_catalog>；那里没有合适的就写 <sticker>2～6 个空格分隔的关键词</sticker>（不会盲发：会先给你看搜到的表情包和每张实际画的是什么，再按 ID 挑一张）。每轮最多一张，也不能代替别人在等的回答。放在最前面就先于文字发出（你对对方的反应），放在最后就在文字之后发出（给自己的话收尾）。严肃、技术或长篇解释的回答里不用，也不解释表情包。")
		}
	}
	platform := ""
	if r != nil {
		platform = r.currentPlatform(event)
	}
	if offersReactionFinalizeField(platform, event) {
		palette := "Telegram 回应表情（👍❤️🔥🤣🤔😱🎉👏）。"
		if IsOneBotPlatform(platform) {
			palette = "QQ 表情 ID：" + oneBotReactionPalette
		}
		rules = append(rules, "给消息贴表情回应：在回复里写 <react emoji=\"ID\"/>（回应更早的消息加 id=\"MSG_ID\"，默认是当前这条）。用"+palette+"没什么要补充时可以只贴表情不说话，但有人 @ 你或问你问题时不行。")
	}
	return rules
}

// colorEmojiPattern 只认彩色 emoji：图形区、国旗、带 FE0F 变体选择符的符号，以及连接用的
// ZWJ、肤色修饰。✓★♪ 这类不带 FE0F 的文字符号和颜文字不动。
var colorEmojiPattern = regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{1F1E6}-\x{1F1FF}\x{1F000}-\x{1F2FF}][\x{FE0F}\x{1F3FB}-\x{1F3FF}]?|[\x{2190}-\x{2BFF}\x{00A9}\x{00AE}\x{203C}\x{2049}\x{2122}\x{2139}0-9#*]?\x{FE0F}\x{20E3}?|\x{200D}`)

// stripColorEmoji 去掉彩色 emoji，顺带收掉因此留在行尾的空格。
func stripColorEmoji(text string) string {
	if text == "" || !colorEmojiPattern.MatchString(text) {
		return text
	}
	lines := strings.Split(colorEmojiPattern.ReplaceAllString(text, ""), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.Join(lines, "\n")
}
