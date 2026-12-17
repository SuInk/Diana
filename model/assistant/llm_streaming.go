// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// Native streams share text, reasoning, tool progress, usage and completion events.
// Accumulate a complete response before the Agent executes tools or the send
// audit approves chat text. Only visible text deltas reach reply previews.
//
// 位置必须是最内层，紧挨真实客户端：身份脱敏要对完整文本做别名还原
// （restoreText），别名会跨 chunk 边界，在流式中途还原一定会切坏。

// streamingLLMClient 是具体客户端已经实现、但没暴露在 llm.LLMClient 接口上的能力。
// 三个 provider（OpenAI / Anthropic / Gemini）都有这个方法。
type streamingLLMClient interface {
	Stream(ctx context.Context, req llm.GenerateRequest) (<-chan llm.ChatEvent, error)
}

// ttftCollector 让内层把首 token 时间交给外层的记账装饰器。
//
// 用 context 传而不是改 Generate 的签名：签名是 LLMProvider 接口的一部分，改它
// 要动全部五层装饰器和所有 mock，而这里只是一个诊断量。
//
// 首 token 指上游吐出的任何增量：可见文本、推理、工具名或工具参数片段。只认文本时，
// 只调工具的回复（send 也是工具）全都量不到，量到的那部分又偏向纯文本回复。
type ttftCollector struct {
	mu sync.Mutex
	// firstDelta 是首个增量到达的时刻，零值表示这次调用没有可信的 TTFT。
	firstDelta time.Time
	// deltas 是增量的条数。只有一条文本时说明底层可能退化成了非流式（见 ttft）。
	deltas int
	// streamed 表示收到过推理或工具进度事件：只有真流式的解析器才会发它们。
	streamed bool
	// maxGap 是首个事件之后，两次事件之间等得最久的一次（不含处理事件本身的耗时）。
	maxGap time.Duration
	// parent 是外层装饰器（调试轨迹）的 collector，增量同样报给它。
	parent *ttftCollector
}

type ttftCollectorKey struct{}

type textDeltaObserverKey struct{}

type textDeltaObserver interface {
	// 返回真表示这一轮已经留下了对方会一直看得到的输出（或排除不了），上游据此
	// 不再换候选重来。Telegram 草稿只是临时预览，不算。
	ObserveTextDelta(ctx context.Context, text string) bool
}

func withTextDeltaObserver(ctx context.Context, observer textDeltaObserver) context.Context {
	if ctx == nil || observer == nil {
		return ctx
	}
	return context.WithValue(ctx, textDeltaObserverKey{}, observer)
}

func textDeltaObserverFromContext(ctx context.Context) textDeltaObserver {
	if ctx == nil {
		return nil
	}
	observer, _ := ctx.Value(textDeltaObserverKey{}).(textDeltaObserver)
	return observer
}

func withTTFTCollector(ctx context.Context) (context.Context, *ttftCollector) {
	collector := &ttftCollector{parent: ttftCollectorFromContext(ctx)}
	return context.WithValue(ctx, ttftCollectorKey{}, collector), collector
}

func ttftCollectorFromContext(ctx context.Context) *ttftCollector {
	if ctx == nil {
		return nil
	}
	collector, _ := ctx.Value(ttftCollectorKey{}).(*ttftCollector)
	return collector
}

func (c *ttftCollector) observeDelta(at time.Time, streamed bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.deltas++
	c.streamed = c.streamed || streamed
	if c.firstDelta.IsZero() {
		c.firstDelta = at
	}
	c.mu.Unlock()
	c.parent.observeDelta(at, streamed)
}

func (c *ttftCollector) observeGap(gap time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.maxGap = max(c.maxGap, gap)
	c.mu.Unlock()
	c.parent.observeGap(gap)
}

func (c *ttftCollector) maxStreamGap() time.Duration {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxGap
}

// ttft 返回相对 started 的首 token 时延；没有可信结论时返回 0。
//
// 只有一条文本增量时不报：部分不支持原生流式的适配器只会发送完整文本，
// 无法据此区分首 token 时间与总耗时。
func (c *ttftCollector) ttft(started time.Time) time.Duration {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if (c.deltas < 2 && !c.streamed) || c.firstDelta.IsZero() || !c.firstDelta.After(started) {
		return 0
	}
	return c.firstDelta.Sub(started)
}

