// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type testLedgerMemoryStore struct {
	*testStructuredMemoryStore
	ledgerMu    sync.Mutex
	ledgers     []MemoryLedgerRecord
	latestDream map[string]DreamCursor
}

func (s *testLedgerMemoryStore) RecordMemoryLedger(_ context.Context, record MemoryLedgerRecord) (MemoryLedgerRecord, error) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	record.ID = int64(len(s.ledgers) + 1)
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now()
	}
	s.ledgers = append(s.ledgers, record)
	if record.Stage == MemoryLedgerStageDream && record.Status != MemoryLedgerStatusFailed {
		if s.latestDream == nil {
			s.latestDream = map[string]DreamCursor{}
		}
		s.latestDream[record.BotProfileID+"|"+record.Session] = DreamCursor{At: record.CreatedAt, WindowEnd: record.WindowEnd}
	}
	return record, nil
}

func (s *testLedgerMemoryStore) ListMemoryLedger(_ context.Context, filter MemoryLedgerFilter) ([]MemoryLedgerRecord, error) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	out := make([]MemoryLedgerRecord, 0, len(s.ledgers))
	for i := len(s.ledgers) - 1; i >= 0; i-- {
		rec := s.ledgers[i]
		if filter.Stage != "" && rec.Stage != filter.Stage {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *testLedgerMemoryStore) SummarizeMemoryLedger(_ context.Context, _ MemoryLedgerFilter) (MemoryLedgerSummary, error) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	return MemoryLedgerSummary{TotalRuns: len(s.ledgers)}, nil
}

func (s *testLedgerMemoryStore) ListDreamCursors(context.Context) ([]SessionDreamCursor, error) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	out := make([]SessionDreamCursor, 0, len(s.latestDream))
	for key, cursor := range s.latestDream {
		profileID, session, _ := strings.Cut(key, "|")
		out = append(out, SessionDreamCursor{ProfileID: profileID, Session: session, DreamCursor: cursor})
	}
	return out, nil
}

func (s *testLedgerMemoryStore) LatestDream(_ context.Context, botProfileID, session string) (DreamCursor, bool, error) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	cursor, ok := s.latestDream[botProfileID+"|"+session]
	return cursor, ok, nil
}

type usageMockLLMProvider struct {
	reply string
	model string
	usage llm.Usage
	calls int
	last  llm.GenerateRequest
}

func (p *usageMockLLMProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	p.last = req
	return &llm.GenerateResponse{
		Text:  p.reply,
		Model: p.model,
		Usage: p.usage,
	}, nil
}

