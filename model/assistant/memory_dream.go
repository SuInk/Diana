// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/llm"
	"github.com/google/uuid"
)

const (
	dreamPatrolInterval = 2 * time.Minute
	dreamIdleSilence    = 45 * time.Minute
	// dreamAutoCooldown 照 Claude Code 的 Auto Dream：距上次做梦满 24 小时才做下一次。
	dreamAutoCooldown    = 24 * time.Hour
	dreamMinAutoMessages = 15
	dreamMaxSampleEvents = 120
)

const memoryDreamSystemPrompt = memoryDreamRulesPrompt + memoryDreamOutputContract

const memoryDreamRulesPrompt = `你是 Diana 的离线记忆巩固器（Dreaming）。在会话空闲期间，请对照近期真实对话记录与当前活跃记忆库，执行一次全局记忆审校、合并去重、公共词条提纯与阶段摘要整理。

输入：backlog 是上次做梦以来这段对话的时间范围和条数；log 是这段时间里每段对话的进行状态记录（按时间排）；recent_events 是最近几十条原话。backlog 里的原话不逐条给出：看 log 判断哪些事值得记，需要核对原话、补全细节时用 search 检索，只搜要紧的词。

必须遵守：
1. 【纠错与辟谣清理（correct / forget）】：把 existing_memories 与 log、recent_events 和检索到的原话逐项核对。凡是当初把玩梗、反话、气话、假设、机器人自己的话（标有机器人自己）误记成事实的，或已被后续群友辟谣、本人改口推翻的旧记忆，用 action="forget" 清理，或用 action="correct" 复用原 key 改写成准确表述，并在 reason 写明原因。
2. 【同义合并与时间归一化（merge）】：若同一个人名下有多条意思重叠、颗粒度过碎的 key（例如多条同类饮食偏好或重复工作描述），选保留最规范的一个 key 用 action="merge" 输出合并后的自包含第三人称事实，并把被合并淘汰的其余旧 key 列入 obsolete_keys。所有模糊相对时间（今天、昨天、上周）必须换算成具体日期。
3. 【群公共词条 / 梗词典提纯（public_wiki）】：群聊（chat_kind="group"）中多人反复讨论形成的本群共识、黑话梗含义、共享项目/服务器代号与配置结论，提炼为 action="public_wiki"（subject_user_id 留空，kind="fact"，visibility="session"，sensitive=false），填写清晰的 entity 与 topic（便于跨会话关联检索与跨群公共召回），绝不把个人隐私或私聊内容放进公共词条。
4. 【阶段摘要与进行状态（summaries & thread）】：按时间和主题把本周期有长期价值的讨论整理成 summaries（key 格式 summary.<YYYY-MM-DD>.<topic>；同日同主题复用 existing_summaries 原 key；若输入给出 rollup，额外输出一条 key 精确等于 rollup.target_key 的层级合并摘要）。同时输出 300 字以内的 thread，增量更新当前未完结事项；已完结话题移出 thread。
5. 【一句话印象（notes）】：给 speakers 里的群友各写一句话印象，素材是他的 facts 和对话。写跟他聊天时最用得上的：所在地和时差排第一（写成「比这边慢/快 N 小时」，这边指 bot_timezone），其次是身份、最常提到的习惯。玩笑、反话、一时的事不写。一般 30 到 60 字。他已有的 note 仍准确就不用重交，有新情况就整句重写。
6. 宁缺毋滥：记忆库已经干净准确时 memory_ops 可为空数组，不要为了凑数改写本来正确的条目。`

const memoryDreamOutputContract = `
7. 调用 dream_submit 提交整理结果；summary_note 用一句简短中文概括本次做梦做了什么（供控制台账本展示）。只有在不支持工具调用时，才退回输出合法 JSON 对象 {"memory_ops":[],"summaries":[],"notes":[],"thread":"","summary_note":""}。`

var promptMemoryDreamSpec = registerPrompt(PromptSpec{
	Key:      "memory.dream",
	Group:    PromptGroupMemory,
	Title:    "做梦（离线记忆巩固）",
	Usage:    "会话长空闲或控制台手动触发时运行，对照近期对话与已有记忆库执行纠错清理、同义合并、群公共词条提纯、阶段摘要整理，并给发过言的群友写一句话印象。规则里的 action 枚举与字段名是落库依据，改写时保持不变。",
	Default:  memoryDreamRulesPrompt,
	Contract: memoryDreamOutputContract,
})

// DreamTargetSummary 供控制台「立即做梦」下拉选择目标会话。
type DreamTargetSummary struct {
	ProfileID      string    `json:"profile_id,omitempty"`
	Session        string    `json:"session"`
	ChatKind       string    `json:"chat_kind"`
	GroupID        string    `json:"group_id,omitempty"`
	PendingCount   int       `json:"pending_count"`
	LastActivityAt time.Time `json:"last_activity_at,omitempty"`
	LastDreamAt    time.Time `json:"last_dream_at,omitempty"`
}

type dreamSessionActivity struct {
	sample             MessageEvent
	lastActivityAt     time.Time
	lastDreamAt        time.Time
	messagesSinceDream int
	pendingEvents      []MessageEvent
}

type dreamTrackerState struct {
	mu       sync.Mutex
	sessions map[string]*dreamSessionActivity
}

func dreamScopeKey(profileID, session string) string {
	return strings.TrimSpace(profileID) + "\x00" + strings.TrimSpace(session)
}

