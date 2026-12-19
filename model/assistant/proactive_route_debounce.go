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
	"time"
)

// 群里几个人快速你来我往时，每来一条都跑一次接话评分，大半是重复劳动：下一条几秒后就到，
// 评分看的上下文几乎一样。生产 7 天回放（2026-10-22～28，24929 次评分）里，同群下一次
// 评分在 3 秒内开始的占 19.5%，token 占 20%。
//
// 语义判断从首条入批起计时，默认到 15 秒或满 6 条就评。仅按条数合并时不启动定时器。
// 连续追问默认在回复后 45 秒内生效。同一人再发消息，中间没有其他真人插话才提前到最多 3 秒评分。
// 直接触发只接走同一发送者的候选。单独叫名字或 @ 时按发送者另等一次补充。
// 两种等待都只占内存，不占入站 worker，重启后不补评。
//
// 定时器取走一批之后，评分和生成要好几秒到十几秒。主动接话独占会话（见
// session_turn_gate.go）：评分前会话里有轮在跑，这一批等全部结束再评；评分期间别的轮
// 抢先跑了（2026-11-09 生产上同一段话 8～90 秒后原样又发一遍就是评分那一轮不知道直接
// 触发的那一轮已经答过），结论作废，等那一轮结束按新的历史再评一次。
//
// 合并评分里几条话题可能各不相同，整组只给一个结论时，最后那条在跟谁说话会把前面的
// 一起带偏：回放 66 条前一条在叫机器人的连发，整组判最好也只认出 58 条，漏的多是「是的」
// 「我给你举个例子→攻击面管理」这种接机器人话的句子，被后一条 @ 别人带走。所以评分对
// [burst=k] 那几条逐条判（burst_k），判为在叫机器人的每条各回一次，见 splitBurstReplies。
const (
	defaultProactiveRouteDebounce       = 15 * time.Second
	defaultMergeMessages                = 6
	maxProactiveRouteMergeWindowSeconds = 120
	shortMessageWait                    = 3 * time.Second
)

type proactiveRoutePark struct {
	started  time.Time
	deadline time.Time
	// 追问和普通消息共用一个定时器，按发送者记录更早的到期时间。
	senderDeadlines map[string]time.Time
	items           []proactiveReplyCandidate
	generation      uint64
	timer           *time.Timer
	// awaitingTurn：会话里有轮在跑，这一批不设定时器，等那一轮放开回复权时再评。
	awaitingTurn bool
}

// 同一人连发不推迟第一次追问的截止时间。调用方持有 routeParkMu。
func (p *proactiveRoutePark) advanceSenderLocked(event MessageEvent, due time.Time) {
	sender := strings.TrimSpace(event.UserID)
	if sender == "" || !due.Before(p.deadline) {
		return
	}
	if prev, ok := p.senderDeadlines[sender]; ok && !due.Before(prev) {
		return
	}
	if p.senderDeadlines == nil {
		p.senderDeadlines = make(map[string]time.Time)
	}
	p.senderDeadlines[sender] = due
}

// 普通窗口还没到，只取到期的追问。补发 @ 可能已接走追问，这次唤醒就只重设定时器。
func (p *proactiveRoutePark) takeDueLocked(now time.Time) []proactiveReplyCandidate {
	if !now.Before(p.deadline) {
		all := p.items
		p.items = nil
		return all
	}
	var due, remaining []proactiveReplyCandidate
	for _, item := range p.items {
		if at, ok := p.senderDeadlines[strings.TrimSpace(item.Event.UserID)]; ok && !now.Before(at) {
			due = append(due, item)
		} else {
			remaining = append(remaining, item)
		}
	}
	maps.DeleteFunc(p.senderDeadlines, func(_ string, at time.Time) bool { return !now.Before(at) })
	p.items = remaining
	return due
}

// scheduleLocked 每次只等到最近的截止时间。调用方持有 routeParkMu。
func (p *proactiveRoutePark) scheduleLocked(r *Runtime, ctx context.Context, key string) {
	p.generation++
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	if p.deadline.IsZero() || p.awaitingTurn {
		return
	}
	next := p.deadline
	for _, due := range p.senderDeadlines {
		if due.Before(next) {
			next = due
		}
	}
	generation := p.generation
	p.timer = time.AfterFunc(time.Until(next), func() {
		r.flushProactiveRoutePark(ctx, key, p, generation)
	})
}

func sameProactiveRouteSender(a, b MessageEvent) bool {
	ua, ub := strings.TrimSpace(a.UserID), strings.TrimSpace(b.UserID)
	return ua != "" && ua == ub
}

// proactiveRouteParkKey 按会话和机器人分批：同群两台机器人各评各的。
func proactiveRouteParkKey(event MessageEvent) string {
	key := sessionKey(event)
	if profileID := strings.TrimSpace(event.ProfileID); profileID != "" {
		key += "|profile:" + profileID
	}
	return key
}

