// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 知乎正文是一份受限的 HTML（编辑器只产出段落、标题、列表、引用、代码块、表格、
// 图片、公式和链接），这里按知乎的写法转成 Markdown，不追求通用 HTML 转换。

var zhihuMarkdownBlocks = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Ul: true, atom.Ol: true, atom.Blockquote: true, atom.Pre: true, atom.Figure: true, atom.Hr: true, atom.Table: true,
}

var zhihuMarkdownBreaks = regexp.MustCompile(`(?:[ \t]*\n){2,}[ \t]*`)

// zhihuMarkdown 把知乎正文 HTML 转成 Markdown 正文。
func zhihuMarkdown(raw string) string {
	return strings.TrimSpace(zhihuMarkdownBlocksOf(parseHTMLDocument(raw).Find("body")))
}

// zhihuMarkdownBlocksOf 渲染一组子节点：块级元素各自成段，夹在中间的行内内容合成一段。
func zhihuMarkdownBlocksOf(selection *goquery.Selection) string {
	var paragraphs []string
	var inline strings.Builder
	flush := func() {
		// 不少作者用连续的 <br><br> 分段，连续的硬换行按段落处理，不留只有空格的行。
		text := zhihuMarkdownBreaks.ReplaceAllString(inline.String(), "\n\n")
		if text = strings.TrimSpace(text); text != "" {
			paragraphs = append(paragraphs, text)
		}
		inline.Reset()
	}
	selection.Contents().Each(func(_ int, child *goquery.Selection) {
		node := child.Get(0)
		if node.Type == html.ElementNode && zhihuMarkdownBlocks[node.DataAtom] {
			flush()
			if block := strings.TrimSpace(zhihuMarkdownBlock(child)); block != "" {
				paragraphs = append(paragraphs, block)
			}
			return
		}
		inline.WriteString(zhihuMarkdownInline(child))
	})
	flush()
	return strings.Join(paragraphs, "\n\n")
}

func zhihuMarkdownBlock(selection *goquery.Selection) string {
	node := selection.Get(0)
	switch node.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level := int(node.Data[1] - '0')
		return strings.Repeat("#", level) + " " + zhihuMarkdownInlineOf(selection)
	case atom.Hr:
		return "---"
	case atom.Ul, atom.Ol:
		return zhihuMarkdownList(selection, node.DataAtom == atom.Ol)
	case atom.Blockquote:
		lines := strings.Split(zhihuMarkdownBlocksOf(selection), "\n")
		for i, line := range lines {
			// 行尾两个空格是 Markdown 的硬换行（来自 <br>），只有空行才省掉空格。
			if line == "" {
				lines[i] = ">"
			} else {
				lines[i] = "> " + line
			}
		}
		return strings.Join(lines, "\n")
	case atom.Pre:
		code := selection.Find("code")
		lang := ""
		for _, class := range strings.Fields(code.AttrOr("class", "")) {
			if after, ok := strings.CutPrefix(class, "language-"); ok {
				lang = after
			}
		}
		body := strings.TrimRight(selection.Text(), "\n")
		fence := "```"
		for strings.Contains(body, fence) {
			fence += "`"
		}
		return fence + lang + "\n" + body + "\n" + fence
	case atom.Figure:
		img := selection.Find("img").Not("noscript img").First()
		src := zhihuImageURL(img)
		if src == "" {
			return ""
		}
		caption := strings.TrimSpace(selection.Find("figcaption").Text())
		return fmt.Sprintf("![%s](%s)", zhihuMarkdownEscapeBracket(caption), src)
	case atom.Table:
		return zhihuMarkdownTable(selection)
	}
	// p、div 等容器：里面可能还套着块级元素（知乎的代码块外面包一层 div.highlight）。
	return zhihuMarkdownBlocksOf(selection)
}

