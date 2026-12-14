// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func gateTestEvent(messageID, userID string) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: userID, MessageID: messageID, ProfileID: "p1"}
}

// 同一发言人的轮次一个接一个跑，按到达先后；排过队的那一轮带着标记，回复前重新取历史。
func TestSessionTurnGateRunsOneTurnAtATimeInOrder(t *testing.T) {
	r := &Runtime{}
	first := gateTestEvent("1", "a")
	ctx, releaseFirst, err := r.acquireSessionTurn(context.Background(), first)
	if err != nil || sessionTurnWaited(ctx) {
		t.Fatalf("first acquire: err=%v waited=%v", err, sessionTurnWaited(ctx))
	}
	// 同一轮从入站处理进入回复阶段时不重复排队。
	if _, release, err := r.acquireSessionTurn(ctx, gateTestEvent("1b", "a")); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	order := make(chan string, 2)
	start := func(id string) {
		go func() {
			ctx, release, err := r.acquireSessionTurn(context.Background(), gateTestEvent(id, "a"))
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
		_, _, err := r.acquireSessionTurn(ctx, gateTestEvent("2", "a"))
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

// 同一人有轮在跑时，直接找机器人的消息接进它；带图的、前面已经有人排着的不接。
func TestSteerIntoRunningTurn(t *testing.T) {
	r := &Runtime{}
	root := gateTestEvent("1", "a")
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "在吗") {
		t.Fatal("nothing is running, nothing to steer into")
	}
	ctx, release, _ := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-1"), root)
	defer release()
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "在吗") {
		t.Fatal("the running turn has not opened its agent yet")
	}
	steer, closeSteer := r.openSessionSteer(ctx, root)
	if steer == nil {
		t.Fatal("turn holding the gate should open a steer")
	}
	if !r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "在吗") {
		t.Fatal("same sender should be steered in")
	}
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("other", "b"), "另一个人的问题") {
		t.Fatal("cross-sender steer")
	}
	image := gateTestEvent("3", "a")
	image.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"file": "x.png"}}}
	if r.steerIntoRunningTurn(context.Background(), image, "") {
		t.Fatal("media must not be steered in")
	}
	if !steer.Pending() {
		t.Fatal("steered message should be pending")
	}
	taken := steer.Take()
	if len(taken) != 1 || steer.Pending() {
		t.Fatalf("take = %d messages", len(taken))
	}
	if !r.steerIntoRunningTurn(context.Background(), gateTestEvent("4", "a"), "还有我") {
		t.Fatal("second mention should be steered in")
	}
	left := closeSteer()
	if len(left) != 1 || left[0].candidate.Event.MessageID != "4" {
		t.Fatalf("leftovers = %+v", left)
	}
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("5", "a"), "晚了") {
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
		if !r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "在吗") {
			t.Fatal("a message already steered in should still report steered")
		}
	}
	if len(steer.Take()) != 1 {
		t.Fatal("take should return one prompt")
	}
	if !r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "在吗") || steer.Pending() {
		t.Fatal("a message already taken by the turn must not be steered in again")
	}
	for i := 1; i < sessionSteerMaxMessages; i++ {
		if !r.steerIntoRunningTurn(context.Background(), gateTestEvent(fmt.Sprintf("m%d", i), "a"), "还有") {
			t.Fatalf("message %d should be steered in", i)
		}
	}
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("over", "a"), "再来") {
		t.Fatal("messages beyond the cap must wait for the next turn")
	}
	steer.r.turnGateMu.Lock()
	pending := len(steer.pending)
	steer.r.turnGateMu.Unlock()
	if pending != sessionSteerMaxMessages-1 {
		t.Fatalf("pending = %d, want %d", pending, sessionSteerMaxMessages-1)
	}
}

