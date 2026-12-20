// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestRelocateGroupRelativeWording(t *testing.T) {
	item := StructuredMemoryItem{SourceGroupID: "-100200001", Content: "小A在本群说想换电脑，本群的接话概率是 25%"}
	names := map[string]string{"-100200001": "摸鱼小组"}
	cases := []struct {
		name  string
		event MessageEvent
		want  string
	}{
		{"private", MessageEvent{Kind: EventKindPrivate, UserID: "100200"}, "小A在「摸鱼小组」群（-100200001）说想换电脑，「摸鱼小组」群（-100200001）的接话概率是 25%"},
		{"other group", MessageEvent{Kind: EventKindGroup, GroupID: "-100200002"}, "小A在「摸鱼小组」群（-100200001）说想换电脑，「摸鱼小组」群（-100200001）的接话概率是 25%"},
		{"same group", MessageEvent{Kind: EventKindGroup, GroupID: "-100200001"}, item.Content},
	}
	for _, tc := range cases {
		if got := relocateGroupRelativeWording(item, tc.event, names); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	unnamed := StructuredMemoryItem{SourceGroupID: "-100200009", Content: "在本群说过"}
	if got := relocateGroupRelativeWording(unnamed, MessageEvent{Kind: EventKindPrivate}, names); got != "在群（-100200009）说过" {
		t.Errorf("unnamed group: got %q", got)
	}
	private := StructuredMemoryItem{Content: "本群以外的事"}
	if got := relocateGroupRelativeWording(private, MessageEvent{Kind: EventKindPrivate}, names); got != private.Content {
		t.Errorf("private-sourced memory changed: %q", got)
	}
}

func TestMemorySourceGroupIDIsMaskedForModel(t *testing.T) {
	scope := newIdentityPrivacyScopeWithSalt("test-salt")
	ctx := withIdentityPrivacyScope(context.Background(), scope)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "100200"}
	item := StructuredMemoryItem{SourceGroupID: "-1001002003004", Content: "在本群说过"}
	r := &Runtime{}
	names := r.memorySourceGroupNames(ctx, nil, []StructuredMemoryItem{item}, event)
	text := relocateGroupRelativeWording(item, event, names)
	if !strings.Contains(text, "-1001002003004") {
		t.Fatalf("relocated text lost group id: %q", text)
	}
	masked := scope.protectText(text)
	if strings.Contains(masked, "1001002003004") || !strings.Contains(masked, identityAlias("group")) {
		t.Fatalf("group id not masked: %q", masked)
	}
}
