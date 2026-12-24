// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type semanticFakeStore struct {
	keyword     []MessageEvent
	semantic    []MessageEvent
	vectorCalls int
	vectorQuery MessageHistoryVectorQuery
	saved       []string
}

type semanticRevisionStore struct {
	mu         sync.Mutex
	vectors    map[string][]float32
	operations []string
	deletedIn  []string
}

func newSemanticRevisionStore() *semanticRevisionStore {
	return &semanticRevisionStore{vectors: map[string][]float32{}}
}

func (s *semanticRevisionStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *semanticRevisionStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *semanticRevisionStore) SaveMessageEventVector(_ context.Context, _ string, messageID string, _ string, vector []float32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vectors[messageID] = append([]float32(nil), vector...)
	s.operations = append(s.operations, "save:"+messageID)
	return nil
}

func (s *semanticRevisionStore) DeleteMessageEventVector(_ context.Context, session string, messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.vectors, messageID)
	s.operations = append(s.operations, "delete:"+messageID)
	s.deletedIn = append(s.deletedIn, session)
	return nil
}

func (s *semanticRevisionStore) lastDeleteSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.deletedIn) == 0 {
		return ""
	}
	return s.deletedIn[len(s.deletedIn)-1]
}

func (s *semanticRevisionStore) SearchMessageEventsByVector(context.Context, MessageHistoryVectorQuery) ([]MessageEvent, error) {
	return nil, nil
}

func (s *semanticRevisionStore) vector(messageID string) ([]float32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vector, ok := s.vectors[messageID]
	return append([]float32(nil), vector...), ok
}

func (s *semanticRevisionStore) operationCount(operation string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, current := range s.operations {
		if current == operation {
			count++
		}
	}
	return count
}

func (s *semanticRevisionStore) operationsFor(messageID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	suffix := ":" + messageID
	operations := make([]string, 0, 2)
	for _, operation := range s.operations {
		if strings.HasSuffix(operation, suffix) {
			operations = append(operations, operation)
		}
	}
	return operations
}

func (s *semanticFakeStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *semanticFakeStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *semanticFakeStore) SearchMessageEvents(_ context.Context, _ MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	return append([]MessageEvent(nil), s.keyword...), len(s.keyword), nil
}

func (s *semanticFakeStore) SaveMessageEventVector(_ context.Context, _ string, messageID string, _ string, _ []float32) error {
	s.saved = append(s.saved, messageID)
	return nil
}

func (s *semanticFakeStore) SearchMessageEventsByVector(_ context.Context, query MessageHistoryVectorQuery) ([]MessageEvent, error) {
	s.vectorCalls++
	s.vectorQuery = query
	return append([]MessageEvent(nil), s.semantic...), nil
}

func semanticTestEvent(at int64, messageID, text string) MessageEvent {
	return MessageEvent{
		Kind: EventKindGroup, Platform: "onebot", GroupID: "g1", UserID: "u1", SenderName: "甲",
		MessageID: messageID, RawMessage: text,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
		Time:     at,
	}
}

func newSemanticRuntime(t *testing.T, enabled bool, store MessageHistoryStore, embeds *int) *Runtime {
	t.Helper()
	profiles := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "chat", Name: "chat", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-x", APIKey: "k"}},
			{ID: "embed", Name: "embed", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}},
		},
	}}
	runtime := NewRuntime(BotConfig{SemanticSearchEnabled: boolPointer(enabled)}, nilChannel{}, NewPluginManager(), profiles, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	runtime.embedTexts = func(_ context.Context, cfg llm.ProviderConfig, texts []string) ([][]float32, error) {
		if embeds != nil {
			*embeds += len(texts)
		}
		if cfg.Model != "embed-v1" {
			t.Fatalf("embedding 应当用 embedding 分组的配置档,实际 %q", cfg.Model)
		}
		vectors := make([][]float32, len(texts))
		for index := range vectors {
			vectors[index] = []float32{1, 0}
		}
		return vectors, nil
	}
	return runtime
}

