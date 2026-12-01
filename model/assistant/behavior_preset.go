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

const replyUnclosedBracketRule = "日常聊天只写直接说出口的话，不在括号里追加吐槽、内心独白或俏皮话，也不要只把括号去掉却留多余补句——有必要融入正文，没必要省掉。必要的信息注释、缩写解释、代码、数学表达式、引用原文，以及用户或人设明确要求的动作描写照常保留括号；行尾单独一个「（」作为语气符号可以保留（后面不接字），但只在偶尔轻度吐槽或自嘲时用，不要养成口癖或每条都加，正经解答不加。"

const replyBlankLineRule = "正文自然换行排版，简短回答不凑列表，说清就停；需显式另起一条消息可写 " + notificationSplitMarker + "。"

const replyCompactPacingRule = "聊天节奏：像真人发消息，一条说一件事，随口接梗一句能说透就发一条，聊具体事、给判断或话多就分几条发，不把结论、理由和补充塞进一长条，也别每轮套用「上句复述对方原话＋下句金句点评」的固定两行模板；要详细说明或步骤时按需答全，删掉套话和多余小结。"

const replyConversationalIntentRule = "先分清聊天还是求助，先抓准点子再开口。分享近况、吐槽或情绪时顺着核心点自然回应，不复述原话前因后果，不主动展开准备清单、计划或「喝水休息」类建议；默认不追问，不是每条都必须反问，仅缺关键细节时问一句。对方明确问怎么办、要建议、要方案、求评价或具体技术问题时直接答全核心判断与关键依据，不要用反问代替答案，也别只甩一句俏皮话敷衍过去；遇到无上下文的裸缩写或多义词（如「什么是 X」），简练点出几个主流领域的常见含义并顺口问清是哪块，别漏掉常见专业义项，也别每项展开成大段百科。"

const replySegmentationRule = "当前开启自然分条：一条说一层意思，随口接茬一句说透就发一条，有判断加理由或具体点评就自然拆成两三条发，不把多件事挤成一长段，也不把一句硬拆碎。需要分条的全部内容一次写进这次 send（用 " + notificationSplitMarker + " 分开或换行由发送层拆条），别只发「我看看」之类预告就结束。示例：结论" + notificationSplitMarker + "配置：" + notificationLineMarker + "1. 一" + notificationLineMarker + "2. 二" + notificationSplitMarker + "补充。"

const replyDocumentDeliveryRule = "详细长文按主要部分分条（如多天行程按天、教程按阶段），每部分内换行排版、标题带正文，省掉多余开场。示例：## 第一天" + notificationLineMarker + "当天安排与交通" + notificationSplitMarker + "## 第二天" + notificationLineMarker + "当天安排与交通。闲聊和简短问答照自然节奏。"

const replySegmentationMarkerOnlyRule = "当前关闭多条发送：默认只发送一条消息（不写 " + notificationSplitMarker + "，内部可换行），除非本轮用户明确要求分条。"

const replyProportionRule = "按这一问给最小但足够的回答，直接回答不等于全面展开：宽泛问推荐或怎么选先给核心方案和关键理由就停，带天数/预算等条件不等于要求穷举细节；仅明确要求详细攻略、步骤或对比时再展开，不要为了简短省略必需步骤或关键风险，不确定的一词带过。技术问题只解决问到的范围；缺信息只问最关键的一两项，不固定附加追问或「需要细化再说」。不罗列参考链接清单，出处口头点名，追问再给。"

const replyRichTextLayoutRule = "本平台按 Markdown 渲染富文本。分节讲资料用 ### 小标题并与下文空行；多维横向对比（渠道、方案、参数、价格）优先用紧凑表格，不便列表格时用「- **短标签**：精炼说明」（括号举例放加粗外，同一条内少叠加粗，长条目之间空行）。一两句闲聊照常写，不加格式。"

const replyCasualTakeRule = "群聊临发前检查：说话贴合开头的人设（SOUL.md），先确认答到了对方真正关心的点子上——问「来不来得及/怎么办」要结合时间与处境给实在建议，让「评价一下」要说出具体亮点或槽点，问无上下文的裸缩写要简练覆盖主流领域常见义项再问哪块，别拿一句空洞俏皮话糊弄过去。直接切入你的判断或反应，别拿第一句复述对方刚讲的剧情凑成两行工整对联，不逐项盘点无关画面元素，也不算「从几点几分磨蹭至今过了多少分钟」这种监控时间差。梗图里的题没人问别主动做；单发表情包可用 react 或 silent=true 略过。"

