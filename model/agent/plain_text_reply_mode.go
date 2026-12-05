// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
)

var (
	plainTextThinkPattern        = regexp.MustCompile(`(?is)<think>.*?</think>`)
	plainTextSilentPattern       = regexp.MustCompile(`(?is)^<silent(?:\s+[^>]*)?\s*/?>(?:\s*</silent>)?$`)
	plainTextOuterSendTagPattern = regexp.MustCompile(`(?is)^<send(?:\s+[^>]*)?>(.*)</send>$`)
	plainTextSilentReasonPattern = regexp.MustCompile(`(?is)\breason\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// parsePlainTextReplyOutput 解析纯文本直出模式下模型的输出：
//  1. 剥离模型可能附带的 <think>...</think> 思考块；
//  2. 剥离外层残留的 <send>...</send> 标签，避免旧协议习惯泄漏到静默判断或正文；
//  3. 空正文、<silent/> 或显式 silent 指令按静默收尾，<silent reason="..."/> 的原因
//     记进 silentReason（只进事件和日志，不发给用户）；
//  4. 其余正文原样返回。
func parsePlainTextReplyOutput(raw string) (text string, silent bool, silentReason string) {
	cleaned := strings.TrimSpace(plainTextThinkPattern.ReplaceAllString(raw, ""))
	if match := plainTextOuterSendTagPattern.FindStringSubmatch(cleaned); len(match) == 2 && !strings.Contains(strings.ToLower(match[1]), "</send>") {
		cleaned = strings.TrimSpace(match[1])
	}
	if cleaned == "" {
		return "", true, "模型返回空正文，保持静默"
	}
	if plainTextSilentPattern.MatchString(cleaned) {
		if match := plainTextSilentReasonPattern.FindStringSubmatch(cleaned); match != nil {
			if reason := strings.TrimSpace(match[1] + match[2]); reason != "" {
				return "", true, reason
			}
		}
		return "", true, "模型输出 <silent/> 选择静默"
	}
	if reason, ok := SilentDirectiveFromText(cleaned); ok {
		return "", true, reason
	}
	return cleaned, false, ""
}
