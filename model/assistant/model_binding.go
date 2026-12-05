// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"sort"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// 每一次 LLM 调用都属于某个用途。用途以前只用来记账（withLLMUsagePurpose），选模型
// 时看不到——模型来自 provider 上的「默认模型」，于是 17 个用途共用同一个隐含选择。
//
// provider 配置只该回答「我是谁、我能提供哪些模型」，用哪个模型是调用方的事。所以
// 用途在这里升级成一等概念：每个用途都能单独绑定，绑不到就用它所属分组的绑定。
const (
	PurposeMediaParse = "media_parse"
	PurposeReply      = "reply"
	// PurposeReplyTone 只负责把已经完整的草稿整理成最终口吻，因此可以单独绑定
	// 一个更快、更便宜的文字模型。
	PurposeReplyTone = "reply_tone"
	PurposeSubagent  = "subagent"
	PurposeSubtask   = "subtask"
	// PurposeExpert 是按需强推理专家槽位：主对话锁在快模型守前缀缓存，遇到复杂代码、
	// 深度逻辑或工具连错时，通过 subtask(mode=expert) 打包精炼上下文向这里的强模型求助。
	PurposeExpert                = "expert"
	PurposeReplyIntentRouter     = "reply_intent_router"
	PurposeReplyRuleRouter       = "reply_rule_router"
	PurposeProactiveReplyRouter  = "proactive_reply_router"
	PurposeProactiveReplyQuality = "proactive_reply_quality"
	PurposeSemanticReference     = "semantic_reference"
	PurposeContextSummary        = "context_summary_compaction"
	PurposeMemoryExtract         = "memory_extract"
	PurposeMemorySummary         = "memory_summary"
	PurposeMemoryDream           = "memory_dream"
	PurposeRelationshipEvaluate  = "relationship_evaluate"
	PurposeForwardContentSafety  = "forward_content_safety"
	PurposeReplyAccountSafety    = "reply_account_safety"
	// PurposeReplySendAudit 是实际发出这次审核调用时用的用途名。它以前只是
	// proactive_reply_quality.go 里的一个字面量，没进这张表，于是界面上指不了、
	// 也没法单独绑——而它是量最大的判定之一。
	PurposeReplySendAudit = "reply_send_audit"
	// PurposeStickerPersonaFit 判断一张表情包以机器人本人的身份发出去合不合人设。
	PurposeStickerPersonaFit = "sticker_persona_fit"
	PurposeReplySuppression  = "reply_suppression_notice"
	PurposeBotReplyLoop      = "bot_reply_loop_detection"
	// 三种发送前提示的改写。它们以前只是散在代码里的字面量，没进这张表，
	// 于是在模型绑定界面上看不见也指不了，只能跟着调用函数走。
	PurposeUpstreamRejectionNotice = "upstream_rejection_notice"
	PurposeAccountSafetyNotice     = "account_safety_notice"
	PurposeErrorNotice             = "error_notice"
	// 下面几个以前只是调用点里的字面量，没进这张表：界面上指不了，也没法单独绑，
	// 实际跟着「本次调用的分组」跑。它们问的都要写出成段文字（RSS 那个还要写出
	// 发给用户的通知正文），归后台生成。
	PurposeRSSWatchJudge    = "rss_watch_judge"
	PurposeDirectReplyTopic = "direct_reply_topic"
	// 下面两个也是写给用户看的话，以前不在表里：旁路调用查不到归属就按意图识别
	// 取模型，意图识别绑了只做判断的模型时，它们每次都先失败一次再降级。
	PurposePokeReply = "poke_reply"
	// PurposeQQFeedbackReply 是 QQ 官方单聊回复被赞踩后回的那一句，见 qq_feedback.go。
	PurposeQQFeedbackReply  = "qq_feedback_reply"
	PurposeWelcomeGenerator = "welcome_generator"
	// PurposeProactiveMessage 是试验性的主动开口，见 proactive_messaging.go。
	PurposeProactiveMessage = "proactive_message"
	// PurposeQQJoinReview 是入群自动审批插件让模型判断一条入群申请。
	PurposeQQJoinReview = "qq_join_review"
	// PurposeOutboundImageSafety 是出站图片审核：发图前让识图模型逐张判账号风险，
	// 见 outbound_media_audit.go。
	PurposeOutboundImageSafety = "outbound_image_safety"
	// PurposeCallInvite 读来电窗口的 OCR 文字，判断是私聊还是群通话、哪个群，
	// 见 call_invite.go。
	PurposeCallInvite = "call_invite"
	// PurposeMarkedBotPrivate 判断被标记为另一台机器人的账号私聊消息是否确实需要回复，
	// 见 telegram_bot_suppression.go。
	PurposeMarkedBotPrivate = "marked_bot_private"
	// PurposeMarkedBotMention 判断被标记的机器人在群里是否在语义上提到本机，
	// 见 telegram_bot_suppression.go。
	PurposeMarkedBotMention = "marked_bot_mention"
)

