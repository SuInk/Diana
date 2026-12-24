// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"

	"github.com/SuInk/diana/model/llm"
)

const (
	memorySubmitToolName = "memory_submit"
	dreamSubmitToolName  = "dream_submit"
	// 短窗合批一次覆盖多人对话，最多 8 条记忆候选；摘要最多 6 条外加固定的一条 thread 便签。
	memoryGateMaxCandidates    = 8
	memoryGateMaxSpeakers      = 8
	memorySummaryMaxCandidates = 7
	dreamMaxMemoryOps          = 12
	dreamMaxSummaries          = 6
)

type memoryLLMOutput struct {
	Raw   string
	Model string
	Usage llm.Usage
}

// memoryCandidateSchema 描述一条候选记忆。存储层要校验的枚举全部写进 schema，
// 于是非法的 kind 或 visibility 在解码阶段就写不出来，而不是一路走到 Go 代码
// 才被拒绝——记忆作业跑在后台，被拒绝就是静默丢一条记忆。
func memoryCandidateSchema(contentDescription string, actions, kinds, sourceTypes, visibilities []string) map[string]any {
	return toolObjectSchema(
		[]string{"action", "key", "kind", "topic", "source_type", "confidence", "importance", "visibility", "sensitive"},
		map[string]any{
			"action":         toolEnumParam("upsert 新增、确认或更新；用户明确否定旧记录且未给出新事实，或要求忘记时，用原 key 做 forget", actions...),
			"key":            toolStringParam("稳定且颗粒度足够细的记忆键，例如 preference.food.spicy"),
			"kind":           toolEnumParam("记忆类型", kinds...),
			"topic":          toolStringParam("简短主题"),
			"entity":         toolStringParam("记忆涉及的实体，可选"),
			"content":        toolStringParam(contentDescription),
			"evidence":       toolStringParam("explicit 写入必填，逐字摘自 source_index 对应的 text，连续且不超过 60 字"),
			"source_type":    toolEnumParam("来源类型", sourceTypes...),
			"confidence":     toolNumberParam("0 到 1；inferred 必须不低于 0.90", 0, 1),
			"importance":     toolNumberParam("0 到 1", 0, 1),
			"visibility":     toolEnumParam("可见范围", visibilities...),
			"sensitive":      toolBoolParam("医疗、心理、财务、身份凭证、住址、联系方式、隐私关系等为 true"),
			"retention_days": toolIntParam("保留天数，0 表示不过期", 0, 3650),
			"source_index":   toolIntParam("这条候选出自 current_batch 的第几条，从 0 开始；只给了 current 时填 0", 0, 32),
		},
	)
}

// memorySubmitTool 组装一次记忆作业的提交工具。extra 是这种作业另外要的字段。
func memorySubmitTool(description string, maxItems int, candidate map[string]any, extra map[string]any) llm.ToolDefinition {
	properties := map[string]any{
		"memories": map[string]any{
			"type":        "array",
			"description": "候选记忆列表；没有候选时提交空数组",
			"maxItems":    maxItems,
			"items":       candidate,
		},
	}
	for name, schema := range extra {
		properties[name] = schema
	}
	return llm.ToolDefinition{
		Name:        memorySubmitToolName,
		Description: description,
		Parameters:  toolObjectSchema([]string{"memories"}, properties),
	}
}

// memorySpeakerAISchema 是门控顺带给出的「发言者像不像 AI」，见 user_ai_judgment.go。
func memorySpeakerAISchema() map[string]any {
	return toolObjectSchema([]string{"likelihood", "reason"}, map[string]any{
		"likelihood": toolNumberParam("当前发言者这个账号是机器人或 AI 自动发言的可能性，0 到 1", 0, 1),
		"reason":     toolStringParam("不超过 40 字的最关键依据"),
	})
}

func memorySpeakerAIBatchSchema() map[string]any {
	return toolItemsParam("多人对话中每位发言者的 AI 发言判定，同一账号只给一次", memoryGateMaxSpeakers,
		[]string{"user_id", "likelihood", "reason"},
		map[string]any{
			"user_id":      toolStringParam("发言者 user_id，必须来自 current_batch"),
			"source_index": toolIntParam("该发言者的消息在 current_batch 中的下标，从 0 开始", 0, 32),
			"likelihood":   toolNumberParam("该账号是机器人或 AI 自动发言的可能性，0 到 1", 0, 1),
			"reason":       toolStringParam("AI 判定的简短依据"),
		},
	)
}

