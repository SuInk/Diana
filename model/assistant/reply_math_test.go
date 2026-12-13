// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMathReplyPageIncludesWholeReply(t *testing.T) {
	for _, formula := range []string{
		"$VP \\neq VNP$", "$$x^2$$", "$$\n\\frac{1}{2}\n$$", `\(x^2\)`, "\\[\nx^2\n\\]",
	} {
		input := "第一段\n\n" + formula + "\n\n最后一段<script>alert(42)</script>"
		page := mathReplyPage(markdownToPlain(input))
		if !strings.Contains(page, "第一段") || !strings.Contains(page, "最后一段&lt;script&gt;") || !strings.Contains(page, "<span data-display=") {
			t.Errorf("missing reply content or unescaped markup for %q", formula)
		}
		if strings.Contains(page, "<script>alert(42)") || strings.Contains(page, "url(fonts/") || !strings.Contains(page, "trust:false") {
			t.Fatalf("unsafe or external content in page for %q", formula)
		}
	}
}

func TestMathReplyLeavesNonMathAsText(t *testing.T) {
	for _, raw := range []string{
		"第一段\n第二段", "价格 $400-600K", "花了 $5 和 $10", "$5,$10 都行", `\$x\$`, "没闭合 $x",
		"`echo $HOME$`", "```tex\n$x^2$\n```", "~~~tex\n$$x$$\n~~~", "`\\(x\\)`",
	} {
		if mathReplyPage(markdownToPlain(raw)) != "" {
			t.Errorf("unexpected math rendering for %q", raw)
		}
	}
}

func TestMathReplyPreservesFormulaAndCode(t *testing.T) {
	formula := `$x__1 + y__2$ 和 $\begin{pmatrix} 1 & 0 \\ 0 & p \end{pmatrix}$`
	body := markdownToPlain("**矩阵**<diana-br/>" + formula + "<diana-message/>```tex\n$code$\n```")
	if !strings.Contains(body, formula) {
		t.Fatalf("formula damaged: %q", body)
	}
	page := mathReplyPage(restoreExplicitReplyLines(strings.ReplaceAll(body, notificationSplitMarker, "\n")))
	if strings.Count(page, "<span data-display=") != 2 || !strings.Contains(page, "$code$") {
		t.Fatal("wrong number of formulas or code lost")
	}
}

func TestMathReplySkipsRichTextAndVerbatim(t *testing.T) {
	r := &Runtime{plugins: NewDefaultPluginManager()}
	for _, tc := range []struct {
		platform     string
		keepMarkdown bool
		decoration   outboundDecoration
	}{
		{PlatformTelegram, false, outboundDecoration{}},
		{PlatformQQOfficial, false, outboundDecoration{}},
		{PlatformOneBotV11, true, outboundDecoration{}},
		{PlatformOneBotV11, false, outboundDecoration{Verbatim: true}},
		{PlatformOneBotV11, false, outboundDecoration{LiteralText: true}},
	} {
		ev := MessageEvent{Platform: tc.platform, Kind: EventKindGroup}
		cfg := BotConfig{Platform: tc.platform, MarkdownToPlain: boolPointer(!tc.keepMarkdown)}
		if got, pages := r.prepareMathReply(t.Context(), ev, cfg, "$x^2$", tc.decoration); got != "$x^2$" || len(pages) != 0 {
			t.Errorf("unexpected math image: %+v", tc)
		}
	}
}

func TestMathReplyPagesKeepAddressing(t *testing.T) {
	channel := &recordingChannel{}
	cfg := BotConfig{Platform: PlatformOneBotV11, BotAccount: "42"}.WithDefaults()
	r := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup, GroupID: "100", UserID: "123", SelfID: "42", MessageID: "321"}
	pages := []string{"https://example.com/1.png", "https://example.com/2.png"}
	decoration := outboundDecoration{mathPages: pages, ReplyMessageID: "321", MentionAlways: true, MentionUserID: "123"}
	_, err := r.deliverChunks(withoutOutboundContextRemember(t.Context()), ev, []string{"例子：$x$<diana-message/>结论"}, cfg, decoration)
	if err != nil {
		t.Fatal(err)
	}
	got := channel.sentSnapshot()
	if len(got) != 1 || !slices.Equal(got[0].ImageURLs, pages) || got[0].Text != "" || got[0].ReplyMessageID != "321" || got[0].MentionUserID != "123" {
		t.Fatalf("bad math delivery: %+v", got)
	}
}

