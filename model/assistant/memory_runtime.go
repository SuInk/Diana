// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/llm"
)

const (
	memoryWorkerCount   = 2
	memoryPollInterval  = 750 * time.Millisecond
	memoryLeaseDuration = 3 * time.Minute
	memoryMaxAttempts   = 8
	// memoryMaxConsecutiveTimeouts 是连续超时几次就放弃。摘要第二次起输入已经缩到
	// 最小（见 memorySummaryEventWindow、memorySummaryPromptExisting），最小输入再
	// 超时两次，基本可以断定不是输入的问题。
	memoryMaxConsecutiveTimeouts = 3
	// 上游整体不可用（网关 503、并发 429）时的重试间隔和不计次的期限。线上见过
	// sub2api 连续 5 小时 503，按原来的指数退避 8 次只撑 47 分钟，这段对话的记忆
	// 就被整批放弃了。一天之内不计次，再往后照常计数，网关一直不恢复也总会放弃。
	memoryOutageRetryDelay = 10 * time.Minute
	memoryOutageRefundAge  = 24 * time.Hour
	memorySummaryMaxEvents = 100
	// memorySummaryMinEvents 是重试缩窗的下限：再往下砍，摘要就只剩零星几句，
	// 不如保留一段能读出来龙去脉的尾巴。
	memorySummaryMinEvents = 20
	// memorySummaryRetryExistingMax 是重试时最多带几条旧摘要，只留时间最近的。
	memorySummaryRetryExistingMax = 12
	// memoryThreadRetentionDays 让冷会话的线程便签自然过期：一周没人说话，
	// 「当前进行到哪」这件事本身就不成立了，不该继续常驻注入。
	memoryThreadRetentionDays = 7
	memorySummaryRollupSize   = 12
	// 卷叠超时后的冷却起点和上限，见 noteMemoryRollupTimeout。
	memoryRollupCooldownBase = 6 * time.Hour
	memoryRollupCooldownMax  = 7 * 24 * time.Hour
	// memoryEventBatchMax 是一次短窗合批最多带几条新消息。
	//
	// 按整个会话合批能同时看清多人接力、当场辟谣与机器人回复反应，一次调用合并产出
	// 长期记忆、好感度、人员画像、AI 账号判定与会话进行状态，摊薄固定前缀开销。
	memoryEventBatchMax = MemoryWindowBatchMax
	// 门控附带已有记忆的检索与上限：相关性召回保住改口复用原 key，重要度兜底收窄
	// 以控制老用户的动态输入体积。
	memoryGateRelevantLimit  = 14
	memoryGateImportantLimit = 10
	memoryGateExistingMax    = 24
	memoryGateRecentMax      = 8
	memoryGateRecentTextCap  = 240
	memoryGateRecentQuoteCap = 160
)

// MemoryEventJobDelay 是短窗任务入队后的静默等待时间：会话安静满这段时间或攒满
// MemoryWindowBatchMax 条消息时，合并成一次后台提取调用。
const MemoryEventJobDelay = 6 * time.Minute

// memoryGateSystemPrompt 是记忆门控的固定前缀。单条和攒批共用同一份，缓存才有
// 可能在两种形状之间互相命中。
//
// 最后一条提交方式拆成锁定的输出格式：门控结果按工具参数解析，这条改坏了候选
// 就全被丢掉，长期记忆悄无声息地停止生长。
const memoryGateSystemPrompt = memoryGateRulesPrompt + memoryGateOutputContract

const memoryGateRulesPrompt = `你是 Diana 的长期记忆门控器。消息原文已经单独、永久保存在事件日志中；你的任务不是复述聊天，而是只提议值得形成派生长期记忆的内容。

必须遵守：
1. 逐句理解语义、指代、引用和最近上下文，不得用关键词、前缀、子串或正则机械判断。
2. 只记录关于当前发言者的稳定事实、持续偏好、长期交互要求，或未来仍有明显价值的重要情景。普通问题、一次性任务、寒暄、玩梗、短暂情绪、媒体占位、链接、机器人回答、未经证实的第三方传闻都不记。当前任务里的格式要求、分析角度、修改意见、验收条件和临时约束即使表达得很明确，也只属于工作记忆；除非语义明确要求今后跨话题默认遵循或长期记住，否则绝不能写成 instruction。
3. 提醒、订阅、待办已有独立任务系统，不要重复写成长期记忆。好感度也由独立关系系统维护。
4. source_type=explicit 只用于当前发言者直接明确陈述；需要结合上下文推断时用 inferred。inferred 必须 confidence>=0.90，拿不准就不输出。
5. 每条记忆必须有稳定且颗粒度足够细的 key，例如 preference.food.spicy、profile.pet.cat、instruction.reply_style。更新、否定或要求忘记已有记忆时必须复用 existing_memories 中的原 key；不要用笼统的 profile、preference、chat 作为 key。
6. action=upsert 表示新增、确认或更新；action=forget 只用于当前发言者明确要求忘记、撤销或纠正已有记忆。forget 时 content 可以为空。
7. kind 只能是 fact、preference、episode、instruction。instruction 只表示跨会话长期有效的交互规则，不表示本次任务要求。episode 只用于重要的一次性经历，默认 retention_days=90；稳定事实和偏好可以为 0 表示不过期。
8. visibility=session 表示只在当前私聊或群可见；visibility=user 只适用于当前发言者明确陈述、非敏感且跨会话确有帮助的稳定事实/偏好。医疗、心理、财务、身份凭证、住址、联系方式、隐私关系等 sensitive=true，且必须 visibility=session。
9. importance 和 confidence 均为 0 到 1。只有 importance>=0.45 的内容才输出；明确要求“记住”的重要内容可提高 importance，但仍要按真实语义组织，不照抄命令。
10. content 必须写成自包含、无歧义的第三人称事实，保留实体；evidence 是不超过 60 字的最小证据片段。最多输出 5 条。content 里不得出现今天、昨天、早上、刚才、这周这类相对时间：按该条消息的 time 换算成具体日期（需要时带时段）再写，例如「2026-09-23 上午吃了布洛芬」。吃药、生病、喝酒、出行这类只在当时成立的状态只能写成带日期的 episode，不能写成 fact。from_bot=true 的是机器人自己说的话，只能用来理解上下文，不能当成任何人的自述。
11. 上下文里给的是 current 还是 current_batch 取决于这一轮攒了几条。给 current_batch 时包含同一会话内一位或多位发言者的连续对话，要把整批按时间顺序结合 recent_messages（含 from_bot=true 的机器人回复）一起理解：跨条指代、多人接力、当场辟谣和改口都要接上，同一件事不要拆成多条记忆；每条候选必须用 source_index 标明出自 current_batch 的第几条（从 0 开始），归属到对应发言者。整批合计最多输出 8 条。
12. 群聊里有人要 Diana 在这个群别再说某个具体的词、口头禅、表情或称呼（例如「别说草了」「少加哈哈哈」），哪怕语气是调侃，也算长期交互要求，不按玩梗跳过：kind=instruction，applies_to=group，importance 不低于 0.6，content 写清是谁要求 Diana 在本群不再说什么。applies_to=group 的要求对全群生效、谁都能撤销，所以只用于「别说什么」；让 Diana 加口头禅、换语气、学某种腔调或句尾符号的不填 applies_to，仍只对本人生效（当场顺口起哄、试玩一两句的角色扮演或口癖调侃直接按玩梗跳过，只有明确要求「以后都这样跟我说」才记 instruction，未写期限时填 retention_days=14）。applies_to=group 说了「今天」「这周」之类的期限按它填 retention_days，没说填 0，系统默认 30 天后失效。群里任何人明确说又可以说了，就对 existing_memories 里 applies_to=group 的那条用原 key 做 forget。
13. 若输入给出 known_profiles，请在 relationships 中同步评估本批对话里相关发言者与机器人的关系变化及长期人员画像（portrait）：普通提问、任务请求、闲聊、讨论计分规则一律 should_update=false、delta=0，不得因聊得多或 @ 机器人就加分；只有明确对机器人表达真诚善意/感谢/信任或恶意/冒犯时才在 -3..3 之间动分（主人同样如实评估）。portrait 只记长期稳定个人情况（字段见系统提示末尾 portrait_fields，known_portrait 已记且未变的不要重复输出；门牌电话证件一律不记）。timezone 栏的 value 必须是 IANA 时区名（如 Asia/Shanghai、Europe/Berlin），不用等对方专门报时区：对方说出所在国家/城市、当地时间、时差，或本轮记下了能唯一确定时区的居住地时一并输出 timezone；已经记了居住地而 known_portrait 里还没有 timezone 时本轮直接补上（填 source=inferred、confidence>=0.90）；跨多个时区的国家（如美国、俄罗斯）没说具体城市不要记。若有进行中的话题变化，顺带在 thread 写出 300 字以内的本会话当前进展便签。`

const memoryGateOutputContract = `
14. 调用 memory_submit 提交候选（memories、relationships、可选 thread、speaker_ai），字段含义以工具参数说明为准；没有记忆候选时 memories 提交空数组。只有在不支持工具调用时，才退回输出合法 JSON 对象 {"memories":[...],"relationships":[...],"thread":"","speaker_ai":{...}}，不要 Markdown 或解释。
15. 不管有没有候选，都对发言者评估机器人/AI 自动发言可能性（单人批填 speaker_ai，多人批也可填在各发言者 relationships[].ai_likelihood）：固定人设台词、报接口错误、客服百科腔、旁人当 bot 使唤等结合判断，看不出来给 0.5 以下。from_bot=true 的是 Diana 自己，不在判断范围内。`

var promptMemoryGateSpec = registerPrompt(PromptSpec{
	Key:      "memory.gate",
	Group:    PromptGroupMemory,
	Title:    "长期记忆门控",
	Usage:    "每攒到一批新消息后在后台运行，判断其中哪些内容值得写成长期记忆。规则里出现的字段名和取值（key、kind、visibility、source_type、source_index 等）是解析依据，改写时保持不变。",
	Default:  memoryGateRulesPrompt,
	Contract: memoryGateOutputContract,
})

