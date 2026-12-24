// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/llm"
)

// 同一条回复里的多个工具调用默认并行执行，照 Pi（雨夹雪用的 agent 内核）：工具默认
// 并行，有副作用或依赖先后的工具声明为顺序执行，一批里只要有一个顺序工具，整批退回
// 原来的逐个执行，严格按模型给的顺序。规则：
//   - 顺序工具见 sequentialTools，另外终止型工具、codemode、带图片结果却不能隔离读取的
//     工具、需要用户明确要求的调用、生图（排队状态只在逐个执行里跟踪）也一律逐个执行；
//   - send 和其他工具同一步时不发，收尾留到看过结果的下一步；
//   - 结果按模型的调用顺序回填，不按完成先后；超出步数预算的调用明确标为未执行；
//   - 写文件和改文件照 Pi 按路径排队（见 file_tools.go 的 lockFilePath），不同文件照样并行。
//
// MCP、插件这类动态工具没有登记的照默认并行，和 Pi 一致：模型很少把有依赖的调用放进同一步。
var sequentialTools = map[string]bool{
	// 发消息、互动、语音：先后就是群里看到的顺序。
	"react": true, "sticker": true, "sticker_favorite": true, "sticker_remove": true,
	"poke": true, "tts": true, "music": true, "phone_call": true, "hang_up": true, "call_screen": true,
	"cross_session_message": true, "telegram_images": true, "plugin_media": true, "mcp_media": true,
	"group_wordcloud": true, "reply_block": true, "platform": true,
	// 记忆、笔记、画像、提醒、订阅、事件：同一工具既查又改。
	"memory": true, "notebook": true, "thread_state": true, "relationship": true, "reminder": true,
	"subscription": true, "event_trigger": true, "github": true, "github_watch": true,
	// 后台任务、子代理、编码代理。
	"job": true, "task": true, "tasks": true, "subtask": true, "coding": true,
	// 工作区整体操作和生图。
	"sh_reset": true, "manage_files": true, "extract_archive": true, "image": true, "image_fix": true, "video": true,
	// 配置、安装、权限。
	"bot_config": true, "bot_admins": true, "plugin_manage": true, "llm_config": true, "runtime_config": true,
	"mcp_install": true, "mcp_set_enabled": true, "mcp_uninstall": true, "install_skill": true, "uninstall_skill": true,
	"install_package": true, "extension_access": true, "host_access": true, "identity_links": true, "platform_requests": true, "feed_post": true,
	// 浏览器和桌面：共用同一个页面或屏幕状态（browser_render 每次开独立页面，不在此列）。
	"browser_open": true, "browser_navigate": true, "browser_click": true, "browser_type": true, "browser_press_key": true,
	"browser_scroll": true, "browser_select": true, "browser_upload": true, "browser_wait": true, "browser_eval": true,
	"browser_tabs": true, "browser_text": true, "browser_screenshot": true, "browser_send_screenshot": true,
	"browser_captcha": true, "browser_handoff": true,
	"browser_ext_open": true, "browser_ext_click": true, "browser_ext_type": true, "browser_ext_read": true, "browser_ext_tabs": true,
	"desktop_click": true, "desktop_type": true, "desktop_key": true, "desktop_scroll": true, "desktop_screenshot": true,
	"desktop_elements": true, "desktop_windows": true, "desktop_job_create": true, "desktop_job_status": true,
	"desktop_job_pause": true, "desktop_job_resume": true, "desktop_job_cancel": true, "desktop_job_finish": true,
	"desktop_job_wait_confirm": true,
	// 按需加载工具会改本轮工具表。
	ToolsLoadToolName: true,
}

// parallelTool 报告一个已解析的调用能否和同批其他调用并行。
func parallelTool(name string, tool Tool) bool {
	if sequentialTools[name] || name == codeModeToolName || name == finalizeToolName {
		return false
	}
	if _, terminal := tool.(TerminalResultTool); terminal {
		return false
	}
	return true
}

type parallelRead struct {
	cachedOutput *string
	call         llm.ToolCall
	action       llmAction
	tool         Tool
	record       Step
	rawOutput    string
	output       string
	err          error
	metadata     map[string]any
	// outputBudget 不为零时替代 ToolOutputMaxChars 交给工具做分页，见 codeModeChildOutputBudget。
	outputBudget int
}

