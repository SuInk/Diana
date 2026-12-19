// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"

	"github.com/google/uuid"
)

const (
	defaultSubagentTaskConcurrency = 2
	defaultSubagentTaskTimeout     = 20 * time.Minute
	maxSubagentLLMConcurrency      = 20 // 照 Claude Code 同时至少 20 个子 agent；实际还受机器人并发设置封顶
	subagentProgressMinRuntime     = 5 * time.Second
	subagentProgressMinInterval    = 15 * time.Second
)

// InboundEventSubtask 是一条入站消息触发的后台子任务（生成图片、文档 OCR 等）。
//
// 这些任务此前只活在内存里：运行期能从 RuntimeStatus.SubagentTasks 看到，跑完就
// 消失，事件详情里也查不到「这条消息到底触发了什么」。图片是异步发出去的，用户在
// 事件页只看得到一句文字回复，图片像是凭空出现的。
type InboundEventSubtask struct {
	EventID    string     `json:"event_id"`
	TaskID     string     `json:"task_id"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Request    string     `json:"request,omitempty"`
	Phase      string     `json:"phase"`
	Completed  int        `json:"completed,omitempty"`
	Total      int        `json:"total,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Tokens 和 Progress 只有后台 task / job 有：自己的 token 消耗和逐轮进展。
	Tokens   int64    `json:"tokens,omitempty"`
	Progress []string `json:"progress,omitempty"`
}

// InboundEventSubtaskStore 把子任务挂到触发它的那条入站消息上。可选接口：
// 没有实现它的存储照常工作，只是事件详情里看不到子任务。
type InboundEventSubtaskStore interface {
	SaveInboundEventSubtask(ctx context.Context, item InboundEventSubtask) error
}

