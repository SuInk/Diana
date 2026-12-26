// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// 控制台人员页可以跨同一命名空间下的会话读取长期记忆。
func TestListStructuredMemoriesBySubject(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	write := func(userID string, session string, candidate assistant.MemoryCandidate, messageID string) {
		t.Helper()
		if _, err := store.ApplyMemoryCandidates(ctx, assistant.MemoryWriteRequest{
			SubjectUserID:   userID,
			SubjectName:     "Alice",
			Session:         session,
			EventKind:       assistant.EventKindGroup,
			GroupID:         "123",
			SourceMessageID: messageID,
			SourceEventTime: time.Now().Add(-time.Hour),
			Candidates:      []assistant.MemoryCandidate{candidate},
		}); err != nil {
			t.Fatal(err)
		}
	}

	write("10001", "group:123", assistant.MemoryCandidate{
		Key: "fact.residence", Kind: assistant.MemoryKindFact, Topic: "居住地",
		Content: "Alice住在杭州", SourceType: assistant.MemorySourceExplicit,
		Confidence: 0.95, Importance: 0.9, Visibility: assistant.MemoryVisibilityUser,
	}, "m1")
	// 另一个会话里的记忆也要出现：人员页问的是「记住了这个人什么」，不是「这一轮
	// 该召回什么」。
	write("10001", "group:456", assistant.MemoryCandidate{
		Key: "preference.food", Kind: assistant.MemoryKindPreference, Topic: "饮食偏好",
		Content: "Alice喜欢吃辣", SourceType: assistant.MemorySourceExplicit,
		Confidence: 0.9, Importance: 0.5, Visibility: assistant.MemoryVisibilitySession,
	}, "m2")
	// thread 是短期会话状态，事件页另有「临时记忆」一栏，人员页不掺进来。
	write("10001", "group:123", assistant.MemoryCandidate{
		Key: assistant.ThreadMemoryKey("group:123"), Kind: assistant.MemoryKindThread, Topic: "会话状态",
		Content: "正在等用户确认", SourceType: assistant.MemorySourceInferred,
		Confidence: 0.6, Importance: 0.4, Visibility: assistant.MemoryVisibilitySession,
	}, "m3")
	write("10002", "group:123", assistant.MemoryCandidate{
		Key: "fact.residence", Kind: assistant.MemoryKindFact, Topic: "居住地",
		Content: "Bob住在北京", SourceType: assistant.MemorySourceExplicit,
		Confidence: 0.95, Importance: 0.9, Visibility: assistant.MemoryVisibilityUser,
	}, "m4")

	items, err := store.ListStructuredMemoriesBySubject(ctx, "", "10001", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	// 按重要度排，居住地在前。
	if items[0].Content != "Alice住在杭州" || items[1].Content != "Alice喜欢吃辣" {
		t.Fatalf("order = %#v", items)
	}
	for _, item := range items {
		if item.SubjectUserID != "10001" {
			t.Fatalf("leaked another subject: %#v", item)
		}
		if item.Kind == assistant.MemoryKindThread {
			t.Fatalf("thread memory should stay out of the person page: %#v", item)
		}
	}

	if empty, err := store.ListStructuredMemoriesBySubject(ctx, "", "  ", 50); err != nil || len(empty) != 0 {
		t.Fatalf("blank user = %#v err=%v", empty, err)
	}

	counts, err := store.CountStructuredMemoriesBySubjects(ctx, "", []string{"10001", "10001", "10002", "  ", "10003"})
	if err != nil {
		t.Fatal(err)
	}
	if counts["10001"] != 2 || counts["10002"] != 1 {
		t.Fatalf("counts = %#v", counts)
	}
	// 一条记忆都没有的人不出现在结果里，调用方按零值读到 0。
	if _, listed := counts["10003"]; listed {
		t.Fatalf("counts should omit users without memories: %#v", counts)
	}
	if counts, err := store.CountStructuredMemoriesBySubjects(ctx, "", nil); err != nil || len(counts) != 0 {
		t.Fatalf("empty request = %#v err=%v", counts, err)
	}
}

func TestManualMemorySurvivesBackgroundExtraction(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	event := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "23", UserID: "11", ContextNamespace: "bot", MessageID: "m1"}
	w := assistant.ManualMemoryWrite{Event: &event, ProfileID: "bot", SubjectUserID: "11", Kind: assistant.MemoryKindEpisode, Topic: "生日", Content: "今天已经祝过生日", ExpiresAt: time.Now().Add(24 * time.Hour)}
	saved, err := store.SaveManualMemory(ctx, w)
	if err != nil || saved.ScopeKey != "bot:group:23" || saved.SourceMessageID != "m1" {
		t.Fatal(saved, err)
	}
	retry, err := store.SaveManualMemory(ctx, w)
	if err != nil || retry.ID != saved.ID {
		t.Fatal(retry, err)
	}
	request := assistant.MemoryWriteRequest{Session: event.SessionKeyHint(), SubjectUserID: "11", SourceMessageID: "m1", Candidates: []assistant.MemoryCandidate{{Key: "birthday", Kind: assistant.MemoryKindFact, Topic: "生日", Content: "已经祝福过生日", Confidence: 1, Importance: 1, SourceType: assistant.MemorySourceExplicit}}}
	items, err := store.ApplyMemoryCandidates(ctx, request)
	if err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if got, err := store.ListStructuredMemories(ctx, assistant.StructuredMemoryQuery{Session: request.Session, SubjectUserID: "11", Now: saved.ExpiresAt}); err != nil || len(got) > 0 {
		t.Fatal(got, err)
	}
	request.SourceMessageID = "m2"
	if got, err := store.ApplyMemoryCandidates(ctx, request); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}

