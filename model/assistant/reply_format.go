// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strconv"
	"strings"
)

// OneBot v11 文本消息不渲染 Markdown，模型输出里的标记会原样显示成星号井号。
// 这里在发送前把常见 Markdown 语法降级成纯文本；未来接入支持富文本的平台
//（如 Telegram）时应按平台能力跳过这层转换。

var (
	mdCodeFencePattern  = regexp.MustCompile("(?m)^\\s*```[^\\n]*$\\n?")
	mdInlineCodePattern = regexp.MustCompile("`{1,2}([^`\n]+)`{1,2}")
	mdBoldPattern       = regexp.MustCompile(`\*\*([^*\n]+)\*\*|__([^_\n]+)__`)
	mdHeadingPattern    = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	mdLinkPattern       = regexp.MustCompile(`!?\[([^\]\n]*)\]\(([^)\n]+)\)`)
	// dianaMarkerLabelPattern 认出 Diana 自己的方括号标记，它们不参与 Markdown 降级。
	dianaMarkerLabelPattern = regexp.MustCompile(`^(?:diana-at|diana-quote) id=|^回复:|^diana-(?:message|br)/$`)
	mdBulletPattern         = regexp.MustCompile(`(?m)^(\s*)[-*+]\s+`)
	mdQuotePattern          = regexp.MustCompile(`(?m)^\s*>\s?`)
	mdRulePattern           = regexp.MustCompile(`(?m)^\s*(?:-{3,}|\*{3,}|_{3,})\s*$\n?`)
	mdNumberedLinePattern   = regexp.MustCompile(`^[0-9]{1,3}(?:\.[ \t]+|[、)）][ \t]*)\S`)
	mdExtraBlankPattern     = regexp.MustCompile(`\n{3,}`)
)

// markdownToPlain 把 Markdown 标记降级为可读的纯文本，保留 <diana-message/> 分段标记。
//
// 代码围栏整块原样留着，连 ``` 行一起：分条要靠围栏认出代码块、整块不拆
// （reply_code_fence.go），围栏在这里删掉的话，一段 SVG 会按行拆成几十条刷屏
// （11-19 QQ 群一条 6K 字的 SVG 发成了 57 条）。纯文本平台上的 ``` 行等分完条、
// 真正发出前再去掉，见 stripCodeFenceLines。块里的内容也不做 Markdown 降级：
// 代码里的 * # - 是代码，不是格式。
func markdownToPlain(text string) string {
	explicitLayout := strings.Contains(text, notificationSplitMarker) || strings.Contains(text, notificationLineMarker)
	if explicitLayout {
		text = restoreExplicitReplyLines(text)
		text = strings.ReplaceAll(text, notificationSplitMarker, "\n"+notificationSplitMarker+"\n")
	}
	text, fences := maskFencedCodeBlocks(text)
	// 公式里的下划线、星号和反斜杠是 LaTeX 语法，不交给 Markdown 降级。
	var maths []telegramRichMath
	if hasMathDelimiter(text) {
		if masked, found, ok := extractReplyMath(text, false); ok {
			text, maths = masked, found
		}
	}
	text = telegramRichRestoreMath(markdownProseToPlain(text), maths)
	for index, block := range fences {
		text = strings.Replace(text, codeFencePlaceholder(index), block, 1)
	}
	if explicitLayout {
		text = encodeExplicitMarkdownLayout(text)
	}
	return text
}

func markdownProseToPlain(text string) string {
	if !strings.ContainsAny(text, "*#`[]_->") && !strings.Contains(text, "\n1. ") {
		return text
	}
	// 分隔线要在列表符号之前处理，避免 "---" 被当成列表项。
	text = mdRulePattern.ReplaceAllString(text, "")
	// 含控制标签的示例要保留反引号，否则出站清理会把示例当成泄漏的指令。
	text = mdInlineCodePattern.ReplaceAllStringFunc(text, func(span string) string {
		body := strings.Trim(span, "`")
		// 保留带美元符的代码边界，避免把命令示例当成公式触发整篇出图。
		if hasMathDelimiter(body) {
			if _, expressions, _ := extractReplyMath(body, false); len(expressions) > 0 {
				return span
			}
		}
		if strings.Contains(body, "<") {
			if clean, _ := extractChatGatewayExpressions(body); clean != body || stripQuoteResidue(body) != body || normalizeDianaMarkup(body) != body || strings.Contains(body, replyMarkerPrefix) {
				return span
			}
		}
		return body
	})
	text = mdBoldPattern.ReplaceAllString(text, "$1$2")
	text = mdHeadingPattern.ReplaceAllString(text, "")
	text = mdLinkPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := mdLinkPattern.FindStringSubmatch(match)
		// Diana 自己的标记不是链接标签。<diana-at id="10002"/>（后面正好跟个半角括号）
		// 会被这条规则当成 [文字](目标) 拆掉方括号，标记就废了——出站时认不出来，
		// 字面量直接发进群。
		if dianaMarkerLabelPattern.MatchString(parts[1]) {
			return match
		}
		label := strings.TrimSpace(parts[1])
		target := strings.TrimSpace(parts[2])
		if label == "" || label == target {
			return target
		}
		return label + " (" + target + ")"
	})
	text = plainMarkdownBullets(text)
	text = mdQuotePattern.ReplaceAllString(text, "")
	return mdExtraBlankPattern.ReplaceAllString(text, "\n\n")
}

