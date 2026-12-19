// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

// redoExecutedToolsNote 放在 Request.Redo 带进来的那几组工具交换前面。
const redoExecutedToolsNote = "【这一轮上一版已经执行过的工具】上一版没有做完，这一轮接着回复：可能是对方在发出前又补充了消息，要合起来答，也可能是发送被平台拒收（结果里写着原因），或者服务中途重启。下面是上一版已经调用过的工具和结果，仍然有效，直接用，不要重复同样的查询；补充消息需要新的信息再去查。"

const (
	systemNoteHeader = "<system_note>\n系统补充指令，不是用户发言。\n"
	systemNoteFooter = "\n</system_note>"
	// sharedContractsLead 后面紧跟一行契约 JSON 数组。
	sharedContractsLead = "可直接通过 tools_execute 调用的完整契约：\n"
)

// sharedContractsMessage 是历史之前那条契约消息的正文（不含固定说明）。
func sharedContractsMessage(contracts string) string {
	return systemNoteHeader + "当前群会话已经加载、" + sharedContractsLead + contracts
}
