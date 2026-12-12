// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
)

// 接进正在跑那一轮的消息（steer，见 session_turn_gate.go）的结算和落库。
//
// 接进去的那一刻它还没被回答：可能被这一轮取进提示词、可能没赶上由补答那一轮回答，
// 而这两轮都可能出错、模型不说话、被停掉，进程也可能在中间重启。以前接进去就以
// steered_into_turn 落终态，之后只靠内存，这几种情况都会把消息静默吞掉。
//
// 现在和同一个人连发的交接（sender_burst.go、inbound_handoff.go）同一个原则：
// 最多多回一条，误吞一条该回的消息才是事故。
//   - 入站 worker 收尾时只记成待定（steered_into_turn_pending，落库状态 steer_pending），
//     不占名额、不等；
//   - 取走它的那一轮、或补答那一轮收尾时结算：至少有一条模型回复真的发出去了，落定
//     （steered_into_turn）；否则撤销，入站队列把它重新排进去，自己回答；
//   - 进程重启后内存没了，巡检把本进程不认识的待定行放回队列。
//
// 结果和落库状态都和连发交接分开（inbound_queue.go 里 inboundOutcomeSteeredIntoTurn 的
// 注释说明了原因）。落库只写 handoff_state / handoff_at，不碰 superseded_by：后者是发送
// 闸门拦截被并走消息的依据，接进来的消息重新排队自己回答时不能被它拦下。
const (
	// inboundOutcomeSteeredPending 是接进正在跑的那一轮、还没落定的那条消息的结果。
	inboundOutcomeSteeredPending = "steered_into_turn_pending"
	inboundSteerSweepLimit       = 100
)

// InboundSteerStore 持久化接入消息的待定状态。全部按入站事件 ID 定位。
type InboundSteerStore interface {
	// CompleteInboundSteer 是接进去那条消息在入站队列里的收尾：落 steered_into_turn_pending
	// 并记成待定。
	CompleteInboundSteer(ctx context.Context, id string, leaseOwner string) error
	// FinalizeInboundSteer 在答到它的那一轮真的回出去之后落定。不是待定的不改。
	FinalizeInboundSteer(ctx context.Context, id string) error
	// ReleaseInboundSteer 撤销待定，把那一行重新排进队列（提高优先级）。不是待定的不改，
	// requeued 为假。
	ReleaseInboundSteer(ctx context.Context, id string) (requeued bool, err error)
	// ListPendingInboundSteers 列出待定的接入消息。
	ListPendingInboundSteers(ctx context.Context, limit int) ([]InboundHandoffRef, error)
}

type steerState int

const (
	steerPending steerState = iota
	steerFinal
	steerReleased
)

// steeredMessage 是接进正在跑那一轮的一条消息。
type steeredMessage struct {
	candidate proactiveReplyCandidate
	// inboundID 是它在入站队列里的事件 ID；空的说明不是从入站 worker 来的，没有可落库的行。
	inboundID string
	// redispatched 表示这是没有队列可重排时在进程内补答过一次的，再失败不再补。
	redispatched bool

	// mu 把入站 worker 的收尾和结算排成先后：两边都是「看状态、写库」，交错了会把
	// 已经落定的写回待定（多回一条），或者把撤销的写成待定（等巡检才放回）。
	mu    sync.Mutex
	state steerState
	// completed 表示入站 worker 已经写下这条的收尾。
	completed bool
}

func steeredCandidates(items []*steeredMessage) []proactiveReplyCandidate {
	out := make([]proactiveReplyCandidate, 0, len(items))
	for _, item := range items {
		out = append(out, item.candidate)
	}
	return out
}

// splitQueuedSteers 分出入站队列能兜底重排的那几条（durable 表示队列支持接入消息落库）。
func splitQueuedSteers(items []*steeredMessage, durable bool) (inMemory, queued []*steeredMessage) {
	for _, item := range items {
		if durable && item.inboundID != "" {
			queued = append(queued, item)
		} else {
			inMemory = append(inMemory, item)
		}
	}
	return inMemory, queued
}

type inboundQueueItemIDKey struct{}

// withInboundQueueItemID 标记这条消息正由入站 worker 处理、事件 ID 是 id：worker 收尾时
// 会按这个 ID 写接入消息的待定状态。
func withInboundQueueItemID(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, inboundQueueItemIDKey{}, id)
}