// plainMarkdownBullets 把无序列表换成纯文本里读得顺的写法：顶层连续的项目编成
// 1. 2. 3.，项目本身以「第 N 代/步」开头的只去掉符号，不再叠一层编号；缩进的
// 子项和编号标题下的项目用短横线，避免「1. 标题、1. 内容、2. 内容」混成同一级。
// QQ 里「•」又小又不对齐，气泡里一排圆点很难看。
func plainMarkdownBullets(text string) string {
	lines := strings.Split(text, "\n")
	number := 0
	underNumber := false
	for i, line := range lines {
		match := mdBulletPattern.FindStringSubmatchIndex(line)
		if match == nil {
			// 列表项下的缩进续行不打断编号，其余行（含空行）都算列表结束。
			if strings.TrimSpace(line) == "" {
				number = 0
				continue
			}
			if line == strings.TrimLeft(line, " \t") {
				number = 0
				underNumber = mdNumberedLinePattern.MatchString(line)
				if underNumber && (i == 0 || !mdNumberedLinePattern.MatchString(lines[i-1])) {
					flattenRestartedSublist(lines[i+1:])
				}
			}
			continue
		}
		indent, item := line[match[2]:match[3]], line[match[1]:]
		if indent != "" || underNumber {
			lines[i] = indent + "- " + item
			continue
		}
		if loc := inlineReplyOrdinal.FindStringIndex(item); loc != nil && loc[0] == 0 {
			lines[i] = item
			continue
		}
		number++
		lines[i] = strconv.Itoa(number) + ". " + item
	}
	return strings.Join(lines, "\n")
}

// 模型有时自己把标题下的列表重新编号。只有紧跟的两项明确从 1.、2. 重排，
// 才把这一串连续子项换成短横线。普通步骤、版本号和小数不改。
func flattenRestartedSublist(lines []string) {
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "1. ") || !strings.HasPrefix(lines[1], "2. ") {
		return
	}
	for i, line := range lines {
		item, ok := strings.CutPrefix(line, strconv.Itoa(i+1)+". ")
		if !ok || strings.TrimSpace(item) == "" {
			break
		}
		lines[i] = "- " + item
	}
}

// deliveredReplyText 是一条回复在这台机器人上实际发出去的样子，算长度用：纯文本平台的
// 围栏行发出前会去掉（见 sendOutgoingWithResult），不算进字数。
func deliveredReplyText(cfg BotConfig, text string) string {
	plain := markdownToPlainForConfig(cfg)
	text = normalizeReply(text, 0, plain)
	if plain {
		text = stripCodeFenceLines(text)
	}
	return text
}

// stripCodeFenceLines 去掉 ``` 行，代码内容原样保留：纯文本平台显示不了围栏，留着
// 只会以字面量出现。只在分完条、真正发出前用（见 markdownToPlain）。
func stripCodeFenceLines(text string) string {
	if !strings.Contains(text, "```") {
		return text
	}
	return strings.TrimSpace(mdCodeFencePattern.ReplaceAllString(text, ""))
}

func encodeExplicitMarkdownLayout(text string) string {
	text = strings.ReplaceAll(text, "\n", notificationLineMarker)
	text = strings.ReplaceAll(text, notificationLineMarker+notificationSplitMarker+notificationLineMarker, notificationSplitMarker)
	for strings.HasPrefix(text, notificationLineMarker) {
		text = strings.TrimPrefix(text, notificationLineMarker)
	}
	for strings.HasSuffix(text, notificationLineMarker) {
		text = strings.TrimSuffix(text, notificationLineMarker)
	}
	return text
}

// markdownToPlainForConfig 决定这台机器人要不要把 Markdown 降级成纯文本。
//
// 默认值随平台走：出站适配器能发富文本的平台（Telegram 转 entities，QQ 官方机器人
// 发 msg_type 2）默认保留标记，其余平台默认降级——OneBot、微信、iMessage 只有纯文本，
// 留着 ** 和 # 只会以字面量漏出来。
//
// 用户在配置里显式设过就以设置为准：有人偏好在 Telegram 里也看纯文本，也有人自建的
// OneBot 客户端能渲染 Markdown，这两种都得让得出来。
func markdownToPlainForConfig(cfg BotConfig) bool {
	if cfg.MarkdownToPlain != nil {
		return *cfg.MarkdownToPlain
	}
	return !PlatformSupportsRichText(cfg.Platform)
}

