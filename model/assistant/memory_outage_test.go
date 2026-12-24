// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestMemoryOutagePauseGrowsAndClears(t *testing.T) {
	r := &Runtime{}
	now := time.Unix(1_700_000_000, 0)
	for i, want := range []time.Duration{1, 2, 4, 8, 10, 10} {
		want *= time.Minute
		if until := r.memoryOutageHold("bot-a", now); !until.IsZero() {
			t.Fatalf("round %d: 到点后要放行一批试探，却等到 %v", i, until)
		}
		if i > 0 {
			if until := r.memoryOutageHold("bot-a", now); until.IsZero() {
				t.Fatalf("round %d: 试探期间只放一批", i)
			}
		}
		if got := r.noteMemoryOutage("bot-a", now); got != want {
			t.Fatalf("round %d: pause = %v, want %v", i, got, want)
		}
		// 暂停前就发出去的另一批这时才失败，不能再翻倍。
		if got := r.noteMemoryOutage("bot-a", now.Add(time.Second)); got != want-time.Second {
			t.Fatalf("round %d: 同一次故障重复计数，pause = %v", i, got)
		}
		if until := r.memoryOutageHold("bot-a", now.Add(want-time.Second)); !until.Equal(now.Add(want)) {
			t.Fatalf("round %d: hold until %v, want %v", i, until, now.Add(want))
		}
		if until := r.memoryOutageHold("bot-b", now); !until.IsZero() {
			t.Fatal("一个机器人的上游故障不该停掉别的机器人")
		}
		now = now.Add(want)
	}
	r.clearMemoryOutage("bot-a")
	if until := r.memoryOutageHold("bot-a", now); !until.IsZero() {
		t.Fatal("恢复后不该再暂停")
	}
	if got := r.noteMemoryOutage("bot-a", now); got != time.Minute {
		t.Fatalf("恢复后再出故障要从头计，pause = %v", got)
	}
}

// outageMemoryStore 依次交出几批任务，记下它们怎样被放回队列。
type outageMemoryStore struct {
	*testStructuredMemoryStore
	mu       sync.Mutex
	pending  []MemoryJob
	deferred map[string]time.Time
	refund   map[string]time.Time
}

func (s *outageMemoryStore) ClaimNextMemoryJob(context.Context, string, time.Time) (MemoryJob, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return MemoryJob{}, false, nil
	}
	job := s.pending[0]
	s.pending = s.pending[1:]
	return job, true, nil
}

func (s *outageMemoryStore) DeferMemoryJob(_ context.Context, id, _ string, availableAt time.Time, _ string, refundCutoff time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deferred[id], s.refund[id] = availableAt, refundCutoff
	return nil
}

func (s *outageMemoryStore) deferredCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.deferred)
}

type outageMemoryProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *outageMemoryProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return nil, errors.New("503 Service Unavailable")
}

// 上游不可用时第一批失败后整队暂停：后面几批不再调用模型，原样放回队列且不计次。
func TestMemoryWorkerPausesQueueDuringUpstreamOutage(t *testing.T) {
	previous := llmTransientRetryDelay
	llmTransientRetryDelay = 0
	t.Cleanup(func() { llmTransientRetryDelay = previous })
	provider := &outageMemoryProvider{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	store := &outageMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}, deferred: map[string]time.Time{}, refund: map[string]time.Time{}}
	for _, id := range []string{"j1", "j2", "j3"} {
		store.pending = append(store.pending, MemoryJob{ID: id, Attempts: 1, Payload: MemoryJobPayload{
			Kind: MemoryJobEvent, ProfileID: "bot-a", Session: "group:30001",
			Event: MessageEvent{Kind: EventKindGroup, ProfileID: "bot-a", GroupID: "30001", UserID: "10001", MessageID: id, Time: time.Now().Unix(),
				Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "我最近开始学吉他了，每天练一小时"}}}},
		}})
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.runMemoryWorker(ctx, "owner", store)
	}()
	waitForCondition(t, 5*time.Second, func() bool { return store.deferredCount() == 3 })
	cancel()
	<-done

	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if want := llmTransientMaxRetries + 1; calls != want {
		t.Fatalf("模型被调用 %d 次，want %d（只有第一批，且不去掉工具重发）", calls, want)
	}
	for _, id := range []string{"j2", "j3"} {
		if wait := time.Until(store.deferred[id]); wait <= 0 || wait > memoryOutagePauseBase {
			t.Fatalf("%s 延后 %v，want 等到暂停结束", id, wait)
		}
		if !store.refund[id].Equal(time.Unix(0, 0)) {
			t.Fatalf("%s 没跑过却可能被计次：%v", id, store.refund[id])
		}
	}
}
