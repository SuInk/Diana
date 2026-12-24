// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 重启、更新时还没跑完的对话轮次以前整轮作废：租约放回后下次启动从头再做，模型已经
// 做过的工具调用全丢，工作区里跑了几分钟的命令重跑一遍，中途发过的消息可能再发。
//
// 现在主回复每完成一批工具调用，就把到目前为止执行过的工具交换（消息原样、运行记录）
// 按入站事件 ID 写一份检查点。服务关停打断这一轮时检查点留着，事件放回队列；下次启动
// 领到同一条事件，主回复把检查点当 agent.Request.Redo 传进去，从上一批之后接着做。
//
//   - 被关停打断的那一批照样写进去，打断的调用换成 agent.ShutdownInterruptedToolError：
//     同一批里已经做完的（尤其中途 send）不会再做。
//   - 工作区命令关停时不杀（agent.BoxRunDetachedError），登记在检查点里；续跑前先等它
//     跑完、读它的 .output 日志和退出码，换掉那一步被打断的结果。
//   - 受理了、等回复发出去才启动的后台任务（生图、转后台的子任务）没有启动过，重启就丢了：
//     续跑时把那条「在后台画」换成被打断，模型重新调。
//   - 已经送达的分片和媒体本来就记在出站账本里（outbound_idempotency.go），续跑时照样跳过。
//
// 事件走到终态时检查点和出站账本一起清掉（clearOutboundSteps）；不是关停导致的失败
// 重试也清掉检查点，重试从头来，不带着可能就是失败原因的半截历史。

// TurnCheckpointStore 存在途轮次的检查点，一条入站事件一份。
type TurnCheckpointStore interface {
	LoadTurnCheckpoint(ctx context.Context, inboundEventID string) ([]byte, bool, error)
	SaveTurnCheckpoint(ctx context.Context, inboundEventID string, payload []byte) error
	DeleteTurnCheckpoint(ctx context.Context, inboundEventID string) error
}

const turnCheckpointVersion = 1

// turnCheckpointMaxAge 之外的检查点不用：和入站回放窗口一致。
const turnCheckpointMaxAge = InboundReplayWindow

// turnCheckpointMaxBytes 是一份检查点的上限。工具结果里可能带内联图片，超出就不写，
// 续跑退回到上一份（或从头）。
const turnCheckpointMaxBytes = 16 << 20

type turnCheckpointPayload struct {
	Version  int                 `json:"v"`
	SavedAt  time.Time           `json:"saved_at"`
	Messages []checkpointMessage `json:"messages,omitempty"`
	Steps    []agent.Step        `json:"steps,omitempty"`
	// Runs 是关停时还在工作区里跑、没有杀掉的命令。
	Runs []detachedBoxRun `json:"runs,omitempty"`
	// Deferred 是受理了、等回复发出去才启动的后台任务 ID，进程一停就没了。
	Deferred []string `json:"deferred,omitempty"`
}

// checkpointMessage 是 llm.Message 加上它不进 JSON 的那几样：上下文裁剪要的优先级，
// 和续接要的推理状态（换了模型或端点时适配层按 ContinuationScope 自己丢掉）。
type checkpointMessage struct {
	llm.Message
	Priority          llm.MessagePriority `json:"priority,omitempty"`
	ContinuationScope string              `json:"continuation_scope,omitempty"`
	ReasoningContent  *string             `json:"reasoning_content,omitempty"`
	AnthropicThinking []json.RawMessage   `json:"anthropic_thinking,omitempty"`
	ResponsesOutput   []json.RawMessage   `json:"responses_output,omitempty"`
	ThoughtSignatures [][]byte            `json:"thought_signatures,omitempty"`
}

