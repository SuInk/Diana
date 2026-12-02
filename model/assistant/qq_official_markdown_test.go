package assistant

import (
	"strings"
	"testing"
)

func TestQQMarkdownLineBreaks(t *testing.T) {
	cases := map[string]string{
		"第一行\n第二行":                       "第一行\n\n第二行",
		"说明\n- a\n- b\n  续行\n结尾":         "说明\n\n- a\n- b\n  续行\n\n结尾",
		"> 引一\n> 引二\n正文":                 "> 引一\n> 引二\n\n正文",
		"1. 一\n2. 二":                     "1. 一\n2. 二",
		"公式\n$$\na+b\n=c\n$$\n完":         "公式\n\n$$\na+b\n=c\n$$\n\n完",
		"已有空行\n\n不再加":                    "已有空行\n\n不再加",
		"多余空行\n\n\n\n收紧":                 "多余空行\n\n收紧",
		"上一段\n---\n下一段":                  "上一段\n\n---\n\n下一段",
		"~~~sh\necho a\necho b\n~~~\n结尾": "~~~sh\necho a\necho b\n~~~\n\n结尾",
	}
	for input, want := range cases {
		if got := qqMarkdownLineBreaks(input); got != want {
			t.Errorf("qqMarkdownLineBreaks(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestQQOfficialMarkdownContentLineBreaksAndLatex(t *testing.T) {
	got, ok := qqOfficialMarkdownContent("**结论**先行\n- 第一点\n- 第二点\n```go\nx := 1\ny := 2\n```\n完")
	want := "**结论**先行\n\n- 第一点\n- 第二点\n\n```go\nx := 1\ny := 2\n```\n\n完"
	if !ok || got != want {
		t.Fatalf("content = %q ok=%v, want %q", got, ok, want)
	}
	for _, text := range []string{"$$E=mc^2$$", "面积是 $\\pi r^2$"} {
		if _, ok := qqOfficialMarkdownContent(text); !ok {
			t.Fatalf("%q 是公式，应当走 Markdown", text)
		}
	}
	for _, text := range []string{"一杯 $5，两杯 $10", "就一句话"} {
		if _, ok := qqOfficialMarkdownContent(text); ok {
			t.Fatalf("%q 不是 Markdown，不该换消息类型", text)
		}
	}
}

func TestQQOfficialMarkdownPreservesNativeTables(t *testing.T) {
	raw := strings.Join([]string{
		"### 核心规格",
		"| 项目 | VIM3 | VIM3L |",
		"|---|---|---|",
		"| SoC | `A311D` | **S905D3** |",
		"| 文档 | [VIM3](https://www.khadas.com/vim3) | [VIM3L](https://www.khadas.com/vim3l) |",
		"结尾补充",
	}, "\n")
	got, ok := qqOfficialMarkdownContent(raw)
	if !ok {
		t.Fatal("expected markdown content")
	}
	if strings.Contains(got, "```") || strings.Contains(got, "───") {
		t.Fatalf("QQ 原生表格不应被改写成等宽代码块：%q", got)
	}
	want := strings.Join([]string{
		"### 核心规格",
		"",
		"| 项目 | VIM3 | VIM3L |",
		"|---|---|---|",
		"| SoC | A311D | **S905D3** |",
		"| 文档 | [VIM3](https://www.khadas.com/vim3) | [VIM3L](https://www.khadas.com/vim3l) |",
		"",
		"结尾补充",
	}, "\n")
	if got != want {
		t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
	}
}

func TestQQOfficialMarkdownPreservesCodeBackticksAndFixesCjkBold(t *testing.T) {
	raw := "推荐**「VIM3」**这款，选**VIM3（高配）**吧，行内 `cmd` 降级。\n```go\ns := `raw string`\n```"
	got, ok := qqOfficialMarkdownContent(raw)
	if !ok {
		t.Fatal("expected markdown content")
	}
	want := "推荐 **「VIM3」** 这款，选**VIM3（高配）** 吧，行内 cmd 降级。\n\n```go\ns := `raw string`\n```"
	if got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}
