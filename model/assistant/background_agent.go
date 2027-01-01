// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
	"github.com/google/uuid"
)

// 后台任务（task）与后台脚本（job）共用一套生命周期、并发配额和主会话回流通道：
//   - task：带模型推理的后台子会话，独立上下文多轮执行，支持中途 message 补充与
//     report(progress / need_input / done) 双向协作；
//   - job：零模型调用的后台 codemode 脚本，适合步骤已确定的耗时工具流水线（见 background_job.go）。
//
// 两者都不直接往聊天里发消息或文件；到达 need_input / done / failed / exhausted 时，
// 统一以 `[task <id> <status> ↪ #<origin>]` 或 `[job <id> <status> ↪ #<origin>]`
// 回流给主会话，由主会话带着完整人设自然回复发起人并用 send(files) 交付工作区产物。
const (
	backgroundAgentKind        = "background_agent"
	backgroundJobKind          = "background_job"
	backgroundKindTask         = "task"
	backgroundKindJob          = "job"
	backgroundJobPerSession    = 4
	backgroundAgentKeepDone    = time.Hour
	backgroundAgentTitleRunes  = 80
	backgroundReportMaxRunes   = 16000
	backgroundProgressThrottle = 3 * time.Minute
	backgroundHandoffTimeout   = 3 * time.Minute

	backgroundAgentProgressRunes = 600

	backgroundAgentProgressTag  = "【进度】"
	backgroundAgentNeedInputTag = "【提问】"
	backgroundAgentDoneTag      = "【完成】"
	backgroundAgentBlockedTag   = "【受阻】"

	backgroundReportToolName = "report"
)

type backgroundAgentState struct {
	ID          string
	Kind        string // "task" | "job"
	Title       string
	Session     string
	Event       MessageEvent
	Goal        string
	IsGoal      bool  // /goal 设的持久目标，见 goal_command.go
	TokenBudget int64 // 0 是不设预算；只有发起人明确给了才有
	TokensUsed  int64
	// GoalEditedAfterRound 是 /goal edit 改目标时已经做完的轮数，0 是没改过。
	GoalEditedAfterRound int
	Round                int
	MaxRounds            int
	Notes                []string
	UserMessages         []string
	PendingMessages      []string
	PendingQuestion      string
	Phase                string // queued / running / need_input / completed / exhausted / failed / cancelled
	Result               string
	LastProgressAt       time.Time
	StartedAt            time.Time
	UpdatedAt            time.Time
	// EventID 是触发任务的那条入站事件，重启后接着跑时靠它挂回事件页原来那一行。
	EventID string
	// suspended 是运行时停了、任务没跑完就被打断：不算取消，库里留着，下次启动接着跑。
	suspended bool
	wakeCh    chan struct{}
}

// backgroundAgentRunKey 标记「这是后台任务自己的运行」：里面不再挂开任务的工具，
// 免得任务套任务。
type backgroundAgentRunKey struct{}

func isBackgroundAgentRun(ctx context.Context) bool {
	value, _ := ctx.Value(backgroundAgentRunKey{}).(bool)
	return value
}

// backgroundRoundRunner 跑后台 task 的一轮，返回模型这一轮的原始输出；测试可替换它。
type backgroundRoundRunner func(ctx context.Context, state backgroundAgentState) (string, error)

// backgroundHandoffRunner 把后台 task/job 的阶段事件回流给主会话生成自然回复（并可交付文件）；
// 测试可替换它，生产环境默认走 r.runBackgroundHandoff。
type backgroundHandoffRunner func(ctx context.Context, state backgroundAgentState, phase, body string) (string, error)

// backgroundReportSink 在后台 task 单轮内接收 report 工具的回调，让 report(progress)
// 实时节流上报、report(need_input/done) 经 TerminalResultTool 立即结束本轮。
type backgroundReportSink struct {
	mu               sync.Mutex
	onProgress       func(text string)
	lastProgressAt   time.Time
	progressThrottle time.Duration
}

type backgroundReportTool struct {
	sink *backgroundReportSink
}

func newBackgroundReportTool(sink *backgroundReportSink) *backgroundReportTool {
	return &backgroundReportTool{sink: sink}
}

func (*backgroundReportTool) Name() string { return backgroundReportToolName }

func (*backgroundReportTool) Description() string {
	return "向主会话汇报后台任务进展、向发起人提问或提交最终结果（写清工作区中生成的文件路径）。" +
		"kind=progress 汇报阶段进展并继续执行；kind=need_input 暂停等待发起人补充回答并结束本轮；" +
		"kind=blocked 同一个阻塞连续三轮都没解决、不靠发起人或外部变化就推进不了时，写清卡在哪并结束任务，只是难、慢、没把握或还没做完时不要用；" +
		"kind=done 提交最终结果并结束任务。"
}

func (*backgroundReportTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"kind", "text"}, map[string]any{
		"kind": toolEnumParam("汇报类型。", "progress", "need_input", "blocked", "done"),
		"text": toolStringParam("汇报正文、要向发起人确认的问题，或最终结果（含工作区文件路径）。"),
	})
}

