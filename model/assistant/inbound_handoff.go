// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"time"
)

// 连发交接的持久化，只剩升级兼容。旧版本里同一个人连发时，更早那条交给后到那条一并回答，
// 交接状态写进 inbound_events，后到那条回出去才落定。连发交接已经删了（同一个人接着说的话
// 接进正在跑的那一轮，见 session_turn_gate.go），不再产生新的交接；但从旧版本升级上来时
// 库里可能还压着待定的交接，启动时一律放回去，让那条消息自己回答。
//
// 升级兼容代码，2026-12-09 加入，按 AGENTS.md 保留 6 个月。
const (
	// inboundOutcomeHandedOffPending 是旧版交给后一条、还没落定的那一轮的结果。
	inboundOutcomeHandedOffPending = "handed_off_pending"
	inboundHandoffSweepLimit       = 100
)

// InboundHandoffRef 定位一条入站事件：有队列事件 ID 就按主键找，没有才按会话、
// 发送者和消息 ID 找最新那行（比主键多一次索引查找，热路径上能给 ID 就给 ID）。
type InboundHandoffRef struct {
	ID    string
	Event MessageEvent
}

// InboundHandoff 是一条待定的交接：那条事件交给了 AbsorberID 那一轮。
type InboundHandoff struct {
	InboundHandoffRef
	AbsorberID string
	MarkedAt   time.Time
}

// InboundHandoffStore 持久化连发交接。AbsorberID 是接手那一轮的入站事件 ID。
type InboundHandoffStore interface {
	// MarkInboundHandoff 把事件标成交给 absorberID 那一轮、待定。已经被标过的不改。
	MarkInboundHandoff(ctx context.Context, ref InboundHandoffRef, absorberID string) error
	// FinalizeInboundHandoff 在接手那一轮真的回出去之后落定交接。
	FinalizeInboundHandoff(ctx context.Context, ref InboundHandoffRef, absorberID string) error
	// ReleaseInboundHandoff 撤销交接；那一轮已经以 handed_off_pending 收尾的，
	// 重新排进队列（提高优先级）。matched 表示确实撤销了一条待定交接，requeued 表示
	// 重新排队了。
	ReleaseInboundHandoff(ctx context.Context, ref InboundHandoffRef, absorberID string) (matched bool, requeued bool, err error)
	// CompleteInboundHandoff 是交出去那一轮的收尾：落终态，并写上交接状态（absorberID、
	// 待定或已落定）。已经落定的不会被改回待定。撤销若赶在它之前、又没重排成功，由巡检兜底放回。
	CompleteInboundHandoff(ctx context.Context, id string, leaseOwner string, absorberID string, final bool) error
	// ListPendingInboundHandoffs 列出待定的交接。
	ListPendingInboundHandoffs(ctx context.Context, limit int) ([]InboundHandoff, error)
}

func (r *Runtime) inboundHandoffStore() InboundHandoffStore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	store, _ := r.inboundStore.(InboundHandoffStore)
	return store
}

// sweepInboundHandoffs 放回旧版本留下的待定交接：现在没有哪一轮会接手它们。
func (r *Runtime) sweepInboundHandoffs(ctx context.Context) {
	store := r.inboundHandoffStore()
	if store == nil {
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	pending, err := store.ListPendingInboundHandoffs(listCtx, inboundHandoffSweepLimit)
	cancel()
	if err != nil {
		log.Printf("diana inbound handoff sweep failed: %v", err)
		return
	}
	requeued := false
	for _, handoff := range pending {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		matched, again, err := store.ReleaseInboundHandoff(releaseCtx, handoff.InboundHandoffRef, handoff.AbsorberID)
		cancel()
		if err != nil {
			log.Printf("diana inbound handoff release failed: %v", err)
			continue
		}
		if matched {
			log.Printf("diana inbound handoff: message %s released from absorber %s (handoffs are no longer used)", strings.TrimSpace(handoff.Event.MessageID), handoff.AbsorberID)
		}
		requeued = requeued || again
	}
	if requeued {
		r.wakeInboundWorkers()
	}
}
