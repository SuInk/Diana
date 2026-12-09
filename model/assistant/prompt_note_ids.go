// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
)

// promptNoteIdentityPattern 认出「称呼（账号）」的括号部分，见 discoverPromptNoteIDs。
var promptNoteIdentityPattern = regexp.MustCompile(`[^\s（(]（([0-9A-Za-z_+\-]{5,64})）`)

// promptNoteIDMarker 是按「称呼（账号）」写人的那一段的开头：会话便签（后台模型按这个
// 格式写，见 memorySummaryRulesPrompt）。
var promptNoteIDMarker = strings.TrimSpace(sessionThreadPromptPrefix)

// discoverPromptNoteIDs 在隐私代理保护正文时，把便签里写出的账号登记进去。
//
// 代理只替换它认得的号码：本轮事件和历史窗口里结构化出现的，加上进程内存里见过的。
// 便签里提到的人常常不在这一轮窗口里；前几轮的便签原样留在前缀里，进程一重启内存
// 名单又是空的——那一轮账号会以真号发出去，上一轮同一处还是别名，前缀缓存从那里
// 断开，真号也漏给了上游。别名由落库的盐和账号算出来、在哪都一样，缺的只是「认出
// 来」，所以在保护时按文字本身识别：不管这段是哪一轮拼的、重启前还是重启后重组，
// 同一段文字得到同一个别名。
//
// 只看标记开头、到正文结尾的那一段，只收确定是平台账号的形态（5～14 位号码、长不
// 透明 ID、手机号），「（主人）」这类括号里的普通词不当账号。
func (s *identityPrivacyScope) discoverPromptNoteIDs(text string) {
	if !strings.Contains(text, "（") {
		return
	}
	rest := text
	for {
		index := strings.Index(rest, promptNoteIDMarker)
		if index < 0 {
			return
		}
		rest = rest[index:]
		for _, match := range promptNoteIdentityPattern.FindAllStringSubmatch(rest, -1) {
			id := match[1]
			if remember, _ := isRememberableIdentityID(id); remember || isLikelyChatIdentifier(id) {
				s.register(id, "user")
			}
		}
		rest = rest[len(promptNoteIDMarker):]
	}
}