// 同一人的补充接进正在跑的那一轮，答完后不能再排队。
func TestSteeredInboundEventSettlesWithoutRequeueWhenAnswered(t *testing.T) {
	store := newSteerInboundStore()
	provider := newSteerSettleProvider(nil, 0)
	channel := newQueueTestChannel()
	r := newQueuedTestRuntime(channel, store, provider)
	startTestRuntime(t, r)
	item, done := steerIntoRoot(t, r, store, provider, runCtxOf(t, r))
	close(provider.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := store.outcome(item.ID); got != inboundOutcomeSteeredIntoTurn {
		t.Fatalf("follow outcome = %q", got)
	}
	if retries, releases := store.requeues(item.ID); retries != 0 || releases != 0 {
		t.Fatalf("answered steer was requeued: retries=%d releases=%d", retries, releases)
	}
	if channel.sentCount() != 1 || r.liveSteer(item.ID) != nil || provider.takenCallCount() != 1 {
		t.Fatal("expected a single reply settling both messages")
	}
}

// 第一轮卡住时，另一人的请求要能自己跑完并独立结算。
func TestQueuedGroupRepliesRunIndependently(t *testing.T) {
	store := newSteerInboundStore()
	provider := newSteerSettleProvider(nil, 0)
	channel := newQueueTestChannel()
	runtime := newQueuedTestRuntime(channel, store, provider)
	startTestRuntime(t, runtime)
	now := time.Now().Unix()
	enqueue := func(e MessageEvent) string {
		id, _, err := store.EnqueueInboundEvent(context.Background(), sessionKey(e), e)
		if err != nil {
			t.Fatal(err)
		}
		runtime.wakeInboundWorkers()
		return id
	}
	rootID := enqueue(queuedDirectTestEvent("root", now))
	waitForSignal(t, provider.started)
	follow := steerFollowEvent(now + 1)
	follow.UserID = "10002"
	followID := enqueue(follow)
	waitForCondition(t, 5*time.Second, func() bool { return store.outcome(followID) == "replied" })
	if store.outcome(rootID) != "" || channel.sentCount() != 1 || provider.takenCallCount() != 0 {
		t.Fatal("second request did not finish independently")
	}
	close(provider.release)
	waitForCondition(t, 5*time.Second, func() bool { return store.outcome(rootID) == "replied" })
	if channel.sentCount() != 2 || store.steerState(followID) != "" {
		t.Fatal("expected two independent replies")
	}
}

// 会话里有轮在跑时到点的接话评分不评，挂起等那一轮结束；结束时叫醒。
func TestProactiveFlushWaitsForRunningTurn(t *testing.T) {
	r := &Runtime{}
	event := gateTestEvent("1", "a")
	key := proactiveRouteParkKey(event)
	_, release, _ := r.acquireSessionTurn(context.Background(), event)
	r.routeParks = map[string]*proactiveRoutePark{key: {items: []proactiveReplyCandidate{{Event: gateTestEvent("2", "b"), Text: "哈"}}, generation: 1}}
	r.flushProactiveRoutePark(context.Background(), key, r.routeParks[key], 1)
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
	steer := &sessionSteer{r: r}
	r.turnGateMu.Lock()
	r.turnGates[key].active[first.UserID].steer = steer
	r.turnGateMu.Unlock()
	if !r.steerIntoRunningTurn(context.Background(), gateTestEvent("2", "a"), "早来的") {
		t.Fatal("running turn should take a direct message before detaching")
	}

	stop := r.detachLongTurn(ctx, first)
	next := make(chan func(), 1)
	go func() {
		_, release, err := r.acquireSessionTurn(context.Background(), gateTestEvent("3", "a"))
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
	if r.steerIntoRunningTurn(context.Background(), gateTestEvent("4", "a"), "晚来的") {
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
	if r.detachLongTurn(ctx, event)() {
		t.Fatal("turn finished early should not count as detached")
	}
	if _, idle := r.sessionTurnIdleEpoch(sessionTurnKey(event)); idle {
		t.Fatal("session should still be held until the caller releases")
	}
	release()
	// 不持有闸门的 ctx（后台任务之类）不计时。
	if r.detachLongTurn(context.Background(), event)() {
		t.Fatal("ctx without the session turn should never detach")
	}
}

func TestParallelGroupTurnLimitAndContext(t *testing.T) {
	r := &Runtime{}
	root := gateTestEvent("1", "a")
	root.RawMessage = "找一张游戏截图"
	ctx, release, err := r.acquireSessionTurn(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctxB, releaseB, err := r.acquireSessionTurn(context.Background(), gateTestEvent("2", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	_, releaseC, err := r.acquireSessionTurn(context.Background(), gateTestEvent("3", "c"))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseC()
	key := sessionTurnKey(root)
	if _, idle := r.sessionTurnIdleEpoch(key); idle {
		t.Fatal("active group reported idle")
	}
	if got := r.parallelReplyContext(ctxB); !strings.Contains(got, root.RawMessage) {
		t.Fatal(got)
	}
	if got := r.parallelReplyContext(ctx); got != "" {
		t.Fatal(got)
	}
	r.noteParallelSend(ctx, OutgoingMessage{GroupID: "other", ProfileID: root.ProfileID, Text: "private-photo"})
	r.noteParallelSend(ctx, OutgoingMessage{GroupID: root.GroupID, ProfileID: root.ProfileID, Text: "游戏截图来了", ImageURLs: []string{"private-photo"}})
	release()
	if got := r.parallelReplyContext(ctxB); !strings.Contains(got, "游戏截图来了") || !strings.Contains(got, `"images":1`) || strings.Contains(got, "private-photo") {
		t.Fatal(got)
	}
	_, releaseD, err := r.acquireSessionTurn(context.Background(), gateTestEvent("4", "d"))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseD()
	for _, event := range []MessageEvent{gateTestEvent("5", "e"), gateTestEvent("6", "b")} {
		deadline, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		_, done, err := r.acquireSessionTurn(deadline, event)
		cancel()
		done()
		if err != context.DeadlineExceeded {
			t.Fatalf("should wait, got %v", err)
		}
		releaseC()
	}
	releaseD()
	if _, idle := r.sessionTurnIdleEpoch(key); idle {
		t.Fatal("still serving b")
	}
	releaseB()
	epoch, idle := r.sessionTurnIdleEpoch(key)
	if !idle {
		t.Fatal("all released")
	}
	_, done, ok := r.tryAcquireSessionTurnAt(context.Background(), key, epoch)
	if !ok {
		t.Fatal("expected ambient turn")
	}
	defer done()
	deadline, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, _, err := r.acquireSessionTurn(deadline, root); err != context.DeadlineExceeded {
		t.Fatalf("ambient turn not exclusive: %v", err)
	}
}

// 问题已经开始生成才补 @。上一轮等多久都没关系，只要排队期间确实
// 发出了答案，纯 @ 就不该把同一个问题再交给模型一次。
func TestQueuedBareMentionAfterAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, firstReply, extra, wantOutcome string
		wantCalls, wantSent                  int
	}{
		{"只补一个点名", "一打是十二个", "", "merged_into_reply", 1, 1},
		{"还有新问题", "一打是十二个", "半打呢", "replied", 2, 2},
		{"前一轮静默", "<silent/>", "", "ignored_model_silent", 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &recordingChannel{}
			provider := &capturingLLMProvider{reply: tc.firstReply}
			r := newQueuedTestRuntime(channel, nil, provider)
			root := queuedDirectTestEvent("root", time.Now().Unix()-61)
			root.RawMessage = "Diana 一打有几个"
			root.Segments[0].Data["text"] = root.RawMessage
			ctx, release, err := r.acquireSessionTurn(withOutboundTurn(context.Background(), "root"), root)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			next := queuedDirectTestEvent("wake", root.Time+5)
			next.Segments = []MessageSegment{
				{Type: "at", Data: map[string]string{"qq": "42"}},
				{Type: "text", Data: map[string]string{"text": " " + tc.extra}},
			}
			next.RawMessage = "[CQ:at,qq=42] " + tc.extra
			done := make(chan string, 1)
			go func() {
				queued, unlock, err := r.acquireSessionTurn(withOutboundTurn(context.Background(), "wake"), next)
				if err != nil {
					done <- err.Error()
					return
				}
				defer unlock()
				outcome, err := r.replyAndRecord(queued, next, PlainText(next.Segments), "replied")
				if err != nil {
					done <- err.Error()
					return
				}
				done <- outcome
			}()
			waitForCondition(t, time.Second, func() bool {
				r.turnGateMu.Lock()
				defer r.turnGateMu.Unlock()
				return len(r.turnGates[sessionTurnKey(root)].waiters) == 1
			})
			if _, err := r.replyAndRecord(ctx, root, root.RawMessage, "replied"); err != nil {
				t.Fatal(err)
			}
			release()
			select {
			case got := <-done:
				if got != tc.wantOutcome || provider.callCount() != tc.wantCalls || len(channel.sentSnapshot()) != tc.wantSent {
					t.Fatalf("outcome %q, model calls %d, sent %d", got, provider.callCount(), len(channel.sentSnapshot()))
				}
			case <-time.After(3 * time.Second):
				t.Fatal("补充消息没有结算")
			}
		})
	}
}

func TestQueuedBareMentionBoundaries(t *testing.T) {
	event := gateTestEvent("wake", "a")
	at := MessageSegment{Type: "at", Data: map[string]string{"qq": "42"}}
	for _, seg := range []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "43"}},
		{Type: "reply", Data: map[string]string{"id": "previous"}},
		{Type: "image"}, {Type: "file"}, {Type: "record"},
	} {
		event.Segments = []MessageSegment{at, seg}
		if onlyBotMention(event, "42") {
			t.Fatalf("不应忽略额外的 %s", seg.Type)
		}
	}
	event.Segments = []MessageSegment{at}
	event.backlogTurn = []proactiveReplyCandidate{{Text: "补充条件"}}
	if onlyBotMention(event, "42") {
		t.Fatal("带补充的问题不能合并掉")
	}

	r := &Runtime{}
	root := gateTestEvent("root", "a")
	ctx, release, err := r.acquireSessionTurn(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	gate := r.turnGates[sessionTurnKey(root)]
	other := &sessionTurn{sender: "b", bareMention: true}
	mention := &sessionTurn{sender: "a", bareMention: true}
	question := &sessionTurn{sender: "a"}
	later := &sessionTurn{sender: "a", bareMention: true}
	gate.waiters = []*sessionTurn{other, mention, question, later}
	defer func() { gate.waiters = nil }()
	r.coverQueuedMentions(ctx)
	if mention.mentionCovered {
		t.Fatal("尚未投递就忽略了点名")
	}
	r.noteParallelSend(ctx, OutgoingMessage{ProfileID: root.ProfileID, GroupID: root.GroupID, Text: "已回答"})
	r.coverQueuedMentions(ctx)
	if !mention.mentionCovered || other.mentionCovered || question.mentionCovered || later.mentionCovered {
		t.Fatal("只能合并同一人下一条实质消息之前的纯 @")
	}
}
