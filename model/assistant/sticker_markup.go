// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"log/slog"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// 先认整段标签再找裸 ID。否则 <s_xxxxx></s_xxxxx> 会被挖成 <></s_xxxxx>。
// 普通 HTML 标签也作为整体跳过，属性里的短 ID 不参与选图。
const chatGatewayCodePattern = "(?s:```.*?(?:```|$)|~~~.*?(?:~~~|$))|`[^`\n]*`|"

// 先读元素外壳。标签属性和代码中的短 ID 不会再作为独立 token 被解析。
var stickerTokenPattern = regexp.MustCompile(chatGatewayCodePattern +
	`(?i)<(?:[/a-z](?:[^<>"'\n]|"[^"\n]*"|'[^'\n]*')*)?>` +
	`|</?(?:sticker\b|s_[a-z0-9]*\b|[a-z][a-z0-9_.:-]*\s+sticker\b)[^<>\n]*$|s_[0-9a-z]{5}`)

var stickerClosingTag = regexp.MustCompile(`(?i)^([^<>]*)</([a-z][a-z0-9_.:-]*)\s*>`)

// 只认独立的 sticker 属性，不能把 class、title 的值或 data-sticker 当成发送指令。
func stickerAttribute(open string) (name, value string, ok bool) {
	z := html.NewTokenizer(strings.NewReader(open))
	if kind := z.Next(); kind != html.StartTagToken && kind != html.SelfClosingTagToken {
		return "", "", false
	}
	tag := z.Token()
	for _, attr := range tag.Attr {
		if attr.Key == "sticker" {
			return tag.Data, strings.TrimSpace(attr.Val), true
		}
	}
	return "", "", false
}

// 非标准元素只恢复短 ID，交给调用方核对本轮见过的短 ID，不用正文做关键词搜索。
func stickerElementID(value string) string {
	if len(value) == stickerShortIDLen {
		value = stickerShortIDPrefix + value
	}
	id, _ := parseStickerShortID(value)
	return id
}

func readStickerElement(text, open string) (size int, query string, standard bool) {
	if !strings.HasSuffix(open, ">") {
		return len(open), "", false // 输出截在表情包标签中间。
	}
	tag := strings.ToLower(strings.TrimSpace(open[1 : len(open)-1]))
	name := strings.TrimSuffix(tag, "/")
	rest := text[len(open):]
	var body, close string
	var pairSize int
	if match := stickerClosingTag.FindStringSubmatch(rest); match != nil {
		body, close = strings.TrimSpace(match[1]), strings.ToLower(match[2])
		pairSize = len(open) + len(match[0])
	}
	switch {
	case tag == "sticker" && close == "sticker":
		return pairSize, body, true
	case name == "sticker" || strings.HasPrefix(tag, "sticker "):
		if close == "sticker" && !strings.HasSuffix(tag, "/") {
			return pairSize, "", false
		}
		if tag == "sticker" {
			// 只有开标签：丢弃本行残留的关键词，保留后续消息，不能凭半截内容发图。
			if end := strings.IndexAny(rest, "<\n"); end >= 0 {
				return len(open) + end, "", false
			}
			return len(text), "", false
		}
		return len(open), "", false
	case tag == "/sticker", strings.HasPrefix(tag, "/s_"):
		return len(open), "", false
	case strings.HasPrefix(name, "s_"), tag == "":
		if strings.HasPrefix(close, "s_") && body == "" {
			if close != name {
				return pairSize, "", false
			}
			return pairSize, name, false
		}
		if tag == "" {
			return 0, "", false
		}
		return len(open), name, false
	case strings.Contains(tag, "sticker"):
		if element, value, ok := stickerAttribute(open); ok {
			id := stickerElementID(value)
			if !strings.HasSuffix(tag, "/") {
				if close == element || close == "sticker" {
					if value == "" {
						id = stickerElementID(body)
					}
					return pairSize, id, false
				}
				if value == "" {
					// 预览时 ID 可能只到了一半。
					if end := strings.IndexAny(rest, "<\n"); end >= 0 {
						rest = rest[:end]
					}
					return len(open) + len(rest), "", false
				}
			}
			return len(open), id, false
		}
	}
	return 0, "", false
}