// memorySummarySystemPrompt 是会话摘要整合器的系统提示词，同一次调用顺带产出
// thread 便签。提交方式同样锁定，理由同 memoryGateSystemPrompt。
const memorySummarySystemPrompt = memorySummaryRulesPrompt + memorySummaryOutputContract

const memorySummaryRulesPrompt = `你是 Diana 的会话记忆整合器。请把一批较早的原始聊天事件整理为按时间和主题组织的长期会话摘要，原始事件会继续保留。

要求：
1. 理解整段对话后按主题聚合，保留人物、时间、事件、决定、未解决问题和事实变化；删除寒暄、重复和无后续价值的噪声。每行事件前面是它的时间，原文里的今天、昨天、早上、刚才等相对说法必须按那个时间换算成具体日期再写，摘要和 thread 里都不留相对时间。标着「机器人自己」的行是机器人说的话，不能记成用户的自述。
2. 不得按关键词机械摘抄，不得把提问误当事实，不得补充原文没有的信息。
3. existing_summaries 是同会话已有摘要。相同日期和主题必须复用原 key，并生成包含旧摘要与新事件的完整更新版；不同主题建立新 key。
4. 若提供 rollup，必须额外输出且只输出一条 key 精确等于 rollup.target_key 的层级摘要，把 source_summaries 合并为自包含的时间线；保留人物、关键事实、决定、变化和未解决事项，不得遗漏相互矛盾的信息。不要为 source_summaries 输出逐条副本。
5. 普通摘要 key 使用 summary.<YYYY-MM-DD>.<topic>；层级摘要必须使用给定 target_key。topic 简短明确，content 自包含。importance/confidence 为 0 到 1，visibility 固定 session，source_type 固定 summary，sensitive 按内容判断。普通摘要 retention_days=365，month 层级=730，year 层级=3650。
6. 除普通摘要外，必须再输出且只输出一条 key 精确等于 thread_key 的会话线程便签，kind="thread"：写清这个会话「当前进行到哪」——正在聊的事、已经推进到的步骤、已经做出的决定、以及还悬而未决的问题。它是给下一轮对话直接看的状态便签，不是历史流水；严禁把对机器人的口癖、句尾符号（如 ♡）、说话腔调（如文言文）、称呼外号或报到口号写进 thread（这类交互要求归个人或群 instruction 管，写进 thread 会污染全群每轮语气）。
7. 写 thread 时以 current_thread 为基础做增量更新：已经完结、被取代或不再推进的话题，以及混入旧 thread 的口癖/腔调/称呼约定，一律从 thread 里移走，只保留仍然活着的具体事项线索。没有任何进行中的事情时，content 写一句话说明会话处于空闲状态。thread 控制在 300 字以内，retention_days 固定 7。
8. 最多输出 6 条摘要（thread 不计入）；完全没有长期价值且没有 rollup 时摘要可以为空，但 thread 仍要输出。`

const memorySummaryOutputContract = `
9. 调用 memory_submit 提交摘要和 thread 便签，字段含义以工具参数说明为准。只有在不支持工具调用时，才退回输出合法 JSON {"memories":[...]}。`

var promptMemorySummarySpec = registerPrompt(PromptSpec{
	Key:      "memory.session_summary",
	Group:    PromptGroupMemory,
	Title:    "会话摘要与进行状态",
	Usage:    "较早的聊天攒够一批后在后台运行，把它们整理成按日期和主题的长期摘要，并更新一条「会话进行到哪」的便签。key 的命名规则（summary.日期.主题、rollup.target_key、thread_key）是写库依据，改写时保持不变。",
	Default:  memorySummaryRulesPrompt,
	Contract: memorySummaryOutputContract,
})

var memoryProfileGroups = []string{"memory", "memories", "recall"}

type memoryGatePayload struct {
	Current          *memoryGateEvent         `json:"current,omitempty"`
	CurrentBatch     []memoryGateEvent        `json:"current_batch,omitempty"`
	RecentMessages   []memoryGateEvent        `json:"recent_messages,omitempty"`
	ExistingMemories []memoryGateMemory       `json:"existing_memories,omitempty"`
	KnownProfiles    []memoryGateKnownProfile `json:"known_profiles,omitempty"`
	CurrentThread    string                   `json:"current_thread,omitempty"`
}

type memoryGateKnownProfile struct {
	UserID        string                      `json:"user_id"`
	Sender        string                      `json:"sender,omitempty"`
	CurrentScore  int                         `json:"current_score"`
	MessageCount  int                         `json:"message_count"`
	KnownPortrait []relationshipKnownPortrait `json:"known_portrait,omitempty"`
}

type memoryGateEvent struct {
	Time      string `json:"time,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Text      string `json:"text,omitempty"`
	Quoted    string `json:"quoted,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	// FromBot 标出机器人自己发的话。私聊里出站消息的 user_id 记的是对方，不标的话
	// 门控会把「你早上吃了布洛芬」这种机器人的话当成用户自述。
	FromBot bool `json:"from_bot,omitempty"`
}

type memoryGateMemory struct {
	SubjectUserID string           `json:"subject_user_id,omitempty"`
	Key           string           `json:"key"`
	Kind          MemoryKind       `json:"kind"`
	Topic         string           `json:"topic"`
	Entity        string           `json:"entity,omitempty"`
	Content       string           `json:"content"`
	Confidence    float64          `json:"confidence,omitempty"`
	Importance    float64          `json:"importance,omitempty"`
	Visibility    MemoryVisibility `json:"visibility,omitempty"`
	Version       int              `json:"version,omitempty"`
	AppliesTo     MemoryAudience   `json:"applies_to,omitempty"`
}

type memorySummaryRollup struct {
	Level     string                 `json:"level"`
	TargetKey string                 `json:"target_key"`
	Sources   []memoryGateMemory     `json:"source_summaries"`
	Items     []StructuredMemoryItem `json:"-"`
}

func (r *Runtime) runMemoryCoordinator(ctx context.Context, leaseOwner string, releaseStale bool, done chan struct{}) {
	defer close(done)
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return
	}
	if releaseStale {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := store.ReleaseMemoryJobLeases(releaseCtx, ""); err != nil {
			log.Printf("diana memory stale lease recovery failed: %v", err)
		}
		cancel()
	}

	var workers sync.WaitGroup
	for index := 0; index < memoryWorkerCount; index++ {
		workers.Add(1)
		go func() {
			defer recoverGoroutinePanic("memory_runtime.go:90")
			defer workers.Done()
			r.runMemoryWorker(ctx, leaseOwner, store)
		}()
	}
	workers.Add(1)
	go func() {
		defer recoverGoroutinePanic("memory_runtime.dreamPatrol")
		defer workers.Done()
		patrolTicker := time.NewTicker(dreamPatrolInterval)
		defer patrolTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-patrolTicker.C:
				r.runDreamPatrolOnce(ctx, store, time.Now())
			}
		}
	}()
	<-ctx.Done()
	workers.Wait()
	releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := store.ReleaseMemoryJobLeases(releaseCtx, leaseOwner); err != nil {
		log.Printf("diana memory lease release failed: %v", err)
	}
	cancel()
}

func (r *Runtime) runMemoryWorker(ctx context.Context, leaseOwner string, store StructuredMemoryStore) {
	ticker := time.NewTicker(memoryPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-r.memoryWake:
		}
		for ctx.Err() == nil {
			claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			jobs, err := claimMemoryJobs(claimCtx, store, leaseOwner, time.Now().Add(memoryLeaseDuration))
			cancel()
			if err != nil {
				log.Printf("diana memory job claim failed: %v", err)
				break
			}
			if len(jobs) == 0 {
				break
			}
			live := make([]MemoryJob, 0, len(jobs))
			for _, job := range jobs {
				if reason, abandon := memoryJobAbandonReason(job); abandon {
					log.Printf("diana memory job abandoned after %d attempts (%d consecutive timeouts): id=%s last_error=%s", job.Attempts-1, job.ConsecutiveTimeouts, job.ID, job.LastError)
					// 放弃时把最后一次报错带进日志详情：任务行里虽然也留着 last_error，
					// 界面上只看得到这条日志。
					var lastErr error
					if text := strings.TrimSpace(job.LastError); text != "" {
						lastErr = errors.New(text)
					}
					r.recordBackgroundFailure("memory_job_abandoned", memoryJobKindLabel(job.Payload.Kind)+reason+"，这段对话不会再提取记忆",
						"memory_job_abandoned|"+job.Payload.Session, lastErr,
						map[string]any{"job_id": job.ID, "kind": string(job.Payload.Kind), "session": job.Payload.Session, "attempts": job.Attempts - 1, "timeouts": job.ConsecutiveTimeouts})
					commitCtx, commitCancel := context.WithTimeout(context.Background(), 5*time.Second)
					if err := store.CompleteMemoryJob(commitCtx, job.ID, leaseOwner); err != nil {
						log.Printf("diana memory job state update failed: %v", err)
					}
					commitCancel()
					continue
				}
				live = append(live, job)
			}
			if len(live) == 0 {
				continue
			}
			err = r.processMemoryJobs(ctx, store, live)
			if err != nil && ctx.Err() == nil {
				r.recordBackgroundFailure("memory_job_failed", "长期记忆提取失败，稍后自动重试", "", err,
					map[string]any{"jobs": len(live), "kind": string(live[0].Payload.Kind), "attempts": live[0].Attempts})
			}

			for _, job := range live {
				commitCtx, commitCancel := context.WithTimeout(context.Background(), 5*time.Second)
				var stateErr error
				if err == nil {
					stateErr = store.CompleteMemoryJob(commitCtx, job.ID, leaseOwner)
				} else {
					stateErr = retryMemoryJob(commitCtx, store, job, leaseOwner, err)
				}
				commitCancel()
				if stateErr != nil {
					log.Printf("diana memory job state update failed: %v", stateErr)
				}
			}
		}
	}
}

// memoryJobKindLabel 是日志里给人看的任务名。
func memoryJobKindLabel(kind MemoryJobKind) string {
	switch kind {
	case MemoryJobDream:
		return "做梦记忆巩固"
	case MemoryJobSummary:
		return "会话摘要"
	case MemoryJobEvent:
		return "短窗记忆合批"
	default:
		return "记忆任务"
	}
}