func memoryGateSubmitTool() llm.ToolDefinition {
	return memorySubmitTool(
		"提交本次短窗合批的候选长期记忆、发言者 AI 判定、机器人心情变化，以及当前会话进行状态。",
		memoryGateMaxCandidates,
		memoryCandidateSchema(
			"只写发言者本人的事实、偏好、长期要求或重要经历，用第三人称。不要收录问答实录或机器人给出的答案细节；纠错只保留有依据的更正，forget 时可为空",
			[]string{string(MemoryActionUpsert), string(MemoryActionForget)},
			[]string{string(MemoryKindFact), string(MemoryKindPreference), string(MemoryKindEpisode), string(MemoryKindInstruction)},
			[]string{string(MemorySourceExplicit), string(MemorySourceInferred)},
			[]string{string(MemoryVisibilitySession), string(MemoryVisibilityUser)},
		),
		map[string]any{
			"speaker_ai":       memorySpeakerAISchema(),
			"speaker_ai_batch": memorySpeakerAIBatchSchema(),
			"mood_delta":       toolIntParam("这批对话整体对机器人心情的影响，-3 到 3，普通对话填 0", -3, 3),
			"thread":           toolStringParam("可选，300 字以内。只记话题进展和未决事项。谁否认了什么必须有本人原话，指代不明时只写待核实，不从旧便签推断。"),
		},
	)
}

func dreamSubmitTool() llm.ToolDefinition {
	opSchema := toolObjectSchema(
		[]string{"action", "key", "kind", "topic", "confidence", "importance", "visibility", "sensitive"},
		map[string]any{
			"action":          toolEnumParam("upsert=新增或更新；merge=合并重复记忆并淘汰 obsolete_keys；correct=根据上下文纠错改写；forget=清理玩梗误记或已推翻条目；public_wiki=提纯本群公共词条/黑话/共识", "upsert", "merge", "correct", "forget", "public_wiki"),
			"subject_user_id": toolStringParam("归属发言者 user_id；群公共词条(public_wiki)或本群约定留空"),
			"subject_name":    toolStringParam("归属发言者昵称，可选"),
			"key":             toolStringParam("稳定且颗粒度清晰的记忆键，如 preference.drink.coffee 或 wiki.server.miku"),
			"obsolete_keys":   toolStringArrayParam("action=merge 时被合并淘汰的旧重复 key 列表（同一归属人下）"),
			"kind":            toolEnumParam("记忆类型", string(MemoryKindFact), string(MemoryKindPreference), string(MemoryKindEpisode), string(MemoryKindInstruction)),
			"topic":           toolStringParam("简短主题"),
			"entity":          toolStringParam("关联核心实体（用于跨会话一跳关联召回，建议填写）"),
			"content":         toolStringParam("自包含、无相对时间的第三人称事实；forget 时可为空"),
			"evidence":        toolStringParam("不超过 60 字的对话依据片段"),
			"confidence":      toolNumberParam("0 到 1", 0, 1),
			"importance":      toolNumberParam("0 到 1", 0, 1),
			"visibility":      toolEnumParam("可见范围；public_wiki 固定填 session", string(MemoryVisibilitySession), string(MemoryVisibilityUser)),
			"sensitive":       toolBoolParam("涉及隐私、医疗、财务、住址联系方式等为 true"),
			"retention_days":  toolIntParam("保留天数，0 表示长期保留", 0, 3650),
			"reason":          toolStringParam("做梦变更原因（为何纠错、合并了哪几条或为何提纯），展示在控制台账本中"),
		},
	)
	summarySchema := toolObjectSchema(
		[]string{"key", "topic", "content", "importance", "confidence", "sensitive"},
		map[string]any{
			"key":        toolStringParam("summary.<YYYY-MM-DD>.<topic>，或与输入 rollup.target_key 完全一致"),
			"topic":      toolStringParam("摘要主题"),
			"entity":     toolStringParam("核心实体，可选"),
			"content":    toolStringParam("自包含、无相对时间的会话阶段摘要"),
			"importance": toolNumberParam("0 到 1", 0, 1),
			"confidence": toolNumberParam("0 到 1", 0, 1),
			"sensitive":  toolBoolParam("是否含敏感内容"),
		},
	)
	props := map[string]any{
		"memory_ops": map[string]any{
			"type":        "array",
			"description": "做梦整理出的记忆纠错、同义合并、遗忘清理与群公共词条，无变更时传空数组",
			"maxItems":    dreamMaxMemoryOps,
			"items":       opSchema,
		},
		"summaries": map[string]any{
			"type":        "array",
			"description": "本周期按日期和主题整理的长期会话摘要（含可选 rollup），无实质内容时传空数组",
			"maxItems":    dreamMaxSummaries,
			"items":       summarySchema,
		},
		"notes": map[string]any{
			"type":        "array",
			"description": "给本批发过言的人写的一句话印象，已有且仍准确的不用重交，无变更时传空数组",
			"items": toolObjectSchema([]string{"user_id", "note"}, map[string]any{
				"user_id":     toolStringParam("发言者 user_id"),
				"sender_name": toolStringParam("发言者昵称，可选"),
				"note":        toolStringParam("一句话印象"),
			}),
		},
		"thread":       toolStringParam("300 字以内的会话当前进行状态便签"),
		"summary_note": toolStringParam("一句话概括本次做梦完成了哪些整理（不超过 80 字，展示在账本列表）"),
	}
	return llm.ToolDefinition{
		Name:        dreamSubmitToolName,
		Description: "提交本次做梦（离线记忆巩固）的整理结果、摘要与账本说明。",
		Parameters:  toolObjectSchema([]string{"memory_ops", "summaries"}, props),
	}
}

