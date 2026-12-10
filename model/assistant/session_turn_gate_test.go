// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func gateTestEvent(messageID, userID string) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: userID, MessageID: messageID, ProfileID: "p1"}
}

// 同一会话的轮次一个接一个跑，按到达先后；排过队的那一轮带着标记，回复前重新取历史。
func TestSessionTurnGateRunsOneTurnAtATimeInOrder(t *testing.T) {
	r := &Runtime{}
	first := gateTestEvent("1", "a")
	ctx, releaseFirst, err := r.acquireSessionTurn(context.Background(), first)
	if err != nil || sessionTurnWaited(ctx) {
		t.Fatalf("first acquire: err=%v waited=%v", err, sessionTurnWaited(ctx))
	}
	// 持有闸门的 ctx 再进来直接放行（接话评分那一批在同一把闸门里一个个回）。
	if _, release, err := r.acquireSessionTurn(ctx, gateTestEvent("1b", "b")); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	order := make(chan string, 2)
	start := func(id string) {
		go func() {
			ctx, release, err := r.acquireSessionTurn(context.Background(), gateTestEvent(id, "b"))
			if err != nil {
				order <- "err"
				return
			}
			if !sessionTurnWaited(ctx) {
				order <- id + ":not-waited"
			} else {
				order <- id
			}
			release()
		}()
	}
	start("2")
	waitForCondition(t, time.Second, func() bool {
		r.turnGateMu.Lock()
		defer r.turnGateMu.Unlock()
		return len(r.turnGates[sessionTurnKey(first)].waiters) == 1
	})
	start("3")
	waitForCondition(t, time.Second, func() bool {
		r.turnGateMu.Lock()
		defer r.turnGateMu.Unlock()
		return len(r.turnGates[sessionTurnKey(first)].waiters) == 2
	})
	// 别的会话不受影响。
	if _, release, err := r.acquireSessionTurn(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "other", MessageID: "9", ProfileID: "p1"}); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	select {
	case got := <-order:
		t.Fatalf("turn %s ran while the first was still running", got)
	case <-time.After(50 * time.Millisecond):
	}
	releaseFirst()
	if got := <-order; got != "2" {
		t.Fatalf("second turn = %q", got)
	}
	if got := <-order; got != "3" {
		t.Fatalf("third turn = %q", got)
	}
	if _, idle := r.sessionTurnIdleEpoch(sessionTurnKey(first)); !idle {
		t.Fatal("gate should be idle after every turn released")
	}
}

// 排队时取消的不占位置，也不把回复权弄丢。
func TestSessionTurnGateCancelledWaiterLeavesQueue(t *testing.T) {
	r := &Runtime{}
	event := gateTestEvent("1", "a")
	_, release, _ := r.acquireSessionTurn(context.Background(), event)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := r.acquireSessionTurn(ctx, gateTestEvent("2", "b"))
		done <- err
	}()
	waitForCondition(t, time.Second, func() bool {
		r.turnGateMu.Lock()
		defer r.turnGateMu.Unlock()
		return len(r.turnGates[sessionTurnKey(event)].waiters) == 1
	})
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled waiter should return an error")
	}
	release()
	if _, idle := r.sessionTurnIdleEpoch(sessionTurnKey(event)); !idle {
		t.Fatal("gate stuck after cancelled waiter")
	}
}

// 接话评分记下评分前的 epoch：中间有别的轮跑过就拿不到回复权，结论作废。
func TestSessionTurnGateEpochInvalidatesStaleJudgement(t *testing.T) {
	r := &Runtime{}
	event := gateTestEvent("1", "a")
	key := sessionTurnKey(event)
	epoch, idle := r.sessionTurnIdleEpoch(key)
	if !idle {
		t.Fatal("new gate should be idle")
	}
	_, release, _ := r.acquireSessionTurn(context.Background(), event)
	release()
	if _, _, ok := r.tryAcquireSessionTurnAt(context.Background(), key, epoch); ok {
		t.Fatal("judgement from before another turn ran must not take the turn")
	}
	epoch, _ = r.sessionTurnIdleEpoch(key)
	ctx, release, ok := r.tryAcquireSessionTurnAt(context.Background(), key, epoch)
	if !ok || !sessionTurnHeld(ctx, key) {
		t.Fatal("fresh judgement should take the turn")
	}
	release()
}

