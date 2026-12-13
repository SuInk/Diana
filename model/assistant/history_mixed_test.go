// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

type mixedHistoryStore struct {
	visibilityHistoryStore
	queries      []MessageHistorySearchQuery
	local, other int
}

func (s *mixedHistoryStore) SearchMessageEvents(_ context.Context, q MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.queries = append(s.queries, q)
	group, count := "a", s.local
	if q.CrossSession {
		group, count = "b", s.other
	}
	var out []MessageEvent
	for i := q.Offset; i < min(q.Offset+q.Limit, count); i++ {
		e := chatHistoryTextEvent(int64(100-i), "bob", "Bob", fmt.Sprintf("%s%d", group, i), strings.Repeat("星云计划", 60))
		e.GroupID = group
		out = append(out, e)
	}
	return out, count, nil
}

func TestMixedHistoryBalancesVisibleGroupsAndResumes(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "a", UserID: "asker", Time: 200}
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"b|asker": true}}
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	store := &mixedHistoryStore{local: 30, other: 9}
	store.speakerSessions = map[string][]string{"asker": {"group:a", "group:b", "group:c"}, "bob": {"group:b"}, "hidden": {"group:c"}}
	store.names = map[string]string{"bob": "Bob", "hidden": "外号"}
	r.SetMessageHistoryStore(store)
	tool := newDianaChatHistoryTool(r, event)
	run := func(ctx context.Context, input map[string]any) dianaChatHistoryResult {
		t.Helper()
		raw, err := tool.Run(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		return decodeHistoryPage(t, raw)
	}
	ctx := context.Background()
	if _, err := tool.Run(ctx, map[string]any{"sender_name": "外号"}); err == nil || len(store.queries) != 0 {
		t.Fatal("不可见的群不能用于解析昵称")
	}
	for _, order := range []string{"newest", "oldest", "relevance"} {
		got := run(ctx, map[string]any{"query": "星云", "limit": 20, "order": order})
		if got.Scope != "mixed" || got.Total != 39 || got.ReturnedCount != 20 || strings.Count(got.Messages, "[群 b]") != 6 || strings.Contains(got.Messages, "[群 a]") {
			t.Fatalf("%s 范围或配额错误：%+v", order, got)
		}
	}
	for _, q := range store.queries {
		if q.CrossSession && (q.ExcludeSession != "group:a" || !slices.Equal(q.Sessions, []string{"group:b"}) || len(q.ExtraSessionPrefixes) > 0) {
			t.Fatalf("权限或排除条件错误：%+v", q)
		}
	}
	input := map[string]any{"sender_name": "Bob", "limit": 20}
	var ids []string
	for n := 0; n < 40; n++ {
		got := run(agent.WithToolOutputBudget(ctx, 2800), input)
		if got.Offset != len(ids) || got.ReturnedCount == 0 || got.ReturnedCount >= 20 || got.PageWindow != "" {
			t.Fatalf("缩页不正确：%+v", got)
		}
		ids = append(ids, historyLineIDs(got)...)
		if !got.HasMore {
			break
		}
		if n == 0 {
			if _, err := tool.Run(ctx, map[string]any{"scope": "all", "sender_name": "Bob", "cursor": got.NextCursor}); err == nil {
				t.Fatal("混排游标不能跨范围复用")
			}
		}
		input["cursor"] = got.NextCursor
	}
	if len(ids) != 39 {
		t.Fatalf("没有读完：%v", ids)
	}
	pos := map[byte]int{}
	for i, id := range ids {
		if id != fmt.Sprintf("%c%d", id[0], pos[id[0]]) {
			t.Fatalf("丢失或重复：%v", ids)
		}
		pos[id[0]]++
		if i == 19 && pos['b'] != 6 {
			t.Fatalf("缩页后比例错误：%v", ids)
		}
	}
	for _, input := range []map[string]any{{"query": "星云", "scope": "current"}, {"query": "星云", "group_id": "a"}} {
		got := run(ctx, input)
		if got.Scope != "current" || got.Total != 30 || strings.Contains(got.Messages, "[群 b]") {
			t.Fatalf("限定单群时仍混排：%+v", got)
		}
	}
}

