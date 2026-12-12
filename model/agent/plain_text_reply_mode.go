// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
)

var (
	plainTextThinkPattern = regexp.MustCompile(`(?is)<think>.*?</think>`)
	// 开头是 <silent> 就整轮静默，标记后面跟的话当成静默理由：模型偶尔不写 reason，
	// 直接在 <silent/> 后补一句（生产 2026-12-06：「<silent/>图还在画，等出图」），
	// 以前只认整条恰好是 <silent/>，这句连同标记一起发进了群。
	plainTextLeadingSilentPattern = regexp.MustCompile(`(?is)^<silent\b[^>]*>(.*)$`)
	plainTextStraySilentTagRegex  = regexp.MustCompile(`(?is)</?silent\b[^>]*>`)
	plainTextOuterSendTagPattern  = regexp.MustCompile(`(?is)^<send(?:\s+[^>]*)?>(.*)</send>$`)
	plainTextSilentReasonPattern  = regexp.MustCompile(`(?is)\breason\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// parsePlainTextReplyOutput 解析纯文本直出模式下模型的输出：
//  1. 剥离模型可能附带的 <think>...</think> 思考块；
//  2. 剥离外层残留的 <send>...</send> 标签，避免旧协议习惯泄漏到静默判断或正文；
//  3. 空正文、以 <silent/> 开头或显式 silent 指令按静默收尾，<silent reason="..."/> 的原因
//     （没写 reason 时取标记后面那句话）记进 silentReason（只进事件和日志，不发给用户）；
//  4. 正文里残留的 XML 工具调用剥掉（send 里的正文救回来），只剩调用时静默；
//  5. 其余正文去掉夹在中间的 silent 标记后返回。
func parsePlainTextReplyOutput(raw string) (text string, silent bool, silentReason string) {
	cleaned := strings.TrimSpace(plainTextThinkPattern.ReplaceAllString(raw, ""))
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

const pendingLookupFeedback = "<system_note>上一条没有发出，本轮还没调用查询工具。先看本轮状态，功能已下线或工具不支持就如实说明，不要说已经查过。能查询就现在调用对应工具，得到结果再完整回答，不要让对方继续等。</system_note>"

// 只匹配最后一句明确表示自己马上要查、让对方等的短句。单独的「稍等」、
// 转述、问句和后面已经给出结果的回复不算。具体调用哪个工具仍由模型决定。
var pendingLookupPattern = regexp.MustCompile(
	`(?:^|[\s，,。！!…])(?:(?:稍等|等我|等一下)[啊哈下]?[，,\s]*我?|我)` +
		`(?:这就|现在|先|再|来|去|帮你|给你){0,3}(?:查查|翻翻|搜搜|找找|查一查|翻一翻|搜一搜|找一找|[查翻搜找](?:一下|下)?)` +
		`(?:记录|历史|资料|聊天记录)?[啊哦哈呀]?(?:[，,\s]*(?:稍等|等我|等一下)[啊哈下]?)?[。！!…~～.\s]*$`)

func pendingLookup(text string, steps []Step) bool {
	// 参数校验失败会留下跳过的步骤，同一步发出的进度消息也会占一条。
	// 只有真正执行了其他工具才能说明已经开始做事。
	for _, step := range steps {
		if !step.Skipped && step.Tool != finalizeToolName {
			return false
		}
	}
	text = strings.ReplaceAll(text, "<diana-message/>", "\n")
	text = strings.ReplaceAll(text, "<diana-br/>", "\n")
	return pendingLookupPattern.MatchString(text)
}
