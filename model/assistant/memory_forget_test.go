// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

type forgettableMemoryStore struct {
	testStructuredMemoryStore
	forgotten []string
}

func (s *forgettableMemoryStore) ListStructuredMemories(_ context.Context, q StructuredMemoryQuery) ([]StructuredMemoryItem, error) {
	for _, item := range s.items {
		if len(q.IDs) > 0 && item.ID == q.IDs[0] && item.Status == MemoryStatusActive {
			return []StructuredMemoryItem{item}, nil
		}
	}
	return nil, nil
}

func (s *forgettableMemoryStore) ForgetStructuredMemory(_ context.Context, id string) (bool, error) {
	for index := range s.items {
		if s.items[index].ID == id && s.items[index].Status == MemoryStatusActive {
			s.items[index].Status = MemoryStatusForgotten
			s.forgotten = append(s.forgotten, id)
			return true, nil
		}
	}
	return false, nil
}

// 生产上门控把群友说的「gitea官方群」错绑成当前群号，群主指出记错了也删不掉，下一轮
// 照旧注入。memory 工具的 forget 按群管的规矩限人：本人、主人、本群群主和管理员。
func TestMemoryToolForgetFollowsModerationRoles(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "500", UserID: "speaker"}
	session := sessionKey(event)
	other := MessageEvent{Kind: EventKindGroup, GroupID: "600", UserID: "speaker"}
	memory := func(id, subject, source string) StructuredMemoryItem {
		return StructuredMemoryItem{ID: id, Kind: MemoryKindInstruction, SubjectUserID: subject, SourceSession: source,
			Visibility: MemoryVisibilitySession, Status: MemoryStatusActive, Content: "在 Gitea 官方群 500 中，只有糖能创建 Issue"}
	}
	cases := []struct {
		name   string
		role   string
		owner  bool
		item   StructuredMemoryItem
		allow  bool
		reason string
	}{
		{name: "subject", role: "member", item: memory("m", "speaker", sessionKey(other)), allow: true},
		{name: "owner", role: "member", owner: true, item: memory("m", "tang", sessionKey(other)), allow: true},
		{name: "group owner same group", role: "owner", item: memory("m", "tang", session), allow: true},
		{name: "group admin same group", role: "admin", item: memory("m", "tang", session), allow: true},
		{name: "member others memory", role: "member", item: memory("m", "tang", session)},
		{name: "group owner other group", role: "owner", item: memory("m", "tang", sessionKey(other))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultBotConfig()
			if tc.owner {
				cfg.OwnerID = "speaker"
			}
			channel := &bodyAccountChannel{members: map[string]OneBotGroupMemberInfo{"speaker": {Role: tc.role}}}
			r := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
			store := &forgettableMemoryStore{}
			store.items = []StructuredMemoryItem{tc.item}
			r.SetStructuredMemoryStore(store)
			tool := &dianaMemoryTool{runtime: r, event: event}
			_, err := tool.Run(context.Background(), map[string]any{"operation": "forget", "id": "m", "reason": "群主说 500 不是 Gitea 官方群，记错了"})
			if tc.allow != (err == nil) || tc.allow != (len(store.forgotten) == 1) {
				t.Fatalf("allow=%v err=%v forgotten=%v", tc.allow, err, store.forgotten)
			}
		})
	}
}

func TestMemoryToolForgetRequiresReason(t *testing.T) {
	r := NewRuntime(DefaultBotConfig(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &forgettableMemoryStore{}
	store.items = []StructuredMemoryItem{{ID: "m", SubjectUserID: "u", Status: MemoryStatusActive}}
	r.SetStructuredMemoryStore(store)
	tool := &dianaMemoryTool{runtime: r, event: MessageEvent{Kind: EventKindGroup, GroupID: "500", UserID: "u"}}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "forget", "id": "m"}); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("forget without reason should be rejected: %v", err)
	}
	if len(store.forgotten) != 0 {
		t.Fatal("memory forgotten without reason")
	}
}

type writableMemoryStore struct {
	forgettableMemoryStore
	writes []ManualMemoryWrite
}

func (s *writableMemoryStore) SaveManualMemory(_ context.Context, w ManualMemoryWrite) (StructuredMemoryItem, error) {
	s.writes = append(s.writes, w)
	return StructuredMemoryItem{ID: "new", ExpiresAt: w.ExpiresAt}, nil
}

func TestMemoryToolWriteScopeAndExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, role, subject, source string
		owner, allow                bool
	}{
		{"self", "member", "11", "group:1", false, true},
		{"ordinary other", "member", "12", "group:1", false, false},
		{"admin local", "admin", "12", "group:1", false, true},
		{"admin elsewhere", "admin", "12", "group:2", false, false},
		{"owner", "member", "12", "group:2", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultBotConfig()
			if tc.owner {
				cfg.OwnerID = "11"
			}
			r := NewRuntime(cfg, &bodyAccountChannel{members: map[string]OneBotGroupMemberInfo{"11": {Role: tc.role}}}, NewPluginManager(), nil, nil, nil, nil)
			store := &writableMemoryStore{}
			store.items = []StructuredMemoryItem{{ID: "old", Kind: MemoryKindPreference, SubjectUserID: tc.subject, Topic: "饮食", Content: "喜欢喝茶", SourceSession: tc.source, Status: MemoryStatusActive}}
			r.SetStructuredMemoryStore(store)
			tool := &dianaMemoryTool{runtime: r, event: MessageEvent{Kind: EventKindGroup, GroupID: "1", UserID: "11"}}
			ctx := context.Background()
			before := time.Now()
			raw, err := tool.Run(ctx, map[string]any{"operation": "update", "id": "old", "retention_days": 1})
			if (err == nil) != tc.allow || (len(store.writes) == 1) != tc.allow {
				t.Fatal(raw, err, store.writes)
			}
			if tc.allow {
				w := store.writes[0]
				if w.SubjectUserID != tc.subject || w.Content != "喜欢喝茶" || w.ExpiresAt.Before(before.Add(24*time.Hour)) || !strings.Contains(raw, "expires_at") {
					t.Fatal(w, raw)
				}
				if _, err = tool.Run(ctx, map[string]any{"operation": "update", "id": "old", "expires_at": "never", "content": "喜欢咖啡"}); err != nil || !store.writes[1].ExpiresAt.IsZero() || store.writes[1].Content != "喜欢咖啡" {
					t.Fatal(err, store.writes)
				}
			}
			_, err = tool.Run(ctx, map[string]any{"operation": "create", "target_user_id": tc.subject, "topic": "饮食", "content": "喜欢绿茶"})
			if (err == nil) != (tc.owner || tc.role == "admin" || tc.subject == "11") {
				t.Fatal(err)
			}
			for _, input := range []map[string]any{
				{"operation": "create", "topic": "偏好", "content": "喝茶", "retention_days": -1},
				{"operation": "create", "topic": "偏好", "content": "喝茶", "expires_at": "2020-01-01"},
				{"operation": "update", "id": "old", "target_user_id": "13", "content": "改归属"},
			} {
				if _, err := tool.Run(ctx, input); err == nil {
					t.Fatalf("accepted invalid input %v", input)
				}
			}
		})
	}
}

func TestMainChatMemoryScopes(t *testing.T) {
	for _, tc := range []struct {
		role, scope string
		allow       bool
	}{
		{"member", "user", true}, {"member", "group", false}, {"member", "session", false}, {"admin", "group", true}, {"admin", "session", true}, {"admin", "persona", false}, {"admin", "global", false}, {"botOwner", "global", true}, {"botOwner", "persona", true},
	} {
		cfg := DefaultBotConfig()
		if tc.role == "botOwner" {
			cfg.OwnerID = "11"
		}
		r := NewRuntime(cfg, &bodyAccountChannel{members: map[string]OneBotGroupMemberInfo{"11": {Role: tc.role}}}, NewPluginManager(), nil, nil, nil, nil)
		e := MessageEvent{Kind: EventKindGroup, GroupID: "23", UserID: "11"}
		s := &writableMemoryStore{}
		r.SetStructuredMemoryStore(s)
		tool := &dianaMemoryTool{runtime: r, event: e}
		_, err := tool.Run(context.Background(), map[string]any{"operation": "create", "topic": "茶会", "content": "每周六", "scope": tc.scope})
		if (err == nil) != tc.allow || (len(s.writes) == 1) != tc.allow {
			t.Fatal(tc, err)
		}
		if tc.allow && s.writes[0].Address.Scope != tc.scope {
			t.Fatal(s.writes)
		}
	}
}

func TestMemoryRecentSpeakersUseRealHistory(t *testing.T) {
	r := NewRuntime(DefaultBotConfig(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, UserID: "11", GroupID: "23", ContextNamespace: "a"}
	m := event
	m.UserID = "12"
	bot := m
	bot.UserID = "13"
	bot.SenderIsBot = true
	other := m
	other.GroupID = "24"
	other.UserID = "14"
	r.mu.Lock()
	r.history[sessionKey(event)] = []MessageEvent{m, bot, event, m, other}
	r.mu.Unlock()
	q := r.memoryQueryForEvent(context.Background(), event, "", 5)
	if q.PersonaID != "builtin:default" || len(q.RecentSpeakerIDs) != 1 || q.RecentSpeakerIDs[0] != "12" {
		t.Fatal(q)
	}
	if MemoryPersonaID("定制甲") == MemoryPersonaID("定制乙") {
		t.Fatal("different souls share memories")
	}
}