type backgroundReportPayload struct {
	OK       bool   `json:"ok"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Reported bool   `json:"reported"`
}

func (t *backgroundReportTool) Run(_ context.Context, input map[string]any) (string, error) {
	kind := strings.TrimSpace(inputString(input, "kind"))
	text := strings.TrimSpace(inputString(input, "text"))
	if text == "" {
		return "", errors.New("report: text is required")
	}
	if utf8.RuneCountInString(text) > backgroundReportMaxRunes {
		text = truncateRunes(text, backgroundReportMaxRunes)
	}
	switch kind {
	case "progress":
		reported := false
		if t.sink != nil {
			t.sink.mu.Lock()
			throttle := t.sink.progressThrottle
			if throttle <= 0 {
				throttle = backgroundProgressThrottle
			}
			now := time.Now()
			if t.sink.lastProgressAt.IsZero() || now.Sub(t.sink.lastProgressAt) >= throttle {
				t.sink.lastProgressAt = now
				reported = true
				fn := t.sink.onProgress
				t.sink.mu.Unlock()
				if fn != nil {
					fn(text)
				}
			} else {
				t.sink.mu.Unlock()
			}
		}
		return marshalBackgroundTool(backgroundReportPayload{OK: true, Kind: kind, Reported: reported})
	case "need_input", "blocked", "done":
		return marshalBackgroundTool(backgroundReportPayload{OK: true, Kind: kind, Text: text, Reported: true})
	default:
		return "", fmt.Errorf("report: kind 必须是 progress、need_input、blocked 或 done，收到 %q", kind)
	}
}

// TerminalResult 实现 agent.TerminalResultTool：need_input 与 done 立即结束本轮，
// 不浪费额外一轮 send 模型调用；progress 返回 false 让子会话继续干活。
func (*backgroundReportTool) TerminalResult(output string) (string, bool) {
	var payload backgroundReportPayload
	if err := json.Unmarshal([]byte(output), &payload); err != nil || !payload.OK {
		return "", false
	}
	switch payload.Kind {
	case "need_input":
		return backgroundAgentNeedInputTag + strings.TrimSpace(payload.Text), true
	case "blocked":
		return backgroundAgentBlockedTag + strings.TrimSpace(payload.Text), true
	case "done":
		return backgroundAgentDoneTag + strings.TrimSpace(payload.Text), true
	default:
		return "", false
	}
}

// backgroundWorkerDisallowedTools 是后台 task 子会话和后台 job 脚本都不能直接调的工具：
// 不许绕过主会话直接往群里发消息/文件，不许任务套任务，也不许在后台改机器人配置。
var backgroundWorkerDisallowedTools = []string{
	dianaBackgroundTaskToolName,
	dianaBackgroundJobToolName,
	dianaSubtaskToolName,
	"send_attachment",
	dianaCrossSessionToolName,
	dianaPokeToolName,
	dianaReactionToolName,
	dianaStickerToolName,
	replyBlockToolName,
	"bot_config",
	"llm_config",
}

func stripBackgroundWorkerTools(registry *agent.ToolRegistry) {
	if registry == nil {
		return
	}
	for _, name := range backgroundWorkerDisallowedTools {
		registry.Remove(name)
	}
}

func stripBackgroundSpawnTools(registry *agent.ToolRegistry) {
	if registry == nil {
		return
	}
	for _, name := range []string{dianaBackgroundTaskToolName, dianaBackgroundJobToolName, dianaSubtaskToolName} {
		registry.Remove(name)
	}
}

// startBackgroundAgent 预约并启动一个后台 task，返回任务号。
func (r *Runtime) startBackgroundAgent(ctx context.Context, event MessageEvent, title, goal string, maxRounds int, run backgroundRoundRunner, handoff backgroundHandoffRunner) (string, error) {
	return r.startBackgroundAgentWith(ctx, event, title, goal, maxRounds, backgroundAgentOptions{}, run, handoff)
}

// backgroundAgentOptions 是 /goal 用的开关：IsGoal 的任务一个会话同时只留一个；
// TokenBudget 大于 0 时用完就停。
type backgroundAgentOptions struct {
	IsGoal      bool
	TokenBudget int64
}

// startBackgroundAgentWith 开一个后台 task。照 Codex 的 goal 和 Pi 的子代理，不按轮数、
// 时长截停：做到交出【完成】、【受阻】，被 /stop、/goal clear 取消，或用完发起人给的
// token 预算为止。maxRounds 大于 0 只给测试和内部调用卡轮数。
func (r *Runtime) startBackgroundAgentWith(ctx context.Context, event MessageEvent, title, goal string, maxRounds int, opts backgroundAgentOptions, run backgroundRoundRunner, handoff backgroundHandoffRunner) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return "", errors.New("goal is required")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = truncateRunes(goal, 28)
	} else if utf8.RuneCountInString(title) > backgroundAgentTitleRunes {
		title = truncateRunes(title, backgroundAgentTitleRunes)
	}
	if maxRounds < 0 {
		maxRounds = 0
	}
	// 会话限额检查和登记必须串行；预留插件任务本身也会获取 subagentMu。
	r.backgroundStartMu.Lock()
	defer r.backgroundStartMu.Unlock()
	session := sessionKey(event)
	now := time.Now()
	r.subagentMu.Lock()
	r.pruneBackgroundAgentsLocked(now)
	running, goalRunning := 0, false
	for _, state := range r.backgroundAgents {
		if state.Session == session && state.effectiveKind() == backgroundKindTask && !backgroundAgentFinished(state.Phase) {
			running++
			goalRunning = goalRunning || state.IsGoal
		}
	}
	r.subagentMu.Unlock()
	if opts.IsGoal && goalRunning {
		return "", errors.New("这个会话已经有一个目标在做，先 /goal clear 再设新的")
	}
	if run == nil {
		run = r.runBackgroundAgentRound
	}
	if handoff == nil {
		handoff = r.runBackgroundHandoff
	}
	state := &backgroundAgentState{
		Kind:        backgroundKindTask,
		Title:       title,
		Session:     session,
		Event:       event,
		Goal:        goal,
		IsGoal:      opts.IsGoal,
		TokenBudget: max(opts.TokenBudget, 0),
		MaxRounds:   maxRounds,
		Phase:       "queued",
		StartedAt:   now,
		UpdatedAt:   now,
		wakeCh:      make(chan struct{}, 1),
	}
	return r.launchBackgroundAgent(ctx, state, run, handoff)
}

// launchBackgroundAgent 登记并起跑一个后台 task；新开的和重启后接着做的共用。
func (r *Runtime) launchBackgroundAgent(ctx context.Context, state *backgroundAgentState, run backgroundRoundRunner, handoff backgroundHandoffRunner) (string, error) {
	title := state.Title
	task := PluginTask{
		Kind:        backgroundAgentKind,
		Name:        "后台任务：" + truncateRunes(title, 24),
		Request:     state.Goal,
		Key:         "bg-" + uuid.NewString(),
		Untimed:     true,
		Unthrottled: true,
		Run: func(taskCtx context.Context, services PluginTaskServices) (PluginTaskResult, error) {
			return r.runBackgroundAgent(taskCtx, state, services, run, handoff)
		},
		resumeID:      state.ID,
		resumeEventID: state.EventID,
	}
	return r.registerBackgroundTask(ctx, state, task)
}

// registerBackgroundTask 预约任务、登记状态并落库后起跑；新开的和重启后接着跑的共用。
// state.ID 非空就是接着跑，沿用原来的任务号。
func (r *Runtime) registerBackgroundTask(ctx context.Context, state *backgroundAgentState, task PluginTask) (string, error) {
	reservation := r.reservePluginTasksForTurn(ctx, state.Event, []PluginTask{task})
	if len(reservation.reserved) == 0 {
		return "", errors.New("后台任务没能登记")
	}
	reserved := reservation.reserved[0]
	r.subagentMu.Lock()
	state.ID = reserved.id
	state.EventID = reserved.eventID
	state.suspended = false
	if r.backgroundAgents == nil {
		r.backgroundAgents = map[string]*backgroundAgentState{}
	}
	r.backgroundAgents[reserved.id] = state
	r.subagentMu.Unlock()
	r.persistGoals()
	r.startPluginTaskReservation(reservation)
	return reserved.id, nil
}

// sendBackgroundAgentMessage 向正在运行或等待输入的后台 task 转交发起人的补充说明或回答。
func (r *Runtime) sendBackgroundAgentMessage(actor MessageEvent, id, text string) (backgroundAgentState, error) {
	id = strings.TrimSpace(id)
	text = strings.TrimSpace(text)
	if id == "" {
		return backgroundAgentState{}, errors.New("message 需要 id")
	}
	if text == "" {
		return backgroundAgentState{}, errors.New("message 需要 text")
	}
	cfg := r.effectiveConfigForEvent(actor)
	session := sessionKey(actor)
	r.subagentMu.Lock()
	state, ok := r.backgroundAgents[id]
	if !ok || state.Session != session {
		r.subagentMu.Unlock()
		return backgroundAgentState{}, fmt.Errorf("这个会话里没有任务 %s", id)
	}
	if state.effectiveKind() != backgroundKindTask {
		r.subagentMu.Unlock()
		return backgroundAgentState{}, fmt.Errorf("%s 是后台脚本 job，不支持中途追加消息", id)
	}
	if backgroundAgentFinished(state.Phase) {
		phase := state.Phase
		r.subagentMu.Unlock()
		return backgroundAgentState{}, fmt.Errorf("任务 %s 已处于终态（%s），无法继续追加消息", id, phase)
	}
	if !canControlBackgroundTask(cfg, actor, state) {
		r.subagentMu.Unlock()
		return backgroundAgentState{}, errors.New("只有任务发起人、管理员或主人可以给这个后台任务发补充信息")
	}
	state.UserMessages = append(state.UserMessages, text)
	state.PendingMessages = append(state.PendingMessages, text)
	if state.Phase == "need_input" {
		state.Phase = "running"
		state.PendingQuestion = ""
	}
	state.UpdatedAt = time.Now()
	snapshot := cloneBackgroundAgentState(state)
	wakeCh := state.wakeCh
	r.subagentMu.Unlock()
	r.persistGoals()

	if wakeCh != nil {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	return snapshot, nil
}

// canControlBackgroundTask 限制普通群成员只能操控自己发起的任务；主人与管理员可操控本会话任意任务。
func canControlBackgroundTask(cfg BotConfig, actor MessageEvent, state *backgroundAgentState) bool {
	if state == nil {
		return false
	}
	if cfg.IsManagerEvent(actor) {
		return true
	}
	return strings.TrimSpace(state.Event.UserID) != "" && strings.TrimSpace(state.Event.UserID) == strings.TrimSpace(actor.UserID)
}

func (r *Runtime) canControlBackgroundTaskByID(actor MessageEvent, id string) (bool, error) {
	cfg := r.effectiveConfigForEvent(actor)
	session := sessionKey(actor)
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	state, ok := r.backgroundAgents[id]
	if !ok || state.Session != session {
		return false, fmt.Errorf("这个会话里没有在跑的任务 %s", id)
	}
	if !canControlBackgroundTask(cfg, actor, state) {
		return false, errors.New("只有任务发起人、管理员或主人可以取消这个后台任务")
	}
	return true, nil
}

func (r *Runtime) runBackgroundAgent(ctx context.Context, state *backgroundAgentState, services PluginTaskServices, run backgroundRoundRunner, handoff backgroundHandoffRunner) (PluginTaskResult, error) {
	ctx = context.WithValue(ctx, backgroundAgentRunKey{}, true)
	// 重启后接着做的目标从存下的轮数往下数；停机前正在等回答的，先接着等。
	r.subagentMu.Lock()
	round, resumedQuestion := state.Round, state.PendingQuestion
	r.subagentMu.Unlock()
	if resumedQuestion != "" && !r.waitForBackgroundInput(ctx, state) {
		if r.suspendBackgroundOnStop(ctx, state) {
			return PluginTaskResult{}, errBackgroundSuspended
		}
		reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "cancelled", "", handoff)
		return PluginTaskResult{Reply: reply}, nil
	}
	for state.MaxRounds <= 0 || round < state.MaxRounds {
		round++
		snapshot := r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
			s.Round = round
			s.Phase = "running"
			s.PendingQuestion = ""
		})
		// 本轮吃掉已入队的用户补充，传进本轮请求。
		r.consumePendingMessages(state)
		output, err := run(ctx, snapshot)
		if ctx.Err() != nil {
			if r.suspendBackgroundOnStop(ctx, state) {
				return PluginTaskResult{}, errBackgroundSuspended
			}
			// 取消或到了总时限：交出已有进度，不当失败报。
			reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "cancelled", "", handoff)
			return PluginTaskResult{Reply: reply}, nil
		}
		if err != nil {
			r.updateBackgroundAgent(state, func(s *backgroundAgentState) { s.Phase = "failed" })
			reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "failed", fmt.Sprintf("第 %d 轮出错：%s", round, r.hideModelIdentity(state.Event, publicTaskErrorMessage(err))), handoff)
			return PluginTaskResult{Reply: reply}, nil
		}
		kind, body := parseBackgroundAgentOutput(output)
		switch kind {
		case backgroundAgentDoneTag:
			reply := r.finalizeBackgroundTaskDelivery(ctx, state, "completed", body, handoff)
			return PluginTaskResult{Reply: reply}, nil
		case backgroundAgentBlockedTag:
			reply := r.finalizeBackgroundTaskDelivery(ctx, state, "blocked", body, handoff)
			return PluginTaskResult{Reply: reply}, nil
		case backgroundAgentNeedInputTag:
			question := strings.TrimSpace(body)
			if question == "" {
				question = "需要你补充更多信息才能继续。"
			}
			snapshot := r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
				s.Phase = "need_input"
				s.PendingQuestion = question
				s.Notes = append(s.Notes, "【向发起人提问】"+question)
			})
			if services.Report != nil {
				services.Report(PluginTaskProgress{Phase: "need_input", Completed: round, Total: state.MaxRounds})
			}
			// 立即回流主会话向发起人提问（不受 5s 进度节流拦截）。
			r.sendBackgroundIntermediateHandoff(ctx, snapshot, "need_input", question, handoff)
			// 挂起等待主会话通过 message 转交发起人的回答。
			if !r.waitForBackgroundInput(ctx, state) {
				if r.suspendBackgroundOnStop(ctx, state) {
					return PluginTaskResult{}, errBackgroundSuspended
				}
				// 等回答不设时限，只有被取消才走到这里。
				reply := r.finalizeBackgroundTaskDelivery(context.Background(), state, "cancelled", "", handoff)
				return PluginTaskResult{Reply: reply}, nil
			}
			// 收到回答后不白白扣光最后一轮，继续进入下一轮。
			if round == state.MaxRounds {
				round--
			}
			continue
		default:
			note := strings.TrimSpace(body)
			snapshot := r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
				s.Notes = append(s.Notes, note)
				s.LastProgressAt = time.Now()
			})
			if snapshot.TokenBudget > 0 && snapshot.TokensUsed >= snapshot.TokenBudget {
				reply := r.finalizeBackgroundTaskDelivery(ctx, state, "budget_limited", note, handoff)
				return PluginTaskResult{Reply: reply}, nil
			}
			if round == state.MaxRounds {
				reply := r.finalizeBackgroundTaskDelivery(ctx, state, "exhausted", body, handoff)
				return PluginTaskResult{Reply: reply}, nil
			}
			if services.Report != nil {
				services.Report(PluginTaskProgress{
					Phase:     "running",
					Message:   fmt.Sprintf("🔄 后台任务 %s 第 %s 轮：%s", state.ID, backgroundRoundLabel(round, state.MaxRounds), truncateRunes(note, backgroundAgentProgressRunes)),
					Completed: round,
					Total:     state.MaxRounds,
				})
			}
		}
	}
	reply := r.finalizeBackgroundTaskDelivery(ctx, state, "completed", "", handoff)
	return PluginTaskResult{Reply: reply}, nil
}

func (r *Runtime) consumePendingMessages(state *backgroundAgentState) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	state.PendingMessages = nil
}

// waitForBackgroundInput 等发起人回答，不设时限；只有任务被取消时返回 false。
func (r *Runtime) waitForBackgroundInput(ctx context.Context, state *backgroundAgentState) bool {
	// 已经先一步收到补充消息时立刻继续。
	r.subagentMu.Lock()
	already := len(state.PendingMessages) > 0
	wakeCh := state.wakeCh
	r.subagentMu.Unlock()
	if already {
		return true
	}
	// 等回答不设时限：等的时候不调模型，目标也扛得过重启。
	for {
		select {
		case <-ctx.Done():
			return false
		case <-wakeCh:
			r.subagentMu.Lock()
			hasPending := len(state.PendingMessages) > 0
			r.subagentMu.Unlock()
			if hasPending {
				return true
			}
		}
	}
}

// finalizeBackgroundTaskDelivery 更新终态并通过主会话回流生成自然回复（带兜底文案）。
func (r *Runtime) finalizeBackgroundTaskDelivery(ctx context.Context, state *backgroundAgentState, phase, result string, handoff backgroundHandoffRunner) string {
	snapshot := r.updateBackgroundAgent(state, func(s *backgroundAgentState) {
		s.Phase = phase
		s.PendingQuestion = ""
		if strings.TrimSpace(result) != "" {
			s.Result = strings.TrimSpace(result)
		}
	})
	return r.deliverBackgroundHandoff(ctx, snapshot, phase, strings.TrimSpace(result), handoff)
}

func (r *Runtime) sendBackgroundIntermediateHandoff(ctx context.Context, snapshot backgroundAgentState, phase, body string, handoff backgroundHandoffRunner) {
	reply := r.deliverBackgroundHandoff(ctx, snapshot, phase, body, handoff)
	if strings.TrimSpace(reply) == "" {
		return
	}
	notifyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_ = r.sendSubagentFollowup(notifyCtx, snapshot.Event, reply)
}

// deliverBackgroundHandoff 尝试通过主会话收尾回合自然回复发起人（并由主会话用 send(files)
// 交付产物）；无模型或收尾失败时自动回退到清晰的兜底文本，保证结果绝不丢失。
func (r *Runtime) deliverBackgroundHandoff(ctx context.Context, snapshot backgroundAgentState, phase, body string, handoff backgroundHandoffRunner) string {
	if handoff != nil {
		handoffCtx, cancel := context.WithTimeout(ctx, backgroundHandoffTimeout)
		// 收尾回合是主会话在为发起人生成回复，这时才显示「正在输入」；中途 send_file
		// 由发送链路自己暂停和点亮，回复交给调用方发送前停掉。
		typing := r.startTypingIndicator(handoffCtx, snapshot.Event, r.effectiveConfigForEvent(snapshot.Event))
		reply, err := handoff(withTypingIndicator(handoffCtx, typing), snapshot, phase, body)
		typing.stop()
		cancel()
		if err == nil && strings.TrimSpace(reply) != "" {
			return strings.TrimSpace(reply)
		}
	}
	return formatBackgroundFallbackReply(snapshot, phase, body)
}

func (r *Runtime) hasBackgroundHandoffModel() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.llmFactory != nil || (r.llmCfgFactory != nil && r.llmStore != nil)
}

// runBackgroundHandoff 是默认的主会话回流执行器：构造 `[task/job id status ↪ #origin]`
// 请求，带着完整人设和交付能力（send 的 files）跑一次主会话收尾。
func (r *Runtime) runBackgroundHandoff(ctx context.Context, state backgroundAgentState, phase, body string) (string, error) {
	if !r.hasBackgroundHandoffModel() {
		return "", errors.New("no llm configured for background handoff")
	}
	return r.runTaskQueryWithSlot(ctx, func(ctx context.Context) (string, error) {
		event := state.Event
		cfg := r.effectiveConfigForEvent(event)
		ctx = context.WithValue(ctx, backgroundAgentRunKey{}, true)
		ctx = withLLMUsageContext(ctx, event)
		ctx = withPromptCacheScope(ctx, "background-handoff:"+uuid.NewString())
		relationship := r.relationshipPolicy(ctx, event)
		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: r.systemPromptWithRelationship(event, nil, false, relationship) + "\n" + backgroundHandoffSystemPrompt(state.effectiveKind(), phase)},
			{Role: llm.RoleUser, Content: renderBackgroundHandoffRequest(state, phase, body)},
		}
		registry, err := r.newReplyAgentRegistry(ctx, cfg, event, relationship, nil)
		if err != nil {
			return "", err
		}
		if registry != nil {
			defer registry.Close()
			stripBackgroundSpawnTools(registry)
		}
		return r.generateReply(withLLMRoutingPurpose(withLLMUsagePurpose(ctx, PurposeScheduledQuery), ""), cfg, event, relationship, messages, registry)
	})
}

