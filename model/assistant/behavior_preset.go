// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
)

// ResponseMode controls how readily the bot joins an unaddressed group chat.
type ResponseMode string

const assistantRequestThreshold = 0.7

const (
	ResponseModeQuiet       ResponseMode = "quiet"
	ResponseModeAssistant   ResponseMode = "assistant"
	ResponseModeStandard    ResponseMode = "standard"
	ResponseModeActive      ResponseMode = "active"
	ResponseModeSuperActive ResponseMode = "super_active"
	ResponseModeCustom      ResponseMode = "custom"
)

func (mode ResponseMode) Normalized() ResponseMode {
	switch strings.ToLower(strings.TrimSpace(string(mode))) {
	case "quiet":
		return ResponseModeQuiet
	case "assistant":
		return ResponseModeAssistant
	case "standard", "":
		return ResponseModeStandard
	case "active":
		return ResponseModeActive
	case "super_active", "super-active", "superactive":
		return ResponseModeSuperActive
	case "custom":
		return ResponseModeCustom
	default:
		return ResponseModeStandard
	}
}

func (mode ResponseMode) apply(cfg *BotConfig) {
	switch mode.Normalized() {
	case ResponseModeAssistant:
		cfg.ChatInEnabled = boolPointer(true)
		cfg.ChatInLevel = ChatInLevelLow
		cfg.NaturalInterjectionEnabled = boolPointer(false)
		clearChatInFineTuning(cfg)
	case ResponseModeQuiet:
		cfg.ChatInEnabled = boolPointer(false)
		cfg.ChatInLevel = ChatInLevelOff
		cfg.NaturalInterjectionEnabled = boolPointer(false)
		clearChatInFineTuning(cfg)
	case ResponseModeActive:
		cfg.ChatInEnabled = boolPointer(true)
		cfg.ChatInLevel = ChatInLevelHigh
		cfg.NaturalInterjectionEnabled = boolPointer(false)
		clearChatInFineTuning(cfg)
	case ResponseModeSuperActive:
		// 回复欲望由模式直接控制，不再依赖旧的自然插话开关。
		cfg.ChatInEnabled = boolPointer(true)
		cfg.ChatInLevel = ChatInLevelMax
		cfg.NaturalInterjectionEnabled = boolPointer(false)
		clearChatInFineTuning(cfg)
	case ResponseModeStandard:
		cfg.ChatInEnabled = boolPointer(true)
		cfg.ChatInLevel = ChatInLevelLow
		cfg.NaturalInterjectionEnabled = boolPointer(false)
		clearChatInFineTuning(cfg)
	case ResponseModeCustom:
		// Keep the detailed chat-in controls untouched.
	}
}

// clearChatInFineTuning 清理旧阈值和采样率；冷却是独立设置，切换模式时保留。
func clearChatInFineTuning(cfg *BotConfig) {
	cfg.ChatInThreshold = 0
	cfg.ChatInChance = 0
}

// replyEmojiRule 对所有表达风格生效。模型不加约束就爱往回复里塞 emoji，而
// 提示词此前没有任何一条管这件事——群友风格里只有「颜文字最多一个」，那说的是
// (╹◡╹) 这类字符拼的表情，模型不会认为它管得着 😂。
const replyEmojiRule = "回复里不要用任何彩色 emoji（😂🤣👍✨ 等），用文字表达情绪。"

const replyUnclosedBracketRule = "日常聊天直接说话，不在括号里加内心独白、舞台动作或吐槽，也别拿行尾「（」当口癖；必要的信息注释、缩写解释、代码、数学表达式和引用原文照常使用括号。"

const replyBlankLineRule = "正文自然换行排版，简短回答不凑列表，说清就停；需要分多条气泡发送时，把每条放进 send 的 messages 数组对应元素（元素内换行保留在同一条里，不再自动拆条）。"

const replyCompactPacingRule = "聊天节奏：像真人发消息，一条说一件事，话多就分几条发；要详细说明或步骤时按需答全，少说套话、复读和「好家伙/刚xxx就xxx」类模板衔接。"

