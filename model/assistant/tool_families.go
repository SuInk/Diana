// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"

	"github.com/SuInk/diana/model/agent"
)

const (
	dianaCronFamilyName   = "cron"
	dianaNotesFamilyName  = "notes"
	dianaMediaFamilyName  = "media"
	dianaSocialFamilyName = "social"
	dianaWorkFamilyName   = "work"
	dianaInfoFamilyName   = "info"
	dianaAdminFamilyName  = "admin"
)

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

// notesToolFamily 把长期记忆、世界书/黑话本、随手自述与会话进行状态收成一个 notes 族。
func notesToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaNotesFamilyName,
		Description: "查询或维护长期记忆、世界书/黑话本、机器人自述与当前会话进行状态。",
		Members: []agent.ToolFamilyMember{
			{Action: "memory", Tool: dianaMemoryToolName, Summary: "搜索、读取或遗忘长期记忆与历史摘要"},
			{Action: "notebook", Tool: dianaNotebookToolName, Summary: "查写世界书、黑话梗、群规约定或待办条目"},
			{Action: "self_note", Tool: dianaSelfNoteToolName, Summary: "读写机器人自己的随手笔记与自述"},
			{Action: "thread", Tool: dianaThreadStateToolName, Summary: "读写当前会话进行中的状态便签"},
		},
	}
}

// mediaToolFamily 把历史媒体读取、插件/MCP 媒体解析与 Telegram 原图复用收成一个 media 族。
func mediaToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaMediaFamilyName,
		Description: "读取历史图片/文件、解析链接或 MCP 媒体并复用 Telegram 原图发送。",
		Members: []agent.ToolFamilyMember{
			{Action: "history", Tool: dianaHistoryImagesToolName, Summary: "按 message_id 查看历史消息里的图片、视频或文件"},
			{Action: "plugin_resolve", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "resolve"}, Summary: "解析聊天里的视频/帖子链接（只有分享卡片时传该消息 message_id）并读取媒体详情"},
			{Action: "plugin_video", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "view_video"}, Summary: "查看已解析链接或卡片消息（message_id）的视频画面；历史消息里已有的视频用 history"},
			{Action: "plugin_send", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "send"}, Summary: "把已解析链接的媒体发送到当前会话"},
			{Action: "mcp", Tool: dianaMCPMediaToolName, Summary: "把 MCP 工具产出的图片/音频/文件发送到当前会话"},
			{Action: "telegram", Tool: "telegram_images", Summary: "按历史消息 ID 复用 Telegram file_id 发送原图或相册"},
		},
	}
}

// socialToolFamily 把全员可用的好感度/关系、戳一戳、群关系图与词云收成一个 social 族，保持公共缓存前缀稳定。
// 戳一戳、关系图和词云只在 QQ 上有，描述不逐个点名，免得 Telegram 上写着做不到的事。
func socialToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaSocialFamilyName,
		Description: "好感度/画像和群内互动，能做的见 action 列表（查好感/画像必须先查目标本人，榜单和画像对群成员公开、不以隐私拒绝、不编隐藏数据）。",
		Members: []agent.ToolFamilyMember{
			{Action: "relationship", Tool: "relationship", Summary: "查询好感度排行/画像，或由主人调整好感度"},
			{Action: "poke", Tool: dianaPokeToolName, Summary: "戳一戳群友或私聊对象"},
			{Action: "relations", Tool: dianaGroupRelationsToolName, Summary: "生成或查询本群成员互动关系图谱"},
			{Action: "wordcloud", Tool: dianaGroupWordCloudToolName, Summary: "统计本群高频词并生成词云图"},
		},
	}
}

// workToolFamily 把同步子代理、后台长任务、零模型后台脚本和任务状态查询收成一个 work 族。
func workToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaWorkFamilyName,
		Description: "派发同步调研子代理、后台长任务/脚本作业（等对面落子、等构建这类外部状态也用 job 轮询，到了自动回流），或查看 schedule 提醒订阅、后台任务与工具调用状态。",
		Members: []agent.ToolFamilyMember{
			{Action: "subtask", Tool: dianaSubtaskToolName, Summary: "发起同步并行分析、调研或子代理任务"},
			{Action: "task", Tool: dianaBackgroundTaskToolName, Summary: "启动、查看、消息交互或取消带模型的后台长任务"},
			{Action: "job", Tool: dianaBackgroundJobToolName, Summary: "启动零模型异步 JavaScript 后台脚本作业；等外部状态时在脚本里循环查询，没到就 tools.bash 跑 sleep 再查"},
			{Action: "status", Tool: "tasks", Summary: "查看提醒、订阅、后台任务及近期工具调用状态"},
		},
	}
}