func renderBackgroundHandoffRequest(state backgroundAgentState, phase, body string) string {
	kind := state.effectiveKind()
	status := phase
	if status == "completed" {
		status = "done"
	}
	header := fmt.Sprintf("[%s %s %s", kind, state.ID, status)
	if origin := strings.TrimSpace(state.Event.MessageID); origin != "" {
		header += " ↪ #" + origin
	}
	header += "] " + strings.TrimSpace(state.Title)
	var builder strings.Builder
	builder.WriteString(header)
	if strings.TrimSpace(state.Event.SenderName) != "" || strings.TrimSpace(state.Event.UserID) != "" {
		fmt.Fprintf(&builder, "\n发起人：%s", formatPromptIdentity(state.Event.SenderName, state.Event.UserID))
	}
	if strings.TrimSpace(body) != "" {
		builder.WriteString("\n\n")
		builder.WriteString(strings.TrimSpace(body))
	} else if len(state.Notes) > 0 {
		builder.WriteString("\n\n最近进度：\n")
		builder.WriteString(state.Notes[len(state.Notes)-1])
	}
	return builder.String()
}

func backgroundHandoffSystemPrompt(kind, phase string) string {
	switch phase {
	case "need_input":
		return "【后台任务回流·等待补充】你之前派到后台的子任务停下来向发起人确认问题了。用自然口吻转达下面的问题，请对方补充；等对方下一条回复后，再调用 task(operation=\"message\", id=..., text=...) 转交给该任务继续执行。不要在这轮重做任务。"
	case "failed", "exhausted", "cancelled", "blocked", "budget_limited":
		return fmt.Sprintf("【后台%s回流·未完成】你之前派到后台执行的任务已结束（状态：%s）。用自然口吻如实转告发起人目前进展、遇到的问题或未完成原因，不要编造没做成的结果；若工作区里已经生成了可交付文件，用 send 的 files 按路径一并发出。", backgroundKindLabel(kind), phase)
	default:
		return fmt.Sprintf("【后台%s回流·已完成】你之前派到后台执行的任务跑完了，结果在下面。用你平常的人设口吻直接回复发起人，讲清结论和关键产出；如果结果里提到在工作区生成了需要发给对方的文件（如补丁 .patch、代码、报告、图片等），在 send 的 files 里按路径带上文件，同时写简短自然的回复。不要照抄内部任务标签。", backgroundKindLabel(kind))
	}
}

