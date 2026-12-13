// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"strings"
	"testing"
)

func TestTextDraftRevisions(t *testing.T) {
	ctx := context.WithValue(t.Context(), textDraftsKey{}, &textDrafts{})
	const before = "x\n  x\nend\n"
	id := SaveTextDraft(ctx, map[string]any{"content": before})
	input := map[string]any{"draft_id": id, "format": "markdown", "edits": []any{
		map[string]any{"old_text": "  x\n", "new_text": "  end\n\n"},
		map[string]any{"old_text": "end\n", "new_text": ""},
	}}
	out, err := ResolveTextDraft(ctx, input, true)
	if err != nil || out["content"] != "x\n  end\n\n" || out["format"] != "markdown" || out["edits"] != nil || input["content"] != nil || input["draft_id"] != id {
		t.Fatalf("resolved=%v, input=%v, err=%v", out, input, err)
	}
	next := SaveTextDraft(ctx, out)
	if id == "" || next == "" || next == id || SaveTextDraft(ctx, out) != next {
		t.Fatal("expected distinct, stable revisions")
	}
	for _, bad := range []map[string]any{
		{"draft_id": id, "edits": map[string]any{"old_text": "x", "new_text": "y"}},
		{"draft_id": id, "edits": map[string]any{"old_text": "end"}},
		{"draft_id": id, "edits": []any{map[string]any{"old_text": "end", "new_text": "z"}, map[string]any{"old_text": "missing", "new_text": "z"}}},
		{"draft_id": id, "content": before}, {"draft_id": id, "path": "a"}, {"draft_id": id, "paths": []any{"a"}},
		{"edits": input["edits"], "content": before},
	} {
		if _, err := ResolveTextDraft(ctx, bad, true); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if _, err := ResolveTextDraft(ctx, input, false); err == nil {
		t.Fatal("delivery accepted unchecked edits")
	}
	for key, want := range map[string]string{id: before, next: "x\n  end\n\n"} {
		got, err := ResolveTextDraft(ctx, map[string]any{"draft_id": key}, false)
		if err != nil || got["content"] != want {
			t.Fatalf("snapshot changed: %v %v", got, err)
		}
	}
}

func TestTextDraftScopeAndBounds(t *testing.T) {
	ctx := context.WithValue(t.Context(), textDraftsKey{}, &textDrafts{})
	if SaveTextDraft(ctx, map[string]any{"path": "test", "content": "private"}) != "" || SaveTextDraft(ctx, map[string]any{"content": strings.Repeat("x", MaxAllowedReadFileMaxBytes+1)}) != "" {
		t.Fatal("unexpected draft")
	}
	ambiguous := SaveTextDraft(ctx, map[string]any{"content": "aaa"})
	if _, err := ResolveTextDraft(ctx, map[string]any{"draft_id": ambiguous, "edits": map[string]any{"old_text": "aa", "new_text": "a"}}, true); err == nil {
		t.Fatal("overlapping matches were treated as unique")
	}
	id := SaveTextDraft(ctx, map[string]any{"content": "first"})
	ref := map[string]any{"draft_id": id}
	other := context.WithValue(ctx, textDraftsKey{}, &textDrafts{})
	if _, err := ResolveTextDraft(other, ref, false); err == nil {
		t.Fatal("parent draft leaked")
	}
	for i := 1; i <= maxTextDrafts; i++ {
		SaveTextDraft(ctx, map[string]any{"content": strings.Repeat("b", i)})
	}
	if _, err := ResolveTextDraft(ctx, ref, false); err == nil {
		t.Fatal("old draft not evicted")
	}
}
