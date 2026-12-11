// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

type debugTraceContextKey struct{}

type debugTraceState struct {
	event    MessageEvent
	sequence atomic.Int64
	parent   *debugTraceState
	taskID   string
	// timeline 只挂在根状态上，见 reply_timeline.go。
	timeline *replyTimeline
}

func (r *Runtime) withDebugTraceContext(ctx context.Context, event MessageEvent) context.Context {
	if ctx == nil || strings.TrimSpace(event.MessageID) == "" || !debugModeEnabled(r.effectiveConfigForEvent(event)) {
		return ctx
	}
	state := &debugTraceState{event: event, timeline: newReplyTimeline(time.Now())}
	// 开头先记一笔「收到了」：之后这条消息要是一次模型都没调，事件页能据此说清
	// 是「调试开着但没走到模型」，而不是笼统地让人去检查调试模式开没开。
	r.writeDebugTrace(state, 0, "收到消息", map[string]any{
		"phase":      debugTracePhaseEventReceived,
		"text":       inboundEventPlainText(event),
		"event_time": event.Time,
	})
	return context.WithValue(ctx, debugTraceContextKey{}, state)
}

// rebindDebugTraceContext 在合并评分或积压批次把回复对象切到更早的消息后，把调试轨迹、
// 时间线和 SSE 进度推送一并切到真正要回复的消息上，避免整轮 Agent 调用链和模型请求
// 继续写进批尾那条未回复消息的轨迹里。
func (r *Runtime) rebindDebugTraceContext(ctx context.Context, from, to MessageEvent) context.Context {
	if ctx == nil || strings.TrimSpace(to.MessageID) == "" || strings.TrimSpace(to.MessageID) == strings.TrimSpace(from.MessageID) {
		return ctx
	}
	if !debugModeEnabled(r.effectiveConfigForEvent(to)) {
		return context.WithValue(ctx, debugTraceContextKey{}, (*debugTraceState)(nil))
	}
	received := time.Now()
	old := debugTraceFromContext(ctx)
	if old != nil {
		root := old
		for root.parent != nil {
			root = root.parent
		}
		if root.timeline != nil && !root.timeline.received.IsZero() {
			received = root.timeline.received
		}
	}
	state := &debugTraceState{event: to, timeline: newReplyTimeline(received)}
	if old != nil {
		fromID := strings.TrimSpace(from.MessageID)
		phase := "backlog_route_selected"
		message := "积压合并选中本消息"
		if to.proactiveReply || to.chatInReply {
			phase = "proactive_route_selected"
			message = "合并接话评分选中本消息"
		}
		if fromID != "" {
			message = fmt.Sprintf("%s（批次消息 %s）", message, fromID)
		}
		r.recordDebugTrace(state, message, map[string]any{
			"phase":          phase,
			"routed_from":    fromID,
			"routing_reason": strings.TrimSpace(to.routingReason),
		})
	}
	return context.WithValue(ctx, debugTraceContextKey{}, state)
}

func debugTraceFromContext(ctx context.Context) *debugTraceState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(debugTraceContextKey{}).(*debugTraceState)
	return state
}

// 子任务共享消息的序号，在每条调试记录上标记独立任务 ID。
func withSubtaskDebugTrace(ctx context.Context, taskID string) context.Context {
	parent := debugTraceFromContext(ctx)
	if parent == nil {
		return ctx
	}
	return context.WithValue(ctx, debugTraceContextKey{}, &debugTraceState{event: parent.event, parent: parent, taskID: taskID})
}

func (r *Runtime) withDebugTraceRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	state := debugTraceFromContext(ctx)
	if state == nil {
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&debugTraceLLMProvider{runtime: r, state: state, provider: provider})
	}
}

type debugTraceLLMProvider struct {
	runtime  *Runtime
	state    *debugTraceState
	provider LLMProvider
}