func backgroundKindLabel(kind string) string {
	if kind == backgroundKindJob {
		return "脚本 job"
	}
	return "任务"
}

func formatBackgroundFallbackReply(snapshot backgroundAgentState, phase, result string) string {
	elapsed := formatCodingDuration(time.Since(snapshot.StartedAt))
	label := "后台任务"
	if snapshot.effectiveKind() == backgroundKindJob {
		label = "后台脚本"
	}
	switch phase {
	case "need_input":
		return fmt.Sprintf("❓ %s %s 需要你补充信息才能继续：\n%s", label, snapshot.ID, strings.TrimSpace(result))
	case "exhausted":
		return fmt.Sprintf("⏸ %s %s 停下了，尚未完成（%s，做了 %d 轮）。\n最后进度：%s", label, snapshot.ID, elapsed, snapshot.Round, strings.TrimSpace(result))
	case "blocked":
		return fmt.Sprintf("🚧 %s %s 卡住了，没法再往下做（%s，做了 %d 轮）：\n%s", label, snapshot.ID, elapsed, snapshot.Round, strings.TrimSpace(result))
	case "budget_limited":
		return fmt.Sprintf("⏸ %s %s 用完了 token 预算（%d / %d），尚未完成（%s，做了 %d 轮）。\n最后进度：%s", label, snapshot.ID, snapshot.TokensUsed, snapshot.TokenBudget, elapsed, snapshot.Round, strings.TrimSpace(result))
	case "cancelled":
		text := fmt.Sprintf("⏹ %s %s 已停止（%s）。", label, snapshot.ID, elapsed)
		if snapshot.effectiveKind() == backgroundKindTask {
			text = fmt.Sprintf("⏹ %s %s 已停止（%s，做了 %d 轮）。", label, snapshot.ID, elapsed, len(snapshot.Notes))
		}
		if len(snapshot.Notes) > 0 {
			text += "\n停下前的进度：" + truncateRunes(snapshot.Notes[len(snapshot.Notes)-1], backgroundAgentProgressRunes)
		}
		return text
	case "failed":
		return fmt.Sprintf("⚠️ %s %s 执行失败（%s）：\n%s", label, snapshot.ID, elapsed, strings.TrimSpace(result))
	default:
		if strings.TrimSpace(result) == "" {
			text := fmt.Sprintf("✅ %s %s 已结束（%s），没有给出最终结论。", label, snapshot.ID, elapsed)
			if len(snapshot.Notes) > 0 {
				text += "\n最后一轮：" + truncateRunes(snapshot.Notes[len(snapshot.Notes)-1], backgroundAgentProgressRunes)
			}
			return text
		}
		if snapshot.effectiveKind() == backgroundKindJob {
			return fmt.Sprintf("✅ %s %s 完成（%s）：\n%s", label, snapshot.ID, elapsed, strings.TrimSpace(result))
		}
		return fmt.Sprintf("✅ %s %s 完成（%s，%d 轮）：\n%s", label, snapshot.ID, elapsed, snapshot.Round, strings.TrimSpace(result))
	}
}