type SubagentTaskStatus struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Request   string    `json:"request,omitempty"`
	Phase     string    `json:"phase"`
	Completed int       `json:"completed,omitempty"`
	Total     int       `json:"total,omitempty"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type activeSubagentTask struct {
	status           SubagentTaskStatus
	supersedeKey     string
	cancel           context.CancelFunc
	lastNotification time.Time
	lastMessage      string
}

type reservedSubagentTask struct {
	id         string
	key        string
	task       PluginTask
	event      MessageEvent
	debugTrace *debugTraceState
	// eventID 是触发这个任务的那条入站事件。任务在自己的 goroutine 里跑，用的是
	// 运行时根 context，拿不到那一轮的出站账本，所以必须在预约时就把它记下来，
	// 否则事件详情页无从知道这条消息触发了什么。
	eventID string
}

type pluginTaskReservation struct {
	reserved   []reservedSubagentTask
	duplicates []SubagentTaskStatus
	ack        string
	handled    bool
}

func subagentLLMConcurrency(maxBotConcurrency int) int {
	if maxBotConcurrency <= 0 {
		return 1
	}
	if maxBotConcurrency > maxSubagentLLMConcurrency {
		return maxSubagentLLMConcurrency
	}
	return maxBotConcurrency
}

func (r *Runtime) launchPluginTasks(ctx context.Context, event MessageEvent, tasks []PluginTask) (string, bool, error) {
	reservation := r.reservePluginTasksForTurn(ctx, event, tasks)
	if !reservation.handled {
		return "", false, nil
	}
	if err := r.send(ctx, event, reservation.ack); err != nil {
		r.cancelPluginTaskReservation(reservation)
		return "", true, err
	}
	r.startPluginTaskReservation(reservation)
	return reservation.ack, true, nil
}

func (r *Runtime) reservePluginTasks(event MessageEvent, tasks []PluginTask) pluginTaskReservation {
	return r.reservePluginTasksForTurn(context.Background(), event, tasks)
}

// reservePluginTasksForTurn 与 reservePluginTasks 相同，另外从 ctx 里取出当前入站
// 事件的 ID，用来把子任务挂到那条消息上。
func (r *Runtime) reservePluginTasksForTurn(ctx context.Context, event MessageEvent, tasks []PluginTask) pluginTaskReservation {
	turnID := ""
	if turn := outboundTurnFromContext(ctx); turn != nil {
		turnID = turn.id
	}
	reserved := make([]reservedSubagentTask, 0, len(tasks))
	duplicates := make([]SubagentTaskStatus, 0, len(tasks))
	now := time.Now()

	r.subagentMu.Lock()
	for _, task := range tasks {
		if task.Run == nil {
			continue
		}
		task.Kind = strings.TrimSpace(task.Kind)
		if task.Kind == "" {
			task.Kind = "plugin"
		}
		task.Name = strings.TrimSpace(task.Name)
		if task.Name == "" {
			task.Name = "后台任务"
		}
		key, keyed := pluginTaskKey(event, task)
		if !keyed {
			key = task.Kind + ":" + uuid.NewString()
		}
		for recentKey, recent := range r.subagentRecent {
			if now.Sub(recent.UpdatedAt) > 30*time.Minute {
				delete(r.subagentRecent, recentKey)
			}
		}
		if duplicate, ok := r.duplicatePluginTaskLocked(key, task, now); ok {
			duplicates = append(duplicates, duplicate)
			continue
		}
		supersedeKey := strings.TrimSpace(task.SupersedeKey)
		if supersedeKey != "" {
			// 顶替同理只顶替本会话的，不能因为别的群发了新请求就把这边的任务取消掉。
			supersedeKey = sessionKey(event) + "\x00" + supersedeKey
			for activeKey, active := range r.subagentTasks {
				if active.supersedeKey != supersedeKey {
					continue
				}
				if active.cancel != nil {
					active.cancel()
				}
				delete(r.subagentTasks, activeKey)
			}
		}
		id := shortSubagentTaskID(task.Kind)
		eventID, debugTrace := turnID, debugTraceFromContext(ctx)
		if task.resumeID != "" {
			id = task.resumeID
		}
		if task.resumeID != "" || task.resumeEventID != "" {
			// 接着跑和事件页上的重试都挂回原来那条消息。
			eventID = task.resumeEventID
			debugTrace = r.resumedTaskDebugTrace(event, eventID)
		}
		status := SubagentTaskStatus{
			ID:        id,
			Kind:      task.Kind,
			Name:      task.Name,
			Request:   task.Request,
			Phase:     "queued",
			StartedAt: now,
			UpdatedAt: now,
		}
		r.subagentTasks[key] = activeSubagentTask{status: status, supersedeKey: supersedeKey}
		reserved = append(reserved, reservedSubagentTask{id: id, key: key, task: task, event: event, eventID: eventID, debugTrace: debugTrace})
	}
	r.subagentMu.Unlock()

	if len(reserved) == 0 && len(duplicates) == 0 {
		return pluginTaskReservation{}
	}
	return pluginTaskReservation{
		reserved:   reserved,
		duplicates: duplicates,
		ack:        subagentStartedMessage(reserved, duplicates),
		handled:    true,
	}
}

// pluginTaskKey 算出任务的去重键；插件没给键时返回 false，这种任务从不算重复。
//
// 去重只在同一个会话里算：插件给的键常常只按内容算（比如扫描件 OCR 只看文件
// 摘要），两台机器人或两个群收到同一份文件时，后来的那边会被当成「同一任务正在
// 处理」，结果却只发回先来的那个会话。
func pluginTaskKey(event MessageEvent, task PluginTask) (string, bool) {
	key := strings.TrimSpace(task.Key)
	if key == "" {
		return "", false
	}
	return sessionKey(event) + "\x00" + key, true
}

func (r *Runtime) duplicatePluginTaskLocked(key string, task PluginTask, now time.Time) (SubagentTaskStatus, bool) {
	if recent, ok := r.subagentRecent[key]; ok && task.ReuseFor > 0 && now.Sub(recent.UpdatedAt) <= task.ReuseFor {
		return recent, true
	}
	if active, ok := r.subagentTasks[key]; ok {
		return active.status, true
	}
	return SubagentTaskStatus{}, false
}

// duplicatePluginTask 在预约之前先看同一任务是不是已经在跑或刚跑完。复用已有任务
// 不花任何额度，要在占额度之前就知道。
func (r *Runtime) duplicatePluginTask(event MessageEvent, task PluginTask) (SubagentTaskStatus, bool) {
	key, keyed := pluginTaskKey(event, task)
	if !keyed {
		return SubagentTaskStatus{}, false
	}
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	return r.duplicatePluginTaskLocked(key, task, time.Now())
}

func (r *Runtime) startPluginTaskReservation(reservation pluginTaskReservation) {
	rootCtx := r.subagentRootContext()
	for _, item := range reservation.reserved {
		item := item
		go func() {
			defer recoverGoroutinePanic("subagentTask.runPluginTask")
			r.runPluginTask(rootCtx, item)
		}()
	}
}

func (r *Runtime) cancelPluginTaskReservation(reservation pluginTaskReservation) {
	r.subagentMu.Lock()
	for _, item := range reservation.reserved {
		if active, ok := r.subagentTasks[item.key]; ok && active.status.ID == item.id {
			delete(r.subagentTasks, item.key)
		}
	}
	r.subagentMu.Unlock()
	for _, item := range reservation.reserved {
		if item.task.Finish != nil {
			item.task.Finish()
		}
	}
}

func shortSubagentTaskID(kind string) string {
	prefix := "task"
	kind = strings.ToLower(kind)
	if strings.Contains(kind, "ocr") {
		prefix = "ocr"
	} else if strings.Contains(kind, "image") {
		prefix = "img"
	} else if strings.Contains(kind, "job") {
		prefix = "job"
	}
	return prefix + "-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
}

func subagentStartedMessage(reserved []reservedSubagentTask, duplicates []SubagentTaskStatus) string {
	if len(reserved) == 0 {
		if len(duplicates) == 1 {
			return "同一任务正在后台处理中，完成后我会继续回复"
		}
		return "这些任务已经在后台处理中，完成后我会继续回复"
	}
	if len(reserved) == 1 {
		item := reserved[0]
		message := strings.TrimSpace(item.task.StartedMessage)
		if message == "" {
			message = fmt.Sprintf("已启动后台任务：%s", item.task.Name)
		}
		// 用逗号接住，不用句号：一句「任务开始了」是一条通知，不是两次发言，而按
		// 句号分条会把它拆成两条消息发进群里。
		return strings.TrimRight(message, "。") + "，完成后我会继续回复"
	}
	return fmt.Sprintf("已启动 %d 个后台任务，完成后我会依次回复", len(reserved))
}

func (r *Runtime) subagentRootContext() context.Context {
	r.mu.RLock()
	ctx := r.runCtx
	r.mu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (r *Runtime) runPluginTask(rootCtx context.Context, item reservedSubagentTask) {
	if item.task.Finish != nil {
		defer item.task.Finish()
	}
	// 任务里面要分得清「自己被取消」和「运行时停了」，见 pluginTaskRuntimeStopped。
	rootCtx = context.WithValue(rootCtx, pluginTaskRootKey{}, rootCtx)
	// withLLMUsageContext 同时挂上模型配置事件；少了用量这一半，后台任务（文档 OCR、
	// 图片描述）的调用就归不到触发它的那条消息名下。
	rootCtx = withLLMUsageContext(rootCtx, item.event)
	// 插件任务拿不到 Runtime，文档 OCR 这类提示词从 ctx 里取这台机器人的覆盖。
	rootCtx = withPromptOverrides(rootCtx, r.effectiveConfigForEvent(item.event).PromptOverrides)
	if item.debugTrace != nil {
		rootCtx = context.WithValue(rootCtx, debugTraceContextKey{}, item.debugTrace)
		rootCtx = withSubtaskDebugTrace(rootCtx, item.id)
	}
	if !item.task.Unthrottled {
		sem := r.subagentSem
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-rootCtx.Done():
			r.removeSubagentTask(item.key, item.id)
			return
		}
	}

	timeout := item.task.Timeout
	if timeout <= 0 {
		timeout = defaultSubagentTaskTimeout
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if item.task.Untimed {
		ctx, cancel = context.WithCancel(rootCtx)
	} else {
		ctx, cancel = context.WithTimeout(rootCtx, timeout)
	}
	defer cancel()
	if !r.attachSubagentTaskCancel(item.key, item.id, cancel) {
		return
	}
	if item.task.Validate != nil {
		if err := item.task.Validate(ctx); err != nil {
			r.persistSubagentTask(item, "cancelled", PluginTaskProgress{}, err, true)
			r.removeSubagentTask(item.key, item.id)
			return
		}
	}
	r.updateSubagentTask(item.key, item.id, PluginTaskProgress{Phase: "running"})
	r.recordSubagentTaskLog(ctx, item, applog.KindOperation, applog.LevelInfo, "后台任务已开始", "")
	r.persistSubagentTask(item, "running", PluginTaskProgress{}, nil, false)

	services := PluginTaskServices{
		Generate: r.generateForPluginTask,
		GenerateReply: func(generateCtx context.Context, req llm.GenerateRequest) (string, error) {
			return r.generateUserFacingPluginReply(generateCtx, item.event, req)
		},
		Report: func(progress PluginTaskProgress) {
			r.reportSubagentProgress(ctx, item, progress)
		},
		Send: func(sendCtx context.Context, message OutgoingMessage) error {
			if item.task.Validate != nil {
				if err := item.task.Validate(sendCtx); err != nil {
					return err
				}
			}
			message = routeOutgoingToEvent(item.event, message)
			return r.sendOutgoing(sendCtx, item.event, message)
		},
	}
	// 画图、生视频要几十秒，用户那边看到的是开场白发完就没了动静。生成期间接着显示
	// 「正在输入」，结果发出前停掉；逐张发送时由发送链路自己暂停和点亮。
	var typing *typingIndicator
	if item.task.Kind == "image" || item.task.Kind == "video" {
		typing = r.startTypingIndicator(ctx, item.event, r.effectiveConfigForEvent(item.event))
		ctx = withTypingIndicator(ctx, typing)
	}
	result, err := runPluginTaskSafely(ctx, item.task, services)
	typing.stop()
	if err != nil {
		if !r.isSubagentTaskActive(item.key, item.id) {
			return
		}
		if ctx.Err() == nil || rootCtx.Err() == nil {
			// 任务自己的时限到了就直说，别让里面某一步的报错顶替真正的原因。
			timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded) && rootCtx.Err() == nil
			if item.task.Kind == "image" {
				// 生图失败按原因分类并附处理建议，见 image_task_failure.go。
				advice := r.handleImageTaskFailure(rootCtx, item, err, timedOut, timeout)
				r.recordFailedSubagentTask(item, advice.Reason)
			} else {
				reason := publicTaskErrorMessage(err)
				if timedOut {
					reason = fmt.Sprintf("超过任务时限（%s），已停止。", formatCodingDuration(timeout))
				}
				r.recordFailedSubagentTask(item, reason)
				message := fmt.Sprintf("后台任务“%s”执行失败：%s", item.task.Name, reason)
				_ = r.sendDiagnosticFollowup(rootCtx, item.event, subagentTaskPluginID(item), message)
			}
			r.recordSubagentTaskLog(context.Background(), item, applog.KindError, applog.LevelError, "后台任务执行失败", err.Error())
			r.persistSubagentTask(item, "failed", PluginTaskProgress{}, err, true)
		}
		r.removeSubagentTask(item.key, item.id)
		return
	}
	if item.task.Validate != nil {
		if err := item.task.Validate(rootCtx); err != nil {
			r.persistSubagentTask(item, "cancelled", PluginTaskProgress{}, err, true)
			r.removeSubagentTask(item.key, item.id)
			return
		}
	}

	sent := result.Delivered
	for _, message := range result.Messages {
		message = routeOutgoingToEvent(item.event, message)
		if err := r.sendOutgoing(rootCtx, item.event, message); err != nil {
			r.setError(err.Error())
			r.recordSubagentTaskLog(context.Background(), item, applog.KindError, applog.LevelError, "后台任务结果发送失败", err.Error())
			r.persistSubagentTask(item, "failed", PluginTaskProgress{}, err, true)
			_ = r.sendDiagnosticFollowup(rootCtx, item.event, subagentTaskPluginID(item), fmt.Sprintf("后台任务“%s”已经完成，但结果发送失败：%s", item.task.Name, publicChatErrorMessage(err)))
			r.removeSubagentTask(item.key, item.id)
			return
		}
		sent = true
	}
	reply := strings.TrimSpace(result.Reply)
	if reply == "" && !sent {
		reply = fmt.Sprintf("后台任务“%s”已完成，但没有生成可发送的结果。", item.task.Name)
	}
	if reply != "" {
		if err := r.sendSubagentFollowup(rootCtx, item.event, reply); err != nil {
			r.setError(err.Error())
			r.recordSubagentTaskLog(context.Background(), item, applog.KindError, applog.LevelError, "后台任务结果发送失败", err.Error())
			r.removeSubagentTask(item.key, item.id)
			return
		}
	}
	r.recordSubagentTaskLog(context.Background(), item, applog.KindOperation, applog.LevelInfo, "后台任务已完成", "")
	r.persistSubagentTask(item, "completed", PluginTaskProgress{}, nil, true)
	r.failedTasks.clearKind(item.event, item.task.Kind)
	r.rememberCompletedSubagentTask(item)
	r.removeSubagentTask(item.key, item.id)
}

func (r *Runtime) attachSubagentTaskCancel(key, id string, cancel context.CancelFunc) bool {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	active, ok := r.subagentTasks[key]
	if !ok || active.status.ID != id {
		cancel()
		return false
	}
	active.cancel = cancel
	r.subagentTasks[key] = active
	return true
}

func (r *Runtime) isSubagentTaskActive(key, id string) bool {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	active, ok := r.subagentTasks[key]
	return ok && active.status.ID == id
}

func (r *Runtime) rememberCompletedSubagentTask(item reservedSubagentTask) {
	if item.task.ReuseFor <= 0 {
		return
	}
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	status := SubagentTaskStatus{ID: item.id, Kind: item.task.Kind, Name: item.task.Name, Phase: "completed", StartedAt: time.Now(), UpdatedAt: time.Now()}
	r.subagentRecent[item.key] = status
}

func runPluginTaskSafely(ctx context.Context, task PluginTask, services PluginTaskServices) (result PluginTaskResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("plugin task panic: %v", recovered)
		}
	}()
	return task.Run(ctx, services)
}

// RunPluginTask executes one task synchronously for diagnostics such as the
// WebUI file test endpoint. Normal chat should use launchPluginTasks instead.
func (r *Runtime) RunPluginTask(ctx context.Context, task PluginTask) (PluginTaskResult, error) {
	if task.Run == nil {
		return PluginTaskResult{}, fmt.Errorf("plugin task is not runnable")
	}
	timeout := task.Timeout
	if timeout <= 0 {
		timeout = defaultSubagentTaskTimeout
	}
	taskCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return runPluginTaskSafely(taskCtx, task, PluginTaskServices{
		Generate: r.generateForPluginTask,
		Report:   func(PluginTaskProgress) {},
	})
}

func (r *Runtime) generateForPluginTask(ctx context.Context, req llm.GenerateRequest) (string, error) {
	ctx = withLLMUsagePurpose(ctx, "subagent")
	sem := r.subagentLLMSem
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return r.runLLMProvider(ctx, func(client LLMProvider) (string, error) {
		resp, err := client.Generate(ctx, req)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(resp.Text), nil
	})
}

func (r *Runtime) generateUserFacingPluginReply(ctx context.Context, event MessageEvent, req llm.GenerateRequest) (string, error) {
	req.Messages = r.withUserFacingPersona(event, req.Messages)
	ctx = withLLMUsageContext(ctx, event)
	return r.generateForPluginTask(ctx, req)
}

func (r *Runtime) reportSubagentProgress(ctx context.Context, item reservedSubagentTask, progress PluginTaskProgress) {
	r.persistSubagentTask(item, firstNonEmpty(strings.TrimSpace(progress.Phase), "running"), progress, nil, false)
	shouldNotify, message := r.updateSubagentTask(item.key, item.id, progress)
	if !shouldNotify || strings.TrimSpace(message) == "" {
		return
	}
	notifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// 进度播报不带任务编号——那是内部标识,聊天里读起来像调试输出。
	_ = r.sendSubagentFollowup(notifyCtx, item.event, message)
}

func (r *Runtime) updateSubagentTask(key string, id string, progress PluginTaskProgress) (bool, string) {
	now := time.Now()
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	active, ok := r.subagentTasks[key]
	if !ok || active.status.ID != id {
		return false, ""
	}
	if phase := strings.TrimSpace(progress.Phase); phase != "" {
		active.status.Phase = phase
	}
	if progress.Completed >= 0 {
		active.status.Completed = progress.Completed
	}
	if progress.Total >= 0 {
		active.status.Total = progress.Total
	}
	active.status.UpdatedAt = now
	message := strings.TrimSpace(progress.Message)
	shouldNotify := message != "" && message != active.lastMessage && now.Sub(active.status.StartedAt) >= subagentProgressMinRuntime
	if !active.lastNotification.IsZero() && now.Sub(active.lastNotification) < subagentProgressMinInterval {
		shouldNotify = false
	}
	if progress.Total > 0 && progress.Completed >= progress.Total {
		// The final task result follows immediately, so avoid a redundant completion notice.
		shouldNotify = false
	}
	if shouldNotify {
		active.lastNotification = now
		active.lastMessage = message
	}
	r.subagentTasks[key] = active
	return shouldNotify, message
}

// cancelSessionSubagentTask 按任务号取消本会话的任务；别的会话的任务号报不存在。
func (r *Runtime) cancelSessionSubagentTask(event MessageEvent, id string) bool {
	prefix := sessionKey(event) + "\x00"
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	for key, active := range r.subagentTasks {
		if active.status.ID != id || !strings.HasPrefix(key, prefix) {
			continue
		}
		if active.cancel == nil {
			// 还在排队，没起跑：直接摘掉。
			delete(r.subagentTasks, key)
		} else {
			active.cancel()
		}
		return true
	}
	return false
}

// cancelAllSessionSubagentTasks 取消并清空指定会话里所有排队中和运行中的后台子代理任务，返回涉及的任务数。
func (r *Runtime) cancelAllSessionSubagentTasks(session string) int {
	if r == nil || strings.TrimSpace(session) == "" {
		return 0
	}
	prefix := session + "\x00"
	var cancels []context.CancelFunc
	removedQueued := 0
	r.subagentMu.Lock()
	for key, active := range r.subagentTasks {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if active.cancel == nil {
			delete(r.subagentTasks, key)
			removedQueued++
		} else {
			cancels = append(cancels, active.cancel)
		}
	}
	r.subagentMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return removedQueued + len(cancels)
}

func (r *Runtime) sessionSubagentStatuses(session string) []SubagentTaskStatus {
	if r == nil || strings.TrimSpace(session) == "" {
		return nil
	}
	prefix := session + "\x00"
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	var statuses []SubagentTaskStatus
	for key, active := range r.subagentTasks {
		if strings.HasPrefix(key, prefix) {
			statuses = append(statuses, active.status)
		}
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].StartedAt.Before(statuses[j].StartedAt) })
	return statuses
}

func (r *Runtime) removeSubagentTask(key string, id string) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	if active, ok := r.subagentTasks[key]; ok && active.status.ID == id {
		delete(r.subagentTasks, key)
	}
}

func (r *Runtime) activeSubagentTaskCount() int {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	return len(r.subagentTasks)
}

func (r *Runtime) subagentTaskStatuses() []SubagentTaskStatus {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	statuses := make([]SubagentTaskStatus, 0, len(r.subagentTasks))
	for _, active := range r.subagentTasks {
		statuses = append(statuses, active.status)
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].StartedAt.Before(statuses[j].StartedAt) })
	return statuses
}

func (r *Runtime) sendSubagentFollowup(ctx context.Context, event MessageEvent, reply string) error {
	cfg := r.effectiveConfigForEvent(event)
	// 和主回复一样先按自然边界拆条、放不下再压缩，不硬截：截掉的是任务跑完的结论。
	// 压缩失败也不能把结果丢了，退回原文照拆照发。
	if prepared, err := r.prepareGeneratedReply(ctx, cfg, reply, event); err == nil {
		reply = prepared
	} else if errors.Is(err, errModelSilentFinish) {
		return nil
	} else {
		log.Printf("diana subagent followup: reply preparation failed, sending uncompressed (platform=%s profile=%s): %v", event.Platform, cfg.ID, err)
	}
	reply = normalizeReply(reply, 0, markdownToPlainForConfig(cfg))
	chunks := splitChatReply(reply, chatSplitLimitsFrom(cfg))
	if !replyCarriesQuoteOrMention(reply) && shouldUseForwardReplyFor(cfg, reply, chunks) {
		return r.sendForwardReply(ctx, event, reply, cfg)
	}
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		if err := r.sendOutgoing(ctx, event, routeOutgoingToEvent(event, OutgoingMessage{Text: chunk})); err != nil {
			return err
		}
	}
	return nil
}

// persistSubagentTask 把子任务的生命周期写到它所属的入站事件上。失败只记日志：
// 可观测性不该拖垮任务本身。
func (r *Runtime) persistSubagentTask(item reservedSubagentTask, phase string, progress PluginTaskProgress, taskErr error, finished bool) {
	if strings.TrimSpace(item.eventID) == "" {
		return
	}
	r.mu.RLock()
	store, _ := r.messageStore.(InboundEventSubtaskStore)
	r.mu.RUnlock()
	if store == nil {
		return
	}
	now := time.Now()
	record := InboundEventSubtask{
		EventID:   item.eventID,
		TaskID:    item.id,
		Kind:      item.task.Kind,
		Name:      item.task.Name,
		Request:   item.task.Request,
		Phase:     phase,
		Completed: progress.Completed,
		Total:     progress.Total,
		Detail:    strings.TrimSpace(progress.Message),
		StartedAt: now,
		UpdatedAt: now,
	}
	if taskErr != nil {
		record.Error = taskErr.Error()
	}
	if finished {
		finishedAt := now
		record.FinishedAt = &finishedAt
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.SaveInboundEventSubtask(ctx, record); err != nil {
		log.Printf("diana subagent task persist failed: %v", err)
	}
}

func (r *Runtime) recordSubagentTaskLog(ctx context.Context, item reservedSubagentTask, kind applog.Kind, level applog.Level, message string, detail string) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:    kind,
		Level:   level,
		Action:  "subagent_task",
		Message: message,
		Detail:  detail,
		Actor:   oneBotEventActor(item.event),
		Target:  item.id,
		Metadata: map[string]any{
			"kind":     item.task.Kind,
			"name":     item.task.Name,
			"group_id": item.event.GroupID,
			"user_id":  item.event.UserID,
		},
	})
}

type pluginTaskRootKey struct{}

// pluginTaskRuntimeStopped 说明任务的 ctx 结束是因为运行时停了（重启、改连接参数），
// 而不是任务自己被取消或超时：用户取消和任务时限只结束任务自己的 ctx，运行时根
// ctx 还活着。
func pluginTaskRuntimeStopped(ctx context.Context) bool {
	root, _ := ctx.Value(pluginTaskRootKey{}).(context.Context)
	return root != nil && root.Err() != nil
}

// resumedTaskDebugTrace 给重启后接着跑的任务接上原消息的调试记录。不再写「收到消息」
// 那一步：消息早就收过了，这里只续写任务自己的步骤。
func (r *Runtime) resumedTaskDebugTrace(event MessageEvent, eventID string) *debugTraceState {
	if strings.TrimSpace(eventID) == "" || strings.TrimSpace(event.MessageID) == "" || !debugModeEnabled(r.effectiveConfigForEvent(event)) {
		return nil
	}
	return &debugTraceState{event: event}
}
