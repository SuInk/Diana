// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// checkpointInboundStore 在内存队列上加检查点存储。
type checkpointInboundStore struct {
	*memoryInboundEventStore
	cpMu        sync.Mutex
	checkpoints map[string][]byte
}

func newCheckpointInboundStore() *checkpointInboundStore {
	return &checkpointInboundStore{memoryInboundEventStore: newMemoryInboundEventStore(), checkpoints: map[string][]byte{}}
}

func (s *checkpointInboundStore) LoadTurnCheckpoint(_ context.Context, id string) ([]byte, bool, error) {
	s.cpMu.Lock()
	defer s.cpMu.Unlock()
	payload, ok := s.checkpoints[id]
	return payload, ok, nil
}

func (s *checkpointInboundStore) SaveTurnCheckpoint(_ context.Context, id string, payload []byte) error {
	s.cpMu.Lock()
	defer s.cpMu.Unlock()
	s.checkpoints[id] = append([]byte(nil), payload...)
	return nil
}

func (s *checkpointInboundStore) DeleteTurnCheckpoint(_ context.Context, id string) error {
	s.cpMu.Lock()
	defer s.cpMu.Unlock()
	delete(s.checkpoints, id)
	return nil
}

func (s *checkpointInboundStore) checkpoint(t *testing.T, id string) (turnCheckpointPayload, bool) {
	t.Helper()
	s.cpMu.Lock()
	payload, ok := s.checkpoints[id]
	s.cpMu.Unlock()
	if !ok {
		return turnCheckpointPayload{}, false
	}
	var saved turnCheckpointPayload
	if err := json.Unmarshal(payload, &saved); err != nil {
		t.Fatal(err)
	}
	return saved, true
}

func (s *checkpointInboundStore) state(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record := s.records[id]; record != nil {
		return record.state
	}
	return ""
}

const redoNoteMarker = "【这一轮上一版已经执行过的工具】"

// lookupDoneMarker 是 search(action=chat) 查聊天记录成功后的结果开头。
const lookupDoneMarker = "chat_history 执行成功"

// resumeProvider 先查一次聊天记录；拿到结果后的下一次规划卡住，直到服务关停取消它。
// resumed 为真时是重启后的那个进程：它必须带着上一进程的工具结果接着答，不能从头查。
type resumeProvider struct {
	t       *testing.T
	resumed bool
	// mustContain 是重启后第一次规划必须看得到的内容。
	mustContain []string
	mustLack    []string

	mu       sync.Mutex
	blocked  chan struct{}
	searches int
	planned  []string
}

func (p *resumeProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	body := requestText(req)
	switch {
	case strings.Contains(body, "发送前审核器"):
		return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
	case len(req.Tools) == 0:
		return &llm.GenerateResponse{Text: `{}`}, nil
	}
	p.mu.Lock()
	p.planned = append(p.planned, body)
	p.mu.Unlock()
	finalize := func(text string) (*llm.GenerateResponse, error) {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "final", Name: "send", Arguments: map[string]any{"content": text}}}}, nil
	}
	if p.resumed {
		if !strings.Contains(body, redoNoteMarker) {
			p.t.Errorf("resumed turn started over without its checkpoint: %s", body)
			return finalize("从头来了")
		}
		for _, want := range p.mustContain {
			if !strings.Contains(body, want) {
				p.t.Errorf("resumed request lacks %q", want)
			}
		}
		for _, unwanted := range p.mustLack {
			if strings.Contains(body, unwanted) {
				p.t.Errorf("resumed request still has %q", unwanted)
			}
		}
		return finalize("调查结果：确有其事")
	}
	if strings.Contains(body, lookupDoneMarker) {
		close(p.blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	p.mu.Lock()
	p.searches++
	p.mu.Unlock()
	return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{ID: "t1", Name: "search", Arguments: map[string]any{"action": "chat", "operation": "recent"}}}}, nil
}