func (s *backgroundAgentState) effectiveKind() string {
	if s != nil && s.Kind == backgroundKindJob {
		return backgroundKindJob
	}
	return backgroundKindTask
}

func cloneBackgroundAgentState(state *backgroundAgentState) backgroundAgentState {
	snapshot := *state
	snapshot.Notes = append([]string(nil), state.Notes...)
	snapshot.UserMessages = append([]string(nil), state.UserMessages...)
	snapshot.PendingMessages = append([]string(nil), state.PendingMessages...)
	return snapshot
}

func (r *Runtime) updateBackgroundAgent(state *backgroundAgentState, change func(*backgroundAgentState)) backgroundAgentState {
	r.subagentMu.Lock()
	change(state)
	state.UpdatedAt = time.Now()
	snapshot := cloneBackgroundAgentState(state)
	r.subagentMu.Unlock()
	// 后台任务要扛过重启：每次状态变化都落一份。
	r.persistGoals()
	r.persistBackgroundTaskProgress(snapshot)
	return snapshot
}

func (r *Runtime) pruneBackgroundAgentsLocked(now time.Time) {
	for id, state := range r.backgroundAgents {
		if backgroundAgentFinished(state.Phase) && now.Sub(state.UpdatedAt) > backgroundAgentKeepDone {
			delete(r.backgroundAgents, id)
		}
	}
}