func checkpointMessagesFrom(messages []llm.Message) []checkpointMessage {
	out := make([]checkpointMessage, 0, len(messages))
	for _, message := range messages {
		item := checkpointMessage{
			Message:           message,
			Priority:          message.Priority,
			ContinuationScope: message.ContinuationScope,
			ReasoningContent:  message.ReasoningContent,
			AnthropicThinking: message.AnthropicThinking,
			ResponsesOutput:   message.ResponsesOutput,
		}
		if len(message.ToolCalls) > 0 {
			signatures := make([][]byte, len(message.ToolCalls))
			any := false
			for index, call := range message.ToolCalls {
				signatures[index] = call.ThoughtSignature
				any = any || len(call.ThoughtSignature) > 0
			}
			if any {
				item.ThoughtSignatures = signatures
			}
		}
		out = append(out, item)
	}
	return out
}

func (m checkpointMessage) message() llm.Message {
	message := m.Message
	message.Priority = m.Priority
	message.ContinuationScope = m.ContinuationScope
	message.ReasoningContent = m.ReasoningContent
	message.AnthropicThinking = m.AnthropicThinking
	message.ResponsesOutput = m.ResponsesOutput
	if len(m.ThoughtSignatures) == len(message.ToolCalls) && len(message.ToolCalls) > 0 {
		calls := append([]llm.ToolCall(nil), message.ToolCalls...)
		for index := range calls {
			calls[index].ThoughtSignature = m.ThoughtSignatures[index]
		}
		message.ToolCalls = calls
	}
	return message
}

// detachedBoxRun 是一条留在工作区里接着跑的命令。
type detachedBoxRun struct {
	Tool       string    `json:"tool"`
	BoxKey     string    `json:"box_key"`
	BotID      string    `json:"bot_id,omitempty"`
	Command    string    `json:"command,omitempty"`
	RunID      string    `json:"run_id"`
	OutputPath string    `json:"output_path"`
	StartedAt  time.Time `json:"started_at"`
	TimeoutMS  int64     `json:"timeout_ms"`
}

func (run detachedBoxRun) detached() agent.BoxRunDetachedError {
	return agent.BoxRunDetachedError{
		RunID:      run.RunID,
		OutputPath: run.OutputPath,
		StartedAt:  run.StartedAt,
		Timeout:    time.Duration(run.TimeoutMS) * time.Millisecond,
	}
}

type turnCheckpointKey struct{}

// turnCheckpointer 是一条入站事件这一轮处理的检查点。
type turnCheckpointer struct {
	r  *Runtime
	id string

	mu      sync.Mutex
	current turnCheckpointPayload
	// resume 是上一个进程留下的检查点，主回复取走一次。
	resume *turnCheckpointPayload
}

func (r *Runtime) turnCheckpointStore() TurnCheckpointStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.inboundStore.(TurnCheckpointStore)
	return store
}

// withTurnCheckpoint 给这条入站事件的处理挂上检查点，有上一个进程留下的就带上。
func (r *Runtime) withTurnCheckpoint(ctx context.Context, inboundEventID string) context.Context {
	inboundEventID = strings.TrimSpace(inboundEventID)
	store := r.turnCheckpointStore()
	if inboundEventID == "" || store == nil {
		return ctx
	}
	c := &turnCheckpointer{r: r, id: inboundEventID}
	if saved := loadTurnCheckpoint(ctx, store, inboundEventID); saved != nil {
		c.resume = saved
		c.current = *saved
	}
	return context.WithValue(ctx, turnCheckpointKey{}, c)
}

// loadTurnCheckpoint 读上一个进程留下的检查点；没有、读不懂、过了期或里面没东西可接时
// 返回 nil。
func loadTurnCheckpoint(ctx context.Context, store TurnCheckpointStore, inboundEventID string) *turnCheckpointPayload {
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	payload, ok, err := store.LoadTurnCheckpoint(loadCtx, inboundEventID)
	cancel()
	if err != nil {
		log.Printf("diana turn checkpoint load failed for %s: %v", inboundEventID, err)
		return nil
	}
	if !ok {
		return nil
	}
	var saved turnCheckpointPayload
	if err := json.Unmarshal(payload, &saved); err != nil || saved.Version != turnCheckpointVersion {
		log.Printf("diana turn checkpoint for %s ignored: unreadable (version=%d err=%v)", inboundEventID, saved.Version, err)
		return nil
	}
	if age := time.Since(saved.SavedAt); age > turnCheckpointMaxAge {
		log.Printf("diana turn checkpoint for %s ignored: saved %s ago", inboundEventID, age.Round(time.Second))
		return nil
	}
	if len(saved.Messages) == 0 && len(saved.Runs) == 0 {
		return nil
	}
	return &saved
}