const replyConversationalIntentRule = "先分清闲聊还是求助：闲聊顺着聊，不复述原话也不必每条都反问或给空泛建议；群友玩梗或抛二选一时顺着人设干脆表态接一句，不两头端水、不凑 1. 2. 3. 清单，也别在没人问时自曝 AI 能力限制；求助、评价或技术问题直接给核心判断与依据，缺关键信息再问；裸缩写或多义词简练点出主流义项再问哪块。"

const replySegmentationRule = "当前开启自然分条：一条说一层意思，随口接茬一句说透就发一条，有判断加理由或具体点评就自然拆成两三条发，日常短句末尾通常不加句号，不把多件事挤成一长段，也不把同一段结构化总结或列表拆碎。需要分条的全部内容一次写进这次 send 的 messages 数组（数组一个元素就是一条气泡，元素内换行留在同一条里），别只发「我看看」之类预告就结束。闲聊示例：messages=[\"我去 这也太大只了\", \"想rua\"]；列项示例：messages=[\"结论\", \"配置：\\n1. 一\\n2. 二\", \"补充\"]。"

const replyDocumentDeliveryRule = "详细长文按主要部分分条（如多天行程按天、教程按阶段），每部分作为 messages 数组的一个元素、内部换行排版、标题带正文，省掉多余开场。示例：messages=[\"## 第一天\\n当天安排与交通\", \"## 第二天\\n当天安排与交通\"]。闲聊和简短问答照自然节奏。"

const replySegmentationMarkerOnlyRule = "当前关闭多条发送：默认只发送一条消息（messages 数组只放 1 个元素，内部可换行），除非本轮用户明确要求分条。"

const replyProportionRule = "篇幅按内容自然决定：闲聊几句说透就停，技术细节、作品点评或查到的干货该展开就讲透，值得附仓库/原文链接时直接给；不灌水、不强行附固定追问或客套收尾。"

const replyRichTextLayoutRule = "本平台按 Markdown 渲染富文本。分节讲资料用 ### 小标题并与下文空行；多维横向对比（渠道、方案、参数、价格）优先用紧凑表格，不便列表格时用「- **短标签**：精炼说明」（括号举例放加粗外，同一条内少叠加粗，长条目之间空行）。一两句闲聊照常写，不加格式。"

const replyCasualTakeRule = "群聊口径：紧扣开头人设，日常闲聊或接梗只抛一个点、一两条短句说完，句末通常不加句号、不凑 1. 2. 3. 清单；没人问时别自曝「听不到/看不到/云聊」等 AI 限制，玩梗或二选一干脆表态不端水；裸缩写简练列主流义项再问哪块；不盘点无关画面，不算分钟差，不主动解梗图题，单表情包可 react 或 silent=true。"

const replyPrivateCasualTakeRule = "私聊口径：紧扣开头人设，先看懂对方晒图或发问的核心纠结点给明确判断，不逐项播报次要指标或按分钟复盘时间线；正经求助照常答全。"

// 回复表达规则的覆盖登记。带发送控制标记（分条、消息内换行、模式前缀）的几段，
// 标记由发送层解析，界面上改措辞时标记本身必须原样保留。
const replyMarkerUsage = "里面的发送控制标记要原样保留，写错了分条和换行会失效。"

func styleSpec(key, title, usage, text string, vars ...PromptVar) *PromptSpec {
	return registerPrompt(PromptSpec{Key: "reply.style." + key, Group: PromptGroupReplyStyle, Title: title, Usage: usage, Default: text, Vars: vars})
}

