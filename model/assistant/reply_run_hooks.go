// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 只在能查网页的主回复首轮提示选源。工具调用后改为提供执行记录，两者都不进入历史。
const firstLookupHint = `<system_note>本轮还没查资料。问题要靠公开事实回答，先调用 search(action="web")，有歧义也先搜对方给的原词，不加猜测。项目实现优先读源码，群内旧事查聊天记录。闲聊、推理或明确不联网时照常直接回应。</system_note>`

// 只给当前请求实际提供了 send.rich 的会话提示投递方式。放在查到的材料和执行状态后，
// 不改历史、工具选择或模型调用次数。
const telegramRichDeliveryHint = "本轮通过 Telegram 发送。只有闲聊和简短回答直接写正文。要分段解释、给多项建议、汇总工具结果、做对比或写公式时，最后一步单独调用 send(rich=...)，把完整 Markdown 放进 rich，让对方收到一条排版完整的富消息。"

func withTelegramRichHint(req llm.GenerateRequest) llm.GenerateRequest {
	if req.ToolChoice != "" {
		return req
	}
	for _, tool := range req.Tools {
		if tool.Name != agent.FinalizeToolName {
			continue
		}
		props, _ := tool.Parameters["properties"].(map[string]any)
		if props["rich"] != nil {
			req.Messages = append(req.Messages, llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, TrailingSystem: true, Transient: true, Content: telegramRichDeliveryHint})
		}
		break
	}
	return req
}

func newReplyRunHooks(expertAvailable, firstLookup bool) agent.RunHooks {
	type execution struct {
		Tool   string            `json:"tool"`
		Status string            `json:"status"`
		Text   string            `json:"text,omitempty"`
		Target map[string]string `json:"target,omitempty"`
	}
	var records []execution
	consecutiveFailures := 0
	return agent.RunHooks{
		AfterToolCall: func(ctx context.Context, step agent.Step) {
			noteSubtaskProgress(ctx)
			status := "success"
			if step.Error != "" {
				status = "failed"
				consecutiveFailures++
			} else if !step.Skipped {
				consecutiveFailures = 0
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
			entry := execution{Tool: step.Tool, Status: status, Target: target}
			if step.Tool == agent.FinalizeToolName && status == "success" {
				entry.Text = truncateChatHistoryText(step.SentText, 200)
			}
			records = append(records, entry)
		},
		PrepareRequest: func(_ context.Context, req llm.GenerateRequest) (llm.GenerateRequest, error) {
			first := firstLookup
			firstLookup = false
			if len(records) == 0 {
				if first && req.ToolChoice == "" && slices.ContainsFunc(req.Tools, func(tool llm.ToolDefinition) bool { return tool.Name == agent.SearchFamilyName }) {
					req.Messages = append(req.Messages, llm.Message{Role: llm.RoleUser, Content: firstLookupHint, Transient: true})
				}
				return withTelegramRichHint(req), nil
			}
			start := max(0, len(records)-12)
			data, err := json.Marshal(struct {
				Total   int         `json:"total"`
				Omitted int         `json:"omitted"`
				Recent  []execution `json:"recent"`
			}{len(records), start, records[start:]})
			if err != nil {
				return req, err
			}
			content := "<tool_status>\n本轮工具执行状态，由运行时生成：\n" + string(data)
			if slices.ContainsFunc(records[start:], func(e execution) bool { return e.Text != "" }) {
				content += "\nsend 的 text 是本轮已发给用户的文字（长文只列开头），不要重复播报。进度消息不代表任务完成，按工具结果继续处理未交付的部分。"
			}
			if expertAvailable && consecutiveFailures >= 2 {
				content += "\n（提示：工具已连续失败，若问题复杂或排障卡住，可把报错和精简后的关键代码/线索交给 subtask 的 mode=expert 协助定位）"
			}
			content += "\n</tool_status>"
			note := llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, Content: content}
			messages := make([]llm.Message, 0, len(req.Messages)+1)
			messages = append(messages, req.Messages...)
			messages = append(messages, note)
			req.Messages = messages
			return withTelegramRichHint(req), nil
		},
	}
}

// toolExecutionStatusRule 说明「本轮工具执行状态」怎么读，逐字不变，放在稳定头部；
// 只有本轮真正调用过工具后，运行时才把最新回执 JSON 附在当轮请求最末尾，不写进历史前缀。
const toolExecutionStatusRule = "<tool_status>（本轮工具执行状态）在调过工具后附在末尾：success 仍须核对范围，failed/not_executed 不算成功；未出现时表示本轮未调工具，不得声称已查或已完成。制作或修改复杂成果时，交付前按要求用可用的预览、测试或回读核对实际结果，有偏差就局部修正并复查。预览不算交付。同一内容要多种产物时分步复用返回的 draft_id 或路径，避免重复生成。"
