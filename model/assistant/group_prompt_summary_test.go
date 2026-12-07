package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func summaryTestEvent() MessageEvent {
	return MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", SelfID: "10002", MessageID: "current", RawMessage: "Diana 帮我看看", Time: 100}
}

func setPromptSummary(r *Runtime, event MessageEvent, summary string) {
	r.mu.Lock()
	r.contextSummaries[sessionKey(event)] = summary
	r.mu.Unlock()
}

func TestGroupPromptSummaryUsesLatestSourceAndBudget(t *testing.T) {
	store := &promptSessionTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), states: map[string]GroupPromptSession{}}
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(store)
	event := summaryTestEvent()
	setPromptSummary(r, event, "旧摘要")
	if got, _ := r.promptContextSummary(event, "", 1000); got != "旧摘要" {
		t.Fatal(got)
	}
	setPromptSummary(r, event, "最新摘要 [图片]")
	if got, _ := r.promptContextSummary(event, "", 1000); got != "最新摘要" {
		t.Fatalf("latest source lost to checkpoint: %q", got)
	}
	source := strings.Repeat("一条很长的旧记录，需要给最新记录让位。\n", 200) + "最后一条记录。"
	setPromptSummary(r, event, source)
	want, wantReduced := r.fitOlderSummaryToBudget(source, 1000)
	got, reduced := r.promptContextSummary(event, "", 1000)
	if got != want || reduced != wantReduced || !reduced {
		t.Fatalf("budget not applied: reduced=%v wantReduced=%v", reduced, wantReduced)
	}
	restarted := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	restarted.SetMessageHistoryStore(store)
	want, wantReduced = r.fitOlderSummaryToBudget(got, minimumContextSummaryTokens/2)
	got, reduced = restarted.promptContextSummary(event, "", minimumContextSummaryTokens/2)
	if got != want || reduced != wantReduced {
		t.Fatal("restored summary bypassed fitting")
	}
	setPromptSummary(restarted, event, "")
	if got, _ := restarted.promptContextSummary(event, "", 1000); got != "" {
		t.Fatalf("explicitly empty source restored old checkpoint: %q", got)
	}
}

func TestGroupPromptSummaryTakeoverClearsCheckpoint(t *testing.T) {
	for _, takeover := range []string{"thread", "structured"} {
		t.Run(takeover, func(t *testing.T) {
			store := &promptSessionTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), states: map[string]GroupPromptSession{}}
			event := summaryTestEvent()
			r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			r.SetMessageHistoryStore(store)
			setPromptSummary(r, event, "不能复活的旧摘要")
			r.promptContextSummary(event, "", 1000)
			// Restart leaves only the durable fallback, which must also be suppressed.
			r = NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			r.SetMessageHistoryStore(store)
			thread := ""
			if takeover == "thread" {
				thread = "会话线程已接管"
			} else {
				r.SetStructuredMemoryStore(&testStructuredMemoryStore{})
			}
			if got, _ := r.promptContextSummary(event, thread, 1000); got != "" {
				t.Fatalf("takeover restored checkpoint: %q", got)
			}
			r = NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			r.SetMessageHistoryStore(store)
			if got, _ := r.promptContextSummary(event, "", 1000); got != "" {
				t.Fatalf("takeover failed to clear durable checkpoint: %q", got)
			}
		})
	}
}

type summaryRequestProvider struct {
	requests []llm.GenerateRequest
}

func (p *summaryRequestProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.requests = append(p.requests, req)
	return asSendReply(req, &llm.GenerateResponse{Text: "收到。"}), nil
}

type summaryCASStore struct {
	*promptSessionTestStore
	generation int64
	beforeSave func(GroupPromptSession)
	resetDone  chan struct{}
}

func (s *summaryCASStore) LoadGroupPromptSession(ctx context.Context, key, session string) (GroupPromptSession, error) {
	state, err := s.promptSessionTestStore.LoadGroupPromptSession(ctx, key, session)
	s.mu.Lock()
	state.Generation = s.generation
	s.mu.Unlock()
	return state, err
}

func (s *summaryCASStore) SaveGroupPromptSession(_ context.Context, key, _ string, state GroupPromptSession) (bool, error) {
	if s.beforeSave != nil {
		s.beforeSave(state)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.Generation != s.generation {
		return false, nil
	}
	s.states[key] = state
	return true, nil
}

func (s *summaryCASStore) ResetContextHistory(_ context.Context, _ string, _ time.Time) error {
	s.mu.Lock()
	s.generation++
	s.states = map[string]GroupPromptSession{}
	s.mu.Unlock()
	if s.resetDone != nil {
		close(s.resetDone)
	}
	return nil
}

func (s *summaryCASStore) ListContextMessageEvents(ctx context.Context, session string, limit int) ([]MessageEvent, error) {
	return s.ListRecentMessageEvents(ctx, session, limit)
}

func awaitSummarySignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("summary operation blocked (possible lock inversion or store I/O under runtime lock)")
	}
}

func TestGroupPromptSummaryConcurrentPublicationAndReset(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "newer_source"
		if reset {
			name = "reset"
		}
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			store := &summaryCASStore{promptSessionTestStore: &promptSessionTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), states: map[string]GroupPromptSession{}}, resetDone: make(chan struct{})}
			store.beforeSave = func(state GroupPromptSession) {
				if state.Checkpoint == "旧摘要" {
					close(entered)
					<-release
				}
			}
			r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			r.SetMessageHistoryStore(store)
			event := summaryTestEvent()
			setPromptSummary(r, event, "旧摘要")
			session := r.groupPromptSession(event)
			oldDone := make(chan struct{})
			var oldSummary string
			go func() { oldSummary, _ = r.promptContextSummary(event, "", 1000); close(oldDone) }()
			awaitSummarySignal(t, entered)
			newDone := make(chan struct{})
			if reset {
				go func() {
					if err := r.clearSessionHistory(event); err != nil {
						t.Error(err)
					}
					close(newDone)
				}()
				awaitSummarySignal(t, store.resetDone)
			} else {
				updated := make(chan struct{})
				go func() { setPromptSummary(r, event, "新摘要"); close(updated) }()
				awaitSummarySignal(t, updated)
				go func() { r.promptContextSummary(event, "", 1000); close(newDone) }()
			}
			unblock.Do(func() { close(release) })
			awaitSummarySignal(t, oldDone)
			awaitSummarySignal(t, newDone)
			want := "新摘要"
			if reset {
				want = ""
				if oldSummary != "" || !session.invalidated {
					t.Fatal("stale generation was accepted after reset")
				}
			}
			if got, _ := r.promptContextSummary(event, "", 1000); got != want {
				t.Fatalf("summary after concurrent work = %q, want %q", got, want)
			}
			restarted := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			restarted.SetMessageHistoryStore(store)
			if got, _ := restarted.promptContextSummary(event, "", 1000); got != want {
				t.Fatalf("durable summary after concurrent work = %q, want %q", got, want)
			}
		})
	}
}
