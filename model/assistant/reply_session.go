// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// casualVerificationExemptionRule 写在稳定系统头 <verification> 里：纯随口闲聊不必硬翻
// 历史或算时间差，但遇到值得弄明白的项目、链接、截图或外部事实时不压制主动查证与探索。
const casualVerificationExemptionRule = "日常随口闲聊不必硬翻历史记录或算精确时间差；但遇到值得弄明白的项目、链接、截图或外部事实时，鼓励主动查证原文再开口。"

// replySessionKey 按配置档和会话区分主回复的记录：同一个群里两台机器人、私聊和群聊各一份。
func replySessionKey(event MessageEvent) string {
	return strings.TrimSpace(event.ProfileID) + "\x00" + sessionKey(event)
}

// llmMessageAllText 是比较用的消息正文：纯文本消息取 Content，分段消息再拼上文字段。
func llmMessageAllText(message llm.Message) string {
	if len(message.Parts) == 0 {
		return message.Content
	}
	var builder strings.Builder
	builder.WriteString(message.Content)
	for _, part := range message.Parts {
		if part.Type == llm.ContentPartText {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

// historyLinePattern 认 historyLinePrefix 渲染的行首：「[12-05 01:05:00 #9500] 」、
// 「[12-05 01:05:00] 」、「[#9500] 」，以及没有时间和消息号时的「[历史] 」。
var historyLinePattern = regexp.MustCompile(`^\[(?:历史|\d{2}-\d{2} \d{2}:\d{2}:\d{2}[ \]]|#[^\]\s]+\] )`)

// isHistoryLine 认出群聊历史行（stableGroupHistory 渲染的每条消息都以它开头）。
func isHistoryLine(content string) bool {
	return historyLinePattern.MatchString(content)
}

// isHistoryMessage 报告这条用户消息是不是一条群聊历史。stableGroupHistory 给每条
// 历史消息都标了 SourceKey，优先认它。
func isHistoryMessage(message llm.Message) bool {
	return message.Role == llm.RoleUser && (message.SourceKey != "" || isHistoryLine(llmMessageAllText(message)))
}

// normalizeForgottenMemoryNeedles 整理被删记忆的正文，用来在保存的上一轮里找它。
func normalizeForgottenMemoryNeedles(raw []string) []string {
	var needles []string
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		needles = append(needles, value)
	}
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		add(trimmed)
		// 记忆渲染在紧凑召回模式下会按 180 字截断正文，取前 48 字作前缀匹配兜底。
		if runes := []rune(trimmed); len(runes) > 48 {
			add(string(runes[:48]))
		}
	}
	return needles
}