// memorySummaryEventWindow 决定这一次摘要带多少条事件：首次最多 100 条，之后每
// 重试一次砍半，最少 20 条，只保留最新的一段。
//
// 重试原样重发同一份输入，超时就是确定性的，8 次全部失败后整段对话一条摘要都
// 留不下；丢掉较早的一部分换一次能跑完的调用，损失远小于整批放弃。
func memorySummaryEventWindow(events []MessageEvent, attempts int) []MessageEvent {
	limit := min(len(events), memorySummaryMaxEvents)
	for attempt := 1; attempt < attempts && limit > memorySummaryMinEvents; attempt++ {
		limit /= 2
	}
	limit = min(len(events), max(limit, memorySummaryMinEvents))
	return events[len(events)-limit:]
}

// memorySummaryPromptExisting 挑出放进 existing_summaries 的旧摘要。
//
// 卷叠的源摘要已经整份放在 rollup.source_summaries 里，再在这里出现一遍只是
// 让同样的内容付两次费，所以先去掉。重试时再只留时间最近的几条：新事件要复用
// 的是同日期、同主题的 key，它们几乎总落在最近的摘要里；按重要度排的其余旧摘
// 要不影响这一次写什么，却是重试输入里缩不下来的大头。
func memorySummaryPromptExisting(existing []StructuredMemoryItem, rollup *memorySummaryRollup, attempts int) []StructuredMemoryItem {
	kept := existing
	if rollup != nil && len(rollup.Items) > 0 {
		rolled := make(map[string]bool, len(rollup.Items))
		for _, item := range rollup.Items {
			rolled[item.Key] = true
		}
		kept = make([]StructuredMemoryItem, 0, len(existing))
		for _, item := range existing {
			if !rolled[item.Key] {
				kept = append(kept, item)
			}
		}
	}
	if attempts <= 1 || len(kept) <= memorySummaryRetryExistingMax {
		return kept
	}
	recent := append([]StructuredMemoryItem(nil), kept...)
	sort.SliceStable(recent, func(left, right int) bool {
		return memorySummaryItemTime(recent[left]).After(memorySummaryItemTime(recent[right]))
	})
	return recent[:memorySummaryRetryExistingMax]
}

func memoryJobAttemptsExhausted(attempts int) bool {
	return attempts > memoryMaxAttempts
}

// memoryJobAbandonReason 判断领到的任务还值不值得跑，不值得时给出日志里的原因。
//
// 连续超时单独设限：输入已经缩到最小还接连超时，说明是模型或网关本身慢，再试
// 满 8 次只是每次白烧 150 秒的 token。503、限流这类上游故障走 DeferMemoryJob，
// 不计入连续超时。
func memoryJobAbandonReason(job MemoryJob) (string, bool) {
	if job.ConsecutiveTimeouts >= memoryMaxConsecutiveTimeouts {
		return fmt.Sprintf("连续 %d 次超时，已放弃", job.ConsecutiveTimeouts), true
	}
	if memoryJobAttemptsExhausted(job.Attempts) {
		return "连续失败，重试次数用完已放弃", true
	}
	return "", false
}

// retryMemoryJob 把失败的任务放回队列。上游整体不可用时走不计次的延后，其余
// 失败（包括超时）照常计数：摘要的缩窗靠的就是次数，超时不能退还。
//
// 超时另外累加连续超时次数。这一次就要到上限时不再等退避，马上放回队列，让下
// 一轮领取直接按放弃处理——放弃只在领取时判断一处，日志和收尾都走同一条路。
func retryMemoryJob(ctx context.Context, store StructuredMemoryStore, job MemoryJob, leaseOwner string, err error) error {
	if deferrer, ok := store.(MemoryJobDeferrer); ok && deferrer != nil && isLLMUpstreamOutage(err) {
		now := time.Now()
		return deferrer.DeferMemoryJob(ctx, job.ID, leaseOwner, now.Add(memoryOutageRetryDelay), err.Error(), now.Add(-memoryOutageRefundAge))
	}
	availableAt := time.Now().Add(memoryRetryDelay(job.Attempts))
	if retrier, ok := store.(MemoryJobTimeoutRetrier); ok && retrier != nil && isTimeoutError(err) {
		if job.ConsecutiveTimeouts+1 >= memoryMaxConsecutiveTimeouts {
			availableAt = time.Now()
		}
		return retrier.RetryTimedOutMemoryJob(ctx, job.ID, leaseOwner, availableAt, err.Error())
	}
	return store.RetryMemoryJob(ctx, job.ID, leaseOwner, availableAt, err.Error())
}

func memoryRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 7 {
		attempt = 7
	}
	return time.Duration(1<<(attempt-1)) * 15 * time.Second
}

// claimMemoryJobs 优先走批量领取；存储没实现那个可选接口时退回单条。
func claimMemoryJobs(ctx context.Context, store StructuredMemoryStore, leaseOwner string, leaseUntil time.Time) ([]MemoryJob, error) {
	if batcher, ok := store.(MemoryJobBatchClaimer); ok && batcher != nil {
		return batcher.ClaimMemoryJobBatch(ctx, leaseOwner, leaseUntil, memoryEventBatchMax)
	}
	job, ok, err := store.ClaimNextMemoryJob(ctx, leaseOwner, leaseUntil)
	if err != nil || !ok {
		return nil, err
	}
	return []MemoryJob{job}, nil
}

func (r *Runtime) processMemoryJobs(ctx context.Context, store StructuredMemoryStore, jobs []MemoryJob) error {
	if len(jobs) == 0 {
		return nil
	}
	if len(jobs) > 1 {
		// 批量领取只会把同会话同发言者的事件任务凑在一起，摘要任务永远单独来。
		payloads := make([]MemoryJobPayload, 0, len(jobs))
		for _, job := range jobs {
			if job.Payload.Kind != MemoryJobEvent {
				return fmt.Errorf("unsupported memory job kind %q in batch", job.Payload.Kind)
			}
			payloads = append(payloads, job.Payload)
		}
		return r.processEventMemoryJobs(ctx, store, payloads)
	}
	job := jobs[0]
	switch job.Payload.Kind {
	case MemoryJobEvent:
		return r.processEventMemoryJobs(ctx, store, []MemoryJobPayload{job.Payload})
	case MemoryJobDream:
		return r.processDreamMemoryJob(ctx, store, job)
	case MemoryJobSummary:
		return r.processSummaryMemoryJob(ctx, store, job)
	default:
		return fmt.Errorf("unsupported memory job kind %q", job.Payload.Kind)
	}
}