// 开着语义检索时,历史检索的结果是词面与语义两路融合;语义那路必须带着
// embedding 模型名和会话范围去查。
func TestHistorySearchMergesSemanticResults(t *testing.T) {
	store := &semanticFakeStore{
		keyword:  []MessageEvent{semanticTestEvent(30, "kw", "字面命中")},
		semantic: []MessageEvent{semanticTestEvent(20, "sem", "语义命中"), semanticTestEvent(30, "kw", "字面命中")},
	}
	embeds := 0
	runtime := newSemanticRuntime(t, true, store, &embeds)
	event := semanticTestEvent(100, "trigger", "有什么吃的推荐")

	tool := &dianaChatHistoryTool{runtime: runtime, event: event}
	result, err := tool.search(context.Background(), map[string]any{"query": "有什么吃的推荐", "order": "relevance"})
	if err != nil {
		t.Fatal(err)
	}
	if embeds != 1 {
		t.Fatalf("查询应向量化一次,实际 %d", embeds)
	}
	if store.vectorCalls != 1 || store.vectorQuery.Model != "embed-v1" {
		t.Fatalf("向量检索没有按 embedding 模型执行:%+v", store.vectorQuery)
	}
	joined := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		joined = append(joined, item.Text)
	}
	all := strings.Join(joined, "|")
	if !strings.Contains(all, "字面命中") || !strings.Contains(all, "语义命中") {
		t.Fatalf("两路结果应当融合,实际:%s", all)
	}
	// 两路都命中的消息只出现一次。
	if strings.Count(all, "字面命中") != 1 {
		t.Fatalf("去重失败:%s", all)
	}
}

// 向量检索不认发言人条件：查 u1 说过什么时，不能把 u2 的话一起带回来。
func TestHistorySearchSemanticRespectsSender(t *testing.T) {
	other := semanticTestEvent(30, "other", "另一人的发言")
	other.UserID = "u2"
	store := &semanticFakeStore{semantic: []MessageEvent{other, semanticTestEvent(20, "own", "本人的发言")}}
	embeds := 0
	rt := newSemanticRuntime(t, true, store, &embeds)
	tool := newDianaChatHistoryTool(rt, semanticTestEvent(100, "trigger", "之前聊过什么"))
	result, err := tool.search(context.Background(), map[string]any{"query": "聊过什么", "order": "relevance", "sender_user_id": "u1"})
	if err != nil || result.Total != 1 || len(result.Items) != 1 || result.Items[0].MessageID != "own" {
		t.Fatalf("wrong semantic matches: %+v, err=%v", result, err)
	}
}

// 开关关着时不许发起任何 embedding 调用。
func TestHistorySearchSkipsSemanticWhenDisabled(t *testing.T) {
	store := &semanticFakeStore{keyword: []MessageEvent{semanticTestEvent(30, "kw", "字面命中")}}
	embeds := 0
	runtime := newSemanticRuntime(t, false, store, &embeds)
	event := semanticTestEvent(100, "trigger", "随便问问")

	tool := &dianaChatHistoryTool{runtime: runtime, event: event}
	if _, err := tool.search(context.Background(), map[string]any{"query": "随便问问"}); err != nil {
		t.Fatal(err)
	}
	if embeds != 0 || store.vectorCalls != 0 {
		t.Fatalf("未启用时不该有语义调用:embeds=%d vector=%d", embeds, store.vectorCalls)
	}
}