type stickerMarkup struct {
	query     string
	before    bool
	malformed bool
}

// parseStickerMarkup 只从标准标签读取搜索词。写歪的标签、裸 ID 只恢复本轮确实展示过的
// 短 ID，且不盖过标准标签。清理历史和出站文字时丢弃选图结果，绝不触发发送。
func parseStickerMarkup(text string, shown map[string]bool) (string, stickerMarkup) {
	return scanStickerMarkup(text, shown, false)
}

// 旧回复只清掉异常残片。原图的描述、消息号和历史检索的重复引用要原样保留。
func cleanStickerHistory(text string) string {
	clean, _ := scanStickerMarkup(text, nil, true)
	return clean
}

func scanStickerMarkup(text string, shown map[string]bool, history bool) (string, stickerMarkup) {
	text = stripRuntimeBlocks(text)
	var found stickerMarkup
	if !strings.Contains(text, "<") && (len(shown) == 0 || !strings.Contains(strings.ToLower(text), stickerShortIDPrefix)) {
		return text, found
	}
	var buf strings.Builder
	var sawText bool
	var explicit bool
	last, codeEnd, skipUntil := 0, 0, 0
	for _, loc := range stickerTokenPattern.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start < skipUntil {
			continue // 标签内部和闭标签已随整个元素消费。
		}
		raw := text[start:end]
		if isMentionCodeSpan(raw) {
			sawText = true
			codeEnd = end
			continue
		}
		var query string
		var standard bool
		if raw[0] == '<' {
			var size int
			size, query, standard = readStickerElement(text[start:], raw)
			skipUntil = start + size
			if history && (standard || raw == "<sticker/>" || strings.HasSuffix(raw, ">") &&
				(strings.HasPrefix(raw, "<sticker message_id=") || strings.HasPrefix(raw, "<sticker ref="))) {
				continue
			}
			if size == 0 {
				// 单独留在中文句尾的空壳也去掉。保留 SQL 的 a <> b、泛型 Foo<>。
				tail := strings.TrimSpace(text[end:])
				if raw != "<>" || (tail != "" && !strings.HasPrefix(tail, "</message>")) || start > 0 && isASCIIWordByte(text[start-1]) {
					continue
				}
			} else {
				end = start + size
			}
		} else {
			query = strings.ToLower(raw)
			if !shown[query] || !bareStickerShortIDAt(text[codeEnd:], start-codeEnd, end-codeEnd) {
				continue
			}
			if end < len(text) && text[end] == ' ' {
				end++
			} else if start > last && text[start-1] == ' ' {
				start--
			}
		}
		before := text[last:start]
		buf.WriteString(before)
		sawText = sawText || strings.TrimSpace(chatGatewayAnyTagPattern.ReplaceAllString(before, "")) != ""
		last = end
		if !standard {
			found.malformed = true
			if !shown[query] {
				continue
			}
		}
		// 首个标准标签（关键词或短 ID）优先，写歪的标签只作兜底。
		if query != "" && !explicit && (standard || found.query == "") {
			found.query, found.before, explicit = query, !sawText, standard
		}
	}
	if last == 0 {
		return text, found
	}
	buf.WriteString(text[last:])
	return buf.String(), found
}

func (m stickerMarkup) warnIfMalformed() {
	if m.malformed {
		slog.Warn("已清理回复中异常的表情包标记", "has_selection", m.query != "")
	}
}

func (r *Runtime) cleanOutgoingExpressions(event MessageEvent, text string) string {
	var shown map[string]bool
	if strings.Contains(strings.ToLower(text), stickerShortIDPrefix) {
		shown = stickerShortIDs(r.catalogStickerHashes(event))
	}
	clean, found := parseStickerMarkup(text, shown)
	found.warnIfMalformed()
	clean, _ = extractChatGatewayReactions(clean, found)
	return stripQuoteResidue(clean)
}