func (r *Runtime) processEventMemoryJobs(ctx context.Context, store StructuredMemoryStore, payloads []MemoryJobPayload) error {
	// 一次批量领取可能跨越机器人 profile。模型上下文只能绑定一个 profile，
	// 把它们混在同一个 prompt 里会让最后一条消息的配置覆盖整批任务。
	// 先按事件归属拆批，保证每次模型调用只服务一个机器人。
	if batches := memoryPayloadsByProfile(payloads); len(batches) > 1 {
		for _, batch := range batches {
			if err := r.processEventMemoryJobs(ctx, store, batch); err != nil {
				return err
			}
		}
		return nil
	}
	startedAt := time.Now()
	ctx = withLLMUsagePurpose(ctx, PurposeMemoryExtract)
	type gateSource struct {
		payload MemoryJobPayload
		event   MessageEvent
		text    string
	}
	sources := make([]gateSource, 0, len(payloads))
	for _, payload := range payloads {
		event := payload.Event
		if r.profileDisabled(event.ProfileID) || r.groupDormant(event) || event.SenderIsBot {
			continue
		}
		cfg := r.effectiveConfigForEvent(event)
		if isBot := r.otherBotFilter(event, cfg); isBot != nil && isBot(event) {
			continue
		}
		text := memoryEventText(event)
		if !memoryEventEligible(cfg, event, text) {
			continue
		}
		sources = append(sources, gateSource{payload: payload, event: event, text: text})
	}
	if len(sources) == 0 {
		return nil
	}

	last := sources[len(sources)-1]
	session := strings.TrimSpace(last.payload.Session)
	if session == "" {
		session = sessionKey(last.event)
	}
	ctx = withLLMUsageContext(ctx, last.event)
	gateCfg := r.effectiveConfigForEvent(last.event)
	now := time.Now()

	var (
		speakerOrder []string
		speakerNames = map[string]string{}
		speakerLast  = map[string]int{}
		winStart     time.Time
		winEnd       time.Time
		searchParts  = make([]string, 0, len(sources))
	)
	for index, source := range sources {
		searchParts = append(searchParts, source.text)
		uid := strings.TrimSpace(source.event.UserID)
		if uid != "" {
			if _, ok := speakerNames[uid]; !ok {
				speakerOrder = append(speakerOrder, uid)
			}
			speakerNames[uid] = strings.TrimSpace(source.event.SenderNameOrID())
			speakerLast[uid] = index
		}
		at := memoryEventTime(source.event).UTC()
		if winStart.IsZero() || at.Before(winStart) {
			winStart = at
		}
		if winEnd.IsZero() || at.After(winEnd) {
			winEnd = at
		}
	}
	searchText := strings.Join(searchParts, "\n")
	terms := structuredMemorySearchTerms(searchText, 32)
	participants := make([]MemoryLedgerParticipant, 0, len(speakerOrder))
	for _, uid := range speakerOrder {
		participants = append(participants, MemoryLedgerParticipant{UserID: uid, SenderName: speakerNames[uid]})
	}

	var existing []StructuredMemoryItem
	existingByComposite := map[string]StructuredMemoryItem{}
	for _, uid := range speakerOrder {
		relevant, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
			SubjectUserID: uid,
			Session:       session,
			GroupID:       last.event.GroupID,
			SearchTerms:   terms,
			Now:           now,
			MaxCandidates: max(6, memoryGateRelevantLimit/max(1, len(speakerOrder))),
			ExcludeKinds:  []MemoryKind{MemoryKindThread},
		})
		if err != nil {
			return fmt.Errorf("load relevant memories: %w", err)
		}
		important, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
			SubjectUserID: uid,
			Session:       session,
			GroupID:       last.event.GroupID,
			Now:           now,
			MaxCandidates: max(4, memoryGateImportantLimit/max(1, len(speakerOrder))),
			ExcludeKinds:  []MemoryKind{MemoryKindThread},
		})
		if err != nil {
			return fmt.Errorf("load existing memories: %w", err)
		}
		existing = mergeStructuredMemories(existing, mergeStructuredMemories(relevant, important, memoryGateExistingMax), memoryGateExistingMax)
	}
	if last.event.Kind == EventKindGroup {
		rules, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
			Session: session, CurrentSessionOnly: true, GroupRulesOnly: true,
			Now: now, MaxCandidates: groupRuleMaxItems,
		})
		if err != nil {
			return fmt.Errorf("load group rules: %w", err)
		}
		existing = mergeStructuredMemories(rules, existing, memoryGateExistingMax)
	}
	for _, item := range existing {
		existingByComposite[strings.TrimSpace(item.SubjectUserID)+"\x00"+normalizeLedgerKeyHint(item.Key)] = item
	}

	singleSubject := ""
	if len(speakerOrder) == 1 {
		singleSubject = speakerOrder[0]
	}
	current := memoryGateEventFromMessage(last.event, last.text)
	gatePayload := memoryGatePayload{
		Current:          &current,
		RecentMessages:   r.memoryGateRecentEvents(last.event),
		ExistingMemories: memoryGateExistingMemoriesWithLimit(existing, singleSubject, memoryGateExistingMax),
	}
	if len(sources) > 1 {
		gatePayload.Current = nil
		batch := make([]memoryGateEvent, 0, len(sources))
		for _, source := range sources {
			batch = append(batch, memoryGateEventFromMessage(source.event, source.text))
		}
		gatePayload.CurrentBatch = batch
		gatePayload.RecentMessages = memoryGateEventsExcluding(gatePayload.RecentMessages, batch)
	}

	// 附带发言者关系分数与已知画像，让同一次短窗调用合并评估好感度与人员画像。
	beforeProfiles := map[string]UserMemoryProfile{}
	r.mu.RLock()
	hasUserMemory := r.userMemory != nil
	r.mu.RUnlock()
	if hasUserMemory {
		knownProfiles := make([]memoryGateKnownProfile, 0, len(speakerOrder))
		for _, uid := range speakerOrder {
			ev := sources[speakerLast[uid]].event
			prof, _ := r.loadUserMemoryProfile(ctx, ev)
			beforeProfiles[uid] = prof
			knownProfiles = append(knownProfiles, memoryGateKnownProfile{
				UserID:        uid,
				Sender:        speakerNames[uid],
				CurrentScore:  prof.Favorability,
				MessageCount:  prof.MessageCount,
				KnownPortrait: knownPortraitForEvaluation(prof.Portrait),
			})
		}
		gatePayload.KnownProfiles = knownProfiles
	}

	threadKey := ThreadMemoryKey(session)
	if threads, tErr := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session: session, Now: now, MaxCandidates: 4, Kinds: []MemoryKind{MemoryKindThread}, CurrentSessionOnly: true,
	}); tErr == nil {
		for _, item := range threads {
			if content := strings.TrimSpace(item.Content); content != "" {
				gatePayload.CurrentThread = content
				break
			}
		}
	}

	payloadJSON, err := json.Marshal(gatePayload)
	if err != nil {
		return err
	}
	instruction := "请对当前消息执行短窗记忆与关系提取。上下文 JSON：\n"
	if len(sources) > 1 {
		instruction = "请对 current_batch 里的整段对话执行短窗记忆与关系合批提取，每条候选用 source_index 标明出自第几条（从 0 开始）。上下文 JSON：\n"
	}
	slang := slangLearningActive(gateCfg, last.event)
	systemPrompt := gateCfg.prompt(promptMemoryGateSpec)
	if portraitFieldsBlock := relationshipEvaluationPortraitFieldsPrompt(); portraitFieldsBlock != "" {
		systemPrompt += "\n\n" + portraitFieldsBlock
	}
	if slang {
		systemPrompt += slangGateRule
		systemPrompt += notebookLearningRule
	}
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: systemPrompt},
		{Role: llm.RoleUser, Content: instruction + string(payloadJSON)},
	}

	chatKind := MemoryLedgerChatPrivate
	if last.event.Kind == EventKindGroup || strings.TrimSpace(last.event.GroupID) != "" {
		chatKind = MemoryLedgerChatGroup
	}
	triggerReason := "会话静默合批"
	if len(sources) >= MemoryWindowBatchMax {
		triggerReason = fmt.Sprintf("满 %d 条短窗合批", MemoryWindowBatchMax)
	}

	recordFailedRelationships := func(model string, failErr error) {
		if !hasUserMemory || failErr == nil {
			return
		}
		for _, uid := range speakerOrder {
			srcIdx, ok := speakerLast[uid]
			if !ok {
				continue
			}
			ev := sources[srcIdx].event
			ev.UserID = uid
			before := beforeProfiles[uid]
			r.recordRelationshipEvaluationOutcome(ev, sources[srcIdx].text, relationshipEvaluationResult{
				profile: before,
				model:   model,
				err:     failErr,
			}, before, RelationshipEvaluationFailed, nil)
		}
	}

	llmOut, err := r.runLLMMemoryProviderWithUsage(ctx, func(client LLMProvider) (memoryLLMOutput, error) {
		return generateMemoryToolEnvelope(ctx, client, messages, memoryGateSubmitToolFor(slang))
	})
	if err != nil {
		recordFailedRelationships("", err)
		r.recordMemoryLedger(ctx, MemoryLedgerRecord{
			BotProfileID:  strings.TrimSpace(last.event.ProfileID),
			Session:       session,
			ChatKind:      chatKind,
			GroupID:       strings.TrimSpace(last.event.GroupID),
			Stage:         MemoryLedgerStageWindow,
			Status:        MemoryLedgerStatusFailed,
			TriggerReason: triggerReason,
			MessageCount:  len(sources),
			WindowStart:   winStart,
			WindowEnd:     winEnd,
			Participants:  participants,
			DurationMS:    time.Since(startedAt).Milliseconds(),
			Error:         truncateRunes(err.Error(), 400),
			CreatedAt:     time.Now(),
		})
		return fmt.Errorf("memory gate llm: %w", err)
	}
	parsed, err := parseMemoryGateEnvelope(llmOut.Raw)
	if err != nil {
		recordFailedRelationships(llmOut.Model, err)
		r.recordMemoryLedger(ctx, MemoryLedgerRecord{
			BotProfileID:      strings.TrimSpace(last.event.ProfileID),
			Session:           session,
			ChatKind:          chatKind,
			GroupID:           strings.TrimSpace(last.event.GroupID),
			Stage:             MemoryLedgerStageWindow,
			Status:            MemoryLedgerStatusFailed,
			TriggerReason:     triggerReason,
			MessageCount:      len(sources),
			WindowStart:       winStart,
			WindowEnd:         winEnd,
			Participants:      participants,
			Model:             llmOut.Model,
			InputTokens:       llmOut.Usage.InputTokens,
			CachedInputTokens: llmOut.Usage.CachedInputTokens,
			OutputTokens:      llmOut.Usage.OutputTokens,
			TotalTokens:       llmOut.Usage.TotalTokens,
			DurationMS:        time.Since(startedAt).Milliseconds(),
			Error:             truncateRunes(err.Error(), 400),
			CreatedAt:         time.Now(),
		})
		return err
	}

	if slang {
		confirmed := r.learnNotebookDefinitions(ctx, last.event, gatePayload, llmOut.Raw, parsed.SpeakerAI)
		events := make([]MessageEvent, len(sources))
		texts := make([]string, len(sources))
		for index, source := range sources {
			events[index], texts[index] = source.event, source.text
		}
		terms := parseSlangGateTerms(llmOut.Raw)
		filtered := terms[:0]
		for _, term := range terms {
			if !confirmed[NormalizeNotebookTitle(term.Term)] {
				filtered = append(filtered, term)
			}
		}
		r.observeSlangTerms(ctx, events, texts, filtered)
	}

	observedAISpeakers := map[string]bool{}
	var portraitChanges []MemoryLedgerPortraitChange
	var favChanges []MemoryLedgerFavorabilityChange
	totalMoodDelta := 0

	for _, rel := range parsed.Relationships {
		uid := strings.TrimSpace(rel.UserID)
		srcIdx := len(sources) - 1
		if rel.SourceIndex != nil && *rel.SourceIndex >= 0 && *rel.SourceIndex < len(sources) {
			srcIdx = *rel.SourceIndex
		} else if idx, ok := speakerLast[uid]; ok {
			srcIdx = idx
		}
		if uid == "" {
			uid = strings.TrimSpace(sources[srcIdx].event.UserID)
		}
		if uid == "" {
			continue
		}
		speakerEvent := sources[srcIdx].event
		speakerEvent.UserID = uid
		if name := speakerNames[uid]; name != "" && strings.TrimSpace(speakerEvent.SenderName) == "" {
			speakerEvent.SenderName = name
		}
		speakerText := sources[srcIdx].text

		if rel.AILikelihood != nil {
			observedAISpeakers[uid] = true
			r.observeSpeakerAI(ctx, speakerEvent, &memorySpeakerAI{
				Likelihood: *rel.AILikelihood,
				Reason:     strings.TrimSpace(rel.AIReason),
			})
		}

		if !hasUserMemory {
			continue
		}
		decision := relationshipEvaluationDecision{
			ShouldUpdate: rel.ShouldUpdate,
			Delta:        max(-3, min(3, rel.Delta)),
			Confidence:   rel.Confidence,
			Reason:       strings.TrimSpace(rel.Reason),
			Portrait:     rel.Portrait,
		}
		if !decision.ShouldUpdate {
			decision.Delta = 0
		}
		delta := decision.effectiveDelta()
		totalMoodDelta += delta
		traits := decision.portraitTraits(now)
		before, hadBefore := beforeProfiles[uid]
		if !hadBefore {
			before, _ = r.loadUserMemoryProfile(ctx, speakerEvent)
		}
		after, stored := before, true
		if delta != 0 || len(traits) > 0 {
			after, stored = r.applyEvaluatedRelationshipUpdate(speakerEvent, delta, decision.Reason, traits)
			if stored {
				after = r.mergeUserMemoryProfileWithLinks(ctx, speakerEvent, after)
			}
		}
		evalResult := relationshipEvaluationResult{
			decision:  decision,
			profile:   before,
			model:     llmOut.Model,
			evaluated: true,
		}
		if stored {
			status := relationshipEvaluationStatus(decision, before, after)
			r.recordRelationshipEvaluation(ctx, speakerEvent, before, after, decision, status, traits)
			r.recordRelationshipEvaluationOutcome(speakerEvent, speakerText, evalResult, after, status, traits)
			appliedDelta := after.Favorability - before.Favorability
			if appliedDelta != 0 {
				favChanges = append(favChanges, MemoryLedgerFavorabilityChange{
					UserID:      uid,
					SenderName:  speakerNames[uid],
					BeforeScore: before.Favorability,
					AfterScore:  after.Favorability,
					Delta:       appliedDelta,
					Reason:      decision.Reason,
				})
			}
			for _, tr := range traits {
				portraitChanges = append(portraitChanges, MemoryLedgerPortraitChange{
					UserID: uid, SenderName: speakerNames[uid],
					Field: string(tr.Field), Label: tr.Label, Value: tr.Value, Source: tr.Source,
				})
			}
		} else {
			evalResult.err = errRelationshipEvaluationStore
			r.recordRelationshipEvaluationOutcome(speakerEvent, speakerText, evalResult, before, RelationshipEvaluationFailed, nil)
		}
	}
	if totalMoodDelta != 0 {
		r.bumpMood(last.event.ProfileID, totalMoodDelta, now)
	}
	if memorySourcesSingleSpeaker(sources, func(source gateSource) string { return source.event.UserID }) && !observedAISpeakers[strings.TrimSpace(last.event.UserID)] {
		r.observeSpeakerAI(ctx, last.event, parsed.SpeakerAI)
	}

	var memChanges []MemoryLedgerMemoryChange
	if len(parsed.Memories) > 0 {
		grouped := make([][]MemoryCandidate, len(sources))
		for _, candidate := range parsed.Memories {
			index := len(sources) - 1
			if candidate.SourceIndex != nil && *candidate.SourceIndex >= 0 && *candidate.SourceIndex < len(sources) {
				index = *candidate.SourceIndex
			}
			grouped[index] = append(grouped[index], candidate)
		}
		for index, source := range sources {
			if len(grouped[index]) == 0 {
				continue
			}
			subjectID := strings.TrimSpace(source.event.UserID)
			subjectName := strings.TrimSpace(source.event.SenderNameOrID())
			written, err := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
				SubjectUserID:   subjectID,
				SubjectName:     subjectName,
				Session:         session,
				EventKind:       source.event.Kind,
				GroupID:         source.event.GroupID,
				SourceMessageID: source.event.MessageID,
				SourceEventTime: memoryEventTime(source.event),
				Candidates:      grouped[index],
			})
			if err != nil {
				return fmt.Errorf("apply memory candidates: %w", err)
			}
			var forgottenNeedles []string
			for _, item := range written {
				if item.Status != MemoryStatusForgotten {
					continue
				}
				if content := strings.TrimSpace(item.Content); content != "" {
					forgottenNeedles = append(forgottenNeedles, content)
				}
				if item.ID != "" {
					forgottenNeedles = append(forgottenNeedles, "[memory_id="+item.ID+"]")
				}
			}
			if len(forgottenNeedles) > 0 {
				r.appendContexts.invalidateForForgottenMemories(appendContextKey(source.event), forgottenNeedles...)
			}
			for _, candidate := range grouped[index] {
				targetSubject := subjectID
				targetName := subjectName
				if candidate.AppliesTo == MemoryAudienceGroup {
					targetSubject, targetName = "", ""
				}
				prev, hadPrev := existingByComposite[targetSubject+"\x00"+normalizeLedgerKeyHint(candidate.Key)]
				action := "added"
				if candidate.Action == MemoryActionForget {
					action = "forgotten"
				} else if hadPrev {
					action = "updated"
				}
				memChanges = append(memChanges, MemoryLedgerMemoryChange{
					Action:          action,
					Key:             candidate.Key,
					Kind:            string(candidate.Kind),
					SubjectUserID:   targetSubject,
					SubjectName:     targetName,
					Entity:          candidate.Entity,
					Topic:           candidate.Topic,
					Content:         candidate.Content,
					PreviousContent: prev.Content,
				})
			}
		}
	}

	if threadText := strings.TrimSpace(parsed.Thread); threadText != "" && threadText != gatePayload.CurrentThread {
		_, tErr := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
			Session:         session,
			EventKind:       last.event.Kind,
			GroupID:         last.event.GroupID,
			SourceMessageID: "thread:" + last.event.MessageID,
			SourceEventTime: memoryEventTime(last.event),
			Candidates: []MemoryCandidate{{
				Action:        MemoryActionUpsert,
				Key:           threadKey,
				Kind:          MemoryKindThread,
				Topic:         "进行状态",
				Content:       truncateRunes(threadText, 300),
				SourceType:    MemorySourceSummary,
				Confidence:    0.95,
				Importance:    0.7,
				Visibility:    MemoryVisibilitySession,
				RetentionDays: memoryThreadRetentionDays,
			}},
		})
		if tErr == nil {
			memChanges = append(memChanges, MemoryLedgerMemoryChange{
				Action:          "thread",
				Key:             threadKey,
				Kind:            string(MemoryKindThread),
				Topic:           "会话进行状态",
				Content:         truncateRunes(threadText, 240),
				PreviousContent: truncateRunes(gatePayload.CurrentThread, 240),
			})
		}
	}

	status := MemoryLedgerStatusNoop
	if len(memChanges) > 0 || len(portraitChanges) > 0 || len(favChanges) > 0 {
		status = MemoryLedgerStatusApplied
	}
	r.recordMemoryLedger(ctx, MemoryLedgerRecord{
		BotProfileID:        strings.TrimSpace(last.event.ProfileID),
		Session:             session,
		ChatKind:            chatKind,
		GroupID:             strings.TrimSpace(last.event.GroupID),
		Stage:               MemoryLedgerStageWindow,
		Status:              status,
		TriggerReason:       triggerReason,
		MessageCount:        len(sources),
		WindowStart:         winStart,
		WindowEnd:           winEnd,
		Participants:        participants,
		MemoryChanges:       memChanges,
		PortraitChanges:     portraitChanges,
		FavorabilityChanges: favChanges,
		MoodDelta:           totalMoodDelta,
		Model:               llmOut.Model,
		InputTokens:         llmOut.Usage.InputTokens,
		CachedInputTokens:   llmOut.Usage.CachedInputTokens,
		OutputTokens:        llmOut.Usage.OutputTokens,
		TotalTokens:         llmOut.Usage.TotalTokens,
		DurationMS:          time.Since(startedAt).Milliseconds(),
		SummaryNote:         buildWindowLedgerNote(len(sources), memChanges, portraitChanges, favChanges),
		CreatedAt:           now,
	})
	return nil
}