func TestMergedShortWindowMultiSpeakerBatchWritesLedger(t *testing.T) {
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}}
	userMem := newMemoryUserMemoryStore()
	userMem.profiles["u1"] = UserMemoryProfile{UserID: "u1", MessageCount: 3}
	userMem.profiles["u2"] = UserMemoryProfile{UserID: "u2", MessageCount: 5}

	provider := &usageMockLLMProvider{
		model: "gemini-3-flash",
		usage: llm.Usage{InputTokens: 1820, CachedInputTokens: 1400, OutputTokens: 210, TotalTokens: 2030},
		reply: `{
			"memories": [
				{
					"action": "upsert",
					"source_index": 0,
					"key": "profile.pet.cat",
					"kind": "fact",
					"topic": "宠物",
					"entity": "年糕",
					"content": "Alice 家里养了一只叫年糕的三花猫",
					"evidence": "我家三花猫年糕刚打完疫苗",
					"source_type": "explicit",
					"confidence": 0.98,
					"importance": 0.72,
					"visibility": "session",
					"sensitive": false,
					"retention_days": 0
				}
			],
			"mood_delta": 2,
			"thread": "群里刚聊完年糕打疫苗，Bob 正在核对 K8s 部署配置。"
		}`,
	}

	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)
	runtime.SetUserMemoryStore(userMem)

	ev1 := MessageEvent{
		Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9001", UserID: "u1", SenderName: "Alice",
		MessageID: "m1", Time: 1700000100,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "我家三花猫年糕刚打完疫苗"}}},
	}
	ev2 := MessageEvent{
		Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9001", UserID: "u2", SenderName: "Bob",
		MessageID: "m2", Time: 1700000120,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "太谢谢你帮我查清 K8s 配置了，我平时管 K8s 集群都没注意这项"}}},
	}

	err := runtime.processEventMemoryJobs(context.Background(), store, []MemoryJobPayload{
		{Kind: MemoryJobEvent, ProfileID: "bot-main", Session: "bot-main:group:9001", GroupID: "9001", Event: ev1},
		{Kind: MemoryJobEvent, ProfileID: "bot-main", Session: "bot-main:group:9001", GroupID: "9001", Event: ev2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("expected 1 merged LLM call for multi-speaker session batch, got %d", provider.calls)
	}
	if got := userMem.profiles["u2"]; got.MessageCount != 5 || len(got.Portrait) != 0 {
		t.Fatalf("u2 profile = %#v", got)
	}
	if len(store.ledgers) != 1 {
		t.Fatalf("ledgers = %#v", store.ledgers)
	}
	rec := store.ledgers[0]
	if rec.Stage != MemoryLedgerStageWindow || rec.Status != MemoryLedgerStatusApplied || rec.MessageCount != 2 {
		t.Fatalf("ledger meta = %#v", rec)
	}
	if rec.Model != "gemini-3-flash" || rec.InputTokens != 1820 || rec.CachedInputTokens != 1400 || rec.OutputTokens != 210 {
		t.Fatalf("ledger token usage = %#v", rec)
	}
	if len(rec.Participants) != 2 || len(rec.MemoryChanges) != 2 || len(rec.PortraitChanges) != 0 || rec.MoodDelta != 2 {
		t.Fatalf("ledger details = %#v", rec)
	}
}

func TestDreamConsolidationMergesCorrectsDistillsWikiAndRefreshesStyle(t *testing.T) {
	store := &testLedgerMemoryStore{
		testStructuredMemoryStore: &testStructuredMemoryStore{
			items: []StructuredMemoryItem{
				{
					ID: "dup-1", SubjectUserID: "u1", SubjectName: "Alice", Key: "pref.drink.coffee",
					Kind: MemoryKindPreference, Topic: "饮品", Content: "Alice 喜欢喝冰美式", Visibility: MemoryVisibilitySession, Confidence: 0.9, Importance: 0.6,
				},
				{
					ID: "dup-2", SubjectUserID: "u1", SubjectName: "Alice", Key: "preference.coffee",
					Kind: MemoryKindPreference, Topic: "咖啡偏好", Content: "Alice 每天早上喝美式咖啡", Visibility: MemoryVisibilitySession, Confidence: 0.9, Importance: 0.6,
				},
				{
					ID: "rumor-1", SubjectUserID: "u2", SubjectName: "Bob", Key: "fact.job.quit",
					Kind: MemoryKindFact, Topic: "工作", Content: "Bob 已经辞职去卖烤冷面了", Visibility: MemoryVisibilitySession, Confidence: 0.85, Importance: 0.6,
				},
			},
		},
	}
	userMem := newMemoryUserMemoryStore()
	provider := &usageMockLLMProvider{
		model: "claude-opus-4-6",
		usage: llm.Usage{InputTokens: 4200, CachedInputTokens: 2048, OutputTokens: 640, TotalTokens: 4840},
		reply: `{
			"memory_ops": [
				{
					"action": "merge",
					"subject_user_id": "u1",
					"subject_name": "Alice",
					"key": "preference.drink.coffee",
					"obsolete_keys": ["pref.drink.coffee", "preference.coffee"],
					"kind": "preference",
					"topic": "咖啡偏好",
					"entity": "冰美式",
					"content": "Alice 习惯每天早上喝冰美式咖啡",
					"evidence": "合并两条重复的咖啡偏好",
					"confidence": 0.96,
					"importance": 0.72,
					"visibility": "session",
					"sensitive": false,
					"reason": "合并同义碎片 key"
				},
				{
					"action": "forget",
					"subject_user_id": "u2",
					"key": "fact.job.quit",
					"kind": "fact",
					"topic": "工作",
					"confidence": 0.97,
					"importance": 0.6,
					"visibility": "session",
					"reason": "结合上下文确认卖烤冷面是群友开玩笑起哄，当场已辟谣"
				},
				{
					"action": "forget",
					"subject_user_id": "u2",
					"key": "fact.never.existed",
					"kind": "fact",
					"topic": "工作",
					"confidence": 0.97,
					"importance": 0.6,
					"visibility": "session"
				},
				{
					"action": "public_wiki",
					"key": "wiki.group.mc_server",
					"kind": "fact",
					"topic": "群服设定",
					"entity": "生电服",
					"content": "本群自建 MC 生电服务器每周五晚八点一起打龙维护",
					"evidence": "周五八点生电服集合",
					"confidence": 0.95,
					"importance": 0.8,
					"visibility": "session",
					"sensitive": false,
					"reason": "提炼无私密归属的群内公共设定"
				}
			],
			"portraits": [
				{
					"user_id": "u1",
					"traits": [
						{"field": "residence", "value": "住在上海", "evidence": "我在上海浦东", "source": "stated", "confidence": 0.95}
					]
				}
			],
			"summaries": [
				{
					"key": "summary.2026-11-30.mc_server",
					"topic": "周五生电服活动",
					"entity": "生电服",
					"content": "2026-11-30 群友约好周五晚八点在群 MC 生电服集合维护，并拿 Bob 卖烤冷面开玩笑。",
					"confidence": 0.95,
					"importance": 0.75,
					"sensitive": false,
					"retention_days": 365
				}
			],
			"thread": "大家约定了周五晚八点生电服集合。",
			"summary_note": "合并咖啡重复记忆、清除玩笑误记并提纯生电服词条"
		}`,
	}

	cfg := BotConfig{ID: "bot-main", BotAccount: "42"}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)
	runtime.SetUserMemoryStore(userMem)

	baseTime := int64(1764500000)
	for i := 0; i < 62; i++ {
		uid := "u1"
		name := "Alice"
		if i%2 == 1 {
			uid = "u2"
			name = "Bob"
		}
		runtime.remember(MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9001", SelfID: "42",
			ContextNamespace: "bot-main",
			UserID:           uid, SenderName: name,
			MessageID: fmt.Sprintf("msg-%d", i), Time: baseTime + int64(i*15),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": fmt.Sprintf("周五八点生电服集合第%d句", i)}}},
		})
	}

	record, err := runtime.RunDreamNow(context.Background(), "bot-main", "9001", "")
	if err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("expected 1 dream LLM call, got %d", provider.calls)
	}
	if record.Stage != MemoryLedgerStageDream || !record.Manual || record.Status != MemoryLedgerStatusApplied {
		t.Fatalf("dream record = %#v", record)
	}
	if record.SummaryNote == "" {
		t.Fatalf("expected summary note: %#v", record)
	}
	var forgotten []string
	for _, change := range record.MemoryChanges {
		if change.Action == "forgotten" {
			forgotten = append(forgotten, change.Key)
		}
	}
	if len(forgotten) != 1 || forgotten[0] != "fact.job.quit" {
		t.Fatalf("账本只该记真正失效的记忆: %v", forgotten)
	}
	if got, ok, _ := userMem.GetUserMemory(context.Background(), "bot-main", "u1"); ok && len(got.Portrait) != 0 {
		t.Fatalf("dream must not auto-promote portrait: %#v", got)
	}

	// 验证公共词条写入满足跨群公共记忆契约：SubjectUserID 为空、Visibility=session、Sensitive=false、带 GroupID。
	foundPublicWiki := false
	foundObsoleteForget := 0
	foundRumorForget := false
	for _, req := range store.applied {
		for _, cand := range req.Candidates {
			if cand.Key == "wiki.group.mc_server" && req.SubjectUserID == "" && req.GroupID == "9001" && cand.Visibility == MemoryVisibilitySession && !cand.Sensitive {
				foundPublicWiki = true
			}
			if cand.Action == MemoryActionForget && (cand.Key == "pref.drink.coffee" || cand.Key == "preference.coffee") {
				t.Fatalf("合并淘汰的旧键不能单独下发遗忘指令: %#v", cand)
			}
			if cand.Action == MemoryActionUpsert && cand.Key == "preference.drink.coffee" {
				foundObsoleteForget += len(cand.ObsoleteKeys)
			}
			if cand.Action == MemoryActionForget && cand.Key == "fact.job.quit" {
				foundRumorForget = true
			}
		}
	}
	if !foundPublicWiki || foundObsoleteForget != 2 || !foundRumorForget {
		t.Fatalf("dream write requests missing expected ops: wiki=%v obsolete=%d rumor=%v applied=%#v",
			foundPublicWiki, foundObsoleteForget, foundRumorForget, store.applied)
	}
}

