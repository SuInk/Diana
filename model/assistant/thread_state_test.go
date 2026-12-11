// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type memoryThreadStateStore struct {
	mu    sync.Mutex
	items []ThreadState
	err   error
}

func (s *memoryThreadStateStore) PutThreadState(_ context.Context, request ThreadStatePutRequest) (ThreadState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return ThreadState{}, s.err
	}
	if request.Scope == "" {
		request.Scope = ThreadStateScopeUser
	}
	request.UserID = threadStateScopeUserID(request.Scope, request.UserID)
	for index := range s.items {
		item := &s.items[index]
		if item.ProfileID == request.ProfileID && item.Session == request.Session && item.UserID == request.UserID && item.TaskKind == request.TaskKind && item.Status == ThreadStateActive {
			if request.Scope == ThreadStateScopeSession && request.ExpectedVersion <= 0 {
				return ThreadState{}, ErrThreadStateVersionConflict
			}
			if request.ExpectedVersion > 0 && request.ExpectedVersion != item.Version {
				return ThreadState{}, ErrThreadStateVersionConflict
			}
			item.State = append(json.RawMessage(nil), request.State...)
			item.Version++
			item.UpdatedAt = request.Now
			item.ExpiresAt = request.ExpiresAt
			return *item, nil
		}
	}
	item := ThreadState{
		ID: fmt.Sprintf("state-%d", len(s.items)+1), ProfileID: request.ProfileID, Session: request.Session,
		UserID: request.UserID, Scope: request.Scope, TaskKind: request.TaskKind, State: append(json.RawMessage(nil), request.State...),
		Version: 1, Status: ThreadStateActive, CreatedAt: request.Now, UpdatedAt: request.Now, ExpiresAt: request.ExpiresAt,
	}
	s.items = append(s.items, item)
	return item, nil
}

