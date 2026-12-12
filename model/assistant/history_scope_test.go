// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestHistorySearchExplicitGroupFromPrivateDoesNotSearchOldAnswers(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(newSemanticTimelineStore())
	r.remember(chatHistoryTextEvent(110, "star", "月つきの", "original", "小星本人发言"))
	r.remember(MessageEvent{Kind: EventKindPrivate, UserID: "owner", Time: 111, MessageID: "old-answer", RawMessage: "小星有2378条消息", Outbound: true})
	tool := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindPrivate, UserID: "owner", Time: 200})
	raw, err := tool.Run(context.Background(), map[string]any{"operation": "search", "query": "小星", "scope": "current", "group_id": "group-1", "all_time": true})
	if err != nil {
		t.Fatal(err)
	}
	got := decodeHistoryPage(t, raw)
	if ids := historyLineIDs(got); len(ids) != 1 || ids[0] != "original" || got.GroupID != "group-1" || got.Scope != "current" {
		t.Fatalf("wrong actual scope: %+v", got)
	}
	if !strings.Contains(got.Message, "不是其中人物资料") {
		t.Fatal("missing provenance guidance")
	}
}

func TestHistorySearchExplicitGroupPermissions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		kind    EventKind
		user    string
		member  bool
		allowed bool
	}{
		{"private owner", true, EventKindPrivate, "owner", false, true},
		{"disabled", false, EventKindPrivate, "owner", false, false},
		{"private member", true, EventKindPrivate, "member", true, false},
		{"group member", true, EventKindGroup, "member", true, true},
		{"group stranger", true, EventKindGroup, "member", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &crossGroupMembershipChannel{allowed: map[string]bool{"group-1|member": tc.member}}
			r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(tc.enabled)}, channel, NewPluginManager(), nil, nil, nil, nil)
			r.SetMessageHistoryStore(newSemanticTimelineStore())
			r.remember(chatHistoryTextEvent(110, "star", "星", "original", "小星"))
			event := MessageEvent{Kind: tc.kind, UserID: tc.user, Time: 200}
			if tc.kind == EventKindGroup {
				event.GroupID = "group-2"
			}
			_, err := newDianaChatHistoryTool(r, event).Run(context.Background(), map[string]any{"operation": "search", "query": "小星", "group_id": "group-1", "all_time": true})
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v error=%v", tc.allowed, err)
			}
		})
	}
}

func TestHistoryRejectsConflictingOrIgnoredGroupScope(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	tool := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindPrivate, UserID: "owner"})
	for _, input := range []map[string]any{
		{"operation": "search", "query": "小星", "group_id": "group-1", "scope": "all"},
		{"operation": "recent", "group_id": "group-1"},
		{"operation": "search", "scope": "all"},
	} {
		if _, err := tool.Run(context.Background(), input); err == nil {
			t.Fatalf("silently accepted ambiguous scope: %v", input)
		}
	}
}