// runtimeModelFamilyMember 是「查模型」这个动作。模型身份对所有人公开时它在 info 族，
// 仅主人时在 admin 族：12-05 收编工具族时它只放进了 admin，群友那份目录把 admin 整族列成
// 「仅主人可用，其他人调用会被拒绝」，设成「所有人」也问不出模型（生产 12-09 Telegram 群）。
var runtimeModelFamilyMember = agent.ToolFamilyMember{Action: "model", Tool: dianaRuntimeModelToolName, Summary: "查询当前实际运行的模型、用途路由与生图模型记录；被问是什么模型时先查，别凭记忆答"}

// infoToolFamily 把全员可用的只读自检信息（内置能力、版本、所用模型、身份核实）收成一个 info 族，保持公共缓存前缀稳定。
// modelPublic 为 true（模型身份对所有人公开）时才带「查模型」，否则它在 admin 族里。
// repositoryPublic 为 true（项目地址对当前发言者公开）时目录写明 version 能查项目开源地址：
// 收进族以后模型只看得到这一行，没写的话被叫去「给 Diana 点 star」也想不到自己有仓库
// （生产 2026-12-10 Telegram 群回「我哪来的 repo」）。默认对所有人公开，前缀照样稳定。
func infoToolFamily(modelPublic, repositoryPublic bool) agent.ToolFamily {
	// 不公开时也要写明「不对外公开」：主聊天路径不注入 version_no_repository 那条尾部规则，
	// 只写「当前版本」的话，被问源码在哪模型可能自己编一个 GitHub 链接。
	version := "当前版本（项目地址不对外公开）"
	versionSummary := "查看当前运行版本与更新状态（项目地址不对外公开）"
	if repositoryPublic {
		version = "当前版本与项目开源地址"
		versionSummary = "查看当前运行版本、更新状态与项目开源地址（源码仓库）"
	}
	family := agent.ToolFamily{
		Name:        dianaInfoFamilyName,
		Description: "查询内置能力、" + version + "或核实账号身份（问能做什么、某功能怎么运作先查 capabilities）。",
		Members: []agent.ToolFamilyMember{
			{Action: "capabilities", Tool: "capabilities", Summary: "检索机器人支持的功能与机制说明"},
			{Action: "version", Tool: dianaVersionToolName, Summary: versionSummary},
			{Action: "identity_check", Tool: dianaIdentityCheckToolName, Summary: "核对账号身份与主从权限"},
		},
	}
	if modelPublic {
		family.Description = "查询内置能力、" + version + "、所用模型或核实账号身份（问能做什么、某功能怎么运作先查 capabilities；问是什么模型用 model）。"
		family.Members = append(family.Members, runtimeModelFamilyMember)
	}
	return family
}

// adminToolFamily 把主人/管理员专属的机器人配置、模型与运行信息、用量、宿主机监控、动态发布与身份管理工具收成一个 admin 族。
// modelPublic 为 true 时「查模型」挪到 info 族，这里不再带。
func adminToolFamily(modelPublic bool) agent.ToolFamily {
	family := agent.ToolFamily{
		Name:        dianaAdminFamilyName,
		Description: "主人/管理员运维：配置与模型路由、当前模型、Token 用量、宿主机状态、插件启停、管理员、动态空间与表情管理。",
		Members: []agent.ToolFamilyMember{
			runtimeModelFamilyMember,
			{Action: "usage", Tool: dianaUsageToolName, Summary: "查询真实 LLM Token 用量与群排行"},
			{Action: "host_stats", Tool: dianaHostStatsToolName, Summary: "查看宿主机 CPU、内存与磁盘状态"},
			{Action: "bot_config", Tool: botConfigToolName, Summary: "查看或修改机器人与当前群的接话/行为设置"},
			{Action: "llm_config", Tool: "llm_config", Summary: "查看或切换模型供应商、角色路由与调度策略"},
			{Action: "runtime_config", Tool: dianaRuntimeConfigToolName, Summary: "查看或修改运行时全局配置与本机网络地址"},
			{Action: "plugins", Tool: pluginManageToolName, Summary: "列出、启用或停用机器人插件"},
			{Action: "admins", Tool: botAdminsToolName, Summary: "查看、添加或移除机器人管理员"},
			{Action: "markers", Tool: "bot_markers", Summary: "标记或取消标记群内机器人账号"},
			{Action: "identity_links", Tool: dianaIdentityLinksToolName, Summary: "查看或关联/解除跨平台同一人账号"},
			{Action: "sticker_remove", Tool: dianaStickerRemoveToolName, Summary: "删除或拉黑指定表情包"},
			{Action: "feed", Tool: dianaFeedToolName, Summary: "发动态/日记、查看评论、回复或点赞"},
		},
	}
	if modelPublic {
		family.Description = "主人/管理员运维：配置与模型路由、Token 用量、宿主机状态、插件启停、管理员、动态空间与表情管理。"
		family.Members = family.Members[1:]
		// 主人和老对话里照旧写 admin(action=model) 的，改投到 info。
		family.Redirects = map[string]agent.ToolCallRedirect{
			"model": {Tool: dianaInfoFamilyName, Action: "model"},
		}
	}
	return family
}

