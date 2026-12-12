// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 接进正在跑那一轮的消息（session_steer_settle.go）没答到时不能被吞掉：补答出错、
// 运行时停掉或进程重启、取走它的那一轮出错，都要重新排队自己回答。

const steerFollowText = "Diana 还有我的问题"

func steerFollowEvent(eventTime int64) MessageEvent {
	follow := queuedDirectTestEvent("follow", eventTime)
	follow.UserID = "10002"
	follow.RawMessage = steerFollowText
	follow.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": steerFollowText}}}
	return follow
}

// steerInboundStore 在内存入站队列上加接入消息的待定状态，口径和 SQLite 实现一样。
type steerInboundStore struct {
	*memoryInboundEventStore
	states   map[string]string
	retries  map[string]int
	releases map[string]int
}

func newSteerInboundStore() *steerInboundStore {
	return &steerInboundStore{memoryInboundEventStore: newMemoryInboundEventStore(), states: map[string]string{}, retries: map[string]int{}, releases: map[string]int{}}
}

func (s *steerInboundStore) RetryInboundEvent(ctx context.Context, id string, leaseOwner string, at time.Time, reason string) error {
	s.mu.Lock()
	s.retries[id]++
	s.mu.Unlock()
	return s.memoryInboundEventStore.RetryInboundEvent(ctx, id, leaseOwner, at, reason)
}

func (s *steerInboundStore) CompleteInboundSteer(_ context.Context, id string, leaseOwner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[id]
	if record == nil || record.state != "processing" || record.leaseOwner != leaseOwner {
		return errors.New("lease lost")
	}
	record.state, record.leaseOwner, record.outcome = "done", "", inboundOutcomeSteeredPending
	s.states[id] = "steer_pending"
	return nil
}

func (s *steerInboundStore) FinalizeInboundSteer(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states[id] != "steer_pending" {
		return nil
	}
	s.states[id] = "steer_final"
	if record := s.records[id]; record != nil && record.state == "done" && record.outcome == inboundOutcomeSteeredPending {
		record.outcome = inboundOutcomeSteeredIntoTurn
	}
	return nil
}

func (s *steerInboundStore) ReleaseInboundSteer(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states[id] != "steer_pending" {
		return false, nil
	}
	delete(s.states, id)
	record := s.records[id]
	if record == nil || record.state != "done" || record.outcome != inboundOutcomeSteeredPending {
		return false, nil
	}
	record.state, record.outcome = "pending", ""
	if record.item.Priority < InboundPriorityTriggered {
		record.item.Priority = InboundPriorityTriggered
	}
	s.releases[id]++
	return true, nil
}

func (s *steerInboundStore) ListPendingInboundSteers(_ context.Context, _ int) ([]InboundHandoffRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var refs []InboundHandoffRef
	for id, state := range s.states {
		if state == "steer_pending" {
			refs = append(refs, InboundHandoffRef{ID: id, Event: s.records[id].item.Event})
		}
	}
	return refs, nil
}

func (s *steerInboundStore) outcome(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record := s.records[id]; record != nil && record.state == "done" {
		return record.outcome
	}
	return ""
}

func (s *steerInboundStore) hasPendingRecord(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[id]
	return record != nil && record.state == "pending"
}

func (s *steerInboundStore) steerState(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[id]
}

func (s *steerInboundStore) requeues(id string) (retries, releases int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retries[id], s.releases[id]
}

// claimAs 把一条入站事件交给指定的 worker 处理，模拟它已经被领走、正在路由里。
func (s *steerInboundStore) claimAs(t *testing.T, event MessageEvent, leaseOwner string) InboundQueueItem {
	t.Helper()
	id, _, err := s.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.records[id]
	record.state, record.leaseOwner = "processing", leaseOwner
	record.item.Attempts++
	return record.item
}

// steerSettleProvider：根消息的第一次生成卡住，等放行后按 rootErr 出错或回复；带着
// 接入消息的生成前 followFailures 次出错，之后正常回复。
type steerSettleProvider struct {
	mu             sync.Mutex
	started        chan struct{}
	release        chan struct{}
	rootErr        error
	followFailures int
	rootCalls      int
	followCalls    int
	// takenCalls 是带着「这一轮期间又有人找你」接入提示的生成次数，说明接入消息被取进了那一轮。
	takenCalls int
}

func newSteerSettleProvider(rootErr error, followFailures int) *steerSettleProvider {
	return &steerSettleProvider{started: make(chan struct{}), release: make(chan struct{}), rootErr: rootErr, followFailures: followFailures}
}