func (r *Runtime) noteDreamSessionActivity(event MessageEvent, session string, compressed []MessageEvent) {
	session = strings.TrimSpace(session)
	if session == "" || (event.Kind != EventKindGroup && event.Kind != EventKindPrivate) {
		return
	}
	sample := withoutReplyRuntimeState(event)
	at := r.clock()
	if sample.Time > 0 {
		at = time.Unix(sample.Time, 0).UTC()
	}
	r.dreamTracker.mu.Lock()
	defer r.dreamTracker.mu.Unlock()
	if r.dreamTracker.sessions == nil {
		r.dreamTracker.sessions = make(map[string]*dreamSessionActivity)
	}
	key := dreamScopeKey(sample.ProfileID, session)
	entry := r.dreamTracker.sessions[key]
	if entry == nil {
		entry = &dreamSessionActivity{}
		r.dreamTracker.sessions[key] = entry
	}
	entry.sample = sample
	entry.lastActivityAt = at
	if !sample.Outbound && strings.TrimSpace(memoryEventText(sample)) != "" {
		entry.messagesSinceDream++
	}
	if len(compressed) > 0 {
		entry.pendingEvents = append(entry.pendingEvents, compressed...)
		if len(entry.pendingEvents) > dreamMaxSampleEvents {
			entry.pendingEvents = append([]MessageEvent(nil), entry.pendingEvents[len(entry.pendingEvents)-dreamMaxSampleEvents:]...)
		}
	}
}

func (r *Runtime) markDreamCompleted(profileID, session string, at time.Time) {
	r.dreamTracker.mu.Lock()
	defer r.dreamTracker.mu.Unlock()
	if r.dreamTracker.sessions == nil {
		r.dreamTracker.sessions = make(map[string]*dreamSessionActivity)
	}
	key := dreamScopeKey(profileID, session)
	entry := r.dreamTracker.sessions[key]
	if entry == nil {
		entry = &dreamSessionActivity{}
		r.dreamTracker.sessions[key] = entry
	}
	entry.lastDreamAt = at
	entry.messagesSinceDream = 0
	entry.pendingEvents = nil
}

