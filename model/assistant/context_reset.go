package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	controlMessageRetention = 15 * time.Minute
	controlMessagePruneCap  = 512
)

var errSessionResetAborted = errors.New("diana: reply turn aborted by /new session reset")

type outboundContextRememberKey struct{}

func withoutOutboundContextRemember(ctx context.Context) context.Context {
	return context.WithValue(ctx, outboundContextRememberKey{}, false)
}

func outboundContextRememberEnabled(ctx context.Context) bool {
	if enabled, ok := ctx.Value(outboundContextRememberKey{}).(bool); ok {
		return enabled
	}
	return true
}

// ContextHistoryStore separates automatic prompt history from the searchable
// archive. ResetContextHistory must commit the reset before reporting success.
type ContextHistoryStore interface {
	ResetContextHistory(ctx context.Context, session string, at time.Time) error
	ListContextMessageEvents(ctx context.Context, session string, limit int) ([]MessageEvent, error)
}

// InboundSessionResetStore drops not-yet-started queued inbound items for a
// session when /new or /stop clears pending turns.
type InboundSessionResetStore interface {
	CancelSessionPendingInboundEvents(ctx context.Context, session string, at time.Time) error
}

func listContextMessageEvents(ctx context.Context, store MessageHistoryStore, session string, limit int) ([]MessageEvent, error) {
	if scoped, ok := store.(ContextHistoryStore); ok {
		return scoped.ListContextMessageEvents(ctx, session, limit)
	}
	return store.ListRecentMessageEvents(ctx, session, limit)
}

func controlMessageMapKey(session, messageID string) string {
	session = strings.TrimSpace(session)
	messageID = strings.TrimSpace(messageID)
	if session == "" || messageID == "" {
		return ""
	}
	return session + "\x00" + messageID
}

func (r *Runtime) pruneControlMessagesLocked(now time.Time) {
	if len(r.controlMessageSeen) <= controlMessagePruneCap {
		return
	}
	for key, seenAt := range r.controlMessageSeen {
		if now.Sub(seenAt) > controlMessageRetention {
			delete(r.controlMessageSeen, key)
		}
	}
}

func (r *Runtime) claimControlMessageID(session, messageID string) bool {
	key := controlMessageMapKey(session, messageID)
	if key == "" {
		return true
	}
	now := time.Now()
	r.sessionControlMu.Lock()
	defer r.sessionControlMu.Unlock()
	if r.controlMessageSeen == nil {
		r.controlMessageSeen = map[string]time.Time{}
	}
	r.pruneControlMessagesLocked(now)
	if seenAt, exists := r.controlMessageSeen[key]; exists && now.Sub(seenAt) <= controlMessageRetention {
		return false
	}
	r.controlMessageSeen[key] = now
	return true
}

func (r *Runtime) markConsumedControlMessageID(session, messageID string) {
	key := controlMessageMapKey(session, messageID)
	if key == "" {
		return
	}
	now := time.Now()
	r.sessionControlMu.Lock()
	defer r.sessionControlMu.Unlock()
	if r.controlMessageSeen == nil {
		r.controlMessageSeen = map[string]time.Time{}
	}
	r.pruneControlMessagesLocked(now)
	r.controlMessageSeen[key] = now
}

func (r *Runtime) isConsumedControlMessage(event MessageEvent) bool {
	key := controlMessageMapKey(sessionKey(event), event.MessageID)
	if key == "" {
		return false
	}
	now := time.Now()
	r.sessionControlMu.Lock()
	defer r.sessionControlMu.Unlock()
	seenAt, ok := r.controlMessageSeen[key]
	return ok && now.Sub(seenAt) <= controlMessageRetention
}