func newCheckpointTestRuntime(channel Channel, store InboundEventStore, provider LLMProvider) *Runtime {
	disabled := false
	cfg := BotConfig{Enabled: true, BotAccount: "42", GroupTriggers: []string{"Diana"}, OneBotAccessToken: "test-token",
		AgentEnabled: true, BotReplyLoopDetectionEnabled: &disabled, PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionAll}}
	runtime := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.SetInboundEventStore(store)
	return runtime
}

// 重启打断一轮：排空等不到它跑完，关停后检查点留着；下一个进程领到同一条事件，带着
// 上一进程已经做过的工具调用接着答，不从头再查，整轮只发一次。
func TestInboundTurnResumesFromCheckpointAfterShutdown(t *testing.T) {
	store := newCheckpointInboundStore()
	event := queuedDirectTestEvent("resume-1", time.Now().Unix())
	id, inserted, err := store.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	channel := newQueueTestChannel()
	first := &resumeProvider{t: t, blocked: make(chan struct{})}
	runtime := newCheckpointTestRuntime(channel, store, first)
	startTestRuntime(t, runtime)
	select {
	case <-first.blocked:
	case <-time.After(10 * time.Second):
		first.mu.Lock()
		planned := append([]string(nil), first.planned...)
		first.mu.Unlock()
		last := ""
		if len(planned) > 0 {
			last = planned[len(planned)-1]
			if len(last) > 1500 {
				last = last[len(last)-1500:]
			}
		}
		t.Fatalf("first turn never reached its second planning step: planned=%d sent=%d last=%s", len(planned), channel.sentCount(), last)
	}
	saved, ok := store.checkpoint(t, id)
	if !ok || len(saved.Steps) != 1 || saved.Steps[0].Error != "" {
		t.Fatalf("checkpoint after the first batch = %+v ok=%v", saved.Steps, ok)
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	remaining := runtime.Drain(drainCtx)
	cancel()
	if remaining != 1 {
		t.Fatalf("drain remaining = %d, want the blocked turn", remaining)
	}
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := store.state(id); got != "pending" {
		t.Fatalf("interrupted event state = %q, want pending", got)
	}
	if _, ok := store.checkpoint(t, id); !ok {
		t.Fatal("shutdown dropped the checkpoint")
	}
	if got := channel.sentCount(); got != 0 {
		t.Fatalf("interrupted turn sent %d message(s)", got)
	}

	second := &resumeProvider{t: t, resumed: true, mustContain: []string{lookupDoneMarker}}
	restarted := newCheckpointTestRuntime(channel, store, second)
	startTestRuntime(t, restarted)
	waitForCondition(t, 10*time.Second, func() bool { return store.isDone(id) })
	if err := restarted.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := channel.sentCount(); got != 1 {
		t.Fatalf("sent = %d, want the resumed reply once", got)
	}
	if first.searches != 1 || second.searches != 0 {
		t.Fatalf("searches first=%d second=%d, want the lookup done once", first.searches, second.searches)
	}
	if _, ok := store.checkpoint(t, id); ok {
		t.Fatal("checkpoint must be cleared when the event completes")
	}
}

// 关停时留在工作区里跑的命令：续跑先等它跑完，把被打断的那一步换成命令的真结果。
func TestInboundTurnResumeAdoptsDetachedWorkspaceCommand(t *testing.T) {
	store := newCheckpointInboundStore()
	event := queuedDirectTestEvent("resume-box", time.Now().Unix())
	id, _, err := store.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
	if err != nil {
		t.Fatal(err)
	}
	interrupted := agent.ToolObservationText(boxCommandToolName, agent.ShutdownInterruptedToolError+"命令还在工作区里运行", false)
	saved := turnCheckpointPayload{
		Version: turnCheckpointVersion,
		SavedAt: time.Now(),
		Messages: checkpointMessagesFrom([]llm.Message{
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "b1", Name: boxCommandToolName, Arguments: map[string]any{"command": "./build.sh"}}}},
			{Role: llm.RoleTool, ToolCallID: "b1", ToolName: boxCommandToolName, ToolError: true, Content: interrupted},
		}),
		Steps: []agent.Step{{Index: 1, Tool: boxCommandToolName, Input: map[string]any{"command": "./build.sh"}, Error: agent.ShutdownInterruptedToolError, Interrupted: true}},
		Runs:  []detachedBoxRun{{Tool: boxCommandToolName, BoxKey: "k", Command: "./build.sh", RunID: "abc123", OutputPath: "/work/s-x/.output/a-abc123.log", StartedAt: time.Now(), TimeoutMS: 600000}},
	}
	payload, _ := json.Marshal(saved)
	_ = store.SaveTurnCheckpoint(context.Background(), id, payload)

	channel := newQueueTestChannel()
	provider := &resumeProvider{t: t, resumed: true, mustContain: []string{"第 3 步完成"}, mustLack: []string{agent.ShutdownInterruptedToolError}}
	runtime := newCheckpointTestRuntime(channel, store, provider)
	var adopted []string
	runtime.adoptBoxRun = func(_ context.Context, run detachedBoxRun) (string, error) {
		adopted = append(adopted, run.RunID)
		return `{"exit_code":0,"output":"第 3 步完成"}`, nil
	}
	startTestRuntime(t, runtime)
	waitForCondition(t, 10*time.Second, func() bool { return store.isDone(id) })
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	if len(adopted) != 1 || adopted[0] != "abc123" {
		t.Fatalf("adopted = %v", adopted)
	}
	if got := channel.sentCount(); got != 1 {
		t.Fatalf("sent = %d", got)
	}
}

