// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// telegramRichLinkBareURLs 把富消息正文里直接写出来的网址换成 [网址](网址)。
//
// 富消息关掉了平台的自动识别（开着会把紧跟网址的汉字吞进链接），不补这一步，裸网址
// 就只是普通文字、点不了。识别规则与普通消息的 appendTelegramBareURLEntities 相同，
// 但那边只补紧贴汉字的，这里平台一个都不认，全部要补。代码、已有链接和图片不动。
func telegramRichLinkBareURLs(markdown string) string {
	matches := telegramBareURLPattern.FindAllStringSubmatchIndex(markdown, -1)
	if len(matches) == 0 {
		return markdown
	}
	plain := telegramRichPlainText([]byte(markdown))
	var out strings.Builder
	last := 0
	for _, bounds := range matches {
		start := bounds[0]
		if start < last || !plain[start] {
			continue
		}
		hasScheme := bounds[2] >= 0
		if !hasScheme && !telegramBareURLTLDs[strings.ToLower(markdown[bounds[4]:bounds[5]])] {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(markdown[:start])
		if start > 0 && before < utf8.RuneSelf && (isASCIIWordByte(byte(before)) || strings.ContainsRune(".-@/:", before)) {
			continue
		}
		end := telegramRichURLEnd(markdown, start, bounds[1])
		url := telegramRichUnescape(markdown[start:end])
		target := url
		if !hasScheme {
			target = "http://" + url
		}
		out.WriteString(markdown[last:start])
		out.WriteString("[" + telegramRichEscapeLinkText(url) + "](" + telegramRichEscapeLinkTarget(target) + ")")
		last = end
	}
	out.WriteString(markdown[last:])
	return out.String()
}

// telegramRichPlainText 标出源码里哪些字节是普通文字，即不在代码、链接、图片和 HTML 标签里。
func telegramRichPlainText(source []byte) []bool {
	plain := make([]bool, len(source))
	insideTag := 0
	document := telegramRichDetectParser.Parse(text.NewReader(source))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link, *ast.Image, *ast.AutoLink, *ast.CodeSpan:
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			tag := bytes.ToLower(n.Segments.Value(source))
			switch {
			case bytes.HasPrefix(tag, []byte("<a ")), bytes.HasPrefix(tag, []byte("<code")):
				insideTag++
			case insideTag > 0 && (bytes.HasPrefix(tag, []byte("</a")) || bytes.HasPrefix(tag, []byte("</code"))):
				insideTag--
			}
		case *ast.Text:
			if insideTag == 0 {
				for i := n.Segment.Start; i < n.Segment.Stop; i++ {
					plain[i] = true
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return plain
}

// telegramRichURLEnd 去掉被正则一起吞进来的 Markdown 标记和句末标点。
func telegramRichURLEnd(markdown string, start, end int) int {
	if cut := strings.IndexAny(markdown[start:end], "|<>`\""); cut >= 0 {
		end = start + cut
	}
	for {
		trimmed := telegramTrimURLEnd(markdown, start, end)
		url := markdown[start:trimmed]
		switch {
		case strings.HasSuffix(url, "*"), strings.HasSuffix(url, "~"), strings.HasSuffix(url, "\\"),
			strings.HasSuffix(url, "]") && strings.Count(url, "[") < strings.Count(url, "]"),
			strings.HasSuffix(url, "_") && strings.HasSuffix(markdown[:start], "_"):
			trimmed--
		case strings.HasSuffix(url, "==") && strings.HasSuffix(markdown[:start], "=="):
			trimmed -= 2
		}
		if trimmed == end {
			return end
		}
		end = trimmed
	}
}

// telegramRichUnescape 还原网址里的 Markdown 转义，如 a\_b → a_b。
func telegramRichUnescape(url string) string {
	var out strings.Builder
	for i := 0; i < len(url); i++ {
		if url[i] == '\\' && i+1 < len(url) && strings.IndexByte(`\[]()*_~|=$#.-!&`, url[i+1]) >= 0 {
			i++
		}
		out.WriteByte(url[i])
	}
	return out.String()
}

// 链接目标里的括号和反斜杠会提前截断或改写链接，换成等价的百分号编码。
var telegramRichEscapeLinkTarget = strings.NewReplacer("(", "%28", ")", "%29", `\`, "%5C").Replace

// telegramRichPlainBody 是富消息正文换成普通消息发时的原文：显式换行标记换回换行。
func telegramRichPlainBody(msg OutgoingMessage) string {
	return strings.TrimSpace(restoreExplicitReplyLines(strings.ReplaceAll(msg.Text, notificationSplitMarker, "\n")))
}

// telegramRichPrefersPreview 判断模型要求的富消息是否改用普通消息发。
//
// 链接预览卡片只有 sendMessage 有，sendRichMessage 没有这个参数。只含加粗、列表、
// 单个标题这类普通消息也排得好的内容，带了网页链接就走普通消息，把卡片留住；
// 有表格、公式、多个标题、图片、HTML，或超过普通消息长度的，仍走富消息。
func telegramRichPrefersPreview(msg OutgoingMessage) bool {
	body := telegramRichPlainBody(msg)
	if telegramRichNeeded(body) {
		return false
	}
	linked, unsupported := false, false
	document := telegramRichDetectParser.Parse(text.NewReader([]byte(telegramRichLinkBareURLs(body))))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link:
			target := strings.ToLower(string(n.Destination))
			linked = linked || strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
		case *ast.AutoLink:
			linked = linked || n.AutoLinkType == ast.AutoLinkURL
		case *ast.Image, *ast.RawHTML, *ast.HTMLBlock:
			unsupported = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	if !linked || unsupported {
		return false
	}
	rendered, _ := telegramRenderText(msg, body)
	return utf16Length(rendered) <= telegramTextLimit
}