// 时间为零表示只看条数，条数为零表示只看时间，条数为 1 表示当场判断。
func proactiveMergeThresholds(p ParticipationPreferences, rules bool, fallback time.Duration) (time.Duration, int) {
	if rules {
		return min(shortMessageWait, fallback), backlogMessageMaxItems
	}
	if p.MergeDisabled {
		return 0, 1
	}
	limit := p.MergeMaxMessages
	if limit == 0 {
		limit = defaultMergeMessages
	}
	if p.MergeCountOnly {
		return 0, limit
	}
	if p.MergeTimeOnly {
		limit = 0
	}
	if p.MergeWindowSeconds > 0 {
		return time.Duration(p.MergeWindowSeconds) * time.Second, limit
	}
	return fallback, limit
}

// mergeProactiveRouteCandidates 把新候选接在等待批后面，同一条消息只留一份，按发送时间排好。
func mergeProactiveRouteCandidates(parked, incoming []proactiveReplyCandidate) []proactiveReplyCandidate {
	seen := make(map[string]bool, len(parked)+len(incoming))
	merged := make([]proactiveReplyCandidate, 0, len(parked)+len(incoming))
	for _, candidate := range append(append([]proactiveReplyCandidate(nil), parked...), incoming...) {
		if id := strings.TrimSpace(candidate.Event.MessageID); id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		merged = append(merged, candidate)
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Event.Time < merged[j].Event.Time })
	if len(merged) > backlogMessageMaxItems {
		merged = merged[len(merged)-backlogMessageMaxItems:]
	}
	return merged
}

// evictedProactiveRouteCandidates 找出被等待批条数上限挤掉的旧候选，把它们的占位原因换成结果说明。
func evictedProactiveRouteCandidates(parked, merged []proactiveReplyCandidate) []proactiveReplyCandidate {
	if len(parked) == 0 {
		return nil
	}
	kept := make(map[string]bool, len(merged))
	for _, item := range merged {
		if id := strings.TrimSpace(item.Event.MessageID); id != "" {
			kept[id] = true
		}
	}
	var evicted []proactiveReplyCandidate
	for _, item := range parked {
		id := strings.TrimSpace(item.Event.MessageID)
		if id != "" && !kept[id] {
			evicted = append(evicted, item)
		}
	}
	return evicted
}

// parkProactiveRoute 把候选登记进会话的等待批。parked 为 false 时调用方当场评分，
// candidates 是要一起评的整批（等待批里已有的也取出来了）。
func (r *Runtime) parkProactiveRoute(event MessageEvent, candidates []proactiveReplyCandidate) (bool, []proactiveReplyCandidate) {
	if event.Kind != EventKindGroup || event.backlogProbe == nil {
		return false, candidates
	}
	r.mu.RLock()
	runCtx, running, debounce := r.runCtx, r.running, r.proactiveRouteDebounce
	r.mu.RUnlock()
	cfg := r.effectiveConfigForEvent(event)
	key := proactiveRouteParkKey(event)
	prefs := cfg.participationPreferences()
	rules := cfg.ruleTriggerEnabled()
	window, limit := proactiveMergeThresholds(prefs, rules, debounce)
	followupWindow, followupWait := prefs.quickFollowupTimings()
	followup := !rules && followupWait > 0 && window > followupWait &&
		r.recentGroupFollowup(event, firstNonEmpty(event.SelfID, cfg.BotAccount), time.Now(), followupWindow)
	r.routeParkMu.Lock()
	now := time.Now()
	park := r.routeParks[key]
	var parked []proactiveReplyCandidate
	if park != nil {
		parked = park.items
	}
	merged := mergeProactiveRouteCandidates(parked, candidates)
	evicted := evictedProactiveRouteCandidates(parked, merged)
	var deadline time.Time
	if window > 0 {
		deadline = now.Add(window)
	}
	if park != nil && !rules && window > 0 {
		deadline = park.started.Add(window)
	}
	// 重试的那条可能已经发出去一半，主人的消息要在自己那一轮生效：都当场评，等着的一起带上。
	routeNow := (window > 0 && !deadline.After(now)) || debounce <= 0 || !running || runCtx == nil || event.backlogProbe.Attempts > 1 || cfg.IsOwnerEvent(event) ||
		(limit > 0 && len(merged) >= limit)
	if routeNow {
		if park != nil {
			if park.timer != nil {
				park.timer.Stop()
			}
			delete(r.routeParks, key)
		}
		r.routeParkMu.Unlock()
		r.recordProactiveBatchEvicted(evicted)
		return false, merged
	}
	if park == nil {
		park = &proactiveRoutePark{started: now}
		if r.routeParks == nil {
			r.routeParks = map[string]*proactiveRoutePark{}
		}
		r.routeParks[key] = park
	}
	park.items = merged
	park.deadline = deadline
	if followup {
		park.advanceSenderLocked(event, now.Add(followupWait))
	}
	park.scheduleLocked(r, runCtx, key)
	r.routeParkMu.Unlock()
	r.recordProactiveBatchEvicted(evicted)
	return true, nil
}

