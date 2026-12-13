package assistant

import (
	"bufio"
	"context"
	"errors"
	"html"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	goldhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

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

func telegramRichParams(enabled bool, msg OutgoingMessage, plain map[string]any) map[string]any {
	if enabled && !msg.LiteralText {
		if blocks, ok := telegramRichBlocks(msg.Text); ok && telegramRichNeeded(blocks) {
			params := map[string]any{
				"chat_id":      plain["chat_id"],
				"rich_message": map[string]any{"blocks": blocks, "skip_entity_detection": true},
			}
			for _, key := range []string{"message_thread_id", "reply_parameters"} {
				if value, ok := plain[key]; ok {
					params[key] = value
				}
			}
			return params
		}
	}
	return nil
}

func (c *TelegramChannel) sendTextWithRichFallback(ctx context.Context, msg OutgoingMessage, plain map[string]any) (map[string]any, error) {
	c.mu.RLock()
	enabled := c.cfg.RichMessages
	c.mu.RUnlock()
	if params := telegramRichParams(enabled, msg, plain); params != nil {
		result, err := c.CallAPI(ctx, "sendRichMessage", params)
		if err == nil || !telegramRichUnsupported(err) {
			return result, err
		}
	}
	return c.CallAPI(ctx, "sendMessage", plain)
}

// 开关只表示允许用富消息，真正换 sendRichMessage 的只有两种：带公式的（entities
// 路径排不了 LaTeX），和分了两节以上的长文（讲解、报告、教程）。其余回复照发
// sendMessage：列表是顶格的「•」「1.」文本，单个标题是加粗行，表格是等宽块。
//
// 12-09 主人嫌富消息的原生列表左边缩进一大截，要照群里另一个机器人（雨夹雪的小雪，
// mizorewww/pi-extension-telegram-agent）的做法：聊天、短回答一律普通消息，只有
// 写长文时才用富消息。以前带一个标题、列表或表格就整条换成富消息，群里一会儿是
// 普通气泡一会儿是富消息，不支持的客户端还会为一句话显示「不支持的消息」。
func telegramRichNeeded(blocks []any) bool {
	return telegramRichHeadings(blocks) >= 2 || telegramRichHasMath(blocks)
}

func telegramRichHeadings(blocks []any) int {
	count := 0
	for _, block := range blocks {
		entry, _ := block.(map[string]any)
		switch entry["type"] {
		case "heading":
			count++
		case "blockquote":
			nested, _ := entry["blocks"].([]any)
			count += telegramRichHeadings(nested)
		}
	}
	return count
}

// Typed blocks avoid Telegram's Markdown escaping rules; $…$ and $$…$$ formulas
// are extracted up front and sent as typed math nodes.
// Unsupported constructs use the established entities path, never disappear.
func telegramRichBlocks(markdown string) ([]any, bool) {
	if strings.Contains(markdown, "<diana-") || len(markdown) > 32768 {
		return nil, false
	}
	markdown, maths, ok := telegramRichExtractMath(markdown)
	if !ok {
		return nil, false
	}
	source := []byte(markdown)
	parser := goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify)).Parser()
	document := parser.Parse(text.NewReader(source))
	r := telegramRichBlockRenderer{source: source, maths: maths, valid: true}
	blocks := r.blocks(document, 0)
	return blocks, r.valid && len(blocks) > 0
}

type telegramRichBlockRenderer struct {
	source []byte
	maths  []telegramRichMath
	valid  bool
	count  int
}