// Resolve the execution target without replacing the provider's call envelope.
func (r *Runner) parallelReadAction(call llm.ToolCall) (llmAction, bool) {
	action := llmAction{Action: "tool", Tool: call.Name, Input: cloneToolInput(call.Arguments)}
	if r.loader.native() || r.loader == nil && r.cfg.PlainTextReplyMode {
		action, err := r.dispatchAction(action)
		if err != nil {
			return action, false
		}
		tool, ok := r.registry.Get(action.Tool)
		return action, ok && parallelTool(action.Tool, tool)
	}
	if call.Name == ToolsExecuteToolName {
		var err error
		action, err = r.loader.dispatch(action)
		if err != nil {
			return action, false
		}
	}
	origTool := action.Tool
	origInput := cloneToolInput(action.Input)
	if call.Name != ToolsExecuteToolName {
		action.Tool, action.Input = r.registry.normalizeFamilyCall(action.Tool, action.Input)
	}
	resolvedTool, resolvedInput, err := r.registry.resolveFamilyCall(action.Tool, action.Input)
	if err != nil {
		return action, false
	}
	action.Tool = resolvedTool
	action.Input = resolvedInput
	if origTool != "" && resolvedTool != origTool {
		action.DisplayTool = origTool
		action.DisplayInput = origInput
	}
	tool, ok := r.registry.Get(action.Tool)
	return action, ok && parallelTool(action.Tool, tool)
}

// parallelReadBatch 判断这一批原生调用能否并行执行，能则返回要执行的调用下标（不含收尾）。
func (r *Runner) parallelReadBatch(calls []llm.ToolCall) ([]int, bool) {
	var indices []int
	seen := map[string]bool{}
	for index, call := range calls {
		if isReplySend(call) {
			continue
		}
		action, allowed := r.parallelReadAction(call)
		if !allowed {
			return nil, false
		}
		// 同一批里一模一样的调用交给逐个执行，那里按连续重复拒绝，不重复跑。
		signature := toolCallSignature(action.Tool, action.Input)
		if seen[signature] {
			return nil, false
		}
		seen[signature] = true
		tool, ok := r.registry.Get(action.Tool)
		if _, rich := tool.(ToolResultPartsTool); rich {
			if _, isolated := tool.(IsolatedReadTool); !isolated {
				return nil, false
			}
		}
		if !ok || r.registry.OperationDisabledError(action.Tool, action.Input) != nil || explicitUserRequestKind(tool, action.Input) != "" {
			return nil, false
		}
		// 和串行路径使用相同契约校验；合法的首次调用可按需登记，非法输入退回修复。
		if r.loader != nil && !r.loader.native() && !r.loader.isCore(action.Tool) {
			if _, err := r.loader.resolveLoaded(action); err != nil {
				return nil, false
			}
		}
		indices = append(indices, index)
	}
	return indices, len(indices) >= 2
}

func (r *Runner) runParallelReads(ctx context.Context, hooks *runHookState, observer RunObserver, traceID string, modelTurn, firstCall int, calls []llm.ToolCall, steps []Step) []parallelRead {
	reads := make([]parallelRead, len(calls))
	var wg sync.WaitGroup
	for index, call := range calls {
		action, _ := r.parallelReadAction(call)
		tool, _ := r.registry.Get(action.Tool)
		if provider, ok := tool.(IsolatedReadTool); ok {
			tool = provider.NewReadTool(false)
		}
		input := action.Input
		if typed, ok := tool.(ToolInputSchema); ok {
			input = coerceToolInputArrays(typed.InputSchema(), input)
		}
		input = resolveSearchRefs(action.Tool, minimalToolInput(action.Tool, input), steps)
		reads[index] = parallelRead{call: call, tool: tool, action: llmAction{Action: "tool", Tool: action.Tool, DisplayTool: action.DisplayTool, DisplayInput: cloneToolInput(action.DisplayInput), Input: input}}
		wg.Add(1)
		go func(read *parallelRead, ordinal int) {
			defer recoverGoroutinePanic("parallel_reads")
			defer wg.Done()
			r.runParallelRead(ctx, hooks, observer, traceID, modelTurn, ordinal, read)
		}(&reads[index], firstCall+index+1)
	}
	wg.Wait()
	return reads
}

