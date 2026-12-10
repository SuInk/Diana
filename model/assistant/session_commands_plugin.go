// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

const sessionCommandsPluginID = "official.session-commands"

// SessionCommandsPlugin 提供看状态和管会话的斜杠指令：/status、/new、/stop、/compact、
// /box reset、/task、/model。指令怎么认、群里要不要点名、谁能用由核心统一管
// （见 chat_command_plugins.go），这里只管执行。默认开启，不需要的机器人或群可以在插件页关掉，
// 关掉后这些指令按普通消息处理。
type SessionCommandsPlugin struct{}

func NewSessionCommandsPlugin() *SessionCommandsPlugin { return &SessionCommandsPlugin{} }

func (p *SessionCommandsPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:      sessionCommandsPluginID,
		Name:    "会话指令",
		Version: "0.1.0",
		Description: "提供 /status、/new、/stop、/compact、/box reset、/task、/model 这组斜杠指令：" +
			"查看运行状态和上下文占用、开新会话、中断任务、压缩上下文、重置工作区、管理后台任务。" +
			"指令不经过模型、不进上下文；私聊直接发，群聊需 @机器人、/指令@机器人 或引用机器人的消息。" +
			"/status 群成员可用，其余仅主人和管理员。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Commands: []PluginCommandSpec{
			{Name: "status", Kind: PluginCommandSlash, Usage: "/status", Description: "查看运行状态、当前模型、缓存命中率与上下文占用", MemberAllowed: true},
			{Name: "new", Kind: PluginCommandSlash, Usage: "/new", Description: "中断在途任务并开启新会话（清空上下文与工作区容器）"},
			{Name: "stop", Kind: PluginCommandSlash, Usage: "/stop", Description: "中断本会话正在进行的回复与后台任务（保留上下文）"},
			{Name: "compact", Kind: PluginCommandSlash, Usage: "/compact", Description: "将当前会话较早消息压缩为摘要"},
			{Name: "box", Kind: PluginCommandSlash, Usage: "/box reset", Description: "仅重置本会话工作区容器（保留上下文）"},
			{Name: "task", Kind: PluginCommandSlash, Usage: "/task [status] | /task cancel <任务ID|all>", Description: "查看或取消后台任务"},
			{Name: "model", Kind: PluginCommandSlash, Usage: "/model", Description: "查看当前模型配置列表"},
		},
	}
}

