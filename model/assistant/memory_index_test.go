// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMemoryCueContextRecallsCrossGroupThreadAndSkipsSmallTalk(t *testing.T) {
	now := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	store := &testStructuredMemoryStore{
		items: []StructuredMemoryItem{
			{
				ID:              "m-thread-1",
				ScopeKey:        "bot-1:group:20001",
				Key:             "thread.group.20001",
				Kind:            MemoryKindThread,
				Topic:           "进行状态",
				Entity:          "柯蕾特",
				Content:         "群里查证确认，推特上的柯蕾特（@example_handle）就是大家常提的岛娘。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.7,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now.Add(-2 * time.Hour),
			},
			{
				ID:              "m-secret-1",
				ScopeKey:        "bot-1:group:20001",
				Key:             "secret.1",
				Kind:            MemoryKindFact,
				Entity:          "柯蕾特",
				Content:         "敏感隐私信息不应出现在线索里",
				Visibility:      MemoryVisibilitySession,
				Sensitive:       true,
				Importance:      0.9,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now.Add(-time.Hour),
			},
		},
	}

	cfg := BotConfig{
		ID:                      "bot-1",
		OwnerID:                 "10001",
		BotAccount:              "10000",
		CrossGroupMemoryEnabled: boolPointer(true),
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetStructuredMemoryStore(store)

	ownerPrivate := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindPrivate,
		UserID:           "10001",
		SelfID:           "10000",
	}

	// 撞名词提问应命中跨群 thread 线索，且排除 sensitive 条目。
	cue := rt.memoryCueContext(context.Background(), ownerPrivate, "柯蕾特是谁")
	if !strings.Contains(cue, "记忆线索") || !strings.Contains(cue, "岛娘") {
		t.Fatalf("expected cross-group cue for 柯蕾特, got %q", cue)
	}
	if strings.Contains(cue, "敏感隐私") {
		t.Fatalf("sensitive memory leaked into cue: %q", cue)
	}

	// 普通寒暄没有命中任何实词，应返回空串（0 token 开销）。
	if smallTalk := rt.memoryCueContext(context.Background(), ownerPrivate, "你好呀"); smallTalk != "" {
		t.Fatalf("expected empty cue for small talk, got %q", smallTalk)
	}
}

