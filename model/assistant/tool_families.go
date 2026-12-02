// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "github.com/SuInk/diana/model/agent"

const dianaCronFamilyName = "cron"

// cronToolFamily 把定时提醒、周期/RSS/GitHub 订阅和事件触发收成一个 cron 族。
func cronToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaCronFamilyName,
		Description: "管理定时提醒、周期/RSS/GitHub 订阅与事件触发任务。",
		Members: []agent.ToolFamilyMember{
			{Action: "reminder", Tool: "reminder", Summary: "创建、查看或取消一次性定时提醒"},
			{Action: "subscription", Tool: dianaSubscriptionToolName, Summary: "管理周期查询、RSS/X 或 GitHub 仓库订阅"},
			{Action: "event_message", Tool: dianaEventTriggerToolName, Fixed: map[string]any{"action": "message"}, Summary: "创建或管理事件触发（满足条件时原样发消息）"},
			{Action: "event_agent", Tool: dianaEventTriggerToolName, Fixed: map[string]any{"action": "agent"}, Summary: "创建或管理事件触发（满足条件时交给 Agent 执行）"},
		},
	}
}

// registerAssistantToolFamilies 把高重叠度的四组工具折叠为 search / cron / files / extensions，
// 保持底层成员工具的权限、安全模式与日志不变，同时把模型看到的目录压到极简。
func registerAssistantToolFamilies(registry *agent.ToolRegistry) {
	if registry == nil {
		return
	}
	registry.RegisterFamily(agent.SearchToolFamily())
	registry.RegisterFamily(agent.FilesToolFamily())
	registry.RegisterFamily(agent.ExtensionsToolFamily())
	registry.RegisterFamily(cronToolFamily())
}