// backgroundAgentsFor 列出本会话的后台 task 与 job，新的在前。
func (r *Runtime) backgroundAgentsFor(event MessageEvent) []backgroundAgentState {
	session := sessionKey(event)
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	r.pruneBackgroundAgentsLocked(time.Now())
	out := make([]backgroundAgentState, 0, len(r.backgroundAgents))
	for _, state := range r.backgroundAgents {
		if state.Session != session {
			continue
		}
		out = append(out, cloneBackgroundAgentState(state))
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].StartedAt.After(out[j-1].StartedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// addBackgroundAgentTokens 把一次模型调用用掉的 token 记到后台任务名下。
func (r *Runtime) addBackgroundAgentTokens(id string, tokens int64) {
	if tokens <= 0 {
		return
	}
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	if live, ok := r.backgroundAgents[id]; ok {
		live.TokensUsed += tokens
	}
}

// backgroundRoundLabel 是「第几轮」：卡了轮数写成 3/6，不卡就只写 3。
func backgroundRoundLabel(round, maxRounds int) string {
	if maxRounds > 0 {
		return fmt.Sprintf("%d/%d", round, maxRounds)
	}
	return fmt.Sprintf("%d", round)
}

func backgroundAgentFinished(phase string) bool {
	switch phase {
	case "completed", "failed", "cancelled", "exhausted", "blocked", "budget_limited":
		return true
	}
	return false
}

// parseBackgroundAgentOutput 认【完成】/【提问】/【进度】开头；都没写时按完成处理：
// 模型直接给了结果却忘了标记，比卡着再跑一轮更常见。
func parseBackgroundAgentOutput(output string) (string, string) {
	text := strings.TrimSpace(output)
	for _, tag := range []string{backgroundAgentDoneTag, backgroundAgentNeedInputTag, backgroundAgentBlockedTag, backgroundAgentProgressTag} {
		if index := strings.Index(text, tag); index >= 0 && index < 8 {
			return tag, strings.TrimSpace(text[index+len(tag):])
		}
	}
	return backgroundAgentDoneTag, text
}

// runBackgroundAgentRound 在干净的轻量子会话上下文里跑一轮后台 task：
// 不堆砌主聊天的闲聊人设，严格按发起人权限裁剪工具，并注入 report 工具支持
// progress / need_input / done。
func (r *Runtime) runBackgroundAgentRound(ctx context.Context, state backgroundAgentState) (string, error) {
	return r.runTaskQueryWithSlot(ctx, func(ctx context.Context) (string, error) {
		event := state.Event
		cfg := r.effectiveConfigForEvent(event)
		roundCtx := context.WithValue(ctx, backgroundAgentRunKey{}, true)
		roundCtx = withLLMTokenTally(roundCtx, func(tokens int64) { r.addBackgroundAgentTokens(state.ID, tokens) })
		roundCtx = context.WithValue(roundCtx, subtaskAgentRawResultKey{}, true)
		roundCtx = withLLMUsageContext(roundCtx, event)
		roundCtx = withPromptCacheScope(roundCtx, "background-task:"+state.ID)
		relationship := r.relationshipPolicy(roundCtx, event)

		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: r.renderBackgroundWorkerSystemPrompt(cfg, event, relationship)},
			{Role: llm.RoleUser, Content: renderBackgroundAgentRequest(state, cfg.Location())},
		}
		registry, err := r.newReplyAgentRegistry(roundCtx, cfg, event, relationship, nil)
		if err != nil {
			return "", err
		}
		if registry != nil {
			defer registry.Close()
			stripBackgroundWorkerTools(registry)
			sink := &backgroundReportSink{
				lastProgressAt:   state.LastProgressAt,
				progressThrottle: backgroundProgressThrottle,
				onProgress: func(note string) {
					r.subagentMu.Lock()
					if live, ok := r.backgroundAgents[state.ID]; ok {
						live.Notes = append(live.Notes, note)
						live.LastProgressAt = time.Now()
						live.UpdatedAt = time.Now()
					}
					r.subagentMu.Unlock()
				},
			}
			registry.Register(newBackgroundReportTool(sink))
		}
		return r.generateReply(withLLMRoutingPurpose(withLLMUsagePurpose(roundCtx, PurposeScheduledQuery), ""), cfg, event, relationship, messages, registry)
	})
}

