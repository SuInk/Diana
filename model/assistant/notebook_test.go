// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// memoryNotebookStore 是笔记本的内存实现，只服务测试。匹配逻辑照着 SQLite 那边写：
// 条目和别名都参与「这段话里出现了哪个词」的子串匹配。
type memoryNotebookStore struct {
	entries map[string]NotebookEntry
	// touchedMu 护着 touched：命中回写在运行时的后台协程里做，用例线程同时在读。
	touchedMu sync.Mutex
	touched   map[string]int
	nextID    int
}

func newMemoryNotebookStore() *memoryNotebookStore {
	return &memoryNotebookStore{entries: map[string]NotebookEntry{}, touched: map[string]int{}}
}

func notebookStoreKey(scope, term string) string {
	return scope + "|" + NormalizeNotebookTitle(term)
}

func (s *memoryNotebookStore) UpsertNotebookEntry(_ context.Context, request NotebookUpsertRequest) (NotebookEntry, bool, error) {
	if request.CreateOnly {
		for _, scope := range append([]string{request.ScopeKey}, request.GuardScopes...) {
			for _, entry := range s.entries {
				if entry.ScopeKey != scope {
					continue
				}
				for _, term := range append([]string{entry.Term}, entry.Aliases...) {
					if NormalizeNotebookTitle(term) == NormalizeNotebookTitle(request.Term) {
						return entry, false, nil
					}
				}
			}
		}
	}
	key := notebookStoreKey(request.ScopeKey, request.Term)
	entry, found := s.entries[key]
	created := !found
	if created {
		s.nextID++
		entry = NotebookEntry{
			ID:           "notebook-" + itoa(s.nextID),
			ScopeKey:     request.ScopeKey,
			AuthorUserID: request.EditorUserID,
			AuthorName:   request.EditorName,
			CreatedAt:    request.Now,
		}
	}
	entry.Kind = NormalizeNotebookKind(string(request.Kind))
	entry.Term = request.Term
	entry.Aliases = NormalizeNotebookAliases(request.Term, request.Aliases)
	entry.Meaning = request.Meaning
	entry.Example = request.Example
	entry.Note = request.Note
	entry.EditorUserID = request.EditorUserID
	entry.EditorName = request.EditorName
	entry.Version++
	entry.Status = NotebookStatusActive
	entry.UpdatedAt = request.Now
	entry.Revisions = append([]NotebookRevision{{
		Version: entry.Version, Meaning: request.Meaning, Note: request.Note,
		EditorUserID: request.EditorUserID, RecordedAt: request.Now,
	}}, entry.Revisions...)
	s.entries[key] = entry
	return entry, created, nil
}

func (s *memoryNotebookStore) setStatus(scope, term string, status NotebookStatus, editorUserID, editorName, note string, now time.Time) (NotebookEntry, bool, error) {
	key := notebookStoreKey(scope, term)
	entry, found := s.entries[key]
	if !found {
		return NotebookEntry{}, false, nil
	}
	entry.Status = status
	entry.Note = note
	entry.EditorUserID = editorUserID
	entry.EditorName = editorName
	entry.Version++
	entry.UpdatedAt = now
	s.entries[key] = entry
	return entry, true, nil
}

func (s *memoryNotebookStore) DeleteNotebookEntry(_ context.Context, scopeKey, term, editorUserID, editorName, note string, now time.Time) (NotebookEntry, bool, error) {
	return s.setStatus(scopeKey, term, NotebookStatusDeleted, editorUserID, editorName, note, now)
}

func (s *memoryNotebookStore) RestoreNotebookEntry(_ context.Context, scopeKey, term, editorUserID, editorName string, now time.Time) (NotebookEntry, bool, error) {
	return s.setStatus(scopeKey, term, NotebookStatusActive, editorUserID, editorName, "", now)
}

func (s *memoryNotebookStore) LookupNotebookEntries(_ context.Context, query NotebookQuery) ([]NotebookEntry, error) {
	text := NormalizeNotebookTitle(query.Text)
	hits := make([]NotebookEntry, 0, len(s.entries))
	for _, scope := range query.ScopeKeys {
		for _, entry := range s.entries {
			if entry.ScopeKey != scope || entry.Status != NotebookStatusActive {
				continue
			}
			matched := false
			for _, candidate := range append([]string{entry.Term}, entry.Aliases...) {
				if normalized := NormalizeNotebookTitle(candidate); normalized != "" && strings.Contains(text, normalized) {
					matched = true
					break
				}
			}
			if matched {
				hits = append(hits, entry)
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Term < hits[j].Term })
	SortNotebookEntriesByScope(hits, query.ScopeKeys)
	return hits, nil
}

func (s *memoryNotebookStore) ListNotebookEntries(_ context.Context, query NotebookQuery) ([]NotebookEntry, error) {
	items := s.matchingList(query)
	if query.Limit > 0 && len(items) > query.Limit {
		items = items[:query.Limit]
	}
	return items, nil
}

func (s *memoryNotebookStore) CountNotebookEntries(_ context.Context, query NotebookQuery) (int, error) {
	return len(s.matchingList(query)), nil
}

// matchingList 照 SQLite 实现：默认按作用域、命中次数排；ByCreated 时按
// (created_at, id) 新到旧排，Before 之后的才算。
func (s *memoryNotebookStore) matchingList(query NotebookQuery) []NotebookEntry {
	items := make([]NotebookEntry, 0, len(s.entries))
	touched := s.touchedSnapshot()
	for _, scope := range query.ScopeKeys {
		for _, entry := range s.entries {
			if entry.ScopeKey != scope {
				continue
			}
			if entry.Status == NotebookStatusDeleted && !query.IncludeDeleted {
				continue
			}
			if before := query.Before; query.ByCreated && before != nil &&
				!(entry.CreatedAt.Before(before.At) || (entry.CreatedAt.Equal(before.At) && entry.ID < before.ID)) {
				continue
			}
			entry.UsageCount += touched[entry.ID]
			items = append(items, entry)
		}
	}
	if !query.ByCreated {
		SortNotebookEntriesByScope(items, query.ScopeKeys)
		return items
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].ID > items[j].ID
	})
	return items
}

