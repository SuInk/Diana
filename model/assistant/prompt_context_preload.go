// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sync"
)

// promptContextPreload 是提示词三个只读上下文层的并发预取结果。
//
// 会话线程便签、长期记忆检索、笔记本命中和窗口外媒体索引都要各自查一次存储层（每次各带 2 秒
// 超时），彼此没有依赖，却一直是串行执行的。它们全部发生在 event 被改写完之后，
// 所以并发是安全的：每条路径都只读，不碰 event。
//
// 预取在这里启动、在组装提示词时收取，中间还夹着建 Agent 工具表、意图路由等真正
// 的工作，等于把这几次查询的耗时藏进那段时间里。
type promptContextPreload struct {
	wg sync.WaitGroup

	sessionThread       string
	sessionThreadMemory *StructuredMemoryItem
	threadState         string
	threadStates        []ThreadState
	notebookContext     string
	worldBookContext    string
	selfNoteContext     string
	walletContext       string
	memoryEntityIndex   string
	memoryCueContext    string
	forwardedOpinion    string
	// earlierHistory 是向量召回的、已滑出最近消息窗口的相关原话，见 earlierHistoryRecall。
	earlierHistory []MessageEvent
	// selfFactContext 是按触发词带上的「关于自己的事实」，纯本地匹配，不需要并发。
	selfFactContext string
	// selfNoteUsage 是自述层进入全局预算之前的自有账。
	selfNoteUsage contextLayerUsage
	mediaIndex    []durableMediaIndexEntry
}

// startPromptContextPreload 并发预取几层只读上下文。调用方必须在使用结果前调用
// wait，并且只能在 event 不会再被改写之后调用本函数。
// 长期记忆与人员画像不再每轮自动注入上下文，需要时由模型按需调用 memory 工具检索。
func (r *Runtime) startPromptContextPreload(
	ctx context.Context,
	event MessageEvent,
	queryText string,
	history []MessageEvent,
	wantMediaIndex bool,
) *promptContextPreload {
	preload := &promptContextPreload{
		selfFactContext: capabilitySelfFactContext(memoryRetrievalText(event, queryText)),
	}

	preload.wg.Add(9)
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:48")
		defer preload.wg.Done()
		preload.sessionThread, preload.sessionThreadMemory = r.sessionThreadNoteDetailed(ctx, event)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:52")
		defer preload.wg.Done()
		preload.threadState, preload.threadStates = r.privateThreadStateContextDetailed(ctx, event)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:60")
		defer preload.wg.Done()
		preload.notebookContext = r.notebookContext(ctx, event, queryText)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:64")
		defer preload.wg.Done()
		preload.worldBookContext = r.worldBookContext(ctx, event, queryText)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:72")
		defer preload.wg.Done()
		preload.selfNoteContext, preload.selfNoteUsage = r.selfNoteContext(ctx, event)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:wallet")
		defer preload.wg.Done()
		preload.walletContext = r.walletContext(ctx, event)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:memory_entity_index")
		defer preload.wg.Done()
		preload.memoryEntityIndex = r.memoryEntityIndexContext(ctx, event)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:memory_cue")
		defer preload.wg.Done()
		preload.memoryCueContext = r.memoryCueContext(ctx, event, queryText)
		preload.forwardedOpinion = r.forwardedOpinionContext(ctx, event, queryText, history)
	}()
	go func() {
		defer recoverGoroutinePanic("prompt_context_preload.go:earlier_history")
		defer preload.wg.Done()
		preload.earlierHistory = r.earlierHistoryRecall(ctx, event, queryText, history)
	}()
	if wantMediaIndex {
		preload.wg.Add(1)
		go func() {
			defer recoverGoroutinePanic("prompt_context_preload.go:74")
			defer preload.wg.Done()
			preload.mediaIndex = r.durableMediaIndex(ctx, event)
		}()
	}
	return preload
}

func (p *promptContextPreload) wait() {
	if p == nil {
		return
	}
	p.wg.Wait()
}

// layerUsage 汇总各层的自有账。authoritativePluginContext 那条路径上 preload 为
// nil，此时只有便签那份（也多半是零值），照样要能取。
func (p *promptContextPreload) layerUsage(extra ...contextLayerUsage) []contextLayerUsage {
	layers := make([]contextLayerUsage, 0, len(extra)+1)
	for _, usage := range extra {
		if usage.Layer != "" {
			layers = append(layers, usage)
		}
	}
	if p != nil && p.selfNoteUsage.Layer != "" {
		layers = append(layers, p.selfNoteUsage)
	}
	return layers
}