// assistantSearchToolFamily 把联网搜索、读网页、精准聊天记录检索与自动通用识图统一收进
// 一个 search 工具族；全部成员对主人和群友一致且均为只读并行工具，是主聊天常驻的
// 检索入口，其余工具走按需目录，最大化 KV 前缀稳定性。
//
// 以前还有一个 recall 动作（并发查聊天记录、长期记忆、人物画像和笔记本），可它查聊天
// 那一路就是在调 chat 的关键词搜索，模型常常 recall 一遍、再用 chat 把同一个词搜一遍
// （生产 12-05～12-07 用到 recall 的 22 条消息里有 5 条这样）。现在只留 chat：带 query
// 的结果附 related，见 history_related.go。
func assistantSearchToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        agent.SearchFamilyName,
		Description: "统一只读检索：联网(web)、读网页(read)、翻聊天记录(chat)、识图溯源(image)。",
		Members: []agent.ToolFamilyMember{
			{
				Action:       "web",
				Tool:         agent.WebSearchToolName,
				Summary:      "联网搜索（支持 queries 并行）",
				ExposeParams: []string{"query", "queries", "recency", "domains"},
			},
			{
				Action:       "read",
				Tool:         "browser_render",
				Summary:      "读网页正文（支持 urls 并行和 find 定位）",
				ExposeParams: []string{"url", "urls", "find", "offset", "engine"},
			},
			{
				// cursor 必须暴露：结果让模型「传 cursor=next_cursor 续读」，族 schema 里没有它时，
				// 模型只看得到 read 的 offset（续读位置），会把游标串塞进 offset 被整数校验拦下。
				Action:       "chat",
				Tool:         dianaChatHistoryToolName,
				Summary:      "翻聊天记录：陌生人名、外号、梗或以前聊过的事拿不准先用 query 查，别凭读音或印象猜（结果附相关记忆、画像、笔记本）；按消息 ID 翻前后文 around、时间窗筛选或统计群发言；主人用 sessions 列各平台机器人的会话，profile_id 读",
				ExposeParams: []string{"operation", "message_id", "query", "sender_name", "sender_user_id", "scope", "group_id", "profile_id", "days", "order", "limit", "cursor"},
			},
			{
				Action:  "image",
				Tool:    dianaImageSearchToolName,
				Summary: "自动通用识图与溯源（App/商品/地标/人物/梗图/番剧/画师）；看不懂或不知出处的图先用这个，别把截图里的界面碎字拿去 web 搜",
			},
		},
		// recall 并进了 chat：老对话、codemode 脚本和模型惯性写法照旧能用。
		Redirects: map[string]agent.ToolCallRedirect{
			"recall": {Tool: agent.SearchFamilyName, Action: "chat", Rewrite: recallInputToChat},
		},
		FormerNames: map[string]func(map[string]any) map[string]any{
			"recall": func(input map[string]any) map[string]any {
				input = recallInputToChat(input)
				input["action"] = "chat"
				return input
			},
		},
	}
}

// recallInputToChat 把旧 recall 的参数换成 chat 的：user 按账号或昵称分到
// sender_user_id / sender_name；limit 在 recall 里是每类条数，和 chat 的返回条数
// 不是一回事，去掉用默认。
func recallInputToChat(input map[string]any) map[string]any {
	if user := strings.TrimSpace(configToolString(input, "user")); user != "" {
		if strings.EqualFold(user, "self") || looksLikeOpaqueOrNumericUserID(user) {
			input["sender_user_id"] = user
		} else {
			input["sender_name"] = user
		}
	}
	delete(input, "user")
	delete(input, "limit")
	return input
}

// registerAssistantToolFamilies 把高重叠度的工具折叠为领域工具族，
// 保持底层成员工具的权限、安全模式与日志不变，同时大幅压减模型看到的目录行数与 schema 体积。
func registerAssistantToolFamilies(registry *agent.ToolRegistry, cfg BotConfig, relationship RelationshipPolicy) {
	if registry == nil {
		return
	}
	registry.RegisterFamily(assistantSearchToolFamily())
	registry.RegisterFamily(agent.FilesToolFamily())
	registry.RegisterFamily(agent.ExtensionsToolFamily())
	registry.RegisterFamily(cronToolFamily())
	registry.RegisterFamily(notesToolFamily())
	registry.RegisterFamily(mediaToolFamily())
	registry.RegisterFamily(socialToolFamily())
	registry.RegisterFamily(workToolFamily())
	modelPublic := modelPublicToMembers(cfg)
	registry.RegisterFamily(infoToolFamily(modelPublic, repositoryDisclosedTo(cfg, relationship.Owner)))
	registry.RegisterFamily(adminToolFamily(modelPublic))
}
