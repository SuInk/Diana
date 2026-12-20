// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
)

var (
	// plainTextThinkPattern 认模型写在正文里的思考块：<think>、<thinking>，以及换了个壳的
	// <meta name="think">…</meta>（生产 2026-12-21：模型把一句英文独白包成这样，连同后面
	// 的回复一起发进了群）。
	plainTextThinkPattern = regexp.MustCompile(`(?is)<(think|thinking)\b[^>]*>.*?</(?:think|thinking)>|<meta\s+name\s*=\s*["']?(?:think|thinking)["']?[^>]*>.*?</meta>`)
	// 开头是 <silent> 就整轮静默，标记后面跟的话当成静默理由：模型偶尔不写 reason，
	// 直接在 <silent/> 后补一句（生产 2026-12-06：「<silent/>图还在画，等出图」），
	// 以前只认整条恰好是 <silent/>，这句连同标记一起发进了群。
	plainTextLeadingSilentPattern = regexp.MustCompile(`(?is)^<silent\b[^>]*>(.*)$`)
	plainTextStraySilentTagRegex  = regexp.MustCompile(`(?is)</?silent\b[^>]*>`)
	plainTextOuterSendTagPattern  = regexp.MustCompile(`(?is)^<send(?:\s+[^>]*)?>(.*)</send>$`)
	plainTextSilentReasonPattern  = regexp.MustCompile(`(?is)\breason\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// StripThinkBlocks 去掉正文里的思考块（见 plainTextThinkPattern），发送出口也用它兜底。
func StripThinkBlocks(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	return plainTextThinkPattern.ReplaceAllString(text, "")
}

// parsePlainTextReplyOutput 解析纯文本直出模式下模型的输出：
//  1. 剥离模型可能附带的 <think>...</think> 思考块；
//  2. 剥离外层残留的 <send>...</send> 标签，避免旧协议习惯泄漏到静默判断或正文；
//  3. 空正文、以 <silent/> 开头或显式 silent 指令按静默收尾，<silent reason="..."/> 的原因
//     （没写 reason 时取标记后面那句话）记进 silentReason（只进事件和日志，不发给用户）；
//  4. 正文里残留的 XML 工具调用剥掉（send 里的正文救回来），只剩调用时静默；
//  5. 其余正文去掉夹在中间的 silent 标记后返回。
func parsePlainTextReplyOutput(raw string) (text string, silent bool, silentReason string) {
	cleaned := strings.TrimSpace(StripThinkBlocks(raw))
	if match := plainTextOuterSendTagPattern.FindStringSubmatch(cleaned); len(match) == 2 && !strings.Contains(strings.ToLower(match[1]), "</send>") {
		cleaned = strings.TrimSpace(match[1])
	}
	// 网关没解析掉的 XML 工具调用走到这里时已经执行不了（收尾、中途消息），只留调用外的
	// 正文或 send 里的正文；什么都不剩就不说话，绝不把协议发出去。
	if salvaged, found := SalvageXMLToolCalls(cleaned); found {
		if salvaged == "" {
			return "", true, "模型把工具调用写成了正文，没有可发送的内容"
		}
		cleaned = salvaged
	}
	if cleaned == "" {
		return "", true, "模型返回空正文，保持静默"
	}
	if match := plainTextLeadingSilentPattern.FindStringSubmatch(cleaned); match != nil {
		tag := cleaned[:len(cleaned)-len(match[1])]
		if attr := plainTextSilentReasonPattern.FindStringSubmatch(tag); attr != nil {
			if reason := strings.TrimSpace(attr[1] + attr[2]); reason != "" {
				return "", true, reason
			}
		}
		if reason := strings.TrimSpace(plainTextStraySilentTagRegex.ReplaceAllString(match[1], "")); reason != "" {
			return "", true, reason
		}
		return "", true, "模型输出 <silent/> 选择静默"
	}
	if reason, ok := SilentDirectiveFromText(cleaned); ok {
		return "", true, reason
	}
	if cleaned = strings.TrimSpace(plainTextStraySilentTagRegex.ReplaceAllString(cleaned, "")); cleaned == "" {
		return "", true, "模型输出 <silent/> 选择静默"
	}
	return cleaned, false, ""
}

const pendingLookupFeedback = "<system_note>上一条没有发出，本轮还没调用查询工具。先看本轮状态，功能已下线或工具不支持就如实说明，不要说已经查过。需要查外部事实就调用 search 的 web 动作，其他查询选对应工具。请发起真实工具调用，不要把调用写成正文。得到结果再完整回答。上一条里猜的内容不能当作依据，查不到就直说，别换个答案猜。</system_note>"

// 匹配独立一条里最后一句明确表示自己马上要查、让对方等的短句。单独的「稍等」、
// 转述和问句不算。同一轮后面另发一条结论也不能代替调用。
var pendingLookupPattern = regexp.MustCompile(
	`(?:^|[\s，,。！!…]|<diana-message/>)(?:(?:稍等|等我|等一下)[啊哈下]?[，,\s]*我?|我|这就)` +
		`(?:这就|现在|先|再|来|去|帮你|给你|认真){0,3}(?:查查|翻翻|搜搜|找找|查一查|翻一翻|搜一搜|找一找|[查翻搜找](?:一下|下)?)` +
		`(?:记录|历史|资料|聊天记录)?[啊哦哈呀]?(?:[，,\s]*(?:稍等|等我|等一下)[啊哈下]?)?[。！!…~～.\s]*(?:$|<diana-message/>)`)

// 自述已经查过，即使后面跟着结论也要核对。限制在句首和明确的第一人称，
// 避开「你查了吗」「他查了」「上次我查了」和带引号的转述。
var lookupClaimPattern = regexp.MustCompile(
	`(?:^|[\n。！!…，,]|<diana-message/>|<(?:message|react|quote)\b[^>]*>)\s*` +
		`(?:我|刚刚?|刚才|这次|现在|已经|又|重新|帮你|给你|特意|专门|认真|真的?|去|也|在网上|上网){0,5}` +
		`(?:查|搜|查询|搜索|核实|核对)(?:到了|到的|了下|了一下|过了|过|了|到啦|完了)` +
		`(?:$|[\s，,。！!：:、…—～~]|官网|公告|资料|记录|发现|结果|确实|是)`)

// 发进度、回应和贴表情只负责投递，不能算作执行过查询。
func isReplyDeliveryTool(name string) bool {
	return name == finalizeToolName || name == "react" || name == "sticker"
}

// 群里喊名字不一定带 @。对已经声称查过的回复同样核对；仅想去查的短句
// 仍只在点名且没有另附交付内容时补查。
func unstartedLookup(text string, steps []Step, checkPromise bool) bool {
	for _, step := range steps {
		// 跳过的调用、发消息和表情都不算查过。实际执行后即使失败也允许如实报错。
		if !step.Skipped && !isReplyDeliveryTool(step.Tool) {
			return false
		}
	}
	// 模型偶尔把整个搜索写成正文。只退回，不解析执行正文里的参数。
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "<web_search>") && strings.Contains(text, "<query>") {
		return true
	}
	text = strings.ReplaceAll(text, "<diana-br/>", "\n")
	if checkPromise && pendingLookupPattern.MatchString(text) {
		return true
	}
	return lookupClaimPattern.MatchString(text)
}