// 有轮在跑时，直接找机器人的消息接进它；带图的、前面已经有人排着的不接。
func TestSteerIntoRunningTurn(t *testing.T) {
	r := &Runtime{}
	root := gateTestEvent("1", "a")
	if r.steerIntoRunningTurn(gateTestEvent("2", "b"), "在吗") {
		t.Fatal("nothing is running, nothing to steer into")
	}
	ctx, release, _ := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-1"), root)
	defer release()
	if r.steerIntoRunningTurn(gateTestEvent("2", "b"), "在吗") {
		t.Fatal("the running turn has not opened its agent yet")
	}
	steer, closeSteer := r.openSessionSteer(ctx, root)
	if steer == nil {
		t.Fatal("turn holding the gate should open a steer")
	}
	if !r.steerIntoRunningTurn(gateTestEvent("2", "b"), "在吗") {
		t.Fatal("another sender's mention should be steered in")
	}
	image := gateTestEvent("3", "c")
	image.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"file": "x.png"}}}
	if r.steerIntoRunningTurn(image, "") {
		t.Fatal("media must not be steered in")
	}
	if !steer.Pending() {
		t.Fatal("steered message should be pending")
	}
	taken := steer.Take()
	if len(taken) != 1 || steer.Pending() {
		t.Fatalf("take = %d messages", len(taken))
	}
	if !r.steerIntoRunningTurn(gateTestEvent("4", "d"), "还有我") {
		t.Fatal("second mention should be steered in")
	}
	left := closeSteer()
	if len(left) != 1 || left[0].Event.MessageID != "4" {
		t.Fatalf("leftovers = %+v", left)
	}
	if r.steerIntoRunningTurn(gateTestEvent("5", "e"), "晚了") {
		t.Fatal("closed steer must not accept messages")
	}
}

// 同一条消息只接一次；一轮最多接 sessionSteerMaxMessages 条，再来的不接、排到这一轮后面。
func TestSteerIntoRunningTurnDedupesAndCaps(t *testing.T) {
	r := &Runtime{}
	root := gateTestEvent("1", "a")
	ctx, release, _ := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-1"), root)
	defer release()
	steer, closeSteer := r.openSessionSteer(ctx, root)
	defer closeSteer()
	for range 3 {
		if !r.steerIntoRunningTurn(gateTestEvent("2", "b"), "在吗") {
			t.Fatal("a message already steered in should still report steered")
		}
	}
	if len(steer.Take()) != 1 {
		t.Fatal("take should return one prompt")
	}
	if !r.steerIntoRunningTurn(gateTestEvent("2", "b"), "在吗") || steer.Pending() {
		t.Fatal("a message already taken by the turn must not be steered in again")
	}
	for i := 1; i < sessionSteerMaxMessages; i++ {
		if !r.steerIntoRunningTurn(gateTestEvent(fmt.Sprintf("m%d", i), "c"), "还有") {
			t.Fatalf("message %d should be steered in", i)
		}
	}
	if r.steerIntoRunningTurn(gateTestEvent("over", "c"), "再来") {
		t.Fatal("messages beyond the cap must wait for the next turn")
	}
	steer.r.turnGateMu.Lock()
	pending := len(steer.pending)
	steer.r.turnGateMu.Unlock()
	if pending != sessionSteerMaxMessages-1 {
		t.Fatalf("pending = %d, want %d", pending, sessionSteerMaxMessages-1)
	}
}

// retryCountingInboundStore 记每条入站事件被重新排队的次数。
type retryCountingInboundStore struct {
	*memoryInboundEventStore
	retryMu sync.Mutex
	retries map[string]int
}

func (s *retryCountingInboundStore) RetryInboundEvent(ctx context.Context, id string, leaseOwner string, at time.Time, reason string) error {
	s.retryMu.Lock()
	s.retries[id]++
	s.retryMu.Unlock()
	return s.memoryInboundEventStore.RetryInboundEvent(ctx, id, leaseOwner, at, reason)
}

func (s *retryCountingInboundStore) retryCount(id string) int {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	return s.retries[id]
}

func (s *retryCountingInboundStore) outcome(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record := s.records[id]; record != nil && record.state == "done" {
		return record.outcome
	}
	return ""
}

// 别人在一轮跑着时 @ 机器人：入站队列里这条接进那一轮就算处理完，不能被当成连发交接
// 重新排队。2026-12-09 生产上就是这样，同一条消息被重排、再接进同一轮几十万次。
func TestSteeredInboundEventCompletesWithoutRequeue(t *testing.T) {
	store := &retryCountingInboundStore{memoryInboundEventStore: newMemoryInboundEventStore(), retries: map[string]int{}}
	provider := &directReplyMergeProvider{firstStarted: make(chan struct{}), releaseFirst: make(chan struct{})}
	channel := newQueueTestChannel()
	runtime := newQueuedTestRuntime(channel, store, provider)
	startTestRuntime(t, runtime)

	now := time.Now().Unix()
	root := queuedDirectTestEvent("root", now)
	if _, _, err := store.EnqueueInboundEvent(context.Background(), sessionKey(root), root); err != nil {
		t.Fatal(err)
	}
	runtime.wakeInboundWorkers()
	waitForSignal(t, provider.firstStarted)

	follow := queuedDirectTestEvent("follow", now+1)
	follow.UserID = "10002"
	follow.RawMessage = "Diana 还有我的问题"
	follow.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": follow.RawMessage}}}
	followID, _, err := store.EnqueueInboundEvent(context.Background(), sessionKey(follow), follow)
	if err != nil {
		t.Fatal(err)
	}
	runtime.wakeInboundWorkers()
	waitForCondition(t, 3*time.Second, func() bool { return store.outcome(followID) != "" })
	if got := store.outcome(followID); got != inboundOutcomeSteeredIntoTurn {
		t.Fatalf("follow outcome = %q, want %q", got, inboundOutcomeSteeredIntoTurn)
	}
	close(provider.releaseFirst)
	waitForCondition(t, 5*time.Second, func() bool { return channel.sentCount() == 1 })
	time.Sleep(200 * time.Millisecond)
	if got := store.retryCount(followID); got != 0 {
		t.Fatalf("steered event was requeued %d times", got)
	}
	if got := channel.sentCount(); got != 1 {
		t.Fatalf("sent %d replies, want one reply covering both", got)
	}
}