func TestMixedHistoryOwnerStaysInGroupsAndBackfills(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := &mixedHistoryStore{local: 1, other: 18}
	r.SetMessageHistoryStore(store)
	tool := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindGroup, GroupID: "a", UserID: "owner", Time: 200})
	got, err := tool.search(context.Background(), map[string]any{"query": "星云", "limit": 10})
	if err != nil || len(got.Items) != 10 || got.Items[0].GroupID != "a" || got.Items[9].MessageID != "b8" {
		t.Fatalf("补位错误：%+v %v", got, err)
	}
	for _, q := range store.queries {
		if len(q.ExtraSessionPrefixes) > 0 {
			t.Fatal("默认检索不能扩到私聊或其他机器人")
		}
	}
}

func TestMixedGroupMemories(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "a", UserID: "owner", Time: 200}
	store := &testStructuredMemoryStore{}
	for _, g := range []string{"a", "b"} {
		for i := 0; i < 26; i++ {
			id := fmt.Sprintf("%s%d", g, i)
			store.items = append(store.items, StructuredMemoryItem{ID: id, Kind: MemoryKindFact, Entity: "星云计划", Content: "星云计划测试进度" + id, ScopeKey: "group:" + g, SourceSession: "group:" + g, SourceGroupID: g, Visibility: MemoryVisibilitySession, Confidence: 0.98, Importance: 0.85})
		}
	}
	r.SetStructuredMemoryStore(store)
	ctx := context.Background()
	if cue := r.memoryCueContext(ctx, event, "星云计划"); strings.Count(cue, "其他群") != 1 || strings.Count(cue, "测试进度") != 4 {
		t.Fatalf("线索比例错误：%s", cue)
	}
	lookup := historyRelatedLookup{runtime: r, event: event, mixed: true}
	hits := lookup.recallMemories(ctx, "星云计划", "", 3, true)
	if len(hits) != 3 || hits[0].Scope != "current" || hits[1].Scope != "other_group" || hits[2].Scope != "current" {
		t.Fatalf("附带记忆比例错误：%+v", hits)
	}
	lookup.mixed, lookup.currentOnly = false, true
	for _, hit := range lookup.recallMemories(ctx, "星云计划", "", 30, true) {
		if hit.Scope != "current" {
			t.Fatalf("指定单群时带出其他群记忆：%+v", hit)
		}
	}
	opts := injectionMemoryRank
	opts.mixGroups = true
	ranked := rankStructuredMemoriesWith(store.items, event, "星云计划", time.Now(), opts)
	n := 0
	for _, item := range ranked {
		if item.SourceGroupID == "b" {
			n++
		}
	}
	if len(ranked) != 24 || n != 7 {
		t.Fatalf("检索记忆共 %d 条，其他群 %d 条", len(ranked), n)
	}
}

func TestMixedHistoryExplicitOwnedTargetIsSingleGroup(t *testing.T) {
	r, store := crossBotHistoryRuntime(t, true)
	raw, err := newDianaChatHistoryTool(r, qqGroupEvent("owner")).Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "-1001", "query": "爬山"})
	if err != nil || store.calls != 1 || store.query.CrossSession || store.query.Session != "tg:group:-1001" || decodeHistoryPage(t, raw).Scope != "current" {
		t.Fatalf("指定其他机器人单群时扩大范围：%+v %v", store.query, err)
	}
}

func TestMixedHistoryNoVisibleGroupOrDisabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(enabled)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		store := &mixedHistoryStore{local: 22, other: 90}
		r.SetMessageHistoryStore(store)
		tool := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindGroup, GroupID: "a", UserID: "asker", Time: 200})
		got, err := tool.search(context.Background(), map[string]any{"query": "nova宝 nova", "limit": 20})
		if err != nil || len(store.queries) != 1 || store.queries[0].CrossSession || got.Total != 22 || len(got.Items) != 20 {
			t.Fatalf("没有共同群时只能查本群：%+v %v", store.queries, err)
		}
		if !enabled && got.Scope != "current" {
			t.Fatal("关闭跨群后应回到本群")
		}
		if !enabled {
			if _, err := tool.search(context.Background(), map[string]any{"query": "nova宝", "scope": "mixed"}); err == nil {
				t.Fatal("不能用 mixed 绕过跨群开关")
			}
		}
	}
}