// llmPurposeGroup 把用途归到分组。这张表以前是隐式的——某个用途走哪个分组，取决于
// 它调用的是 runLLMProvider 还是 runLLMRouterProvider，从配置界面上完全看不出来。
// 摊开写成表，用途才谈得上「可覆盖」：没单独绑就落到所属分组的绑定。
var llmPurposeGroup = map[string]string{
	PurposeMediaParse: llm.GroupVision,
	PurposeReply:      llm.GroupChat,
	PurposeReplyTone:  llm.GroupChat,
	PurposeSubagent:   llm.GroupChat,
	PurposeSubtask:    llm.GroupChat,
	PurposeExpert:     llm.GroupChat,
	// 入群欢迎和普通回复一样带人设和群聊上下文，用对话模型说话才像同一个人。
	PurposeWelcomeGenerator: llm.GroupChat,
	// 主动开口也是她在说话，和普通回复用同一个模型。
	PurposeProactiveMessage: llm.GroupChat,
	// 做梦深整在会话空闲时低频运行，需要全局判断力做纠错、去重与群百科提纯，默认用主对话模型。
	PurposeMemoryDream: llm.GroupChat,

	// 意图识别：判定当前这一轮该不该说话、说出去的这句能不能发。问的都是是非、
	// 单选和打分，发请求时带着判断题表，所以这一档可以绑只做判断的模型。
	PurposeProactiveReplyRouter:  llm.GroupIntent,
	PurposeProactiveReplyQuality: llm.GroupIntent,
	PurposeReplySendAudit:        llm.GroupIntent,

	// 出站图片审核要看图，意图识别那档可能绑着看不了图的判断模型，所以跟识图走。
	PurposeOutboundImageSafety: llm.GroupVision,

	// 后台生成：要写出成段文字、判断模型答不了的旁路调用都归这一档。好感度、长期记忆、
	// RSS 判定在回复之外异步跑；语义指代、上下文摘要、提示改写、戳一戳回应这些在回复
	// 发出前同步跑，见 replyPathPurposes。提示改写的结果直接发进聊天，往往是对话模型
	// 刚出错的时候，再绕回对话模型最不稳，人设由 withUserFacingPersona 补上。
	PurposeSemanticReference:       llm.GroupBackground,
	PurposeDirectReplyTopic:        llm.GroupBackground,
	PurposeContextSummary:          llm.GroupBackground,
	PurposeForwardContentSafety:    llm.GroupBackground,
	PurposeReplyAccountSafety:      llm.GroupBackground,
	PurposeReplySuppression:        llm.GroupBackground,
	PurposeUpstreamRejectionNotice: llm.GroupBackground,
	PurposeAccountSafetyNotice:     llm.GroupBackground,
	PurposeErrorNotice:             llm.GroupBackground,
	PurposePokeReply:               llm.GroupBackground,
	PurposeQQFeedbackReply:         llm.GroupBackground,
	// 合不合人设要模型写出一句「会」或「不会：原因」，只做判断的模型答不了。
	PurposeStickerPersonaFit: llm.GroupBackground,
	// 下面这些也是判定，但眼下还没有各自的判断题表：归进意图识别只会让它们在绑判断
	// 模型时每次先失败一次再降级。题表补上再挪过去。
	PurposeReplyIntentRouter: llm.GroupBackground,
	PurposeReplyRuleRouter:   llm.GroupBackground,
	PurposeBotReplyLoop:      llm.GroupBackground,
	PurposeMarkedBotPrivate:  llm.GroupBackground,
	PurposeMarkedBotMention:  llm.GroupBackground,
	// 来电判断要从群列表里挑出群号，不是是非题。
	PurposeCallInvite:           llm.GroupBackground,
	PurposeRelationshipEvaluate: llm.GroupBackground,
	PurposeMemoryExtract:        llm.GroupBackground,
	PurposeMemorySummary:        llm.GroupBackground,
	PurposeRSSWatchJudge:        llm.GroupBackground,
	// 入群审批在申请到达后异步判，没人在等回复，和 RSS 判定一样归后台。
	PurposeQQJoinReview: llm.GroupBackground,
}

