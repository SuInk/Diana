// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/google/uuid"
)

const (
	backgroundJobTimeout   = 60 * time.Minute
	backgroundJobCodeRunes = 20000
)

// backgroundJobRunner 在后台执行一段纯 codemode 脚本，不调用 LLM；测试可替换它。
type backgroundJobRunner func(ctx context.Context, state backgroundAgentState) (string, error)

// startBackgroundJob 预约并启动一个零模型调用的后台 codemode 脚本任务，返回任务号。
func (r *Runtime) startBackgroundJob(ctx context.Context, event MessageEvent, title, code string, run backgroundJobRunner, handoff backgroundHandoffRunner) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", errors.New("title is required")
	}
	if utf8.RuneCountInString(title) > backgroundAgentTitleRunes {
		title = truncateRunes(title, backgroundAgentTitleRunes)
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return "", errors.New("code is required")
	}
	if utf8.RuneCountInString(code) > backgroundJobCodeRunes {
		return "", fmt.Errorf("code 超过 %d 字，请把大块数据放进工作区文件里再处理", backgroundJobCodeRunes)
	}

	r.backgroundStartMu.Lock()
	defer r.backgroundStartMu.Unlock()
	session := sessionKey(event)
	now := time.Now()
	if running := r.runningBackgroundJobs(session, now); running >= backgroundJobPerSession {
		return "", fmt.Errorf("这个会话已有 %d 个后台脚本 job 在跑，等它们结束或先取消一个", running)
	}
	state := &backgroundAgentState{
		Kind:      backgroundKindJob,
		Title:     title,
		Session:   session,
		Event:     event,
		Goal:      code,
		Phase:     "queued",
		StartedAt: now,
		UpdatedAt: now,
	}
	id, err := r.launchBackgroundJob(ctx, state, run, handoff)
	if err != nil {
		return "", errors.New("后台脚本 job 没能登记")
	}
	return id, nil
}

// launchBackgroundJob 登记并起跑一个后台脚本；新开的和重启后接着跑的共用。接着跑时
// 脚本从头再跑一遍：codemode 脚本没有中途存档，只能整段重来。
func (r *Runtime) launchBackgroundJob(ctx context.Context, state *backgroundAgentState, run backgroundJobRunner, handoff backgroundHandoffRunner) (string, error) {
	if run == nil {
		run = r.runBackgroundJobScript
	}
	if handoff == nil {
		handoff = r.runBackgroundHandoff
	}
	task := PluginTask{
		Kind: backgroundJobKind,
		Name: "后台脚本：" + truncateRunes(state.Title, 24),
		// 存代码不存标题：事件页重试要拿它整段重跑。
		Request:     state.Goal,
		Key:         "bg-job-" + uuid.NewString(),
		Timeout:     backgroundJobTimeout,
		Unthrottled: true,
		Run: func(taskCtx context.Context, _ PluginTaskServices) (PluginTaskResult, error) {
			return r.runBackgroundJob(taskCtx, state, run, handoff)
		},
		resumeID:      state.ID,
		resumeEventID: state.EventID,
	}
	return r.registerBackgroundTask(ctx, state, task)
}

func (r *Runtime) runBackgroundJob(ctx context.Context, state *backgroundAgentState, run backgroundJobRunner, handoff backgroundHandoffRunner) (PluginTaskResult, error) {
	ctx = context.WithValue(ctx, backgroundAgentRunKey{}, true)
	snapshot := r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
		s.Phase = "running"
	})
	startedAt := time.Now()
	r.recordBackgroundJobTrace(ctx, "后台脚本开始", map[string]any{
		"phase":      "background_job_started",
		"tool":       "codemode",
		"tool_input": map[string]any{"title": snapshot.Title, "code": snapshot.Goal},
	})
	output, err := run(ctx, snapshot)
	if ctx.Err() != nil && r.suspendBackgroundOnStop(ctx, state) {
		// 运行时停了：不收尾、不回报，下次启动整段重跑。
		r.recordBackgroundJobTrace(ctx, "后台脚本随服务停止挂起", map[string]any{
			"phase":       "background_job_suspended",
			"tool":        "codemode",
			"duration_ms": time.Since(startedAt).Milliseconds(),
		})
		return PluginTaskResult{}, errBackgroundSuspended
	}
	finished := map[string]any{
		"phase":       "background_job_finished",
		"tool":        "codemode",
		"tool_output": output,
		"duration_ms": time.Since(startedAt).Milliseconds(),
	}
	switch {
	case ctx.Err() != nil:
		finished["error"] = "已取消或超时：" + ctx.Err().Error()
	case err != nil:
		finished["error"] = err.Error()
	}
	r.recordBackgroundJobTrace(ctx, "后台脚本结束", finished)
	if ctx.Err() != nil {
		reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "cancelled", "", handoff)
		return PluginTaskResult{Reply: reply}, nil
	}
	if err != nil {
		reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "failed", r.hideModelIdentity(state.Event, publicTaskErrorMessage(err)), handoff)
		return PluginTaskResult{Reply: reply}, nil
	}
	reply := r.finalizeBackgroundTaskDelivery(ctx, state, "completed", output, handoff)
	return PluginTaskResult{Reply: reply}, nil
}

