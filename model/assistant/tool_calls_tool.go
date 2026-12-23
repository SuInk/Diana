// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 查之前调过的工具。11-24 起它是 work 的 status（tasks 工具）里的一个 kind，挂在派任务
// 那一族下面，描述里只有半句；2026-12-16 有人追问「再不用 rich」时，模型没去查就顺着
// 认错说上一条没用 rich。模型想翻自己之前做过什么时找的是 search，所以挪成 search 的
// tools 动作。send 也记进来（只记发送方式和字数，见 recordSend），能答「用没用 rich」。
const dianaToolCallsToolName = "tool_calls"

const (
	toolCallsDefaultPage = 20
	toolCallsMaxPage     = 100
	// 列表里每条结果先给开头，一页合计也有上限；要全文就传 id 单独读。
	toolCallsOutputPreview = 3000
	toolCallsOutputBudget  = 12000
)

type dianaToolCallsTool struct {
	runtime *Runtime
	event   MessageEvent
}

func newDianaToolCallsTool(runtime *Runtime, event MessageEvent) *dianaToolCallsTool {
	return &dianaToolCallsTool{runtime: runtime, event: event}
}

type dianaToolCallsResult struct {
	OK      bool                `json:"ok"`
	Message string              `json:"message"`
	Calls   []dianaToolCallItem `json:"tool_calls"`
	// Before 非零表示还有更早的，下一页 before 填它。
	Before int64 `json:"next_before,omitempty"`
}

type dianaToolCallItem struct {
	ID   int64  `json:"id"`
	Tool string `json:"tool"`
	// Input 是当时的参数；InputHidden 表示这个工具当前发言者用不了，参数不给看。
	Input       json.RawMessage `json:"input,omitempty"`
	InputHidden bool            `json:"input_hidden,omitempty"`
	// Output 是搜索、网页读取当时的结果；没给全时 OutputChars 是全文字数，NextOffset 是续读位置。
	Output      string    `json:"output,omitempty"`
	OutputChars int       `json:"output_chars,omitempty"`
	NextOffset  int       `json:"next_offset,omitempty"`
	Failed      bool      `json:"failed,omitempty"`
	Error       string    `json:"error,omitempty"`
	MessageID   string    `json:"message_id,omitempty"`
	UserID      string    `json:"user_id,omitempty"`
	DurationMS  int64     `json:"duration_ms"`
	CreatedAt   time.Time `json:"created_at"`
}

func (t *dianaToolCallsTool) Name() string {
	return dianaToolCallsToolName
}

func (t *dianaToolCallsTool) Description() string {
	return `查当前会话之前实际调过的工具，新的在前：工具名、参数、成败，联网搜索和网页读取还带当时的结果（没给全就传 id 和 offset 续读）。send 只记发送方式（mode 为 rich 或 messages）和字数。确认上一轮搜没搜、搜到什么、画没画、用没用 rich 时先查，别凭聊天记录猜；要现在的数据就重新调。`
}

func (t *dianaToolCallsTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"tool":   toolStringParam("只看这个工具，如 image、web_search、send"),
		"limit":  toolIntParam(fmt.Sprintf("每页条数，默认 %d", toolCallsDefaultPage), 1, toolCallsMaxPage),
		"id":     toolIntParam("只读这一次调用的完整结果", 1, math.MaxInt32),
		"offset": toolIntParam("配合 id：从结果第几个字接着读，填上次的 next_offset", 0, math.MaxInt32),
		"before": toolIntParam("翻到更早一页：填上一页的 next_before", 1, math.MaxInt32),
	})
}

func (t *dianaToolCallsTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("当前未启用工具调用记录")
	}
	limit := intFromAny(input["limit"])
	if limit <= 0 {
		limit = toolCallsDefaultPage
	}
	limit = min(limit, toolCallsMaxPage)
	items, next, err := t.list(ctx, AgentToolCallQuery{
		Tool: strings.TrimSpace(configToolString(input, "tool")), ID: int64(intFromAny(input["id"])),
		BeforeID: int64(intFromAny(input["before"])), Limit: limit,
	}, max(intFromAny(input["offset"]), 0))
	if err != nil {
		return "", err
	}
	// 结果里全是网址，默认的 HTML 转义会把 & 写成 \u0026，模型照抄出来就是坏链接。
	var body strings.Builder
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(dianaToolCallsResult{OK: true, Message: fmt.Sprintf("已读取 %d 次工具调用。", len(items)), Calls: items, Before: next}); err != nil {
		return "", err
	}
	return strings.TrimSpace(body.String()), nil
}

// list 列当前会话之前执行过的工具调用。当前发言者用不了的工具（主人专属的命令、
// 文件写入、配置）只给名字和成败，参数不给看。
func (t *dianaToolCallsTool) list(ctx context.Context, query AgentToolCallQuery, offset int) ([]dianaToolCallItem, int64, error) {
	store := t.runtime.agentToolCallStore()
	if store == nil {
		return nil, 0, nil
	}
	limit := query.Limit
	query.Session, query.ProfileID, query.Limit = sessionKey(t.event), strings.TrimSpace(t.event.ProfileID), limit+1
	records, err := store.ListAgentToolCalls(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(records) > limit {
		records = records[:limit]
		next = records[len(records)-1].ID
	}
	allowed := t.runtime.relationshipPolicy(ctx, t.event).toolScope().allowedAgentToolNames()
	items := make([]dianaToolCallItem, 0, len(records))
	budget, perCall := toolCallsOutputBudget, toolCallsOutputPreview
	if query.ID > 0 {
		perCall = toolCallsOutputBudget
	} else {
		offset = 0
	}
	outputVisible := t.runtime.claimSourceRecallEnabled(t.event)
	for _, record := range records {
		item := dianaToolCallItem{
			ID: record.ID, Tool: record.Tool, Failed: record.Error != "", Error: record.Error,
			MessageID: record.MessageID, UserID: record.UserID, DurationMS: record.DurationMS, CreatedAt: record.CreatedAt,
		}
		switch {
		// send 人人都在用，记的也只是发送方式和字数，不按权限藏。
		case allowed != nil && !allowed[record.Tool] && record.Tool != agent.FinalizeToolName:
			item.InputHidden, item.Error = true, ""
		case record.Input != "" && json.Valid([]byte(record.Input)):
			item.Input = json.RawMessage(record.Input)
		}
		if outputVisible && !item.InputHidden && record.Output != "" {
			output := []rune(record.Output)
			start := min(offset, len(output))
			end := min(start+min(perCall, budget), len(output))
			item.Output = string(output[start:end])
			budget -= end - start
			if start > 0 || end < len(output) {
				item.OutputChars = len(output)
			}
			if end < len(output) {
				item.NextOffset = end
			}
		}
		items = append(items, item)
	}
	return items, next, nil
}
