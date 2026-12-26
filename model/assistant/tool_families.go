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

// notesToolFamily 把长期记忆、世界书/黑话本、会话进行状态和图片摘要更正收成一个 notes 族。
// image_fix 不写 Summary：它的描述里「什么时候必须调、什么不算」是触发条件，压成一句会漏调。
func notesToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaNotesFamilyName,
		Description: "查询或维护长期记忆、世界书/黑话本、当前会话进行状态，更正认错的图片摘要。",
		Members: []agent.ToolFamilyMember{
			{Action: "memory", Tool: dianaMemoryToolName, Summary: "按用户、群、会话、人设或全局查询、新增、修改或遗忘长期记忆，设置有效期，查历史摘要"},
			{Action: "notebook", Tool: dianaNotebookToolName, Summary: "查写世界书、黑话梗、群规约定或待办条目"},
			{Action: "thread", Tool: dianaThreadStateToolName, Summary: "读写当前会话进行中的状态便签"},
			{Action: "image_fix", Tool: dianaImageFixToolName},
		},
	}
}

// mediaToolFamily 把插件/MCP 媒体解析与 Telegram 原图复用收成一个 media 族。
func mediaToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaMediaFamilyName,
		Description: "解析链接或 MCP 媒体并复用 Telegram 原图发送。",
		Members: []agent.ToolFamilyMember{
			{Action: "plugin_resolve", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "resolve"}, Summary: "解析聊天里的视频/帖子链接（只有分享卡片时传该消息 message_id）并读取媒体详情"},
			{Action: "plugin_video", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "view_video"}, Summary: "查看已解析链接或卡片消息（message_id）的视频画面；历史消息里已有的视频用 search 的 chat 传 message_id"},
			{Action: "plugin_send", Tool: dianaPluginMediaToolName, Fixed: map[string]any{"action": "send"}, Summary: "把已解析链接的媒体发送到当前会话"},
			{Action: "mcp", Tool: dianaMCPMediaToolName, Summary: "把 MCP 工具产出的图片/音频/文件发送到当前会话"},
			{Action: "telegram", Tool: "telegram_images", Summary: "按历史消息 ID 复用 Telegram file_id 发送原图或相册"},
		},
	}
}

// socialToolFamily 按本轮实际开放的能力列出画像、戳一戳和词云。
func socialToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaSocialFamilyName,
		Description: "查询和维护人员画像，以及群内互动。以可用 action 为准。",
		Members: []agent.ToolFamilyMember{
			{Action: "relationship", Tool: "relationship", Summary: "查成员画像和个人累计消息数用 get。portrait_set / portrait_forget 记住或忘记画像"},
			{Action: "poke", Tool: dianaPokeToolName},
			{Action: "wordcloud", Tool: dianaGroupWordCloudToolName, Summary: "统计本群高频词并生成词云图"},
		},
	}
}

// workToolFamily 把同步子代理、后台长任务、零模型后台脚本和任务状态查询收成一个 work 族。
func workToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        dianaWorkFamilyName,
		Description: "派发同步调研子代理、后台长任务/脚本作业（等对面落子、等构建这类外部状态也用 job 轮询，到了自动回流），或查看 schedule 提醒订阅与后台任务状态。",
		Members: []agent.ToolFamilyMember{
			{Action: "subtask", Tool: dianaSubtaskToolName, Summary: "发起同步并行分析、调研或子代理任务"},
			{Action: "task", Tool: dianaBackgroundTaskToolName, Summary: "启动、查看、消息交互或取消带模型的后台长任务"},
			{Action: "job", Tool: dianaBackgroundJobToolName, Summary: "启动零模型异步 JavaScript 后台脚本作业；等外部状态时在脚本里循环查询，没到就 tools.bash 跑 sleep 再查"},
			{Action: "status", Tool: "tasks", Summary: "查看提醒、订阅和后台任务状态"},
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
			{Action: "sticker_favorite", Tool: dianaStickerFavoriteToolName, Summary: "把引用的表情包收进收藏"},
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

// assistantSearchToolFamily 把联网搜索、精准聊天记录检索与自动通用识图统一收进
// 一个 search 工具族。保留可用成员的全部参数，支持同一步并行检索。
//
// 以前还有一个 recall 动作（并发查聊天记录、长期记忆、人物画像和笔记本），可它查聊天
// 那一路就是在调 chat 的关键词搜索，模型常常 recall 一遍、再用 chat 把同一个词搜一遍
// （生产 12-05～12-07 用到 recall 的 22 条消息里有 5 条这样）。现在只留 chat：带 query
// 的结果附 related，见 history_related.go。
func assistantSearchToolFamily() agent.ToolFamily {
	return agent.ToolFamily{
		Name:        agent.SearchFamilyName,
		Description: "统一只读检索：联网(web)、翻聊天记录(chat)、识图溯源(image)、之前调过的工具(tools)。",
		Members: []agent.ToolFamilyMember{
			{
				Action:  "web",
				Tool:    agent.WebSearchToolName,
				Summary: "联网搜索（支持 queries 并行）",
			},
			{
				Action:  "chat",
				Tool:    dianaChatHistoryToolName,
				Summary: "群聊人名、外号、梗或旧事先用 query 查，默认省略 scope，开启跨群记忆时会自动混入可见群的记录。只有明确限定本群才传 current。附相关记忆、画像、笔记；around 查前后文，只列附件标记，按消息 ID 看图、视频帧、语音转写或文件摘要；文本文件转 MD 加预览图用 send 的 files 传 message_id 和 as=markdown，支持时间窗和统计。主人用 sessions 列会话，读取其他机器人的附件带 profile_id 和 group_id 或 private_chat_user_id。",
			},
			{
				Action:  "image",
				Tool:    dianaImageSearchToolName,
				Summary: "看不懂图或要查出处时先识图溯源，别用界面碎字搜 web",
			},
			{
				Action:  "tools",
				Tool:    dianaToolCallsToolName,
				Summary: "查当前会话之前实际调过的工具（参数、成败，联网搜索和网页读取带当时的结果，传 id 续读全文；send 只记 rich 还是 messages 和字数）；确认上轮搜没搜、搜到什么、画没画、用没用 rich 时先查",
			},
		},
		// 老对话和 codemode 脚本里的 search.read、search.recall 仍然可用。
		Redirects: map[string]agent.ToolCallRedirect{
			"read":   {Tool: agent.BrowserToolFamilyName, Action: "read"},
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
// declaring 为 true 时在建给全群看的声明，项目地址按对群友公开的程度写。
func registerAssistantToolFamilies(registry *agent.ToolRegistry, cfg BotConfig, relationship RelationshipPolicy, declaring bool) {
	if registry == nil {
		return
	}
	registry.RegisterFamily(assistantSearchToolFamily())
	registry.RegisterFamily(agent.ExtensionsToolFamily())
	registry.RegisterFamily(cronToolFamily())
	registry.RegisterFamily(notesToolFamily())
	registry.RegisterFamily(mediaToolFamily())
	registry.RegisterFamily(socialToolFamily())
	registry.RegisterFamily(workToolFamily())
	modelPublic := modelPublicToMembers(cfg)
	registry.RegisterFamily(infoToolFamily(modelPublic, repositoryDisclosedTo(cfg, relationship.Owner && !declaring)))
	admin := adminToolFamily(modelPublic)
	if modelHiddenFromAll(cfg) {
		// 谁问都不说时没有查模型这个动作，描述里也不提，免得模型以为能查。
		admin.Description = strings.Replace(admin.Description, "、当前模型", "", 1)
		admin.Members = admin.Members[1:]
	}
	registry.RegisterFamily(admin)
}