// 模型给出合并却没写内容时，新记忆写不成，旧记忆和账本都要保持原样。
func TestDreamMergeWithoutContentKeepsOldMemories(t *testing.T) {
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{
		items: []StructuredMemoryItem{{
			ID: "dup-1", SubjectUserID: "u1", SubjectName: "Alice", Key: "pref.drink.coffee",
			Kind: MemoryKindPreference, Topic: "饮品", Content: "Alice 喜欢喝冰美式", Visibility: MemoryVisibilitySession, Confidence: 0.9, Importance: 0.6,
		}},
	}}
	provider := &usageMockLLMProvider{model: "test-model", reply: `{
		"memory_ops": [{
			"action": "merge", "subject_user_id": "u1", "key": "preference.drink.coffee",
			"obsolete_keys": ["pref.drink.coffee"], "kind": "preference", "topic": "咖啡偏好",
			"content": " ", "confidence": 0.96, "importance": 0.7, "visibility": "session"
		}],
		"thread": "", "summary_note": "合并咖啡偏好"
	}`}
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)
	for i := range 62 {
		runtime.remember(MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9001", SelfID: "42", ContextNamespace: "bot-main",
			UserID: "u1", SenderName: "Alice", MessageID: fmt.Sprintf("msg-%d", i), Time: 1764500000 + int64(i*15),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": fmt.Sprintf("今天第%d杯咖啡", i)}}},
		})
	}
	record, err := runtime.RunDreamNow(context.Background(), "bot-main", "9001", "")
	if err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("expected 1 dream LLM call, got %d", provider.calls)
	}
	for _, change := range record.MemoryChanges {
		if change.Action == "merged" {
			t.Fatalf("没写成的合并不该记进账本: %#v", change)
		}
	}
	for _, request := range store.applied {
		for _, candidate := range request.Candidates {
			if candidate.Action == MemoryActionForget || len(candidate.ObsoleteKeys) > 0 {
				t.Fatalf("没写成的合并不该动旧记忆: %#v", candidate)
			}
		}
	}
}