// trackSessionReplyRun 登记本会话一轮正在运行的生成/工具上下文，供 /new 或 /stop 立即中断。
func (r *Runtime) trackSessionReplyRun(ctx context.Context, session string) (context.Context, func()) {
	session = strings.TrimSpace(session)
	if r == nil || session == "" {
		return ctx, func() {}
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	r.sessionControlMu.Lock()
	if r.sessionRuns == nil {
		r.sessionRuns = map[string]map[uint64]context.CancelCauseFunc{}
	}
	r.sessionRunSeq++
	id := r.sessionRunSeq
	bucket := r.sessionRuns[session]
	if bucket == nil {
		bucket = map[uint64]context.CancelCauseFunc{}
		r.sessionRuns[session] = bucket
	}
	bucket[id] = cancel
	r.sessionControlMu.Unlock()
	return runCtx, func() {
		r.sessionControlMu.Lock()
		if current := r.sessionRuns[session]; current != nil {
			delete(current, id)
			if len(current) == 0 {
				delete(r.sessionRuns, session)
			}
		}
		r.sessionControlMu.Unlock()
		cancel(nil)
	}
}

func (r *Runtime) abortSessionRuns(session string) int {
	session = strings.TrimSpace(session)
	if r == nil || session == "" {
		return 0
	}
	var cancels []context.CancelCauseFunc
	r.sessionControlMu.Lock()
	for _, cancel := range r.sessionRuns[session] {
		cancels = append(cancels, cancel)
	}
	delete(r.sessionRuns, session)
	r.sessionControlMu.Unlock()
	for _, cancel := range cancels {
		cancel(errSessionResetAborted)
	}
	return len(cancels)
}

func (r *Runtime) clearSessionPendingTurns(session string) int {
	session = strings.TrimSpace(session)
	if r == nil || session == "" {
		return 0
	}
	cleared := 0

	r.backlogMu.Lock()
	cleared += len(r.backlogMessages[session])
	delete(r.backlogMessages, session)
	r.backlogMu.Unlock()

	r.routeParkMu.Lock()
	for key, park := range r.routeParks {
		if key == session || strings.HasPrefix(key, session+"|profile:") {
			if park != nil {
				cleared += len(park.items)
				if park.timer != nil {
					park.timer.Stop()
				}
			}
			delete(r.routeParks, key)
		}
	}
	for key, flights := range r.routeFlights {
		if key == session || strings.HasPrefix(key, session+"|profile:") {
			for _, flight := range flights {
				if flight != nil && !flight.committed && !flight.taken {
					flight.taken = true
					cleared++
				}
			}
		}
	}
	r.routeParkMu.Unlock()

	type pendingHandoffItem struct {
		inboundID  string
		event      MessageEvent
		absorberID string
	}
	var handoffs []pendingHandoffItem
	mergePrefix := session + "|profile:"
	r.replyInterruptMu.Lock()
	for key, active := range r.activeDirectReplies {
		if strings.HasPrefix(key, mergePrefix) {
			if active != nil {
				active.decideLocked(false)
			}
			delete(r.activeDirectReplies, key)
		}
	}
	for key, turns := range r.senderTurns {
		if !strings.HasPrefix(key, mergePrefix) {
			continue
		}
		for _, turn := range turns {
			if turn == nil {
				continue
			}
			if turn.live && turn.turnID != "" && r.liveAbsorbers != nil {
				if count := r.liveAbsorbers[turn.turnID] - 1; count <= 0 {
					delete(r.liveAbsorbers, turn.turnID)
				} else {
					r.liveAbsorbers[turn.turnID] = count
				}
				turn.live = false
			}
			if turn.supersededBy != "" && !turn.final {
				handoffs = append(handoffs, pendingHandoffItem{
					inboundID:  turn.inboundID,
					event:      turn.event,
					absorberID: turn.absorberID,
				})
			}
			turn.final = true
			turn.absorbed = nil
		}
		delete(r.senderTurns, key)
	}
	for key := range r.latestDirectedInbound {
		if strings.HasPrefix(key, mergePrefix) {
			delete(r.latestDirectedInbound, key)
		}
	}
	r.replyInterruptMu.Unlock()

	if handoffStore := r.inboundHandoffStore(); handoffStore != nil {
		for _, item := range handoffs {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = handoffStore.FinalizeInboundHandoff(ctx, InboundHandoffRef{ID: item.inboundID, Event: item.event}, item.absorberID)
			cancel()
		}
	}

	r.mu.RLock()
	inboundStore, _ := r.inboundStore.(InboundSessionResetStore)
	sameAsMessageStore := r.inboundStore != nil && any(r.inboundStore) == any(r.messageStore)
	r.mu.RUnlock()
	if inboundStore != nil && !sameAsMessageStore {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = inboundStore.CancelSessionPendingInboundEvents(ctx, session, time.Now())
		cancel()
	}
	return cleared
}

// resetSession 完整执行 /new 会话重置：
// 1) 校验非 stopping / busy；
// 2) 中断本会话在途回复与打字指示器、取消后台子代理、清空待处理队列与连发暂存；
// 3) 推进会话上下文代次并清空所有内存上下文缓存；
// 4) 重置本会话工作区容器与挂载卷。
func (r *Runtime) resetSession(event MessageEvent, workspace bool) (string, error) {
	session := sessionKey(event)
	if strings.TrimSpace(session) == "" {
		return "failed", errors.New("session reset requires a session")
	}

	r.mu.RLock()
	stopping := r.runCtx != nil && r.runCtx.Err() != nil
	r.mu.RUnlock()
	if stopping {
		return "stopping", errors.New("runtime is stopping")
	}

	r.sessionControlMu.Lock()
	if r.sessionResetting == nil {
		r.sessionResetting = map[string]bool{}
	}
	if r.sessionResetting[session] {
		r.sessionControlMu.Unlock()
		return "busy", errors.New("session reset already in progress")
	}
	r.sessionResetting[session] = true
	r.sessionControlMu.Unlock()
	defer func() {
		r.sessionControlMu.Lock()
		delete(r.sessionResetting, session)
		r.sessionControlMu.Unlock()
	}()

	r.abortSessionRuns(session)
	r.cancelAllSessionSubagentTasks(session)
	r.clearSessionPendingTurns(session)

	if err := r.clearSessionHistory(event); err != nil {
		return "failed", err
	}
	if workspace {
		if err := r.resetSessionBox(event); err != nil {
			return "failed", err
		}
	}
	return "ok", nil
}

func (r *Runtime) clearSessionHistory(event MessageEvent) error {
	session := sessionKey(event)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.messageStore != nil {
		store, ok := r.messageStore.(ContextHistoryStore)
		if !ok {
			return fmt.Errorf("message history store does not support context reset")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := store.ResetContextHistory(ctx, session, time.Now())
		cancel()
		if err != nil {
			return err
		}
	}
	delete(r.history, session)
	delete(r.contextSummaries, session)
	delete(r.contextSummaryMarks, session)
	delete(r.historyWindowAnchors, session)
	for key, buffer := range r.groupPromptHistory {
		if buffer.Session == session {
			delete(r.groupPromptHistory, key)
		}
	}
	for key, state := range r.groupPromptSessions {
		if state.session == session {
			delete(r.historyWindowAnchors, key)
			state.mu.Lock()
			state.invalidated = true
			state.mu.Unlock()
			delete(r.groupPromptSessions, key)
		}
	}
	delete(r.recentClaimSources, session)
	r.transcriptTurns.dropSession(session)
	for key := range r.agentCarryovers {
		if strings.HasPrefix(key, session+"\x00") {
			delete(r.agentCarryovers, key)
		}
	}
	r.replyTurnMu.Lock()
	defer r.replyTurnMu.Unlock()
	for key := range r.replyTurns {
		if strings.HasPrefix(key, session+"\x00") {
			delete(r.replyTurns, key)
		}
	}
	return nil
}