func TestSemanticIndexerDistinguishesFirstSeenAndKnownEdits(t *testing.T) {
	store := newSemanticRevisionStore()
	embedCalls := 0
	runtime := newSemanticRuntime(t, true, store, &embedCalls)
	// Keep enqueue deterministic: this test drains and flushes the queue itself.
	runtime.semanticIndexQueue = make(chan semanticIndexItem, 2)
	runtime.semanticIndexOnce.Do(func() {})

	firstSeen := semanticTestEvent(10, "edited-first-seen", "第一次看到的就是编辑后正文")
	firstSeen.Platform = PlatformTelegram
	firstSeen.Edited = true
	firstSeen.EditTime = 20
	firstSeen.TelegramUpdateID = 100
	runtime.enqueueSemanticIndex(firstSeen)
	firstItem := <-runtime.semanticIndexQueue
	if firstItem.invalidate || firstItem.text == "" {
		t.Fatalf("first-seen edit queued as tombstone: %+v", firstItem)
	}
	runtime.flushSemanticIndexBatch([]semanticIndexItem{firstItem})
	if embedCalls != 1 {
		t.Fatalf("first-seen edit embedding calls=%d, want 1", embedCalls)
	}
	if _, ok := store.vector(firstSeen.MessageID); !ok {
		t.Fatal("first-seen edit did not create a semantic vector")
	}

	known := firstSeen
	known.EditRefreshOnly = true
	known.EditTime = 21
	known.TelegramUpdateID = 101
	known.RawMessage = "已知消息的新编辑正文"
	known.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": known.RawMessage}}}
	runtime.enqueueSemanticIndex(known)
	knownItem := <-runtime.semanticIndexQueue
	if !knownItem.invalidate || knownItem.text != "" {
		t.Fatalf("known edit did not queue a pure tombstone: %+v", knownItem)
	}
	runtime.flushSemanticIndexBatch([]semanticIndexItem{knownItem})
	if embedCalls != 1 {
		t.Fatalf("known edit started another embedding: calls=%d", embedCalls)
	}
	if _, ok := store.vector(firstSeen.MessageID); ok {
		t.Fatal("known edit left the prior semantic vector in place")
	}
}

func TestSemanticIndexRetriesTransientEmbedFailure(t *testing.T) {
	origBackoffs := semanticIndexRetryBackoffs
	semanticIndexRetryBackoffs = []time.Duration{0, 0}
	t.Cleanup(func() { semanticIndexRetryBackoffs = origBackoffs })

	store := newSemanticRevisionStore()
	attempts := 0
	runtime := newSemanticRuntime(t, true, store, &attempts)
	runtime.embedTexts = func(_ context.Context, _ llm.ProviderConfig, texts []string) ([][]float32, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("Error 429, Message: Resource exhausted")
		}
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = []float32{1, 0}
		}
		return out, nil
	}
	runtime.flushSemanticIndexBatch([]semanticIndexItem{{
		session:   "bot:group:1",
		messageID: "m-retry",
		text:      "需要重试的语义消息",
		embedding: llm.ProviderConfig{Provider: llm.ProviderGemini, Model: "embed-v1"},
	}})
	if attempts != 2 {
		t.Fatalf("embed attempts = %d, want 2", attempts)
	}
	if _, ok := store.vector("m-retry"); !ok {
		t.Fatal("vector was not saved after transient retry succeeded")
	}
}

// RRF 融合:两路都靠前的排最前,单路独有的按各自排名跟上,重复只留一份。
func TestMergeSearchResultsRRF(t *testing.T) {
	both := semanticTestEvent(10, "both", "两路都有")
	kwOnly := semanticTestEvent(20, "kw", "只在词面")
	semOnly := semanticTestEvent(30, "sem", "只在语义")
	merged := mergeSearchResultsRRF(
		[]MessageEvent{both, kwOnly},
		[]MessageEvent{both, semOnly},
		10,
	)
	if len(merged) != 3 {
		t.Fatalf("应有 3 条,实际 %d", len(merged))
	}
	if merged[0].MessageID != "both" {
		t.Fatalf("两路都命中的应排最前,实际 %s", merged[0].MessageID)
	}
}