func TestDreamPatrolTriggersAfterIdleAndRespectsCooldown(t *testing.T) {
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}}
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetStructuredMemoryStore(store)

	t0 := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	for i := 0; i < dreamMinAutoMessages; i++ {
		ev := MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9002", UserID: "u1", SenderName: "Alice",
			MessageID: fmt.Sprintf("m-%d", i), Time: t0.Add(time.Duration(i) * time.Minute).Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "晚上继续讨论部署方案"}}},
		}
		runtime.noteDreamSessionActivity(ev, "bot-main:group:9002", nil)
	}

	// 未安静满 45 分钟时不触发做梦。
	runtime.runDreamPatrolOnce(context.Background(), store, t0.Add(30*time.Minute))
	if len(store.enqueued) != 0 {
		t.Fatalf("dream patrol fired before idle window: %#v", store.enqueued)
	}

	// 安静满 45 分钟以上后自动入队一条做梦任务。
	idleNow := t0.Add(time.Duration(dreamMinAutoMessages)*time.Minute + dreamIdleSilence + 2*time.Minute)
	runtime.runDreamPatrolOnce(context.Background(), store, idleNow)
	if len(store.enqueued) != 1 || store.enqueued[0].Kind != MemoryJobDream {
		t.Fatalf("expected 1 dream job enqueued, got %#v", store.enqueued)
	}

	// 刚做完梦后的 24 小时冷却期内，即使又有新消息也不重复自动做梦。
	_, _ = store.RecordMemoryLedger(context.Background(), MemoryLedgerRecord{
		BotProfileID: "bot-main",
		Session:      "bot-main:group:9002",
		Stage:        MemoryLedgerStageDream,
		Status:       MemoryLedgerStatusApplied,
		CreatedAt:    idleNow,
	})
	for i := 0; i < dreamMinAutoMessages; i++ {
		ev := MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9002", UserID: "u1", SenderName: "Alice",
			MessageID: fmt.Sprintf("m2-%d", i), Time: idleNow.Add(time.Duration(i+1) * time.Minute).Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "补充几条讨论"}}},
		}
		runtime.noteDreamSessionActivity(ev, "bot-main:group:9002", nil)
	}
	runtime.runDreamPatrolOnce(context.Background(), store, idleNow.Add(3*time.Hour))
	if len(store.enqueued) != 1 {
		t.Fatalf("dream patrol ignored 18h cooldown: %#v", store.enqueued)
	}
}

