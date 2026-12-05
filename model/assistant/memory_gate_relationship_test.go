// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"testing"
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

func newMemoryGateRelationshipRuntime(t *testing.T, reply string) (*Runtime, *memoryUserMemoryStore) {
	t.Helper()
	provider := &capturingLLMProvider{reply: reply}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	memory := newMemoryUserMemoryStore()
	runtime.SetUserMemoryStore(memory)
	return runtime, memory
}

func memoryGateTestEvent(userID, messageID, text string) MessageEvent {
	return MessageEvent{
		Kind: EventKindGroup, GroupID: "group", UserID: userID, SenderName: userID, MessageID: messageID,
		RawMessage: text, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

func TestMemoryGateRetryDoesNotReapplyFavorability(t *testing.T) {
	reply := `{"memories":[{"action":"upsert","key":"pref.cat","kind":"preference","topic":"宠物","content":"user 喜欢猫","evidence":"我喜欢猫","confidence":0.9,"importance":0.8,"visibility":"session"}],` +
		`"relationships":[{"user_id":"user","should_update":true,"delta":2,"confidence":0.96,"reason":"真诚感谢"}]}`
	runtime, memory := newMemoryGateRelationshipRuntime(t, reply)
	store := &failingApplyStructuredMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}, fail: true}
	runtime.SetStructuredMemoryStore(store)
	event := memoryGateTestEvent("user", "m1", "谢谢你，我喜欢猫")
	jobs := []MemoryJobPayload{{Kind: MemoryJobEvent, Session: sessionKey(event), Event: event}}

	if err := runtime.processEventMemoryJobs(context.Background(), store, jobs); err == nil {
		t.Fatal("expected memory write failure to fail the job")
	}
	if got := memory.profiles["user"].Favorability; got != 0 {
		t.Fatalf("favorability changed before memory write succeeded: %d", got)
	}

	store.fail = false
	if err := runtime.processEventMemoryJobs(context.Background(), store, jobs); err != nil {
		t.Fatal(err)
	}
	if got := memory.profiles["user"].Favorability; got != 2 {
		t.Fatalf("favorability after successful retry = %d, want 2 (applied once)", got)
	}
}

func TestMemoryGateIgnoresRelationshipsForNonSpeakers(t *testing.T) {
	reply := `{"memories":[],"relationships":[` +
		`{"user_id":"stranger","should_update":true,"delta":-3,"confidence":0.99,"reason":"旁人"},` +
		`{"user_id":"bob","source_index":0,"should_update":true,"delta":2,"confidence":0.96,"reason":"感谢"}]}`
	runtime, memory := newMemoryGateRelationshipRuntime(t, reply)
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
	if _, ok := memory.profiles["stranger"]; ok {
		t.Fatalf("relationship for a non-speaker must be ignored: %#v", memory.profiles["stranger"])
	}
	if got := memory.profiles["bob"].Favorability; got != 2 {
		t.Fatalf("bob favorability = %d, want 2", got)
	}
	// source_index 指向的是 alice 的消息，改分要挂在 bob 自己的那条上。
	changes := memory.favorabilityChanges["bob"]
	if len(changes) != 1 || changes[0].MessageID != "m2" {
		t.Fatalf("bob favorability changes = %#v, want attributed to m2", changes)
	}
}

func TestResolveMemoryGateRelationshipSource(t *testing.T) {
	ids := []string{"alice", "bob", "alice"}
	last := map[string]int{"alice": 2, "bob": 1}
	index := func(v int) *int { return &v }
	cases := []struct {
		name    string
		rel     memoryGateRelationshipItem
		wantUID string
		wantIdx int
		wantOK  bool
	}{
		{"matching index", memoryGateRelationshipItem{UserID: "alice", SourceIndex: index(0)}, "alice", 0, true},
		{"mismatched index falls back", memoryGateRelationshipItem{UserID: "bob", SourceIndex: index(0)}, "bob", 1, true},
		{"no index uses last", memoryGateRelationshipItem{UserID: "alice"}, "alice", 2, true},
		{"uid from index", memoryGateRelationshipItem{SourceIndex: index(1)}, "bob", 1, true},
		{"stranger rejected", memoryGateRelationshipItem{UserID: "carol"}, "", 0, false},
		{"empty multi-speaker rejected", memoryGateRelationshipItem{}, "", 0, false},
	}
	for _, tc := range cases {
		uid, idx, ok := resolveMemoryGateRelationshipSource(tc.rel, ids, last)
		if uid != tc.wantUID || idx != tc.wantIdx || ok != tc.wantOK {
			t.Errorf("%s: got (%q,%d,%v), want (%q,%d,%v)", tc.name, uid, idx, ok, tc.wantUID, tc.wantIdx, tc.wantOK)
		}
	}
	uid, idx, ok := resolveMemoryGateRelationshipSource(memoryGateRelationshipItem{}, []string{"solo", "solo"}, map[string]int{"solo": 1})
	if uid != "solo" || idx != 1 || !ok {
		t.Fatalf("single-speaker batch without attribution = (%q,%d,%v)", uid, idx, ok)
	}
}
