// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

func TestGroupNamesByIDSkipsEventsWithoutName(t *testing.T) {
	ctx := context.Background()
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "names.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events := []assistant.MessageEvent{
		{Kind: assistant.EventKindGroup, GroupID: "100201", GroupName: "旧名", MessageID: "1", Time: 10, UserID: "100200", RawMessage: "a"},
		{Kind: assistant.EventKindGroup, GroupID: "100201", GroupName: "新名", MessageID: "2", Time: 20, UserID: "100200", RawMessage: "b"},
		// 机器人自己发的、没带群名的最新一条不能把名字盖掉。
		{Kind: assistant.EventKindGroup, GroupID: "100201", MessageID: "3", Time: 30, UserID: "100200", RawMessage: "c", Outbound: true},
		{Kind: assistant.EventKindGroup, GroupID: "100202", MessageID: "4", Time: 30, UserID: "100200", RawMessage: "d"},
	}
	for _, e := range events {
		if err := s.AppendMessageEvent(ctx, "group:"+e.GroupID, e); err != nil {
			t.Fatal(err)
		}
	}
	got := s.GroupNamesByID(ctx, []string{"100201", "100202", "100203", " 100201 ", ""})
	if len(got) != 1 || got["100201"] != "新名" {
		t.Fatalf("got %v", got)
	}
}
