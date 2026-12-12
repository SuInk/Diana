// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"
)

// failingApplyStructuredMemoryStore 让记忆写入失败，模拟任务要整批重试的情形。
type failingApplyStructuredMemoryStore struct {
	*testStructuredMemoryStore
	fail bool
}

func (s *failingApplyStructuredMemoryStore) ApplyMemoryCandidates(ctx context.Context, request MemoryWriteRequest) ([]StructuredMemoryItem, error) {
	if s.fail {
		return nil, errors.New("database is locked")
	}
	return s.testStructuredMemoryStore.ApplyMemoryCandidates(ctx, request)
}

type memoryGateAIStore struct {
	*memoryUserMemoryStore
	UserAIJudgmentStore
	speakers []string
}

func (s *memoryGateAIStore) ObserveUserAI(_ context.Context, _ string, userID, _ string, _ float64, _ string) (UserAIJudgment, error) {
	s.speakers = append(s.speakers, userID)
	return UserAIJudgment{}, nil
}

func (s *memoryGateAIStore) ListLikelyAIUsers(context.Context) ([]UserAIRef, error) {
	return nil, nil
}

func newMemoryGateSpeakerRuntime(reply string) (*Runtime, *memoryGateAIStore) {
	provider := &capturingLLMProvider{reply: reply}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	now := time.Now()
	runtime.now = func() time.Time { return now }
	memory := &memoryGateAIStore{memoryUserMemoryStore: newMemoryUserMemoryStore()}
	runtime.SetUserMemoryStore(memory)
	return runtime, memory
}

func memoryGateTestEvent(userID, messageID, text string) MessageEvent {
	return MessageEvent{
		Kind: EventKindGroup, GroupID: "group", UserID: userID, SenderName: userID, MessageID: messageID,
		RawMessage: text, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

func TestMemoryGateRetryDoesNotReapplyMood(t *testing.T) {
	reply := `{"memories":[{"action":"upsert","key":"pref.cat","kind":"preference","topic":"宠物","content":"user 喜欢猫","evidence":"我喜欢猫","confidence":0.9,"importance":0.8,"visibility":"session"}],` +
		`"mood_delta":2}`
	runtime, _ := newMemoryGateSpeakerRuntime(reply)
	store := &failingApplyStructuredMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}, fail: true}
	runtime.SetStructuredMemoryStore(store)
	event := memoryGateTestEvent("user", "m1", "谢谢你，我喜欢猫")
	jobs := []MemoryJobPayload{{Kind: MemoryJobEvent, Session: sessionKey(event), Event: event}}

	if err := runtime.processEventMemoryJobs(context.Background(), store, jobs); err == nil {
		t.Fatal("expected memory write failure to fail the job")
	}
	if got := runtime.moodScore("", runtime.clock()); got != moodBaseline {
		t.Fatalf("mood changed before memory write succeeded: %v", got)
	}
	store.fail = false
	if err := runtime.processEventMemoryJobs(context.Background(), store, jobs); err != nil {
		t.Fatal(err)
	}
	if got := runtime.moodScore("", runtime.clock()); got != moodBaseline+2 {
		t.Fatalf("mood after retry=%v, want %v", got, moodBaseline+2)
	}
}

func TestMemoryGateIgnoresNonSpeakersAndDuplicateAIObservations(t *testing.T) {
	reply := `{"memories":[],"speaker_ai_batch":[
		{"user_id":"stranger","likelihood":0.99,"reason":"旁人"},
		{"user_id":"bob","source_index":0,"likelihood":0.94,"reason":"格式固定"},
		{"user_id":"bob","likelihood":0.99,"reason":"重复判断"}
	]}`
	runtime, memory := newMemoryGateSpeakerRuntime(reply)
	store := &testStructuredMemoryStore{}
	runtime.SetStructuredMemoryStore(store)
	alice := memoryGateTestEvent("alice", "m1", "今天天气不错呀")
	bob := memoryGateTestEvent("bob", "m2", "谢谢你帮我查资料")
	jobs := []MemoryJobPayload{
		{Kind: MemoryJobEvent, Session: sessionKey(alice), Event: alice},
		{Kind: MemoryJobEvent, Session: sessionKey(bob), Event: bob},
	}
	if err := runtime.processEventMemoryJobs(context.Background(), store, jobs); err != nil {
		t.Fatal(err)
	}
	if len(memory.speakers) != 1 || memory.speakers[0] != "bob" {
		t.Fatalf("observed AI judgments for %v, want only bob", memory.speakers)
	}
}

func TestResolveMemoryGateSpeakerSource(t *testing.T) {
	ids := []string{"alice", "bob", "alice"}
	last := map[string]int{"alice": 2, "bob": 1}
	index := func(v int) *int { return &v }
	cases := []struct {
		name        string
		observation memoryGateSpeakerAI
		wantUID     string
		wantIdx     int
		wantOK      bool
	}{
		{"matching index", memoryGateSpeakerAI{UserID: "alice", SourceIndex: index(0)}, "alice", 0, true},
		{"mismatched index falls back", memoryGateSpeakerAI{UserID: "bob", SourceIndex: index(0)}, "bob", 1, true},
		{"no index uses last", memoryGateSpeakerAI{UserID: "alice"}, "alice", 2, true},
		{"uid from index", memoryGateSpeakerAI{SourceIndex: index(1)}, "bob", 1, true},
		{"stranger rejected", memoryGateSpeakerAI{UserID: "carol"}, "", 0, false},
		{"empty multi-speaker rejected", memoryGateSpeakerAI{}, "", 0, false},
	}
	for _, tc := range cases {
		uid, idx, ok := resolveMemoryGateSpeakerSource(tc.observation, ids, last)
		if uid != tc.wantUID || idx != tc.wantIdx || ok != tc.wantOK {
			t.Errorf("%s: got (%q,%d,%v), want (%q,%d,%v)", tc.name, uid, idx, ok, tc.wantUID, tc.wantIdx, tc.wantOK)
		}
	}
	uid, idx, ok := resolveMemoryGateSpeakerSource(memoryGateSpeakerAI{}, []string{"solo", "solo"}, map[string]int{"solo": 1})
	if uid != "solo" || idx != 1 || !ok {
		t.Fatalf("single-speaker batch without attribution = (%q,%d,%v)", uid, idx, ok)
	}
}