func (r *telegramRichBlockRenderer) blocks(parent ast.Node, depth int) []any {
	if depth > 16 {
		r.valid = false
		return nil
	}
	var blocks []any
	for node := parent.FirstChild(); node != nil; node = node.NextSibling() {
		r.count++
		if r.count > 100 {
			r.valid = false
			return nil
		}
		var block map[string]any
		switch n := node.(type) {
		case *ast.Paragraph, *ast.TextBlock:
			if lines := node.Lines(); lines != nil {
				for i := 0; i < lines.Len(); i++ {
					seg := lines.At(i)
					if _, ok := matchTelegramExpandableQuotePrefix(string(seg.Value(r.source))); ok {
						r.valid = false
						return nil
					}
				}
			}
			block = map[string]any{"type": "paragraph", "text": r.inline(node)}
		case *ast.Heading:
			block = map[string]any{"type": "heading", "size": n.Level, "text": r.inline(node)}
		case *ast.FencedCodeBlock:
			body := r.restore(string(n.Lines().Value(r.source)))
			language := string(n.Language(r.source))
			if language == "math" {
				if expr := strings.TrimSpace(body); expr != "" {
					block = map[string]any{"type": "mathematical_expression", "expression": expr}
					break
				}
			}
			block = map[string]any{"type": "pre", "text": body}
			if language != "" {
				block["language"] = language
			}
		case *ast.CodeBlock:
			block = map[string]any{"type": "pre", "text": r.restore(string(n.Lines().Value(r.source)))}
		case *ast.Blockquote:
			block = map[string]any{"type": "blockquote", "blocks": r.blocks(node, depth+1)}
		case *ast.List:
			var items []any
			value := n.Start
			for item := n.FirstChild(); item != nil; item = item.NextSibling() {
				entry := map[string]any{"blocks": r.blocks(item, depth+1)}
				if n.IsOrdered() {
					entry["value"], entry["type"] = value, "1"
					value++
				}
				items = append(items, entry)
			}
			block = map[string]any{"type": "list", "items": items}
		case *extast.Table:
			if len(n.Alignments) > 20 {
				r.valid = false
				return nil
			}
			var rows []any
			for row := n.FirstChild(); row != nil; row = row.NextSibling() {
				var cells []any
				for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
					align := "left"
					if c, ok := cell.(*extast.TableCell); ok {
						if c.Alignment == extast.AlignCenter {
							align = "center"
						}
						if c.Alignment == extast.AlignRight {
							align = "right"
						}
					}
					entry := map[string]any{"text": r.inline(cell), "align": align, "valign": "top"}
					if row.Kind() == extast.KindTableHeader {
						entry["is_header"] = true
					}
					cells = append(cells, entry)
				}
				rows = append(rows, cells)
			}
			block = map[string]any{"type": "table", "cells": rows, "is_bordered": true, "is_compact": true}
		default:
			r.valid = false
			return nil
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func (r *telegramRichBlockRenderer) inline(parent ast.Node) []any {
	raw := make([]any, 0)
	appendString := func(s string) {
		if n := len(raw); n > 0 {
			if prev, ok := raw[n-1].(string); ok {
				raw[n-1] = prev + s
				return
			}
		}
		raw = append(raw, s)
	}
	for node := parent.FirstChild(); node != nil; node = node.NextSibling() {
		switch n := node.(type) {
		case *ast.Text:
			value := telegramRichInlineText(n.Value(r.source))
			// Check only visible prose: code and link destinations keep these
			// characters literally, without mention or spoiler semantics.
			if strings.Contains(value, "@") || strings.Contains(value, "||") {
				r.valid = false
				return nil
			}
			// Goldmark's linkifier needs a boundary before bare URLs. Let the
			// legacy Telegram path detect CJK-adjacent URLs rather than flattening them.
			if strings.Contains(value, "https://") || strings.Contains(value, "http://") {
				r.valid = false
				return nil
			}
			appendString(value)
			if n.SoftLineBreak() || n.HardLineBreak() {
				appendString("\n")
			}
		case *ast.String:
			if strings.Contains(string(n.Value), "@") || strings.Contains(string(n.Value), "||") {
				r.valid = false
				return nil
			}
			appendString(string(n.Value))
		case *ast.Emphasis:
			kind := "italic"
			if n.Level == 2 {
				kind = "bold"
			}
			raw = append(raw, map[string]any{"type": kind, "text": r.inline(node)})
		case *extast.Strikethrough:
			raw = append(raw, map[string]any{"type": "strikethrough", "text": r.inline(node)})
		case *ast.CodeSpan:
			var body strings.Builder
			for part := n.FirstChild(); part != nil; part = part.NextSibling() {
				if t, ok := part.(*ast.Text); ok {
					body.Write(t.Value(r.source))
				}
			}
			raw = append(raw, map[string]any{"type": "code", "text": r.restore(body.String())})
		case *ast.Link:
			url := r.restore(telegramRichInlineText(n.Destination))
			if normalizedHTTPURL(url) == "" {
				r.valid = false
				return nil
			}
			raw = append(raw, map[string]any{"type": "url", "url": url, "text": r.inline(node)})
		case *ast.AutoLink:
			url := string(n.URL(r.source))
			if normalizedHTTPURL(url) == "" {
				r.valid = false
				return nil
			}
			raw = append(raw, map[string]any{"type": "url", "url": url, "text": string(n.Label(r.source))})
		default:
			r.valid = false
			return nil
		}
	}
	// CommonMark 的左右侧定界规则不认中文标点：「**注意：**别这样」里未配对的 ** 会拆成
	// 相邻文本节点。先合并相邻纯文本并补成富文本节点；若仍有跨非文本节点残留的成对标记
	// （如 **[链接](url)：**），整条退回 entities 路径，绝不把星号原样发出去。
	out := make([]any, 0, len(raw))
	var literal strings.Builder
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			out = append(out, item)
			continue
		}
		if telegramRichLeakedDelimiters(s) {
			spans, plain := renderTelegramRichFallbackSpans(s)
			out = append(out, spans...)
			literal.WriteString(plain)
		} else {
			out = append(out, s)
			literal.WriteString(s)
		}
	}
	if telegramRichLeakedDelimiters(literal.String()) {
		r.valid = false
		return nil
	}
	return r.mathParts(out)
}

