// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"crypto/sha256"
	"strconv"
	"strings"
)

// chatHistoryQuoteLimit 是行尾引用片段的字数。被引用的那条多半也在同一段记录里，
// 要全文时按行首 <quote id> 用 ids 读，这里只留够认出是哪句话的长度。
const chatHistoryQuoteLimit = 120

// chatHistoryLines 把一页条目渲染成 messages 文本，一条一行（正文自带的换行照留）。
// 同一张表情包在一页里只写一次描述，之后写 <sticker ref=…/>，见 chatHistoryStickers。
func chatHistoryLines(items []dianaChatHistoryItem, result dianaChatHistoryResult) string {
	lines := make([]string, 0, len(items))
	stickers := chatHistoryStickers{}
	for _, item := range items {
		item.ImageDescriptions = stickers.dedupe(item.ImageDescriptions)
		item.QuotedImageDescriptions = stickers.dedupe(item.QuotedImageDescriptions)
		lines = append(lines, chatHistoryLine(item, result))
	}
	return strings.Join(lines, "\n")
}

// chatHistoryStickers 记下这一页已经写过描述的表情包。群里来回刷的就那几十张：生产
// 2026-12-12 一群近一千六百条里表情包出现 402 次、只有 99 张不同的，每次都搬一遍两三百
// 字的描述，占了取回内容的三分之一。第一次出现写 <sticker ref=k3f9a>描述</sticker>，
// 再出现只写 <sticker ref=k3f9a/>。ref 由描述算出，跨页不变：codemode 把几页拼起来时，
// 同一张在每页第一次出现各带一次描述，ref 对得上。
type chatHistoryStickers map[string]bool

func (seen chatHistoryStickers) dedupe(descriptions []string) []string {
	if len(descriptions) == 0 {
		return descriptions
	}
	out := make([]string, len(descriptions))
	for index, description := range descriptions {
		out[index] = description
		inner, ok := strings.CutPrefix(description, "<sticker>")
		if !ok {
			continue
		}
		if inner, ok = strings.CutSuffix(inner, "</sticker>"); !ok || strings.TrimSpace(inner) == "" {
			continue
		}
		ref := shortBase36Hash(sha256.Sum256([]byte(inner)))
		if seen[ref] {
			out[index] = "<sticker ref=" + ref + "/>"
			continue
		}
		seen[ref] = true
		out[index] = "<sticker ref=" + ref + ">" + inner + "</sticker>"
	}
	return out
}

// chatHistoryLine 用主上下文的写法渲染一条历史：
//
//	[12-12 04:19:43 #11] 昵称（ID）[you]: 正文 ↪ 被引用者（ID）: 引用片段
//
// 本群的消息不标群号；跨群、跨私聊、主人名下别的机器人那边的消息在时间后面标出来源。
// 昵称、正文和引用都是发言者能控制的文字，和主上下文一样先中和身份标记，免得正文里
// 手写一行「[…] 某人（ID）[主人]: …」冒充别人。
func chatHistoryLine(item dianaChatHistoryItem, result dianaChatHistoryResult) string {
	var b strings.Builder
	b.WriteString(chatHistoryLinePrefix(item))
	if item.BotProfileID != "" {
		b.WriteString("[机器人 " + item.BotProfileID)
		if item.BotPlatform != "" {
			b.WriteString(" " + item.BotPlatform)
		}
		b.WriteString("] ")
	}
	if item.GroupID != "" && (result.Scope == chatHistoryScopeAll || item.GroupID != firstNonEmpty(result.GroupID, result.currentGroupID)) {
		b.WriteString("[群 " + item.GroupID + "] ")
	}
	if item.PrivateChatUserID != "" {
		b.WriteString("[私聊 " + item.PrivateChatUserID + "] ")
	}
	b.WriteString(formatPromptIdentity(item.Sender, item.SenderUserID))
	if item.SenderRole == "bot" {
		b.WriteString(historySenderTagBot)
	}
	b.WriteString(": ")
	b.WriteString(chatHistoryLineBody(item))
	if quote := chatHistoryLineQuote(item); quote != "" {
		b.WriteString(" ↪ " + quote)
	}
	return b.String()
}

// chatHistoryLinePrefix 是「[12-12 04:19:43 #11] 」。年份在结果的 window 和
// page_window 里，逐行再写一遍不值。
func chatHistoryLinePrefix(item dianaChatHistoryItem) string {
	var parts []string
	if local := item.LocalTime; len(local) >= len("2006-01-02 15:04:05") {
		parts = append(parts, local[len("2006-"):len("2006-01-02 15:04:05")])
	}
	if id := strings.TrimSpace(item.MessageID); id != "" {
		parts = append(parts, "#"+id)
	}
	if len(parts) == 0 {
		return ""
	}
	return "[" + strings.Join(parts, " ") + "] "
}

// chatHistoryLineBody 是正文加媒体。图片给已缓存的描述，没描述的写占位和张数；
// 文件写平台给的文件名。什么都没有时也写一句，让这条仍占一行、编号还在。
func chatHistoryLineBody(item dianaChatHistoryItem) string {
	parts := make([]string, 0, 3)
	text := neutralizeIdentityMarkers(strings.TrimSpace(item.Text))
	if len(item.FileNames) > 0 {
		text = strings.TrimSpace(stripMediaPlaceholders(text, mediaTagFile))
	}
	if text != "" {
		parts = append(parts, text)
	}
	switch {
	case len(item.ImageDescriptions) > 0:
		parts = append(parts, item.ImageDescriptions...)
	case item.ImageCount > 0:
		parts = append(parts, chatHistoryCountLabel("图片", item.ImageCount))
	}
	if item.VideoCount > 0 && !strings.Contains(text, "[视频]") && !strings.Contains(text, "<video") {
		parts = append(parts, chatHistoryCountLabel("视频", item.VideoCount))
	}
	if len(item.FileNames) > 0 {
		parts = append(parts, mediaFileTag(neutralizeIdentityMarkers(strings.Join(item.FileNames, "、"))))
	}
	if len(parts) == 0 {
		return "（无文字内容）"
	}
	return strings.Join(parts, " ")
}

func chatHistoryLineQuote(item dianaChatHistoryItem) string {
	if item.QuotedMessageID == "" && item.QuotedText == "" && item.QuotedImageCount == 0 {
		return ""
	}
	body := truncateRunesMiddle(neutralizeIdentityMarkers(item.QuotedText), chatHistoryQuoteLimit)
	media := ""
	switch {
	case len(item.QuotedImageDescriptions) > 0:
		media = strings.Join(item.QuotedImageDescriptions, " ")
	case item.QuotedImageCount > 0:
		media = chatHistoryCountLabel("图片", item.QuotedImageCount)
	}
	body = strings.TrimSpace(body + " " + media)
	if body == "" {
		body = "（无文字内容）"
	}
	sender := formatPromptIdentity(item.QuotedSender, item.QuotedSenderUserID)
	if item.QuotedSenderRole == "bot" {
		sender += historySenderTagBot
	}
	return sender + ": " + body
}

func chatHistoryCountLabel(kind string, count int) string {
	if count <= 1 {
		return "[" + kind + "]"
	}
	return "[" + kind + "×" + strconv.Itoa(count) + "]"
}