// hasResumableTurn 报告这条入站事件有没有做到一半、还能接着跑的一轮。
func (r *Runtime) hasResumableTurn(ctx context.Context, inboundEventID string) bool {
	store := r.turnCheckpointStore()
	inboundEventID = strings.TrimSpace(inboundEventID)
	return store != nil && inboundEventID != "" && loadTurnCheckpoint(ctx, store, inboundEventID) != nil
}

func turnCheckpointFromContext(ctx context.Context) *turnCheckpointer {
	c, _ := ctx.Value(turnCheckpointKey{}).(*turnCheckpointer)
	return c
}

// takeResume 交出上一个进程留下的检查点，只交一次。
func (c *turnCheckpointer) takeResume() *turnCheckpointPayload {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	resume := c.resume
	c.resume = nil
	return resume
}

// saveExecuted 是 agent.Request.OnExecuted：换上最新的工具交换。
func (c *turnCheckpointer) saveExecuted(executed agent.ExecutedTools) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.current.Messages = checkpointMessagesFrom(executed.Messages)
	c.current.Steps = executed.Steps
	// Runs 不动：关停时工具先登记脱离的命令，runner 随后才写被打断的这一批，这里清掉
	// 就把刚登记的丢了。续跑接上命令之后由 resumeTurnCheckpoint 清。
	c.persistLocked()
	c.mu.Unlock()
}

// noteDetachedRun 登记一条关停时留在工作区里接着跑的命令。
func (c *turnCheckpointer) noteDetachedRun(run detachedBoxRun) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for _, existing := range c.current.Runs {
		if existing.RunID == run.RunID {
			c.mu.Unlock()
			return
		}
	}
	c.current.Runs = append(c.current.Runs, run)
	c.persistLocked()
	c.mu.Unlock()
}

// noteDeferredTasks 记下押到回复发出后才启动的任务。不用马上写盘：受理结果随
// saveExecuted 落盘时一起写，结果没落盘的话续跑也看不到它。
func (c *turnCheckpointer) noteDeferredTasks(reservation pluginTaskReservation) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range reservation.reserved {
		c.current.Deferred = append(c.current.Deferred, item.id)
	}
}

// forgetDeferredTasks 在任务真正启动时把它们从检查点里去掉。
func (c *turnCheckpointer) forgetDeferredTasks(reservation pluginTaskReservation) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := slices.DeleteFunc(slices.Clone(c.current.Deferred), func(id string) bool {
		return slices.ContainsFunc(reservation.reserved, func(item reservedSubagentTask) bool { return item.id == id })
	})
	if len(kept) == len(c.current.Deferred) {
		return
	}
	c.current.Deferred = kept
	c.persistLocked()
}

func (c *turnCheckpointer) persistLocked() {
	store := c.r.turnCheckpointStore()
	if store == nil {
		return
	}
	c.current.Version = turnCheckpointVersion
	c.current.SavedAt = time.Now()
	payload, err := json.Marshal(c.current)
	if err != nil {
		log.Printf("diana turn checkpoint encode failed for %s: %v", c.id, err)
		return
	}
	if len(payload) > turnCheckpointMaxBytes {
		log.Printf("diana turn checkpoint for %s skipped: %d bytes over limit", c.id, len(payload))
		return
	}
	// 关停时也要写得进去：这时候事件处理的 ctx 已经取消了。
	saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.SaveTurnCheckpoint(saveCtx, c.id, payload); err != nil {
		log.Printf("diana turn checkpoint save failed for %s: %v", c.id, err)
	}
}