// modelBindingGroups 是所有分组。它们就是「用途的归属地」，缺一个就有一批用途没有
// 模型可用。
var modelBindingGroups = []string{
	llm.GroupChat, llm.GroupVision, llm.GroupIntent, llm.GroupBackground, llm.GroupImage, llm.GroupEmbedding,
	llm.GroupTTS, llm.GroupSTT, llm.GroupVideo,
}

// replyPathPurposes 是后台生成里在这一轮回复发出前同步跑的用途：对方在等，没设思考
// 强度时按低档兜底，见 withRouterReasoningFallbackRun。
var replyPathPurposes = map[string]bool{
	PurposeSemanticReference: true, PurposeDirectReplyTopic: true, PurposeContextSummary: true,
	PurposeForwardContentSafety: true, PurposeReplyAccountSafety: true, PurposeReplySuppression: true,
	PurposeUpstreamRejectionNotice: true, PurposeAccountSafetyNotice: true, PurposeErrorNotice: true,
	PurposePokeReply: true, PurposeQQFeedbackReply: true, PurposeStickerPersonaFit: true,
	PurposeReplyIntentRouter: true, PurposeReplyRuleRouter: true, PurposeBotReplyLoop: true,
	PurposeMarkedBotPrivate: true, PurposeMarkedBotMention: true, PurposeCallInvite: true,
}

// legacyReplyAssistRoleKey 是已并回后台生成的「回复辅助」那一档在 model_roles 里的键。
// 2026-12-06 加入的读取兼容，按 AGENTS.md 保留 6 个月，见 normalizeModelRoles。
const legacyReplyAssistRoleKey = "reply_assist"

// modelRoleKeyForGroup 返回分组在 model_roles 里用的键。默认分组的键历史上是
// "chat" 而不是 "default"，存量配置都按这个写，不能改。
func modelRoleKeyForGroup(group string) string {
	if key := llm.NormalizeProfileGroup(group); key != llm.GroupChat {
		return key
	}
	return "chat"
}

// ModelBindingKeys 返回所有可绑定的键：先是分组，再是用途。前端按这个顺序渲染。
func ModelBindingKeys() []string {
	keys := make([]string, 0, len(modelBindingGroups)+len(llmPurposeGroup)+2)
	for _, group := range modelBindingGroups {
		keys = append(keys, modelRoleKeyForGroup(group))
	}
	purposes := make([]string, 0, len(llmPurposeGroup))
	for purpose := range llmPurposeGroup {
		purposes = append(purposes, purpose)
	}
	sort.Strings(purposes)
	return append(keys, purposes...)
}

// ModelBindingGroupOf 返回某个用途归属的分组键，供前端说明「不配就跟着谁」。
func ModelBindingGroupOf(purpose string) string {
	group, ok := llmPurposeGroup[strings.TrimSpace(purpose)]
	if !ok {
		return ""
	}
	return modelRoleKeyForGroup(group)
}

func isModelBindingKey(key string) bool {
	if _, ok := llmPurposeGroup[key]; ok {
		return true
	}
	for _, group := range modelBindingGroups {
		if modelRoleKeyForGroup(group) == key {
			return true
		}
	}
	return false
}

// botHasExpertModel 判断机器人是否显式配置了可用的专家推理模型（model_roles["expert"]）。
// 未配置、整档停用或仅填写「跟随对话」均视为未启用：未启用时 subtask 不暴露 mode=expert，
// 零额外工具说明与误调用风险。
func botHasExpertModel(cfg BotConfig) bool {
	role, ok := cfg.ModelRoles[PurposeExpert]
	if !ok {
		return false
	}
	for _, route := range modelRoleRouteList(role) {
		if route.Disabled || route.FollowChat || route.FollowChatRoute {
			continue
		}
		if strings.TrimSpace(route.Model) != "" && (strings.TrimSpace(route.ProfileID) != "" || strings.TrimSpace(route.Group) != "" || strings.TrimSpace(route.ProviderID) != "") {
			return true
		}
	}
	return false
}