func buildWindowLedgerNote(msgCount int, mem []MemoryLedgerMemoryChange, portraits []MemoryLedgerPortraitChange, favs []MemoryLedgerFavorabilityChange) string {
	if len(mem) == 0 && len(portraits) == 0 && len(favs) == 0 {
		return fmt.Sprintf("审阅 %d 条消息，无新增记忆或关系变动", msgCount)
	}
	var parts []string
	if len(mem) > 0 {
		parts = append(parts, fmt.Sprintf("记忆 %d 条", len(mem)))
	}
	if len(portraits) > 0 {
		parts = append(parts, fmt.Sprintf("画像 %d 项", len(portraits)))
	}
	if len(favs) > 0 {
		parts = append(parts, fmt.Sprintf("好感 %d 人变动", len(favs)))
	}
	return fmt.Sprintf("合批 %d 条消息：%s", msgCount, strings.Join(parts, "、"))
}

// memoryGateEventsExcluding 去掉已经出现在批次里的那几条，按 message_id 比对。
func memoryGateEventsExcluding(items []memoryGateEvent, batch []memoryGateEvent) []memoryGateEvent {
	if len(items) == 0 || len(batch) == 0 {
		return items
	}
	seen := make(map[string]bool, len(batch))
	for _, item := range batch {
		if item.MessageID != "" {
			seen[item.MessageID] = true
		}
	}
	kept := items[:0]
	for _, item := range items {
		if item.MessageID != "" && seen[item.MessageID] {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

// memoryPayloadsByProfile 按稳定顺序把记忆任务分成 profile 同质的批次。
// 空 profile 也单独成组：它只能使用兼容旧数据的默认路由，不能和明确归属的
// 机器人共享一次模型调用。
func memoryPayloadsByProfile(payloads []MemoryJobPayload) [][]MemoryJobPayload {
	if len(payloads) < 2 {
		return nil
	}
	groups := make(map[string][]MemoryJobPayload, len(payloads))
	order := make([]string, 0, len(payloads))
	for _, payload := range payloads {
		profileID := strings.TrimSpace(payload.Event.ProfileID)
		if _, ok := groups[profileID]; !ok {
			order = append(order, profileID)
		}
		groups[profileID] = append(groups[profileID], payload)
	}
	if len(order) < 2 {
		return nil
	}
	batches := make([][]MemoryJobPayload, 0, len(order))
	for _, profileID := range order {
		batches = append(batches, groups[profileID])
	}
	return batches
}

func (r *Runtime) processSummaryMemoryJob(ctx context.Context, store StructuredMemoryStore, job MemoryJob) error {
	ctx = withLLMUsagePurpose(ctx, "memory_summary")
	events := job.Payload.Events
	if len(events) == 0 {
		return nil
	}
	if last := events[len(events)-1]; r.profileDisabled(last.ProfileID) || r.groupDormant(last) {
		return nil
	}
	ctx = withLLMUsageContext(ctx, events[len(events)-1])
	summaryCfg := r.effectiveConfigForEvent(events[len(events)-1])
	events = memorySummaryEventWindow(events, job.Attempts)
	existing, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session:       job.Payload.Session,
		Now:           time.Now(),
		MaxCandidates: 200,
		Kinds:         []MemoryKind{MemoryKindSummary},
	})
	if err != nil {
		return fmt.Errorf("load conversation summaries: %w", err)
	}
	// thread 和 summary 由同一次调用产出：这批事件本来就在手上，多要一条「当前
	// 进行状态」不额外花一次 LLM 调用。
	threadKey := ThreadMemoryKey(job.Payload.Session)
	currentThread := ""
	if items, threadErr := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session:            job.Payload.Session,
		Now:                time.Now(),
		MaxCandidates:      4,
		Kinds:              []MemoryKind{MemoryKindThread},
		CurrentSessionOnly: true,
	}); threadErr == nil {
		// 同样不按 key 精确比较——理由见 sessionThreadNote。这里对不上的代价更
		// 隐蔽：currentThread 恒为空，模型每轮都以为「还没有便签」，于是从零重
		// 写一条只覆盖这一批事件的状态，增量更新从来没真正发生过。
		for _, item := range items {
			if content := strings.TrimSpace(item.Content); content != "" {
				currentThread = content
				break
			}
		}
	}
	lines := make([]string, 0, len(events))
	for _, event := range events {
		if line := compactContextEventWithTime(event); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	// 卷叠只在首次尝试做：它要把 12 条旧摘要重写成一条时间线，是整次调用里输出
	// 最长的部分，而且跟这批新事件无关。重试时先把本职的摘要写出来，卷叠留给这
	// 个会话下一次摘要任务。刚因为带卷叠超时过的会话在冷却期内也不带，否则每个
	// 任务的首次尝试都会被同一组卷叠拖到超时。
	var rollup *memorySummaryRollup
	if job.Attempts <= 1 && r.memoryRollupAllowed(job.Payload.Session, time.Now()) {
		rollup = selectMemorySummaryRollup(existing)
	}
	input := struct {
		Session       string               `json:"session"`
		Events        []string             `json:"events"`
		Existing      []memoryGateMemory   `json:"existing_summaries,omitempty"`
		Rollup        *memorySummaryRollup `json:"rollup,omitempty"`
		ThreadKey     string               `json:"thread_key"`
		CurrentThread string               `json:"current_thread,omitempty"`
	}{
		Session:       job.Payload.Session,
		Events:        lines,
		Existing:      memoryGateExistingMemories(memorySummaryPromptExisting(existing, rollup, job.Attempts), ""),
		Rollup:        rollup,
		ThreadKey:     threadKey,
		CurrentThread: currentThread,
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return err
	}
	messages := []llm.Message{
		{
			Role:    llm.RoleSystem,
			Content: summaryCfg.prompt(promptMemorySummarySpec),
		},
		{Role: llm.RoleUser, Content: "请整合这批较早会话。上下文 JSON：\n" + string(inputJSON)},
	}
	raw, err := r.runLLMMemoryProvider(ctx, func(client LLMProvider) (string, error) {
		return generateMemoryCandidates(ctx, client, messages, memorySummarySubmitTool())
	})
	if err != nil {
		if rollup != nil && isTimeoutError(err) {
			r.noteMemoryRollupTimeout(job.Payload.Session, time.Now())
		}
		return fmt.Errorf("memory summary llm: %w", err)
	}
	candidates, err := parseMemoryCandidates(raw)
	if err != nil {
		return err
	}
	for index := range candidates {
		candidates[index].Action = MemoryActionUpsert
		candidates[index].SourceType = MemorySourceSummary
		candidates[index].Visibility = MemoryVisibilitySession
		if candidates[index].Key == threadKey || candidates[index].Kind == MemoryKindThread {
			// 线程便签只认固定 key：模型另起 key 会让同一个会话出现多条状态，
			// 常驻注入就成了互相矛盾的几份。
			candidates[index].Key = threadKey
			candidates[index].Kind = MemoryKindThread
			candidates[index].RetentionDays = memoryThreadRetentionDays
			continue
		}
		candidates[index].Kind = MemoryKindSummary
		if candidates[index].RetentionDays == 0 {
			switch {
			case strings.HasPrefix(candidates[index].Key, "summary.rollup.year."):
				candidates[index].RetentionDays = 3650
			case strings.HasPrefix(candidates[index].Key, "summary.rollup.month."):
				candidates[index].RetentionDays = 730
			default:
				candidates[index].RetentionDays = 365
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	first := events[0]
	last := events[len(events)-1]
	written, err := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
		Session:         job.Payload.Session,
		EventKind:       first.Kind,
		GroupID:         first.GroupID,
		SourceMessageID: "summary:" + job.ID,
		SourceEventTime: memoryEventTime(last),
		Candidates:      candidates,
	})
	if err != nil {
		return fmt.Errorf("apply conversation summaries: %w", err)
	}
	if rollup != nil && memoryRollupWasWritten(written, rollup.TargetKey) {
		r.clearMemoryRollupBackoff(job.Payload.Session)
		if err := forgetRolledUpSummaries(ctx, store, job, first, last, rollup); err != nil {
			return err
		}
	}
	return nil
}

// memoryRollupBackoffState 是一个会话的卷叠冷却：连续超时几次、冷却到什么时候。
type memoryRollupBackoffState struct {
	timeouts int
	until    time.Time
}

// memoryRollupAllowed 判断这个会话这次摘要能不能带卷叠。
//
// 冷却只记在内存里：重启后清空，最多再白跑一次带卷叠的首轮，换来不必给任务表
// 加列。持久化的是摘要本身，卷叠晚几小时做不影响任何读取。
func (r *Runtime) memoryRollupAllowed(session string, now time.Time) bool {
	r.memoryRollupMu.Lock()
	defer r.memoryRollupMu.Unlock()
	state, ok := r.memoryRollupBackoff[session]
	return !ok || !now.Before(state.until)
}

// noteMemoryRollupTimeout 在带卷叠的调用超时后开始冷却：第一次 6 小时，之后每次
// 翻倍，封顶 7 天。模型一直跑不完这组卷叠时，代价从「每个任务白烧一次 150 秒」
// 降到「几天一次」。
func (r *Runtime) noteMemoryRollupTimeout(session string, now time.Time) {
	r.memoryRollupMu.Lock()
	defer r.memoryRollupMu.Unlock()
	if r.memoryRollupBackoff == nil {
		r.memoryRollupBackoff = make(map[string]memoryRollupBackoffState)
	}
	state := r.memoryRollupBackoff[session]
	state.timeouts++
	state.until = now.Add(memoryRollupCooldown(state.timeouts))
	r.memoryRollupBackoff[session] = state
}

func (r *Runtime) clearMemoryRollupBackoff(session string) {
	r.memoryRollupMu.Lock()
	defer r.memoryRollupMu.Unlock()
	delete(r.memoryRollupBackoff, session)
}

func memoryRollupCooldown(timeouts int) time.Duration {
	cooldown := memoryRollupCooldownBase
	for index := 1; index < timeouts && cooldown < memoryRollupCooldownMax; index++ {
		cooldown *= 2
	}
	return min(cooldown, memoryRollupCooldownMax)
}

// mergeStructuredMemories 按顺序合并两批记忆并按 ID 去重：前一批（相关性）整体
// 排在兜底批（重要度）之前，总数不超过 limit。
func mergeStructuredMemories(primary, fallback []StructuredMemoryItem, limit int) []StructuredMemoryItem {
	merged := make([]StructuredMemoryItem, 0, limit)
	seen := make(map[string]bool, limit)
	for _, batch := range [][]StructuredMemoryItem{primary, fallback} {
		for _, item := range batch {
			if len(merged) >= limit {
				return merged
			}
			if item.ID == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			merged = append(merged, item)
		}
	}
	return merged
}

func selectMemorySummaryRollup(existing []StructuredMemoryItem) *memorySummaryRollup {
	monthly := make([]StructuredMemoryItem, 0)
	daily := make([]StructuredMemoryItem, 0)
	for _, item := range existing {
		switch {
		case strings.HasPrefix(item.Key, "summary.rollup.month."):
			monthly = append(monthly, item)
		case !strings.HasPrefix(item.Key, "summary.rollup."):
			daily = append(daily, item)
		}
	}
	if len(monthly) >= memorySummaryRollupSize {
		return buildMemorySummaryRollup("year", monthly)
	}
	if len(daily) >= memorySummaryRollupSize {
		return buildMemorySummaryRollup("month", daily)
	}
	return nil
}

func buildMemorySummaryRollup(level string, items []StructuredMemoryItem) *memorySummaryRollup {
	sort.SliceStable(items, func(left, right int) bool {
		return memorySummaryItemTime(items[left]).Before(memorySummaryItemTime(items[right]))
	})
	if len(items) > memorySummaryRollupSize {
		items = items[:memorySummaryRollupSize]
	}
	start := memorySummaryItemTime(items[0]).Format("2006.01.02")
	end := memorySummaryItemTime(items[len(items)-1]).Format("2006.01.02")
	return &memorySummaryRollup{
		Level:     level,
		TargetKey: fmt.Sprintf("summary.rollup.%s.%s.%s", level, start, end),
		Sources:   memoryGateExistingMemories(items, ""),
		Items:     append([]StructuredMemoryItem(nil), items...),
	}
}

func memorySummaryItemTime(item StructuredMemoryItem) time.Time {
	for _, value := range []time.Time{item.SourceEventTime, item.LastVerifiedAt, item.CreatedAt} {
		if !value.IsZero() {
			return value.UTC()
		}
	}
	return time.Unix(0, 0).UTC()
}

func memoryRollupWasWritten(items []StructuredMemoryItem, targetKey string) bool {
	for _, item := range items {
		if item.Status == MemoryStatusActive && item.Key == targetKey {
			return true
		}
	}
	return false
}

func forgetRolledUpSummaries(ctx context.Context, store StructuredMemoryStore, job MemoryJob, first, last MessageEvent, rollup *memorySummaryRollup) error {
	const batchSize = 8
	for offset := 0; offset < len(rollup.Items); offset += batchSize {
		end := min(offset+batchSize, len(rollup.Items))
		candidates := make([]MemoryCandidate, 0, end-offset)
		for _, item := range rollup.Items[offset:end] {
			candidates = append(candidates, MemoryCandidate{
				Action: MemoryActionForget, Key: item.Key, Kind: MemoryKindSummary,
				Topic: "分层摘要压缩", SourceType: MemorySourceSummary,
				Confidence: 1, Importance: item.Importance, Visibility: MemoryVisibilitySession,
			})
		}
		_, err := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
			Session: job.Payload.Session, EventKind: first.Kind, GroupID: first.GroupID,
			SourceMessageID: fmt.Sprintf("summary-rollup-forget:%s:%d", job.ID, offset),
			SourceEventTime: memoryEventTime(last), Candidates: candidates,
		})
		if err != nil {
			return fmt.Errorf("retire rolled-up conversation summaries: %w", err)
		}
	}
	return nil
}