func inboundQueueItemID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(inboundQueueItemIDKey{}).(string)
	return id
}

// steerSettlement 收着这一轮要负责结算的接入消息：Agent 跑完时取走的那些，或者补答
// 那一轮一开始就带着的那些。replyAndRecord 收尾时按这一轮回没回出去结算。
type steerSettlement struct {
	owner string
	mu    sync.Mutex
	items []*steeredMessage
}

type steerSettlementKey struct{}

// withSteerSettlement 给这一轮挂上结算表。ctx 上已经有同一条消息的（补答那一轮由
// replySteerLeftovers 预先挂好）就沿用。
func withSteerSettlement(ctx context.Context, event MessageEvent) (context.Context, *steerSettlement) {
	owner := strings.TrimSpace(event.MessageID)
	if existing := steerSettlementFromContext(ctx); existing != nil && existing.owner == owner {
		return ctx, existing
	}
	settlement := &steerSettlement{owner: owner}
	return context.WithValue(ctx, steerSettlementKey{}, settlement), settlement
}

func steerSettlementFromContext(ctx context.Context) *steerSettlement {
	if ctx == nil {
		return nil
	}
	settlement, _ := ctx.Value(steerSettlementKey{}).(*steerSettlement)
	return settlement
}

func (s *steerSettlement) add(items ...*steeredMessage) {
	if s == nil || len(items) == 0 {
		return
	}
	s.mu.Lock()
	s.items = append(s.items, items...)
	s.mu.Unlock()
}

func (s *steerSettlement) take() []*steeredMessage {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.items
	s.items = nil
	return items
}

func (r *Runtime) inboundSteerStore() InboundSteerStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.inboundStore.(InboundSteerStore)
	return store
}

// settleSteered 在答它们的那一轮收尾时结算：回出去了落定，否则撤销。口径和连发交接
// 一样：至少一条模型回复确认送达且这一轮正常答完，或者已经发出但确认不了（不能重发）。
func (r *Runtime) settleSteered(ctx context.Context, event MessageEvent, settlement *steerSettlement) {
	items := settlement.take()
	if len(items) == 0 {
		return
	}
	if r.senderTurnAnswered(event) {
		r.finalizeSteered(ctx, items)
		return
	}
	log.Printf("diana session steer: turn %s did not answer %d steered message(s); handing them back", strings.TrimSpace(event.MessageID), len(items))
	r.releaseSteered(ctx, items)
}

// senderTurnAnswered 报告这一轮是不是真的回出去了（见 settleSenderBurst 的同一口径）。
func (r *Runtime) senderTurnAnswered(event MessageEvent) bool {
	r.replyInterruptMu.Lock()
	defer r.replyInterruptMu.Unlock()
	turn := r.senderTurnLocked(directReplyMergeKey(event), strings.TrimSpace(event.MessageID))
	return turn != nil && ((turn.delivered && turn.replyComplete) || turn.deliveryUnconfirmed)
}

func (r *Runtime) finalizeSteered(ctx context.Context, items []*steeredMessage) {
	store := r.inboundSteerStore()
	for _, item := range items {
		item.mu.Lock()
		if item.state != steerPending {
			item.mu.Unlock()
			continue
		}
		item.state = steerFinal
		durable := store != nil && item.inboundID != ""
		if durable && item.completed {
			storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			if err := store.FinalizeInboundSteer(storeCtx, item.inboundID); err != nil {
				log.Printf("diana finalize steered inbound failed: %v", err)
			}
			cancel()
		}
		// 入站 worker 还没收尾的，留着登记让它看到已经落定。
		forget := item.completed || !durable
		item.mu.Unlock()
		if forget {
			r.forgetSteer(item)
		}
	}
}