func (r *Runner) runParallelRead(ctx context.Context, hooks *runHookState, observer RunObserver, traceID string, modelTurn, ordinal int, read *parallelRead) {
	action := read.action
	inputKeys := sortedInputKeys(action.Input)
	read.metadata = webSearchRunMetadataFromInput(action.Tool, action.Input)
	emitRunEvent(ctx, observer, RunEvent{TraceID: traceID, Phase: RunPhaseToolStarted, ModelTurn: modelTurn, ToolCall: ordinal, MaxToolCalls: r.cfg.MaxSteps, Tool: action.Tool, DisplayTool: action.DisplayTool, DisplayInput: cloneToolInput(action.DisplayInput), InputKeys: inputKeys, ToolInput: cloneToolInput(action.Input), Metadata: read.metadata})
	outputLimit := ToolOutputMaxChars
	toolTimeout := time.Duration(r.cfg.ToolTimeoutMS) * time.Millisecond
	budget := outputLimit
	if read.outputBudget > 0 {
		budget = read.outputBudget
	}
	toolCtx, cancel := contextWithToolBudget(WithToolOutputBudget(ctx, budget), toolTimeout, time.Duration(r.cfg.FinalizationReserveMS)*time.Millisecond)
	startedAt := time.Now()
	err := r.registry.OperationDisabledError(action.Tool, action.Input)
	if err == nil {
		err = hooks.before(toolCtx, action.Tool, action.Input)
	}
	blocked := err != nil
	var output string
	if err == nil {
		if read.cachedOutput != nil {
			output = *read.cachedOutput
		} else {
			output, err = invokeParallelTool(toolCtx, read.tool, action.Input)
		}
	}
	cancel()
	read.record = Step{Skipped: blocked, Tool: action.Tool, Input: action.Input, DurationMS: time.Since(startedAt).Milliseconds()}
	read.record.CacheHit = err == nil && read.cachedOutput != nil
	// 与逐个执行同一套遮罩和截断，见 Runner.Run。
	output = secretmask.Output(output)
	read.rawOutput = output
	read.err = err
	if err != nil {
		read.record.Error = secretmask.Text(normalizeToolError(err, toolCtx, ctx, int(toolTimeout/time.Millisecond)))
		output = toolExecutionErrorForModel(action.Tool, read.record.Error)
	} else {
		read.record.Output = truncateToolOutput(output, outputLimit)
		if action.Tool == ToolsLoadToolName {
			read.record.Output = output
		}
		output = read.record.Output
	}
	hooks.after(ctx, read.record)
	read.output = output
	read.metadata = mergeRunMetadata(read.metadata, researchRunMetadataFromOutput(action.Tool, read.rawOutput, err))
	if read.record.CacheHit {
		if read.metadata == nil {
			read.metadata = map[string]any{}
		}
		read.metadata["cache_hit"] = true
	}
	emitRunEvent(ctx, observer, RunEvent{TraceID: traceID, Phase: RunPhaseToolCompleted, ModelTurn: modelTurn, ToolCall: ordinal, MaxToolCalls: r.cfg.MaxSteps, Tool: action.Tool, DisplayTool: action.DisplayTool, DisplayInput: cloneToolInput(action.DisplayInput), InputKeys: inputKeys, ToolInput: cloneToolInput(action.Input), ToolOutput: read.record.Output, Metadata: read.metadata, OutputChars: len([]rune(read.record.Output)), DurationMS: read.record.DurationMS, Error: read.record.Error})
}

// Tool panics must become audited failures, not escape a Code Mode RPC worker
// goroutine and terminate the process. Trusted host hooks keep their own contract.
func invokeParallelTool(ctx context.Context, tool Tool, input map[string]any) (output string, err error) {
	defer func() {
		if value := recover(); value != nil {
			output = ""
			err = fmt.Errorf("tool execution panicked: %s", secretmask.Text(fmt.Sprint(value)))
		}
	}()
	return invokeTool(ctx, tool, input)
}

// parallelReadGuidance 合并同一批里各检索结果的观察提示，相同的只留一份，进度放最后。
func parallelReadGuidance(reads []parallelRead, steps []Step, remaining int) string {
	var parts []string
	seen := map[string]bool{}
	for _, read := range reads {
		if read.err != nil {
			continue
		}
		guidance := researchObservationGuidance(read.action.Tool, read.rawOutput, remaining)
		if guidance == "" || seen[guidance] {
			continue
		}
		seen[guidance] = true
		parts = append(parts, guidance)
	}
	if len(parts) == 0 {
		return ""
	}
	text := strings.Join(parts, "\n")
	if note := collectResearchProgress(steps).note(); note != "" {
		text += "\n\n" + note
	}
	return text
}