// takeProactiveRoutePark 只取走同一发送者在等待批里的候选：
// 同一人刚发了铺垫/转发又立刻 @ 机器人时并进这一轮，避免重复作答；其他群友的等待
// 候选留在原批里照常走接话评分，既不漏判也不把别人（甚至 @ 其他人的）消息揉进当前轮。
func (r *Runtime) takeProactiveRoutePark(event MessageEvent) []proactiveReplyCandidate {
	if event.Kind != EventKindGroup || strings.TrimSpace(event.UserID) == "" {
		return nil
	}
	key := proactiveRouteParkKey(event)
	r.routeParkMu.Lock()
	defer r.routeParkMu.Unlock()
	var items []proactiveReplyCandidate
	if park := r.routeParks[key]; park != nil {
		delete(park.senderDeadlines, strings.TrimSpace(event.UserID))
		var remaining []proactiveReplyCandidate
		for _, item := range park.items {
			if strings.TrimSpace(item.Event.MessageID) == strings.TrimSpace(event.MessageID) {
				continue
			}
			if sameProactiveRouteSender(item.Event, event) {
				items = append(items, item)
				continue
			}
			remaining = append(remaining, item)
		}
		if len(remaining) == 0 {
			if park.timer != nil {
				park.timer.Stop()
			}
			delete(r.routeParks, key)
		} else {
			park.items = remaining
		}
	}
	if len(items) == 0 {
		return nil
	}
	return mergeProactiveRouteCandidates(nil, items)
}

func (r *Runtime) clearProactiveRouteParks() {
	r.routeParkMu.Lock()
	defer r.routeParkMu.Unlock()
	for key, park := range r.routeParks {
		if park.timer != nil {
			park.timer.Stop()
		}
		delete(r.routeParks, key)
	}
}

// flushProactiveRoutePark 是定时器到点（或会话里那一轮刚结束）后的那一次评分，评中了就在这里回复。
// 若同一批里多个不同发送者都在找机器人，按发送者拆成各自的回复，一个接一个地回。
func (r *Runtime) flushProactiveRoutePark(ctx context.Context, key string, expected *proactiveRoutePark, generation uint64) {
	defer recoverGoroutinePanic("proactive_route_debounce.flush")
	r.routeParkMu.Lock()
	park := r.routeParks[key]
	if park == nil || park != expected || park.generation != generation {
		r.routeParkMu.Unlock()
		return
	}
	if len(park.items) == 0 || ctx.Err() != nil {
		delete(r.routeParks, key)
		r.routeParkMu.Unlock()
		return
	}
	// 会话里有轮在跑：不评，等它放开回复权（雨夹雪的 ambientGate）。
	epoch, idle := r.sessionTurnIdleEpoch(key)
	if !idle {
		if park.timer != nil {
			park.timer.Stop()
			park.timer = nil
		}
		park.awaitingTurn = true
		r.routeParkMu.Unlock()
		return
	}
	candidates := park.takeDueLocked(time.Now())
	if len(park.items) == 0 {
		delete(r.routeParks, key)
	} else {
		park.scheduleLocked(r, ctx, key)
	}
	r.routeParkMu.Unlock()
	if len(candidates) == 0 {
		return
	}
	ctx, releaseSessionRun := r.trackSessionReplyRun(ctx, sessionKey(candidates[0].Event))
	defer releaseSessionRun()
	// 等的这几秒里，发送者可能刚被叫停。
	eligible := candidates[:0:0]
	for _, candidate := range candidates {
		if restriction, blocked := r.activeReplySuppression(candidate.Event, time.Now()); blocked {
			r.recordReplySuppressionBlocked(candidate.Event, restriction)
			continue
		}
		eligible = append(eligible, candidate)
	}
	if len(eligible) == 0 {
		return
	}
	latest := eligible[len(eligible)-1]
	// 等的这几秒里机器人可能被禁言了：生成出来也发不出去，不评也不生成。
	if reason, muted := r.botMutedForReply(latest.Event); muted {
		for _, candidate := range eligible {
			candidate.Event.routingReason = reason
			r.record(r.decisionEventRecord(candidate.Event, candidate.Text, "ignored_bot_muted"))
		}
		return
	}
	ctx = withLLMUsageContext(ctx, latest.Event)
	ctx = r.withDebugTraceContext(ctx, latest.Event)
	ctx = withContextBudgetCap(ctx, r.effectiveConfigForEvent(latest.Event).MaxContextTokens)
	if probe := latest.Event.backlogProbe; probe != nil && strings.TrimSpace(probe.ID) != "" {
		ctx = withOutboundTurn(ctx, probe.ID)
	}
	// 候选不是从入站 worker 一路走过来的，历史按现在重新取，等待期间的新消息也得看见。
	history, _ := r.sessionContextHistory(latest.Event)
	ctx = r.withIdentityPrivacyContext(ctx, latest.Event, history)
	event, text, allowed := r.resolveProactiveRoute(ctx, latest.Event, eligible)
	if !allowed {
		r.record(r.decisionEventRecord(event, text, "ignored"))
		r.recordProactiveBatchIgnored(eligible, event, "ignored")
		return
	}
	// 评分期间别的轮抢先跑了（或者正在跑）：它看得到这几条，结论作废，等它结束按新的
	// 历史再评一次，免得把它刚答过的再答一遍。
	turnCtx, releaseTurn, acquired := r.tryAcquireSessionTurnAt(ctx, key, epoch)
	if !acquired {
		if ctx.Err() == nil {
			r.deferProactiveRouteUntilTurnEnds(key, eligible)
		}
		return
	}
	defer releaseTurn()
	targets := proactiveRoutedTargets(event, text)
	r.recordProactiveBatchRoutedTargets(eligible, targets)
	for _, target := range targets {
		r.executeProactiveRouteTarget(turnCtx, latest.Event, target, history)
	}
}

