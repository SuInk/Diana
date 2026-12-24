// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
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
	chatGatewayStickerOpenTailRegex = regexp.MustCompile(chatGatewayCodePattern + `(?is)<sticker\b[^>]*>[^<]*$`)
	// 模型偶尔把戳回工具写成 XML。只清掉伪调用，绝不从正文执行动作。
	chatGatewayPokeTagPattern        = regexp.MustCompile(chatGatewayCodePattern + `(?is)<social\s+[^<>]*\baction\s*=\s*["']?poke\b[^<>]*>(?:\s*</social\s*>)?|<poke\b[^<>]*>(?:\s*</poke\s*>)?`)
	chatGatewayReactTagPattern       = regexp.MustCompile(chatGatewayCodePattern + `(?is)<react(?:\s+[^<>]*?)?/?>(?:\s*</react\s*>)?|</react\s*>`)
	chatGatewayExpressionAttrPattern = regexp.MustCompile(`(?i)\b(emoji|id|message_id)\s*=\s*["']?([^"'\s/>]+)`)
	chatGatewayAnyTagPattern         = regexp.MustCompile(`<[^>]*>`)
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
	text, sticker := parseStickerMarkup(text, nil)
	return extractChatGatewayReactions(text, sticker)
}

func stripPokeToolMarkup(text string) string {
	return chatGatewayPokeTagPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		return ""
	})
}

func extractChatGatewayReactions(text string, sticker stickerMarkup) (string, chatGatewayExpressions) {
	found := chatGatewayExpressions{sticker: sticker.query, stickerBefore: sticker.before}
	if !strings.Contains(text, "<") {
		return text, found
	}
	text = stripPokeToolMarkup(text)
	text = chatGatewayReactTagPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		if found.reaction == "" {
			for _, attr := range chatGatewayExpressionAttrPattern.FindAllStringSubmatch(token, -1) {
				switch strings.ToLower(attr[1]) {
				case "emoji":
					found.reaction = strings.TrimSpace(attr[2])
				case "id", "message_id": // 历史里的标签和 react 工具都叫 message_id，模型有时照着写。
					found.reactionTarget = strings.TrimSpace(attr[2])
				}
			}
			if found.reaction == "" {
				found.reactionTarget = ""
			}
		}
		return ""
	})
	return text, found
}

// stripChatGatewayExpressionsForPreview 给流式预览用：模型还没写完的 <sticker> 也先藏起来。
func stripChatGatewayExpressionsForPreview(text string) string {
	text = chatGatewayStickerOpenTailRegex.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		return ""
	})
	text, _ = extractChatGatewayExpressions(text)
	return stripQuoteResidue(text)
}

// 工具调用前的进度消息和定稿共用同一轮的能力与见过的贴纸。先取出动作，
// 再解析气泡和引用；否则 <react .../> 会挡住开头的引用或静默标记。
type chatGatewayReplyParser struct {
	offered  []agent.FinalizeField
	stickers *dianaStickerTool
}

func (p chatGatewayReplyParser) parse(resp *agent.Response, midTurn bool) (*agent.Response, error) {
	var shown map[string]bool
	lower := strings.ToLower(resp.Text)
	if p.stickers != nil && (strings.Contains(lower, stickerShortIDPrefix) || strings.Contains(lower, "sticker")) {
		shown = stickerShortIDs(p.stickers.shownStickerHashes())
	}
	parsed := applyChatGatewayExpressions(resp, p.offered, shown)
	// 进度消息没有定稿时的关键词选图步骤，只接受模型见过的短 ID。
	// 显式 send 的贴纸字段已有自己的投递规则，原样保留。
	if midTurn && resp.FinalizeFields[stickerFinalizeFieldName] == "" {
		if id := parsed.FinalizeFields[stickerFinalizeFieldName]; id != "" && !shown[strings.ToLower(id)] {
			delete(parsed.FinalizeFields, stickerFinalizeFieldName)
			delete(parsed.FinalizeFields, stickerOrderFieldName)
		}
	}
	// 分条之前清掉写成标签的参数，那时开闭标签还成对。
	if clean := agent.StripInternalMarkup(parsed.Text); clean != parsed.Text {
		copied := *parsed
		copied.Text = clean
		parsed = &copied
	}
	if isChatGatewayTruncatedMarkupOnly(parsed.Text) {
		return nil, fmt.Errorf("chat gateway model returned truncated markup: %q", strings.TrimSpace(parsed.Text))
	}
	// send(rich) 是整篇 Markdown，空行是段落不是分条，原样交给 Telegram 排版。
	if resp.FinalizeFields["rich"] != "" {
		parsed.Text = strings.TrimSpace(parsed.Text)
		return parsed, nil
	}
	parsed.Text = chatGatewayNormalizeReply(parsed.Text)
	return parsed, nil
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
	text, sticker := parseStickerMarkup(resp.Text, shownStickers)
	sticker.warnIfMalformed()
	text, found := extractChatGatewayReactions(text, sticker)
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
			// 改成像群友一样主动用。
			// 不再列常驻目录：固定的二十几张让模型总挑那几张，生产 12-07～14 按 ID 发出的
			// 617 张里六成是这周同群发过的。只写关键词，每次按这句的语气从全库里搜。
			// 什么时候发、发多勤是说话习惯，在 SOUL.md 里（movedPersonaHabits）；这里只讲写法。
			rules = append(rules, "发表情包写 <sticker>2～6 个空格分隔的关键词</sticker>（情绪、动作、场景），按关键词从图库里配一张，没有对得上的就不发。每轮最多一张。放在最前面就先于文字发出（你对对方的反应），放在最后就在文字之后发出（给自己的话收尾）。")
		}
	}
	platform := ""
	if r != nil {
		platform = r.currentPlatform(event)
	}
	if offersReactionFinalizeField(platform, event) {
		value, palette := "ID", "Telegram 回应表情（👍❤️🔥🤣🤔😱🎉👏）。"
		if IsOneBotPlatform(platform) {
			value, palette = "ID 或 emoji", "QQ 表情 ID 或任意单个 emoji，常用："+oneBotReactionPalette
		}
		rules = append(rules, "给消息贴表情回应：在回复里写 <react emoji=\""+value+"\"/>（回应更早的消息加 id=\"MSG_ID\"，默认是当前这条）。用"+palette+"没什么要补充时可以只贴表情不说话，但有人 @ 你或问你问题时不行。")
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
