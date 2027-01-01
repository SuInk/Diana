// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const sessionCommandsPluginID = "official.session-commands"

// sessionCommandAudienceSetting 管 /new、/stop、/compact、/task 谁能用。查状态的 #diana 和
// /status 用各插件共用的 commandAudienceSettingKey：这个键是从合并前的状态查询插件沿用下来的，
// 升级上来的机器人原来怎么设的就还是怎么设。
const sessionCommandAudienceSetting = "session_audience"

const boxCommandUsage = "用法：/box reset 清空整个工作区；/box clean cache 只清包缓存；/box clean trash 只清回收站"

// SessionCommandsPlugin 提供聊天里的会话指令：/new、/stop、/compact、/box reset、/task、
// /model 管会话，/status 和 #diana 查状态。指令怎么认、群里要不要点名、谁能用由核心统一管
// （见 chat_command_plugins.go），这里只管执行。默认开启，不需要的机器人或群可以在插件页关掉，
// 关掉后这些指令按普通消息处理。
type SessionCommandsPlugin struct {
	mu        sync.Mutex
	lastReply map[string]time.Time
	now       func() time.Time
}

func NewSessionCommandsPlugin() *SessionCommandsPlugin {
	return &SessionCommandsPlugin{lastReply: map[string]time.Time{}, now: time.Now}
}

func (p *SessionCommandsPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:      sessionCommandsPluginID,
		Name:    "会话指令",
		Version: "0.2.2",
		Description: "聊天里管会话、查状态的一组指令，都不经过模型、不进上下文。" +
			"/new、/stop、/compact、/box reset、/task、/model：开新会话、中断任务、压缩上下文、重置工作区、管理后台任务、查看和切换模型。" +
			"/goal：设一个目标在后台做到完成。" +
			"/status 和触发词（默认 " + statusCommandTrigger + "，可在设置里改）：查运行状态，触发词不用 @ 也能叫醒，同一会话默认冷却 5 秒。" +
			"私聊直接发，群聊需 @机器人、/指令@机器人 或引用机器人的消息。" +
			"默认只有主人和管理员能用，查状态和会话管理两组可分别在设置里放开给所有人；/model、/box reset 和设目标始终仅限主人和管理员。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Commands: []PluginCommandSpec{
			{Name: "new", Kind: PluginCommandSlash, Usage: "/new", Description: "中断在途任务并清空上下文（主人使用时同时清空工作区）", AudienceSetting: sessionCommandAudienceSetting},
			{Name: "stop", Kind: PluginCommandSlash, Usage: "/stop", Description: "中断本会话正在进行的回复与后台任务（保留上下文）", AudienceSetting: sessionCommandAudienceSetting},
			{Name: "compact", Kind: PluginCommandSlash, Usage: "/compact", Description: "将当前会话较早消息压缩为摘要", AudienceSetting: sessionCommandAudienceSetting},
			{Name: "box", Kind: PluginCommandSlash, Usage: "/box reset | /box clean cache|trash", Description: "仅主人可清空本会话工作区，或只清包缓存、回收站（保留上下文）"},
			{Name: "task", Kind: PluginCommandSlash, Usage: "/task [status] | /task cancel <任务ID|all>", Description: "查看或取消后台任务", AudienceSetting: sessionCommandAudienceSetting},
			{Name: "goal", Kind: PluginCommandSlash, Usage: "/goal [预算 200k] <目标> | /goal [status] | /goal edit <新目标> | /goal clear", Description: "设一个目标在后台做到完成或卡住为止，可选 token 预算，重启后接着做（仅主人和管理员能设、能改）；不带参数看进度，edit 改目标，clear 结束", AudienceSetting: sessionCommandAudienceSetting},
			{Name: "model", Kind: PluginCommandSlash, Usage: "/model [vision|intent|image|群] [序号|配置名/模型|模型]", Description: "不带参数查看当前模型和带编号的配置列表；带参数就切换本机器人的对话模型（先测试可用再保存）。前面加 vision/intent/image 改对应用途，加「群」只改本群，「/model 群 重置」恢复跟随机器人",
				// 换模型前要实测目标模型，图片模型的探测最长 90 秒（modelSwitchImageProbeTimeout）。
				Timeout: 2 * time.Minute},
			{Name: statusSlashCommand, Kind: PluginCommandSlash, Usage: "/status", Description: "查看运行状态、当前模型、缓存命中率与上下文占用", AudienceSetting: commandAudienceSettingKey},
			{Name: statusCommandTrigger, Kind: PluginCommandPhrase, Usage: statusCommandTrigger, Description: "回一张运行状态卡片（版本、平台、已运行时长），不用 @ 也能叫醒",
				AudienceSetting: commandAudienceSettingKey, PhraseSetting: statusCommandPhraseSetting},
		},
		Settings: []PluginSettingSpec{
			withSettingKey(commandAudienceSetting(CommandAudienceManagers,
				"谁能用触发词和 /status。选「所有人」后群成员也能查，看到的 /status 是不含配置名和供应商的裁剪版；"),
				commandAudienceSettingKey, "查状态可用范围"),
			withSettingKey(commandAudienceSetting(CommandAudienceManagers,
				"谁能用 /new、/stop、/compact、/task 和查看、结束目标的 /goal。选「所有人」后群成员也能清空本群上下文、打断正在进行的回复、取消本会话的后台任务（成员发 /new 不清空工作区）；"),
				sessionCommandAudienceSetting, "会话管理可用范围"),
			{
				Key:         statusCommandPhraseSetting,
				Label:       "触发词",
				Description: "换掉 " + statusCommandTrigger + "，比如「#小D」。整条消息就是这个词才触发，不区分大小写；留空恢复 " + statusCommandTrigger + "。",
				Type:        PluginSettingTypeString,
				Default:     statusCommandTrigger,
			},
			{
				Key:         statusCommandCooldownSetting,
				Label:       "冷却时间",
				Description: "同一群或私聊两次用触发词查状态之间的最短间隔；设为 0 可关闭冷却。/status 要 @机器人 才响应，不受冷却限制。",
				Type:        PluginSettingTypeNumber,
				Default:     int(defaultStatusCommandCooldown / time.Second),
				Min:         settingRange(0),
				Max:         settingRange(float64(maximumStatusCommandCooldown / time.Second)),
				Step:        1,
				Unit:        "秒",
			},
		},
	}
}