// 会话里有轮在跑时到点的接话评分不评，挂起等那一轮结束；结束时叫醒。
func TestProactiveFlushWaitsForRunningTurn(t *testing.T) {
	r := &Runtime{}
	event := gateTestEvent("1", "a")
	key := proactiveRouteParkKey(event)
	_, release, _ := r.acquireSessionTurn(context.Background(), event)
	r.routeParks = map[string]*proactiveRoutePark{key: {items: []proactiveReplyCandidate{{Event: gateTestEvent("2", "b"), Text: "哈"}}, generation: 1}}
	r.flushProactiveRoutePark(context.Background(), key, 1)
	park := r.routeParks[key]
	if park == nil || !park.awaitingTurn || len(park.items) != 1 {
		t.Fatalf("park = %+v, want it waiting for the turn", park)
	}
	release()
	r.routeParkMu.Lock()
	defer r.routeParkMu.Unlock()
	if park := r.routeParks[key]; park == nil || park.awaitingTurn || park.generation != 2 {
		t.Fatalf("park after release = %+v, want it woken for one more judgement", park)
	}
}

// 跑太久的一轮到点交出回复权：排着的下一轮拿到闸门，新消息不再接进旧的那一轮，
// 已经接进来的仍归它答；旧调用方结束时再放一次也不会把新那一轮的回复权放掉。
func TestDetachLongTurnHandsSessionToNextTurn(t *testing.T) {
	r := &Runtime{sessionTurnDetachAfter: 20 * time.Millisecond}
	first := gateTestEvent("1", "a")
	ctx, releaseFirst, err := r.acquireSessionTurn(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	key := sessionTurnKey(first)
	steer := &sessionSteer{r: r, key: key}
	r.turnGateMu.Lock()
	r.turnGates[key].steer = steer
	r.turnGateMu.Unlock()
	if !r.steerIntoRunningTurn(gateTestEvent("2", "b"), "早来的") {
		t.Fatal("running turn should take a direct message before detaching")
	}

	stop := r.detachLongTurn(ctx, first, steer)
	next := make(chan func(), 1)
	go func() {
		_, release, err := r.acquireSessionTurn(context.Background(), gateTestEvent("3", "c"))
		if err != nil {
			next <- nil
			return
		}
		next <- release
	}()
	var releaseNext func()
	select {
	case releaseNext = <-next:
	case <-time.After(time.Second):
		t.Fatal("next turn never got the session after detach")
	}
	if releaseNext == nil {
		t.Fatal("next turn acquire failed")
	}
	if r.steerIntoRunningTurn(gateTestEvent("4", "d"), "晚来的") {
		t.Fatal("detached turn must not take new direct messages")
	}
	if !steer.Pending() {
		t.Fatal("message admitted before detach should stay with the detached turn")
	}
	if !stop() {
		t.Fatal("stop should report the turn was detached")
	}
	releaseFirst()
	if _, idle := r.sessionTurnIdleEpoch(key); idle {
		t.Fatal("original release must not free the session held by the next turn")
	}
	releaseNext()
	if _, idle := r.sessionTurnIdleEpoch(key); !idle {
		t.Fatal("session should be idle after the next turn ends")
	}
}

// 到点前跑完的一轮不交出回复权，照常由调用方放开。
func TestDetachLongTurnStopsBeforeDeadline(t *testing.T) {
	r := &Runtime{sessionTurnDetachAfter: time.Hour}
	event := gateTestEvent("1", "a")
	ctx, release, err := r.acquireSessionTurn(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}
	if r.detachLongTurn(ctx, event, nil)() {
		t.Fatal("turn finished early should not count as detached")
	}
	if _, idle := r.sessionTurnIdleEpoch(sessionTurnKey(event)); idle {
		t.Fatal("session should still be held until the caller releases")
	}
	release()
	// 不持有闸门的 ctx（后台任务之类）不计时。
	if r.detachLongTurn(context.Background(), event, nil)() {
		t.Fatal("ctx without the session turn should never detach")
	}
}