func TestFiveMemoryScopes(t *testing.T) {
	s, err := NewSQLiteStore(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	e := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "23", UserID: "11", ContextNamespace: "bot"}
	entries := []assistant.MemoryAddress{{Scope: "global"}, {Scope: "persona", Target: "a"}, {Scope: "group", Target: "23"}, {Scope: "session", Target: "group:23"}, {Scope: "user", Target: "11"}}
	for _, a := range entries {
		w := assistant.ManualMemoryWrite{ProfileID: "bot", Address: a, Kind: assistant.MemoryKindFact, Topic: a.Scope, Content: a.Scope, Event: &e}
		if a.Scope == "user" {
			w.SubjectUserID = "11"
		}
		if _, err := s.SaveManualMemory(ctx, w); err != nil {
			t.Fatal(err)
		}
		rows, err := s.ManagedMemories(ctx, "bot", a.Scope, "", "", 0)
		if err != nil || len(rows) != 1 || assistant.MemoryAddressOf(rows[0]) != a {
			t.Fatal(a, rows, err)
		}
	}
	check := func(session, persona, user string, recent []string, expected ...string) {
		t.Helper()
		q := assistant.StructuredMemoryQuery{Session: session, PersonaID: persona, SubjectUserID: user, RecentSpeakerIDs: recent, CrossGroup: true, GroupSessionPrefix: "bot:group:", CrossPlatformGroupPrefixes: []string{"bot:group:"}}
		list, err := s.ListStructuredMemories(ctx, q)
		if err != nil || len(list) != len(expected) {
			t.Fatalf("%s %s %s want %v got %+v err=%v", session, persona, user, expected, list, err)
		}
		seen := map[string]bool{}
		for _, m := range list {
			seen[m.Topic] = true
		}
		for _, scope := range expected {
			if !seen[scope] {
				t.Fatal(seen, expected)
			}
		}
		q.SharedPublicOnly = true
		if leaked, err := s.ListStructuredMemories(ctx, q); err != nil || len(leaked) > 0 {
			t.Fatal(leaked, err)
		}
	}
	check("bot:group:23", "a", "11", nil, "user", "group", "persona", "global", "session")
	check("bot:group:23", "b", "12", nil, "group", "global", "session")
	check("bot:group:24", "a", "12", []string{"11"}, "user", "persona", "global")
	check("bot:private:12", "a", "12", []string{"11"}, "persona", "global")
	check("bot:private:11", "b", "11", nil, "user", "global")
	check("other:group:23", "a", "11", []string{"11"})
	// 两个平台的数字账号或群号相同也不能合并。核实关联后只读取对方的用户范围。
	linked := assistant.StructuredMemoryQuery{
		Session: "other:group:23", SubjectUserID: "12", PersonaID: "a", CrossPlatformGroupPrefixes: []string{"bot:group:"},
		LinkedSubjects: []assistant.StructuredMemorySubject{{Namespace: "bot:", UserID: "11"}},
	}
	if items, err := s.ListStructuredMemories(ctx, linked); err != nil || len(items) != 1 || items[0].Topic != "user" {
		t.Fatalf("关联账号读取范围错误 %v %v", items, err)
	}
	linked.LinkedSubjects = nil
	if items, err := s.ListStructuredMemories(ctx, linked); err != nil || len(items) != 0 {
		t.Fatalf("解绑后仍可读 %v %v", items, err)
	}
	if err := s.ResetContextHistory(ctx, "bot:group:23", time.Now()); err != nil {
		t.Fatal(err)
	}
	check("bot:group:23", "a", "11", nil, "user", "group", "persona", "global")
}