func (r *Runtime) clearTurnCheckpoint(inboundEventID string) {
	inboundEventID = strings.TrimSpace(inboundEventID)
	store := r.turnCheckpointStore()
	if inboundEventID == "" || store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := store.DeleteTurnCheckpoint(ctx, inboundEventID); err != nil {
		log.Printf("diana turn checkpoint cleanup failed for %s: %v", inboundEventID, err)
	}
}

// adoptBoxRun 是测试替换点：等一条脱离的命令跑完，交回工具输出。
type adoptBoxRunFunc func(ctx context.Context, run detachedBoxRun) (string, error)

// resumeTurnCheckpoint 把上一个进程留下的检查点变成这一轮主回复的 Redo。先接上关停时
// 留在工作区里的命令：等它们跑完，把被打断的那一步换成真结果。又遇到关停时返回错误，
// 检查点原样留着。
func (r *Runtime) resumeTurnCheckpoint(ctx context.Context, c *turnCheckpointer, saved *turnCheckpointPayload) (*agent.ExecutedTools, error) {
	if saved == nil {
		return nil, nil
	}
	executed := &agent.ExecutedTools{Steps: append([]agent.Step(nil), saved.Steps...)}
	for _, message := range saved.Messages {
		executed.Messages = append(executed.Messages, message.message())
	}
	for _, id := range saved.Deferred {
		// 没启动过，重启就丢了：结果里那句「在后台画」不能再当真，让模型重新调。
		if agent.InterruptToolResult(executed, id) {
			log.Printf("diana turn resume %s: background task %s was lost at shutdown before it started", c.id, id)
		}
	}
	adopt := r.adoptBoxRun
	if adopt == nil {
		adopt = r.adoptDetachedBoxRun
	}
	for _, run := range saved.Runs {
		if agent.InterruptedToolResultIndex(executed, run.Tool) < 0 {
			// 比如 codemode 脚本里调的命令：结果是整段脚本的，没有单独一步可换，不等它。
			log.Printf("diana turn resume %s: no interrupted %s step for workspace command %s, not waiting for it", c.id, run.Tool, run.RunID)
			continue
		}
		log.Printf("diana turn resume %s: waiting for workspace command %s left running at shutdown", c.id, run.RunID)
		output, err := adopt(ctx, run)
		if agent.ShuttingDown(ctx) || errors.Is(err, agent.ErrShutdown) {
			return nil, fmt.Errorf("resume workspace command %s: %w", run.RunID, agent.ErrShutdown)
		}
		step := agent.Step{Tool: run.Tool, Input: map[string]any{"command": run.Command}}
		success := err == nil
		if success {
			step.Output = output
		} else if errors.Is(err, agent.ErrBoxRunLost) {
			step.Error = "服务重启期间这条命令被中断了，没有拿到退出码；已有输出在 " + run.OutputPath
		} else {
			step.Error = err.Error()
		}
		content := agent.ToolObservationText(run.Tool, firstNonEmpty(step.Output, step.Error), success)
		agent.ReplaceInterruptedToolResult(executed, run.Tool, content, step)
	}
	if len(saved.Runs) > 0 || len(saved.Deferred) > 0 {
		// 接上的结果写回去：后面再被打断时不用再等一遍。
		c.mu.Lock()
		c.current.Runs = nil
		c.current.Deferred = nil
		c.mu.Unlock()
		c.saveExecuted(*executed)
	}
	if len(executed.Messages) == 0 {
		return nil, nil
	}
	log.Printf("diana turn resume %s: continuing with %d executed tool step(s) from checkpoint", c.id, len(executed.Steps))
	return executed, nil
}

func (r *Runtime) adoptDetachedBoxRun(ctx context.Context, run detachedBoxRun) (string, error) {
	if !boxAvailable() {
		return "", agent.ErrBoxRunLost
	}
	workBox, err := workBoxFor(run.BoxKey)
	if err != nil {
		return "", err
	}
	return agent.AdoptBoxCommand(ctx, workBox, run.detached(), run.BotID)
}