// dreamTimelineStore 是只给做梦取消息用的消息库：按会话存一条时间线，按秒区间取。
type dreamTimelineStore struct {
	events []MessageEvent
}

func (s *dreamTimelineStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *dreamTimelineStore) ListRecentMessageEvents(_ context.Context, _ string, limit int) ([]MessageEvent, error) {
	if len(s.events) > limit {
		return append([]MessageEvent(nil), s.events[len(s.events)-limit:]...), nil
	}
	return append([]MessageEvent(nil), s.events...), nil
}

func (s *dreamTimelineStore) ListMessageEventsBetween(_ context.Context, _ string, fromTime, throughTime int64) ([]MessageEvent, error) {
	var out []MessageEvent
	for _, event := range s.events {
		if event.Time >= fromTime && event.Time <= throughTime {
			out = append(out, event)
		}
	}
	return out, nil
}

// scriptedDreamProvider 按顺序回放几轮响应，记下每轮请求。
type scriptedDreamProvider struct {
	responses []*llm.GenerateResponse
	requests  []llm.GenerateRequest
}

func (p *scriptedDreamProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.requests = append(p.requests, req)
	if len(p.responses) == 0 {
		return nil, fmt.Errorf("no scripted response left")
	}
	response := p.responses[0]
	p.responses = p.responses[1:]
	return response, nil
}