func (s *memoryNotebookStore) NotebookEntryDetail(_ context.Context, scopeKey, term string) (NotebookEntry, bool, error) {
	entry, found := s.entries[notebookStoreKey(scopeKey, term)]
	return entry, found, nil
}

func (s *memoryNotebookStore) TouchNotebookEntries(_ context.Context, ids []string, _ time.Time) error {
	s.touchedMu.Lock()
	defer s.touchedMu.Unlock()
	for _, id := range ids {
		s.touched[id]++
	}
	return nil
}

func (s *memoryNotebookStore) touchedSnapshot() map[string]int {
	s.touchedMu.Lock()
	defer s.touchedMu.Unlock()
	out := make(map[string]int, len(s.touched))
	for id, count := range s.touched {
		out[id] = count
	}
	return out
}

func newNotebookRuntime(t *testing.T, store NotebookStore) *Runtime {
	t.Helper()
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if store != nil {
		runtime.SetNotebookStore(store)
	}
	return runtime
}

// newIsolatedNotebookRuntime 关掉「笔记本跟随机器人」，给按会话隔离那一档的用例用。
func newIsolatedNotebookRuntime(t *testing.T, store NotebookStore) *Runtime {
	t.Helper()
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000", NotebookSharedScopeEnabled: boolPointer(false)}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if store != nil {
		runtime.SetNotebookStore(store)
	}
	return runtime
}

