// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

//go:embed render_assets/katex.min.js
var katexBundle string

//go:embed render_assets/katex-inline.min.css
var katexCSS string

func (m telegramRichMath) display() bool {
	source := strings.TrimSpace(m.source)
	return strings.HasPrefix(source, "$$") || strings.HasPrefix(source, `\[`)
}

// 整轮有公式才出图。正文已经过纯文本降级，直接转义，不再解析 Markdown，
// 避免链接、HTML 或用户输入变成可加载的页面资源。
func mathReplyPage(text string) string {
	if !hasMathDelimiter(text) {
		return ""
	}
	masked, maths, ok := extractReplyMath(text, false)
	if !ok || len(maths) == 0 {
		return ""
	}
	var body strings.Builder
	inCode := false
	lines := strings.Split(masked, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			continue
		}
		switch {
		case inCode:
			body.WriteString(`<div class="code">`)
		case trimmed == "":
			continue
		case isChineseNumeralListPrefix([]rune(trimmed)) || mdNumberedLinePattern.MatchString(trimmed) && i+1 < len(lines) && replyBulletMarker(lines[i+1]) != 0:
			body.WriteString(`<div class="section">`)
		case strings.HasPrefix(trimmed, "- "):
			body.WriteString(`<div class="item">`)
		default:
			body.WriteString("<div>")
		}
		for _, part := range telegramSplitMath(line, maths) {
			switch v := part.(type) {
			case string:
				body.WriteString(html.EscapeString(v))
			case telegramRichMath:
				fmt.Fprintf(&body, `<span data-display="%t">%s</span>`, v.display(), html.EscapeString(v.expression))
			}
		}
		body.WriteString("</div>")
	}
	return fmt.Sprintf(renderPageTemplate, katexCSS+mathPageCSS, "math-reply", "", body.String(),
		"<script>"+katexBundle+"</script><script>"+mathPageScript+"</script>")
}

const mathPageCSS = `
body { margin:0; background:white; color:#192535; font:21px/1.72 ` + renderFontStack + `; }
[data-page] { padding:28px 34px; }
[data-page] > div { white-space:pre-wrap; overflow-wrap:anywhere; padding:4px 0; }
[data-page] .section { font-size:23px; color:#164e6c; font-weight:600; padding-top:15px; }
[data-page] .item { padding-left:1em; text-indent:-.8em; }
[data-page] .code { background:#f4f6f8; font:18px/1.6 monospace; min-height:1.6em; padding:0 12px; }
[data-display] { white-space:normal; text-indent:0; display:inline-block; }
[data-display=true] { display:block; text-align:center; }
.katex-display { margin:.45em 0; }
`

// 等数学字体排好再量高度。优先整段换页；单段长过一页时只切文本节点，
// 公式节点始终作为整体。遇到放不下的单个公式交给发送层回退文字。
const mathPageScript = `
const root = document.getElementById('render-root');
for (const el of root.querySelectorAll('[data-display]')) {
  katex.render(el.textContent, el, {displayMode:el.dataset.display==='true',
    output:'html', trust:false, throwOnError:true, maxExpand:500, maxSize:20});
}
window.paginate = function () {
  const rows = Array.from(root.children);
  root.remove();
  let page, count = 0;
  function nextPage() {
    if (++count > 12) throw Error('too many pages');
    page = document.createElement('section');
    page.dataset.page = count;
    document.body.append(page);
  }
  nextPage();
  for (let i = 0; i < rows.length; i++) {
    let row = rows[i];
    // 短小节能在下一页完整放下时，标题和正文一起换页。
    if (row.classList.contains('section') && page.childElementCount) {
      const before = page.offsetHeight;
      let j = i;
      do { page.append(rows[j++]); } while (j < rows.length && !rows[j].classList.contains('section'));
      const height = page.offsetHeight;
      if (height <= innerHeight) { i = j-1; continue; }
      for (let k = i; k < j; k++) rows[k].remove();
      if (height - before + 56 <= innerHeight) nextPage();
    }
    page.append(row);
    if (page.offsetHeight <= innerHeight) continue;
    if (page.childElementCount > 1) {
      nextPage();
      page.append(row);
    }
    while (page.offsetHeight > innerHeight) {
      const rest = row.cloneNode(false);
      while (page.offsetHeight > innerHeight) {
        if (!row.lastChild) throw Error('row does not fit');
        rest.prepend(row.lastChild);
      }
      const node = rest.firstChild;
      if (node.nodeType === Node.TEXT_NODE) {
        const chars = Array.from(node.data);
        const end = document.createTextNode('');
        row.append(end);
        let lo = 0, hi = chars.length;
        while (lo < hi) {
          const mid = Math.ceil((lo+hi)/2);
          end.data = chars.slice(0,mid).join('');
          if (page.offsetHeight <= innerHeight) lo = mid;
          else hi = mid-1;
        }
        end.data = chars.slice(0,lo).join('');
        node.data = chars.slice(lo).join('');
      }
      if (!row.textContent.trim()) throw Error('formula does not fit');
      nextPage();
      page.append(rest);
      row = rest;
    }
  }
  return count;
};
`

