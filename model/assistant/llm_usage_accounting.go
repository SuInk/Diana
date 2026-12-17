// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 用量记账挂在 provider 装饰链上，而不是逐个调用点手写。
//
// 一条消息真正花掉的 token 分散在很多次调用里：主动回复路由、回复规则路由、
// 记忆抽取、图片描述、子任务（subagent）、最终生成。以前只有其中几处显式调了
// recordLLMUsage，事件详情里看到的用量就少算一大截，而且每加一条新的模型调用
// 路径都得记得补一行——漏了也没人发现。改成装饰器之后，凡是经过 Runtime 取到
// 的 provider，调用一次就记一次，新增调用路径不需要额外动作。

type llmUsageContextKey struct{}

type llmUsagePurposeKey struct{}

type llmUsageState struct {
	event MessageEvent
}

// withLLMUsageContext 记下这一轮的消息事件，供装饰器把用量归到这条消息名下。
// 和 debug trace 不同，它不受调试开关影响：用量统计任何时候都要准。
//
// context.Context 只在当前调用链内有效，不能跨队列或定时器充当业务句柄。
// 异步入口必须从持久化的 MessageEvent 重新调用这个函数，不能继续沿用入队时的
// context；这样模型 profile、角色选择和用量归属才会一起恢复。
func withLLMUsageContext(ctx context.Context, event MessageEvent) context.Context {
	if ctx == nil {
		return ctx
	}
	ctx = withModelConfigEvent(ctx, event)
	return context.WithValue(ctx, llmUsageContextKey{}, &llmUsageState{event: event})
}

func llmUsageFromContext(ctx context.Context) *llmUsageState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(llmUsageContextKey{}).(*llmUsageState)
	return state
}

// withLLMUsagePurpose 给接下来的模型调用打上用途标签。调用点知道自己在干什么，
// 比事后从请求内容猜要准。没打标签时退回按请求形状推断。
func withLLMUsagePurpose(ctx context.Context, purpose string) context.Context {
	purpose = strings.TrimSpace(purpose)
	if ctx == nil || purpose == "" {
		return ctx
	}
	return context.WithValue(ctx, llmUsagePurposeKey{}, purpose)
}

// 以下用途只用于记账：它们生成回复走的是主回复同一条路，模型怎么选也跟主回复
// 以前一样（不进 llmPurposeGroup，界面上不单独绑），只是用量要能和聊天回复分开看。
const (
	PurposeScheduledQuery = "scheduled_query"
	PurposeEventTrigger   = "event_trigger"
	PurposeFeedReply      = "feed_reply"
)

// withDefaultLLMUsagePurpose 只在调用方还没打标签时补上 purpose，已有的标签优先：
// 定时查询、事件触发同样走主回复那条路，但记账时要分得出来。
func withDefaultLLMUsagePurpose(ctx context.Context, purpose string) context.Context {
	if llmUsagePurposeFromContext(ctx) != "" {
		return ctx
	}
	return withLLMUsagePurpose(ctx, purpose)
}

func llmUsagePurposeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	purpose, _ := ctx.Value(llmUsagePurposeKey{}).(string)
	return purpose
}

// withLLMUsageAccountingRun 把用量记账装饰器接进 provider 链。没有消息事件的调用
// （后台索引、定时任务）也记，只是不归到哪条消息名下。
func (r *Runtime) withLLMUsageAccountingRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	state := llmUsageFromContext(ctx)
	if state == nil {
		state = &llmUsageState{}
	}
	return func(provider LLMProvider) (string, error) {
		return run(&usageAccountingLLMProvider{runtime: r, state: state, provider: provider})
	}
}

type usageAccountingLLMProvider struct {
	runtime  *Runtime
	state    *llmUsageState
	provider LLMProvider
}

type llmUsageAccountedKey struct{}