var (
	promptReplyConversationalIntentSpec = styleSpec("conversational_intent", "聊天还是求助", "每轮注入：先分清对方在聊天还是求助，闲聊不自动给建议、不追问。", replyConversationalIntentRule)
	promptReplyCompactPacingSpec        = styleSpec("compact_pacing", "聊天节奏", "每轮注入：尽量少发几条，按自然停顿分条。", replyCompactPacingRule)
	promptReplyEmojiSpec                = styleSpec("emoji", "不用 emoji", "每轮注入：回复里不用彩色 emoji。", replyEmojiRule)
	promptReplyUnclosedBracketSpec      = styleSpec("unclosed_bracket", "括号使用", "每轮注入：闲聊不套用括号吐槽，保留必要注释、明确要求的写法和句尾单独的「（」。", replyUnclosedBracketRule)
	promptReplyBlankLineSpec            = styleSpec("blank_line", "换行协议", "每轮都注入：自然排版与显式另起消息的标记。"+replyMarkerUsage, replyBlankLineRule)
	promptReplySegmentationSpec         = styleSpec("segmentation", "自然分条", "开启自然分条时每轮注入：按意群决定在哪里另起一条。"+replyMarkerUsage, replySegmentationRule)
	promptReplySegmentationOffSpec      = styleSpec("segmentation_off", "关闭多条发送", "关闭自然分条时替代上一条：默认只发一条。"+replyMarkerUsage, replySegmentationMarkerOnlyRule)
	promptReplyDocumentDeliverySpec     = styleSpec("document_delivery", "长文分组", "每轮注入：详细长文按主要部分分条，部分内部换行排版。"+replyMarkerUsage, replyDocumentDeliveryRule)
	// replyDeliveryChoiceRule 定义在 reply_delivery_mode.go，只在这里用，登记也放这里。
	promptReplyDeliveryChoiceSpec    = styleSpec("delivery_choice", "本轮发送方式", "每轮都注入：用户本轮要求一次发完或分条发时，用哪个前缀标记覆盖默认设置。"+replyMarkerUsage, replyDeliveryChoiceRule)
	promptReplyRichTextLayoutSpec    = styleSpec("rich_text_layout", "富文本排版", "只在 Telegram 这类会渲染 Markdown 的平台写入稳定系统头：分节用 ### 小标题并空行，多维对比优先用表格，长列表只加粗短标签并留空行。", replyRichTextLayoutRule)
	promptReplyCasualTakeSpec        = styleSpec("casual_take", "闲聊表态", "只在群聊写入稳定系统头：紧扣开头人设，不复述剧情凑对联，不做梗图里没人问的题；单发表情包可贴表情或沉默。", replyCasualTakeRule)
	promptReplyPrivateCasualTakeSpec = styleSpec("private_casual_take", "私聊闲聊检查", "只在私聊写入稳定系统头：紧扣开头人设，闲聊晒图抓核心点接话，不逐项报数据、不按分钟复盘时间线，正事照常答全。", replyPrivateCasualTakeRule)
	promptReplyProportionSpec        = styleSpec("proportion", "回答的篇幅", "每轮注入：按内容自然决定篇幅与是否附链接。", replyProportionRule)
)

// replyPresentationPrompt contains shared delivery rules, independent of persona.
//
// 人设相关的那几项（自称、句尾语气词、动作描写）不在这里了：它们是「这个角色怎么
// 说话」，现在整份写在 SOUL.md 里。旧配置里填过的值由 foldLegacyPersona 在读配置时
// 并进正文，见 persona_legacy.go。
//
// configs 传机器人配置时读它的覆盖值，不传时用内置默认值。
func replyPresentationPrompt(naturalSplit bool, configs ...BotConfig) string {
	overrides := promptOverridesOf(configs)
	segmentation := overrides.text(promptReplySegmentationSpec)
	if !naturalSplit {
		segmentation = overrides.text(promptReplySegmentationOffSpec)
	}
	return strings.TrimSpace(strings.Join([]string{
		overrides.text(promptReplyConversationalIntentSpec),
		overrides.text(promptReplyCompactPacingSpec),
		overrides.text(promptReplyEmojiSpec),
		overrides.text(promptReplyUnclosedBracketSpec),
		overrides.text(promptReplyBlankLineSpec),
		segmentation,
		overrides.text(promptReplyDocumentDeliverySpec),
		overrides.text(promptReplyDeliveryChoiceSpec),
		overrides.text(promptReplyLineBreakChoiceSpec),
		overrides.text(promptReplyProportionSpec),
	}, "\n"))
}