func (r *Runtime) enqueueEventMemory(event MessageEvent, text string) {
	// 彻底休眠的群不提取长期记忆。判断放在入口而不是各个停用分支：禁言、额度、积压
	// 合并这些分支同样会走到这里，休眠群一条都不该排进去。
	if r.groupDormant(event) || event.SenderIsBot {
		return
	}
	event = withoutReplyRuntimeState(event)
	cfg := r.effectiveConfigForEvent(event)
	if isBot := r.otherBotFilter(event, cfg); isBot != nil && isBot(event) {
		return
	}
	if !memoryEventEligible(cfg, event, text) || hasKnownResolverPlatformURL(event, text) {
		return
	}
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, inserted, err := store.EnqueueMemoryJob(ctx, MemoryJobPayload{
		Kind:      MemoryJobEvent,
		ProfileID: strings.TrimSpace(event.ProfileID),
		Session:   sessionKey(event),
		GroupID:   strings.TrimSpace(event.GroupID),
		Event:     event,
	})
	cancel()
	if err != nil {
		log.Printf("diana memory event enqueue failed: %v", err)
		r.recordBackgroundFailure("memory_enqueue_failed", "消息没能排进长期记忆提取队列，这条不会被记住", "", err,
			map[string]any{"session": sessionKey(event), "message_id": event.MessageID})
		return
	}
	if inserted {
		r.wakeMemoryWorkers()
	}
}

