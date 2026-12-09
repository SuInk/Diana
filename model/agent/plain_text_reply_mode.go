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