func (p *debugTraceLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	ctx, collector := withTTFTCollector(ctx)
	startedAt := time.Now()
	response, err := p.provider.Generate(ctx, req)
	metadata := map[string]any{
		"phase":       "model_request",
		"purpose":     llmCallPurpose(ctx),
		"request":     sanitizeDebugGenerateRequest(req),
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}
	// 首 token 时延让轨迹能把一次调用拆成「等首字」和「吐字」两段，判断慢在哪。
	ttft := collector.ttft(startedAt)
	if ttft > 0 {
		metadata["ttft_ms"] = ttft.Milliseconds()
	}
	// 首个事件之后最长的一次停顿，用来校准 llmStreamStallTimeout。
	if gap := collector.maxStreamGap(); gap > 0 {
		metadata["max_stream_gap_ms"] = gap.Milliseconds()
	}
	if llmCallPurpose(ctx) == PurposeReply {
		markReplyStage(ctx, replyStageFirstRequest, startedAt)
		if ttft > 0 {
			markReplyStage(ctx, replyStageFirstToken, startedAt.Add(ttft))
		}
	}
	message := "模型请求完成"
	if response != nil {
		metadata["response"] = sanitizeDebugGenerateResponse(req, response)
		metadata["provider"] = response.Provider
		metadata["model"] = response.Model
		metadata["usage"] = response.Usage
	}
	// 失败的请求没有响应，模型名只能从 provider 链上读；否则调用链里偏偏是出错
	// 的那一步看不出打的是哪个模型。
	if model, _ := metadata["model"].(string); strings.TrimSpace(model) == "" {
		if identity, identityErr := llmProviderIdentity(p.provider, ""); identityErr == nil {
			metadata["model"] = identity.ModelID
			if provider, _ := metadata["provider"].(llm.Provider); provider == "" {
				metadata["provider"] = identity.Provider
			}
		}
	}
	if err != nil {
		message = "模型请求失败"
		metadata["error"] = err.Error()
		if errors.Is(err, llm.ErrUnverifiedRejection) {
			metadata["error_category"] = "unverified_upstream_rejection"
		} else if isContentPolicyRejection(err) {
			metadata["error_category"] = "content_policy_rejection"
		} else if shouldFailoverLLMError(err) {
			metadata["error_category"] = "provider_failure"
		}
		metadata["failover_eligible"] = shouldFailoverLLMError(err)
		var blocked *llm.ContentBlockedError
		if errors.As(err, &blocked) {
			metadata["upstream_block_provider"] = blocked.Provider
			metadata["upstream_block_stage"] = blocked.Stage
			metadata["upstream_block_reason"] = blocked.Reason
		}
	}
	p.runtime.recordDebugTrace(p.state, message, metadata)
	return response, err
}

// debugTracePhaseEventReceived 是每条消息轨迹的第 0 步，事件页读取时据此判断处理
// 那条消息时调试模式是否开着，见 storage.DebugTraceEmptyReason。
const debugTracePhaseEventReceived = "event_received"

func (r *Runtime) recordDebugTrace(state *debugTraceState, message string, metadata map[string]any) {
	if state == nil {
		return
	}
	root := state
	for root.parent != nil {
		root = root.parent
	}
	r.writeDebugTrace(state, root.sequence.Add(1), message, metadata)
}

func (r *Runtime) writeDebugTrace(state *debugTraceState, sequence int64, message string, metadata map[string]any) {
	writer := r.appLogWriter()
	if state == nil || writer == nil {
		return
	}
	metadata["sequence"] = sequence
	if state.taskID != "" {
		metadata["subtask_id"] = state.taskID
	}
	metadata["platform"] = state.event.Platform
	metadata["profile_id"] = state.event.ProfileID
	metadata["kind"] = state.event.Kind
	metadata["group_id"] = state.event.GroupID
	metadata["user_id"] = state.event.UserID
	metadata["message_id"] = state.event.MessageID
	logCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:     applog.KindDebug,
		Level:    applog.LevelInfo,
		Action:   "debug_trace",
		Message:  message,
		Actor:    oneBotEventActor(state.event),
		Target:   strings.TrimSpace(state.event.MessageID),
		Metadata: metadata,
	})
	r.notifyEventProgress(state.event)
}

// notifyEventProgress 在调用链写入一步后通知事件页。没有消息号的事件进不了事件列表，
// 不播。
func (r *Runtime) notifyEventProgress(event MessageEvent) {
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" {
		return
	}
	r.mu.RLock()
	listener := r.eventProgressListener
	r.mu.RUnlock()
	if listener == nil {
		return
	}
	listener(EventProgress{
		ProfileID: event.ProfileID,
		Platform:  event.Platform,
		Kind:      event.Kind,
		GroupID:   event.GroupID,
		UserID:    event.UserID,
		MessageID: messageID,
	})
}