// deferProactiveRouteUntilTurnEnds 把评过却作废的一批放回等待批，等会话里那一轮结束再评。
func (r *Runtime) deferProactiveRouteUntilTurnEnds(key string, candidates []proactiveReplyCandidate) {
	r.routeParkMu.Lock()
	park := r.routeParks[key]
	if park == nil {
		park = &proactiveRoutePark{started: time.Now()}
		if r.routeParks == nil {
			r.routeParks = map[string]*proactiveRoutePark{}
		}
		r.routeParks[key] = park
	}
	park.items = mergeProactiveRouteCandidates(candidates, park.items)
	// 如果仍有其他群友在等普通窗口，只让本次被打断的发送者在会话空闲时立即重评。
	now := time.Now()
	for _, candidate := range candidates {
		park.advanceSenderLocked(candidate.Event, now)
	}
	park.generation++
	if park.timer != nil {
		park.timer.Stop()
		park.timer = nil
	}
	park.awaitingTurn = true
	_, idle := r.sessionTurnIdleEpoch(key)
	r.routeParkMu.Unlock()
	if idle {
		// 抢先的那一轮已经结束，不会再有人叫醒这一批。
		r.wakeProactiveRouteAwaitingTurn(key)
	}
}

// wakeProactiveRouteAwaitingTurn 在会话放开回复权时评那批等着的（雨夹雪的 wakeAmbient）。
func (r *Runtime) wakeProactiveRouteAwaitingTurn(key string) {
	r.mu.RLock()
	runCtx, running := r.runCtx, r.running
	r.mu.RUnlock()
	r.routeParkMu.Lock()
	park := r.routeParks[key]
	if park == nil || !park.awaitingTurn {
		r.routeParkMu.Unlock()
		return
	}
	park.awaitingTurn = false
	park.generation++
	generation := park.generation
	r.routeParkMu.Unlock()
	if !running || runCtx == nil {
		return
	}
	go func() {
		defer recoverGoroutinePanic("proactive_route_debounce.wake")
		r.flushProactiveRoutePark(runCtx, key, park, generation)
	}()
}

func (r *Runtime) executeProactiveRouteTarget(baseCtx context.Context, batchLatest MessageEvent, target proactiveReplyCandidate, history []MessageEvent) {
	event, text := target.Event, target.Text
	ctx := r.rebindProactiveRoutedContext(baseCtx, batchLatest, event, history)
	event.replyHistory, event.replyHistoryLoaded = history, true
	markReplyStage(ctx, replyStageDecided, time.Now())
	r.recordProactiveReplyProcessing(event, text)
	ctx, release, err := r.acquireReplyTurn(ctx, event)
	if err != nil {
		event.routingReason = "主动回复在等待并发名额时被取消：" + err.Error()
		r.record(r.decisionEventRecord(event, text, "ignored"))
		return
	}
	defer release()
	if _, err := r.replyAndRecord(withInboundReplyTurnContext(ctx, event), event, text, "replied_proactive"); err != nil {
		log.Printf("diana parked proactive reply failed: %v", err)
	}
}

// launchExtraProactiveRouteTargets 在当场评分同时命中多个不同发送者时，为除主目标外
// 的其余发送者各自起独立回复轮次，保证每条消息拥有独立的回复引用、轨迹与事件状态。
func (r *Runtime) launchExtraProactiveRouteTargets(ctx context.Context, batchLatest MessageEvent, targets []proactiveReplyCandidate, history []MessageEvent) {
	if len(targets) == 0 {
		return
	}
	r.mu.RLock()
	running, runCtx := r.running, r.runCtx
	r.mu.RUnlock()
	if !running || runCtx == nil {
		return
	}
	// 继承原 ctx 上的 trace 起点（用于生成 proactive_route_selected 记录），但脱离单条
	// worker 请求的取消生命周期，改由运行时 runCtx 控制。
	baseCtx := runCtx
	if state := debugTraceFromContext(ctx); state != nil {
		baseCtx = context.WithValue(baseCtx, debugTraceContextKey{}, state)
	}
	for _, target := range targets {
		go func(target proactiveReplyCandidate) {
			defer recoverGoroutinePanic("proactive_route_debounce.extra_target")
			r.executeProactiveRouteTarget(baseCtx, batchLatest, target, history)
		}(target)
	}
}

func (r *Runtime) recordProactiveBatchEvicted(evicted []proactiveReplyCandidate) {
	for _, candidate := range evicted {
		event := candidate.Event
		event.routingReason = "等待接话判断期间群消息较多，这条移出等待批，已收入上下文历史"
		r.record(r.decisionEventRecord(event, candidate.Text, "ignored"))
	}
}

