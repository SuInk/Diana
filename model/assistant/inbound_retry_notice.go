// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

// 入站消息处理失败（比如模型超时）后，队列会把同一条消息再跑一遍。重跑的这一轮
// 原本不知道自己是重跑：生产 2026-12-08，第一次处理画了一张预览图后模型超时，
// 什么都没发出去；重跑时模型翻工作记录，看到同一条消息下有画图的调用，以为「另一条
// 回复正在赶工」，于是 <silent/>，被 @ 的人一句回复都没等到。
//
// 所以重跑时在当前消息后面附一句：上次失败了，记录里的那些调用是失败那次留下的，
// 不代表还有回复在做。已经发出去的分片由出站账本跳过，不会重复发。

const promptInboundRetryNotice = "这条消息上一次处理中途失败了，这是重新处理。工作记录里同一条消息下更早的工具调用是失败那次留下的，不代表还有别的回复在做，不要因此静默或说“已经在弄了”；那次没发出去的预览、草稿都作废，照常把这条消息完整处理完。上次已经发出去的内容在聊天记录里能看到，不用重复。"

// inboundRetryNotice 给重跑的入站消息生成提示；第一次处理返回空串。
func inboundRetryNotice(item InboundQueueItem) string {
	if item.Attempts > 1 || item.Event.ManualRetry {
		return promptInboundRetryNotice
	}
	return ""
}
