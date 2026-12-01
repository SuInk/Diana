// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// replyUnclosedBracketShortCheck 是头部已完整说明括号规则后，贴在每轮【输出前检查】里的
// 精简防线：省掉每轮重复抄写完整规则，把临近生成的篇幅留给人设口吻与闲聊表态。
const replyUnclosedBracketShortCheck = "括号只留必要注释/代码/公式；不在括号里追加吐槽、内心独白或俏皮话，有必要融入正文；行尾「（」只在偶尔吐槽时用，不要每条都加，正经解答不加。"

func replyUnclosedBracketCheckText(cfg BotConfig) string {
	if cfg.PromptOverrides.isCustomized(promptReplyUnclosedBracketSpec) {
		return cfg.prompt(promptReplyUnclosedBracketSpec)
	}
	return replyUnclosedBracketShortCheck
}

// Keep execution state separate from the model's account of what it has done.
// This temporary request context is rebuilt from actual callbacks; it is never
// saved as user speech, a notebook fact, or another source for history search.
// It is evidence guidance, not a semantic factuality classifier.
func newReplyRunHooks(kind EventKind, configs ...BotConfig) agent.RunHooks {
	type execution struct {
		Tool   string            `json:"tool"`
		Status string            `json:"status"`
		Target map[string]string `json:"target,omitempty"`
	}
	var records []execution
	return agent.RunHooks{
		AfterToolCall: func(_ context.Context, step agent.Step) {
			status := "success"
			if step.Error != "" {
				status = "failed"
			}
			if step.Skipped {
				status = "not_executed"
			}
			target := make(map[string]string)
			// Do not copy arbitrary inputs, credentials, long documents, or output.
			for _, key := range []string{"operation", "scope", "group_id", "target_user_id", "user_id"} {
				if value, ok := step.Input[key].(string); ok && value != "" {
					target[key] = truncateChatHistoryText(value, 100)
				}
			}
			records = append(records, execution{Tool: step.Tool, Status: status, Target: target})
		},
		PrepareRequest: func(_ context.Context, req llm.GenerateRequest) (llm.GenerateRequest, error) {
			start := max(0, len(records)-12)
			data, err := json.Marshal(struct {
				Total   int         `json:"total"`
				Omitted int         `json:"omitted"`
				Recent  []execution `json:"recent"`
			}{len(records), start, records[start:]})
			if err != nil {
				return req, err
			}
			note := llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, Content: "【本轮工具执行状态，由运行时生成】\n" + string(data)}
			// Keep the current user input last, but never split a native tool batch.
			at := len(req.Messages)
			if at > 0 && req.Messages[at-1].Role == llm.RoleUser {
				at--
			}
			messages := make([]llm.Message, 0, len(req.Messages)+1)
			messages = append(messages, req.Messages[:at]...)
			messages = append(messages, note)
			req.Messages = append(messages, req.Messages[at:]...)
			if len(configs) > 0 {
				// 放在本轮输入和工具目录之后，避免续接历史把表达规则盖过。
				// 不改写历史消息、不拆工具批次，也不事后删正文。
				// 不在这里塞人设原文摘要：实测把「发言极短/想到什么发什么」贴在首步生成前，
				// 会诱导模型跳过搜索和查记录工具直接闲聊收口。
				var parts []string
				parts = append(parts, replyUnclosedBracketCheckText(configs[0]))
				if PlatformSupportsRichText(configs[0].Platform) {
					parts = append(parts, configs[0].prompt(promptReplyRichTextLayoutSpec))
				}
				switch kind {
				case EventKindGroup:
					parts = append(parts, configs[0].prompt(promptReplyCasualTakeSpec))
				case EventKindPrivate:
					parts = append(parts, configs[0].prompt(promptReplyPrivateCasualTakeSpec))
				}
				check := "【输出前检查】\n<system-reminder>\n" + joinPromptSections(parts...) + "\n</system-reminder>"
				req.Messages = append(req.Messages, llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, Content: check})
			}
			return req, nil
		},
	}
}

// toolExecutionStatusRule 说明「本轮工具执行状态」怎么读，逐字不变，放在稳定头部；
// 每步变化的回执 JSON 留在尾部。
const toolExecutionStatusRule = "「本轮工具执行状态」由运行时生成：success 仍须核对结果范围，failed/not_executed 不算查证成功；total=0 表示本轮尚无执行回执，不得声称本轮已查或已完成，旧回复自述不等于回执。"