func (p *usageAccountingLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	// 同一次请求可能被两层记账装饰器包住（拿到一个已装饰的 provider 再交给另一条
	// 装饰链），只让最外层记，否则那一次调用会算两遍。
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(llmUsageAccountedKey{}) != nil {
		return p.provider.Generate(ctx, req)
	}
	ctx = context.WithValue(ctx, llmUsageAccountedKey{}, true)
	// 并发计数和记账共用这道闸：都要求「一次逻辑调用只数一次」。重试和配置档降级
	// 发生在更内层，一次调用里重试三回仍然只占一个并发位，这正是要显示的口径。
	defer p.runtime.beginLLMCall(p.provider, req)()
	// 墙钟时间在这里量而不是在各个调用点：装饰器已经包住了每一次调用，量的范围
	// 和记账的范围天然一致。放到调用点去量，新增一条调用路径就会漏一次。
	//
	// TTFT 由更内层的流式装饰器填进 collector：它才看得到 token 一个个到达。
	// 没开流式、或者底层退化成非流式时，collector 给 0，这一项就不记。
	ctx, collector := withTTFTCollector(ctx)
	ctx, attempts := withLLMAttemptCollector(ctx)
	started := time.Now()
	noteSubtaskProgress(ctx)
	response, err := p.provider.Generate(ctx, req)
	noteSubtaskProgress(ctx)
	elapsed := time.Since(started)
	ttft := collector.ttft(started)
	purpose := llmCallPurpose(ctx)
	p.recordFailures(ctx, attempts.snapshot(), req, response != nil && err == nil, err, elapsed, purpose)
	if response == nil {
		return response, err
	}
	p.runtime.recordLLMUsage(ctx, p.state.event, response.Provider, response.Model, response.Usage, purpose, elapsed, ttft)
	if tally := llmTokenTallyFromContext(ctx); tally != nil {
		tally(usageTokenTotal(response.Usage))
	}
	return response, err
}

type llmTokenTallyKey struct{}

// withLLMTokenTally 让接下来的每次模型调用把用掉的 token 数报给 add：后台任务按它
// 累计用量，用完发起人给的预算就停。
func withLLMTokenTally(ctx context.Context, add func(tokens int64)) context.Context {
	if ctx == nil || add == nil {
		return ctx
	}
	return context.WithValue(ctx, llmTokenTallyKey{}, add)
}

func llmTokenTallyFromContext(ctx context.Context) func(int64) {
	if ctx == nil {
		return nil
	}
	add, _ := ctx.Value(llmTokenTallyKey{}).(func(int64))
	return add
}

// usageTokenTotal 是一次调用用掉的 token：有总数用总数（含推理），没有就输入加输出。
func usageTokenTotal(usage llm.Usage) int64 {
	if usage.TotalTokens > 0 {
		return usage.TotalTokens
	}
	return usage.InputTokens + usage.OutputTokens
}

// recordFailures 把这次逻辑调用里失败的每一档写进运行日志。降级 provider 会逐档
// 上报；没经过降级 provider 的调用（单个客户端直连）只有最终错误，按一档记。
// 调用方取消或超时被上层掐掉不算失败。
func (p *usageAccountingLLMProvider) recordFailures(ctx context.Context, failures []llmAttemptFailure, req llm.GenerateRequest, ok bool, err error, elapsed time.Duration, purpose string) {
	if len(failures) == 0 {
		if ok || err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		failures = []llmAttemptFailure{{model: strings.TrimSpace(req.Model), err: err, elapsed: elapsed}}
	}
	for _, failure := range failures {
		p.runtime.recordLLMCallFailure(ctx, p.state.event, failure, purpose, ok)
	}
}

// TokensPerSecond 是输出 token 的生成速率，保留两位小数。
//
// 用输出 token 而不是总 token：输入是一次性喂进去的，把它算进速率会让长上下文的
// 调用看起来「很快」，而那恰恰是慢的那一类。
//
// 聚合时必须先把 token 和耗时分别加总再算，不能把每次调用的速率平均——一次 2000
// token 的生成和一次 5 token 的分类，两个速率平均出来没有任何物理意义。
func TokensPerSecond(outputTokens int64, duration time.Duration) float64 {
	if outputTokens <= 0 || duration <= 0 {
		return 0
	}
	return math.Round(float64(outputTokens)/duration.Seconds()*100) / 100
}
