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

func TestQQOfficialMarkdownFormatsTablesAsNativeLists(t *testing.T) {
	t.Run("wide 3-column comparison table", func(t *testing.T) {
		raw := strings.Join([]string{
			"### 核心规格",
			"",
			"| 项目 | VIM3 | VIM3L |",
			"|---|---|---|",
			"| SoC | Amlogic A311D | Amlogic S905D3 |",
			"| CPU | 4×Cortex-A73 2.2GHz + 2×Cortex-A53 1.8GHz，共 6 核 | 4×Cortex-A55 1.9GHz |",
			"| 官方页面展示的重点 | NPU、双屏、双摄、M.2、机器人和数字标牌 | HTPC、CoreELEC/Kodi、Android 9.0、4K 播放 |",
		}, "\n")
		got, ok := qqOfficialMarkdownContent(raw)
		if !ok {
			t.Fatal("expected markdown content")
		}
		if strings.Contains(got, "```") || strings.Contains(got, "───") {
			t.Fatalf("QQ 表格不应塞进等宽代码块：%q", got)
		}
		want := strings.Join([]string{
			"### 核心规格",
			"",
			"- **SoC**",
			"    - VIM3：Amlogic A311D",
			"    - VIM3L：Amlogic S905D3",
			"- **CPU**",
			"    - VIM3：4×Cortex-A73 2.2GHz + 2×Cortex-A53 1.8GHz，共 6 核",
			"    - VIM3L：4×Cortex-A55 1.9GHz",
			"- **官方页面展示的重点**",
			"    - VIM3：NPU、双屏、双摄、M.2、机器人和数字标牌",
			"    - VIM3L：HTPC、CoreELEC/Kodi、Android 9.0、4K 播放",
		}, "\n")
		if got != want {
			t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
		}
	})

	t.Run("compact 3-column table stays single-line per row", func(t *testing.T) {
		raw := "| 型号 | 核数 | NPU |\n|---|---|---|\n| **VIM3** | 6核 | 5T |\n| VIM3L | 4核 | 1.2T |"
		got, ok := qqOfficialMarkdownContent(raw)
		if !ok {
			t.Fatal("expected markdown content")
		}
		want := "- **VIM3**：核数 6核 ｜ NPU 5T\n- **VIM3L**：核数 4核 ｜ NPU 1.2T"
		if got != want {
			t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
		}
	})

	t.Run("2-column table formats cleanly without duplicate bold", func(t *testing.T) {
		raw := "| 参数 | 说明 |\n|---|---|\n| **端口** | 8080 |\n| 协议 | [HTTPS](https://example.com) |"
		got, ok := qqOfficialMarkdownContent(raw)
		if !ok {
			t.Fatal("expected markdown content")
		}
		want := "- **端口**：8080\n- **协议**：[HTTPS](https://example.com)"
		if got != want {
			t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
		}
	})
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