// enqueueContextSummary 供显式压缩（如 /compact 命令）立即将归并出的旧消息排入摘要队列；
// 日常聊天滑出窗口的消息由做梦阶段统一归纳，不再每滑出几条就单独排一次调用。
func (r *Runtime) enqueueContextSummary(session string, events []MessageEvent) {
	if strings.TrimSpace(session) == "" || len(events) == 0 {
		return
	}
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return
	}
	copyEvents := append([]MessageEvent(nil), events...)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, inserted, err := store.EnqueueMemoryJob(ctx, MemoryJobPayload{
		Kind:    MemoryJobSummary,
		Session: session,
		Events:  copyEvents,
	})
	cancel()
	if err != nil {
		log.Printf("diana memory summary enqueue failed: %v", err)
		r.recordBackgroundFailure("memory_enqueue_failed", "会话摘要没能排进队列，这一段不会生成摘要", "memory_summary_enqueue_failed", err,
			map[string]any{"session": session, "events": len(events)})
		return
	}
	if inserted {
		r.wakeMemoryWorkers()
	}
}

func (r *Runtime) wakeMemoryWorkers() {
	select {
	case r.memoryWake <- struct{}{}:
	default:
	}
}

func (r *Runtime) runLLMMemoryProviderWithUsage(ctx context.Context, call func(LLMProvider) (memoryLLMOutput, error)) (memoryLLMOutput, error) {
	var captured memoryLLMOutput
	raw, err := r.runLLMMemoryProvider(ctx, func(client LLMProvider) (string, error) {
		out, callErr := call(client)
		if callErr != nil {
			return "", callErr
		}
		captured = out
		return out.Raw, nil
	})
	if err != nil {
		return memoryLLMOutput{}, err
	}
	captured.Raw = raw
	return captured, nil
}

func (r *Runtime) runLLMMemoryProvider(ctx context.Context, run llmProviderRunFunc) (string, error) {
	run = r.withLLMIdentityPrivacyRun(ctx, run)
	run = withDianaMarkupRun(run)
	run = r.withPromptCacheProbeRun(ctx, run)
	// 记忆抽取和归纳各自打了用途标签，却一直没挂记账：这两类调用的 token 从来
	// 没进过统计。
	run = r.withDebugTraceRun(ctx, run)
	run = r.withLLMUsageAccountingRun(ctx, run)
	r.mu.RLock()
	cfgFactory := r.llmCfgFactory
	factory := r.llmFactory
	store := r.llmStore
	registry := r.llmRegistry
	r.mu.RUnlock()
	if registry == nil {
		if registryStore, ok := store.(LLMProviderRegistryStore); ok {
			registry, _ = registryStore.ProviderRegistry()
		}
	}
	roles := r.modelRolesForContext(ctx)
	if registry != nil && store != nil {
		set := store.Profiles().WithDefaults()
		purpose := llmUsagePurposeFromContext(ctx)
		if ModelBindingGroupOf(purpose) == llm.GroupChat {
			profiles, err := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupChat, roles)
			if err != nil {
				return "", err
			}
			if len(profiles) == 0 {
				profiles = llmProfilesInGroup(set, llm.GroupChat)
			}
			if len(profiles) > 0 {
				provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1)
				if err != nil {
					return "", err
				}
				provider.report = r.reportLLMEvent
				provider.cooldowns = &r.llmCooldowns
				provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupChat)
				return run(provider)
			}
		}
		_, backgroundBound := roles[llm.GroupBackground]
		_, purposeBound := roles[purpose]
		if purposeBound || (backgroundBound && ModelBindingGroupOf(purpose) == llm.GroupBackground) {
			profiles, err := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupBackground, roles)
			if err != nil {
				return "", err
			}
			if len(profiles) > 0 {
				provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1)
				if err != nil {
					return "", err
				}
				provider.report = r.reportLLMEvent
				provider.cooldowns = &r.llmCooldowns
				provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupBackground)
				return run(provider)
			}
		}

		// 持久化配置同时提供 ProviderRegistry 时，记忆和聊天必须走同一套
		// provider/model 路由。没有注册表条目时才继续下面的旧配置工厂路径。
		groups := append([]string(nil), memoryProfileGroups...)
		seen := map[string]bool{}
		for _, group := range groups {
			group = llm.NormalizeProfileGroup(group)
			if seen[group] {
				continue
			}
			seen[group] = true
			if profiles := llmProfilesInGroup(set, group); len(profiles) > 0 {
				if provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1); err == nil {
					provider.report = r.reportLLMEvent
					provider.cooldowns = &r.llmCooldowns
					provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupBackground)
					return run(provider)
				}
			}
		}
		profiles, roleErr := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupBackground, roles)
		if roleErr != nil {
			return "", roleErr
		}
		if len(profiles) > 0 {
			if provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1); err == nil {
				provider.report = r.reportLLMEvent
				provider.cooldowns = &r.llmCooldowns
				provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupBackground)
				return run(provider)
			}
		}
		for _, group := range semanticRouteProfileGroups {
			group = llm.NormalizeProfileGroup(group)
			if seen[group] {
				continue
			}
			seen[group] = true
			if profiles := llmProfilesInGroup(set, group); len(profiles) > 0 {
				if provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1); err == nil {
					provider.report = r.reportLLMEvent
					provider.cooldowns = &r.llmCooldowns
					provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupBackground)
					return run(provider)
				}
			}
		}
		if profiles := llmProfilesInGroup(set, llm.GroupChat); len(profiles) > 0 {
			if provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1); err == nil {
				provider.report = r.reportLLMEvent
				provider.cooldowns = &r.llmCooldowns
				provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupBackground)
				return run(provider)
			}
		}
	}
	if cfgFactory != nil && store != nil {
		set := store.Profiles().WithDefaults()
		purpose := llmUsagePurposeFromContext(ctx)
		if ModelBindingGroupOf(purpose) == llm.GroupChat {
			profiles, roleErr := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupChat, roles)
			if roleErr != nil {
				return "", roleErr
			}
			if len(profiles) == 0 {
				profiles = llmProfilesInGroup(set, llm.GroupChat)
			}
			if len(profiles) > 0 {
				return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
			}
		}
		// 显式指定后台生成后，记忆任务也使用这份绑定及其调度策略。
		// 未配置时保留历史 memory 分组和后台生成兜底顺序。
		_, backgroundBound := roles[llm.GroupBackground]
		_, purposeBound := roles[purpose]
		if purposeBound || (backgroundBound && ModelBindingGroupOf(purpose) == llm.GroupBackground) {
			profiles, roleErr := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupBackground, roles)
			if roleErr != nil {
				return "", roleErr
			}
			if len(profiles) > 0 {
				return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
			}
		}
		// 记忆是自动文本任务：专用 memory 分组优先，其次使用机器人给「后台生成」
		// 绑的模型（没绑时 roleBoundProfiles 会回退 chat）。不能直接取 Current，
		// 否则激活生图配置时会拿图片模型发送文本 Responses 请求。
		groups := append([]string(nil), memoryProfileGroups...)
		seen := map[string]bool{}
		for _, group := range groups {
			group = llm.NormalizeProfileGroup(group)
			if seen[group] {
				continue
			}
			seen[group] = true
			profiles := llmProfilesInGroup(set, group)
			if len(profiles) > 0 {
				return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
			}
		}
		profiles, roleErr := r.scheduledRoleProfiles(ctx, purpose, set, llm.GroupBackground, roles)
		if roleErr != nil {
			return "", roleErr
		}
		if len(profiles) > 0 {
			return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
		}
		for _, group := range semanticRouteProfileGroups {
			group = llm.NormalizeProfileGroup(group)
			if seen[group] {
				continue
			}
			seen[group] = true
			if profiles := llmProfilesInGroup(set, group); len(profiles) > 0 {
				return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
			}
		}
		if profiles := llmProfilesInGroup(set, llm.GroupChat); len(profiles) > 0 {
			return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, true, run)
		}
		return "", fmt.Errorf("diana: no text-capable llm profile is configured for memory")
	}
	if usage := llmUsageFromContext(ctx); usage != nil {
		if profileID := strings.TrimSpace(usage.event.ProfileID); profileID != "" {
			r.mu.RLock()
			_, known := r.lookupProfileLocked(profileID)
			hasStore := r.llmStore != nil
			r.mu.RUnlock()
			if hasStore || !known {
				return "", fmt.Errorf("diana: memory llm provider cannot resolve profile %q", profileID)
			}
		}
	}
	if factory == nil {
		return "", fmt.Errorf("diana: llm provider is not configured")
	}
	client, err := factory()
	if err != nil {
		return "", err
	}
	return run(withTransientLLMRetry(client, true))
}

