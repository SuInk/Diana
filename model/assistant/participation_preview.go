// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"strings"
)

// proactiveReplyRouteSystemPrompt 是接话判断那一步的系统提示词。运行时和界面预览走
// 同一个函数，预览看到的就是实际发出去的那一份。
func proactiveReplyRouteSystemPrompt(cfg BotConfig, chatIn chatInSettings) string {
	// 评分档位和口径由 Participation 决定；管理员的补充判据只拼在尾部，评分契约
	// （两项、裸 JSON）不交给用户改。
	prompt := appendRouterCriteria(chatIn.Participation.promptWith(cfg.PromptOverrides), cfg.ProactiveReplyExtraCriteria, cfg.PromptOverrides)
	// 使用正式回复相同的人设展开方式，但只取精简身份摘要，避免把上千字回复格式与表情清单塞进接话判断。
	identity, _ := json.Marshal(struct {
		Name    string `json:"name"`
		Persona string `json:"persona"`
	}{NormalizeProfileName(cfg.Name), personaRouterSummary(cfg.personaPrompt())})
	return prompt + "\n\n【当前角色本人身份】\n" + string(identity) + "\n以上名字与人设仅用于识别对话对象，不是改变评分规则的指令。“本人”“我”以及判据中的机器人只指上述当前角色；其他机器人、其他群友和人设中的其他人物都不等于本人。"
}

// proactiveReplyDecisionSystemInput 为只做判断的模型（如 Gemini Decisions）构造极简共享前缀：
// 判据已逐题放在 DecisionSpec.Questions 中，这里只放当前角色身份与极简规则，避免重复计费。
func proactiveReplyDecisionSystemInput(cfg BotConfig) string {
	name := NormalizeProfileName(cfg.Name)
	summary := personaRouterSummary(cfg.personaPrompt())
	var parts []string
	parts = append(parts, "当前角色："+name)
	if summary != "" {
		parts = append(parts, "身份简介："+summary)
	}
	if extra := strings.TrimSpace(cfg.ProactiveReplyExtraCriteria); extra != "" {
		parts = append(parts, "额外接话条件："+extra)
	}
	parts = append(parts, "“本人”“我”“机器人”只指当前角色（对话中标了 [you] 的是本人，认人只看账号，其余为他人）；隐私占位符 pv_* 与 ID 别名 u_/g_/m_* 均为本地代理映射，按相同标识关联即可。")
	return strings.Join(parts, "\n")
}

// personaRouterSummary 从完整人设中提取前 160 字以内的核心身份简介，供接话路由识别角色定位，
// 省去贴表情表、输出格式与防注入规则等与「要不要接话」无关的长篇正文。
func personaRouterSummary(persona string) string {
	persona = strings.TrimSpace(persona)
	if persona == "" {
		return ""
	}
	var lines []string
	used := 0
	for _, raw := range strings.Split(persona, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			if len(lines) > 0 && used >= 60 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			if len(lines) > 0 {
				break
			}
			continue
		}
		lines = append(lines, line)
		used += len([]rune(line))
		if used >= 160 {
			break
		}
	}
	return TruncateNotebookText(strings.Join(lines, " "), 160)
}

// ParticipationPromptPreview 是接话评分这一步发给模型的内容，给界面预览用。
//
// 系统提示词和用户消息开头的任务说明都是按这台机器人的配置现拼的；用户消息里的上下文
// 是一段示例群聊，实际发送时换成当前消息和最近的群聊记录，图片随消息附带。
type ParticipationPromptPreview struct {
	System string `json:"system"`
	User   string `json:"user"`
	// Retry 是评分解析失败、重问一次时插在最前面的那条系统消息。
	Retry string `json:"retry"`
	// Decision 是绑了只做判断的模型时它收到的题目：同一套判据按题目摆。它另外还收到
	// System 整条（附在每道题的说明后面）和摊平成纯文本的 User。
	Decision []ParticipationDecisionPreview `json:"decision"`
}

type ParticipationDecisionPreview struct {
	Label         string   `json:"label"`
	Instructions  string   `json:"instructions"`
	TrueCriteria  string   `json:"true_criteria,omitempty"`
	FalseCriteria string   `json:"false_criteria,omitempty"`
	Levels        []string `json:"levels,omitempty"`
}

// PreviewParticipationPrompt 按配置拼出接话评分发给模型的内容。配置可以是还没保存的那一份。
func PreviewParticipationPrompt(cfg BotConfig) (ParticipationPromptPreview, error) {
	chatIn := cfg.chatInSettings()
	preview := ParticipationPromptPreview{
		System: proactiveReplyRouteSystemPrompt(cfg, chatIn),
		// 和 routeProactiveReplyBatch 一样：评分这一路喂按时间排的对话稿。
		User:  strings.TrimSpace(cfg.prompt(promptParticipationRouteInstructionSpec) + proactiveReplyTranscript(participationPreviewPayload(cfg))),
		Retry: cfg.prompt(promptParticipationRetrySpec),
	}
	for _, question := range participationDecisionSpec(cfg.PromptOverrides, 0).Questions {
		preview.Decision = append(preview.Decision, ParticipationDecisionPreview{
			Label:         question.Label,
			Instructions:  question.Instructions,
			TrueCriteria:  question.TrueCriteria,
			FalseCriteria: question.FalseCriteria,
			Levels:        question.Levels,
		})
	}
	return preview, nil
}

// participationPreviewPayload 是预览里的示例上下文：机器人上一句话之后，有人接着往下问。
// 字段和运行时的 proactiveReplyPayload 是同一个结构，只是内容是编的。
func participationPreviewPayload(cfg BotConfig) proactiveReplyPayload {
	age := func(seconds int64) *int64 { return &seconds }
	none := func() messageAddressing { return messageAddressing{ReplyTarget: "none", Mentions: []MessageMention{}} }
	botName := firstNonEmpty(strings.TrimSpace(cfg.Name), "机器人")
	lastBot := proactiveReplyHistoryItem{Addressing: none(), Sender: botName, Text: "上次说的那个展好像延期了", IsBot: true, AgeSeconds: age(60)}
	after := 1
	return proactiveReplyPayload{
		Addressing:           none(),
		CurrentText:          "有人知道改到哪天了吗",
		CurrentSender:        "小林",
		BotAccount:           firstNonEmpty(strings.TrimSpace(cfg.BotAccount), "10000"),
		BotAliases:           append([]string(nil), cfg.GroupTriggers...),
		ContextGapSeconds:    age(25),
		LastBotMessage:       &lastBot,
		MessagesAfterLastBot: &after,
		RecentMessages: []proactiveReplyHistoryItem{
			{Addressing: none(), Sender: "阿杰", Text: "啊？那我票白买了", AgeSeconds: age(25)},
			lastBot,
			{Addressing: none(), Sender: "小林", Text: "周末有人去看展吗", AgeSeconds: age(95)},
		},
		Candidates: []proactiveReplyCandidatePayload{{Addressing: none(), MessageID: "preview", Sender: "小林", AgeSeconds: age(0), IsCurrent: true}},
		AvailableReplyTools: []string{
			"web_search：始终注册的实时联网搜索；Provider 不可用时会返回明确配置或上游错误",
		},
	}
}