// 编辑的 tombstone 必须和普通向量写入共用同一个串行队列。这里让旧正文的
// embedding 卡在半路，再送入编辑；旧向量先落库也会被后续编辑删除。已知编辑
// 无论新正文长短都只更新词面索引，不新增模型调用，最终保持无向量。
func TestSemanticIndexerEditWinsAfterOlderEmbeddingFinishes(t *testing.T) {
	for _, test := range []struct {
		name       string
		editedText string
	}{
		{name: "long text leaves tombstone", editedText: "这是编辑后的新版本正文"},
		{name: "short text leaves tombstone", editedText: "短"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newSemanticRevisionStore()
			runtime := newSemanticRuntime(t, true, store, nil)
			runtime.semanticIndexQueue = make(chan semanticIndexItem, semanticIndexQueueSize)
			runtime.semanticIndexOnce.Do(func() {})
			indexerDone := make(chan struct{})
			go func() {
				runtime.runSemanticIndexer()
				close(indexerDone)
			}()
			t.Cleanup(func() {
				close(runtime.semanticIndexQueue)
				select {
				case <-indexerDone:
				case <-time.After(2 * time.Second):
					t.Error("语义索引协程没有退出")
				}
			})
			firstEmbedStarted := make(chan struct{})
			releaseFirstEmbed := make(chan struct{})
			var embedCalls atomic.Int32
			runtime.embedTexts = func(_ context.Context, _ llm.ProviderConfig, texts []string) ([][]float32, error) {
				if embedCalls.Add(1) == 1 {
					close(firstEmbedStarted)
					<-releaseFirstEmbed
				}
				vectors := make([][]float32, len(texts))
				for index, text := range texts {
					if strings.Contains(text, "编辑后的新版本") {
						vectors[index] = []float32{0, 1}
					} else {
						vectors[index] = []float32{1, 0}
					}
				}
				return vectors, nil
			}

			original := semanticTestEvent(10, "target", "这是编辑之前的旧版本正文")
			runtime.enqueueSemanticIndex(original)
			// 填满首批，让 embedding 立刻开始，避免测试依赖两秒定时器。
			for index := 1; index < semanticIndexBatchSize; index++ {
				runtime.enqueueSemanticIndex(semanticTestEvent(int64(10+index), "filler-"+strconv.Itoa(index), "用于填满语义索引批次的正文"))
			}
			select {
			case <-firstEmbedStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("旧正文 embedding 未开始")
			}

			edited := semanticTestEvent(10, "target", test.editedText)
			edited.Edited = true
			edited.EditRefreshOnly = true
			runtime.enqueueSemanticIndexForSession(edited, "legacy:group:g1")
			close(releaseFirstEmbed)

			waitForCondition(t, 4*time.Second, func() bool {
				if store.operationCount("delete:target") == 0 {
					return false
				}
				_, exists := store.vector("target")
				return !exists
			})
			if got := embedCalls.Load(); got != 1 {
				t.Fatalf("edit 新增了 embedding 调用：calls=%d", got)
			}
			if got := store.lastDeleteSession(); got != "legacy:group:g1" {
				t.Fatalf("tombstone session=%q, want durable legacy session", got)
			}
			if got := strings.Join(store.operationsFor("target"), ","); got != "save:target,delete:target" {
				t.Fatalf("旧向量与 tombstone 顺序错误：%s", got)
			}
		})
	}
}

func TestEmbeddingProviderConfigFollowsModelRole(t *testing.T) {
	profiles := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "embed", Name: "embed", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}},
			{ID: "other", Name: "other", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k2"}},
		},
	}}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), profiles, nil, nil, nil)

	// 没在模型分配里选：沿用 embedding 分组的第一个配置档。
	cfg, ok := runtime.embeddingProviderConfig(BotConfig{})
	if !ok || cfg.Model != "embed-v1" || cfg.APIKey != "k" {
		t.Fatalf("unbound embedding = %+v, %v; want first embedding profile", cfg, ok)
	}

	// 选了就用选中的提供商和模型。
	bound := BotConfig{ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {ProfileID: "other", Model: "embed-v2"}}}
	cfg, ok = runtime.embeddingProviderConfig(bound)
	if !ok || cfg.Model != "embed-v2" || cfg.APIKey != "k2" {
		t.Fatalf("bound embedding = %+v, %v; want profile other with embed-v2", cfg, ok)
	}

	// 选中的提供商被删了：如实当作没配，不悄悄换模型。
	missing := BotConfig{ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {ProfileID: "gone", Model: "embed-v2"}}}
	if cfg, ok := runtime.embeddingProviderConfig(missing); ok {
		t.Fatalf("missing profile resolved to %+v", cfg)
	}
}