func (r *Runtime) renderBackgroundWorkerSystemPrompt(cfg BotConfig, event MessageEvent, relationship RelationshipPolicy) string {
	var parts []string
	parts = append(parts, backgroundAgentWorkerPrompt)
	if clock := strings.TrimSpace(r.runtimeClockPrompt(event)); clock != "" {
		parts = append(parts, clock)
	}
	if perm := strings.TrimSpace(relationshipPermissionContextForEvent(event, relationship, cfg)); perm != "" {
		parts = append(parts, perm)
	}
	return strings.Join(parts, "\n\n")
}

const backgroundAgentWorkerPrompt = `【后台任务子会话】你在后台独立执行主会话交办的长任务，没有人在等你即时回话，你也看不到聊天历史——任务目标和补充记录里就是全部背景。
- 你不能直接向群聊或私聊发消息/文件；需要交付的代码、补丁（如 .patch）、图片或文档请保存到工作区，并在结果中写清相对路径，由主会话统一回复和发送。
- 优先使用工具查证、读源码、改代码、跑测试；不要凭记忆猜结论。
- 汇报统一调用 report 工具：
  - report(kind="progress", text="...")：阶段进展较长时汇报当前做了什么、发现什么，汇报后会继续本轮执行。
  - report(kind="need_input", text="...")：遇到必须由发起人拍板的歧义或缺少必要输入时提问；调用后会暂停等待对方回复，再把回答转交给你继续。
  - report(kind="blocked", text="...")：同一个阻塞连续三轮（算上本轮）都没解决、不靠发起人或外部变化就推进不了时，写清卡在哪、试过什么；调用后结束任务。只是难、慢、没把握或还没做完时不要用。
  - report(kind="done", text="...")：任务全部完成时提交最终结果、关键依据与生成的文件路径；调用后立即结束任务。
- 若本轮没用 report 而直接结束，请用【进度】、【提问】、【受阻】或【完成】开头。不要使用人设口吻或 <diana-message/> 等聊天分条标记。`