// 做梦照 Claude Code 的 Auto Dream：看上次做梦以来的合批日志和最近几十条原话，原话不
// 逐条给，要核对的事用 dream_search 去搜；一次做完整个积压，游标推到最后一条。
// 12-10 生产里上午说要把投影幕布扛上 15 楼，两次做梦之间积了几百条，只喂最近 120 条
// 的老做法从没看到那段。
func TestDreamReadsLogAndSearchesBacklog(t *testing.T) {
	const session = "bot-main:group:9003"
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}}
	submit := map[string]any{
		"memory_ops": []any{},
		"summaries": []any{map[string]any{
			"key": "summary.2026-12-10.screen", "topic": "扛幕布", "confidence": 0.9, "importance": 0.7,
			"content": "2026-12-10 上午 Alice 说三米二的投影幕布进不了电梯，家住15楼。",
		}},
		"thread":       "Alice 已经把幕布扛上楼。",
		"summary_note": "对照日志检索了幕布那段",
	}
	provider := &scriptedDreamProvider{responses: []*llm.GenerateResponse{
		{Model: "k3", Usage: llm.Usage{InputTokens: 100}, ToolCalls: []llm.ToolCall{{ID: "s1", Name: dreamSearchToolName, Arguments: map[string]any{"query": "幕布进不了电梯", "group_id": "100200", "from_time": "2020-01-01"}}}},
		{Model: "k3", Usage: llm.Usage{InputTokens: 50}, ToolCalls: []llm.ToolCall{{ID: "d1", Name: "dream_submit", Arguments: submit}}},
	}}
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)

	cursor := time.Date(2026, 12, 9, 3, 13, 0, 0, time.UTC)
	timeline := &dreamTimelineStore{}
	add := func(at time.Time, id, text string) {
		timeline.events = append(timeline.events, MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003", UserID: "u1", SenderName: "Alice",
			MessageID: id, Time: at.Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
		})
	}
	add(cursor.Add(-time.Minute), "old", "上次已经整理过的话")
	for i := 0; i < 300; i++ {
		text := fmt.Sprintf("闲聊第%03d句", i)
		switch i {
		case 99:
			text = "这是投影幕布"
		case 100:
			text = "三米二的幕布进不了电梯"
		case 101:
			text = "我家住在15楼"
		}
		add(cursor.Add(time.Duration(i+1)*time.Minute), fmt.Sprintf("m-%d", i), text)
	}
	runtime.SetMessageHistoryStore(timeline)
	now := cursor.Add(30 * time.Hour)
	runtime.now = func() time.Time { return now }
	_, _ = store.RecordMemoryLedger(context.Background(), MemoryLedgerRecord{
		BotProfileID: "bot-main", Session: session, Stage: MemoryLedgerStageDream,
		Status: MemoryLedgerStatusApplied, WindowEnd: cursor, CreatedAt: cursor.Add(time.Minute),
	})
	_, _ = store.RecordMemoryLedger(context.Background(), MemoryLedgerRecord{
		BotProfileID: "bot-main", Session: session, Stage: MemoryLedgerStageWindow, Status: MemoryLedgerStatusApplied,
		CreatedAt:     cursor.Add(102 * time.Minute),
		MemoryChanges: []MemoryLedgerMemoryChange{{Action: "thread", Content: "Alice 吐槽15楼搬投影幕布上楼难"}},
	})
	job := MemoryJob{ID: "dream-1", Attempts: 1, Payload: MemoryJobPayload{
		Kind: MemoryJobDream, ProfileID: "bot-main", Session: session, GroupID: "9003",
		Event: MessageEvent{Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003"},
	}}

	record, err := runtime.executeDreamMemoryJob(context.Background(), store, job)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("expected a search round and a submit round, got %d", len(provider.requests))
	}
	prompt := provider.requests[0].Messages[len(provider.requests[0].Messages)-1].Content
	if !strings.Contains(prompt, "Alice 吐槽15楼搬投影幕布上楼难") || !strings.Contains(prompt, `"message_count":300`) {
		t.Fatalf("the first round should carry the window log and backlog size: %s", prompt)
	}
	if strings.Contains(prompt, "这是投影幕布") || strings.Contains(prompt, "上次已经整理过的话") || !strings.Contains(prompt, "闲聊第299句") {
		t.Fatalf("only the most recent messages should be given verbatim: %s", prompt)
	}
	toolResult := provider.requests[1].Messages[len(provider.requests[1].Messages)-1]
	// 检索走主聊天的 search 后端，会话和时间范围由做梦定死，模型传的 group_id、from_time 不算数。
	if toolResult.Role != llm.RoleTool || toolResult.ToolName != "search" ||
		!strings.Contains(toolResult.Content, "三米二的幕布进不了电梯") || !strings.Contains(toolResult.Content, `"group_id":"9003"`) ||
		!strings.Contains(toolResult.Content, cursor.Add(time.Second).In(profileLocation("bot-main")).Format("2006-01-02 15:04:05")+" ~ "+
			cursor.Add(300*time.Minute).In(profileLocation("bot-main")).Format("2006-01-02 15:04:05")) {
		t.Fatalf("search should hit the backlog of this session only: %#v", toolResult)
	}
	if record.MessageCount != 300 || !record.WindowEnd.Equal(cursor.Add(300*time.Minute)) || record.InputTokens != 150 {
		t.Fatalf("ledger should cover the whole backlog and sum both rounds: %#v", record)
	}

	// 做完之后 24 小时内不再自动做梦。
	for i := 0; i < dreamMinAutoMessages; i++ {
		runtime.noteDreamSessionActivity(MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003", UserID: "u1", SenderName: "Alice",
			MessageID: fmt.Sprintf("after-%d", i), Time: now.Add(time.Duration(i) * time.Minute).Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "又聊了几句"}}},
		}, session, nil)
	}
	runtime.runDreamPatrolOnce(context.Background(), store, now.Add(2*time.Hour))
	if len(store.enqueued) != 0 {
		t.Fatalf("no automatic dream within 24 hours of the last one: %#v", store.enqueued)
	}
}