// streamingLLMProvider 用流式跑一次调用，攒成完整响应后交出去。
type streamingLLMProvider struct {
	provider LLMProvider
}

type streamingRequestKey struct{}

func streamingRequested(ctx context.Context) bool {
	enabled, _ := ctx.Value(streamingRequestKey{}).(bool)
	return enabled
}

func (p *streamingLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch provider := p.provider.(type) {
	case *registryFailoverLLMProvider, *profileFailoverLLMProvider, *modelRequestTimeoutLLMProvider:
		return p.provider.Generate(context.WithValue(ctx, streamingRequestKey{}, true), req)
	case *transientRetryLLMProvider:
		// 和非流式一样总走重试包装：单次请求上限在那里统一施加，关掉重试也不例外。
		streaming := &streamingLLMProvider{provider: provider.provider}
		return generateWithTransientRetry(ctx, streaming, req, !provider.disableRetry)
	}
	streamer, ok := p.provider.(streamingLLMClient)
	if !ok {
		return p.provider.Generate(ctx, req)
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, err := streamer.Stream(streamCtx, req)
	if err != nil {
		if streamUnsupported(err) {
			return p.provider.Generate(ctx, req)
		}
		return nil, err
	}
	if events == nil {
		return nil, errors.New("diana: llm provider returned a nil stream")
	}
	// 停顿超时返回后，defer 的 cancel 会断开上游连接，把并发名额还回去。
	return accumulateChatEvents(ctx, req, events, llmStreamStallTimeout)
}

// llmStreamStallTimeout 是流开始出事件之后，两个事件之间最多等多久。超时就断开，
// 当作可换候选的失败，不再干等到单次模型上限（llmRequestTimeoutDefault）。
//
// 首个事件之前不计：推理模型首字前可能静默很久（生产 11-30～12-07 首字 p99.9
// 181s、最长 342s），那一段仍由单次上限兜底。首字之后几乎都在持续出字：同期 10351 次
// 成功请求里，首字后的总耗时（两事件间隔的上界）p99.9 150s，k3 最长 77s；而 kimi k3
// 和 sub2api 各有一次首字后断流，干等满 5 分钟才失败。
//
// 取值参照主流做法：Codex 的 SSE 空闲超时 5 分钟（含首字前），Vercel AI SDK 分
// firstChunkMs / chunkMs 两段。这里首字后单独一段，所以可以比 5 分钟短得多。
// 调试轨迹记了 max_stream_gap_ms，可按真实间隔再调。
const llmStreamStallTimeout = 2 * time.Minute

// streamStallError 是流在首个事件之后停顿太久。错误文本带 "stream idle timeout"，
// 和 Chat Completions 的空闲超时同一分类：跳过原地重试，直接换下一个候选。
func streamStallError(timeout time.Duration) error {
	return fmt.Errorf("diana: llm stream idle timeout: no event for %s after output started: %w", timeout, context.DeadlineExceeded)
}

func (p *streamingLLMProvider) ManagesAttemptTimeout() bool {
	manager, ok := p.provider.(llmAttemptTimeoutManager)
	return ok && manager.ManagesAttemptTimeout()
}

func streamUnsupported(err error) bool {
	if err == nil || errors.Is(err, errLLMOutputCommitted) {
		return false
	}
	switch llm.ErrorStatusCode(err) {
	case 0, 400, 404, 405, 422, 501:
	default:
		return false
	}
	return containsAnyMarker(strings.ToLower(err.Error()), []string{"streaming is not supported", "streaming not supported", "streaming unsupported", "does not support streaming", "stream is not supported"})
}

func healthFailureCause(err error) error {
	var committed committedLLMError
	if errors.As(err, &committed) {
		return committed.cause
	}
	return err
}

// accumulateChatEvents 把事件流攒成一个完整响应，顺便记下首 token 时刻和最长停顿。
// stallTimeout > 0 时，首个事件之后任意两次事件之间超过它就报停顿超时。
func accumulateChatEvents(ctx context.Context, req llm.GenerateRequest, events <-chan llm.ChatEvent, stallTimeout time.Duration) (response *llm.GenerateResponse, err error) {
	committed := false
	defer func() {
		if err != nil && committed {
			err = committedLLMError{cause: err}
		}
	}()
	collector := ttftCollectorFromContext(ctx)
	preview := newReplyPreviewSource(ctx, req)
	var text strings.Builder
	var visible llm.VisibleTextFilter
	var toolCalls []llm.ToolCall
	var usage llm.Usage
	var metadata llm.GenerateResponse
	completed := false
	streamErr := ""
	var streamCause error
	// 停顿计时在首个事件到达后才开始；每轮从开始等下一个事件时重新计时，
	// 处理事件（比如推送回复预览）花的时间不算上游停顿。
	var stall *time.Timer
	var stallC <-chan time.Time
	defer func() {
		if stall != nil {
			stall.Stop()
		}
	}()
	started := false
readLoop:
	for {
		var event llm.ChatEvent
		waitStart := time.Now()
		if started && stallTimeout > 0 {
			if stall == nil {
				stall = time.NewTimer(stallTimeout)
				stallC = stall.C
			} else {
				stall.Reset(stallTimeout)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stallC:
			collector.observeGap(time.Since(waitStart))
			return nil, streamStallError(stallTimeout)
		case next, ok := <-events:
			if started {
				collector.observeGap(time.Since(waitStart))
			}
			if !ok {
				break readLoop
			}
			started = true
			event = next
			noteSubtaskProgress(ctx)
		}
		switch event.Type {
		case llm.ChatEventTextDelta:
			event.Text = visible.Push(event.Text)
			if event.Text == "" {
				continue
			}
			collector.observeDelta(time.Now(), false)
			text.WriteString(event.Text)
			committed = preview.text(ctx, text.String()) || committed
		case llm.ChatEventReasoning, llm.ChatEventProgress:
			// Reasoning never enters visible text. Private replay state arrives on done.
			collector.observeDelta(time.Now(), true)
			committed = preview.toolInput(ctx, event.ToolInput) || committed
		case llm.ChatEventDone:
			completed = true
			if event.Response != nil {
				metadata = *event.Response
			}
		case llm.ChatEventToolCall:
			if event.ToolCall != nil {
				toolCalls = append(toolCalls, *event.ToolCall)
			}
		case llm.ChatEventUsage:
			if event.Usage != nil {
				usage = *event.Usage
			}
		case llm.ChatEventError:
			streamErr = event.Error
			streamCause = event.ErrorCause
			if streamErr == "" && streamCause != nil {
				streamErr = streamCause.Error()
			}
			if streamErr == "" {
				streamErr = "unknown stream error"
			}
			break readLoop
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if streamErr == "" && !completed {
		streamErr = "stream ended before completion"
	}
	if streamErr != "" {
		return nil, &streamingFailedError{reason: streamErr, cause: streamCause}
	}
	// A completed reasoning-only stream is not a usable assistant response.
	// Keep the candidate retry budget; never restart the non-streaming chain.
	if strings.TrimSpace(text.String()) == "" && len(toolCalls) == 0 {
		return nil, &streamingFailedError{reason: "output is empty (no text or tool calls)", cause: llm.ErrCompletionEmpty}
	}
	if len(toolCalls) == 0 {
		if notice := llm.RejectionNoticeError(text.String()); notice != nil {
			return nil, notice
		}
	}
	return &llm.GenerateResponse{
		Provider: metadata.Provider, Model: metadata.Model,
		ContinuationScope: metadata.ContinuationScope, AnthropicThinking: metadata.AnthropicThinking, ReasoningContent: metadata.ReasoningContent, ResponsesOutput: metadata.ResponsesOutput,
		Text:      text.String(),
		ToolCalls: toolCalls,
		Usage:     usage,
	}, nil
}

type streamingFailedError struct {
	reason string
	cause  error
}

func (e *streamingFailedError) Unwrap() error { return e.cause }

func (e *streamingFailedError) Error() string {
	if e == nil || strings.TrimSpace(e.reason) == "" {
		return "diana: llm stream failed"
	}
	return "diana: llm stream failed: " + e.reason
}

// withLLMStreamingRun 把流式包在最内层。关掉时原样返回，不进链。
func (r *Runtime) withLLMStreamingRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	if run == nil || !boolValue(r.configForContext(ctx).LLMStreamingEnabled, true) {
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&streamingLLMProvider{provider: provider})
	}
}
