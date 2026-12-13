// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// Keep execution state separate from the model's account of what it has done.
// This temporary request context is rebuilt from actual callbacks; it is never
// saved as user speech, a notebook fact, or committed into Response.Transcript.
// It is appended strictly after the current messages (and rolling cache
// breakpoint) only once tools have actually run in this turn, so simple chat
// turns pay zero overhead and multi-step tool loops keep their prefix cache.
// expertAvailable 为真时（机器人配了专家推理模型），工具连续失败 2 次起在这条临时
// 尾部状态里附一句可转交 subtask(mode=expert) 的提示。
func newReplyRunHooks(expertAvailable bool) agent.RunHooks {
	type execution struct {
		Tool   string            `json:"tool"`
		Status string            `json:"status"`
		Target map[string]string `json:"target,omitempty"`
	}
	var records []execution
	consecutiveFailures := 0
	return agent.RunHooks{
		AfterToolCall: func(_ context.Context, step agent.Step) {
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
			records = append(records, execution{Tool: step.Tool, Status: status, Target: target})
		},
		PrepareRequest: func(_ context.Context, req llm.GenerateRequest) (llm.GenerateRequest, error) {
			if len(records) == 0 {
				return req, nil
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
			if expertAvailable && consecutiveFailures >= 2 {
				content += "\n（提示：工具已连续失败，若问题复杂或排障卡住，可把报错和精简后的关键代码/线索交给 subtask 的 mode=expert 协助定位）"
			}
			content += "\n</tool_status>"
			note := llm.Message{Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, Content: content}
			messages := make([]llm.Message, 0, len(req.Messages)+1)
			messages = append(messages, req.Messages...)
			messages = append(messages, note)
			req.Messages = messages
			return req, nil
		},
	}
}

// toolExecutionStatusRule 说明「本轮工具执行状态」怎么读，逐字不变，放在稳定头部；
// 只有本轮真正调用过工具后，运行时才把最新回执 JSON 附在当轮请求最末尾，不写进历史前缀。
const toolExecutionStatusRule = "<tool_status>（本轮工具执行状态）在调过工具后附在末尾：success 仍须核对范围，failed/not_executed 不算成功；未出现时表示本轮未调工具，不得声称已查或已完成。制作或修改复杂成果时，交付前按要求用可用的预览、测试或回读核对实际结果，有偏差就局部修正并复查。预览不算交付。同一内容要多种产物时分步复用返回的 draft_id 或路径，避免重复生成。"