func memorySummarySubmitTool() llm.ToolDefinition {
	return memorySubmitTool(
		"提交整合后的会话摘要，以及固定的一条 thread 会话状态便签。",
		memorySummaryMaxCandidates,
		memoryCandidateSchema(
			"自包含、无歧义的第三人称事实",
			[]string{string(MemoryActionUpsert)},
			[]string{string(MemoryKindSummary), string(MemoryKindThread)},
			[]string{string(MemorySourceSummary)},
			[]string{string(MemoryVisibilitySession)},
		),
		nil,
	)
}

// generateMemoryCandidates 请求结构化提交，并把结果还原成旧的信封形状，让一个
// 解码器同时覆盖两种协议。记忆档可能指向不支持 function calling 的小模型，因此
// 工具请求被拒绝时退回自由文本信封，而不是丢掉整个记忆作业。上游不可用时不退，由队列延后。
func generateMemoryToolEnvelope(ctx context.Context, client LLMProvider, messages []llm.Message, tool llm.ToolDefinition) (memoryLLMOutput, error) {
	response, err := client.Generate(ctx, llm.GenerateRequest{
		Messages:                messages,
		Tools:                   []llm.ToolDefinition{tool},
		ToolChoice:              tool.Name,
		ReasoningEffortFallback: "low",
	})
	if err != nil {
		// 上游限流或不可用时去掉工具再发也一样失败，只会多撞一次。
		if isLLMUpstreamOutage(err) {
			return memoryLLMOutput{}, err
		}
		response, err = client.Generate(ctx, llm.GenerateRequest{
			Messages:                messages,
			ReasoningEffortFallback: "low",
		})
		if err != nil {
			return memoryLLMOutput{}, err
		}
	}
	out := memoryLLMOutput{
		Raw:   response.Text,
		Model: response.Model,
		Usage: response.Usage,
	}
	if len(response.ToolCalls) > 0 && response.ToolCalls[0].Name == tool.Name {
		if raw, marshalErr := json.Marshal(response.ToolCalls[0].Arguments); marshalErr == nil {
			out.Raw = string(raw)
		}
	}
	return out, nil
}

func generateMemoryCandidates(ctx context.Context, client LLMProvider, messages []llm.Message, tool llm.ToolDefinition) (string, error) {
	out, err := generateMemoryToolEnvelope(ctx, client, messages, tool)
	if err != nil {
		return "", err
	}
	return out.Raw, nil
}
