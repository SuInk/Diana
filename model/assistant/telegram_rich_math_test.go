// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 普通回复里有公式就换成富消息；金额和代码里的美元符号不算。
func TestTelegramRichNeededMath(t *testing.T) {
	for _, source := range []string{
		"所以 $\\mathbb{P}(\\{\\omega\\}) = 1/|\\Omega|$。",
		"$$\n\\sum_{i=1}^{n} x_i\n$$",
		"```math\nE = mc^2\n```",
		"- 概率 $P(A)$\n- 期望 $E[X]$",
	} {
		if !telegramRichNeeded(source) {
			t.Errorf("formula not detected: %q", source)
		}
	}
	for _, source := range []string{
		"价格 $400-600K",
		"花了 $5 和 $10",
		"$5,$10 都行",
		"写成 \\$x\\$ 就不算",
		"`echo $HOME$` 和\n\n```sh\necho $$x$$\n```",
	} {
		if telegramRichNeeded(source) {
			t.Errorf("%q treated as math", source)
		}
	}
}

func TestTelegramPromptFormulaGuidance(t *testing.T) {
	on := platformOutputRulesForConfig(BotConfig{Platform: PlatformTelegram, TelegramRichMessages: boolPointer(true)})
	if !strings.Contains(on, "$\\mathbb{P}") {
		t.Fatalf("rich prompt lacks LaTeX guidance: %s", on)
	}
	off := platformOutputRulesForConfig(BotConfig{Platform: PlatformTelegram, TelegramRichMessages: boolPointer(false)})
	if !strings.Contains(off, "不渲染 LaTeX") {
		t.Fatalf("plain prompt lacks Unicode guidance: %s", off)
	}
	// 主聊天 <platform> 段走的是同一个能力说明，也得跟着开关走。
	if !strings.Contains(chatGatewayPlatformPrompt(BotConfig{Platform: PlatformTelegram, TelegramRichMessages: boolPointer(true)}), "$\\mathbb{P}") {
		t.Fatal("chat gateway prompt ignores rich messages")
	}
}

// 2026-12-08 生产私聊：一篇四个小节、三个公式块的讲解被空行切成 11 条。
const telegramNewtonReply = "「牛顿定理」这个说法有点宽泛，我先把最常见的几种都给你讲清楚～\n\n**1. 牛顿三大运动定律**\n\n- **第一定律**：保持静止或匀速直线运动\n- **第二定律**：F = ma\n- **第三定律**：作用力与反作用力大小相等\n\n**2. 牛顿-莱布尼茨公式**\n\n$$\\int_a^b f(x)\\,dx = F(b) - F(a)$$\n\n其中 F 是 f 的原函数\n\n**3. 牛顿二项式定理**\n\n$$(a+b)^n = \\sum_{k=0}^{n} \\binom{n}{k} a^{n-k} b^k$$\n\n牛顿把它推广到了任意实数指数\n\n**4. 万有引力定律**\n\n$$F = G\\frac{m_1 m_2}{r^2}$$，G ≈ 6.674×10⁻¹¹ N·m²/kg²\n\n你想听哪一个的展开？"

func TestStructuredReplyRespectsBubbleCap(t *testing.T) {
	normalized := chatGatewayNormalizeReply(telegramNewtonReply)
	if strings.Contains(normalized, notificationSplitMarker) {
		t.Fatalf("blank lines in a structured document must not become bubble boundaries: %q", normalized)
	}
	cfg := BotConfig{Platform: PlatformTelegram, TelegramRichMessages: boolPointer(true)}
	bubbles := splitChatReply(normalized, chatSplitLimitsFrom(cfg))
	if len(bubbles) < 2 || len(bubbles) > replyMaxChatBubbles {
		t.Fatalf("want 2..%d bubbles, got %d: %#v", replyMaxChatBubbles, len(bubbles), bubbles)
	}
	maths := 0
	for i, bubble := range bubbles {
		if i > 0 && !strings.HasPrefix(bubble, "**") {
			t.Fatalf("section bubble %d must start with its heading: %q", i+1, bubble)
		}
		if strings.Count(bubble, "$$")%2 != 0 {
			t.Fatalf("formula split across bubbles: %q", bubble)
		}
		if strings.Contains(bubble, "$$") {
			maths++
			if !telegramRichNeeded(bubble) {
				t.Fatalf("formula bubble must use sendRichMessage: %q", bubble)
			}
		}
	}
	if maths == 0 {
		t.Fatal("no bubble carried a formula")
	}
}

func TestStructuredDocumentDetection(t *testing.T) {
	for _, text := range []string{"好的\n\n明天见", "**注意**\n别迟到", "第一句\n第二句"} {
		if isStructuredMarkdownDocument(text) {
			t.Errorf("chat misdetected as document: %q", text)
		}
	}
	for _, text := range []string{"**一、背景**\n内容\n\n**二、做法**\n内容", "公式\n$$x^2$$", "# 标题\n正文"} {
		if !isStructuredMarkdownDocument(text) {
			t.Errorf("document not detected: %q", text)
		}
	}
}