func parseMemoryCandidates(raw string) ([]MemoryCandidate, error) {
	candidates, _, err := parseMemoryGateResponse(raw)
	return candidates, err
}

// memorySpeakerAI 是门控顺带给出的发言者 AI 率。
type memorySpeakerAI struct {
	Likelihood float64 `json:"likelihood"`
	Reason     string  `json:"reason"`
}

// memorySourcesSingleSpeaker 判断一批来源是不是同一个人说的。
func memorySourcesSingleSpeaker[T any](sources []T, userID func(T) string) bool {
	if len(sources) == 0 {
		return false
	}
	first := strings.TrimSpace(userID(sources[0]))
	for _, source := range sources[1:] {
		if strings.TrimSpace(userID(source)) != first {
			return false
		}
	}
	return first != ""
}

type memoryGateRelationshipItem struct {
	UserID       string                            `json:"user_id"`
	SourceIndex  *int                              `json:"source_index,omitempty"`
	ShouldUpdate bool                              `json:"should_update"`
	Delta        int                               `json:"delta"`
	Confidence   float64                           `json:"confidence"`
	Reason       string                            `json:"reason"`
	Portrait     []relationshipPortraitObservation `json:"portrait,omitempty"`
	AILikelihood *float64                          `json:"ai_likelihood,omitempty"`
	AIReason     string                            `json:"ai_reason,omitempty"`
}

type memoryGateResponseEnvelope struct {
	Memories      []MemoryCandidate            `json:"memories"`
	SpeakerAI     *memorySpeakerAI             `json:"speaker_ai"`
	Relationships []memoryGateRelationshipItem `json:"relationships"`
	Thread        string                       `json:"thread"`
}

func parseMemoryGateEnvelope(raw string) (memoryGateResponseEnvelope, error) {
	raw = strings.TrimSpace(stripJSONCodeFence(raw))
	start := strings.Index(raw, "{")
	if start < 0 {
		return memoryGateResponseEnvelope{}, fmt.Errorf("invalid memory gate response")
	}
	var envelope memoryGateResponseEnvelope
	if err := json.NewDecoder(strings.NewReader(raw[start:])).Decode(&envelope); err != nil {
		return memoryGateResponseEnvelope{}, fmt.Errorf("decode memory gate response: %w", err)
	}
	if len(envelope.Memories) > memoryGateMaxCandidates {
		envelope.Memories = envelope.Memories[:memoryGateMaxCandidates]
	}
	if len(envelope.Relationships) > 8 {
		envelope.Relationships = envelope.Relationships[:8]
	}
	return envelope, nil
}

// parseMemoryGateResponse 解出候选记忆和可选的发言者 AI 率。
func parseMemoryGateResponse(raw string) ([]MemoryCandidate, *memorySpeakerAI, error) {
	env, err := parseMemoryGateEnvelope(raw)
	if err != nil {
		return nil, nil, err
	}
	return env.Memories, env.SpeakerAI, nil
}

func memoryEventEligible(cfg BotConfig, event MessageEvent, text string) bool {
	if event.Kind != EventKindGroup && event.Kind != EventKindPrivate {
		return false
	}
	if strings.TrimSpace(event.UserID) == "" || (strings.TrimSpace(cfg.BotAccount) != "" && event.UserID == cfg.BotAccount) {
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" || memoryTextOnlyURLs(text) || memoryTextOnlyBracketPlaceholders(text) {
		return false
	}
	meaningful := 0
	for _, value := range text {
		if unicode.IsLetter(value) || unicode.IsDigit(value) {
			meaningful++
		}
	}
	return meaningful >= 2
}

// memoryTextOnlyBracketPlaceholders 识别仅由平台表情/媒体方括号占位（如「[撑头]」「[微笑][捂脸]」）
// 组成的纯占位文本，不涉及自然语言语义判断，避免纯表情白跑一次长期记忆门控。
func memoryTextOnlyBracketPlaceholders(text string) bool {
	rest := strings.TrimSpace(text)
	if rest == "" {
		return false
	}
	matched := 0
	for rest != "" {
		if rest[0] != '[' {
			return false
		}
		closeIdx := strings.IndexByte(rest, ']')
		if closeIdx <= 1 {
			return false
		}
		inner := rest[1:closeIdx]
		runeCount := 0
		for _, r := range inner {
			if r == '[' || unicode.IsSpace(r) {
				return false
			}
			runeCount++
		}
		if runeCount == 0 || runeCount > 8 {
			return false
		}
		matched++
		rest = strings.TrimSpace(rest[closeIdx+1:])
	}
	return matched > 0
}

func memoryTextOnlyURLs(text string) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return false
	}
	for _, field := range fields {
		parsed, err := url.Parse(strings.Trim(field, "，。！？、,!?()[]{}<>\"'"))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return false
		}
	}
	return true
}

func memoryEventText(event MessageEvent) string {
	var builder strings.Builder
	for _, segment := range event.Segments {
		if segment.Type == "text" {
			builder.WriteString(segment.Data["text"])
		}
	}
	text := strings.TrimSpace(builder.String())
	if text == "" && len(event.Segments) == 0 {
		text = strings.TrimSpace(event.RawMessage)
	}
	return strings.Join(strings.Fields(text), " ")
}

// memoryEventTime 用机器人时区：门控和摘要要按它把「今天、早上」换算成日期，它得和
// 运行时钟、历史行时间是同一个时区。以前给的是 UTC，北京时间早上七点半的消息在
// 摘要里成了前一天 23:30，日期就差了一天。存储层按 Unix 秒落库，不受影响。
func memoryEventTime(event MessageEvent) time.Time {
	if event.Time > 0 {
		return time.Unix(event.Time, 0).In(profileLocation(event.ProfileID))
	}
	return time.Now().In(profileLocation(event.ProfileID))
}

func memoryGateEventFromMessage(event MessageEvent, text string) memoryGateEvent {
	item := memoryGateEvent{
		Time:      memoryEventTime(event).Format(time.RFC3339),
		UserID:    strings.TrimSpace(event.UserID),
		Sender:    strings.TrimSpace(event.SenderNameOrID()),
		FromBot:   event.Outbound,
		Text:      truncateRunesFromStart(strings.TrimSpace(text), 500),
		GroupID:   strings.TrimSpace(event.GroupID),
		MessageID: strings.TrimSpace(event.MessageID),
	}
	if event.Quoted != nil {
		item.Quoted = truncateRunesFromStart(quotedPromptText(event.Quoted), 300)
	}
	return item
}

func (r *Runtime) memoryGateRecentEvents(current MessageEvent) []memoryGateEvent {
	history, _ := r.sessionContextHistory(current)
	items := make([]memoryGateEvent, 0, memoryGateRecentMax)
	for index := len(history) - 1; index >= 0 && len(items) < memoryGateRecentMax; index-- {
		event := history[index]
		if event.MessageID != "" && event.MessageID == current.MessageID {
			continue
		}
		text := memoryEventText(event)
		if text == "" {
			continue
		}
		item := memoryGateEventFromMessage(event, text)
		item.Text = truncateRunesFromStart(item.Text, memoryGateRecentTextCap)
		if item.Quoted != "" {
			item.Quoted = truncateRunesFromStart(item.Quoted, memoryGateRecentQuoteCap)
		}
		items = append(items, item)
	}
	for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
		items[left], items[right] = items[right], items[left]
	}
	return items
}

func memoryGateExistingMemories(items []StructuredMemoryItem, subjectUserID string) []memoryGateMemory {
	return memoryGateExistingMemoriesWithLimit(items, subjectUserID, 30)
}

func memoryGateExistingMemoriesWithLimit(items []StructuredMemoryItem, subjectUserID string, limit int) []memoryGateMemory {
	if limit <= 0 {
		limit = 30
	}
	out := make([]memoryGateMemory, 0, min(len(items), limit))
	for _, item := range items {
		groupRule := IsGroupRule(item)
		if subjectUserID != "" && item.SubjectUserID != subjectUserID && !groupRule {
			continue
		}
		var appliesTo MemoryAudience
		if groupRule {
			appliesTo = MemoryAudienceGroup
		}
		// 门控和摘要复用已有条目只看 key/kind/topic/entity/content/applies_to，
		// 内部打分与版本号（confidence/importance/visibility/version）省略不传，
		// 每条省去约 30 个动态输入 token。
		subjectID := ""
		if subjectUserID == "" && !groupRule {
			subjectID = strings.TrimSpace(item.SubjectUserID)
		}
		out = append(out, memoryGateMemory{
			SubjectUserID: subjectID,
			AppliesTo:     appliesTo,
			Key:           item.Key,
			Kind:          item.Kind,
			Topic:         item.Topic,
			Entity:        item.Entity,
			Content:       item.Content,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func compactContextEventWithTime(event MessageEvent) string {
	line := compactContextEvent(event)
	if line == "" {
		return ""
	}
	return memoryEventTime(event).Format("2006-01-02 15:04") + " " + line
}