// runBackgroundJobScript 直接执行 codemode JS 脚本，不调用任何 LLM；
// 工具表严格按发起人权限构建，并剥离外发与嵌套开任务工具。
func (r *Runtime) runBackgroundJobScript(ctx context.Context, state backgroundAgentState) (string, error) {
	event := state.Event
	cfg := r.effectiveConfigForEvent(event)
	jobCtx := context.WithValue(ctx, backgroundAgentRunKey{}, true)
	jobCtx = withLLMUsageContext(jobCtx, event)
	relationship := r.relationshipPolicy(jobCtx, event)

	registry, err := r.newReplyAgentRegistry(jobCtx, cfg, event, relationship, nil)
	if err != nil {
		return "", err
	}
	if registry != nil {
		defer registry.Close()
		stripBackgroundWorkerTools(registry)
	}
	agentCfg := restrictAgentConfigForMode(cfg, agent.Config{
		WorkDir:                    AgentWorkspaceDir(),
		SkillRoots:                 cfg.AgentSkillRoots,
		MCPConfigPath:              cfg.AgentMCPConfigPath,
		CommandSandboxAllowNetwork: cfg.AgentCommandSandboxAllowNetwork,
		FileWriteEnabled:           cfg.agentFileWriteAllowed(),
		CommandTimeoutMS:           cfg.AgentCommandTimeoutMS,
		BrowserCDPURL:              cfg.AgentBrowserCDPURL,
		BrowserTimeoutMS:           cfg.AgentBrowserTimeoutMS,
		BrowserControl:             r.browserControlFor(cfg),
		DesktopControl:             r.desktopControlFor(cfg),
		BuiltinBrowser:             r.browserBoxFor(cfg),
		BrowserToolsDisabled:       r.browserToolsDisabledFor(cfg),
	})
	res, err := agent.RunCodeModeScript(jobCtx, agentCfg, registry, agent.CodeModeScriptRequest{
		Code:    state.Goal,
		Timeout: backgroundJobTimeout,
		TraceID: "bg-job-" + state.ID,
		// 脚本里每次工具调用都进操作日志和这条消息的调试记录，和后台 agent 一个口径，
		// 事件页才看得到脚本跑到哪一步、哪次调用出了错；每次调用的摘要也记成进展。
		Observer: r.backgroundJobObserver(event, state.ID),
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Output), nil
}

// recordBackgroundJobTrace 把脚本的起止写进触发消息的调试记录（带本任务号）。脚本
// 不调模型，没有这两步的话调试面板里只剩零散的工具调用，看不到跑的是哪段代码、
// 最后交出了什么。调试模式没开时 ctx 里没有轨迹，什么也不写。
func (r *Runtime) recordBackgroundJobTrace(ctx context.Context, message string, metadata map[string]any) {
	state := debugTraceFromContext(ctx)
	if state == nil {
		return
	}
	input, _ := metadata["tool_input"].(map[string]any)
	output, _ := metadata["tool_output"].(string)
	input, output = r.maskSecretsForTrace(ctx, input, output)
	if input != nil {
		metadata["tool_input"] = input
	}
	if _, ok := metadata["tool_output"]; ok {
		metadata["tool_output"] = output
	}
	r.recordDebugTrace(state, message, metadata)
}

// backgroundJobProgressNotes 是后台脚本留在事件页上的进展条数：轮询脚本一跑几百次，
// 只留最近的。
const (
	backgroundJobProgressNotes = 30
	backgroundJobProgressRunes = 160
)

// backgroundJobObserver 在主回复的观察器之外，把脚本里每次工具调用记成一条进展。
func (r *Runtime) backgroundJobObserver(event MessageEvent, id string) agent.RunObserver {
	base := r.agentRunObserver(event)
	calls := 0
	return func(ctx context.Context, runEvent agent.RunEvent) {
		base(ctx, runEvent)
		if runEvent.Phase != agent.RunPhaseToolCompleted {
			return
		}
		calls++
		result := strings.TrimSpace(runEvent.ToolOutput)
		if runEvent.Error != "" {
			result = "出错：" + runEvent.Error
		}
		_, result = r.maskSecretsForTrace(ctx, nil, strings.Join(strings.Fields(result), " "))
		note := fmt.Sprintf("第 %d 次调用 %s：%s", calls, runEvent.Tool, truncateRunes(result, backgroundJobProgressRunes))
		r.subagentMu.Lock()
		state, ok := r.backgroundAgents[id]
		r.subagentMu.Unlock()
		if !ok {
			return
		}
		r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
			s.Notes = append(s.Notes, note)
			if len(s.Notes) > backgroundJobProgressNotes {
				s.Notes = append([]string(nil), s.Notes[len(s.Notes)-backgroundJobProgressNotes:]...)
			}
		})
	}
}