// rebindProactiveRoutedContext 在合并评分或积压批次把回复对象切到批里更早的消息时，
// 把原本绑在批尾消息上的调试轨迹、用量归属、出站幂等账本、预算上限和隐私代理一并
// 切到真正要回复的消息上，避免整轮 Agent 调用链和 SSE 进度推送落到批尾未回复消息名下。
func (r *Runtime) rebindProactiveRoutedContext(ctx context.Context, from, to MessageEvent, history []MessageEvent) context.Context {
	if strings.TrimSpace(to.MessageID) == "" || strings.TrimSpace(to.MessageID) == strings.TrimSpace(from.MessageID) {
		return ctx
	}
	ctx = withLLMUsageContext(ctx, to)
	ctx = r.rebindDebugTraceContext(ctx, from, to)
	ctx = withContextBudgetCap(ctx, r.effectiveConfigForEvent(to).MaxContextTokens)
	if probe := to.backlogProbe; probe != nil && strings.TrimSpace(probe.ID) != "" {
		ctx = withOutboundTurn(ctx, probe.ID)
	} else {
		ctx = context.WithValue(ctx, outboundTurnKey{}, (*outboundTurn)(nil))
	}
	if len(history) > 0 || identityPrivacyScopeFromContext(ctx) != nil {
		ctx = r.withIdentityPrivacyContext(ctx, to, history)
	}
	return ctx
}

// recordProactiveReplyProcessing 在防抖批次评中目标、即将进入 Agent 生成前把事件页的占位
// 从「排队等接话判断」（decision=pending，等待处理）切到「正在生成回复」（decision=processing，
// 处理中）。保持 outcome 为 merged_into_backlog_turn，
// 这样最终回复结果落库时照常覆写 outcome，且不会把晚到的异步写入覆盖掉最终结果。
func (r *Runtime) recordProactiveReplyProcessing(event MessageEvent, text string) {
	record := r.decisionEventRecord(event, text, "merged_into_backlog_turn")
	record.Decision = "processing"
	record.Handled = false
	if reason := strings.TrimSpace(event.routingReason); reason != "" {
		record.Reason = "已通过接话评分，正在生成回复（" + reason + "）"
	} else {
		record.Reason = "已通过接话评分，正在生成回复"
	}
	r.record(record)
}

// recordProactiveBatchIgnored 把同一批里其余几条的结果也落成「不回」。它们入站时先记了
// 「等待合并」的占位，整批评完决定不接话以后要是不改，事件页里就一直挂着「已合并」，
// 看上去像被并进了哪条回复。recorded 是结论已经记过的那条。
func (r *Runtime) recordProactiveBatchIgnored(batch []proactiveReplyCandidate, recorded MessageEvent, outcome string) {
	for _, candidate := range batch {
		if candidate.Event.MessageID == recorded.MessageID {
			continue
		}
		event := candidate.Event
		event.routingReason = "和这段时间的群消息一起做了接话评分，结论是不接话" + batchVerdictSuffix(recorded, event.MessageID)
		r.record(r.decisionEventRecord(event, candidate.Text, outcome))
	}
}

// batchVerdictSuffix 是同批某条消息自己那一条逐条结论；这条没单独判过（比如规则触发，或
// 合并评分格式无效）时退回指向整批结论所在的那条。
func batchVerdictSuffix(recorded MessageEvent, messageID string) string {
	if verdict := recorded.burstVerdicts[messageID]; verdict != "" {
		return "；这条逐条判断：" + verdict
	}
	return fmt.Sprintf("（整批的原因记在消息 %s 上）", recorded.MessageID)
}

// burstVerdictText 把逐条判断写成和整批结论同一种口径。判断模型给的理由带着题目里的
// 「[burst=k] 那条」，去掉以后读起来就是这条自己的结论。
func burstVerdictText(k int, directed bool, reason string) string {
	answer := "否"
	if directed {
		answer = "是"
	}
	text := "在跟机器人说话：" + answer
	reason = strings.TrimSpace(reason)
	for _, prefix := range []string{fmt.Sprintf("[burst=%d] 那条", k), fmt.Sprintf("[burst=%d]那条", k), fmt.Sprintf("burst=\"%d\" 那条", k)} {
		reason = strings.TrimSpace(strings.TrimPrefix(reason, prefix))
	}
	if reason != "" {
		text += "，" + reason
	}
	return text
}

// recordProactiveBatchRouted 是整批评完决定接话时，给 routed 以外那几条换掉「排队等接话判断」
// 的占位：跟着 routed 那一轮一起回的（backlogTurn）指向那条，没被选上的记成不回。
// 不换的话回复和调用链挂在别的消息上，这几条就一直挂着「还在等判断」。
func (r *Runtime) recordProactiveBatchRouted(batch []proactiveReplyCandidate, routed MessageEvent) {
	r.recordProactiveBatchRoutedTargets(batch, []proactiveReplyCandidate{{Event: routed}})
}