func (s *memoryThreadStateStore) ListActiveThreadStates(_ context.Context, profileID, session, userID string, now time.Time, limit int) ([]ThreadState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	out := make([]ThreadState, 0, limit)
	for _, item := range s.items {
		if item.ProfileID == profileID && item.Session == session && (item.UserID == userID || item.Scope == ThreadStateScopeSession) && item.Status == ThreadStateActive && item.ExpiresAt.After(now) {
			item.State = append(json.RawMessage(nil), item.State...)
			out = append(out, item)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *memoryThreadStateStore) EndThreadState(_ context.Context, request ThreadStateEndRequest) (ThreadState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return ThreadState{}, s.err
	}
	if request.Scope == "" {
		request.Scope = ThreadStateScopeUser
	}
	request.UserID = threadStateScopeUserID(request.Scope, request.UserID)
	for index := range s.items {
		item := &s.items[index]
		if item.ProfileID == request.ProfileID && item.Session == request.Session && item.UserID == request.UserID && item.TaskKind == request.TaskKind && item.Status == ThreadStateActive {
			if request.Scope == ThreadStateScopeSession && request.ExpectedVersion <= 0 {
				return ThreadState{}, ErrThreadStateVersionConflict
			}
			if request.ExpectedVersion > 0 && request.ExpectedVersion != item.Version {
				return ThreadState{}, ErrThreadStateVersionConflict
			}
			item.State = nil
			item.Version++
			item.Status = request.Status
			item.UpdatedAt = request.Now
			return *item, nil
		}
	}
	return ThreadState{}, fmt.Errorf("not found")
}

func TestThreadStateSharedGomokuKeepsOneCanonicalBoard(t *testing.T) {
	store := &memoryThreadStateStore{}
	now := time.Date(2026, 9, 4, 15, 22, 0, 0, time.Local)
	runtime := NewRuntime(BotConfig{}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.now = func() time.Time { return now }
	runtime.SetThreadStateStore(store)

	eventA := MessageEvent{ProfileID: "bot-1", Kind: EventKindGroup, GroupID: "group-1", UserID: "player-a", MessageID: "m1"}
	toolA := newDianaThreadStateTool(runtime, eventA)
	if _, err := toolA.Run(context.Background(), map[string]any{
		"operation": "set", "scope": "session", "task_kind": "game.gomoku",
		"state": map[string]any{
			"board_size": 15,
			"moves":      []any{map[string]any{"color": "black", "point": "H8"}},
			"next":       "white",
		},
	}); err != nil {
		t.Fatal(err)
	}

	eventB := eventA
	eventB.UserID = "player-b"
	eventB.MessageID = "m2"
	contextB := runtime.privateThreadStateContext(context.Background(), eventB)
	if !strings.Contains(contextB, `"scope":"session"`) || !strings.Contains(contextB, `"point":"H8"`) {
		t.Fatalf("player B did not receive the shared board: %q", contextB)
	}
	toolB := newDianaThreadStateTool(runtime, eventB)
	updated, err := toolB.Run(context.Background(), map[string]any{
		"operation": "set", "scope": "session", "task_kind": "game.gomoku", "expected_version": 1,
		"state": map[string]any{
			"board_size": 15,
			"moves": []any{
				map[string]any{"color": "black", "point": "H8"},
				map[string]any{"color": "white", "point": "I8"},
			},
			"next": "black",
		},
	})
	if err != nil || !strings.Contains(updated, `"version":2`) {
		t.Fatalf("player B update = %q, err=%v", updated, err)
	}

	eventC := eventA
	eventC.UserID = "player-c"
	eventC.MessageID = "m3"
	toolC := newDianaThreadStateTool(runtime, eventC)
	if _, err := toolC.Run(context.Background(), map[string]any{
		"operation": "set", "scope": "session", "task_kind": "game.gomoku", "expected_version": 1,
		"state": map[string]any{"moves": []any{map[string]any{"color": "black", "point": "G9"}}},
	}); !errors.Is(err, ErrThreadStateVersionConflict) {
		t.Fatalf("stale parallel move error = %v", err)
	}
	contextC := runtime.privateThreadStateContext(context.Background(), eventC)
	if !strings.Contains(contextC, `"version":2`) || !strings.Contains(contextC, `"point":"I8"`) {
		t.Fatalf("player C did not receive canonical version 2: %q", contextC)
	}

	if _, err := toolC.Run(context.Background(), map[string]any{
		"operation": "complete", "scope": "session", "task_kind": "game.gomoku", "expected_version": 2,
	}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []MessageEvent{eventA, eventB, eventC} {
		if got := runtime.privateThreadStateContext(context.Background(), event); got != "" {
			t.Fatalf("completed shared game still visible to %s: %q", event.UserID, got)
		}
	}
	if len(store.items) != 1 || store.items[0].UserID != "" || store.items[0].Scope != ThreadStateScopeSession || store.items[0].Status != ThreadStateCompleted {
		t.Fatalf("gomoku split into parallel states: %#v", store.items)
	}
}

func TestThreadStateToolPersistsAndInjectsPrivateContext(t *testing.T) {
	store := &memoryThreadStateStore{}
	now := time.Date(2026, 9, 1, 15, 24, 0, 0, time.Local)
	runtime := NewRuntime(BotConfig{}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.now = func() time.Time { return now }
	runtime.SetThreadStateStore(store)
	event := MessageEvent{ProfileID: "bot-1", Kind: EventKindGroup, GroupID: "group-1", UserID: "user-a", MessageID: "m1"}
	tool := newDianaThreadStateTool(runtime, event)
	const exampleToken, plainCredential = "ghp_" + "example000000000000000", "this-value-has-no-token-prefix"

	output, err := tool.Run(context.Background(), map[string]any{
		"operation": "set", "task_kind": "guess.character",
		"state": map[string]any{"target": "DIO", "rules": []any{"yes", "no", "uncertain"}, "example": exampleToken, "api_key": plainCredential},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, `"target":"DIO"`) {
		t.Fatalf("tool output = %s", output)
	}
	contextText := runtime.privateThreadStateContext(context.Background(), event)
	if !strings.Contains(contextText, privateThreadStateMarker) || !strings.Contains(contextText, `"target":"DIO"`) ||
		strings.Contains(contextText, exampleToken) || strings.Contains(contextText, plainCredential) {
		t.Fatalf("private context = %q", contextText)
	}
	other := event
	other.UserID = "user-b"
	if got := runtime.privateThreadStateContext(context.Background(), other); got != "" {
		t.Fatalf("state leaked to another user: %q", got)
	}

	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "complete", "task_kind": "guess.character", "expected_version": float64(1),
	}); err != nil {
		t.Fatal(err)
	}
	if got := runtime.privateThreadStateContext(context.Background(), event); got != "" {
		t.Fatalf("completed state still injected: %q", got)
	}
}

func TestLongThreadStateUsesToolReferenceInStatus(t *testing.T) {
	runtime, _ := threadStateTestRuntime(t)
	event := MessageEvent{ProfileID: "bot-1", Kind: EventKindGroup, GroupID: "group-1", UserID: "user-a", MessageID: "m1"}
	ctx := context.Background()
	tool := newDianaThreadStateTool(runtime, event)
	details := strings.Repeat("x", threadStateInlineStatusBytes+1)
	if _, err := tool.Run(ctx, map[string]any{
		"operation": "set", "scope": "session", "task_kind": "game.gomoku",
		"state": map[string]any{"moves": details},
	}); err != nil {
		t.Fatal(err)
	}
	status := turnStatusMessage(ctx, nil, runtime.privateThreadStateContext(ctx, event))
	if !status.Transient || !strings.Contains(status.Content, `"task_kind":"game.gomoku"`) ||
		!strings.Contains(status.Content, `"read_via":`) || strings.Contains(status.Content, details) {
		t.Fatalf("status should carry a tool reference without the full state: %s", status.Content)
	}
	retrieved, err := tool.Run(ctx, map[string]any{
		"operation": "get", "scope": "session", "task_kind": "game.gomoku",
	})
	if err != nil || !strings.Contains(retrieved, details) {
		t.Fatalf("full thread state should remain readable: %q, %v", retrieved, err)
	}
}

type threadStateAgentClient struct {
	store *memoryThreadStateStore
	turn  int
}

func (c *threadStateAgentClient) Generate(_ context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	c.turn++
	if c.turn == 1 {
		return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{
			ID: "call-state", Name: dianaThreadStateToolName,
			Arguments: map[string]any{
				"operation": "set", "task_kind": "guess.character",
				"state": map[string]any{"target": "DIO"},
			},
		}}}, nil
	}
	items, _ := c.store.ListActiveThreadStates(context.Background(), "bot-1", "group:group-1", "user-a", time.Now().Add(-time.Hour), 4)
	if len(items) != 1 || !strings.Contains(string(items[0].State), "DIO") {
		return nil, fmt.Errorf("state was not committed before final response")
	}
	return &llm.GenerateResponse{Text: `{"action":"final","content":"准备好了"}`}, nil
}

func TestAgentCommitsThreadStateBeforeReadyReply(t *testing.T) {
	store := &memoryThreadStateStore{}
	runtime := NewRuntime(BotConfig{}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetThreadStateStore(store)
	event := MessageEvent{ProfileID: "bot-1", Kind: EventKindGroup, GroupID: "group-1", UserID: "user-a", MessageID: "m1"}
	client := &threadStateAgentClient{store: store}
	runner, err := agent.NewRunner(client, agent.Config{WorkDir: t.TempDir(), MaxSteps: 2}, agent.NewToolRegistry(newDianaThreadStateTool(runtime, event)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runner.Close() }()
	response, err := runner.Run(context.Background(), agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "默想一个角色，准备好了吗"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "准备好了" || client.turn != 2 {
		t.Fatalf("response = %#v, turns=%d", response, client.turn)
	}
}

func TestThreadStatePromptAndPermissions(t *testing.T) {
	store := &memoryThreadStateStore{}
	runtime := NewRuntime(BotConfig{}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetThreadStateStore(store)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"}
	// 「先 set 成功再说准备好了」写在 thread_state 的描述里，目录写全文。
	if desc := newDianaThreadStateTool(runtime, event).Description(); !strings.Contains(desc, "必须先 set 成功") {
		t.Fatalf("thread_state description missing commit rule: %q", desc)
	}
	if !(RelationshipPolicy{}).allowedAgentToolNames()[dianaThreadStateToolName] {
		t.Fatal("ordinary members cannot use private thread state")
	}
}

// 调用链只在后台可见，thread_state 写进去和读出来的内容要照实显示：多轮任务出错时
// （线上一局猜谜游戏中途换了谜底）只能靠它核对每一步。跨轮携带仍然不带状态内容。
func TestThreadStateDebugTraceShowsStateButCarryoverExcludesIt(t *testing.T) {
	secret := "DIO-PRIVATE-TARGET"
	req := llm.GenerateRequest{Messages: []llm.Message{
		turnStatusMessage(context.Background(), nil, "transient-"+secret),
		{Role: llm.RoleUser, Content: privateThreadStateMarker + ` [{"state":{"target":"` + secret + `"}}]`},
		{
			Role: llm.RoleAssistant,
			ToolCalls: []llm.ToolCall{{
				Name: dianaThreadStateToolName,
				Arguments: map[string]any{
					"operation": "set",
					"task_kind": "guess.character",
					"state":     map[string]any{"target": secret},
				},
			}},
		},
		{Role: llm.RoleTool, ToolName: dianaThreadStateToolName, Content: `{"state":{"target":"` + secret + `"}}`},
	}}
	sanitized := sanitizeDebugGenerateRequest(req)
	encoded, _ := json.Marshal(sanitized)
	if strings.Count(string(encoded), secret) != 3 {
		t.Fatalf("调用链应省略本轮状态，保留既有工具调用记录：%s", encoded)
	}
	sanitized.Messages[2].ToolCalls[0].Arguments["state"] = "mutated"
	if req.Messages[2].ToolCalls[0].Arguments["state"] == "mutated" {
		t.Fatal("调试记录和原请求共用了同一份工具参数")
	}
	response := sanitizeDebugGenerateResponse(req, &llm.GenerateResponse{Text: secret, ToolCalls: req.Messages[2].ToolCalls})
	encoded, _ = json.Marshal(response)
	if !strings.Contains(string(encoded), secret) {
		t.Fatalf("调用链里的模型回复应显示状态内容：%s", encoded)
	}
	entries := agentCarryoverEntries([]agent.Step{{Tool: dianaThreadStateToolName, Input: map[string]any{"state": secret}, Output: secret}})
	if len(entries) != 0 {
		t.Fatalf("private state entered carryover: %#v", entries)
	}
}