// replyPresentationOverride 在本轮的分条方式和配置默认不同时（用户本轮要求「一次
// 发完」，或在关掉自然分条的配置下要求按内容分条），给出覆盖 head 里默认分条规则
// 的那一句；相同时为空。
func replyPresentationOverride(cfg BotConfig, event MessageEvent) string {
	natural := !chatSplitLimitsForEvent(cfg, event).SingleMessage
	if natural == !chatSplitLimitsFrom(cfg).SingleMessage {
		return ""
	}
	overrides := promptOverridesOf([]BotConfig{cfg})
	segmentation := overrides.text(promptReplySegmentationSpec)
	if !natural {
		segmentation = overrides.text(promptReplySegmentationOffSpec)
	}
	return "本轮的分条方式和上面的默认设置不同，以这一条为准：" + segmentation
}

const catgirlNoActionRule = "不要这样：不写 *蹭蹭*、（歪头）这类动作描写和旁白，聊天窗口不是文字扮演。"

// 聊天体量的投递参数：真人发的是短消息，不是几百字一坨；连发之间有打字间隔。
// 这两项是 DefaultBotConfig 的默认值，不再由风格钳定，用户在 WebUI 里说了算。
const (
	chatReplyChunkSize      = 400
	chatSendChunkIntervalMS = 1200
)

// defaultForwardReplyThreshold 是新建 OneBot 机器人的合并转发字数默认值。
//
// 240 字大约是 QQ 聊天窗口一屏的量：再长就该收进转发卡片，否则一次回复刷掉整个
// 群的可视区域。以前是 140，两三条正常分条的回答加起来就过线，聊天也被收进卡片。只作用于新建配置——0 仍然表示「关掉这条触发」，已经在
// 跑的部署升级后不会凭空多出转发卡片（见 BotConfig.WithDefaults）。
const defaultForwardReplyThreshold = 240

const replyDepthClosingAnchor = "输出前看清这轮的核心点：直给真判断和有信息量的内容（方案里的漏洞和关键风险直接指出），不敷衍、不灌水，也不必强行附加客套收尾。"

const replyToolResultBrevityRule = "【写最终回复前】工具结果是你的参考素材，只写材料支持的事实，挑出真正有信息量、对方关心的核心结论和关键细节，用自己的话自然表达，值得附链接时直接给，不照抄原文也不加套话。"

var promptReplyToolResultBrevitySpec = styleSpec("tool_result_brevity", "工具结果后：自然整理", "群聊里工具跑完后的那一步临时接在请求末尾，不进上下文：只写材料支持的事实，挑出核心结论和关键细节自然表达。", replyToolResultBrevityRule)

// replySubtaskResultRule 在群聊里跑过 subtask 调研之后代替上面那条。委派调研的问题本来
// 就要一份整理过的答案，旧版「一两句、几十个字」会把它压成一句「先别信」：线上问
// 一封 NVIDIA 招聘邮件真假，Worker 查回四条核验要点，最终只发出 143 字。闲聊和普通
// 搜索仍走上面那条，群聊篇幅规则不放宽。
const replySubtaskResultRule = "【写最终回复前】上面是委派调研查回来的结果。这一问值得认真查，就把结论和支撑它的要点完整写给对方：先一句结论，再按需要分条写清依据、怎么核实或怎么做，附来源链接；篇幅够讲清楚就行，不要为了简短删掉对方用得上的要点。只写和这一问有关的，不照抄 Worker 的措辞和免责声明，不用「根据资料」这类话开头。"

var promptReplySubtaskResultSpec = styleSpec("subtask_result", "调研结果后：完整整理", "群聊里跑过 subtask 调研后，代替「工具结果后：自然整理」临时接在请求末尾：把调研结论和要点完整写出来。", replySubtaskResultRule)

var promptReplyDepthAnchorSpec = styleSpec("depth_anchor", "收尾：直给核心判断", "每轮放在尾部最后、紧跟人设收尾提醒：输出前看清核心点，直给真判断和有信息量的内容。", replyDepthClosingAnchor)