// seedDreamBacklogSessions 在巡检开始前把重启前积下、还没整理的会话补进巡检名单。
// 名单只在内存里，原先重启后要等这个会话又来够 dreamMinAutoMessages 条才认得它，
// 重启前积下的消息（12-10 生产一个群积了 614 条）一直轮不到。按账本游标数游标后、
// 回看窗口内的消息，够数就照常记一笔活动，空闲和冷却的判断都交给巡检。
// 启动后已经来过消息的会话只补条数，样本和最近活动时间不动。
func (r *Runtime) seedDreamBacklogSessions(ctx context.Context, store StructuredMemoryStore, now time.Time) {
	lister, ok := store.(DreamCursorLister)
	if !ok {
		return
	}
	r.mu.RLock()
	timeline, _ := r.messageStore.(MessageTimelineStore)
	r.mu.RUnlock()
	if timeline == nil {
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	cursors, err := lister.ListDreamCursors(listCtx)
	cancel()
	if err != nil {
		log.Printf("diana dream backlog seed skipped: %v", err)
		return
	}
	floor := now.Add(-dreamLookback).Unix()
	for _, cursor := range cursors {
		if ctx.Err() != nil {
			return
		}
		from := floor
		if end := cursor.WindowEnd.Unix() + 1; !cursor.WindowEnd.IsZero() && end > from {
			from = end
		}
		if from > now.Unix() {
			continue
		}
		loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		events, err := timeline.ListMessageEventsBetween(loadCtx, cursor.Session, from, now.Unix())
		cancel()
		if err != nil || len(events) == 0 {
			continue
		}
		count := 0
		for _, item := range events {
			if !item.Outbound && strings.TrimSpace(memoryEventText(item)) != "" {
				count++
			}
		}
		if count < dreamMinAutoMessages {
			continue
		}
		sample := withoutReplyRuntimeState(events[len(events)-1])
		if sample.Kind != EventKindGroup && sample.Kind != EventKindPrivate {
			continue
		}
		at := now
		if sample.Time > 0 {
			at = time.Unix(sample.Time, 0).UTC()
		}
		r.dreamTracker.mu.Lock()
		if r.dreamTracker.sessions == nil {
			r.dreamTracker.sessions = make(map[string]*dreamSessionActivity)
		}
		key := dreamScopeKey(cursor.ProfileID, cursor.Session)
		if entry := r.dreamTracker.sessions[key]; entry == nil {
			r.dreamTracker.sessions[key] = &dreamSessionActivity{
				sample:             sample,
				lastActivityAt:     at,
				lastDreamAt:        cursor.At,
				messagesSinceDream: count,
			}
		} else if count > entry.messagesSinceDream {
			// 启动后已经来过消息的：样本和最近活动以实时的为准，条数补上重启前积下的。
			entry.messagesSinceDream = count
			if entry.lastDreamAt.IsZero() {
				entry.lastDreamAt = cursor.At
			}
		}
		r.dreamTracker.mu.Unlock()
	}
}

func (r *Runtime) runDreamPatrolOnce(ctx context.Context, store StructuredMemoryStore, now time.Time) {
	type candidate struct {
		profileID string
		session   string
		sample    MessageEvent
		events    []MessageEvent
		lastDream time.Time
	}
	var ready []candidate
	r.dreamTracker.mu.Lock()
	for key, entry := range r.dreamTracker.sessions {
		if entry == nil {
			continue
		}
		if entry.messagesSinceDream < dreamMinAutoMessages {
			continue
		}
		if now.Sub(entry.lastActivityAt) < dreamIdleSilence {
			continue
		}
		if !entry.lastDreamAt.IsZero() && now.Sub(entry.lastDreamAt) < dreamAutoCooldown {
			continue
		}
		sep := strings.IndexByte(key, 0)
		profileID, session := "", key
		if sep >= 0 {
			profileID, session = key[:sep], key[sep+1:]
		}
		ready = append(ready, candidate{
			profileID: profileID,
			session:   session,
			sample:    entry.sample,
			events:    append([]MessageEvent(nil), entry.pendingEvents...),
			lastDream: entry.lastDreamAt,
		})
	}
	r.dreamTracker.mu.Unlock()

	ledgerStore, _ := store.(MemoryLedgerStore)
	for _, item := range ready {
		if r.profileDisabled(item.profileID) || r.groupDormant(item.sample) {
			continue
		}
		if ledgerStore != nil {
			if latest, ok, err := ledgerStore.LatestDream(ctx, item.profileID, item.session); err == nil && ok {
				if now.Sub(latest.At) < dreamAutoCooldown {
					r.dreamTracker.mu.Lock()
					if entry := r.dreamTracker.sessions[dreamScopeKey(item.profileID, item.session)]; entry != nil {
						entry.lastDreamAt = latest.At
					}
					r.dreamTracker.mu.Unlock()
					continue
				}
			}
		}
		triggerReason := "会话空闲自动做梦"
		nonce := now.In(profileLocation(item.profileID)).Format("2006-01-02")
		enqueueCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, inserted, err := store.EnqueueMemoryJob(enqueueCtx, MemoryJobPayload{
			Kind:          MemoryJobDream,
			ProfileID:     item.profileID,
			Session:       item.session,
			GroupID:       item.sample.GroupID,
			TriggerReason: triggerReason,
			Nonce:         nonce,
			Event:         item.sample,
			Events:        item.events,
		})
		cancel()
		if err != nil {
			log.Printf("diana dream job enqueue failed: %v", err)
			r.recordBackgroundFailure("memory_enqueue_failed", "空闲做梦任务排入队列失败", "memory_dream_enqueue_failed", err,
				map[string]any{"session": item.session})
			continue
		}
		if inserted {
			r.wakeMemoryWorkers()
		}
	}
}

// DreamTargetsForProfile 列出当前机器人下可选择立即做梦的最近活跃会话。
func (r *Runtime) DreamTargetsForProfile(ctx context.Context, profileID string) []DreamTargetSummary {
	profileID = strings.TrimSpace(profileID)
	seen := map[string]*DreamTargetSummary{}
	r.dreamTracker.mu.Lock()
	for key, entry := range r.dreamTracker.sessions {
		if entry == nil {
			continue
		}
		sep := strings.IndexByte(key, 0)
		pID, session := "", key
		if sep >= 0 {
			pID, session = key[:sep], key[sep+1:]
		}
		if profileID != "" && pID != profileID {
			continue
		}
		kind := MemoryLedgerChatPrivate
		if entry.sample.Kind == EventKindGroup || strings.TrimSpace(entry.sample.GroupID) != "" {
			kind = MemoryLedgerChatGroup
		}
		seen[pID+"\x00"+session] = &DreamTargetSummary{
			ProfileID:      pID,
			Session:        session,
			ChatKind:       kind,
			GroupID:        strings.TrimSpace(entry.sample.GroupID),
			PendingCount:   entry.messagesSinceDream,
			LastActivityAt: entry.lastActivityAt,
			LastDreamAt:    entry.lastDreamAt,
		}
	}
	r.dreamTracker.mu.Unlock()

	r.mu.RLock()
	for session, events := range r.history {
		if len(events) == 0 {
			continue
		}
		last := events[len(events)-1]
		if profileID != "" && strings.TrimSpace(last.ProfileID) != profileID {
			continue
		}
		mapKey := strings.TrimSpace(last.ProfileID) + "\x00" + session
		if _, exists := seen[mapKey]; exists {
			continue
		}
		kind := MemoryLedgerChatPrivate
		if last.Kind == EventKindGroup || strings.TrimSpace(last.GroupID) != "" {
			kind = MemoryLedgerChatGroup
		}
		var lastAt time.Time
		if last.Time > 0 {
			lastAt = time.Unix(last.Time, 0).UTC()
		}
		seen[mapKey] = &DreamTargetSummary{
			ProfileID:      strings.TrimSpace(last.ProfileID),
			Session:        session,
			ChatKind:       kind,
			GroupID:        strings.TrimSpace(last.GroupID),
			PendingCount:   len(events),
			LastActivityAt: lastAt,
		}
	}
	memStore := r.structuredMemory
	r.mu.RUnlock()

	ledgerStore, _ := memStore.(MemoryLedgerStore)
	out := make([]DreamTargetSummary, 0, len(seen))
	for _, item := range seen {
		if ledgerStore != nil && item.LastDreamAt.IsZero() {
			if latest, ok, err := ledgerStore.LatestDream(ctx, item.ProfileID, item.Session); err == nil && ok {
				item.LastDreamAt = latest.At
			}
		}
		out = append(out, *item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastActivityAt.Equal(out[j].LastActivityAt) {
			return out[i].LastActivityAt.After(out[j].LastActivityAt)
		}
		return out[i].Session < out[j].Session
	})
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

// RunDreamNow 立即对指定群或会话执行一次做梦深整，并返回写入账本的记录。
func (r *Runtime) RunDreamNow(ctx context.Context, profileID, groupID, session string) (MemoryLedgerRecord, error) {
	r.mu.RLock()
	store := r.structuredMemory
	r.mu.RUnlock()
	if store == nil {
		return MemoryLedgerRecord{}, errors.New("结构化记忆存储未配置")
	}
	profileID = strings.TrimSpace(profileID)
	groupID = strings.TrimSpace(groupID)
	session = strings.TrimSpace(session)

	var sample MessageEvent
	if session == "" && groupID != "" {
		resolvedProfile := profileID
		if resolvedProfile == "" {
			resolvedProfile = r.defaultActiveProfileID()
		}
		cfg := r.profileConfig(resolvedProfile)
		sample = MessageEvent{
			ProfileID:        resolvedProfile,
			Platform:         cfg.Platform,
			SelfID:           cfg.BotAccount,
			ContextNamespace: resolvedProfile,
			Kind:             EventKindGroup,
			GroupID:          groupID,
			Time:             time.Now().Unix(),
		}
		// 优先匹配已存在消息历史的命名空间会话键。
		events := r.recentGroupMessages(ctx, sample)
		if len(events) > 0 {
			last := events[len(events)-1]
			last.ProfileID = firstNonEmpty(strings.TrimSpace(last.ProfileID), resolvedProfile)
			sample = last
		}
		session = sessionKey(sample)
	}
	if session == "" {
		targets := r.DreamTargetsForProfile(ctx, profileID)
		if len(targets) == 0 {
			return MemoryLedgerRecord{}, errors.New("当前还没有可整理的近期会话记录")
		}
		chosen := targets[0]
		session = chosen.Session
		profileID = firstNonEmpty(profileID, chosen.ProfileID)
		groupID = firstNonEmpty(groupID, chosen.GroupID)
	}
	if sample.SessionKeyHint() == "" {
		resolvedProfile := profileID
		if resolvedProfile == "" {
			resolvedProfile = r.defaultActiveProfileID()
		}
		cfg := r.profileConfig(resolvedProfile)
		kind := EventKindPrivate
		if groupID != "" || strings.Contains(session, ":group:") || strings.HasPrefix(session, "group:") {
			kind = EventKindGroup
			if groupID == "" {
				if idx := strings.LastIndex(session, ":"); idx >= 0 && idx+1 < len(session) {
					groupID = session[idx+1:]
				}
			}
		}
		sample = MessageEvent{
			ProfileID: resolvedProfile,
			Platform:  cfg.Platform,
			SelfID:    cfg.BotAccount,
			Kind:      kind,
			GroupID:   groupID,
			Time:      time.Now().Unix(),
		}
	}

	job := MemoryJob{
		ID:       "manual-dream-" + uuid.NewString(),
		Attempts: 1,
		Payload: MemoryJobPayload{
			Kind:          MemoryJobDream,
			ProfileID:     sample.ProfileID,
			Session:       session,
			GroupID:       sample.GroupID,
			TriggerReason: "控制台手动触发",
			Manual:        true,
			Nonce:         uuid.NewString(),
			Event:         sample,
		},
	}
	return r.executeDreamMemoryJob(ctx, store, job)
}

func (e MessageEvent) SessionKeyHint() string {
	if e.Kind == "" && e.GroupID == "" && e.UserID == "" {
		return ""
	}
	return sessionKey(e)
}

func (r *Runtime) defaultActiveProfileID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.profileOrder {
		if !r.disabledProfiles[id] {
			return id
		}
	}
	for _, id := range r.profileOrder {
		if strings.TrimSpace(id) != "" {
			return id
		}
	}
	return strings.TrimSpace(r.profileConfigLocked("").ID)
}

type dreamMemoryOp struct {
	Action        string           `json:"action"`
	SubjectUserID string           `json:"subject_user_id,omitempty"`
	SubjectName   string           `json:"subject_name,omitempty"`
	Key           string           `json:"key"`
	ObsoleteKeys  []string         `json:"obsolete_keys,omitempty"`
	Kind          MemoryKind       `json:"kind"`
	Topic         string           `json:"topic"`
	Entity        string           `json:"entity,omitempty"`
	Content       string           `json:"content,omitempty"`
	Evidence      string           `json:"evidence,omitempty"`
	Confidence    float64          `json:"confidence"`
	Importance    float64          `json:"importance"`
	Visibility    MemoryVisibility `json:"visibility"`
	Sensitive     bool             `json:"sensitive"`
	RetentionDays int              `json:"retention_days,omitempty"`
	Reason        string           `json:"reason,omitempty"`
}

type dreamSummaryCandidate struct {
	Key        string  `json:"key"`
	Topic      string  `json:"topic"`
	Entity     string  `json:"entity,omitempty"`
	Content    string  `json:"content"`
	Importance float64 `json:"importance"`
	Confidence float64 `json:"confidence"`
	Sensitive  bool    `json:"sensitive"`
}

// dreamSpeakerNote 是做梦输出的一句话印象。
type dreamSpeakerNote struct {
	UserID     string `json:"user_id"`
	SenderName string `json:"sender_name,omitempty"`
	Note       string `json:"note"`
}

type dreamEnvelope struct {
	MemoryOps   []dreamMemoryOp         `json:"memory_ops"`
	Summaries   []dreamSummaryCandidate `json:"summaries"`
	Notes       []dreamSpeakerNote      `json:"notes"`
	Thread      string                  `json:"thread"`
	SummaryNote string                  `json:"summary_note"`
}

func parseDreamResponse(raw string) (dreamEnvelope, error) {
	raw = strings.TrimSpace(stripJSONCodeFence(raw))
	start := strings.Index(raw, "{")
	if start < 0 {
		return dreamEnvelope{}, fmt.Errorf("invalid dream response")
	}
	var env dreamEnvelope
	if err := json.NewDecoder(strings.NewReader(raw[start:])).Decode(&env); err != nil {
		return dreamEnvelope{}, fmt.Errorf("decode dream response: %w", err)
	}
	if len(env.MemoryOps) > dreamMaxMemoryOps {
		env.MemoryOps = env.MemoryOps[:dreamMaxMemoryOps]
	}
	if len(env.Summaries) > dreamMaxSummaries {
		env.Summaries = env.Summaries[:dreamMaxSummaries]
	}
	return env, nil
}

func (r *Runtime) processDreamMemoryJob(ctx context.Context, store StructuredMemoryStore, job MemoryJob) error {
	_, err := r.executeDreamMemoryJob(ctx, store, job)
	return err
}

func (r *Runtime) executeDreamMemoryJob(ctx context.Context, store StructuredMemoryStore, job MemoryJob) (MemoryLedgerRecord, error) {
	startedAt := time.Now()
	session := strings.TrimSpace(job.Payload.Session)
	sample := job.Payload.Event
	profileID := firstNonEmpty(strings.TrimSpace(job.Payload.ProfileID), strings.TrimSpace(sample.ProfileID))
	sample.ProfileID = profileID
	if sample.GroupID == "" {
		sample.GroupID = strings.TrimSpace(job.Payload.GroupID)
	}
	if sample.Kind == "" {
		if sample.GroupID != "" {
			sample.Kind = EventKindGroup
		} else {
			sample.Kind = EventKindPrivate
		}
	}
	if !job.Payload.Manual && (r.profileDisabled(profileID) || r.groupDormant(sample)) {
		return MemoryLedgerRecord{}, nil
	}

	material := r.loadDreamMaterial(ctx, store, session, sample, job.Payload.Events)
	events := material.backlog
	if len(events) == 0 && !job.Payload.Manual {
		r.markDreamCompleted(profileID, session, time.Now())
		return MemoryLedgerRecord{}, nil
	}
	if len(events) > 0 {
		last := events[len(events)-1]
		if strings.TrimSpace(last.ProfileID) == "" {
			last.ProfileID = profileID
		}
		sample = last
	}

	ctx = withLLMUsagePurpose(withLLMUsageContext(ctx, sample), PurposeMemoryDream)
	cfg := r.effectiveConfigForEvent(sample)
	now := time.Now()

	participants, participantMap := collectBatchParticipants(events, firstNonEmpty(strings.TrimSpace(cfg.BotAccount), strings.TrimSpace(sample.SelfID)))

	// 汇总本作用域当前活跃记忆（个人 + 本群公共记忆 + 本群约定）。
	type promptMemory struct {
		SubjectUserID string     `json:"subject_user_id,omitempty"`
		SubjectName   string     `json:"subject_name,omitempty"`
		Key           string     `json:"key"`
		Kind          MemoryKind `json:"kind"`
		Topic         string     `json:"topic"`
		Entity        string     `json:"entity,omitempty"`
		Content       string     `json:"content"`
	}
	existingByKey := map[string]StructuredMemoryItem{}
	var existingPrompt []promptMemory
	addExisting := func(items []StructuredMemoryItem) {
		for _, item := range items {
			composite := strings.TrimSpace(item.SubjectUserID) + "\x00" + normalizeLedgerKeyHint(item.Key)
			if _, seen := existingByKey[composite]; seen {
				continue
			}
			existingByKey[composite] = item
			existingPrompt = append(existingPrompt, promptMemory{
				SubjectUserID: item.SubjectUserID,
				SubjectName:   item.SubjectName,
				Key:           item.Key,
				Kind:          item.Kind,
				Topic:         item.Topic,
				Entity:        item.Entity,
				Content:       item.Content,
			})
			if len(existingPrompt) >= 64 {
				return
			}
		}
	}

	sessionScoped, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session:            session,
		GroupID:            sample.GroupID,
		CurrentSessionOnly: true,
		Now:                now,
		MaxCandidates:      48,
		ExcludeKinds:       []MemoryKind{MemoryKindSummary, MemoryKindThread},
	})
	if err != nil {
		return MemoryLedgerRecord{}, fmt.Errorf("dream load session memories: %w", err)
	}
	addExisting(sessionScoped)
	for _, p := range participants {
		if len(existingPrompt) >= 64 {
			break
		}
		userItems, uErr := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
			SubjectUserID: p.UserID,
			Session:       session,
			GroupID:       sample.GroupID,
			Now:           now,
			MaxCandidates: 20,
			ExcludeKinds:  []MemoryKind{MemoryKindSummary, MemoryKindThread},
		})
		if uErr == nil {
			addExisting(userItems)
		}
	}

	existingSummaries, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session:       session,
		Now:           now,
		MaxCandidates: 200,
		Kinds:         []MemoryKind{MemoryKindSummary},
	})
	if err != nil {
		return MemoryLedgerRecord{}, fmt.Errorf("dream load summaries: %w", err)
	}
	var rollup *memorySummaryRollup
	if job.Attempts <= 1 && r.memoryRollupAllowed(session, now) {
		rollup = selectMemorySummaryRollup(existingSummaries)
	}

	threadKey := ThreadMemoryKey(session)
	currentThread := ""
	if threads, tErr := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
		Session: session, Now: now, MaxCandidates: 4, Kinds: []MemoryKind{MemoryKindThread}, CurrentSessionOnly: true,
	}); tErr == nil {
		for _, item := range threads {
			if content := strings.TrimSpace(item.Content); content != "" {
				currentThread = content
				break
			}
		}
	}

	var winStart, winEnd time.Time
	for _, ev := range events {
		if ev.Time > 0 {
			at := time.Unix(ev.Time, 0).UTC()
			if winStart.IsZero() || at.Before(winStart) {
				winStart = at
			}
			if winEnd.IsZero() || at.After(winEnd) {
				winEnd = at
			}
		}
	}
	lines := make([]string, 0, len(material.recent))
	for _, ev := range material.recent {
		if line := compactDreamEventLine(ev); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 && len(existingPrompt) == 0 && len(existingSummaries) == 0 {
		return MemoryLedgerRecord{}, errors.New("当前会话既无近期对话也无活跃记忆可供整理")
	}

	chatKind := MemoryLedgerChatPrivate
	if sample.Kind == EventKindGroup || sample.GroupID != "" {
		chatKind = MemoryLedgerChatGroup
	}
	triggerReason := firstNonEmpty(strings.TrimSpace(job.Payload.TriggerReason), "空闲自动做梦")

	type backlogInfo struct {
		From         string `json:"from"`
		To           string `json:"to"`
		MessageCount int    `json:"message_count"`
	}
	var backlog *backlogInfo
	if len(events) > 0 {
		location := profileLocation(profileID)
		backlog = &backlogInfo{
			From:         winStart.In(location).Format("2006-01-02 15:04"),
			To:           winEnd.In(location).Format("2006-01-02 15:04"),
			MessageCount: len(events),
		}
	}
	input := struct {
		Session           string               `json:"session"`
		ChatKind          string               `json:"chat_kind"`
		Backlog           *backlogInfo         `json:"backlog,omitempty"`
		Log               []string             `json:"log,omitempty"`
		Events            []string             `json:"recent_events,omitempty"`
		ExistingMemories  []promptMemory       `json:"existing_memories,omitempty"`
		ExistingSummaries []memoryGateMemory   `json:"existing_summaries,omitempty"`
		Rollup            *memorySummaryRollup `json:"rollup,omitempty"`
		CurrentThread     string               `json:"current_thread,omitempty"`
		BotTimezone       string               `json:"bot_timezone,omitempty"`
		Speakers          []dreamSpeaker       `json:"speakers,omitempty"`
	}{
		Session:           session,
		ChatKind:          chatKind,
		Backlog:           backlog,
		Log:               material.log,
		Events:            lines,
		ExistingMemories:  existingPrompt,
		ExistingSummaries: memoryGateExistingMemories(memorySummaryPromptExisting(existingSummaries, rollup, job.Attempts), ""),
		Rollup:            rollup,
		CurrentThread:     currentThread,
		BotTimezone:       dreamBotTimezoneLabel(profileLocation(profileID), now),
		Speakers:          r.dreamSpeakers(ctx, store, sample, session, participants, now),
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return MemoryLedgerRecord{}, err
	}
	systemPrompt := strings.TrimSpace(cfg.prompt(promptMemoryDreamSpec))
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: systemPrompt},
		{Role: llm.RoleUser, Content: "请对当前会话执行离线做梦记忆巩固。上下文 JSON：\n" + string(inputJSON)},
	}

	llmOut, err := r.runLLMMemoryProviderWithUsage(ctx, func(client LLMProvider) (memoryLLMOutput, error) {
		var search func(context.Context, map[string]any) string
		if len(events) > 0 {
			search = r.dreamChatSearch(sample, material.from, winEnd)
		}
		return runDreamAgent(ctx, client, messages, search)
	})
	if err != nil {
		if rollup != nil && isTimeoutError(err) {
			r.noteMemoryRollupTimeout(session, now)
		}
		failedRecord := MemoryLedgerRecord{
			BotProfileID:  profileID,
			Session:       session,
			ChatKind:      chatKind,
			GroupID:       sample.GroupID,
			Stage:         MemoryLedgerStageDream,
			Manual:        job.Payload.Manual,
			Status:        MemoryLedgerStatusFailed,
			TriggerReason: triggerReason,
			MessageCount:  len(events),
			WindowStart:   winStart,
			WindowEnd:     winEnd,
			Participants:  participants,
			DurationMS:    time.Since(startedAt).Milliseconds(),
			Error:         truncateRunes(err.Error(), 400),
			CreatedAt:     time.Now(),
		}
		r.recordMemoryLedger(ctx, failedRecord)
		return failedRecord, fmt.Errorf("memory dream llm: %w", err)
	}

	env, err := parseDreamResponse(llmOut.Raw)
	if err != nil {
		failedRecord := MemoryLedgerRecord{
			BotProfileID:      profileID,
			Session:           session,
			ChatKind:          chatKind,
			GroupID:           sample.GroupID,
			Stage:             MemoryLedgerStageDream,
			Manual:            job.Payload.Manual,
			Status:            MemoryLedgerStatusFailed,
			TriggerReason:     triggerReason,
			MessageCount:      len(events),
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
		}
		r.recordMemoryLedger(ctx, failedRecord)
		return failedRecord, err
	}

	var memChanges []MemoryLedgerMemoryChange
	var forgottenNeedles []string

	// 1. 执行记忆纠错、合并、遗忘与群公共词条写入。
	bySubject := map[string][]MemoryCandidate{}
	subjectNames := map[string]string{}
	for _, op := range env.MemoryOps {
		action := strings.ToLower(strings.TrimSpace(op.Action))
		subjectID := strings.TrimSpace(op.SubjectUserID)
		subjectName := strings.TrimSpace(op.SubjectName)
		if subjectID != "" && subjectName == "" {
			subjectName = participantMap[subjectID]
		}
		if action == "public_wiki" {
			subjectID = ""
			subjectName = ""
		}
		subjectNames[subjectID] = subjectName
		composite := subjectID + "\x00" + normalizeLedgerKeyHint(op.Key)
		prev, hadPrev := existingByKey[composite]

		switch action {
		case "forget":
			bySubject[subjectID] = append(bySubject[subjectID], MemoryCandidate{
				Action:     MemoryActionForget,
				Key:        op.Key,
				Kind:       firstMemoryKind(op.Kind, MemoryKindFact),
				Topic:      firstNonEmpty(op.Topic, "记忆清理"),
				SourceType: MemorySourceInferred,
				Confidence: 1,
				Importance: 0.5,
				Visibility: firstMemoryVisibility(op.Visibility, MemoryVisibilitySession),
			})
			if prev.Content != "" {
				forgottenNeedles = append(forgottenNeedles, prev.Content)
			}
			memChanges = append(memChanges, MemoryLedgerMemoryChange{
				Action: "forgotten", Key: op.Key, Kind: string(op.Kind),
				SubjectUserID: subjectID, SubjectName: subjectName,
				PreviousContent: prev.Content, Reason: strings.TrimSpace(op.Reason),
			})
		case "merge", "correct", "upsert", "public_wiki":
			vis := firstMemoryVisibility(op.Visibility, MemoryVisibilitySession)
			sensitive := op.Sensitive
			kind := firstMemoryKind(op.Kind, MemoryKindFact)
			if action == "public_wiki" {
				vis = MemoryVisibilitySession
				sensitive = false
				kind = MemoryKindFact
			}
			bySubject[subjectID] = append(bySubject[subjectID], MemoryCandidate{
				Action:        MemoryActionUpsert,
				Key:           op.Key,
				Kind:          kind,
				Topic:         firstNonEmpty(op.Topic, "综合整理"),
				Entity:        strings.TrimSpace(op.Entity),
				Content:       strings.TrimSpace(op.Content),
				Evidence:      strings.TrimSpace(op.Evidence),
				SourceType:    MemorySourceInferred,
				Confidence:    max(0.92, op.Confidence),
				Importance:    max(0.55, op.Importance),
				Visibility:    vis,
				Sensitive:     sensitive,
				RetentionDays: op.RetentionDays,
			})
			ledgerAction := "added"
			switch {
			case action == "public_wiki":
				ledgerAction = "public_wiki"
			case action == "merge":
				ledgerAction = "merged"
			case action == "correct":
				ledgerAction = "corrected"
				if prev.Content != "" {
					forgottenNeedles = append(forgottenNeedles, prev.Content)
				}
			case hadPrev:
				ledgerAction = "updated"
			}
			memChanges = append(memChanges, MemoryLedgerMemoryChange{
				Action: ledgerAction, Key: op.Key, Kind: string(kind),
				SubjectUserID: subjectID, SubjectName: subjectName,
				Entity: strings.TrimSpace(op.Entity), Topic: strings.TrimSpace(op.Topic),
				Content: strings.TrimSpace(op.Content), PreviousContent: prev.Content,
				Reason: strings.TrimSpace(op.Reason),
			})
			if action == "merge" {
				for _, oldKey := range op.ObsoleteKeys {
					oldKey = strings.TrimSpace(oldKey)
					if oldKey == "" || strings.EqualFold(oldKey, op.Key) {
						continue
					}
					bySubject[subjectID] = append(bySubject[subjectID], MemoryCandidate{
						Action:     MemoryActionForget,
						Key:        oldKey,
						Kind:       kind,
						Topic:      firstNonEmpty(op.Topic, "同义合并淘汰"),
						SourceType: MemorySourceInferred,
						Confidence: 1,
						Importance: 0.5,
						Visibility: vis,
					})
					if obsoletePrev, ok := existingByKey[subjectID+"\x00"+normalizeLedgerKeyHint(oldKey)]; ok && obsoletePrev.Content != "" {
						forgottenNeedles = append(forgottenNeedles, obsoletePrev.Content)
					}
				}
			}
		}
	}

	sourceEventTime := memoryEventTime(sample)
	forgottenKeys := map[string]bool{}
	for subjectID, candidates := range bySubject {
		for offset := 0; offset < len(candidates); offset += 12 {
			end := min(offset+12, len(candidates))
			written, applyErr := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
				SubjectUserID:   subjectID,
				SubjectName:     subjectNames[subjectID],
				Session:         session,
				EventKind:       sample.Kind,
				GroupID:         sample.GroupID,
				SourceMessageID: fmt.Sprintf("dream:%s:%s:%d", job.ID, subjectID, offset),
				SourceEventTime: sourceEventTime,
				Candidates:      candidates[offset:end],
			})
			if applyErr != nil {
				return MemoryLedgerRecord{}, fmt.Errorf("apply dream memory ops: %w", applyErr)
			}
			r.memoryEntityIndex.invalidateChanged(written)
			for _, item := range written {
				if item.Status != MemoryStatusForgotten {
					continue
				}
				forgottenKeys[subjectID+"\x00"+normalizeLedgerKeyHint(item.Key)] = true
				if content := strings.TrimSpace(item.Content); content != "" {
					forgottenNeedles = append(forgottenNeedles, content)
				}
				if item.ID != "" {
					forgottenNeedles = append(forgottenNeedles, "[memory_id="+item.ID+"]")
				}
			}
		}
	}

	// 账本只记真正失效的，没找到对应记忆的不算已遗忘。
	memChanges = slices.DeleteFunc(memChanges, func(change MemoryLedgerMemoryChange) bool {
		if change.Action != "forgotten" || forgottenKeys[change.SubjectUserID+"\x00"+normalizeLedgerKeyHint(change.Key)] {
			return false
		}
		log.Printf("diana dream forget matched nothing: session=%s key=%s", session, change.Key)
		return true
	})

	// 2. 写入阶段摘要与 thread 便签，并处理 rollup 归档。
	var summaryCandidates []MemoryCandidate
	for _, s := range env.Summaries {
		if strings.TrimSpace(s.Key) == "" || strings.TrimSpace(s.Content) == "" {
			continue
		}
		retDays := 365
		switch {
		case strings.HasPrefix(s.Key, "summary.rollup.year."):
			retDays = 3650
		case strings.HasPrefix(s.Key, "summary.rollup.month."):
			retDays = 730
		}
		summaryCandidates = append(summaryCandidates, MemoryCandidate{
			Action:        MemoryActionUpsert,
			Key:           strings.TrimSpace(s.Key),
			Kind:          MemoryKindSummary,
			Topic:         firstNonEmpty(strings.TrimSpace(s.Topic), "阶段摘要"),
			Entity:        strings.TrimSpace(s.Entity),
			Content:       strings.TrimSpace(s.Content),
			SourceType:    MemorySourceSummary,
			Confidence:    max(0.85, s.Confidence),
			Importance:    max(0.55, s.Importance),
			Visibility:    MemoryVisibilitySession,
			Sensitive:     s.Sensitive,
			RetentionDays: retDays,
		})
		memChanges = append(memChanges, MemoryLedgerMemoryChange{
			Action: "summary", Key: strings.TrimSpace(s.Key), Kind: string(MemoryKindSummary),
			Entity: strings.TrimSpace(s.Entity), Topic: strings.TrimSpace(s.Topic),
			Content: truncateRunes(strings.TrimSpace(s.Content), 240),
		})
	}
	if threadText := strings.TrimSpace(env.Thread); threadText != "" && threadText != currentThread {
		summaryCandidates = append(summaryCandidates, MemoryCandidate{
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
		})
		memChanges = append(memChanges, MemoryLedgerMemoryChange{
			Action: "thread", Key: threadKey, Kind: string(MemoryKindThread),
			Topic: "会话进行状态", Content: truncateRunes(threadText, 240), PreviousContent: truncateRunes(currentThread, 240),
		})
	}
	if len(summaryCandidates) > 0 {
		first := sample
		if len(events) > 0 {
			first = events[0]
		}
		writtenSummaries, sumErr := store.ApplyMemoryCandidates(ctx, MemoryWriteRequest{
			Session:         session,
			EventKind:       sample.Kind,
			GroupID:         sample.GroupID,
			SourceMessageID: "summary:" + job.ID,
			SourceEventTime: sourceEventTime,
			Candidates:      summaryCandidates,
		})
		if sumErr != nil {
			return MemoryLedgerRecord{}, fmt.Errorf("apply dream summaries: %w", sumErr)
		}
		r.memoryEntityIndex.invalidateChanged(writtenSummaries)
		if rollup != nil && memoryRollupWasWritten(writtenSummaries, rollup.TargetKey) {
			r.clearMemoryRollupBackoff(session)
			if err := r.forgetRolledUpSummaries(ctx, store, job, first, sample, rollup); err != nil {
				return MemoryLedgerRecord{}, err
			}
		}
	}

	if len(forgottenNeedles) > 0 {
		r.transcriptTurns.forget(replySessionKey(sample), forgottenNeedles...)
	}

	portraitChanges := r.applyDreamSpeakerNotes(sample, env.Notes, participantMap)

	r.markDreamCompleted(profileID, session, now)

	status := MemoryLedgerStatusNoop
	if len(memChanges) > 0 || len(portraitChanges) > 0 {
		status = MemoryLedgerStatusApplied
	}
	note := strings.TrimSpace(env.SummaryNote)
	if note == "" {
		note = buildDreamLedgerDefaultNote(memChanges, portraitChanges, false)
	}
	ledgerRecord := MemoryLedgerRecord{
		BotProfileID:      profileID,
		Session:           session,
		ChatKind:          chatKind,
		GroupID:           sample.GroupID,
		Stage:             MemoryLedgerStageDream,
		Manual:            job.Payload.Manual,
		Status:            status,
		TriggerReason:     triggerReason,
		MessageCount:      len(events),
		WindowStart:       winStart,
		WindowEnd:         winEnd,
		Participants:      participants,
		MemoryChanges:     memChanges,
		PortraitChanges:   portraitChanges,
		Model:             llmOut.Model,
		InputTokens:       llmOut.Usage.InputTokens,
		CachedInputTokens: llmOut.Usage.CachedInputTokens,
		OutputTokens:      llmOut.Usage.OutputTokens,
		TotalTokens:       llmOut.Usage.TotalTokens,
		DurationMS:        time.Since(startedAt).Milliseconds(),
		SummaryNote:       truncateRunes(note, 160),
		CreatedAt:         now,
	}
	savedRecord := r.recordMemoryLedger(ctx, ledgerRecord)
	return savedRecord, nil
}