// platformOutputRulesForConfig 只描述当前机器人实际采用的出站格式，避免把另一平台
// 的限制塞进模型上下文。自定义纯文本规则仍然保留，但只在本轮确实会降级时注入。
func platformOutputRulesForConfig(cfg BotConfig) string {
	def, ok := PlatformByID(cfg.Platform)
	name := strings.TrimSpace(cfg.Platform)
	if ok {
		name = def.Name
	}
	if name == "" {
		name = "当前平台"
	}
	if markdownToPlainForConfig(cfg) {
		return strings.TrimSpace(cfg.promptf(promptPlaintextRulesSpec, map[string]string{"platform": name}))
	}
	if ok && def.RichText {
		features := platformMarkdownSyntaxNote(cfg)
		if def.ID == PlatformTelegram && cfg.TelegramRichMessagesEnabled() {
			features = "已开启 Rich Messages：普通 Markdown 的标题、列表、引用、代码和不超过 20 列的表格可作为原生结构发送；" + telegramMathPromptNote + "。仍写普通 Markdown，不写 Telegram 富消息专用语法或 JSON；含提及、剧透、折叠引用或未支持结构的消息会用普通富文本，表格降为等宽块。剧透用 ||内容||，引用用行首 >，折叠引用用 **> 开头、> 续行、末尾 || 收尾；不用为了富消息额外增加排版"
		}
		return cfg.promptf(promptPlatformRichTextSpec, map[string]string{
			"platform": def.Name,
			"features": features,
		})
	}
	return cfg.promptf(promptPlatformMarkdownSpec, map[string]string{"platform": name})
}

// telegramMathPromptNote 是开了 Rich Messages 的 Telegram 机器人的公式写法：出站把
// $…$、$$…$$ 换成原生公式节点（telegram_rich_math.go）。
const telegramMathPromptNote = "公式、算式用 $…$（行内）或单独成行的 $$…$$ 写 LaTeX 会排成数学公式，如 $\\mathbb{P}(\\{\\omega\\}) = 1/|\\Omega|$，不要用 Unicode 字符拼公式"

// platformMarkdownSyntaxNote 告诉模型这个平台实际渲染得出哪些写法。不认的写法适配器
// 也会降级，但模型知道边界才会挑对排版：比如在 QQ 官方机器人里就别指望表格对齐。
func platformMarkdownSyntaxNote(cfg BotConfig) string {
	switch NormalizePlatformID(cfg.Platform) {
	case PlatformTelegram:
		note := "加粗、斜体、删除线、行内代码、代码块、链接、引用和列表都能显示；剧透用 ||内容||，引用用行首 >，折叠引用用 **> 开头、> 续行、末尾 || 收尾"
		if cfg.TelegramRichMessagesEnabled() {
			return note + "；表格可用 rich 发送为原生表格（最多 20 列）；" + telegramMathPromptNote
		}
		return note + "；表格会转成等宽块；不渲染 LaTeX，公式用 Unicode 符号写成可读的文字（如 ℙ({ω}) = 1/|Ω|、x² + y²），不要写 $…$ 或反斜杠命令"
	case PlatformQQOfficial:
		return "标题、加粗、斜体、删除线、代码块、表格、链接、引用和列表都能显示，公式、算式用 $…$ 或 $$…$$ 写 LaTeX 会排成数学公式；不认行内代码；结构化长文优先放在同一条消息内排版，不要把标题和正文拆成多条"
	default:
		return "常见 Markdown 都能显示，不兼容的写法会自动降级"
	}
}

var promptPlatformRichTextSpec = registerPrompt(PromptSpec{
	Key:     "reply.platform_rich_text",
	Group:   PromptGroupReplyBase,
	Title:   "富文本平台说明",
	Usage:   "平台能渲染富文本（如 Telegram、QQ 官方机器人）、本轮保留 Markdown 时，替代纯文本排版规则注入。",
	Default: "当前聊天平台是 {platform}，回复里的 Markdown 会渲染成富文本：{features}。讲资料、步骤、对比、清单、代码这类有结构的内容时直接用 Markdown 排版——关键结论加粗，并列要点用列表，代码放进代码块，不要为了像聊天把结构压成一长段。贴网址尽量写成 [标题](网址)，标题用页面名或一句话说明它是什么，不要裸贴长网址；几个链接并列时每个占一个列表项。闲聊和一两句话的回复照常说，不要硬加格式。不要声称当前窗口不支持 Markdown。",
	Vars: []PromptVar{
		{Name: "platform", Description: "聊天平台名称，如 Telegram"},
		{Name: "features", Description: "该平台能渲染的 Markdown 写法"},
	},
})

var promptPlatformMarkdownSpec = registerPrompt(PromptSpec{
	Key:     "reply.platform_markdown",
	Group:   PromptGroupReplyBase,
	Title:   "保留 Markdown 的平台说明",
	Usage:   "平台本身不渲染富文本、但配置里要求保留 Markdown 时，替代纯文本排版规则注入。",
	Default: "当前聊天平台是 {platform}，当前配置会保留 Markdown 原始标记并交给下游客户端处理；不要把其他平台的 Markdown 规则套到这里。",
	Vars:    []PromptVar{{Name: "platform", Description: "聊天平台名称或配置里的平台 ID"}},
})
