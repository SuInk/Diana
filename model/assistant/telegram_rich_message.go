package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// errTelegramRichRejected 表示 send(rich) 的整篇 Markdown 被 Telegram 明确拒收。
// 上层把报错交回模型改写重发，见 richRejectedRedo。
var errTelegramRichRejected = errors.New("telegram rejected the rich message")

// telegramRichMarkdownLimit 是 Bot API 对一条富消息正文的上限（Rich Message Limits）。
const telegramRichMarkdownLimit = 32768

// Only an explicit, rejected unsupported-method response is safe to retry via
// another method. A timeout or 5xx may have already delivered the rich message.
func telegramRichUnsupported(err error) bool {
	var apiErr *telegramAPIError
	if !errors.As(err, &apiErr) || (apiErr.Code != 400 && apiErr.Code != 404) {
		return false
	}
	description := strings.ToLower(strings.TrimSpace(apiErr.Description))
	return description == "not found" || description == "method not found" ||
		strings.Contains(description, "unknown method") ||
		strings.Contains(description, "method not available") ||
		strings.Contains(description, "rich messages are not supported")
}

// telegramRichParams 把 Markdown 原样交给 Telegram 服务端排版，本地不解析语法。
// send(rich) 的回复走富消息，只有普通消息也排得好又带链接的除外（见
// telegramRichPrefersPreview）；普通回复只在有表格、公式或分了几节时才走。
func telegramRichParams(enabled bool, msg OutgoingMessage, chatID string) map[string]any {
	if !enabled || msg.LiteralText {
		return nil
	}
	if !msg.telegramRichReply && !telegramRichNeeded(msg.Text) {
		return nil
	}
	if msg.telegramRichReply && telegramRichPrefersPreview(msg) {
		return nil
	}
	markdown := strings.TrimSpace(telegramRichMarkdown(msg))
	if markdown == "" || utf8.RuneCountInString(markdown) > telegramRichMarkdownLimit {
		return nil
	}
	if linked := telegramRichLinkBareURLs(markdown); utf8.RuneCountInString(linked) <= telegramRichMarkdownLimit {
		markdown = linked
	}
	// 关掉自动识别：开着时紧贴中文的网址会把后面的汉字一起吞进链接（12-17 miku 实测）。
	// 裸网址由上面自己换成链接。
	params := map[string]any{
		"chat_id":      chatID,
		"rich_message": map[string]any{"markdown": markdown, "skip_entity_detection": true},
	}
	if threadID := strings.TrimSpace(msg.MessageThreadID); threadID != "" {
		params["message_thread_id"] = threadID
	}
	if reply := telegramReplyParameters(msg.ReplyMessageID); reply != nil {
		params["reply_parameters"] = reply
	}
	return params
}

// telegramRichMarkdown 只换掉 Diana 自己的标记：提及换成 tg://user 链接，
// 显式换行标记换回换行。其余 Markdown 一字不动。
func telegramRichMarkdown(msg OutgoingMessage) string {
	text := telegramRichPlainBody(msg)
	text = telegramPrependMention(text, msg.MentionUserID)
	usable := func(id string) string {
		if username := msg.MentionUsernames[id]; username != "" && normalizeTelegramMentionUsername(username) == username {
			return "@" + username
		}
		if name := strings.TrimSpace(msg.MentionNames[id]); name != "" {
			return mentionDisplayText(name)
		}
		return ""
	}
	text = dropUnnamedMentions(text, func(id string) bool { return usable(id) != "" })
	text = spaceAfterTelegramMentions(text)
	return mentionMarkerPattern.ReplaceAllStringFunc(text, func(marker string) string {
		id := mentionMarkerPattern.FindStringSubmatch(marker)[1]
		return "[" + telegramRichEscapeLinkText(usable(id)) + "](tg://user?id=" + id + ")"
	})
}

func telegramRichEscapeLinkText(text string) string {
	var out strings.Builder
	for _, r := range text {
		if strings.ContainsRune(`\[]*_~|=$`+"`", r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

func (c *TelegramChannel) sendText(ctx context.Context, msg OutgoingMessage, chatID, text string) (map[string]any, error) {
	c.mu.RLock()
	enabled := c.cfg.RichMessages
	c.mu.RUnlock()
	if params := telegramRichParams(enabled, msg, chatID); params != nil {
		result, err := c.CallAPI(ctx, "sendRichMessage", params)
		if err == nil {
			return result, nil
		}
		if !telegramRichFallbackAllowed(msg, err) {
			var apiErr *telegramAPIError
			if msg.telegramRichReply && errors.As(err, &apiErr) && apiErr.Code == http.StatusBadRequest {
				return nil, fmt.Errorf("%w: %w", errTelegramRichRejected, err)
			}
			return nil, err
		}
		log.Printf("telegram: sendRichMessage rejected, sending as a plain message: chat_id=%s err=%v", chatID, err)
	}
	params, err := telegramTextParams(msg, chatID, text)
	if err != nil {
		return nil, err
	}
	return c.CallAPI(ctx, "sendMessage", params)
}

// 机器人所在环境不支持富消息时总能退回。模型点名要 rich 的回复被明确拒收就报错，
// 不悄悄换成排版全糊的普通消息；只是顺手升级成富消息的普通回复才退回原路。
func telegramRichFallbackAllowed(msg OutgoingMessage, err error) bool {
	if telegramRichUnsupported(err) {
		return true
	}
	var apiErr *telegramAPIError
	return !msg.telegramRichReply && errors.As(err, &apiErr) && apiErr.Code == http.StatusBadRequest
}

var telegramRichDetectParser = goldmark.New(goldmark.WithExtensions(extension.Table)).Parser()

// 普通回复里有表格、公式或两个以上小标题时，普通消息排不好，换成富消息。
// 含折叠引用的照旧走普通消息：Rich Markdown 没有这种写法。
func telegramRichNeeded(markdown string) bool {
	if strings.Contains(markdown, "<diana-") {
		return false
	}
	for _, line := range strings.Split(markdown, "\n") {
		if _, ok := matchTelegramExpandableQuotePrefix(line); ok {
			return false
		}
	}
	// 独立成行的 $$…$$ 会被改写成 ```math 块，行内公式换成占位符。
	if hasMathDelimiter(markdown) {
		extracted, maths, ok := extractReplyMath(markdown, true)
		if ok && len(maths) > 0 {
			return true
		}
		if ok {
			markdown = extracted
		}
	}
	headings := 0
	needed := false
	source := []byte(markdown)
	document := telegramRichDetectParser.Parse(text.NewReader(source))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *extast.Table:
			needed = true
		case *ast.FencedCodeBlock:
			needed = string(n.Language(source)) == "math"
		case *ast.Heading:
			headings++
		}
		if needed || headings >= 2 {
			needed = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return needed
}
