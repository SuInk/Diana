// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

const sessionCommandsPluginID = "official.session-commands"

// SessionCommandsPlugin 提供管会话的斜杠指令：/new、/stop、/compact、/box reset、/task、
// /model。查状态的 /status 和 #diana 在状态查询插件里。指令怎么认、群里要不要点名、谁能用由核心统一管
// （见 chat_command_plugins.go），这里只管执行。默认开启，不需要的机器人或群可以在插件页关掉，
// 关掉后这些指令按普通消息处理。
type SessionCommandsPlugin struct{}

func NewSessionCommandsPlugin() *SessionCommandsPlugin { return &SessionCommandsPlugin{} }

func (p *SessionCommandsPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:      sessionCommandsPluginID,
		Name:    "会话指令",
		Version: "0.1.0",
		Description: "提供 /new、/stop、/compact、/box reset、/task、/model 这组斜杠指令：" +
			"开新会话、中断任务、压缩上下文、重置工作区、管理后台任务、查看和切换模型。" +
			"指令不经过模型、不进上下文，仅主人和管理员可用；私聊直接发，群聊需 @机器人、/指令@机器人 或引用机器人的消息。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Commands: []PluginCommandSpec{
			{Name: "new", Kind: PluginCommandSlash, Usage: "/new", Description: "中断在途任务并清空上下文（主人使用时同时清空工作区）"},
			{Name: "stop", Kind: PluginCommandSlash, Usage: "/stop", Description: "中断本会话正在进行的回复与后台任务（保留上下文）"},
			{Name: "compact", Kind: PluginCommandSlash, Usage: "/compact", Description: "将当前会话较早消息压缩为摘要"},
			{Name: "box", Kind: PluginCommandSlash, Usage: "/box reset", Description: "仅主人可清空本会话工作区（保留上下文）"},
			{Name: "task", Kind: PluginCommandSlash, Usage: "/task [status] | /task cancel <任务ID|all>", Description: "查看或取消后台任务"},
			{Name: "model", Kind: PluginCommandSlash, Usage: "/model [vision|intent|image|群] [序号|配置名/模型|模型]", Description: "不带参数查看当前模型和带编号的配置列表；带参数就切换本机器人的对话模型（先测试可用再保存）。前面加 vision/intent/image 改对应用途，加「群」只改本群，「/model 群 重置」恢复跟随机器人",
				// 换模型前要实测目标模型，图片模型的探测最长 90 秒（modelSwitchImageProbeTimeout）。
				Timeout: 2 * time.Minute},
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
	case "new":
		if args != "" {
			return "用法：/new"
		}
		owner := r.effectiveConfigForEvent(event).IsOwnerEvent(event)
		code, err := r.resetSession(event, owner)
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
		if !owner {
			return "已开启新会话，当前上下文已清空，工作区文件保留。"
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
		if !r.effectiveConfigForEvent(event).IsOwnerEvent(event) {
			return "只有机器人主人可以清空本会话的工作区。"
		}
		if err := r.resetSessionBox(event); err != nil {
			log.Printf("diana /box reset failed: %v", err)
			return "重置工作区容器失败，请稍后重试。"
		}
		return "已重置当前会话的工作区容器，聊天上下文保留。"
	case "task":
		return r.runSlashTask(ctx, event, args)
	case "model":
		return r.runSlashModel(ctx, event, args)
	default:
		return ""
	}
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

const slashModelUsage = "用法：/model 查看；/model <模型> 切换对话模型；/model <配置名>/<模型> 指定配置；/model <序号> 换成列表里那套配置的默认模型；" +
	"前面加 vision、intent、image 改对应用途；/model 群 <模型> 只改本群，/model 群 重置 恢复跟随机器人。"

// runSlashModel 查看或切换模型。写法照主流机器人：OpenClaw、Hermes 的「/model 提供商/模型」，
// 只写模型名时按唯一匹配找配置；AstrBot 的「/provider 序号」。
//
// 切换和主人用自然语言让 llm_config 工具换模型走同一条路（applyLLMConfigCommand）：先问后端
// 模型列表、实测目标模型可用，再写进模型分配；机器人关了「聊天里改模型」时一样不让改。
func (r *Runtime) runSlashModel(ctx context.Context, event MessageEvent, args string) string {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return r.renderSlashModel(event)
	}
	command := llmConfigCommand{}
	switch head := strings.ToLower(fields[0]); head {
	case llmConfigRoleChat, llmConfigRoleVision, llmConfigRoleIntent, llmConfigRoleImage:
		command.Role = head
		fields = fields[1:]
	case "群", "group":
		command.Scope = "group"
		fields = fields[1:]
		if len(fields) == 1 && (fields[0] == "重置" || strings.EqualFold(fields[0], "reset")) {
			return r.resetSlashGroupModel(event)
		}
	}
	if len(fields) != 1 {
		return slashModelUsage
	}
	if reply := r.resolveSlashModelTarget(fields[0], &command); reply != "" {
		return reply
	}
	result := r.applyLLMConfigCommand(ctx, event, command, r.llmModelLister())
	recordLLMConfigSkillLog(ctx, PluginRequest{
		Event:    event,
		Text:     "/model " + args,
		OwnerID:  r.effectiveConfigForEvent(event).OwnerIDForEvent(event),
		LLMStore: r.llmStore,
		AppLogs:  r.appLogWriter(),
	}, result, nil)
	return result.Reply
}

// resolveSlashModelTarget 把「序号」「配置名/模型」「模型」三种写法落到 llmConfigCommand 上。
// 带斜杠时只有斜杠前面真是一套配置的名称或 ID 才拆开：OpenRouter 这类模型 ID 自己就带斜杠
// （moonshotai/kimi-k2），这时整串当模型名。返回非空表示写法有误，直接回给用户。
func (r *Runtime) resolveSlashModelTarget(target string, command *llmConfigCommand) string {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	var profiles []llm.Profile
	if store != nil {
		profiles = store.Profiles().Profiles
	}
	if index, err := strconv.Atoi(target); err == nil {
		if index < 1 || index > len(profiles) {
			return fmt.Sprintf("序号 %d 不在列表里，发 /model 查看编号。", index)
		}
		command.ProviderID = profiles[index-1].ID
		return ""
	}
	if prefix, model, ok := strings.Cut(target, "/"); ok && model != "" {
		for _, profile := range profiles {
			if profile.ID == prefix || strings.EqualFold(profile.Name, prefix) {
				command.ProviderID, command.Model = profile.ID, model
				return ""
			}
		}
	}
	command.Model = target
	return ""
}

// renderSlashModel 先说这个会话现在实际用哪个对话模型，再列配置和用法。
func (r *Runtime) renderSlashModel(event MessageEvent) string {
	current := r.configuredChatModelLabel(r.effectiveConfigForEvent(event))
	if current == "" {
		current = "未配置"
	}
	return strings.Join([]string{"当前对话模型：" + current, r.renderLLMProfiles(), slashModelUsage}, "\n")
}

func (r *Runtime) resetSlashGroupModel(event MessageEvent) string {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "" {
		return "只能在群聊里恢复本群的模型。"
	}
	cfg, err := r.modelConfigForEvent(event)
	if err != nil {
		return "恢复失败：" + err.Error()
	}
	if !boolValue(cfg.OwnerLLMConfigEnabled, true) {
		return "当前机器人已关闭聊天里改模型。"
	}
	if err := r.saveGroupChatModel(event, GroupChatModel{}); err != nil {
		return "恢复失败：" + err.Error()
	}
	return "本群已恢复跟随机器人的对话模型。"
}
