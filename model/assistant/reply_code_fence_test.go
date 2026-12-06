// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 这是这一整个文件存在的理由：围栏以前会被分条按行切开，接收端只看到半个围栏。
func TestSplitChatReplyKeepsCodeFenceWhole(t *testing.T) {
	reply := "看这段：\n```python\nprint(hello)\nreturn 1\n```\n就这样"
	parts := splitChatReply(reply, chatSplitLimits{})

	var fenced string
	for _, part := range parts {
		if strings.Contains(part, "```") {
			if fenced != "" {
				t.Fatalf("围栏被切进了多条消息：%#v", parts)
			}
			fenced = part
		}
	}
	if fenced == "" {
		t.Fatalf("围栏丢了：%#v", parts)
	}
	if strings.Count(fenced, "```") != 2 {
		t.Fatalf("围栏没有成对出现：%q", fenced)
	}
	if !strings.Contains(fenced, "print(hello)") || !strings.Contains(fenced, "return 1") {
		t.Fatalf("代码内容不完整：%q", fenced)
	}
}

// 围栏保住之后还要能被 Telegram 渲染成代码块，否则只是换个地方漏标记。
func TestSplitChatReplyCodeFenceRendersAsPre(t *testing.T) {
	parts := splitChatReply("看这段："+notificationLineMarker+"```go"+notificationLineMarker+"name := *ptr"+notificationLineMarker+"```"+notificationLineMarker+"就这样", chatSplitLimits{})
	for _, part := range parts {
		if !strings.Contains(part, "```") {
			continue
		}
		text, entities := renderTelegramOutgoingText(part, nil, nil)
		if strings.Contains(text, "`") {
			t.Fatalf("反引号漏进正文：%q", text)
		}
		if _, ok := findEntity(entities, "pre"); !ok {
			t.Fatalf("没有渲染成代码块：%#v", entities)
		}
		return
	}
	t.Fatalf("没找到围栏：%#v", parts)
}

// 代码块里的空行是排版的一部分，不能被 collapseBlankLines 抹掉。
func TestSplitChatReplyKeepsBlankLinesInsideFence(t *testing.T) {
	parts := splitChatReply("```go"+notificationLineMarker+"func a() {}"+notificationLineMarker+notificationLineMarker+"func b() {}"+notificationLineMarker+"```", chatSplitLimits{})
	if len(parts) != 1 || !strings.Contains(parts[0], "}\n\nfunc b") {
		t.Fatalf("代码块里的空行被抹掉了：%#v", parts)
	}
}