// collectDreamEvents 取这次做梦要整理的消息，第二个返回值表示游标后面还有没整理完的。
//
// 自动做梦从上一次做梦整理到的位置（账本里的 window_end）往后接着取，取最早的一段。
// 以前固定取「最近 120 条」：热闹的群两次做梦之间远不止 120 条，前面的消息既滑出了
// 回复窗口、又永远轮不到做梦，就哪儿都找不到了。游标落在账本里，重启也不丢。
//
// 没有游标（第一次做梦）或手动做梦时仍取最近的一段：手动是想看「现在」整理成什么样。
func compactDreamEventLine(event MessageEvent) string {
	line := compactContextEvent(event)
	if line == "" {
		return ""
	}
	prefix := memoryEventTime(event).Format("2006-01-02 15:04")
	if uid := strings.TrimSpace(event.UserID); uid != "" && !event.Outbound {
		return fmt.Sprintf("%s [%s] %s", prefix, uid, line)
	}
	return prefix + " " + line
}

func collectBatchParticipants(events []MessageEvent, botID string) ([]MemoryLedgerParticipant, map[string]string) {
	names := map[string]string{}
	var order []string
	for _, ev := range events {
		uid := strings.TrimSpace(ev.UserID)
		if uid == "" || ev.Outbound || (botID != "" && uid == botID) {
			continue
		}
		if _, exists := names[uid]; !exists {
			order = append(order, uid)
		}
		if name := strings.TrimSpace(ev.SenderName); name != "" {
			names[uid] = name
		} else if names[uid] == "" {
			names[uid] = uid
		}
	}
	out := make([]MemoryLedgerParticipant, 0, len(order))
	for _, uid := range order {
		out = append(out, MemoryLedgerParticipant{UserID: uid, SenderName: names[uid]})
	}
	return out, names
}

