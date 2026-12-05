// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// parseHTMLDocument 用 HTML5 解析器解析整页或片段；片段会落在 <body> 里。
// 解析器容错，不会因为标签残缺失败；读字符串也不会出 I/O 错误，兜底给一份空文档。
func parseHTMLDocument(source string) *goquery.Document {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(source))
	if err != nil {
		return goquery.NewDocumentFromNode(&html.Node{Type: html.DocumentNode})
	}
	return doc
}

// htmlTextOptions 描述 HTML 转纯文本时各元素怎么处理。实体由解析器还原，
// <script>/<style> 的内容总是丢弃，<br> 总是换行。
type htmlTextOptions struct {
	// breakAfter 里的元素结束后补一个换行。
	breakAfter map[atom.Atom]bool
	// imageAlt 为 true 时 <img> 用 alt 文本代替（如微博表情 [哈哈]），否则丢弃。
	imageAlt bool
}

// htmlPlainText 把 HTML 片段还原成文本，不做空白整理，交给调用方按场景处理。
func htmlPlainText(source string, options htmlTextOptions) string {
	return htmlSelectionText(parseHTMLDocument(source).Find("body"), options)
}

func htmlSelectionText(selection *goquery.Selection, options htmlTextOptions) string {
	var out strings.Builder
	writeHTMLText(&out, selection, options)
	return out.String()
}

func writeHTMLText(out *strings.Builder, selection *goquery.Selection, options htmlTextOptions) {
	selection.Contents().Each(func(_ int, child *goquery.Selection) {
		node := child.Get(0)
		switch node.Type {
		case html.TextNode:
			out.WriteString(node.Data)
		case html.ElementNode:
			switch node.DataAtom {
			case atom.Script, atom.Style:
				return
			case atom.Br:
				out.WriteByte('\n')
				return
			case atom.Img:
				if options.imageAlt {
					out.WriteString(child.AttrOr("alt", ""))
				}
				return
			}
			writeHTMLText(out, child, options)
			if options.breakAfter[node.DataAtom] {
				out.WriteByte('\n')
			}
		}
	})
}

// trimHTMLTextLines 去掉每行首尾空白，再去掉整段首尾空白。
func trimHTMLTextLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
