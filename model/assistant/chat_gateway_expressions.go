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
)

type chatGatewayExpressions struct {
	sticker        string
	stickerBefore  bool
	reaction       string
	reactionTarget string
}

// extractChatGatewayExpressions 摘掉代码块外的 <sticker> 与 <react> 标签，返回剩下的
// 正文和第一处表情包、第一处贴表情。表情包写在任何正文之前就算「先甩图」。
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
		segments[i] = extractChatGatewayExpressionSegment(segments[i], &found, &sawText)
	}
	return strings.Join(segments, "```"), found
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
func applyChatGatewayExpressions(resp *agent.Response, offered []agent.FinalizeField) *agent.Response {
	if resp == nil {
		return nil
	}
	text, found := extractChatGatewayExpressions(resp.Text)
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
			rules = append(rules, "Use meme stickers the way a regular group member does: in casual chat, often react with one (laughing, shocked, speechless, aww, smug when praised, comforting someone), and when words add nothing a sticker alone can be the whole reply. Write <sticker>st_ID</sticker> with an ID from <sticker_catalog>, or <sticker>2-6 space-separated keywords</sticker> when none there fits (nothing is sent blind: you will be shown the matching stickers and what each actually shows, then pick one by ID); at most one per turn, and it never replaces an answer someone is waiting for. Put it first to send it before your text (your reaction to them), last to send it after (closing your own point). Leave it out of serious, technical or long explanatory answers, and never explain it.")
		}
	}
	platform := ""
	if r != nil {
		platform = r.currentPlatform(event)
	}
	if offersReactionFinalizeField(platform, event) {
		palette := "Telegram reaction emoji (👍❤️🔥🤣🤔😱🎉👏)."
		if IsOneBotPlatform(platform) {
			palette = "QQ face ID: " + oneBotReactionPalette
		}
		rules = append(rules, "React to a message by writing <react emoji=\"ID\"/> in your reply (add id=\"MSG_ID\" for an earlier message; default is the current one). Use a "+palette+" A reaction with no text is fine when you have nothing to add, but not when someone @-mentions you or asks you something.")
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