func sanitizeDebugGenerateRequest(req llm.GenerateRequest) llm.GenerateRequest {
	cloned := req
	cloned.Messages = make([]llm.Message, len(req.Messages))
	for index, message := range req.Messages {
		cloned.Messages[index] = message
		if message.Transient {
			cloned.Messages[index] = llm.Message{Role: message.Role, Content: "[本轮状态已省略]"}
			continue
		}
		if platformDebugProtocolMessage(message) {
			cloned.Messages[index].Content = "[platform tool Agent protocol payload omitted]"
		}
		cloned.Messages[index].ToolCalls = cloneDebugToolCalls(message.ToolCalls)
		cloned.Messages[index].Parts = append([]llm.ContentPart(nil), message.Parts...)
		for partIndex := range cloned.Messages[index].Parts {
			part := &cloned.Messages[index].Parts[partIndex]
			if strings.HasPrefix(strings.TrimSpace(part.ImageURL), "data:") {
				part.ImageURL = fmt.Sprintf("[data URL omitted: %d chars]", len(part.ImageURL))
			}
		}
	}
	return cloned
}

func sanitizeDebugGenerateResponse(req llm.GenerateRequest, response *llm.GenerateResponse) *llm.GenerateResponse {
	if response == nil {
		return nil
	}
	cloned := *response
	cloned.ToolCalls = cloneDebugToolCalls(response.ToolCalls)
	if strings.Contains(cloned.Text, dianaPlatformToolName) || requestContainsPlatformDebugProtocol(req) {
		cloned.Text = "[platform tool model payload omitted]"
	}
	return &cloned
}

// cloneDebugToolCalls 复制工具调用，避免调试记录和后续请求共用同一份参数。
func cloneDebugToolCalls(calls []llm.ToolCall) []llm.ToolCall {
	cloned := make([]llm.ToolCall, len(calls))
	for index, call := range calls {
		cloned[index] = call
		cloned[index].Arguments = cloneStringAnyMap(call.Arguments)
	}
	return cloned
}

func cloneStringAnyMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func requestContainsPlatformDebugProtocol(req llm.GenerateRequest) bool {
	for _, message := range req.Messages {
		if platformDebugProtocolMessage(message) {
			return true
		}
	}
	return false
}

func platformDebugProtocolMessage(message llm.Message) bool {
	if !strings.Contains(message.Content, dianaPlatformToolName) {
		return false
	}
	if message.Role == llm.RoleAssistant {
		return true
	}
	return message.Role == llm.RoleUser && strings.Contains(message.Content, "工具 "+dianaPlatformToolName+" 执行")
}

// llmUnlabeledPurpose 是调用点没有打用途标签时记账和调试轨迹里落的桶。
//
// 以前没标签就扫 system prompt 里的子串猜：「Intent Recognition」算意图识别、
// 「主动回复路由器」算主动回复路由……提示词一改措辞就猜错——路由器提示词改名之后
// 那条分支就再也命中不了，而普通聊天提示词里的「机器人自动回复」倒被当成了回环
// 检测。用途是调用点自己最清楚的事，由 withLLMUsagePurpose 显式标；漏标的调用
// 记成 unlabeled，在用量报表里一眼能看见，补标签就好，不该由代码去读提示词。
const llmUnlabeledPurpose = "unlabeled"

// llmCallPurpose 返回本次模型调用的用途标签，未标注时返回 unlabeled。
// 底层单次调用通过 llm.WithCallPurpose 显式覆写的用途（如联网细节复核）优先于外层会话用途。
func llmCallPurpose(ctx context.Context) string {
	if purpose := llm.CallPurpose(ctx); purpose != "" {
		return purpose
	}
	if purpose := llmUsagePurposeFromContext(ctx); purpose != "" {
		return purpose
	}
	return llmUnlabeledPurpose
}

// 图片接口不经过文本模型装饰器，单独记录参数与结果摘要，避免写入图片二进制或签名链接。
func (r *Runtime) recordImageDebugTrace(ctx context.Context, cfg llm.ProviderConfig, purpose string, request map[string]any, response *llm.ImageGenerateResponse, err error, duration time.Duration) {
	state := debugTraceFromContext(ctx)
	if state == nil {
		return
	}
	metadata := map[string]any{
		"phase": "model_request", "purpose": purpose, "provider": cfg.Provider,
		"model": cfg.ImageModelWithDefault(), "request": request, "duration_ms": duration.Milliseconds(),
	}
	if response != nil {
		metadata["response"] = map[string]any{"image_count": len(response.Images), "model": response.Model, "usage": response.Usage}
	}
	message := "图片模型请求完成"
	if err != nil {
		metadata["error"] = err.Error()
		message = "图片模型请求失败"
	}
	r.recordDebugTrace(state, message, metadata)
}