// Handle 不参与普通回复链路：指令由核心在进入模型之前派发给 RunChatCommand。
func (p *SessionCommandsPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (p *SessionCommandsPlugin) RunChatCommand(ctx context.Context, req ChatCommandRequest) string {
	r, event, args := req.runtime, req.Event, req.Args
	if r == nil {
		return ""
	}
	switch req.Command.Name {
	case "status":
		if args != "" {
			return "用法：/status"
		}
		// 普通成员看裁剪版；关掉成员指令时根本走不到这里（见 isIgnoredSlashCommand）。
		return r.renderSlashStatus(ctx, event, req.Manager)
	case "new":
		if args != "" {
			return "用法：/new"
		}
		code, err := r.resetSession(event, true)
		if err != nil {
			log.Printf("diana /new session reset failed (code=%s): %v", code, err)
			switch code {
			case "busy":
				return "正在重置会话，请稍候。"
			case "stopping":
				return "服务正在停止，无法开启新会话。"
			default:
				return "开启新会话失败，请稍后重试。"
			}
		}
		return "已开启新会话，当前上下文已清空。"
	case "stop":
		if args != "" {
			return "用法：/stop"
		}
		return r.runSlashStop(event)
	case "compact":
		if args != "" {
			return "用法：/compact"
		}
		return r.runSlashCompact(event)
	case "box":
		if !strings.EqualFold(args, "reset") {
			return "用法：/box reset"
		}
		if err := r.resetSessionBox(event); err != nil {
			log.Printf("diana /box reset failed: %v", err)
			return "重置工作区容器失败，请稍后重试。"
		}
		return "已重置当前会话的工作区容器，聊天上下文保留。"
	case "task":
		return r.runSlashTask(ctx, event, args)
	case "model":
		if args != "" {
			return "用法：/model"
		}
		return r.renderLLMProfiles()
	default:
		return ""
	}
}

// configuredChatModelLabel 返回「配置名 / 模型 ID」，给主人和管理员看。
func (r *Runtime) configuredChatModelLabel(cfg BotConfig) string {
	name, model := r.configuredChatModel(cfg)
	switch {
	case name != "" && model != "":
		return name + " / " + model
	case model != "":
		return model
	default:
		return name
	}
}

// configuredChatModel 返回聊天主模型的配置名和模型 ID。
func (r *Runtime) configuredChatModel(cfg BotConfig) (name string, model string) {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store == nil {
		return "", ""
	}
	set := store.Profiles().WithDefaults()
	var profiles []llm.Profile
	if len(cfg.ModelRoles) > 0 {
		profiles, _ = r.roleBoundProfiles(PurposeReply, set, llm.GroupChat, cfg.ModelRoles)
	}
	if len(profiles) == 0 {
		profiles, _ = r.roleBoundProfiles(PurposeReply, set, llm.GroupChat)
	}
	if len(profiles) == 0 {
		profiles = llmProfilesInGroup(set, llm.GroupChat)
	}
	if len(profiles) == 0 {
		if first, ok := set.FirstProfile(); ok {
			profiles = []llm.Profile{first}
		}
	}
	if len(profiles) == 0 {
		return "", ""
	}
	primary := profiles[0]
	return strings.TrimSpace(primary.Name), strings.TrimSpace(primary.Config.Model)
}

// renderSlashStatus 拼 /status 的回复。full 给主人和管理员：带模型配置名、供应商和全进程
// 的活跃回复数。普通成员看到的是裁剪版：只有本会话自己的数据和模型 ID，不露配置名
// （常带着账号或用途备注）、供应商和其它会话的运行情况。
func (r *Runtime) renderSlashStatus(ctx context.Context, event MessageEvent, full bool) string {
	now := r.clock()
	cfg := r.effectiveConfigForEvent(event)
	card := statusCardText(r.currentBuildInfo(), now)
	session := sessionKey(event)
	contextCount := len(r.contextHistory(event))
	subagents := len(r.sessionSubagentStatuses(session))

	replyRec, hasReplyRec := r.replyContexts.sessionRecord(replySessionKey(event), now)

	var configuredModel string
	if full {
		configuredModel = r.configuredChatModelLabel(cfg)
	} else {
		_, configuredModel = r.configuredChatModel(cfg)
	}
	lastModel := ""
	lastProvider := ""
	if hasReplyRec && replyRec.model != "" {
		lastModel = replyRec.model
		if full {
			lastProvider = replyRec.provider
		}
	}

	modelLine := "未配置"
	switch {
	case lastModel != "" && configuredModel != "":
		if configuredModel == lastModel || strings.HasSuffix(configuredModel, "/ "+lastModel) {
			modelLine = configuredModel
		} else {
			modelLine = fmt.Sprintf("%s（配置：%s）", lastModel, configuredModel)
		}
	case lastModel != "" && lastProvider != "":
		modelLine = lastProvider + " / " + lastModel
	case lastModel != "":
		modelLine = lastModel
	case configuredModel != "":
		modelLine = configuredModel + "（本会话尚无请求）"
	}

	var estTotalTokens, estNewTokens int64
	if hasReplyRec {
		for _, seg := range replyRec.segments {
			estTotalTokens += seg.Tokens
			estNewTokens += seg.NewTokens
		}
	}

	cacheLine, cumulative := r.sessionCacheLine(ctx, event, now)
	if !cumulative {
		cacheLine = "暂无本会话调用记录"
	}
	if !cumulative && hasReplyRec {
		switch {
		case replyRec.inputTokens > 0:
			cached := replyRec.cachedTokens
			if cached > replyRec.inputTokens {
				cached = replyRec.inputTokens
			}
			hitPct := float64(cached) * 100 / float64(replyRec.inputTokens)
			cacheLine = fmt.Sprintf("%.1f%%（%d / %d tokens）", hitPct, cached, replyRec.inputTokens)
		case estTotalTokens > 0:
			reused := estTotalTokens - estNewTokens
			if reused < 0 {
				reused = 0
			}
			estPct := float64(reused) * 100 / float64(estTotalTokens)
			cacheLine = fmt.Sprintf("供应商未上报（前缀复用估算 %.1f%%）", estPct)
		}
	}

	window := int64(0)
	if hasReplyRec && replyRec.window > 0 {
		window = replyRec.window
	}
	if window <= 0 {
		window = r.promptContextWindowTokens(event, cfg)
	}
	usedTokens := int64(0)
	if hasReplyRec && replyRec.inputTokens > 0 {
		usedTokens = replyRec.inputTokens
	} else if estTotalTokens > 0 {
		usedTokens = estTotalTokens
	}
	summaryTag := ""
	if strings.TrimSpace(r.contextSummary(event)) != "" {
		summaryTag = "（含压缩摘要）"
	}
	contextLine := fmt.Sprintf("窗口上限 %d tokens%s", window, summaryTag)
	if usedTokens > 0 && window > 0 {
		usedPct := float64(usedTokens) * 100 / float64(window)
		contextLine = fmt.Sprintf("%d / %d tokens（%.1f%%）%s", usedTokens, window, usedPct, summaryTag)
	} else if window > 0 {
		contextLine = fmt.Sprintf("0 / %d tokens（尚无本会话请求）%s", window, summaryTag)
	}

	lines := []string{
		card,
		"当前模型：" + modelLine,
		"缓存命中率：" + cacheLine,
		"上下文占用：" + contextLine,
	}
	if full {
		lines = append(lines, fmt.Sprintf("活跃回复协程：%d", r.activeCount()))
	}
	lines = append(lines,
		fmt.Sprintf("本会话上下文消息：%d 条", contextCount),
		fmt.Sprintf("本会话后台子代理：%d 个", subagents),
	)
	return strings.Join(lines, "\n")
}

// contextResetTimeReader 读会话最近一次 /new 的时刻，存储层的 SQLiteStore 满足它。
type contextResetTimeReader interface {
	ContextResetAt(ctx context.Context, session string) (time.Time, error)
}

// sessionCacheLine 照雨夹雪（mizorewww/pi-extension-telegram-agent 的
// src/observability/status.ts）按会话累计缓存命中率：从调用记录里把本会话今天 0 点起
// （今天 /new 过就从 /new 起）所有模型调用的输入和命中加起来算。只看上一轮第一步请求
// 时，主模型限流切到兜底模型的那一步必然冷启动，卡片上就是 0%，可同一轮后面几步和
// 之前的回复其实都在命中。读不到调用记录时 ok 为 false，交给调用方退回单次请求的口径。
func (r *Runtime) sessionCacheLine(ctx context.Context, event MessageEvent, now time.Time) (string, bool) {
	reader, ok := r.appLogWriter().(applog.SessionCacheUsageReader)
	if !ok {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	from := "今天 0 点起"
	r.mu.RLock()
	resets, _ := r.messageStore.(contextResetTimeReader)
	r.mu.RUnlock()
	if resets != nil {
		if at, err := resets.ContextResetAt(ctx, sessionKey(event)); err == nil && at.After(since) && at.Before(now) {
			since, from = at, "本会话 /new 后"
		}
	}
	query := applog.SessionCacheQuery{
		ProfileID: event.ProfileID,
		Platform:  r.currentPlatform(event),
		GroupID:   event.GroupID,
		Since:     since,
		Until:     now,
	}
	if query.GroupID == "" {
		query.UserID = event.UserID
	}
	usage, err := reader.SessionCacheUsage(ctx, query)
	switch {
	case err != nil:
		return "", false
	case usage.Calls == 0:
		return from + "暂无调用记录", true
	case usage.InputTokens <= 0:
		return fmt.Sprintf("供应商未上报（%s累计 %d 次调用）", from, usage.Calls), true
	}
	cached := min(usage.CachedInputTokens, usage.InputTokens)
	hitPct := float64(cached) * 100 / float64(usage.InputTokens)
	return fmt.Sprintf("%.1f%%（%s累计 %d 次调用，%d / %d tokens）", hitPct, from, usage.Calls, cached, usage.InputTokens), true
}

func (r *Runtime) runSlashStop(event MessageEvent) string {
	session := sessionKey(event)
	aborted := r.abortSessionRuns(session)
	subagents := r.cancelAllSessionSubagentTasks(session)
	pending := r.clearSessionPendingTurns(session)
	if aborted == 0 && subagents == 0 && pending == 0 {
		return "当前会话没有正在执行的回复或后台任务。"
	}
	return "已中断当前会话正在执行的任务，已有上下文保留。"
}

func (r *Runtime) runSlashCompact(event MessageEvent) string {
	events := r.contextHistory(event)
	if len(events) < 2 {
		return "当前会话上下文较短，无需压缩。"
	}
	keepCount := min(4, len(events)/2)
	if keepCount < 1 {
		keepCount = 1
	}
	compressCount := len(events) - keepCount
	compressed := append([]MessageEvent(nil), events[:compressCount]...)
	kept := append([]MessageEvent(nil), events[compressCount:]...)
	anchor := messageHistoryDedupeKey(kept[0])
	session := sessionKey(event)

	r.mu.Lock()
	if r.contextSummaries == nil {
		r.contextSummaries = map[string]string{}
	}
	if r.contextSummaryMarks == nil {
		r.contextSummaryMarks = map[string]int64{}
	}
	if r.historyWindowAnchors == nil {
		r.historyWindowAnchors = map[string]string{}
	}
	r.contextSummaries[session] = mergeContextSummary(r.contextSummaries[session], compressed)
	for _, item := range compressed {
		if item.Time > r.contextSummaryMarks[session] {
			r.contextSummaryMarks[session] = item.Time
		}
	}
	r.history[session] = kept
	if anchor != "" {
		r.historyWindowAnchors[session] = anchor
	} else {
		delete(r.historyWindowAnchors, session)
	}
	for key, buffer := range r.groupPromptHistory {
		if buffer.Session == session {
			buffer.Events = append([]MessageEvent(nil), kept...)
			r.groupPromptHistory[key] = buffer
		}
	}
	for key, state := range r.groupPromptSessions {
		if state.session == session {
			if anchor != "" {
				r.historyWindowAnchors[key] = anchor
			} else {
				delete(r.historyWindowAnchors, key)
			}
			state.mu.Lock()
			state.invalidated = true
			state.mu.Unlock()
			delete(r.groupPromptSessions, key)
		}
	}
	r.mu.Unlock()
	return fmt.Sprintf("已压缩当前会话上下文：归并 %d 条较早消息，保留最近 %d 条。", compressCount, len(kept))
}

func (r *Runtime) runSlashTask(ctx context.Context, event MessageEvent, args string) string {
	session := sessionKey(event)
	head, rest := splitFirstCommandToken(args)
	switch strings.ToLower(head) {
	case "", "status":
		if rest != "" {
			return "用法：/task [status] 或 /task cancel <任务ID|all>"
		}
		subagents := r.sessionSubagentStatuses(session)
		var runningCoding []CodingJob
		for _, job := range listCodingJobs() {
			if r.codingJobVisibleTo(job, event) && !job.finished() {
				runningCoding = append(runningCoding, job)
			}
		}
		if len(subagents) == 0 && len(runningCoding) == 0 {
			return "当前没有正在运行或排队的后台任务。"
		}
		now := r.clock()
		lines := []string{"当前后台任务："}
		for _, st := range subagents {
			elapsed := now.Sub(st.StartedAt).Round(time.Second)
			if elapsed < 0 || st.StartedAt.IsZero() {
				elapsed = 0
			}
			phase := firstNonEmpty(strings.TrimSpace(st.Phase), "running")
			summary := strings.TrimSpace(firstNonEmpty(st.Name, st.Kind))
			if summary != "" {
				lines = append(lines, fmt.Sprintf("- [子代理] %s | %s | %s | %s", st.ID, phase, elapsed, truncateRunes(summary, 60)))
			} else {
				lines = append(lines, fmt.Sprintf("- [子代理] %s | %s | %s", st.ID, phase, elapsed))
			}
		}
		sort.Slice(runningCoding, func(i, j int) bool { return runningCoding[i].StartedAt.Before(runningCoding[j].StartedAt) })
		for _, job := range runningCoding {
			elapsed := now.Sub(job.StartedAt).Round(time.Second)
			if elapsed < 0 || job.StartedAt.IsZero() {
				elapsed = 0
			}
			lines = append(lines, fmt.Sprintf("- [编码] %s | %s | %s | %s", job.ID, job.Agent, elapsed, truncateRunes(strings.TrimSpace(job.Instruction), 60)))
		}
		return strings.Join(lines, "\n")
	case "cancel":
		target, extra := splitFirstCommandToken(rest)
		if target == "" || extra != "" {
			return "用法：/task [status] 或 /task cancel <任务ID|all>"
		}
		if strings.EqualFold(target, "all") {
			total := r.cancelAllSessionSubagentTasks(session)
			for _, job := range listCodingJobs() {
				if r.codingJobVisibleTo(job, event) && !job.finished() {
					if _, err := r.cancelCodingJob(ctx, job.ID); err == nil {
						total++
					}
				}
			}
			if total == 0 {
				return "当前没有可取消的后台任务。"
			}
			return fmt.Sprintf("已取消 %d 个后台任务。", total)
		}
		if r.cancelSessionSubagentTask(event, target) {
			return fmt.Sprintf("已取消后台子代理任务 %s。", target)
		}
		if job, err := loadCodingJob(target); err == nil && r.codingJobVisibleTo(job, event) {
			if job.finished() {
				return fmt.Sprintf("编码任务 %s 已结束。", target)
			}
			if _, err := r.cancelCodingJob(ctx, target); err != nil {
				log.Printf("diana /task cancel coding job %s failed: %v", target, err)
				return fmt.Sprintf("终止编码任务 %s 失败：%v", target, err)
			}
			return fmt.Sprintf("已终止编码任务 %s。", target)
		}
		return fmt.Sprintf("未找到运行中的后台任务 %s。", target)
	default:
		return "用法：/task [status] 或 /task cancel <任务ID|all>"
	}
}
