// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const dianaBackgroundTaskToolName = "background_task"

type dianaBackgroundTaskTool struct {
	runtime *Runtime
	event   MessageEvent
	// run / handoff 留给测试替换每轮执行与主会话回流。
	run     backgroundRoundRunner
	handoff backgroundHandoffRunner
}

func newDianaBackgroundTaskTool(runtime *Runtime, event MessageEvent) *dianaBackgroundTaskTool {
	return &dianaBackgroundTaskTool{runtime: runtime, event: event}
}

func (t *dianaBackgroundTaskTool) Name() string { return dianaBackgroundTaskToolName }

func (t *dianaBackgroundTaskTool) Description() string {
	return fmt.Sprintf(`后台带模型子会话（调研、clone 改代码出补丁等耗时活，不阻塞群聊，按发起人权限限权）。start 启动（最多 %d 轮，goal 须自包含，启动后先 send 告知）；message 转交补充/回答；status 查本会话 task/job 记录；cancel 停止。完成后回流主会话回复并发文件。纯确定性脚本用 background_job。`, backgroundAgentMaxRounds)
}

func (t *dianaBackgroundTaskTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation":  toolEnumParam("操作。", "start", "message", "status", "cancel"),
		"title":      toolStringParam("start：简短标题（可选，最多 80 字）"),
		"goal":       toolStringParam("start：完整自包含的任务目标，写清要做什么、背景、交付物和限制；后台子会话看不到聊天历史"),
		"max_rounds": toolIntParam(fmt.Sprintf("start：最多几轮，默认 %d", backgroundAgentMaxRounds), 1, backgroundAgentMaxRounds),
		"id":         toolStringParam("message/status/cancel：任务号（task-... 或 job-...）"),
		"text":       toolStringParam("message：要转交给后台任务的发起人补充说明或回答"),
		"start_line": toolIntParam("status 带 id 时续读记录：从第几行开始，传上次返回的 next_line", 1, 100000000),
	})
}

func (t *dianaBackgroundTaskTool) Run(ctx context.Context, input map[string]any) (string, error) {
	switch inputString(input, "operation") {
	case "start":
		id, err := t.runtime.startBackgroundAgent(
			ctx,
			t.event,
			inputString(input, "title"),
			inputString(input, "goal"),
			chatHistoryCount(input, "max_rounds", backgroundAgentMaxRounds),
			t.run,
			t.handoff,
		)
		if err != nil {
			return "", err
		}
		return marshalBackgroundTool(map[string]any{
			"id":     id,
			"status": "started",
			"next":   "先简短告诉发起人已在后台开始，不要在本轮重做；完成后结果会回流到当前会话",
		})
	case "message":
		snapshot, err := t.runtime.sendBackgroundAgentMessage(t.event, inputString(input, "id"), inputString(input, "text"))
		if err != nil {
			return "", err
		}
		return marshalBackgroundTool(map[string]any{
			"id":     snapshot.ID,
			"status": "forwarded",
			"phase":  snapshot.Phase,
			"next":   "补充内容已转交给后台任务，任务会接着处理",
		})
	case "status":
		return t.status(ctx, strings.TrimSpace(inputString(input, "id")), intFromAny(input["start_line"]))
	case "cancel":
		id := strings.TrimSpace(inputString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("cancel 需要 id")
		}
		if _, err := t.runtime.canControlBackgroundTaskByID(t.event, id); err != nil {
			return "", err
		}
		if !t.runtime.cancelSessionSubagentTask(t.event, id) {
			return "", fmt.Errorf("这个会话里没有在跑的任务 %s", id)
		}
		// 排队中被直接摘掉的任务不会再跑到收尾，这里补上状态。
		t.runtime.markBackgroundAgentCancelled(t.event, id)
		return marshalBackgroundTool(map[string]any{"id": id, "status": "cancelling", "next": "停下后会把已有进度回流到会话"})
	}
	return "", fmt.Errorf("operation 必须是 start、message、status 或 cancel")
}