func TestMemoryCueRejectsStopTermsWithParticles(t *testing.T) {
	rt := NewRuntime(BotConfig{}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetStructuredMemoryStore(&testStructuredMemoryStore{items: []StructuredMemoryItem{
		{Kind: MemoryKindFact, Content: "不喜欢的零食可以送人"},
		{Kind: MemoryKindFact, Topic: "模型的", Content: "换了供应商"},
		{Kind: MemoryKindFact, Content: "桌上摆着不倒翁"},
		{Kind: MemoryKindFact, Entity: "模型车", Content: "车轮可以拆卸"},
	}})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001"}
	for query, want := range map[string]string{
		"他喜欢的模型车": "车轮",
		"不喜欢不倒翁":  "桌上",
		"模型的配色":   "",
	} {
		cue := rt.memoryCueContext(context.Background(), event, query)
		if strings.Contains(cue, "零食") || strings.Contains(cue, "供应商") {
			t.Errorf("%q recalled an unrelated memory via a stop term: %q", query, cue)
		}
		if want == "" && cue != "" || want != "" && !strings.Contains(cue, want) {
			t.Errorf("%q: got %q, want %q", query, cue, want)
		}
	}
}

func TestMemoryEntityIndexContextAggregatesAndCaches(t *testing.T) {
	now := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	store := &testStructuredMemoryStore{
		items: []StructuredMemoryItem{
			{
				ID:              "m-fact-pi",
				ScopeKey:        "bot-1:group:20001",
				Key:             "fact.piagent",
				Kind:            MemoryKindFact,
				Entity:          "Pi Agent",
				Content:         "终端开源 AI 编程智能体，核心只有四个基础工具，靠扩展机制按需组装。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.8,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now,
				UpdatedAt:       now,
			},
			{
				ID:              "m-summary",
				ScopeKey:        "bot-1:group:20001",
				Key:             "summary.group",
				Kind:            MemoryKindSummary,
				Entity:          "本群",
				Content:         "当天的聊天流水不应进入常驻索引。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.9,
				Confidence:      0.9,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now,
				UpdatedAt:       now,
			},
			{
				ID:              "m-fact-low",
				ScopeKey:        "bot-1:group:20001",
				Key:             "fact.low",
				Kind:            MemoryKindFact,
				Entity:          "路人甲",
				Content:         "低重要度杂项不应进入常驻索引。",
				Visibility:      MemoryVisibilitySession,
				Importance:      0.2,
				Confidence:      0.5,
				SourceSession:   "bot-1:group:20001",
				SourceGroupID:   "20001",
				SourceEventTime: now,
				UpdatedAt:       now,
			},
		},
	}

	cfg := BotConfig{
		ID:                      "bot-1",
		OwnerID:                 "10001",
		BotAccount:              "10000",
		CrossGroupMemoryEnabled: boolPointer(true),
	}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetStructuredMemoryStore(store)
	rt.now = func() time.Time { return now }

	groupEvent := MessageEvent{
		ProfileID:        "bot-1",
		ContextNamespace: "bot-1",
		Kind:             EventKindGroup,
		GroupID:          "20001",
		UserID:           "10002",
		SelfID:           "10000",
	}
	index := rt.memoryEntityIndexContext(context.Background(), groupEvent)
	if !strings.Contains(index, "Pi Agent") {
		t.Fatalf("expected Pi Agent in entity index, got %q", index)
	}
	if strings.Contains(index, "路人甲") {
		t.Fatalf("low-importance item should not appear in entity index: %q", index)
	}
	if strings.Contains(index, "聊天流水") {
		t.Fatalf("summaries should not appear in entity index: %q", index)
	}
	// 同群换人说话应命中同一份缓存，保证前缀稳定。
	otherSpeaker := groupEvent
	otherSpeaker.UserID = "10003"
	if cached := rt.memoryEntityIndexContext(context.Background(), otherSpeaker); cached != index {
		t.Fatalf("entity index differed across speakers in same group:\n%q\nvs\n%q", cached, index)
	}
}

func TestSlangCandidateGroupIDMergesAcrossGroupsWhenCrossGroupEnabled(t *testing.T) {
	ev := MessageEvent{ProfileID: "bot-1", GroupID: "20001"}
	if got := slangCandidateGroupID(BotConfig{CrossGroupMemoryEnabled: boolPointer(false)}, ev); got != "20001" {
		t.Fatalf("cross-group off: got %q, want 20001", got)
	}
	if got := slangCandidateGroupID(BotConfig{CrossGroupMemoryEnabled: boolPointer(true)}, ev); got != slangCrossGroupBucketID {
		t.Fatalf("cross-group on: got %q, want %q", got, slangCrossGroupBucketID)
	}
}

// 12-05 生产：@ 一句「生图」时，实体是机器人自己名字的记忆每轮精确命中，「生图」
// 又撞上另一个群主题带「生图」的旧摘要。自己的名字和让机器人干活的动作词都不算命中。
func TestMemoryCueIgnoresSelfNameAndActionWords(t *testing.T) {
	now := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	item := func(id, entity, topic, content string) StructuredMemoryItem {
		return StructuredMemoryItem{
			ID: id, ScopeKey: "bot-1:group:20001", Key: id, Kind: MemoryKindFact, Entity: entity, Topic: topic, Content: content,
			Visibility: MemoryVisibilitySession, Importance: 0.7, Confidence: 0.9,
			SourceSession: "bot-1:group:20001", SourceGroupID: "20001", SourceEventTime: now.Add(-time.Hour),
		}
	}
	store := &testStructuredMemoryStore{items: []StructuredMemoryItem{
		item("self", "Diana", "简历", "ennui 询问一份 AI 基础设施产品简历"),
		item("action", "蟹堡王", "生图", "Diana 尝试生成蟹堡王全员替换图因多图参考串台"),
		item("board", "楚河弈", "象棋棋盘", "黑方凭据存在工作区"),
	}}
	cfg := BotConfig{ID: "bot-1", Name: "Diana", GroupTriggers: []string{"嘉然"}, BotAccount: "10000"}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetStructuredMemoryStore(store)
	event := MessageEvent{ProfileID: "bot-1", ContextNamespace: "bot-1", Kind: EventKindGroup, GroupID: "20001", UserID: "10001", SelfID: "10000"}
	if cue := rt.memoryCueContext(context.Background(), event, "@Diana 生图"); cue != "" {
		t.Fatalf("self name and action word should not trigger cues, got %q", cue)
	}
	if cue := rt.memoryCueContext(context.Background(), event, "@Diana 楚河弈到你了"); !strings.Contains(cue, "黑方凭据") || strings.Contains(cue, "简历") {
		t.Fatalf("expected only the 楚河弈 cue, got %q", cue)
	}
}

func TestMemoryEntityIndexRejectsStaleFillAfterCorrection(t *testing.T) {
	var cache memoryEntityIndexCache
	now := time.Now()
	_, _, revision := cache.get("group", now)
	cache.set("group", "旧说法", now, revision)
	cache.invalidateChanged([]StructuredMemoryItem{{Kind: MemoryKindFact, SubjectUserID: "alice", SupersedesID: "personal"}})
	if got, ok, _ := cache.get("group", now); !ok || got != "旧说法" {
		t.Fatal("个人记忆不应清空公共索引")
	}
	cache.invalidateChanged([]StructuredMemoryItem{{Kind: MemoryKindFact, SupersedesID: "public"}})
	cache.set("group", "迟到的旧说法", now, revision)
	_, ok, current := cache.get("group", now)
	if ok || current == revision {
		t.Fatal("纠正后旧请求仍能写回")
	}
	cache.set("group", "新说法", now, current)
	cache.invalidateChanged([]StructuredMemoryItem{{Kind: MemoryKindSummary, Status: MemoryStatusForgotten}})
	if _, ok, _ := cache.get("group", now); !ok {
		t.Fatal("索引不收摘要，摘要变化不该清空缓存")
	}
	cache.invalidateChanged([]StructuredMemoryItem{{Kind: MemoryKindFact, Status: MemoryStatusForgotten}})
	if _, ok, _ := cache.get("group", now); ok {
		t.Fatal("已删除的事实仍在索引中")
	}
}

// 常驻资料放不下时断在句末，不留半句；第一句就超长时才断在逗号并加省略号。
func TestEntityIndexSummaryEndsAtSentence(t *testing.T) {
	long := strings.Repeat("很长的说明", 30)
	for name, tc := range map[string]struct{ in, want string }{
		"放得下原样保留":  {"群里管深夜食堂那家店叫老地方，\n不是指某个人", "群里管深夜食堂那家店叫老地方， 不是指某个人"},
		"断在最后一个整句": {"群里的老梗，指周五开黑。不是真的打牌。" + long, "群里的老梗，指周五开黑。不是真的打牌。"},
		"分号也算一句":   {"可能是在叫你；" + long, "可能是在叫你"},
		"没有整句断在逗号": {"群里的老梗，指周五晚上开黑，" + long, "群里的老梗，指周五晚上开黑…"},
		"没有标点按字数断": {long, string([]rune(long)[:memoryEntityIndexLineMaxRunes]) + "…"},
	} {
		if got := entityIndexSummary(tc.in); got != tc.want {
			t.Errorf("%s = %q, want %q", name, got, tc.want)
		}
	}
}