// 向量嵌入整档关闭：不选模型也要留住关闭标记，不能读回来又成了「自动」；关闭后语义
// 检索开关照旧开着，但不再连向量模型，搜索退回只按关键词。
func TestEmbeddingRoleCanBeTurnedOff(t *testing.T) {
	roles := normalizeModelRoles(map[string]ModelRole{llm.GroupEmbedding: {Disabled: true}})
	if role, ok := roles[llm.GroupEmbedding]; !ok || !role.Disabled {
		t.Fatalf("disabled embedding role was dropped: %+v", roles)
	}
	profiles := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{
		{ID: "embed", Name: "embed", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}},
	}}}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), profiles, nil, nil, nil)
	enabled := true
	off := BotConfig{SemanticSearchEnabled: &enabled, ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {Disabled: true}}}
	if cfg, ok := runtime.embeddingProviderConfig(off); ok {
		t.Fatalf("turned-off embedding still resolved to %+v", cfg)
	}
	if runtime.semanticSearchActive(off) {
		t.Fatal("semantic search must fall back to keywords while embedding is off")
	}
	// 关闭时保留着选过的模型：照样不用它。
	kept := BotConfig{SemanticSearchEnabled: &enabled, ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {ProfileID: "embed", Model: "embed-v1", Disabled: true}}}
	if _, ok := runtime.embeddingProviderConfig(kept); ok {
		t.Fatal("a disabled embedding role with a model must stay off")
	}
}

type fakeLocalEmbedder struct {
	ready      atomic.Bool
	readyCalls atomic.Int32
	texts      []string
}

func (f *fakeLocalEmbedder) Ready() bool {
	f.readyCalls.Add(1)
	return f.ready.Load()
}

func (f *fakeLocalEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.texts = append(f.texts, texts...)
	vectors := make([][]float32, len(texts))
	for index := range vectors {
		vectors[index] = []float32{0, 1}
	}
	return vectors, nil
}

// 没配 embedding 时用内置模型；没就绪前当作没配，就绪后不走 HTTP 直接本地算。
// 配了 embedding 分组、或在模型分配里关掉/选了别的，都不该被内置模型顶替。
func TestEmbeddingProviderConfigFallsBackToBuiltinModel(t *testing.T) {
	enabled := true
	cfg := BotConfig{SemanticSearchEnabled: &enabled}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{}, nil, nil, nil)
	if _, ok := runtime.embeddingProviderConfig(cfg); ok {
		t.Fatal("without a local embedder nothing should resolve")
	}

	local := &fakeLocalEmbedder{}
	runtime.SetLocalEmbedder(local)
	if _, ok := runtime.embeddingProviderConfig(BotConfig{}); ok || local.readyCalls.Load() != 0 {
		t.Fatal("with semantic search off the built-in model must not be used or downloaded")
	}
	if runtime.semanticSearchActive(cfg) {
		t.Fatal("semantic search must wait for the built-in model to be ready")
	}
	if local.readyCalls.Load() == 0 {
		t.Fatal("asking for the embedding config should start preparing the built-in model")
	}
	local.ready.Store(true)
	resolved, ok := runtime.embeddingProviderConfig(cfg)
	if !ok || resolved.Provider != builtinEmbeddingProvider || resolved.Model != "builtin:bge-small-zh-v1.5" {
		t.Fatalf("builtin embedding = %+v, %v", resolved, ok)
	}
	vectors, err := runtime.embedTextsFunc()(context.Background(), resolved, []string{"凤爪味道不错"})
	if err != nil || len(vectors) != 1 || strings.Join(local.texts, ",") != "凤爪味道不错" {
		t.Fatalf("builtin embed = %v, %v, texts %v", vectors, err, local.texts)
	}

	off := BotConfig{SemanticSearchEnabled: &enabled, ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {Disabled: true}}}
	if _, ok := runtime.embeddingProviderConfig(off); ok {
		t.Fatal("turning the embedding role off must not fall back to the built-in model")
	}
	missing := BotConfig{SemanticSearchEnabled: &enabled, ModelRoles: map[string]ModelRole{llm.GroupEmbedding: {ProfileID: "gone", Model: "embed-v2"}}}
	if _, ok := runtime.embeddingProviderConfig(missing); ok {
		t.Fatal("a chosen but missing provider must not silently become the built-in model")
	}

	withProfile := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{
		{ID: "embed", Name: "embed", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}},
	}}}, nil, nil, nil)
	withProfile.SetLocalEmbedder(local)
	if resolved, ok := withProfile.embeddingProviderConfig(cfg); !ok || resolved.Model != "embed-v1" {
		t.Fatalf("embedding group should win over the built-in model, got %+v", resolved)
	}
}