// sessionTimelineStore 按会话分开存消息，给启动补积压的测试用。
type sessionTimelineStore struct {
	events map[string][]MessageEvent
}

func (s *sessionTimelineStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *sessionTimelineStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *sessionTimelineStore) ListMessageEventsBetween(_ context.Context, session string, fromTime, throughTime int64) ([]MessageEvent, error) {
	var out []MessageEvent
	for _, event := range s.events[session] {
		if event.Time >= fromTime && event.Time <= throughTime {
			out = append(out, event)
		}
	}
	return out, nil
}

// 巡检名单只在内存里：重启前积下的消息，以前要等重启后又来够 15 条才轮得到。
// 启动时按账本游标把积压够数的会话补进名单，过了冷却又空闲的巡检第一轮就排上；
// 不够数的不补；启动后已经来过消息的会话只补条数，样本和最近活动时间照旧。
func TestDreamSeedsBacklogSessionsFromLedgerOnStart(t *testing.T) {
	const (
		busy  = "bot-main:group:9101"
		quiet = "bot-main:group:9102"
		live  = "bot-main:group:9103"
	)
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}}
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetStructuredMemoryStore(store)

	cursor := time.Date(2026, 12, 9, 3, 13, 0, 0, time.UTC)
	now := cursor.Add(30 * time.Hour)
	runtime.now = func() time.Time { return now }
	group := func(groupID string, count int) []MessageEvent {
		var out []MessageEvent
		for i := 0; i < count; i++ {
			out = append(out, MessageEvent{
				Kind: EventKindGroup, ProfileID: "bot-main", GroupID: groupID, UserID: "u1", SenderName: "Alice",
				MessageID: fmt.Sprintf("%s-%d", groupID, i), Time: cursor.Add(time.Duration(i+1) * 20 * time.Second).Unix(),
				Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": fmt.Sprintf("第%03d句", i)}}},
			})
		}
		return out
	}
	timeline := &sessionTimelineStore{events: map[string][]MessageEvent{
		busy:  group("9101", 614),
		quiet: group("9102", dreamMinAutoMessages-1),
		live:  group("9103", 200),
	}}
	runtime.SetMessageHistoryStore(timeline)
	for _, session := range []string{busy, quiet, live} {
		_, _ = store.RecordMemoryLedger(context.Background(), MemoryLedgerRecord{
			BotProfileID: "bot-main", Session: session, Stage: MemoryLedgerStageDream,
			Status: MemoryLedgerStatusApplied, WindowEnd: cursor, CreatedAt: cursor.Add(time.Minute),
		})
	}
	// 重启后已经来过一条消息的会话。
	liveLast := timeline.events[live][len(timeline.events[live])-1]
	runtime.noteDreamSessionActivity(liveLast, live, nil)

	runtime.seedDreamBacklogSessions(context.Background(), store, now)
	runtime.runDreamPatrolOnce(context.Background(), store, now)

	enqueued := map[string]MemoryJobPayload{}
	for _, payload := range store.enqueued {
		enqueued[payload.Session] = payload
	}
	if len(store.enqueued) != 2 {
		t.Fatalf("both backlogged sessions should be enqueued once: %#v", store.enqueued)
	}
	for _, session := range []string{busy, live} {
		payload, ok := enqueued[session]
		if !ok || payload.TriggerReason != "会话空闲自动做梦" {
			t.Fatalf("%s should be enqueued from its cursor: %#v", session, payload)
		}
	}
	runtime.dreamTracker.mu.Lock()
	defer runtime.dreamTracker.mu.Unlock()
	if entry := runtime.dreamTracker.sessions[dreamScopeKey("bot-main", quiet)]; entry != nil {
		t.Fatalf("a session below the threshold should not be seeded: %#v", entry)
	}
	if entry := runtime.dreamTracker.sessions[dreamScopeKey("bot-main", live)]; entry == nil || entry.messagesSinceDream != 200 ||
		entry.sample.MessageID != liveLast.MessageID || !entry.lastActivityAt.Equal(time.Unix(liveLast.Time, 0).UTC()) {
		t.Fatalf("a live session should keep its sample and only take the backlog count: %#v", entry)
	}
}