// status 照 Pi 的做法给完整记录：带 id 时目标、各轮记录、用户补充和结果合成一份文本
// 按整行分页，放不下的写明用 start_line 续读；不带 id 时列出本会话全部 task/job
// 和各自最后一轮记录，放不下就去掉记录、写明带 id 单独看。
func (t *dianaBackgroundTaskTool) status(ctx context.Context, id string, startLine int) (string, error) {
	states := t.runtime.backgroundAgentsFor(t.event)
	budget := toolResultBudget(ctx)
	if id == "" {
		items := make([]map[string]any, 0, len(states))
		for _, state := range states {
			item := backgroundAgentStatusItem(state)
			if len(state.Notes) > 0 {
				item["last_note"] = state.Notes[len(state.Notes)-1]
			}
			items = append(items, item)
		}
		body, err := marshalBackgroundTool(map[string]any{"tasks": items})
		if err != nil || utf8.RuneCountInString(body) <= budget {
			return body, err
		}
		for _, item := range items {
			delete(item, "last_note")
		}
		return marshalBackgroundTool(map[string]any{"tasks": items, "next": "各任务的最后一轮记录合起来超出单次上限，这里没有列出；带 id 调 status 单独看完整记录"})
	}
	for _, state := range states {
		if state.ID != id {
			continue
		}
		return backgroundAgentStatusPage(state, startLine, budget)
	}
	return "", fmt.Errorf("这个会话里没有任务 %s", id)
}

func backgroundAgentStatusItem(state backgroundAgentState) map[string]any {
	item := map[string]any{
		"id":         state.ID,
		"kind":       state.effectiveKind(),
		"title":      state.Title,
		"goal":       state.Goal,
		"phase":      state.Phase,
		"started_at": state.StartedAt.Format(time.RFC3339),
		"elapsed":    formatCodingDuration(time.Since(state.StartedAt)),
	}
	if state.effectiveKind() == backgroundKindTask {
		item["round"] = state.Round
		item["max_rounds"] = state.MaxRounds
	}
	if origin := strings.TrimSpace(state.Event.MessageID); origin != "" {
		item["origin_message_id"] = origin
	}
	if state.PendingQuestion != "" {
		item["pending_question"] = state.PendingQuestion
	}
	return item
}

// backgroundAgentStatusPage 把单个任务的目标、各轮记录、用户补充和结果合成一份文本，
// 从 startLine 起按整行装进 budget。
func backgroundAgentStatusPage(state backgroundAgentState, startLine, budget int) (string, error) {
	detail := renderBackgroundAgentRecord(state)
	reserve := 400
	for {
		item := backgroundAgentStatusItem(state)
		delete(item, "goal")
		window := takeTextLines(detail, startLine, max(0, budget-reserve), jsonStringRunes)
		if window.Start > window.Total {
			return "", fmt.Errorf("任务 %s 的记录共 %d 行，start_line=%d 超出范围", state.ID, window.Total, window.Start)
		}
		item["detail"] = window.Text
		item["total_lines"] = window.Total
		if !window.Whole() {
			item["next"] = "detail 给出了" + window.Range() + "。"
		}
		if !window.Complete() {
			item["next_line"] = window.ResumeLine()
			item["next"] = item["next"].(string) + fmt.Sprintf("还没读完：传 operation=status、id=%s、start_line=%d 接着读。", state.ID, window.ResumeLine())
		}
		body, err := marshalBackgroundTool(map[string]any{"tasks": []map[string]any{item}})
		if err != nil {
			return "", err
		}
		over := utf8.RuneCountInString(body) - budget
		if over <= 0 || reserve >= budget {
			return body, nil
		}
		reserve += over
	}
}

func renderBackgroundAgentRecord(state backgroundAgentState) string {
	var builder strings.Builder
	if state.effectiveKind() == backgroundKindJob {
		builder.WriteString("脚本：" + state.Goal)
	} else {
		builder.WriteString("目标：" + state.Goal)
	}
	for index, note := range state.Notes {
		fmt.Fprintf(&builder, "\n第 %d 轮记录：%s", index+1, note)
	}
	for index, msg := range state.UserMessages {
		fmt.Fprintf(&builder, "\n补充 %d：%s", index+1, msg)
	}
	if state.PendingQuestion != "" {
		builder.WriteString("\n当前提问：" + state.PendingQuestion)
	}
	if state.Result != "" {
		builder.WriteString("\n结果：" + state.Result)
	}
	return builder.String()
}

func (r *Runtime) markBackgroundAgentCancelled(event MessageEvent, id string) {
	session := sessionKey(event)
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	if state, ok := r.backgroundAgents[id]; ok && state.Session == session && !backgroundAgentFinished(state.Phase) {
		state.Phase = "cancelled"
		state.PendingQuestion = ""
		state.UpdatedAt = time.Now()
	}
}

func marshalBackgroundTool(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
