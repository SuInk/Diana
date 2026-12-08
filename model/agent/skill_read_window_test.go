// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func bigSkillBody(sections, linesPerSection int) string {
	var b strings.Builder
	b.WriteString("# 数据工具\n")
	for s := 1; s <= sections; s++ {
		fmt.Fprintf(&b, "## 第%d节\n", s)
		b.WriteString("```bash\n# 这不是标题\n```\n")
		for i := 0; i < linesPerSection; i++ {
			fmt.Fprintf(&b, "第%d节 示例行 %d：调用 \"fetch_quote\" <code> & 参数\n", s, i)
		}
	}
	b.WriteString("## 尾声 MARKER_END\n")
	return b.String()
}

func skillReadFixture(t *testing.T, content string) *SkillsReadTool {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "api.md"), []byte("第一行\nAPI_REFERENCE_BODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "outside.md"), []byte("OUTSIDE_SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	return NewSkillTools([]SkillMetadata{{Name: "big", Description: "d", Path: path}}).Read
}

func runSkillRead(t *testing.T, tool *SkillsReadTool, budget int, input map[string]any) string {
	t.Helper()
	input["name"] = "big"
	out, err := tool.Run(WithToolOutputBudget(context.Background(), budget), input)
	if err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(out); n > budget {
		t.Fatalf("结果 %d 字超过上限 %d", n, budget)
	}
	return out
}

func TestReadSkillSmallReturnsWhole(t *testing.T) {
	tool := skillReadFixture(t, "# 小技能\n用法：直接调用。\n")
	out := runSkillRead(t, tool, 20000, map[string]any{})
	if !strings.Contains(out, "用法：直接调用。") || strings.Contains(out, "章节目录") || strings.Contains(out, "继续") {
		t.Fatalf("小文件应整份给出、不带目录：%s", out)
	}
}

func TestReadSkillLargeGivesFirstPageAndOutline(t *testing.T) {
	tool := skillReadFixture(t, bigSkillBody(30, 40))
	out := runSkillRead(t, tool, 8000, map[string]any{})
	if !strings.Contains(out, "章节目录") || !strings.Contains(out, "## 第30节") || !strings.Contains(out, "SKILL.md 第 1-") || !strings.Contains(out, "offset=") {
		t.Fatalf("应给第一页、章节目录和续读 offset：%s", out)
	}
	if outline, _, _ := strings.Cut(out, "SKILL.md 第"); strings.Contains(outline, "这不是标题") {
		t.Fatal("代码块里的注释不该进章节目录")
	}
	if !strings.Contains(out, "references/api.md") {
		t.Fatalf("从头读应列出附带文件：%s", out[:300])
	}
	// 实测模型第一次读常显式带 offset=1，也要给目录。
	if again := runSkillRead(t, tool, 8000, map[string]any{"offset": 1}); !strings.Contains(again, "章节目录") {
		t.Fatal("offset=1 也算从头读，应附章节目录")
	}
}

func TestReadSkillPagesCoverWholeFile(t *testing.T) {
	content := bigSkillBody(20, 30)
	tool := skillReadFixture(t, content)
	var got []string
	offset := 1
	for pages := 0; ; pages++ {
		if pages > 200 {
			t.Fatal("翻页停不下来")
		}
		out := runSkillRead(t, tool, 4000, map[string]any{"offset": offset})
		if offset > 1 && strings.Contains(out, "章节目录") {
			t.Fatal("往后翻页不再附目录")
		}
		_, page, _ := strings.Cut(out, "SKILL.md 第")
		_, body, _ := strings.Cut(page, "\n\n")
		got = append(got, body)
		marker := "用 offset="
		at := strings.Index(out, marker)
		if at < 0 {
			break
		}
		if _, err := fmt.Sscanf(out[at+len(marker):], "%d", &offset); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(got, "\n") != strings.TrimRight(content, "\n") {
		t.Fatal("逐页拼起来和原文不一致")
	}
}

func TestReadSkillQuery(t *testing.T) {
	tool := skillReadFixture(t, bigSkillBody(5, 10))
	out := runSkillRead(t, tool, 20000, map[string]any{"query": "marker_END"})
	if !strings.Contains(out, "共 1 处") || !strings.Contains(out, "## 尾声 MARKER_END") {
		t.Fatalf("应命中一处：%s", out)
	}
	out = runSkillRead(t, tool, 20000, map[string]any{"query": "第3节 示例行"})
	if !strings.Contains(out, "共 10 处") || !strings.Contains(out, "（## 第3节）") {
		t.Fatalf("多词搜索或章节不对：%s", out)
	}
	out = runSkillRead(t, tool, 20000, map[string]any{"query": "不存在的词"})
	if !strings.Contains(out, "没有") {
		t.Fatalf("没命中要说清楚：%s", out)
	}
	// 词凑不到同一行时退一步列含部分词的行，含得多的排前面。
	out = runSkillRead(t, tool, 20000, map[string]any{"query": "尾声 marker_end 不存在的词"})
	if !strings.Contains(out, "含其中部分词") || !strings.Contains(strings.SplitN(out, "\n\n", 3)[1], "MARKER_END") {
		t.Fatalf("应退一步列含部分词的行并把含得多的排前面：%s", out[:300])
	}
}

func TestReadSkillQueryCapsMatches(t *testing.T) {
	tool := skillReadFixture(t, bigSkillBody(10, 20))
	out := runSkillRead(t, tool, 20000, map[string]any{"query": "示例行"})
	if !strings.Contains(out, "共 200 处") || !strings.Contains(out, fmt.Sprintf("前 %d 处", skillSearchMaxMatches)) {
		t.Fatalf("命中太多应只列一部分：%s", out[:200])
	}
}

func TestReadSkillPathReadsBundledFilesOnly(t *testing.T) {
	tool := skillReadFixture(t, "# s\n")
	out := runSkillRead(t, tool, 20000, map[string]any{"path": "references/api.md", "offset": 2})
	if !strings.Contains(out, "API_REFERENCE_BODY") || strings.Contains(out, "第一行") {
		t.Fatalf("path + offset 不对：%s", out)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"name": "big", "path": "../outside.md"}); err == nil {
		t.Fatal("不能读到 skill 目录外面")
	}
	for _, missing := range []string{"references", "references/nope.md"} {
		_, err := tool.Run(context.Background(), map[string]any{"name": "big", "path": missing})
		if err == nil || !strings.Contains(err.Error(), "references/api.md") || strings.Contains(err.Error(), "find_files") {
			t.Fatalf("path=%s 应报错并列出附带文件：%v", missing, err)
		}
	}
}

func TestReadSkillBuiltinHasNoFiles(t *testing.T) {
	tool := NewSkillTools([]SkillMetadata{{Name: "big", Path: "builtin://x/SKILL.md", Content: "# 内置\n正文\n"}}).Read
	if out := runSkillRead(t, tool, 20000, map[string]any{}); !strings.Contains(out, "正文") {
		t.Fatalf("内置 skill 读正文：%s", out)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"name": "big", "path": "a.md"}); err == nil {
		t.Fatal("内置 skill 没有附带文件")
	}
}