func TestMathReplyWithoutBrowserFallsBackToText(t *testing.T) {
	channel := &recordingChannel{}
	cfg := BotConfig{Platform: PlatformOneBotV11, BotAccount: "42"}.WithDefaults()
	r := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindPrivate, UserID: "123", SelfID: "42"}
	if _, err := r.sendGeneratedReplyWithMessageIDs(t.Context(), ev, "答案是 $x^2$"); err != nil {
		t.Fatal(err)
	}
	got := channel.sentSnapshot()
	if len(got) != 1 || got[0].Text != "答案是 $x^2$" || len(got[0].ImageURLs) != 0 {
		t.Fatalf("text fallback lost: %+v", got)
	}
}

// DIANA_TEST_REAL_BROWSER=1 在本地跑真实的隔离浏览器，通道只记录消息。
func TestMathReplyBrowserDelivery(t *testing.T) {
	if os.Getenv("DIANA_TEST_REAL_BROWSER") != "1" {
		t.Skip("requires local Chrome")
	}
	channel := &recordingChannel{}
	cfg := BotConfig{Platform: PlatformOneBotV11, BotAccount: "42", MaxReplyChars: 8000}.WithDefaults()
	r := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, nil)
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup, GroupID: "100", UserID: "123", SelfID: "42"}
	ctx := withoutOutboundContextRemember(t.Context())
	raw := "第一段 $x^2$\n\n" + strings.Repeat("矩阵的行列式可以用来判断它是否满秩。", 96) + "\n\n$$\n" + `\begin{pmatrix}1&2\\2&4\end{pmatrix}` + "\n$$\n\n最后一段"
	body, err := r.prepareGeneratedReply(ctx, cfg, chatGatewayNormalizeReply(raw), ev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.sendGeneratedReplyWithMessageIDs(ctx, ev, body); err != nil {
		t.Fatal(err)
	}
	got := channel.sentSnapshot()
	if len(got) != 1 || got[0].Text != "" || len(got[0].ImageURLs) < 2 {
		t.Fatalf("expected one paginated image reply, got %d messages", len(got))
	}
	for _, image := range got[0].ImageURLs {
		if !strings.HasPrefix(image, "data:image/png;base64,iVBOR") {
			t.Fatal("invalid page")
		}
	}
	invalid := `公式 $\unknownMathCommand{x}$`
	if _, err := r.sendGeneratedReplyWithMessageIDs(ctx, ev, invalid); err != nil {
		t.Fatal(err)
	}
	got = channel.sentSnapshot()
	if len(got) != 2 || got[1].Text != invalid || len(got[1].ImageURLs) > 0 {
		t.Fatal("failed render must deliver original text exactly once")
	}
}

func TestMathReplyGroupKeepsReadableInlineMathAsText(t *testing.T) {
	channel := &recordingChannel{}
	cfg := BotConfig{Platform: PlatformOneBotV11, BotAccount: "42"}.WithDefaults()
	r := NewRuntime(cfg, channel, NewDefaultPluginManager(), nil, nil, nil, nil)
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup, GroupID: "100", UserID: "123", SelfID: "42"}
	raw := `这里是 $VP \neq VNP$，还有 $\omega = 9/4$ 和 \(x^2 + y^{12}\)`
	if _, err := r.sendGeneratedReplyWithMessageIDs(withoutOutboundContextRemember(t.Context()), ev, raw); err != nil {
		t.Fatal(err)
	}
	got := channel.sentSnapshot()
	if len(got) != 1 || got[0].Text != "这里是 VP ≠ VNP，还有 ω = 9/4 和 x² + y¹²" || len(got[0].ImageURLs) > 0 {
		t.Fatal("群聊里的简单行内式应随正文直接发文字")
	}
	code := "```tex" + notificationLineMarker + "$x^2$" + notificationLineMarker + "```"
	if got, ok := simpleGroupMath("$x^2$" + notificationSplitMarker + code); !ok || got != "x²"+notificationSplitMarker+code {
		t.Fatalf("代码示例或分条被改写: %q", got)
	}
	for _, raw := range []string{`$x^2$ 和 $\frac{1}{2}$`, `$\neqslant$`, `$$x^2$$`, `$2^{o(n)}$`, "`$x^2$`", "价格 $5 和 $10"} {
		if got, ok := simpleGroupMath(raw); ok || got != raw {
			t.Errorf("应保留整篇原文: %q -> %q", raw, got)
		}
	}
}
