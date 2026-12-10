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
	userMem.profiles["u1"] = UserMemoryProfile{UserID: "u1", Favorability: 10, MessageCount: 3}
	userMem.profiles["u2"] = UserMemoryProfile{UserID: "u2", Favorability: 20, MessageCount: 5}

	src0 := 0
	src1 := 1
	_ = src0
	_ = src1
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
			"relationships": [
				{
					"user_id": "u1",
					"source_index": 0,
					"should_update": false,
					"delta": 0,
					"confidence": 0.95,
					"reason": "日常分享宠物情况"
				},
				{
					"user_id": "u2",
					"source_index": 1,
					"should_update": true,
					"delta": 2,
					"confidence": 0.94,
					"reason": "真诚感谢机器人帮忙排查配置",
					"portrait": [
						{"field": "occupation", "value": "做运维工程师", "evidence": "平时管 K8s 集群", "source": "stated", "confidence": 0.96}
					]
				}
			],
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
	if got := userMem.profiles["u2"]; got.Favorability != 22 || len(got.Portrait) != 0 {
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
	if len(rec.Participants) != 2 || len(rec.MemoryChanges) != 2 || len(rec.PortraitChanges) != 0 || len(rec.FavorabilityChanges) != 1 || rec.MoodDelta != 2 {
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
				foundObsoleteForget++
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

	// 刚做完梦后的 18 小时冷却期内，即使又有新消息也不重复自动做梦。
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

// 热闹的群两次做梦之间远不止一段的量：做梦要从上次整理到的位置往后一段一段接着
// 整理，而不是只看最近一段，否则前面的消息滑出回复窗口后就再也没有去处。
func TestDreamWorksThroughBacklogFromLedgerCursor(t *testing.T) {
	const session = "bot-main:group:9003"
	store := &testLedgerMemoryStore{testStructuredMemoryStore: &testStructuredMemoryStore{}}
	provider := &usageMockLLMProvider{
		model: "k3",
		reply: `{"memory_ops":[],"summaries":[{"key":"summary.2026-12-10.screen","topic":"扛幕布","content":"2026-12-10 上午 Alice 说要把三米二的投影幕布搬上15楼，幕布进不了电梯。","confidence":0.9,"importance":0.7}],"thread":"大家在聊扛幕布。","summary_note":"整理一段"}`,
	}
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(store)

	cursor := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	timeline := &dreamTimelineStore{}
	text := func(i int) string { return fmt.Sprintf("第%03d句", i) }
	// 游标之前已经整理过的 5 条，不该再进来。
	for i := 0; i < 5; i++ {
		timeline.events = append(timeline.events, MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003", UserID: "u1", SenderName: "Alice",
			MessageID: fmt.Sprintf("old-%d", i), Time: cursor.Add(time.Duration(i-5) * time.Minute).Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "整理过的旧话"}}},
		})
	}
	for i := 0; i < 200; i++ {
		at := cursor.Add(time.Duration(i+1) * 10 * time.Second)
		if i == dreamMaxSampleEvents {
			// 和上一条同一秒：段尾不能把这一秒切开。
			at = cursor.Add(time.Duration(i) * 10 * time.Second)
		}
		timeline.events = append(timeline.events, MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003", UserID: "u1", SenderName: "Alice",
			MessageID: fmt.Sprintf("m-%d", i), Time: at.Unix(),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text(i)}}},
		})
	}
	runtime.SetMessageHistoryStore(timeline)
	now := cursor.Add(2 * time.Hour)
	runtime.now = func() time.Time { return now }
	_, _ = store.RecordMemoryLedger(context.Background(), MemoryLedgerRecord{
		BotProfileID: "bot-main", Session: session, Stage: MemoryLedgerStageDream,
		Status: MemoryLedgerStatusApplied, WindowEnd: cursor, CreatedAt: cursor.Add(time.Minute),
	})
	job := MemoryJob{ID: "dream-1", Attempts: 1, Payload: MemoryJobPayload{
		Kind: MemoryJobDream, ProfileID: "bot-main", Session: session, GroupID: "9003",
		Event: MessageEvent{Kind: EventKindGroup, ProfileID: "bot-main", GroupID: "9003"},
	}}

	first, err := runtime.executeDreamMemoryJob(context.Background(), store, job)
	if err != nil {
		t.Fatal(err)
	}
	prompt := provider.last.Messages[len(provider.last.Messages)-1].Content
	if strings.Contains(prompt, "整理过的旧话") || !strings.Contains(prompt, text(0)) || strings.Contains(prompt, text(dreamMaxSampleEvents-1)) {
		t.Fatalf("first chunk should start right after the cursor and stop before the split second: %s", prompt)
	}
	if first.MessageCount != dreamMaxSampleEvents-1 {
		t.Fatalf("first chunk size = %d, want %d", first.MessageCount, dreamMaxSampleEvents-1)
	}
	if strings.Contains(prompt, "current_thread") {
		t.Fatalf("an old chunk must not see the current thread: %s", prompt)
	}
	for _, req := range store.applied {
		for _, candidate := range req.Candidates {
			if candidate.Kind == MemoryKindThread {
				t.Fatalf("an old chunk must not rewrite the thread: %#v", candidate)
			}
		}
	}

	// 后面还有没整理的：巡检不等空闲、不看冷却，按新游标排下一段，且同一游标只排一次。
	runtime.runDreamPatrolOnce(context.Background(), store, now)
	if len(store.enqueued) != 1 || store.enqueued[0].TriggerReason != "积压消息分段做梦" ||
		store.enqueued[0].Nonce != fmt.Sprintf("backlog:%d", first.WindowEnd.Unix()) {
		t.Fatalf("backlog dream not enqueued from the new cursor: %#v", store.enqueued)
	}

	second, err := runtime.executeDreamMemoryJob(context.Background(), store, MemoryJob{ID: "dream-2", Attempts: 1, Payload: store.enqueued[0]})
	if err != nil {
		t.Fatal(err)
	}
	prompt = provider.last.Messages[len(provider.last.Messages)-1].Content
	if !strings.Contains(prompt, text(dreamMaxSampleEvents-1)) || !strings.Contains(prompt, text(199)) || strings.Contains(prompt, text(dreamMaxSampleEvents-2)) {
		t.Fatalf("second chunk should pick up exactly where the first stopped: %s", prompt)
	}
	if second.MessageCount != 200-(dreamMaxSampleEvents-1) {
		t.Fatalf("second chunk size = %d", second.MessageCount)
	}
	// 追平之后这一段就是「现在」，便签照常更新；巡检回到等空闲、看冷却。
	threadWritten := false
	for _, req := range store.applied {
		for _, candidate := range req.Candidates {
			if candidate.Kind == MemoryKindThread {
				threadWritten = true
			}
		}
	}
	if !threadWritten {
		t.Fatal("the chunk that reaches the present should update the thread")
	}
	runtime.runDreamPatrolOnce(context.Background(), store, now.Add(time.Minute))
	if len(store.enqueued) != 1 {
		t.Fatalf("caught-up session should wait for idle again: %#v", store.enqueued)
	}
}
