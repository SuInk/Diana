// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"

	"github.com/SuInk/diana/model/llm"
)

// 意图识别问的本来就是「是不是」「哪一条」「多自然」，只是过去只能让对话模型把
// 答案写成 JSON 再解析回来。下面两张表把同一套判据交给只做判断的模型（Jev 这类
// System One 模型）直接回答，答案按 Path 摆回原来的 JSON 字段，上层的阈值、冷却
// 和日志一行都不用改。对话模型看不到这两张表，走的仍是提示词里的契约。判据取自
// 同一份提示词覆盖，改了哪段两种模型都跟着变。

func participationDecisionSpec(overrides PromptOverrides, burst int) *llm.DecisionSpec {
	chatInLevels, chatInLevelValues := participationChatInLevelsFor(overrides)
	chatInIntro := "没人找机器人时，机器人现在开口是否自然。开口不只是回答问题和闲聊，也包括短评、锐评吐槽、表态、夸奖安慰或贴表情回应。"
	if burst > 0 {
		chatInIntro = "没人找机器人时，读完这批新消息（[burst=1] 到 [current]）后，机器人现在开口（回答、接话、短评、吐槽、表态或贴表情）是否自然。即使最后一条是群友私下对话，只要本批前面有没人回应的公开话题、晒图分享、趣图配吐槽或求助，仍按最适合插话的那条给分。"
	}
	spec := &llm.DecisionSpec{Questions: []llm.DecisionQuestion{
		{
			Key:           "relevance",
			Kind:          llm.DecisionNoul,
			Label:         "在跟本人说话",
			Instructions:  overrides.text(promptParticipationRelevanceIntroSpec) + "\n" + overrides.text(promptParticipationRelevanceNoteSpec) + "\n" + overrides.text(promptParticipationForeignCommandSpec) + "\n" + overrides.text(promptParticipationSharedNoteSpec),
			TrueCriteria:  overrides.text(promptParticipationRelevanceTrueSpec),
			FalseCriteria: overrides.text(promptParticipationRelevanceFalseSpec),
			Path:          "relevance.directed",
			ReasonPath:    "relevance.reason",
		},
		{
			Key:          "chat_in",
			Kind:         llm.DecisionScore,
			Label:        "闲聊适合度",
			Instructions: chatInIntro + "\n" + participationWillingnessPrompt(overrides) + "\n" + overrides.text(promptParticipationChatInNoteSpec) + "\n" + overrides.text(promptParticipationForeignCommandSpec) + "\n" + overrides.text(promptParticipationSharedNoteSpec),
			Levels:       chatInLevels,
			LevelValues:  chatInLevelValues,
			// 最低档是「叫停或机械循环」，ratingsAllow 认的是整 0；不吸附的话 Jev 稳定回
			// 0.01，always 档会在别人叫停后继续接话。分档可改，但解析时要求第一档就是 0.00。
			FloorVerdict: true,
			Min:          0,
			Max:          participationChatInMax,
			Path:         "chat_in.score",
			ReasonPath:   "chat_in.reason",
		},
		{
			Key:           "expects_reply",
			Kind:          llm.DecisionNoul,
			Label:         "在等本人回应",
			Instructions:  participationExpectsReplyIntro,
			TrueCriteria:  overrides.text(promptParticipationExpectsReplyTrueSpec),
			FalseCriteria: overrides.text(promptParticipationExpectsReplyFalseSpec),
			Path:          "relevance.expects_reply",
		},
	}}
	// 合并评分时 [burst=k] 那几条逐条一道是非题，和 relevance 同一套判据，见 proactiveReplyTranscript。
	for k := 1; k <= burst; k++ {
		spec.Questions = append(spec.Questions, llm.DecisionQuestion{
			Key:           fmt.Sprintf("burst_%d", k),
			Kind:          llm.DecisionNoul,
			Label:         fmt.Sprintf("[burst=%d] 那条在跟本人说话", k),
			Instructions:  fmt.Sprintf("只看对话稿里标了 [burst=%d] 的那一条，判断它是不是明确在跟当前角色本人说话；不看当前消息和其它连发。@ 或回复别人（只标了 [reply:某人]、[at:某人] 而没有 [reply:you]、[at:you]）是在找别人，认人只看账号，哪怕对方昵称和本人别名相同也填否；标了 [replied] 的填否。\n", k) + overrides.text(promptParticipationRelevanceIntroSpec),
			TrueCriteria:  overrides.text(promptParticipationRelevanceTrueSpec),
			FalseCriteria: overrides.text(promptParticipationRelevanceFalseSpec),
			Path:          fmt.Sprintf("burst_%d.directed", k),
			ReasonPath:    fmt.Sprintf("burst_%d.reason", k),
		}, llm.DecisionQuestion{
			Key:           fmt.Sprintf("burst_%d_expects_reply", k),
			Kind:          llm.DecisionNoul,
			Label:         fmt.Sprintf("[burst=%d] 那条在等本人回应", k),
			Instructions:  fmt.Sprintf("只看对话稿里标了 [burst=%d] 的那一条。", k) + participationExpectsReplyIntro,
			TrueCriteria:  overrides.text(promptParticipationExpectsReplyTrueSpec),
			FalseCriteria: overrides.text(promptParticipationExpectsReplyFalseSpec),
			Path:          fmt.Sprintf("burst_%d.expects_reply", k),
		})
	}
	if burst > 0 {
		options := []llm.DecisionOption{{Value: "current", Description: "最适合闲聊插话的是标了 [current] 的这一条（或不插话时的默认项）"}}
		for k := 1; k <= burst; k++ {
			options = append(options, llm.DecisionOption{
				Value:       fmt.Sprintf("burst_%d", k),
				Description: fmt.Sprintf("最适合闲聊插话的是标了 [burst=%d] 的这一条", k),
			})
		}
		spec.Questions = append(spec.Questions, llm.DecisionQuestion{
			Key:          "chat_in_target",
			Kind:         llm.DecisionChoice,
			Label:        "闲聊插话的目标消息",
			Instructions: "如果要在这一批新消息里闲聊插一句，最应该回应并引用哪一条？不插话或回应最后一条时选 current。",
			Options:      options,
			Path:         "chat_in.target",
		})
	}
	return spec
}