func (p *steerSettleProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	follow, taken := false, false
	for _, message := range req.Messages {
		if strings.Contains(message.Content, directReplyTopicPrompt) {
			return &llm.GenerateResponse{Text: `{"relation":"new_topic","confidence":0.99}`}, nil
		}
		if strings.Contains(message.Content, "你是机器人回复的发送前审核器") {
			return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
		}
		follow = follow || strings.Contains(message.Content, "还有我的问题")
		taken = taken || strings.Contains(message.Content, sessionSteerPrompt)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if taken {
		p.takenCalls++
	}
	if follow {
		p.followCalls++
		failing := p.followCalls <= p.followFailures
		p.mu.Unlock()
		if failing {
			return nil, errors.New("model down")
		}
		return asSendReply(req, &llm.GenerateResponse{Text: "回答后来那条"}), nil
	}
	p.rootCalls++
	first := p.rootCalls == 1
	p.mu.Unlock()
	if !first {
		return asSendReply(req, &llm.GenerateResponse{Text: "回答第一条"}), nil
	}
	close(p.started)
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.rootErr != nil {
		return nil, p.rootErr
	}
	return asSendReply(req, &llm.GenerateResponse{Text: "回答第一条"}), nil
}

func (p *steerSettleProvider) followCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.followCalls
}

func (p *steerSettleProvider) takenCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takenCalls
}

// steerIntoRoot 起根消息那一轮（不经过入站队列，ctx 上带出站轮次才会开接入口），
// 等它开始生成后把已经被 worker 领走的接入消息接进去，并按 worker 的口径收尾。
func steerIntoRoot(t *testing.T, runtime *Runtime, store *steerInboundStore, provider *steerSettleProvider, rootCtx context.Context) (InboundQueueItem, <-chan error) {
	t.Helper()
	now := time.Now().Unix()
	root := queuedDirectTestEvent("root", now)
	rootDone := make(chan error, 1)
	go func() {
		_, err := runtime.replyAndRecord(withOutboundTurn(rootCtx, "root-turn"), root, "Diana 帮我看看", "replied")
		rootDone <- err
	}()
	waitForSignal(t, provider.started)

	follow := steerFollowEvent(now + 1)
	item := store.claimAs(t, follow, "worker-1")
	if !runtime.steerIntoRunningTurn(withInboundQueueItemID(context.Background(), item.ID), follow, steerFollowText) {
		t.Fatal("follow should be steered into the running turn")
	}
	if err := runtime.completeSteeredInbound(context.Background(), store, item, "worker-1"); err != nil {
		t.Fatal(err)
	}
	if got := store.outcome(item.ID); got != inboundOutcomeSteeredPending {
		t.Fatalf("follow outcome = %q, want pending", got)
	}
	return item, rootDone
}

func runCtxOf(t *testing.T, runtime *Runtime) context.Context {
	t.Helper()
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	if runtime.runCtx == nil {
		t.Fatal("runtime not started")
	}
	return runtime.runCtx
}

// (1) 没赶上被取走的由补答那一轮回答；补答出错时以前只打日志，现在撤销、重排，
// 入站队列让它自己回答。
func TestSteerLeftoverReplyFailureRequeues(t *testing.T) {
	store := newSteerInboundStore()
	// 根那一轮出错、没取走接入消息；补答那一轮（带着接入消息）也出错一次。
	provider := newSteerSettleProvider(errors.New("root failed"), 1)
	channel := newQueueTestChannel()
	runtime := newQueuedTestRuntime(channel, store, provider)
	startTestRuntime(t, runtime)

	item, rootDone := steerIntoRoot(t, runtime, store, provider, runCtxOf(t, runtime))
	close(provider.release)
	<-rootDone

	waitForCondition(t, 5*time.Second, func() bool { return store.outcome(item.ID) == "replied" })
	if _, releases := store.requeues(item.ID); releases != 1 {
		t.Fatalf("releases = %d, want the failed leftover reply to requeue once", releases)
	}
	if calls := provider.followCallCount(); calls != 2 {
		t.Fatalf("follow generations = %d, want the failed leftover turn and its own retry", calls)
	}
	if taken := provider.takenCallCount(); taken != 0 {
		t.Fatalf("generations with the steer prompt = %d, want it left over, not taken", taken)
	}
}

// (3) 被正在跑的那一轮取进提示词，但那一轮最后出错：接入消息撤销、重排。
func TestSteerTakenByFailedTurnRequeues(t *testing.T) {
	store := newSteerInboundStore()
	// 根那一轮第一次生成交出回复时看到接入消息，取进来重新规划；带着它的那次生成出错。
	provider := newSteerSettleProvider(nil, 1)
	channel := newQueueTestChannel()
	runtime := newQueuedTestRuntime(channel, store, provider)
	startTestRuntime(t, runtime)

	item, rootDone := steerIntoRoot(t, runtime, store, provider, runCtxOf(t, runtime))
	close(provider.release)
	<-rootDone

	waitForCondition(t, 5*time.Second, func() bool { return store.outcome(item.ID) == "replied" })
	if _, releases := store.requeues(item.ID); releases != 1 {
		t.Fatalf("releases = %d, want the failed absorbing turn to requeue once", releases)
	}
	if calls := provider.followCallCount(); calls != 2 {
		t.Fatalf("follow generations = %d, want the taken attempt and its own retry", calls)
	}
	if taken := provider.takenCallCount(); taken != 1 {
		t.Fatalf("generations with the steer prompt = %d, want the root turn to have taken it once", taken)
	}
}