func renderBackgroundAgentRequest(state backgroundAgentState, location *time.Location) string {
	var builder strings.Builder
	builder.WriteString("【后台任务】\n")
	if strings.TrimSpace(state.Title) != "" {
		fmt.Fprintf(&builder, "标题：%s\n", strings.TrimSpace(state.Title))
	}
	builder.WriteString("目标：")
	builder.WriteString(state.Goal)
	if state.GoalEditedAfterRound > 0 {
		// 照 Codex goal 的 objective_updated：改过的目标取代之前的目标。
		fmt.Fprintf(&builder, "\n（发起人在第 %d 轮后改了目标，上面的新目标取代之前的目标。）", state.GoalEditedAfterRound)
	}
	fmt.Fprintf(&builder, "\n现在：%s；这是第 %s 轮", formatZonedTime(time.Now().In(location), "2006-01-02 15:04"), backgroundRoundLabel(state.Round, state.MaxRounds))
	if state.TokenBudget > 0 {
		fmt.Fprintf(&builder, "；token 已用 %d，预算 %d，还剩 %d", state.TokensUsed, state.TokenBudget, max(state.TokenBudget-state.TokensUsed, 0))
	}
	if state.MaxRounds > 0 && state.Round == state.MaxRounds {
		builder.WriteString("，也是最后一轮，必须调用 report(kind=\"done\") 或用【完成】交出结果")
	}
	builder.WriteString("。")
	if len(state.Notes) > 0 {
		builder.WriteString("\n\n之前各轮的记录：")
		for index, note := range state.Notes {
			fmt.Fprintf(&builder, "\n第 %d 轮：%s", index+1, note)
		}
	}
	if len(state.UserMessages) > 0 {
		builder.WriteString("\n\n发起人中途补充 / 回答：")
		for index, msg := range state.UserMessages {
			fmt.Fprintf(&builder, "\n补充 %d：%s", index+1, msg)
		}
	}
	return builder.String()
}

// errBackgroundSuspended 是后台任务因运行时停止而挂起：不收尾、不回报，任务留在库里，
// 下次启动接着跑。runPluginTask 见到运行时根 ctx 已结束，不会把它记成失败。
var errBackgroundSuspended = errors.New("后台任务随运行时停止而挂起，启动后接着跑")

// suspendBackgroundOnStop 判断任务这次结束是不是运行时停了；是的话标成挂起并返回 true。
// 发起人已经取消的任务照常收尾，不挂起。
func (r *Runtime) suspendBackgroundOnStop(ctx context.Context, state *backgroundAgentState) bool {
	if !pluginTaskRuntimeStopped(ctx) {
		return false
	}
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	if backgroundAgentFinished(state.Phase) {
		return false
	}
	state.suspended = true
	return true
}

// InboundEventSubtaskProgressStore 记下后台任务自己的 token 消耗和逐轮进展。可选接口。
type InboundEventSubtaskProgressStore interface {
	SaveInboundEventSubtaskProgress(ctx context.Context, eventID, taskID string, tokens int64, progress []string) error
}

// persistBackgroundTaskProgress 把后台任务的消耗和进展写到事件页那一行上：task 是各轮
// 记录，job 是脚本里每次工具调用的摘要。
func (r *Runtime) persistBackgroundTaskProgress(snapshot backgroundAgentState) {
	if strings.TrimSpace(snapshot.EventID) == "" || strings.TrimSpace(snapshot.ID) == "" {
		return
	}
	r.mu.RLock()
	store, _ := r.messageStore.(InboundEventSubtaskProgressStore)
	r.mu.RUnlock()
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.SaveInboundEventSubtaskProgress(ctx, snapshot.EventID, snapshot.ID, snapshot.TokensUsed, snapshot.Notes); err != nil {
		log.Printf("diana background task progress persist failed: %v", err)
	}
}