// 排空期间不再认领新事件；等在途的跑完，或宽限用完就返回剩下的条数。
func TestRuntimeDrainStopsClaimingAndWaits(t *testing.T) {
	runtime := newQueuedTestRuntime(newQueueTestChannel(), newMemoryInboundEventStore(), nil)
	runtime.setInboundReady(true)
	runtime.inboundInFlight.Store(1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	if remaining := runtime.Drain(ctx); remaining != 1 {
		t.Fatalf("remaining = %d", remaining)
	}
	cancel()
	if _, ready := runtime.inboundClaimOptions(); ready {
		t.Fatal("draining runtime still claims inbound events")
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		runtime.inboundInFlight.Store(0)
	}()
	if remaining := runtime.Drain(context.Background()); remaining != 0 {
		t.Fatalf("remaining after the turn finished = %d", remaining)
	}
}

// 关停时工具先登记脱离的命令，runner 随后才写被打断的那一批：后写的那一批不能把
// 登记丢掉（12-19 miku 实测：续跑没有等那条命令，模型又开了一条）。
func TestTurnCheckpointKeepsDetachedRunAcrossBatchSave(t *testing.T) {
	store := newCheckpointInboundStore()
	runtime := newCheckpointTestRuntime(newQueueTestChannel(), store, nil)
	ctx := runtime.withTurnCheckpoint(context.Background(), "evt-1")
	c := turnCheckpointFromContext(ctx)
	c.noteDetachedRun(detachedBoxRun{Tool: boxCommandToolName, RunID: "abc123", OutputPath: "/work/s-x/.output/a-abc123.log"})
	c.saveExecuted(agent.ExecutedTools{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "工具 bash 执行失败"}},
		Steps:    []agent.Step{{Tool: boxCommandToolName, Interrupted: true}},
	})
	saved, ok := store.checkpoint(t, "evt-1")
	if !ok || len(saved.Runs) != 1 || saved.Runs[0].RunID != "abc123" || len(saved.Steps) != 1 {
		t.Fatalf("checkpoint = %+v ok=%v", saved, ok)
	}
	// 下一个进程续跑接上命令后，登记清掉。
	resumed := turnCheckpointFromContext(runtime.withTurnCheckpoint(context.Background(), "evt-1"))
	runtime.adoptBoxRun = func(context.Context, detachedBoxRun) (string, error) { return `{"exit_code":0}`, nil }
	if _, err := runtime.resumeTurnCheckpoint(context.Background(), resumed, resumed.takeResume()); err != nil {
		t.Fatal(err)
	}
	if saved, _ := store.checkpoint(t, "evt-1"); len(saved.Runs) != 0 {
		t.Fatalf("adopted runs still listed: %+v", saved.Runs)
	}
}