// withSettingKey 让同一个「可用范围」下拉框换个键和标题复用：一个插件里分组管指令时用。
func withSettingKey(spec PluginSettingSpec, key, label string) PluginSettingSpec {
	spec.Key, spec.Label = key, label
	return spec
}

// Handle 不参与普通回复链路：指令由核心在进入模型之前派发给 RunChatCommand。
func (p *SessionCommandsPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (p *SessionCommandsPlugin) RunChatCommand(ctx context.Context, req ChatCommandRequest) string {
	if name := req.Command.Name; name == statusSlashCommand || name == statusCommandTrigger {
		return p.runStatusCommand(ctx, req)
	}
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
		var clean agent.BoxCleanTarget
		switch strings.ToLower(strings.Join(strings.Fields(args), " ")) {
		case "reset":
		case "clean cache":
			clean = agent.BoxCleanCache
		case "clean trash":
			clean = agent.BoxCleanTrash
		default:
			return boxCommandUsage
		}
		if !r.effectiveConfigForEvent(event).IsOwnerEvent(event) {
			return "只有机器人主人可以清空本会话的工作区。"
		}
		if clean != "" {
			freed, err := r.cleanSessionBox(event, clean)
			if err != nil {
				log.Printf("diana /box clean %s failed: %v", clean, err)
				return "清理工作区失败，请稍后重试。"
			}
			label := "包缓存"
			if clean == agent.BoxCleanTrash {
				label = "回收站"
			}
			return "已清理本会话工作区的" + label + "，腾出 " + agent.FormatBoxBytes(freed) + "，其他文件保留。"
		}
		if err := r.resetSessionBox(event); err != nil {
			log.Printf("diana /box reset failed: %v", err)
			return "重置工作区容器失败，请稍后重试。"
		}
		return "已重置当前会话的工作区容器，聊天上下文保留。"
	case "task":
		return r.runSlashTask(ctx, event, args)
	case "goal":
		return r.runSlashGoal(ctx, event, args)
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
			// 压缩仍保留最近的消息，不能丢掉不会入库的自撤回或删除标记。
			// 新一轮重读归档，不沿用旧快照、工具状态或窗口起点。
			if len(state.recalledIDs) != 0 {
				r.groupPromptSessions[key] = &groupPromptSession{key: key, session: session, store: state.store, recalledIDs: maps.Clone(state.recalledIDs)}
			} else {
				delete(r.groupPromptSessions, key)
			}
			state.mu.Unlock()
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