func (r *Runtime) recordProactiveBatchRoutedTargets(batch []proactiveReplyCandidate, targets []proactiveReplyCandidate) {
	primarySet := make(map[string]bool, len(targets))
	joinedTo := make(map[string]string)
	targetIDs := make([]string, 0, len(targets))
	verdicts := map[string]string{}
	for _, target := range targets {
		for id, text := range target.Event.burstVerdicts {
			verdicts[id] = text
		}
		id := strings.TrimSpace(target.Event.MessageID)
		if id != "" {
			primarySet[id] = true
			targetIDs = append(targetIDs, id)
		}
		for _, candidate := range target.Event.backlogTurn {
			if cid := strings.TrimSpace(candidate.Event.MessageID); cid != "" {
				joinedTo[cid] = id
			}
		}
	}
	targetDesc := strings.Join(targetIDs, "、")
	for _, candidate := range batch {
		id := strings.TrimSpace(candidate.Event.MessageID)
		if primarySet[id] {
			continue
		}
		event := candidate.Event
		verdict := ""
		if text := verdicts[id]; text != "" {
			verdict = "；这条逐条判断：" + text
		}
		if parentID := joinedTo[id]; parentID != "" {
			event.routingReason = proactiveBatchJoinedReason(parentID) + verdict
			r.record(r.decisionEventRecord(event, candidate.Text, "merged_into_backlog_turn"))
			continue
		}
		event.routingReason = fmt.Sprintf("和这段时间的群消息一起做了接话评分，这一批选了消息 %s 来回，这条没被选上，不单独回", targetDesc) + verdict
		r.record(r.decisionEventRecord(event, candidate.Text, "ignored"))
	}
}

// recordProactiveBatchJoined 是直接叫机器人的消息把等待批接走时，给接走的几条换掉占位。
func (r *Runtime) recordProactiveBatchJoined(batch []proactiveReplyCandidate, target MessageEvent) {
	for _, candidate := range batch {
		event := candidate.Event
		event.routingReason = proactiveBatchJoinedReason(target.MessageID) + "；那条直接叫了机器人，这几条不再单独评分"
		r.record(r.decisionEventRecord(event, candidate.Text, "merged_into_backlog_turn"))
	}
}

func proactiveBatchJoinedReason(targetMessageID string) string {
	return fmt.Sprintf("并进了消息 %s 那一轮一起处理，回没回、回了什么看那条", targetMessageID)
}

func proactiveRoutedTargets(primary MessageEvent, primaryText string) []proactiveReplyCandidate {
	peers := append([]proactiveReplyCandidate(nil), primary.burstPeers...)
	primary.burstPeers = nil
	return append(peers, proactiveReplyCandidate{Event: primary, Text: primaryText})
}

const maxProactiveRouteBatchImages = 4

// collectProactiveRouteMedia 按 llmMessageFromEventWithImageDetail 的实际顺序（current 自身图片 →
// current 引用图 → [burst=1]..[burst=k] 的图片）收集本批附加图片 URL 与对应标注，最多保留最近的 4 张，
// 避免群里连刷十几张图拖慢路由评分。
func collectProactiveRouteMedia(candidates []proactiveReplyCandidate) ([]string, []string) {
	if len(candidates) == 0 {
		return nil, nil
	}
	latest := candidates[len(candidates)-1].Event
	var labels []string
	currentURLs := availableImageURLs(latest.Segments)
	for range currentURLs {
		labels = append(labels, fmt.Sprintf("图%d=[current] 的图片", len(labels)+1))
	}
	if latest.Quoted != nil {
		for range availableImageURLs(latest.Quoted.Segments) {
			labels = append(labels, fmt.Sprintf("图%d=[current] 引用消息的图片", len(labels)+1))
		}
	}
	remaining := maxProactiveRouteBatchImages - len(labels)
	if remaining <= 0 || len(candidates) <= 1 {
		return nil, labels
	}
	type burstMedia struct {
		burstIndex int
		url        string
	}
	var burstItems []burstMedia
	for i := 0; i+1 < len(candidates); i++ {
		for _, url := range availableImageURLs(candidates[i].Event.Segments) {
			burstItems = append(burstItems, burstMedia{burstIndex: i + 1, url: url})
		}
	}
	if len(burstItems) > remaining {
		burstItems = burstItems[len(burstItems)-remaining:]
	}
	extraURLs := make([]string, 0, len(burstItems))
	for _, item := range burstItems {
		extraURLs = append(extraURLs, item.url)
		labels = append(labels, fmt.Sprintf("图%d=[burst=%d] 的图片", len(labels)+1, item.burstIndex))
	}
	return extraURLs, labels
}

// resolveChatInTargetIndex 把路由返回的 chat_in.target（如 "burst_1"、"burst=1"、"1" 或消息 ID）
// 解析为 burst 切片下标；指向 current、留空或无法匹配时返回 -1（沿用 current）。
func resolveChatInTargetIndex(target string, burst []proactiveReplyCandidate, current MessageEvent) int {
	raw := strings.TrimSpace(target)
	if raw == "" || strings.EqualFold(raw, "current") || raw == strings.TrimSpace(current.MessageID) {
		return -1
	}
	normalized := strings.ToLower(strings.Trim(strings.TrimPrefix(raw, "#"), "[]"))
	for _, prefix := range []string{"burst_", "burst=", "burst "} {
		if strings.HasPrefix(normalized, prefix) {
			normalized = strings.Trim(strings.TrimPrefix(normalized, prefix), `"' `)
			break
		}
	}
	if idx, err := strconv.Atoi(normalized); err == nil && idx >= 1 && idx <= len(burst) {
		return idx - 1
	}
	for i, candidate := range burst {
		if id := strings.TrimSpace(candidate.Event.MessageID); id != "" && (id == raw || id == strings.TrimPrefix(raw, "#")) {
			return i
		}
	}
	return -1
}