func (r *telegramRichBlockRenderer) restore(text string) string {
	return telegramRichRestoreMath(text, r.maths)
}

// mathParts 在强调配对都处理完以后，把正文里的公式占位符换成行内公式节点；
// 补救配对生成的加粗、斜体里也可能有公式，一并展开。
func (r *telegramRichBlockRenderer) mathParts(nodes []any) []any {
	if len(r.maths) == 0 {
		return nodes
	}
	out := make([]any, 0, len(nodes))
	for _, node := range nodes {
		switch v := node.(type) {
		case string:
			for _, part := range telegramSplitMath(v, r.maths) {
				if m, ok := part.(telegramRichMath); ok {
					part = map[string]any{"type": "mathematical_expression", "expression": m.expression}
				}
				out = append(out, part)
			}
		case map[string]any:
			if nested, ok := v["text"].([]any); ok && v["type"] != "code" {
				v["text"] = r.mathParts(nested)
			}
			out = append(out, v)
		default:
			out = append(out, node)
		}
	}
	return out
}

func renderTelegramRichFallbackSpans(text string) ([]any, string) {
	type spanMatch struct {
		openStart, openEnd   int
		closeStart, closeEnd int
		kind                 string
	}
	findEarliest := func(s string) (spanMatch, bool) {
		var best spanMatch
		found := false
		consider := func(cand spanMatch) {
			if !found || cand.openStart < best.openStart {
				best = cand
				found = true
			}
		}
		if m := tgBoldPattern.FindStringSubmatchIndex(s); m != nil {
			consider(spanMatch{m[0], m[2], m[3], m[1], "bold"})
		}
		if m := tgStrikePattern.FindStringSubmatchIndex(s); m != nil {
			consider(spanMatch{m[0], m[2], m[3], m[1], "strikethrough"})
		}
		if m := tgItalicStar.FindStringSubmatchIndex(s); m != nil {
			consider(spanMatch{m[4] - 1, m[4], m[5], m[5] + 1, "italic"})
		}
		if m := tgItalicUnderscore.FindStringSubmatchIndex(s); m != nil {
			consider(spanMatch{m[4] - 1, m[4], m[5], m[5] + 1, "italic"})
		}
		return best, found
	}

	var out []any
	var plain strings.Builder
	for len(text) > 0 {
		m, ok := findEarliest(text)
		if !ok {
			out = append(out, text)
			plain.WriteString(text)
			break
		}
		if m.openStart > 0 {
			prefix := text[:m.openStart]
			out = append(out, prefix)
			plain.WriteString(prefix)
		}
		innerNodes, innerPlain := renderTelegramRichFallbackSpans(text[m.openEnd:m.closeStart])
		out = append(out, map[string]any{"type": m.kind, "text": innerNodes})
		plain.WriteString(innerPlain)
		text = text[m.closeEnd:]
	}
	return out, plain.String()
}

func telegramRichLeakedDelimiters(text string) bool {
	return tgBoldPattern.MatchString(text) || tgStrikePattern.MatchString(text) ||
		tgItalicStar.MatchString(text) || tgItalicUnderscore.MatchString(text)
}

// Use Goldmark's escaping semantics, then remove only its HTML transport
// escaping. Escaped ampersands must not turn into a second entity decode.
func telegramRichInlineText(source []byte) string {
	var output strings.Builder
	writer := bufio.NewWriter(&output)
	goldhtml.DefaultWriter.Write(writer, source)
	_ = writer.Flush()
	return html.UnescapeString(output.String())
}
