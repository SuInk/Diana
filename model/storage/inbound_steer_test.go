// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func claimSteerTestEvent(t *testing.T, store *SQLiteStore, messageID string) (string, assistant.MessageEvent) {
	t.Helper()
	ctx := context.Background()
	event := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "12345", UserID: "10002", MessageID: messageID, Time: time.Now().Unix(), RawMessage: "Diana 还有我"}
	id, _, err := store.EnqueueInboundEvent(ctx, "group:12345", event)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.ClaimNextInboundEvent(ctx, "worker", time.Now().Add(time.Minute), assistant.InboundConcurrency{Group: 3, Private: 2}); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	return id, event
}

// 接入消息收尾时记成待定；撤销把它放回队列、提高优先级，而且不碰 superseded_by
// （发送闸门不能拦它自己的回答）；巡检列得出待定的那几条。
func TestInboundSteerReleaseRequeues(t *testing.T) {
	store := handoffTestStore(t)
	ctx := context.Background()
	id, event := claimSteerTestEvent(t, store, "30001")
	if err := store.CompleteInboundSteer(ctx, id, "someone-else"); err == nil {
		t.Fatal("completing without the lease must fail")
	}
	if err := store.CompleteInboundSteer(ctx, id, "worker"); err != nil {
		t.Fatal(err)
	}
	status, outcome, by, state, _ := handoffRow(t, store, id)
	if status != inboundStatusDone || outcome != assistantOutcomeSteeredPending || by != "" || state != inboundSteerPending {
		t.Fatalf("after steer: status=%s outcome=%s by=%s state=%s", status, outcome, by, state)
	}
	// 连发交接的巡检和撤销都不认这条。
	if handoffs, err := store.ListPendingInboundHandoffs(ctx, 10); err != nil || len(handoffs) != 0 {
		t.Fatalf("pending handoffs=%#v err=%v", handoffs, err)
	}
	pending, err := store.ListPendingInboundSteers(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != id || pending[0].Event.MessageID != "30001" {
		t.Fatalf("pending steers=%#v err=%v", pending, err)
	}
	requeued, err := store.ReleaseInboundSteer(ctx, id)
	if err != nil || !requeued {
		t.Fatalf("release requeued=%v err=%v", requeued, err)
	}
	status, outcome, _, state, priority := handoffRow(t, store, id)
	if status != inboundStatusPending || outcome != "" || state != "" || priority < assistant.InboundPriorityTriggered {
		t.Fatalf("after release: status=%s outcome=%s state=%s priority=%d", status, outcome, state, priority)
	}
	if _, superseded, _ := store.InboundEventSuperseded(ctx, event); superseded {
		t.Fatal("requeued steer must pass the pre-send supersession check")
	}
	// 再撤销一次不会把它从队列里挪动。
	if again, err := store.ReleaseInboundSteer(ctx, id); err != nil || again {
		t.Fatalf("second release requeued=%v err=%v", again, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "worker", time.Now().Add(time.Minute), assistant.InboundConcurrency{Group: 3, Private: 2})
	if err != nil || !ok || item.ID != id {
		t.Fatalf("requeued steer not claimable: ok=%v err=%v item=%#v", ok, err, item)
	}
}

// 答到了就落定：结果改成 steered_into_turn，之后的撤销不再生效。
func TestInboundSteerFinalizeSticks(t *testing.T) {
	store := handoffTestStore(t)
	ctx := context.Background()
	id, _ := claimSteerTestEvent(t, store, "30002")
	if err := store.CompleteInboundSteer(ctx, id, "worker"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinalizeInboundSteer(ctx, id); err != nil {
		t.Fatal(err)
	}
	status, outcome, _, state, _ := handoffRow(t, store, id)
	if status != inboundStatusDone || outcome != assistantOutcomeSteeredIntoTurn || state != inboundSteerFinal {
		t.Fatalf("after finalize: status=%s outcome=%s state=%s", status, outcome, state)
	}
	if requeued, err := store.ReleaseInboundSteer(ctx, id); err != nil || requeued {
		t.Fatalf("release after finalize requeued=%v err=%v", requeued, err)
	}
	if pending, err := store.ListPendingInboundSteers(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending steers=%#v err=%v", pending, err)
	}
}