// (2) 补答之前运行时停了：撤销交回队列，重启后由新进程回答；进程直接没了、连撤销都没
// 写上的，重启后的巡检把待定行放回去。
func TestSteerSurvivesStopAndRestart(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		store := newSteerInboundStore()
		provider := newSteerSettleProvider(nil, 0)
		runtime := newQueuedTestRuntime(newQueueTestChannel(), store, provider)
		startTestRuntime(t, runtime)

		item, rootDone := steerIntoRoot(t, runtime, store, provider, runCtxOf(t, runtime))
		if err := runtime.Stop(); err != nil {
			t.Fatal(err)
		}
		<-rootDone
		waitForCondition(t, 3*time.Second, func() bool { return store.hasPendingRecord(item.ID) })
		if got := store.steerState(item.ID); got != "" {
			t.Fatalf("released steer left state %q", got)
		}

		channel := newQueueTestChannel()
		restarted := newQueuedTestRuntime(channel, store, newSteerSettleProvider(nil, 0))
		startTestRuntime(t, restarted)
		restarted.wakeInboundWorkers()
		waitForCondition(t, 5*time.Second, func() bool { return store.outcome(item.ID) == "replied" })
		if channel.sentCount() == 0 {
			t.Fatal("restarted runtime should answer the requeued message")
		}
	})

	t.Run("crash", func(t *testing.T) {
		store := newSteerInboundStore()
		follow := steerFollowEvent(time.Now().Unix())
		item := store.claimAs(t, follow, "old-process")
		if err := store.CompleteInboundSteer(context.Background(), item.ID, "old-process"); err != nil {
			t.Fatal(err)
		}

		channel := newQueueTestChannel()
		restarted := newQueuedTestRuntime(channel, store, newSteerSettleProvider(nil, 0))
		startTestRuntime(t, restarted)
		waitForCondition(t, 5*time.Second, func() bool { return store.outcome(item.ID) == "replied" })
		if _, releases := store.requeues(item.ID); releases != 1 {
			t.Fatalf("releases = %d, want the startup sweep to requeue the orphan", releases)
		}
		if channel.sentCount() == 0 {
			t.Fatal("restarted runtime should answer the orphaned steer")
		}
	})
}

// 巡检不碰本进程里还有轮次在管的待定接入消息，免得那一轮回出去以后再答一遍。
func TestSteerSweepSkipsLiveSteer(t *testing.T) {
	store := newSteerInboundStore()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetInboundEventStore(store)
	item := store.claimAs(t, steerFollowEvent(time.Now().Unix()), "worker-1")
	runtime.liveSteers = map[string]*steeredMessage{item.ID: {inboundID: item.ID}}
	if err := runtime.completeSteeredInbound(context.Background(), store, item, "worker-1"); err != nil {
		t.Fatal(err)
	}
	runtime.sweepInboundSteers(context.Background())
	if got := store.steerState(item.ID); got != "steer_pending" {
		t.Fatalf("live steer state = %q, want it left pending", got)
	}
}

// 撤销抢在入站 worker 收尾之前：worker 收尾时直接重排，不写待定。
func TestSteerReleasedBeforeWorkerCompletesRetries(t *testing.T) {
	store := newSteerInboundStore()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetInboundEventStore(store)
	item := store.claimAs(t, steerFollowEvent(time.Now().Unix()), "worker-1")
	entry := &steeredMessage{inboundID: item.ID}
	runtime.liveSteers = map[string]*steeredMessage{item.ID: entry}
	runtime.releaseSteered(context.Background(), []*steeredMessage{entry})
	if err := runtime.completeSteeredInbound(context.Background(), store, item, "worker-1"); err != nil {
		t.Fatal(err)
	}
	if retries, _ := store.requeues(item.ID); retries != 1 || !store.hasPendingRecord(item.ID) {
		t.Fatalf("retries=%d pending=%v, want the worker to requeue it", retries, store.hasPendingRecord(item.ID))
	}
	if got := store.steerState(item.ID); got != "" {
		t.Fatalf("state = %q, want no pending steer", got)
	}
	if runtime.liveSteer(item.ID) != nil {
		t.Fatal("settled and completed steer should leave liveSteers")
	}
}