func notebookTestEvent(userID, text string) MessageEvent {
	return MessageEvent{
		Kind:      EventKindGroup,
		SelfID:    "10000",
		ProfileID: "qq",
		UserID:    userID,
		GroupID:   "20002",
		MessageID: "m1",
		Segments:  []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

func runNotebookTool(t *testing.T, runtime *Runtime, event MessageEvent, owner bool, input map[string]any) (dianaNotebookResult, error) {
	t.Helper()
	tool := newDianaNotebookTool(runtime, event, RelationshipPolicy{Owner: owner})
	raw, err := tool.Run(context.Background(), input)
	if err != nil {
		return dianaNotebookResult{}, err
	}
	var result dianaNotebookResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return result, nil
}

// 笔记本的价值在自动命中：用户不会为了一个梗特意说「查一下笔记本」，模型也不会主动去
// 查一个它以为自己认识的词。
func TestNotebookContextInjectsMatchedEntries(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	if _, _, err := store.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: "group:20002", Term: "带薪拉屎", Aliases: []string{"DXLS"},
		Meaning: "上班时间摸鱼", Example: "今天带薪拉屎半小时", Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	event := notebookTestEvent("10005", "今天 dxls 了半小时")
	block := runtime.notebookContext(context.Background(), event, "今天 dxls 了半小时")
	if !strings.Contains(block, "带薪拉屎") || !strings.Contains(block, "上班时间摸鱼") {
		t.Fatalf("block = %q", block)
	}
	// 命中的笔记是拿来理解的，不是拿来复述的：少了这句模型会回一段词义解释。
	if !strings.Contains(block, "不要复述笔记") {
		t.Fatalf("block 缺少使用约束: %q", block)
	}
	if !strings.Contains(block, "又作 DXLS") || !strings.Contains(block, "例：今天带薪拉屎半小时") {
		t.Fatalf("别名和例句没有进上下文: %q", block)
	}

	// 命中要回写，否则冷热排序永远不动，笔记本也就无从维护。
	waitForCondition(t, 2*time.Second, func() bool { return len(store.touchedSnapshot()) > 0 })
	if touched := store.touchedSnapshot(); len(touched) != 1 {
		t.Fatalf("touched = %v", touched)
	}

	if block := runtime.notebookContext(context.Background(), notebookTestEvent("10005", "今天天气不错"), "今天天气不错"); block != "" {
		t.Fatalf("没命中时不该注入任何东西: %q", block)
	}
}

func TestNotebookContextSkipsNoisyAutoLearnedEntries(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	ctx := context.Background()
	// 噪音过滤上线前自动学进来的 www：命中后不该再进上下文。
	if _, _, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
		ScopeKey: "group:20002", Term: "www", Meaning: "表示笑声，常放在句尾",
		EditorUserID: SlangAutoEditorID, Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	text := "这也太逗了www"
	if block := runtime.notebookContext(ctx, notebookTestEvent("10005", text), text); block != "" {
		t.Fatalf("自动学习的噪音词条不该进上下文: %q", block)
	}
	if block := runtime.notebookContextForRouting(ctx, notebookTestEvent("10005", text), text); block != "" {
		t.Fatalf("接话判断也不该带上噪音词条: %q", block)
	}
	// 常驻目录每轮都带，漏一条等于每轮都在教这个口癖。
	if index := runtime.memoryEntityIndexContext(ctx, notebookTestEvent("10005", text)); strings.Contains(index, "表示笑声") {
		t.Fatalf("常驻词条目录不该带上噪音词条: %q", index)
	}

	// 群友手动写的同名词条照常生效。
	if _, _, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
		ScopeKey: "group:20002", Term: "www", Meaning: "群里约定的暗号",
		EditorUserID: "10005", Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if block := runtime.notebookContext(ctx, notebookTestEvent("10005", text), text); !strings.Contains(block, "群里约定的暗号") {
		t.Fatalf("手动词条应当注入: %q", block)
	}
}

// 待办只在当事人在场时进上下文：别人随口提到触发词，不该翻出不相干的旧账。
func TestNotebookContextInjectsTodoOnlyWhenPartyPresent(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	ctx := context.Background()
	if _, _, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
		ScopeKey: "group:20002", Kind: NotebookKindTodo, Term: "小北欠一块草莓蛋糕", Aliases: []string{"草莓蛋糕"},
		Meaning: "小北把小南认错了，许诺赔一块", EditorUserID: "10006", EditorName: "小北", Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	text := "请你吃草莓蛋糕"
	at := func(id string) MessageSegment {
		return MessageSegment{Type: "at", Data: map[string]string{"qq": id}}
	}
	for _, tc := range []struct {
		name   string
		userID string
		edit   func(*MessageEvent)
		want   bool
	}{
		{"无关的人", "10005", nil, false},
		{"无关的人 @ 机器人", "10005", func(e *MessageEvent) { e.Segments = append(e.Segments, at("10000")) }, false},
		{"昵称只出现在正文里", "10005", func(e *MessageEvent) { e.SenderName = "小南" }, false},
		{"记下的人在说话", "10006", nil, true},
		{"@ 了当事人", "10005", func(e *MessageEvent) { e.Segments = append(e.Segments, at("10006")) }, true},
		{"引用了当事人", "10005", func(e *MessageEvent) { e.Quoted = &QuotedMessage{UserID: "10006", RawMessage: "嗯"} }, true},
		{"标题写着发言者", "10007", func(e *MessageEvent) { e.SenderName = "小北" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := notebookTestEvent(tc.userID, text)
			if tc.edit != nil {
				tc.edit(&event)
			}
			if got := runtime.notebookContext(ctx, event, text) != ""; got != tc.want {
				t.Fatalf("注入 = %v, want %v", got, tc.want)
			}
			if got := runtime.notebookContextForRouting(ctx, event, text) != ""; got != tc.want {
				t.Fatalf("接话判断注入 = %v, want %v", got, tc.want)
			}
			// 没注入的待办，主动搜聊天记录时仍要能带出来；注入过的不重复给。
			lookup := &historyRelatedLookup{runtime: runtime, event: event}
			hits := lookup.notInjectedNotebook(lookup.recallNotebook(ctx, "草莓蛋糕", "", 5))
			if got := len(hits) == 0; got != tc.want {
				t.Fatalf("related 去重 = %v, want %v", got, tc.want)
			}
		})
	}
}

// 控制台写的待办认不出当事人，照常注入。
func TestNotebookContextKeepsConsoleTodo(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	ctx := context.Background()
	if _, _, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
		ScopeKey: "group:20002", Kind: NotebookKindTodo, Term: "周五开黑", Aliases: []string{"开黑"},
		Meaning: "周五晚上一起", EditorUserID: NotebookConsoleEditorID, Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if runtime.notebookContext(ctx, notebookTestEvent("10005", "开黑吗"), "开黑吗") == "" {
		t.Fatal("控制台写的待办应当照常注入")
	}
}

func TestProactiveRouterReceivesMatchedNotebookContext(t *testing.T) {
	store := newMemoryNotebookStore()
	provider := &capturingLLMProvider{reply: `{"relevance":{"directed":true,"reason":"笔记本说明 zgm 是公开询问在干嘛"},"chat_in":{"score":0.1,"reason":"不是闲聊"}}`}
	runtime := NewRuntime(BotConfig{
		OwnerID: "10001", BotAccount: "10000", ProactiveReplyThreshold: 0.9, ProactiveReplyChance: 1,
	}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetNotebookStore(store)
	if _, _, err := store.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: "group:20002", Term: "zgm", Meaning: "在干嘛，用于随口询问对方正在做什么", Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	event := notebookTestEvent("10005", "zgm")
	if !runtime.shouldHandleProactiveReply(context.Background(), event, "zgm") {
		t.Fatal("known notebook question was not allowed by proactive routing")
	}
	request := provider.requestSnapshot()
	if len(request.Messages) < 2 {
		t.Fatalf("router request = %#v", request.Messages)
	}
	payload := request.Messages[1].Content
	for _, want := range []string{"群内术语", "zgm", "在干嘛"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("router payload missing %q: %s", want, payload)
		}
	}
	prompt := request.Messages[0].Content
	for _, want := range []string{"群内术语", "不能再称它为未解释缩写", "zgm=在干嘛"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("router prompt missing %q: %s", want, prompt)
		}
	}
	if touched := store.touchedSnapshot(); len(touched) != 0 {
		t.Fatalf("routing lookup changed notebook usage counts: %#v", touched)
	}
}

// 没有存储层时笔记本整体静默失效，回复照常。
func TestNotebookContextEmptyWithoutStore(t *testing.T) {
	runtime := newNotebookRuntime(t, nil)
	if block := runtime.notebookContext(context.Background(), notebookTestEvent("10005", "dxls"), "dxls"); block != "" {
		t.Fatalf("block = %q", block)
	}
	if _, err := runNotebookTool(t, runtime, notebookTestEvent("10005", "记一下"), true, map[string]any{
		"operation": "upsert", "term": "梗", "meaning": "意思",
	}); err == nil {
		t.Fatal("没有存储层时工具应当明确报错，而不是假装记住了")
	}
}

// 同一个词第二次写入是修订，不是新建：笔记本要能一直被改。
func TestDianaNotebookToolUpsertRevises(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newIsolatedNotebookRuntime(t, store)
	event := notebookTestEvent("10005", "记一下")

	result, err := runNotebookTool(t, runtime, event, false, map[string]any{
		"operation": "upsert", "term": "typo姐", "meaning": "打错字最多的人", "aliases": []any{"typo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "created" || result.Entry == nil || result.Entry.ScopeKey != "group:20002" {
		t.Fatalf("result = %+v", result)
	}

	result, err = runNotebookTool(t, runtime, event, false, map[string]any{
		"operation": "upsert", "term": "Typo姐", "meaning": "现在是夸人", "note": "用法反转了",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "updated" || result.Entry.Version != 2 {
		t.Fatalf("result = %+v", result)
	}

	got, err := runNotebookTool(t, runtime, event, false, map[string]any{"operation": "get", "term": "typo姐"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Entry == nil || got.Entry.Meaning != "现在是夸人" {
		t.Fatalf("get = %+v", got)
	}

	missing, err := runNotebookTool(t, runtime, event, false, map[string]any{"operation": "get", "term": "没收录过的词"})
	if err != nil {
		t.Fatal(err)
	}
	if missing.Action != "missing" || missing.Entry != nil {
		t.Fatalf("missing = %+v", missing)
	}
}

// 释义为空时必须报错：不知道意思就别记，别编一个。
func TestDianaNotebookToolRejectsEmptyMeaning(t *testing.T) {
	runtime := newNotebookRuntime(t, newMemoryNotebookStore())
	if _, err := runNotebookTool(t, runtime, notebookTestEvent("10005", "记一下"), true, map[string]any{
		"operation": "upsert", "term": "梗", "meaning": "   ",
	}); err == nil {
		t.Fatal("空释义应当被拒绝")
	}
}

// 全局笔记本是主人特权：一个群的内部梗不该由一个人替所有群定义。
// 默认笔记本跟随机器人：群聊和私聊里普通成员记的都进这台机器人的全局本，
// 不用传 global，也不分群。
func TestDianaNotebookToolFollowsBotByDefault(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	group := notebookTestEvent("10005", "记一下")
	group.ProfileID = "qq"
	private := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10006", MessageID: "m2", ProfileID: "qq"}

	result, err := runNotebookTool(t, runtime, group, false, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "放鸽子",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Entry == nil || result.Entry.ScopeKey != NotebookScopeBotPrefix+"qq" {
		t.Fatalf("group write scope = %+v", result)
	}
	result, err = runNotebookTool(t, runtime, private, false, map[string]any{
		"operation": "get", "term": "鸽",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Entry == nil || result.Entry.Meaning != "放鸽子" {
		t.Fatalf("private chat must read the same notebook: %+v", result)
	}
}

// 关掉「跟随机器人」、按会话隔离时，global 才是主人特权。
func TestDianaNotebookToolRestrictsGlobalScope(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newIsolatedNotebookRuntime(t, store)
	event := notebookTestEvent("10005", "记一下")

	if _, err := runNotebookTool(t, runtime, event, false, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "放鸽子", "global": true,
	}); err == nil {
		t.Fatal("普通成员不该写得进全局笔记本")
	}

	result, err := runNotebookTool(t, runtime, notebookTestEvent("10001", "记一下"), true, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "放鸽子", "global": "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Entry == nil || result.Entry.ScopeKey != NotebookScopeBotPrefix+"qq" {
		t.Fatalf("result = %+v", result)
	}
}

// 「有人说不对」不能直接覆盖：不是主人也不是当初记它的人，说法只能作为补充并存；
// 原记录者和主人才能改主释义。
func TestDianaNotebookToolMergesCorrectionsFromOthersAsSupplements(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	author := notebookTestEvent("10005", "记一下")
	author.SenderName = "小明"
	other := notebookTestEvent("10006", "不对")
	other.SenderName = "小红"
	other.GroupID = "30003"

	if _, err := runNotebookTool(t, runtime, author, false, map[string]any{
		"operation": "upsert", "term": "DXLS", "meaning": "带薪拉屎的缩写", "aliases": []any{"带薪拉屎"},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := runNotebookTool(t, runtime, other, false, map[string]any{
		"operation": "upsert", "term": "dxls", "meaning": "我们群里指开会摸鱼", "aliases": []any{"摸鱼"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "supplemented" || result.Entry == nil {
		t.Fatalf("result = %+v", result)
	}
	if !strings.HasPrefix(result.Entry.Meaning, "带薪拉屎的缩写 补充说法（小红，") || !strings.HasSuffix(result.Entry.Meaning, "）：我们群里指开会摸鱼") {
		t.Fatalf("meaning = %q", result.Entry.Meaning)
	}
	if len(result.Entry.Aliases) != 2 || !strings.Contains(result.Message, "小明") || !strings.Contains(result.Message, "没有覆盖") {
		t.Fatalf("supplement result = %+v", result)
	}

	// 同一个人再说一遍同样的话不重复记。
	again, err := runNotebookTool(t, runtime, other, false, map[string]any{
		"operation": "upsert", "term": "DXLS", "meaning": "我们群里指开会摸鱼",
	})
	if err != nil || again.Action != "unchanged" {
		t.Fatalf("repeat = %+v err=%v", again, err)
	}

	// 原记录者改，才是改主释义。
	settled, err := runNotebookTool(t, runtime, author, false, map[string]any{
		"operation": "upsert", "term": "DXLS", "meaning": "带薪拉屎，也有群用来指开会摸鱼", "note": "采纳小红的说法",
	})
	if err != nil || settled.Action != "updated" || settled.Entry.Meaning != "带薪拉屎，也有群用来指开会摸鱼" {
		t.Fatalf("author revision = %+v err=%v", settled, err)
	}
	// 主人也可以直接改。
	owner, err := runNotebookTool(t, runtime, notebookTestEvent("10001", "改一下"), true, map[string]any{
		"operation": "upsert", "term": "DXLS", "meaning": "主人拍板的释义",
	})
	if err != nil || owner.Action != "updated" || owner.Entry.Meaning != "主人拍板的释义" {
		t.Fatalf("owner revision = %+v err=%v", owner, err)
	}
}

// 补充说法有条数和总长上限：主释义永远保留，超限先丢最老的补充。
func TestMergeNotebookSupplementKeepsPrimaryAndCapsSupplements(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.Local)
	meaning := "主释义"
	for index := 0; index < notebookMaxSupplements+2; index++ {
		meaning = mergeNotebookSupplement(meaning, "群友"+itoa(index), "说法"+itoa(index), now)
	}
	primary, supplements := splitNotebookMeaning(meaning)
	if primary != "主释义" || len(supplements) != notebookMaxSupplements || supplements[0].Text != "说法2" || supplements[2].Editor != "群友4" {
		t.Fatalf("merged = %q", meaning)
	}
	long := mergeNotebookSupplement("主释义", "甲", strings.Repeat("长", NotebookContentMaxRunes), now)
	long = mergeNotebookSupplement(long, "乙", "短说法", now)
	primary, supplements = splitNotebookMeaning(long)
	if primary != "主释义" || len(supplements) != 1 || supplements[0].Editor != "乙" || len([]rune(long)) > NotebookContentMaxRunes {
		t.Fatalf("long merge = %q", long)
	}
	if mergeNotebookSupplement("主释义", "甲", "主释义", now) != "主释义" {
		t.Fatal("restating the primary meaning must be a no-op")
	}
}

// 拿不到机器人身份的写入必须报错，不能悄悄落进升级前那本共用的 global。
func TestDianaNotebookToolRejectsWriteWithoutBotIdentity(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	event := notebookTestEvent("10005", "记一下")
	event.ProfileID = ""
	if _, err := runNotebookTool(t, runtime, event, true, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "放鸽子",
	}); err == nil || !strings.Contains(err.Error(), "机器人身份") {
		t.Fatalf("profileless write should fail, got %v", err)
	}
	if _, found, _ := store.NotebookEntryDetail(context.Background(), NotebookScopeGlobal, "鸽"); found {
		t.Fatal("nothing may be written into the legacy global notebook")
	}
}

// 笔记本是共用的：谁都能抹掉别人立的规矩就没法用了。
func TestDianaNotebookToolProtectsOtherPeoplesEntries(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	author := notebookTestEvent("10005", "记一下")
	stranger := notebookTestEvent("10006", "删掉")

	if _, err := runNotebookTool(t, runtime, author, false, map[string]any{
		"operation": "upsert", "term": "老梗", "meaning": "旧释义",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runNotebookTool(t, runtime, stranger, false, map[string]any{
		"operation": "delete", "term": "老梗",
	}); err == nil {
		t.Fatal("别人记下的条目不该被随手作废")
	}

	deleted, err := runNotebookTool(t, runtime, author, false, map[string]any{
		"operation": "delete", "term": "老梗", "note": "过时了",
	})
	if err != nil {
		t.Fatal(err)
	}
	if deleted.Action != "deleted" {
		t.Fatalf("deleted = %+v", deleted)
	}
	// 作废之后不再自动命中。
	if block := runtime.notebookContext(context.Background(), notebookTestEvent("10005", "还有人说老梗吗"), "还有人说老梗吗"); block != "" {
		t.Fatalf("作废的条目仍在命中: %q", block)
	}
	// 主人删得动别人的条目，删错了也恢复得回来。
	restored, err := runNotebookTool(t, runtime, notebookTestEvent("10001", "恢复"), true, map[string]any{
		"operation": "restore", "term": "老梗",
	})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Action != "restored" || restored.Entry.Status != NotebookStatusActive {
		t.Fatalf("restored = %+v", restored)
	}
}

// 本群释义优先于全局：全局笔记本是兜底，不是覆盖。
func TestNotebookContextPrefersSessionScope(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	ctx := context.Background()
	for _, request := range []NotebookUpsertRequest{
		{ScopeKey: NotebookScopeGlobal, Term: "鸽", Meaning: "放人鸽子", Now: time.Now()},
		{ScopeKey: "group:20002", Term: "鸽", Meaning: "本群指某位群友的头像", Now: time.Now()},
	} {
		if _, _, err := store.UpsertNotebookEntry(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	block := runtime.notebookContext(ctx, notebookTestEvent("10005", "他又鸽了"), "他又鸽了")
	local := strings.Index(block, "本群指某位群友的头像")
	global := strings.Index(block, "放人鸽子")
	if local < 0 || global < 0 || local > global {
		t.Fatalf("本群释义应排在全局之前: %q", block)
	}
}

// 笔记本的用法写在工具自己的描述和参数说明里，目录写全文（replyFeaturedTools），
// 模型不加载也看得到「不等吩咐就记」。
func TestNotebookUsageLivesInToolDefinition(t *testing.T) {
	runtime := newNotebookRuntime(t, newMemoryNotebookStore())
	tool := newDianaNotebookTool(runtime, notebookTestEvent("10001", ""), RelationshipPolicy{Owner: true})
	if !slicesContains(replyFeaturedTools, dianaNotesFamilyName) {
		t.Fatal("notes 族不在 replyFeaturedTools 里，目录只截一行，模型看不到什么时候该记")
	}
	// 要说清「一直维护」，只会查不会改的笔记本等于没有。
	contract := tool.Description()
	if schema, err := json.Marshal(tool.InputSchema()); err == nil {
		contract += string(schema)
	}
	for _, want := range []string{"不等吩咐就 upsert", "【笔记本命中】", "delete", "restore"} {
		if !strings.Contains(contract, want) {
			t.Fatalf("笔记本定义没有交代 %s：%s", want, contract)
		}
	}
	prompt := runtime.systemPromptWithRelationshipAndAgentTools(
		MessageEvent{Kind: EventKindGroup, GroupID: "20002", UserID: "10001"},
		nil, false, RelationshipPolicy{Owner: true}, true, agent.NewToolRegistry(tool),
	)
	if strings.Contains(prompt, "notebook 是你自己维护的笔记本") {
		t.Fatal("系统提示词里不该再另写一段笔记本用法")
	}
}

// 关掉「跟随机器人」后按会话隔离：一个群记下的梗只写进这个群的作用域，别的群查不到。
func TestNotebookScopeKeyForWriteIsolatesBySessionWhenDisabled(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.NotebookSharedScopeEnabled = boolPointer(false)
	cfg = cfg.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001", ContextNamespace: "profile-a"}

	if got, err := notebookScopeKeyForWrite(event, cfg, false, false); err != nil || got != "profile-a:group:123" {
		t.Fatalf("default write scope = %q err=%v", got, err)
	}
	// global 是主人特权：普通成员即使传 global 也只能写本群。
	if got, err := notebookScopeKeyForWrite(event, cfg, true, false); err != nil || got != "profile-a:group:123" {
		t.Fatalf("non-owner global write scope = %q err=%v", got, err)
	}
	event.ProfileID = "qq"
	if got, err := notebookScopeKeyForWrite(event, cfg, true, true); err != nil || got != NotebookScopeBotPrefix+"qq" {
		t.Fatalf("owner global write scope = %q err=%v", got, err)
	}
}

// 默认笔记本跟随机器人：群聊、私聊的条目都写进全局，不按会话分家。
func TestNotebookScopeKeyForWriteSharedAcrossGroups(t *testing.T) {
	cfg := DefaultBotConfig().WithDefaults()
	if !boolValue(cfg.NotebookSharedScopeEnabled, false) {
		t.Fatal("notebook must follow the bot by default")
	}

	for _, event := range []MessageEvent{
		{Kind: EventKindGroup, GroupID: "123", UserID: "10001", ContextNamespace: "profile-a", ProfileID: "qq"},
		{Kind: EventKindGroup, GroupID: "456", UserID: "20002", ProfileID: "qq"},
		{Kind: EventKindPrivate, UserID: "30003", ProfileID: "qq"},
	} {
		if got, err := notebookScopeKeyForWrite(event, cfg, false, false); err != nil || got != NotebookScopeBotPrefix+"qq" {
			t.Fatalf("shared write scope for %#v = %q err=%v", event, got, err)
		}
	}
	// 拿不到机器人身份就报错，不落进升级前那本共用的 global。
	if _, err := notebookScopeKeyForWrite(MessageEvent{Kind: EventKindGroup, GroupID: "456", UserID: "20002"}, cfg, false, false); err == nil {
		t.Fatal("profileless shared write must fail")
	}
}

// 读取顺序始终是「当前会话优先、global 兜底」：打开开关之前各群记下的条目
// 不该凭空消失，仍要在自己群里压过全局那条。
func TestNotebookScopeKeysPreferSessionThenGlobal(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", ContextNamespace: "profile-a"}
	if got := notebookScopeKeys(event); len(got) != 2 || got[0] != "profile-a:group:123" || got[1] != NotebookScopeGlobal {
		t.Fatalf("scope keys = %#v", got)
	}
	if got := notebookScopeKeys(MessageEvent{}); len(got) != 1 || got[0] != NotebookScopeGlobal {
		t.Fatalf("empty session scope keys = %#v", got)
	}
}

// 每台机器人各有一本全局笔记本：同一个梗在两台那里可以有不同的记法，写入不该串台。
func TestNotebookGlobalScopeIsPerBot(t *testing.T) {
	cfg := DefaultBotConfig().WithDefaults()
	qq := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001", ProfileID: "qq"}
	tg := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "10001", ProfileID: "tg"}

	qqScope, _ := notebookScopeKeyForWrite(qq, cfg, true, true)
	tgScope, _ := notebookScopeKeyForWrite(tg, cfg, true, true)
	if qqScope != NotebookScopeBotPrefix+"qq" || tgScope != NotebookScopeBotPrefix+"tg" {
		t.Fatalf("owner global write scopes = %q / %q", qqScope, tgScope)
	}
	// 拿不到机器人身份时报错，不能写进升级前那本所有机器人共用的笔记本。
	if _, err := notebookScopeKeyForWrite(MessageEvent{Kind: EventKindGroup, GroupID: "123"}, cfg, true, true); err == nil {
		t.Fatal("profileless owner global write must fail")
	}
}

// 查词顺序：本会话 → 这台机器人的全局本 → 升级前那本共用的（迁移后通常已空）。
func TestNotebookScopeKeysFallBackThroughBotThenLegacyGlobal(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", ProfileID: "qq", ContextNamespace: "qq"}
	got := notebookScopeKeys(event)
	want := []string{"qq:group:123", NotebookScopeBotPrefix + "qq", NotebookScopeGlobal}
	if len(got) != len(want) {
		t.Fatalf("scope keys = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scope keys = %#v, want %#v", got, want)
		}
	}
	// 没开平台隔离时会话键没有前缀，两台机器人共用群作用域，但全局本各是各的。
	shared := notebookScopeKeys(MessageEvent{Kind: EventKindGroup, GroupID: "123", ProfileID: "tg"})
	if len(shared) != 3 || shared[0] != "group:123" || shared[1] != NotebookScopeBotPrefix+"tg" {
		t.Fatalf("shared session scope keys = %#v", shared)
	}
}

// 既没有群号也没有账号的事件不能拼出 "private:" 这种只有前缀的作用域：那不是
// 一个会话，而是所有匿名事件共用的桶，当成作用域用会把互不相干的上下文串到一起。
func TestNotebookScopeRejectsIdentitylessSession(t *testing.T) {
	empty := MessageEvent{}
	if got := notebookSessionScope(empty); got != "" {
		t.Fatalf("identityless session scope = %q, want empty", got)
	}
	if got := notebookScopeKeys(empty); len(got) != 1 || got[0] != NotebookScopeGlobal {
		t.Fatalf("scope keys = %#v, want global only", got)
	}
	cfg := DefaultBotConfig().WithDefaults()
	// 没有身份的事件既没有会话也没有机器人，写入必须报错。
	if _, err := notebookScopeKeyForWrite(empty, cfg, false, false); err == nil {
		t.Fatal("identityless write must fail instead of landing in the legacy global notebook")
	}
	// 带命名空间但仍然没有身份，同样不能算一个会话。
	if got := notebookSessionScope(MessageEvent{ContextNamespace: "profile-a"}); got != "" {
		t.Fatalf("namespaced identityless scope = %q, want empty", got)
	}
}

// 类型是后加的，老数据和写错的值都必须落到条目上——为此拒绝一条本来能用的笔记不值得。
func TestNormalizeNotebookKindFallsBackToTerm(t *testing.T) {
	for _, raw := range []string{"", "   ", "TERM", "term", "unknown", "梗"} {
		got := NormalizeNotebookKind(raw)
		if !got.Valid() {
			t.Fatalf("NormalizeNotebookKind(%q) = %q, want a valid kind", raw, got)
		}
	}
	if got := NormalizeNotebookKind("FACT"); got != NotebookKindFact {
		t.Fatalf("NormalizeNotebookKind(\"FACT\") = %q, want case-insensitive matching", got)
	}
	if got := NormalizeNotebookKind("unknown"); got != NotebookKindTerm {
		t.Fatalf("NormalizeNotebookKind(\"unknown\") = %q, want the term fallback", got)
	}
}

// 条目收的是词，其余类型的标题是一句概括，两者的长度上限不能是同一个。
func TestNotebookKindTitleLimits(t *testing.T) {
	if NotebookKindTerm.TitleLimit() != NotebookTermTitleMaxRunes {
		t.Fatalf("term title limit = %d", NotebookKindTerm.TitleLimit())
	}
	for _, kind := range []NotebookKind{NotebookKindFact, NotebookKindTodo, NotebookKindPerson} {
		if kind.TitleLimit() <= NotebookTermTitleMaxRunes {
			t.Fatalf("%s title limit = %d, want room for a whole sentence", kind, kind.TitleLimit())
		}
	}
	// 「群规：十点后不刷屏」这类标题必须放得下，不然一升级就被截断。
	title := "群规：晚上十点之后不要在群里连续刷屏，有事私聊管理员"
	if got := TruncateNotebookText(title, NotebookKindFact.TitleLimit()); got != title {
		t.Fatalf("a realistic fact title was truncated: %q", got)
	}
}

// 每种类型都要有中文名，界面和提示词共用这一份。
func TestNotebookKindLabelsCoverEveryKind(t *testing.T) {
	for _, kind := range NotebookKinds() {
		if label := kind.Label(); label == "" || label == string(kind) {
			t.Fatalf("kind %q has no Chinese label", kind)
		}
	}
	// 未知类型显示原值而不是空串：宁可显示一个陌生的类型名，也不该显示一个没有类型的条目。
	if got := NotebookKind("mystery").Label(); got != "mystery" {
		t.Fatalf("unknown kind label = %q", got)
	}
}

// 注进提示词的那一行要标出类型：同一句话作为事实、待办、条目，含义完全不同。
func TestFormatNotebookLineMarksNonTermKinds(t *testing.T) {
	fact := NotebookEntry{Kind: NotebookKindFact, Term: "群规：十点后不刷屏", Meaning: "管理员定的", Aliases: []string{"刷屏"}}
	line := formatNotebookLine(fact)
	if !strings.HasPrefix(line, "[事实] ") {
		t.Fatalf("line = %q, want the kind marked", line)
	}
	// 非条目的触发词是检索钩子，不是别名。写成「又作」会让模型以为它们是同义词。
	if strings.Contains(line, "又作") {
		t.Fatalf("line = %q, keywords must not be presented as aliases", line)
	}

	term := NotebookEntry{Kind: NotebookKindTerm, Term: "带薪拉屎", Meaning: "上班摸鱼", Aliases: []string{"DXLS"}}
	termLine := formatNotebookLine(term)
	if strings.HasPrefix(termLine, "[") {
		t.Fatalf("term line = %q, a term needs no kind marker", termLine)
	}
	if !strings.Contains(termLine, "又作 DXLS") {
		t.Fatalf("term line = %q, want the alias kept", termLine)
	}

	// 没有类型的老数据按条目渲染，不该多出一个空标记。
	legacy := NotebookEntry{Term: "旧条目", Meaning: "升级前记的"}
	if line := formatNotebookLine(legacy); strings.HasPrefix(line, "[") {
		t.Fatalf("legacy line = %q", line)
	}
}

// seedNotebookEntries 直接往替身里放 count 条，created_at 每两条共用一个时刻，
// 逼游标靠 id 区分同一时刻的条目。
func seedNotebookEntries(store *memoryNotebookStore, event MessageEvent, count int, meaning string) {
	scope := notebookScopeKeys(event)[0]
	base := time.Unix(1_788_300_000, 0)
	for index := range count {
		store.nextID++
		term := "梗" + itoa(index)
		store.entries[notebookStoreKey(scope, term)] = NotebookEntry{
			ID: fmt.Sprintf("notebook-%03d", store.nextID), ScopeKey: scope, Kind: NotebookKindTerm,
			Term: term, Meaning: meaning, Status: NotebookStatusActive, Version: 1,
			CreatedAt: base.Add(time.Duration(index/2) * time.Second),
		}
	}
}

func runNotebookList(t *testing.T, ctx context.Context, runtime *Runtime, event MessageEvent, input map[string]any) notebookListResult {
	t.Helper()
	raw, err := newDianaNotebookTool(runtime, event, RelationshipPolicy{Owner: true}).Run(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if limit := agent.ToolOutputBudget(ctx); limit > 0 && len([]rune(raw)) > limit {
		t.Fatalf("结果 %d 字超过单次上限 %d", len([]rune(raw)), limit)
	}
	var result notebookListResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return result
}

// list 按 (created_at, id) 新到旧、用游标续读：翻页之间命中次数被后台加一（原来按
// usage_count 排，名次一变就跳条或重复），后面的页照样不跳不重。
func TestNotebookListCursorStableWhenUsageChanges(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	event := notebookTestEvent("10001", "")
	const total = 30
	seedNotebookEntries(store, event, total, "一个梗")
	ctx := context.Background()
	first := runNotebookList(t, ctx, runtime, event, map[string]any{"operation": "list", "limit": 10})
	if len(first.Items) != 10 || !first.HasMore || first.RemainingCount != total-10 || first.NextCursor == "" {
		t.Fatalf("first page = items %d %+v", len(first.Items), first.toolCursorPage)
	}
	if first.Items[0].Term != "梗29" {
		t.Fatalf("应按新到旧排，第一条是 %s", first.Items[0].Term)
	}
	seen := map[string]bool{}
	for _, entry := range first.Items {
		seen[entry.ID] = true
	}
	// 后面还没读到的条目被大量命中：按命中次数排的话它们会挤到前面、被游标跳过。
	var hot []string
	for _, entry := range store.entries {
		if !seen[entry.ID] {
			hot = append(hot, entry.ID)
		}
	}
	for range 5 {
		_ = store.TouchNotebookEntries(ctx, hot[:len(hot)/2], time.Now())
	}
	cursor := first.NextCursor
	for page := 0; cursor != ""; page++ {
		if page > total {
			t.Fatal("分页没有前进")
		}
		rest := runNotebookList(t, ctx, runtime, event, map[string]any{"operation": "list", "limit": 7, "cursor": cursor})
		for _, entry := range rest.Items {
			if seen[entry.ID] {
				t.Fatalf("重复给了 %s", entry.Term)
			}
			seen[entry.ID] = true
		}
		cursor = rest.NextCursor
	}
	if len(seen) != total {
		t.Fatalf("翻完只看到 %d 条，应为 %d", len(seen), total)
	}
}

// 单次上限装不下时按整条切页：每页都在上限内，正文不截短，续读拿齐全部。
func TestNotebookListSplitsByOutputBudget(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	event := notebookTestEvent("10001", "")
	const total = 12
	meaning := strings.Repeat("释义", 150)
	seedNotebookEntries(store, event, total, meaning)
	ctx := agent.WithToolOutputBudget(context.Background(), 2500)
	seen := map[string]bool{}
	input := map[string]any{"operation": "list", "limit": 1000}
	for page := 0; ; page++ {
		if page > total {
			t.Fatal("分页没有前进")
		}
		result := runNotebookList(t, ctx, runtime, event, input)
		if len(result.Items) == 0 {
			t.Fatal("一页一条都没给")
		}
		for _, entry := range result.Items {
			if entry.Meaning != meaning {
				t.Fatalf("正文被截短：%d 字", len([]rune(entry.Meaning)))
			}
			seen[entry.ID] = true
		}
		if !result.HasMore {
			break
		}
		if page == 0 && (len(result.Items) >= total || !strings.Contains(result.PageNote, "单次结果上限")) {
			t.Fatalf("第一页应按上限切开：%d 条 note=%q", len(result.Items), result.PageNote)
		}
		input = map[string]any{"operation": "list", "limit": 1000, "cursor": result.NextCursor}
	}
	if len(seen) != total {
		t.Fatalf("只拿到 %d 条，应为 %d", len(seen), total)
	}
}

// 没记作者的条目（控制台以前的写入、作者列出现前的老条目）只有主人能定稿：以前空作者
// 被当成「谁都能改」，群友一句话就能覆盖或作废主人在控制台立的条目。
func TestDianaNotebookToolAuthorlessEntriesNeedOwner(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newNotebookRuntime(t, store)
	member := notebookTestEvent("10005", "改一下")
	scope := notebookGlobalScope(member.ProfileID)
	if _, _, err := store.UpsertNotebookEntry(context.Background(), NotebookUpsertRequest{
		ScopeKey: scope, Term: "群规", Meaning: "主人立的规矩", EditorName: "控制台", Now: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	supplemented, err := runNotebookTool(t, runtime, member, false, map[string]any{
		"operation": "upsert", "term": "群规", "meaning": "随便发",
	})
	if err != nil {
		t.Fatal(err)
	}
	if supplemented.Action != "supplemented" || supplemented.Entry == nil || !strings.HasPrefix(supplemented.Entry.Meaning, "主人立的规矩") {
		t.Fatalf("群友改无作者条目应只记补充说法: %+v", supplemented)
	}
	if _, err := runNotebookTool(t, runtime, member, false, map[string]any{"operation": "delete", "term": "群规"}); err == nil {
		t.Fatal("群友不该作废无作者条目")
	}

	updated, err := runNotebookTool(t, runtime, notebookTestEvent("10001", "改一下"), true, map[string]any{
		"operation": "upsert", "term": "群规", "meaning": "主人的新规矩",
	})
	if err != nil || updated.Action != "updated" || updated.Entry.Meaning != "主人的新规矩" {
		t.Fatalf("主人应能改无作者条目: %+v err=%v", updated, err)
	}
}

// 按会话分本时，按机器人存的全局本（bot:<profile>）归主人管：以前只认升级前的
// global 键，真正在用的全局本群友照样能改、能作废。
func TestDianaNotebookToolIsolatedBotGlobalEntriesNeedOwner(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := newIsolatedNotebookRuntime(t, store)
	if _, err := runNotebookTool(t, runtime, notebookTestEvent("10001", "记一下"), true, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "放鸽子", "global": true,
	}); err != nil {
		t.Fatal(err)
	}
	member := notebookTestEvent("10005", "改一下")
	if _, err := runNotebookTool(t, runtime, member, false, map[string]any{
		"operation": "upsert", "term": "鸽", "meaning": "鸽子肉",
	}); err == nil || !strings.Contains(err.Error(), "只有主人能改") {
		t.Fatalf("群友补充全局条目 err = %v", err)
	}
	if _, err := runNotebookTool(t, runtime, member, false, map[string]any{"operation": "delete", "term": "鸽"}); err == nil {
		t.Fatal("群友不该作废全局条目")
	}
	entry, found, _ := store.NotebookEntryDetail(context.Background(), NotebookScopeBotPrefix+"qq", "鸽")
	if !found || entry.Meaning != "放鸽子" {
		t.Fatalf("全局条目被改动: %+v found=%v", entry, found)
	}
}

// 12-15 生产：黑话学习把唤醒词「嘉然」当圈内梗入库，常驻索引和笔记命中都把它解释成
// 第三方虚拟偶像，模型把「嘉然来个图」读成画嘉然。指向机器人自己的词条先说可能是在叫它。
func TestNotebookRendersBotOwnNamesAsCallingIt(t *testing.T) {
	store := newMemoryNotebookStore()
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000", GroupTriggers: []string{"嘉然", "然然", "Diana"}}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetNotebookStore(store)
	for _, req := range []NotebookUpsertRequest{
		{ScopeKey: "group:20002", Term: "嘉然", Meaning: "虚拟偶像嘉然（A-SOUL成员）的名字，常被当作网络梗直接称呼。"},
		{ScopeKey: "group:20002", Term: "然宝", Aliases: []string{"然然"}, Meaning: "嘉然的昵称。"},
		{ScopeKey: "group:20002", Term: "米8", Meaning: "小米 8，2018 年的刘海屏手机。"},
	} {
		req.Now = time.Now()
		if _, _, err := store.UpsertNotebookEntry(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}

	text := "嘉然 然然 米8 来个图"
	event := notebookTestEvent("10005", text)
	block := runtime.notebookContext(context.Background(), event, text)
	if !strings.Contains(block, "米8") {
		t.Fatalf("ordinary term lost: %q", block)
	}
	for _, got := range []string{block, runtime.memoryEntityIndexContext(context.Background(), event)} {
		if !strings.Contains(got, "米8") {
			t.Fatalf("ordinary term lost: %q", got)
		}
		for _, line := range []string{
			"- 嘉然：" + selfNameMeaning + "；也可能指：虚拟偶像嘉然",
			"- 然宝：" + selfNameMeaning + "；也可能指：嘉然的昵称",
		} {
			if !strings.Contains(got, line) {
				t.Fatalf("missing %q in %q", line, got)
			}
		}
	}
}