func TestSemanticIndexBatchEmbedsPerModel(t *testing.T) {
	store := newSemanticRevisionStore()
	runtime := newSemanticRuntime(t, true, store, nil)
	var models []string
	runtime.embedTexts = func(_ context.Context, cfg llm.ProviderConfig, texts []string) ([][]float32, error) {
		models = append(models, cfg.Model)
		vectors := make([][]float32, len(texts))
		for index := range vectors {
			vectors[index] = []float32{1, 0}
		}
		return vectors, nil
	}
	first := semanticTestEvent(10, "m1", "第一条足够长的消息")
	second := semanticTestEvent(11, "m2", "第二条足够长的消息")
	for _, event := range []MessageEvent{first, second} {
		if err := store.AppendMessageEvent(context.Background(), sessionKey(event), event); err != nil {
			t.Fatal(err)
		}
	}
	v1 := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}
	v2 := llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v2", APIKey: "k"}
	runtime.flushSemanticIndexBatch([]semanticIndexItem{
		{session: sessionKey(first), messageID: "m1", text: "第一条足够长的消息", embedding: v1},
		{session: sessionKey(second), messageID: "m2", text: "第二条足够长的消息", embedding: v2},
	})
	if len(models) != 2 || models[0] != "embed-v1" || models[1] != "embed-v2" {
		t.Fatalf("embed calls = %v, want one per model", models)
	}
}

func TestSemanticWindowIndexingAndRecallExpansion(t *testing.T) {
	q1 := semanticTestEvent(1000, "q1", "深井烧鹅旁边那家吃凤爪的店叫什么来着")
	a1 := semanticTestEvent(1020, "a1", "绝味轩，他们家虎皮凤爪辣得过瘾")
	a1.SenderName, a1.UserID = "乙", "u2"
	far := semanticTestEvent(1020+semanticWindowMaxGapSeconds+60, "far", "下午去打球吗")
	far.SenderName, far.UserID = "丙", "u3"

	store := &semanticFakeStore{
		semantic: []MessageEvent{q1},
	}
	runtime := newSemanticRuntime(t, true, store, nil)
	runtime.semanticIndexQueue = make(chan semanticIndexItem, 8)
	runtime.semanticIndexOnce.Do(func() {})
	for _, ev := range []MessageEvent{q1, a1, far} {
		runtime.remember(ev)
	}
	indexed := semanticIndexText(context.Background(), runtime, a1)
	if !strings.Contains(indexed, "甲: 深井烧鹅旁边那家吃凤爪的店叫什么来着") || !strings.Contains(indexed, "乙: 绝味轩") {
		t.Fatalf("semanticIndexText missed preceding window context: %q", indexed)
	}
	farIndexed := semanticIndexText(context.Background(), runtime, far)
	if strings.Contains(farIndexed, "绝味轩") {
		t.Fatalf("semanticIndexText crossed 30-minute silence boundary: %q", farIndexed)
	}

	tool := &dianaChatHistoryTool{runtime: runtime, event: semanticTestEvent(5000, "now", "凤爪店推荐")}
	result, err := tool.search(context.Background(), map[string]any{"query": "凤爪店推荐", "order": "relevance"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range result.Items {
		ids = append(ids, item.MessageID)
	}
	if got := strings.Join(ids, ","); got != "q1,a1" {
		t.Fatalf("expanded semantic window ids = %q, want q1,a1 (excluding far message across silence gap)", got)
	}
}