// releaseSteered 撤销没答到的接入消息。有入站队列的重新排队（worker 还没收尾的，由它
// 收尾时直接重排）；没有队列的在进程内补答一次。
func (r *Runtime) releaseSteered(ctx context.Context, items []*steeredMessage) {
	store := r.inboundSteerStore()
	requeued := false
	var redo []*steeredMessage
	for _, item := range items {
		item.mu.Lock()
		if item.state != steerPending {
			item.mu.Unlock()
			continue
		}
		item.state = steerReleased
		durable := store != nil && item.inboundID != ""
		if durable && item.completed {
			storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			again, err := store.ReleaseInboundSteer(storeCtx, item.inboundID)
			cancel()
			if err != nil {
				// 行还是待定，巡检会放回去。
				log.Printf("diana release steered inbound failed: %v", err)
			}
			requeued = requeued || again
		}
		if !durable && !item.redispatched {
			redo = append(redo, &steeredMessage{candidate: item.candidate, redispatched: true})
		}
		forget := item.completed || !durable
		item.mu.Unlock()
		if forget {
			r.forgetSteer(item)
		}
	}
	if requeued {
		r.wakeInboundWorkers()
	}
	r.replySteerLeftovers(redo)
}

func (r *Runtime) forgetSteer(item *steeredMessage) {
	if item.inboundID == "" {
		return
	}
	r.turnGateMu.Lock()
	if r.liveSteers[item.inboundID] == item {
		delete(r.liveSteers, item.inboundID)
	}
	r.turnGateMu.Unlock()
}

func (r *Runtime) liveSteer(inboundID string) *steeredMessage {
	r.turnGateMu.Lock()
	defer r.turnGateMu.Unlock()
	return r.liveSteers[strings.TrimSpace(inboundID)]
}

// completeSteeredInbound 是接进去那条消息在入站队列里的收尾：已经落定的落终态，已经
// 撤销的直接重新排队，还没结算的记成待定。
func (r *Runtime) completeSteeredInbound(ctx context.Context, store InboundEventStore, item InboundQueueItem, leaseOwner string) error {
	r.clearOutboundSteps(item.ID)
	entry := r.liveSteer(item.ID)
	steerStore, durable := store.(InboundSteerStore)
	if entry == nil || !durable {
		return store.CompleteInboundEvent(ctx, item.ID, leaseOwner, inboundOutcomeSteeredIntoTurn)
	}
	entry.mu.Lock()
	var err error
	switch {
	case entry.state == steerReleased:
		err = store.RetryInboundEvent(ctx, item.ID, leaseOwner, time.Now(), "接进的那一轮没有回出去，这条重新回答")
	case entry.state == steerFinal:
		err = store.CompleteInboundEvent(ctx, item.ID, leaseOwner, inboundOutcomeSteeredIntoTurn)
	case inboundRetriesExhausted(item.Attempts, r.inboundRetryMaxAttemptsForEvent(item.Event)):
		// 已经重排过这么多次还是没人答到：和普通消息一样到此为止，不再兜底，
		// 免得会话里一直有出错的轮次时它被无限地接进去、撤销、再接进去。
		entry.state = steerFinal
		err = store.CompleteInboundEvent(ctx, item.ID, leaseOwner, inboundOutcomeSteeredIntoTurn)
	default:
		err = steerStore.CompleteInboundSteer(ctx, item.ID, leaseOwner)
	}
	if err == nil {
		entry.completed = true
	}
	forget := entry.completed && entry.state != steerPending
	entry.mu.Unlock()
	if forget {
		r.forgetSteer(entry)
	}
	return err
}

// sweepInboundSteers 放回本进程里没有轮次在管的待定接入消息（上一个进程留下的，或者
// 撤销时写库失败的）。
func (r *Runtime) sweepInboundSteers(ctx context.Context) {
	store := r.inboundSteerStore()
	if store == nil {
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	pending, err := store.ListPendingInboundSteers(listCtx, inboundSteerSweepLimit)
	cancel()
	if err != nil {
		log.Printf("diana inbound steer sweep failed: %v", err)
		return
	}
	requeued := false
	for _, ref := range pending {
		if r.liveSteer(ref.ID) != nil {
			continue
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		again, err := store.ReleaseInboundSteer(releaseCtx, ref.ID)
		cancel()
		if err != nil {
			log.Printf("diana inbound steer release failed: %v", err)
			continue
		}
		if again {
			log.Printf("diana inbound steer: message %s requeued (no running turn owns it)", strings.TrimSpace(ref.Event.MessageID))
		}
		requeued = requeued || again
	}
	if requeued {
		r.wakeInboundWorkers()
	}
}