func renderMathReply(ctx context.Context, page string, timeout time.Duration) ([]string, error) {
	page, files, err := prepareRenderFontHTML(ctx, page)
	if err != nil {
		return nil, err
	}
	shots, err := agent.CaptureHTMLPages(ctx, agent.ScreenshotRequest{
		HTML: page, FontFiles: files, WaitForFonts: true, Width: 780, Height: 1800,
		DeviceScaleFactor: 2, Timeout: timeout,
	})
	if err != nil {
		return nil, err
	}
	images := make([]string, len(shots))
	for i, shot := range shots {
		png := trimRenderScreenshot(shot, renderTrimPaddingPx*2)
		images[i] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	}
	return images, nil
}

// 群聊里能直接读的行内式留作文字。只替换完整命令和数字上标，
// 不猜嵌套结构；一处需要排版就保留整篇原文交给 KaTeX。
var inlineMathToken = regexp.MustCompile(`\\[a-zA-Z]+|\^(?:[0-9]|\{[0-9]+\})`)
var readableInlineMath = regexp.MustCompile(`^[a-zA-Z0-9α-ωΑ-Ω⁰¹²³⁴⁵⁶⁷⁸⁹+−=*/.,() ≠≤≥≈±×÷·∞<>-]+$`)
var inlineMathSymbols = map[string]string{
	`\neq`: "≠", `\ne`: "≠", `\leq`: "≤", `\le`: "≤", `\geq`: "≥", `\ge`: "≥",
	`\approx`: "≈", `\pm`: "±", `\times`: "×", `\div`: "÷", `\cdot`: "·",
	`\alpha`: "α", `\beta`: "β", `\gamma`: "γ", `\pi`: "π", `\omega`: "ω",
	`\theta`: "θ", `\sigma`: "σ", `\lambda`: "λ", `\infty`: "∞",
}

func simpleGroupMath(reply string) (string, bool) {
	text := restoreExplicitReplyLines(reply)
	text = strings.ReplaceAll(text, notificationSplitMarker, "\n"+notificationSplitMarker+"\n")
	masked, maths, ok := extractReplyMath(text, false)
	if !ok || len(maths) == 0 {
		return reply, false
	}
	for i, m := range maths {
		if m.display() {
			return reply, false
		}
		value := inlineMathToken.ReplaceAllStringFunc(m.expression, func(token string) string {
			if token[0] == '^' {
				return strings.Map(func(r rune) rune {
					return []rune("⁰¹²³⁴⁵⁶⁷⁸⁹")[r-'0']
				}, strings.Trim(token[1:], "{}"))
			}
			if symbol, ok := inlineMathSymbols[token]; ok {
				return symbol
			}
			return token
		})
		if !readableInlineMath.MatchString(value) || strings.Contains(value, "<") && strings.Contains(value, ">") {
			return reply, false
		}
		maths[i].source = value
	}
	plain := telegramRichRestoreMath(masked, maths)
	if text != reply {
		plain = encodeExplicitMarkdownLayout(plain)
	}
	return plain, true
}

// 只处理聊天回复。引用和开头的 @ 留给通道，不画进图片。混有其它消息段时
// 保留原发送方式，不能为了出图吞掉中间的提及、附件或语音。
func (r *Runtime) prepareMathReply(ctx context.Context, event MessageEvent, cfg BotConfig, reply string, decoration outboundDecoration) (string, []string) {
	if !hasMathDelimiter(reply) || decoration.Verbatim || decoration.LiteralText || event.webChat || event.voiceCall ||
		PlatformSupportsRichText(event.Platform) || !markdownToPlainForConfig(cfg) {
		return reply, nil
	}
	if event.Kind == EventKindGroup {
		if plain, ok := simpleGroupMath(reply); ok {
			return plain, nil
		}
	}
	if !r.sandboxedBrowserEnabled(event) {
		return reply, nil
	}
	body := reply[leadingAddressMarkersLength(reply):]
	body = restoreExplicitReplyLines(strings.ReplaceAll(body, notificationSplitMarker, "\n"))
	if replyCarriesQuoteOrMention(body) {
		return reply, nil
	}
	msg := r.normalizeOutgoingMentions(event, maskOutgoingSecrets(OutgoingMessage{Text: body}))
	if replyCarriesQuoteOrMention(msg.Text) || strings.Contains(msg.Text, "[CQ:") {
		return reply, nil
	}
	page := mathReplyPage(msg.Text)
	if page == "" {
		return reply, nil
	}
	images, err := renderMathReply(ctx, page, time.Duration(cfg.AgentBrowserTimeoutMS)*time.Millisecond)
	if err != nil {
		log.Printf("diana: 公式排版失败，改发文字：%s", firstLineOf(err.Error()))
		return reply, nil
	}
	return reply, images
}