// splitBurstReplies 按逐条判断挑出这一轮要回的消息：[burst=k] 那几条判为在跟机器人说话的，加上
// 当前消息放行的（若仅因闲聊分放行且 chat_in.target 指向前面某条 [burst=k]，则以该条为闲聊插话目标，
// 不被后面插进来的无关尾条带偏）。同一个发送者的多条连发合为一轮（以该发送者最新那条为回复对象、
// 其余挂在 burstTargets）；不同发送者的命中消息拆成各自独立的回复目标（挂在 burstPeers），避免在一轮里
// 靠模型手写拆条和引用 ID 导致回错人或迹线混在一起。判否的不跟进来。
func (r *Runtime) splitBurstReplies(current MessageEvent, currentText string, burst []proactiveReplyCandidate, ratings participationRatings, currentAllowed bool) (MessageEvent, string, []proactiveReplyCandidate, bool) {
	type selectedItem struct {
		candidate proactiveReplyCandidate
		chatIn    bool
		label     string
	}
	var selected []selectedItem
	var notes []string
	directedPicked := map[int]bool{}
	verdicts := make(map[string]string, len(burst))
	for i, candidate := range burst {
		verdict := ratings.Burst[i+1]
		directed := verdict.Directed != nil && *verdict.Directed
		text := burstVerdictText(i+1, directed, verdict.Reason)
		notes = append(notes, fmt.Sprintf("连发%d %s", i+1, text))
		if id := strings.TrimSpace(candidate.Event.MessageID); id != "" {
			verdicts[id] = text
		}
		if !directed {
			continue
		}
		directedPicked[i] = true
		selected = append(selected, selectedItem{candidate: candidate})
	}
	chatInTargetIdx := -1
	if currentAllowed && current.chatInReply {
		chatInTargetIdx = resolveChatInTargetIndex(ratings.ChatIn.Target, burst, current)
		if chatInTargetIdx >= 0 && !directedPicked[chatInTargetIdx] {
			notes = append(notes, fmt.Sprintf("闲聊目标 连发%d", chatInTargetIdx+1))
			selected = append(selected, selectedItem{
				candidate: burst[chatInTargetIdx],
				chatIn:    true,
				label:     fmt.Sprintf("burst_%d", chatInTargetIdx+1),
			})
		} else if chatInTargetIdx < 0 {
			selected = append(selected, selectedItem{candidate: proactiveReplyCandidate{Event: current, Text: currentText}, chatIn: true})
		}
	} else if currentAllowed {
		selected = append(selected, selectedItem{candidate: proactiveReplyCandidate{Event: current, Text: currentText}})
	}
	summary := "；合并评分逐条：" + strings.Join(notes, "，")
	if len(selected) == 0 {
		current.routingReason += summary
		current.burstVerdicts = verdicts
		return current, currentText, []proactiveReplyCandidate{{Event: current, Text: currentText}}, false
	}

	type senderGroup struct {
		key     string
		lastPos int
		items   []selectedItem
	}
	groupIndex := map[string]int{}
	var groups []senderGroup
	for i, item := range selected {
		key := strings.TrimSpace(item.candidate.Event.UserID)
		if key == "" {
			key = fmt.Sprintf("__anon_%d", i)
		}
		if idx, ok := groupIndex[key]; ok {
			groups[idx].items = append(groups[idx].items, item)
			groups[idx].lastPos = i
			continue
		}
		groupIndex[key] = len(groups)
		groups = append(groups, senderGroup{key: key, lastPos: i, items: []selectedItem{item}})
	}
	// 按每个发送者组里最新一条的顺序排列，让包含最新选中消息（尤其是 current）的组排在最后作为主返回对象。
	sort.Slice(groups, func(i, j int) bool { return groups[i].lastPos < groups[j].lastPos })
	groupedTargets := make([]proactiveReplyCandidate, 0, len(groups))
	for _, group := range groups {
		primaryItem := group.items[len(group.items)-1]
		event := primaryItem.candidate.Event
		if event.MessageID != current.MessageID {
			if primaryItem.chatIn {
				event.proactiveReply, event.chatInReply, event.routingDirected = true, true, false
				event.routingReason = current.routingReason
				if primaryItem.label != "" {
					event.routingReason += "（闲聊命中 " + primaryItem.label + "）"
				}
			} else {
				// 回复对象换成了判为在叫机器人的连发：它是被点名的，不是闲聊插话。
				event.proactiveReply, event.chatInReply, event.routingDirected = true, false, true
				event.routingReason = "合并评分里这条在跟机器人说话"
			}
		}
		event.routingReason += summary
		event.burstVerdicts = verdicts
		event.burstSplit = true
		var targets []proactiveReplyCandidate
		for _, item := range group.items[:len(group.items)-1] {
			targets = append(targets, item.candidate)
		}
		event.burstTargets = targets
		groupedTargets = append(groupedTargets, proactiveReplyCandidate{Event: event, Text: primaryItem.candidate.Text})
	}
	primary := groupedTargets[len(groupedTargets)-1]
	event := primary.Event
	if len(groupedTargets) > 1 {
		event.burstPeers = append([]proactiveReplyCandidate(nil), groupedTargets[:len(groupedTargets)-1]...)
	}
	return event, primary.Text, []proactiveReplyCandidate{{Event: event, Text: primary.Text}}, true
}