func zhihuMarkdownList(selection *goquery.Selection, ordered bool) string {
	var items []string
	selection.ChildrenFiltered("li").Each(func(i int, li *goquery.Selection) {
		marker := "- "
		if ordered {
			marker = fmt.Sprintf("%d. ", i+1)
		}
		lines := strings.Split(zhihuMarkdownBlocksOf(li), "\n")
		indent := strings.Repeat(" ", len(marker))
		for j := range lines {
			if j == 0 {
				lines[j] = marker + lines[j]
			} else if lines[j] != "" {
				lines[j] = indent + lines[j]
			}
		}
		items = append(items, strings.Join(lines, "\n"))
	})
	return strings.Join(items, "\n")
}

func zhihuMarkdownTable(selection *goquery.Selection) string {
	var rows [][]string
	width := 0
	selection.Find("tr").Each(func(_ int, tr *goquery.Selection) {
		var cells []string
		tr.Children().Each(func(_ int, cell *goquery.Selection) {
			text := strings.ReplaceAll(zhihuMarkdownInlineOf(cell), "|", `\|`)
			cells = append(cells, strings.ReplaceAll(text, "\n", " "))
		})
		width = max(width, len(cells))
		rows = append(rows, cells)
	})
	if len(rows) == 0 {
		return ""
	}
	var out []string
	for i, cells := range rows {
		for len(cells) < width {
			cells = append(cells, "")
		}
		out = append(out, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 {
			out = append(out, "|"+strings.Repeat(" --- |", width))
		}
	}
	return strings.Join(out, "\n")
}

func zhihuMarkdownInlineOf(selection *goquery.Selection) string {
	var out strings.Builder
	selection.Contents().Each(func(_ int, child *goquery.Selection) {
		out.WriteString(zhihuMarkdownInline(child))
	})
	return strings.TrimSpace(out.String())
}

func zhihuMarkdownInline(selection *goquery.Selection) string {
	node := selection.Get(0)
	switch node.Type {
	case html.TextNode:
		// 源码里的换行只是排版，真正的换行是 <br>。
		return strings.ReplaceAll(node.Data, "\n", " ")
	case html.ElementNode:
	default:
		return ""
	}
	switch node.DataAtom {
	case atom.Script, atom.Style, atom.Noscript:
		return ""
	case atom.Br:
		return "  \n"
	case atom.Img:
		if selection.AttrOr("eeimg", "") != "" {
			if tex := strings.TrimSpace(selection.AttrOr("alt", "")); tex != "" {
				return "$" + tex + "$"
			}
			return ""
		}
		if src := zhihuImageURL(selection); src != "" {
			return fmt.Sprintf("![%s](%s)", zhihuMarkdownEscapeBracket(selection.AttrOr("alt", "")), src)
		}
		return ""
	}
	inner := zhihuMarkdownInlineOf(selection)
	if inner == "" {
		return ""
	}
	switch node.DataAtom {
	case atom.B, atom.Strong:
		return "**" + inner + "**"
	case atom.I, atom.Em:
		return "*" + inner + "*"
	case atom.Code:
		return "`" + selection.Text() + "`"
	case atom.Sup:
		// 知乎的参考文献角标是 <sup data-numero="1">[1]</sup>。
		return inner
	case atom.A:
		href := zhihuMarkdownLink(selection.AttrOr("href", ""))
		if href == "" || href == inner {
			return inner
		}
		return fmt.Sprintf("[%s](%s)", zhihuMarkdownEscapeBracket(inner), href)
	}
	return inner
}

// zhihuMarkdownLink 还原链接：站外链接被包成 link.zhihu.com/?target=原地址，
// 站内链接（@某人）常写成协议相对地址。
func zhihuMarkdownLink(href string) string {
	href = strings.TrimSpace(href)
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	parsed, err := url.Parse(href)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	if strings.EqualFold(parsed.Hostname(), "link.zhihu.com") {
		if target := parsed.Query().Get("target"); target != "" {
			return target
		}
	}
	return href
}

func zhihuMarkdownEscapeBracket(text string) string {
	return strings.NewReplacer("[", `\[`, "]", `\]`, "\n", " ").Replace(strings.TrimSpace(text))
}