// modelRoleFor 按「用途 → 本次调用的分组 → 用途归属的分组 → chat」
// 的顺序找绑定。
//
// 用途排在最前：单独给某个用途指了模型，就该盖过一切。
//
// 但**本次调用的分组要排在用途归属的分组之前**——调用点比这张静态表知道得多。
// 最典型的是 reply：它平时走对话分组，这一轮带图时调用点会切到 vision。要是让
// llmPurposeGroup 里写死的 chat 盖过去，配好的视觉模型就永远用不上（这条是被
// TestRestoredModelRoleProfileBindingsAndVisionFallback 抓出来的）。
//
// 于是 llmPurposeGroup 只在调用分组没有绑定时才兜一下，主要作用是给界面回答
// 「这个用途不单独配的话跟着谁」。
func modelRoleFor(roles map[string]ModelRole, purpose string, group string) (ModelRole, bool) {
	if len(roles) == 0 {
		return ModelRole{}, false
	}
	// A dedicated media parser wins even when general vision follows chat.
	if isMediaParsePurpose(purpose) {
		if role, ok := roles[PurposeMediaParse]; ok {
			return resolveIfFollowChat(roles, role)
		}
	}
	groupKey := modelRoleKeyForGroup(group)
	// 本次调用的分组声明了「跟随对话」时直接落到对话绑定，不再往下看用途：用途上
	// 绑的多半是纯文本模型，套到这一轮（典型是带图的 vision 调用）上跑不通。
	if groupKey != "chat" && roles[groupKey].FollowChat {
		return resolveFollowChatRole(roles)
	}
	if purpose = strings.TrimSpace(purpose); purpose != "" {
		if role, ok := roles[purpose]; ok {
			return resolveIfFollowChat(roles, role)
		}
	}
	if role, ok := roles[groupKey]; ok {
		return resolveIfFollowChat(roles, role)
	}
	if role, ok := roles[ModelBindingGroupOf(purpose)]; ok {
		return resolveIfFollowChat(roles, role)
	}
	role, ok := roles["chat"]
	return role, ok
}

// resolveIfFollowChat 把「跟随对话」翻成实际的对话绑定，其余原样返回。
//
// 「跟随对话」也可以只是候选表里的一项（FollowChatRoute）：那一项就地展开成对话那一档的全部候选，
// 前后的独立模型照旧，整档按自己的调度策略选。对话没配好时这一项直接跳过，
// 剩下的独立模型照常可用；一个都不剩才报「跟随对话但没有可用的对话模型」。
func resolveIfFollowChat(roles map[string]ModelRole, role ModelRole) (ModelRole, bool) {
	if role.FollowChat {
		return resolveFollowChatRole(roles)
	}
	if !modelRoleHasFollowChatRoute(role) {
		return role, true
	}
	chat, chatOK := roles["chat"]
	chat = withoutFollowChatRoutes(chat)
	chatOK = chatOK && !chat.FollowChat && modelRoleConfigured(chat)
	routes := make([]ModelRole, 0, len(role.Fallbacks)+1)
	for _, route := range modelRoleRouteList(role) {
		if !route.FollowChatRoute {
			routes = append(routes, route)
			continue
		}
		if !chatOK || route.Disabled {
			continue
		}
		for index, chatRoute := range modelRoleRouteList(chat) {
			// 这一项标成后备时，展开出来的对话候选整体都是后备；对话自己的后备照旧。
			chatRoute.Standby = route.Standby || (index > 0 && chatRoute.Standby)
			routes = append(routes, chatRoute)
		}
	}
	if len(routes) == 0 {
		return ModelRole{FollowChat: true}, true
	}
	return modelRoleFromRouteList(routes, role), true
}

// resolveFollowChatRole 返回对话那一档的绑定。对话本身没配好时原样返回 FollowChat，
// 由 profilesForModelRole 报「选了跟随对话但没有可用的对话模型」——比在这里静默滑到
// 全局激活配置好，那种滑动表现为「聊着聊着换了个模型」而日志看着一切正常。
func resolveFollowChatRole(roles map[string]ModelRole) (ModelRole, bool) {
	if chat, ok := roles["chat"]; ok && !chat.FollowChat && modelRoleConfigured(chat) {
		return chat, true
	}
	return ModelRole{FollowChat: true}, true
}