func (r *Runtime) recentGroupMessages(ctx context.Context, event MessageEvent) []MessageEvent {
	r.mu.RLock()
	store := r.messageStore
	memory := append([]MessageEvent(nil), r.history[sessionKey(event)]...)
	r.mu.RUnlock()
	if store == nil {
		return memory
	}
	sessions := []string{sessionKey(event)}
	if strings.TrimSpace(event.ContextNamespace) == "" && strings.TrimSpace(event.ProfileID) != "" {
		namespaced := event
		namespaced.ContextNamespace = event.ProfileID
		sessions = append([]string{sessionKey(namespaced)}, sessions...)
	}
	for _, session := range sessions {
		events, err := store.ListRecentMessageEvents(ctx, session, 300)
		if err == nil && len(events) > 0 {
			return events
		}
	}
	return memory
}

func (r *Runtime) recordMemoryLedger(ctx context.Context, record MemoryLedgerRecord) MemoryLedgerRecord {
	r.mu.RLock()
	store, ok := r.structuredMemory.(MemoryLedgerStore)
	r.mu.RUnlock()
	if !ok || store == nil {
		return record
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = ctx
	saved, err := store.RecordMemoryLedger(writeCtx, record)
	if err != nil {
		log.Printf("diana memory ledger write failed: %v", err)
		return record
	}
	return saved
}

func buildDreamLedgerDefaultNote(mem []MemoryLedgerMemoryChange, portraits []MemoryLedgerPortraitChange, styleUpdated bool) string {
	if len(mem) == 0 && len(portraits) == 0 && !styleUpdated {
		return "检查近期对话与活跃记忆，当前无需额外变更"
	}
	var parts []string
	if len(mem) > 0 {
		parts = append(parts, fmt.Sprintf("整理 %d 条记忆/摘要", len(mem)))
	}
	if len(portraits) > 0 {
		parts = append(parts, fmt.Sprintf("更新 %d 项人员画像", len(portraits)))
	}
	if styleUpdated {
		parts = append(parts, "刷新本群说话风格")
	}
	return "做梦巩固：" + strings.Join(parts, "，")
}

func firstMemoryKind(kind MemoryKind, fallback MemoryKind) MemoryKind {
	switch kind {
	case MemoryKindFact, MemoryKindPreference, MemoryKindEpisode, MemoryKindInstruction, MemoryKindSummary, MemoryKindThread:
		return kind
	default:
		return fallback
	}
}

func firstMemoryVisibility(vis MemoryVisibility, fallback MemoryVisibility) MemoryVisibility {
	switch vis {
	case MemoryVisibilitySession, MemoryVisibilityUser:
		return vis
	default:
		return fallback
	}
}

// normalizeLedgerKeyHint 把模型给的键对齐到落库后的写法：小写，- _ 和空白都归成点号。
func normalizeLedgerKeyHint(key string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(key), func(r rune) bool {
		return r == '.' || r == '-' || r == '_' || unicode.IsSpace(r)
	}), ".")
}
