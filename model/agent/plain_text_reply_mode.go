// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
)

var (
	plainTextThinkPattern  = regexp.MustCompile(`(?is)<think>.*?</think>`)
	plainTextSilentPattern = regexp.MustCompile(`(?is)^<silent(?:\s+[^>]*)?\s*/?>(?:\s*</silent>)?$`)
)

// parsePlainTextReplyOutput 解析纯文本直出模式下模型的输出：
// 1. 剥离模型可能附带的 <think>...</think> 思考块；
// 2. 空正文、<silent/> 或显式 silent 指令按静默收尾；
// 3. 其余正文原样返回。
func parsePlainTextReplyOutput(raw string) (text string, silent bool, silentReason string) {
	cleaned := strings.TrimSpace(plainTextThinkPattern.ReplaceAllString(raw, ""))
	if cleaned == "" {
		return "", true, "模型返回空正文，保持静默"
	}
	if plainTextSilentPattern.MatchString(cleaned) {
		return "", true, "模型输出 <silent/> 选择静默"
	}
	if reason, ok := SilentDirectiveFromText(cleaned); ok {
		return "", true, reason
	}
	return cleaned, false, ""
}