// 单独唤醒已经命中直接触发，不交给闲聊模型。用发送者键隔离同群的不同人，
// 和评分批共用停止、清上下文时的定时器清理。
func (r *Runtime) parkBareWake(event MessageEvent, text string) bool {
	key := directReplyMergeKey(event)
	if key == "" || event.backlogProbe.Attempts > 1 || event.Quoted != nil || len(event.backlogTurn) > 0 {
		return false
	}
	for _, seg := range event.Segments {
		if seg.Type != "text" && seg.Type != "at" {
			return false
		}
	}
	cfg := r.effectiveConfigForEvent(event)
	if !cfg.ruleTriggerEnabled() && cfg.participationPreferences().MergeDisabled {
		return false
	}
	if !bareWakeMention(event, text, firstNonEmpty(event.SelfID, cfg.BotAccount), cfg.GroupTriggers) ||
		!r.shouldHandleChatTrigger(event, text) || !r.burstChatMessage(event, text) {
		return false
	}
	r.mu.RLock()
	ctx, running, fallback := r.runCtx, r.running, r.proactiveRouteDebounce
	r.mu.RUnlock()
	if !running || ctx == nil || fallback <= 0 {
		return false
	}
	r.routeParkMu.Lock()
	defer r.routeParkMu.Unlock()
	if r.routeParks == nil {
		r.routeParks = make(map[string]*proactiveRoutePark)
	}
	// 同一人前面还有待评的消息，直接把它们接走，避免同时启动两轮。
	if pending := r.routeParks[proactiveRouteParkKey(event)]; pending != nil {
		for _, item := range pending.items {
			if sameProactiveRouteSender(event, item.Event) {
				return false
			}
		}
	}
	if r.routeParks[key] != nil {
		return false
	}
	park := &proactiveRoutePark{items: []proactiveReplyCandidate{{Event: event, Text: text}}}
	r.routeParks[key] = park
	park.timer = time.AfterFunc(min(shortMessageWait, fallback), func() {
		defer recoverGoroutinePanic("bare_wake.flush")
		r.routeParkMu.Lock()
		if r.routeParks[key] != park {
			r.routeParkMu.Unlock()
			return
		}
		delete(r.routeParks, key)
		r.routeParkMu.Unlock()
		r.replyToBareWake(ctx, event, text)
	})
	return true
}

func (r *Runtime) takeBareWake(event MessageEvent, handled bool) []proactiveReplyCandidate {
	key := directReplyMergeKey(event)
	r.routeParkMu.Lock()
	park := r.routeParks[key]
	r.routeParkMu.Unlock()
	if park == nil {
		return nil
	}
	cfg := r.effectiveConfigForEvent(event)
	if !r.admits(cfg, event) || (!handled && (event.Quoted != nil || eventHasSegmentType(event, "reply") || mentionsSomeoneElseFor(event, firstNonEmpty(event.SelfID, cfg.BotAccount)))) {
		return nil
	}
	wake := park.items[0].Event
	if event.Time > 0 && event.Time < wake.Time || event.MessageID == wake.MessageID {
		return nil
	}
	r.routeParkMu.Lock()
	defer r.routeParkMu.Unlock()
	if r.routeParks[key] != park {
		return nil
	}
	park.timer.Stop()
	delete(r.routeParks, key)
	return park.items
}

func (r *Runtime) replyToBareWake(ctx context.Context, event MessageEvent, text string) {
	ctx, done := r.trackSessionReplyRun(ctx, sessionKey(event))
	defer done()
	ctx, release, err := r.acquireReplyTurn(ctx, event)
	if err != nil || ctx.Err() != nil {
		release()
		return
	}
	defer release()
	_, muted := r.botMutedForReply(event)
	_, blocked := r.activeReplySuppression(event, time.Now())
	if muted || blocked || !r.shouldHandle(event, text) || r.groupModelQuotaExceeded(ctx, event).Exceeded {
		event.routingReason = "等待补充后已不满足回复条件"
		r.record(r.decisionEventRecord(event, text, "ignored"))
		return
	}
	event.replyHistory, _ = r.sessionContextHistory(event)
	event.replyHistoryLoaded = true
	ctx = r.withIdentityPrivacyContext(ctx, event, event.replyHistory)
	ctx = r.withDebugTraceContext(withLLMUsageContext(ctx, event), event)
	ctx = withContextBudgetCap(ctx, r.effectiveConfigForEvent(event).MaxContextTokens)
	ctx = withOutboundTurn(ctx, event.backlogProbe.ID)
	if _, err := r.replyAndRecord(withInboundReplyTurnContext(ctx, event), event, text, "replied"); err != nil {
		log.Printf("diana bare wake reply failed: %v", err)
	}
}
