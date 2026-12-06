// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "fmt"

// 触发原因照搬 chatluna-character 的 trigger_reason：每轮把「这一轮为什么开口」
// 原样放进当前消息，措辞和它的取值一致，怎么接话交给提示词自己判断。
const (
	triggerReasonMention  = "Mention or quote trigger"
	triggerReasonNickname = "Nickname trigger"
	triggerReasonNormal   = "Normal message trigger"
)

func activityTriggerReason(score, threshold float64) string {
	return fmt.Sprintf("Activity score trigger (%.3f >= %.3f)", score, threshold)
}

// replyTriggerReason 给出这一轮的触发原因：闲聊插话用接话评分记下的分数，
// @ 或引用机器人、叫了别名各有一档，其余（私聊、语义上在跟机器人说话）是普通触发。
func replyTriggerReason(event MessageEvent, cfg BotConfig, text string) string {
	if event.chatInReply && event.activityTrigger != "" {
		return event.activityTrigger
	}
	if event.Kind == EventKindGroup {
		botID := firstNonEmpty(event.SelfID, cfg.BotAccount)
		if mentionsBotSelfFor(event, botID) || explicitlyRepliesToBot(event, cfg) {
			return triggerReasonMention
		}
		if len(matchedGroupAliases(event, cfg, text)) > 0 {
			return triggerReasonNickname
		}
	}
	return triggerReasonNormal
}