func TestPlainTextPlatformCollapsesMarkdownParagraphSpacing(t *testing.T) {
	reply := "第一段" + notificationLineMarker + notificationLineMarker + "第二段"
	oneBot := splitEventChatReply(reply, BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(false)}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	// 关掉换行分条时，纯文本气泡里空行会被收拢成单换行，不拆成两条气泡。
	if len(oneBot) != 1 || oneBot[0] != "第一段\n第二段" {
		t.Fatalf("OneBot blank paragraph = %#v", oneBot)
	}
	telegram := splitEventChatReply(reply, BotConfig{Platform: PlatformTelegram, ReplyLineSplitEnabled: boolPointer(false)}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	if len(telegram) != 1 || telegram[0] != "第一段\n\n第二段" {
		t.Fatalf("Telegram Markdown paragraph = %#v", telegram)
	}
}

func TestPlainTextBlankLineCollapseDoesNotChangeCode(t *testing.T) {
	reply := "说明" + notificationLineMarker + notificationLineMarker + "```go" + notificationLineMarker + "func a() {}" + notificationLineMarker + notificationLineMarker + "func b() {}" + notificationLineMarker + "```"
	parts := splitEventChatReply(reply, BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(false)}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	if len(parts) != 1 || strings.Contains(parts[0], "说明\n\n```") || !strings.Contains(parts[0], "}\n\nfunc b") {
		t.Fatalf("plain-text code layout = %#v", parts)
	}
}

func TestTelegramProtectedCodeBudgetUsesOutgoingRenderer(t *testing.T) {
	r := &Runtime{}
	cfg := BotConfig{Platform: PlatformTelegram, MarkdownToPlain: boolPointer(false)}
	event := MessageEvent{Platform: PlatformTelegram, replyDeliveryMode: replyDeliverySingle}
	block := "```c#\n" + strings.Repeat("x", 2046) + "\n```"
	part := block + "\n" + block
	if issue := r.replyPartLimitIssue(cfg, event, block); issue != "" {
		t.Fatalf("单个代码块应当放得下：%s", issue)
	}
	if err := r.protectedReplyPartError(cfg, event, part); err == nil {
		t.Fatal("两块代码的实际渲染长度超限，不能继续尝试压缩周围正文")
	}
	parts, changed := r.splitProtectedCodeParts(cfg, event, []string{part})
	if !changed || len(parts) < 2 {
		t.Fatalf("代码块未拆分：changed=%v parts=%d", changed, len(parts))
	}
	for i, piece := range parts {
		if issue := r.replyPartLimitIssue(cfg, event, piece); issue != "" {
			t.Fatalf("第 %d 条仍超限：%s", i+1, issue)
		}
	}
}

// 超长代码块必须拆成几个各自完整的围栏，而不是硬切出半个。
func TestSplitFencedBlockSealsEveryPiece(t *testing.T) {
	body := strings.Repeat("line of code here\n", 40)
	pieces := splitFencedBlock("```go\n"+strings.TrimRight(body, "\n")+"\n```", 200)
	if len(pieces) < 2 {
		t.Fatalf("没有拆开：%d 段", len(pieces))
	}
	for index, piece := range pieces {
		if strings.Count(piece, "```") != 2 {
			t.Fatalf("第 %d 段围栏不成对：%q", index, piece)
		}
		if !strings.HasPrefix(piece, "```go") {
			t.Fatalf("第 %d 段没带上语言：%q", index, piece)
		}
	}
}

// 模型被截断时围栏可能没闭合，不能因此把后面的正文全吞进代码块。
func TestMaskFencedCodeBlocksClosesUnterminatedFence(t *testing.T) {
	masked, blocks := maskFencedCodeBlocks("说明\n```go\nfunc a() {}")
	if len(blocks) != 1 {
		t.Fatalf("围栏数 = %d", len(blocks))
	}
	if strings.Count(blocks[0], "```") != 2 {
		t.Fatalf("没有补上收尾：%q", blocks[0])
	}
	if strings.Contains(masked, "```") {
		t.Fatalf("占位没换干净：%q", masked)
	}
}

// 没有围栏的普通消息必须原样通过，避免给绝大多数消息引入无谓的差异。
func TestMaskFencedCodeBlocksLeavesPlainTextAlone(t *testing.T) {
	source := "今天天气不错\n出去走走吧"
	masked, blocks := maskFencedCodeBlocks(source)
	if masked != source || blocks != nil {
		t.Fatalf("纯文本被改动了：%q %#v", masked, blocks)
	}
}

// 纯文本平台在 normalizeReply 阶段就把围栏删掉了，这一层应当什么都不做。
// 11-19 QQ 群（OneBot，纯文本）一条带 ```svg 的回复按行拆成了 57 条：降级把围栏删在了
// 分条之前。现在围栏留到分条以后，发出前才去掉；块里的 * # - 也不当 Markdown 处理。
func TestPlainTextDowngradeKeepsCodeBlockInOneMessage(t *testing.T) {
	code := "<svg viewBox=\"0 0 10 10\">\n  <defs>\n    <path id=\"a\" d=\"M0 0\"/>\n  </defs>\n  # not a heading\n  - not a bullet **x**\n</svg>"
	reply := "存成 .svg 用浏览器打开：\n\n```svg\n" + code + "\n```"
	inputs := map[string]string{
		"newlines":    reply,
		"explicit_br": strings.ReplaceAll(reply, "\n", notificationLineMarker),
	}
	for name, input := range inputs {
		for _, lineSplit := range []bool{false, true} {
			parts := splitChatReply(normalizeReply(input, 0, true), chatSplitLimits{LineSplit: lineSplit})
			var codeParts []string
			for _, part := range parts {
				if strings.Contains(part, "<svg") || strings.Contains(part, "</svg>") {
					codeParts = append(codeParts, part)
				}
			}
			if len(codeParts) != 1 || !strings.Contains(stripCodeFenceLines(codeParts[0]), code) {
				t.Fatalf("%s line_split=%v: code must stay whole in one message: %q", name, lineSplit, parts)
			}
			for _, part := range parts {
				if strings.Contains(stripCodeFenceLines(part), "```") {
					t.Fatalf("%s: fence left after stripping: %q", name, part)
				}
			}
		}
	}
	if got := stripCodeFenceLines("看这段：\n```python\nprint(hello)\n```"); got != "看这段：\nprint(hello)" {
		t.Fatalf("stripCodeFenceLines = %q", got)
	}
}