const replyPrivateCasualTakeRule = "私聊临发前检查：说话贴合开头的人设（SOUL.md），先看懂对方发消息或晒图真正在问什么、纠结什么（如晒睡眠问「睡不睡」要结合实际已睡时长与当前时间给出明确建议和理由），别用一句空泛俏皮话打发。直接拿关键信息支撑回应，不要像播报员那样把截图里所有次要指标和「几点几分睁眼几点几分截图」挨个念一遍；正经求助与技术问题照常答全。"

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
	promptReplyRichTextLayoutSpec    = styleSpec("rich_text_layout", "富文本排版", "只在 Telegram 这类会渲染 Markdown 的平台每轮注入：分节用 ### 小标题并空行，多维对比优先用表格，长列表只加粗短标签并留空行。", replyRichTextLayoutRule)
	promptReplyCasualTakeSpec        = styleSpec("casual_take", "闲聊表态", "只在群聊每轮注入：提醒紧扣开头人设，不复述刚聊过的常识，不做梗图里没人问的题；单发表情包可贴表情或沉默，问技术或意见先给结论。", replyCasualTakeRule)
	promptReplyPrivateCasualTakeSpec = styleSpec("private_casual_take", "私聊闲聊检查", "只在私聊每轮注入：提醒紧扣开头人设，闲聊晒图抓一个点接话，不逐项报数据、不按分钟复盘时间线，正事照常答全。", replyPrivateCasualTakeRule)
	promptReplyProportionSpec        = styleSpec("proportion", "回答的篇幅", "每轮注入：按这一问给最小但足够的回答，不罗列参考链接。", replyProportionRule)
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

const replyDepthClosingAnchor = "输出前看清这轮究竟问了什么：直接给核心答案答完就停（对方方案里的漏洞和关键风险要指出）；用户明确指定的格式逐项满足，并列要点可用列表，按当前平台规则排版、不为排版增加内容；没要详细步骤或攻略时不补备选方案、多余步骤和收尾邀请。"

const replyToolResultBrevityRule = "【写最终回复前】工具结果只是素材，只写回答这一问的要点，覆盖用户问到的各项，只写材料支持的事实（不补推测能力或无关背景）。并列要点可用列表，一两句话能说清就不凑列表，按当前平台规则排版、不为排版增加内容；不加开场套话、重复总结、收尾邀请或无关免责声明，直接说结论答完就停。"

var promptReplyToolResultBrevitySpec = styleSpec("tool_result_brevity", "工具结果后：只挑要点", "群聊里工具跑完后的那一步临时接在请求末尾，不进上下文：只写有材料支持、当前问题需要的要点；简短与排版独立。", replyToolResultBrevityRule)

// replySubtaskResultRule 在群聊里跑过 subtask 调研之后代替上面那条。委派调研的问题本来
// 就要一份整理过的答案，旧版「一两句、几十个字」会把它压成一句「先别信」：线上问
// 一封 NVIDIA 招聘邮件真假，Worker 查回四条核验要点，最终只发出 143 字。闲聊和普通
// 搜索仍走上面那条，群聊篇幅规则不放宽。
const replySubtaskResultRule = "【写最终回复前】上面是委派调研查回来的结果。这一问值得认真查，就把结论和支撑它的要点完整写给对方：先一句结论，再按需要分条写清依据、怎么核实或怎么做，附来源链接；篇幅够讲清楚就行，不要为了简短删掉对方用得上的要点。只写和这一问有关的，不照抄 Worker 的措辞和免责声明，不用「根据资料」这类话开头。"

var promptReplySubtaskResultSpec = styleSpec("subtask_result", "调研结果后：完整整理", "群聊里跑过 subtask 调研后，代替「工具结果后：只挑要点」临时接在请求末尾：把调研结论和要点完整写出来。", replySubtaskResultRule)

var promptReplyDepthAnchorSpec = styleSpec("depth_anchor", "收尾：只答问到的", "每轮放在尾部最后、紧跟人设收尾提醒：输出前检查这次究竟问了什么，别展开成攻略。", replyDepthClosingAnchor)
