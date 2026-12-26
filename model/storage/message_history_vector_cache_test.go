// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// awaitVectorCacheLoad 运行 trigger（它应当触发一次后台装载），等装载收尾。
func awaitVectorCacheLoad(t testing.TB, store *SQLiteStore, trigger func()) *messageVectorCacheEntry {
	t.Helper()
	cache := store.vectorCache
	done := make(chan *messageVectorCacheEntry, 1)
	cache.mu.Lock()
	cache.loaded = func(entry *messageVectorCacheEntry) { done <- entry }
	cache.mu.Unlock()
	defer func() {
		cache.mu.Lock()
		cache.loaded = nil
		cache.mu.Unlock()
	}()
	trigger()
	select {
	case entry := <-done:
		return entry
	case <-time.After(10 * time.Second):
		t.Fatal("后台装载没有结束")
		return nil
	}
}

// warmVectorCache 触发并等完一个会话的首次装载。
func warmVectorCache(t testing.TB, store *SQLiteStore, model, session string) *messageVectorCacheEntry {
	t.Helper()
	key := messageVectorCacheKey{model: model, session: session}
	return awaitVectorCacheLoad(t, store, func() {
		if store.vectorCache.acquire(store, key) != nil {
			t.Fatal("会话已经有缓存了")
		}
	})
}

// vectorHitsBothWays 同一个查询分别走缓存和库里扫描，返回两边的结果。
func vectorHitsBothWays(t *testing.T, store *SQLiteStore, query assistant.MessageHistoryVectorQuery) ([]assistant.MessageVectorHit, []assistant.MessageVectorHit) {
	t.Helper()
	ctx := context.Background()
	cached, err := store.SearchMessageEventVectorHits(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	cache := store.vectorCache
	store.vectorCache = nil
	scanned, err := store.SearchMessageEventVectorHits(ctx, query)
	store.vectorCache = cache
	if err != nil {
		t.Fatal(err)
	}
	return cached, scanned
}

func assertSameVectorHits(t *testing.T, label string, cached, scanned []assistant.MessageVectorHit) {
	t.Helper()
	if len(cached) != len(scanned) {
		t.Fatalf("%s: 缓存 %d 条，库扫描 %d 条", label, len(cached), len(scanned))
	}
	for index := range cached {
		if cached[index].Event.MessageID != scanned[index].Event.MessageID || cached[index].Score != scanned[index].Score {
			t.Fatalf("%s: 第 %d 名不同：缓存 %s(%v)，库扫描 %s(%v)", label, index,
				cached[index].Event.MessageID, cached[index].Score, scanned[index].Event.MessageID, scanned[index].Score)
		}
	}
}

func clusteredTestVector(random *rand.Rand, centroids [][]float32) []float32 {
	centroid := centroids[random.Intn(len(centroids))]
	vector := make([]float32, len(centroid))
	for index := range vector {
		vector[index] = centroid[index] + 0.7*float32(random.NormFloat64())/float32(math.Sqrt(float64(len(centroid))))
	}
	return vector
}

func vectorCacheTestQuery(session string, vector []float32) assistant.MessageHistoryVectorQuery {
	return assistant.MessageHistoryVectorQuery{Session: session, Vector: vector, Model: "embed-v1", FromTime: 0, ThroughTime: 100, Limit: 10}
}

// 缓存只拿量化分剪枝，返回的命中、分数和顺序必须和逐条精算完全一致：覆盖时间窗、
// MinSimilarity、编辑标记、删向量、缓存装好之后的新写入和换模型重写。
func TestMessageVectorCacheMatchesFullScan(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	session := "onebot-main:group:cache"
	const dim, total = 64, 600
	random := rand.New(rand.NewSource(3))
	centroids := make([][]float32, 12)
	for index := range centroids {
		centroids[index] = normalizeMessageVector(clusteredTestVector(random, [][]float32{make([]float32, dim)}))
	}
	save := func(index int, model string) {
		t.Helper()
		if err := store.SaveMessageEventVector(ctx, session, fmt.Sprintf("m%03d", index), model, clusteredTestVector(random, centroids)); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < total; index++ {
		if err := store.AppendMessageEvent(ctx, session, vectorEvent(int64(1000+index), "cache", fmt.Sprintf("m%03d", index), fmt.Sprint("消息", index))); err != nil {
			t.Fatal(err)
		}
		if index < total-50 {
			save(index, "embed-v1")
		}
	}
	queries := func() []assistant.MessageHistoryVectorQuery {
		var out []assistant.MessageHistoryVectorQuery
		for index := 0; index < 6; index++ {
			vector := clusteredTestVector(random, centroids)
			out = append(out,
				assistant.MessageHistoryVectorQuery{Session: session, Vector: vector, Model: "embed-v1", FromTime: 0, ThroughTime: 5000, Limit: 40},
				assistant.MessageHistoryVectorQuery{Session: session, Vector: vector, Model: "embed-v1", FromTime: 1200, ThroughTime: 1400, Limit: 10},
				assistant.MessageHistoryVectorQuery{Session: session, Vector: vector, Model: "embed-v1", FromTime: 0, ThroughTime: 5000, Limit: 200, MinSimilarity: 0.3},
			)
		}
		return out
	}
	check := func(stage string) {
		t.Helper()
		for index, query := range queries() {
			if store.cachedVectorHits(query) == nil {
				t.Fatalf("%s#%d: 单会话检索没走缓存", stage, index)
			}
			cached, scanned := vectorHitsBothWays(t, store, query)
			assertSameVectorHits(t, fmt.Sprintf("%s#%d", stage, index), cached, scanned)
		}
	}
	// 缓存没装好时检索照常走库，同时在后台开始装载。
	awaitVectorCacheLoad(t, store, func() {
		first := queries()[0]
		if store.cachedVectorHits(first) != nil {
			t.Fatal("还没装载就走了缓存")
		}
		if hits, err := store.SearchMessageEventVectorHits(ctx, first); err != nil || len(hits) == 0 {
			t.Fatalf("首次检索应走库返回结果：hits=%d err=%v", len(hits), err)
		}
	})
	check("初次装载")

	// 装好之后：补写新向量、覆盖旧向量、删向量、换模型重写、打编辑标记。
	for index := total - 50; index < total; index++ {
		save(index, "embed-v1")
	}
	for index := 0; index < 30; index++ {
		save(index, "embed-v1")
	}
	for index := 30; index < 60; index++ {
		if err := store.DeleteMessageEventVector(ctx, session, fmt.Sprintf("m%03d", index)); err != nil {
			t.Fatal(err)
		}
	}
	for index := 60; index < 90; index++ {
		save(index, "embed-v2")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE message_events SET payload = json_set(payload, '$.edit_refresh_only', json('true')) WHERE session = ? AND message_id BETWEEN 'm100' AND 'm140'`, session); err != nil {
		t.Fatal(err)
	}
	check("增量同步之后")
}

func TestMessageVectorRecentMessageLimitBeforeScoring(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	session := "onebot-main:group:window"
	for _, item := range []struct {
		id     string
		at     int64
		vector []float32
	}{
		{"old", 10, []float32{1, 0}},
		{"a", 20, []float32{1, 1}},
		{"b", 20, []float32{1, 2}},
		{"no-vector", 30, nil},
		{"recent", 40, []float32{1, 3}},
		{"future", 110, []float32{1, 0}},
	} {
		if err := store.AppendMessageEvent(ctx, session, vectorEvent(item.at, "window", item.id, item.id)); err != nil {
			t.Fatal(err)
		}
		if item.vector != nil {
			if err := store.SaveMessageEventVector(ctx, session, item.id, "embed-v1", item.vector); err != nil {
				t.Fatal(err)
			}
		}
	}
	warmVectorCache(t, store, "embed-v1", session)
	for _, tc := range []struct {
		limit int
		from  int64
		want  string
	}{
		{0, 0, "old,a,b,recent"},
		{2, 0, "recent"},
		{3, 0, "a,b,recent"}, // 边界同秒的消息一起保留。
		{20_000, 0, "old,a,b,recent"},
		{20_000, 21, "recent"},
	} {
		q := vectorCacheTestQuery(session, []float32{1, 0})
		start, err := store.RecentMessageWindowStart(ctx, session, tc.from, q.ThroughTime, tc.limit)
		if err != nil {
			t.Fatal(err)
		}
		q.FromTime = start
		cached, scanned := vectorHitsBothWays(t, store, q)
		assertSameVectorHits(t, tc.want, cached, scanned)
		var ids []string
		for _, h := range cached {
			ids = append(ids, h.Event.MessageID)
		}
		if strings.Join(ids, ",") != tc.want {
			t.Fatalf("窗口 %+v，实际 %v", tc, ids)
		}
	}
}

// 消息行的时间被改写而缓存还没过期时，读 payload 那步按库里的时间再核一遍，
// 不能把已经挪出窗口的行召回。
func TestMessageVectorCacheRechecksWindowAgainstRows(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	session := "onebot-main:group:moved"
	for _, id := range []string{"stay", "moved"} {
		if err := store.AppendMessageEvent(ctx, session, vectorEvent(50, "moved", id, id)); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveMessageEventVector(ctx, session, id, "embed-v1", []float32{1, 0}); err != nil {
			t.Fatal(err)
		}
	}
	warmVectorCache(t, store, "embed-v1", session)
	query := vectorCacheTestQuery(session, []float32{1, 0})
	if hits, err := store.SearchMessageEventVectorHits(ctx, query); err != nil || len(hits) != 2 {
		t.Fatalf("hits=%d err=%v", len(hits), err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE message_events SET event_time = 500, kind = 'notice' WHERE session = ? AND message_id = 'moved'`, session); err != nil {
		t.Fatal(err)
	}
	if store.cachedVectorHits(query) == nil {
		t.Fatal("应当走缓存")
	}
	hits, err := store.SearchMessageEventVectorHits(ctx, query)
	if err != nil || len(hits) != 1 || hits[0].Event.MessageID != "stay" {
		t.Fatalf("移出窗口的行仍被召回：%+v err=%v", hits, err)
	}
}

func cacheTestEventID(t *testing.T, s *SQLiteStore, session, messageID string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT id FROM message_events WHERE session = ? AND message_id = ?`, session, messageID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// 装载期间提交的写入和删除排队，装完按顺序补上；作废的装载不留下。
func TestMessageVectorCacheAppliesWritesQueuedDuringLoad(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	session := "onebot-main:group:race"
	for _, id := range []string{"old", "late"} {
		if err := store.AppendMessageEvent(ctx, session, vectorEvent(50, "race", id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveMessageEventVector(ctx, session, "old", "embed-v1", []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	cache := store.vectorCache
	key := messageVectorCacheKey{model: "embed-v1", session: session}
	// 手动登记一个还没开查的装载：写入只能进 pending。
	entry := &messageVectorCacheEntry{key: key, rows: map[string]int{}}
	cache.mu.Lock()
	cache.entries[key] = entry
	cache.mu.Unlock()
	if err := store.SaveMessageEventVector(ctx, session, "late", "embed-v1", []float32{0.9, 0.1}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteMessageEventVector(ctx, session, "old"); err != nil {
		t.Fatal(err)
	}
	if len(entry.pending) != 2 || len(entry.ids) != 0 {
		t.Fatalf("装载中的条目应只排队：pending=%d ids=%d", len(entry.pending), len(entry.ids))
	}
	cache.load(store, entry)
	if !entry.ready || len(entry.ids) != 1 || entry.ids[0] != cacheTestEventID(t, store, session, "late") {
		t.Fatalf("排队的改动没按顺序补上：%v", entry.ids)
	}

	// 装载期间被作废：不留在缓存里，检索回退到库里扫描，结果仍然正确。
	cache.forget(key)
	entry = &messageVectorCacheEntry{key: key, rows: map[string]int{}}
	cache.mu.Lock()
	cache.entries[key] = entry
	cache.mu.Unlock()
	cache.forget(key)
	cache.load(store, entry)
	if cache.entries[key] != nil {
		t.Fatal("作废的装载不应留在缓存里")
	}
	hits, err := store.SearchMessageEventVectorHits(ctx, vectorCacheTestQuery(session, []float32{1, 0}))
	if err != nil || len(hits) != 1 || hits[0].Event.MessageID != "late" {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
}

// 过期后在后台重装：重装期间继续用旧条目，期间的写入两边都要有，装完换成新条目。
func TestMessageVectorCacheRefreshesInBackground(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	now := time.Unix(1_000_000, 0)
	store.vectorCache.now = func() time.Time { return now }
	session := "onebot-main:group:refresh"
	for _, id := range []string{"a", "b"} {
		if err := store.AppendMessageEvent(ctx, session, vectorEvent(50, "refresh", id, id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveMessageEventVector(ctx, session, "a", "embed-v1", []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	old := warmVectorCache(t, store, "embed-v1", session)
	now = now.Add(messageVectorCacheTTL)
	key := messageVectorCacheKey{model: "embed-v1", session: session}
	// 拿住写锁，让后台重装先只登记、写入排进它的 pending。
	store.vectorCache.mu.Lock()
	next := &messageVectorCacheEntry{key: key, rows: map[string]int{}, prev: old}
	old.next = next
	store.vectorCache.mu.Unlock()
	if err := store.SaveMessageEventVector(ctx, session, "b", "embed-v1", []float32{0.8, 0.2}); err != nil {
		t.Fatal(err)
	}
	if got := store.vectorCache.acquire(store, key); got != old {
		t.Fatal("重装期间应继续用旧条目")
	}
	if len(old.ids) != 2 || len(next.pending) != 1 {
		t.Fatalf("写入应同时落到旧条目并排进新条目：old=%d pending=%d", len(old.ids), len(next.pending))
	}
	store.vectorCache.load(store, next)
	if store.vectorCache.entries[key] != next || len(next.ids) != 2 || old.next != nil {
		t.Fatalf("重装完应换成新条目：%v", next.ids)
	}
	// 没人手动登记时，过期由检索触发后台重装。
	now = now.Add(messageVectorCacheTTL)
	refreshed := awaitVectorCacheLoad(t, store, func() {
		if hits, err := store.SearchMessageEventVectorHits(ctx, vectorCacheTestQuery(session, []float32{1, 0})); err != nil || len(hits) != 2 {
			t.Fatalf("hits=%d err=%v", len(hits), err)
		}
	})
	if refreshed == next || store.vectorCache.entries[key] != refreshed {
		t.Fatal("过期条目没有在后台重装")
	}
}

// 预算内按最久没用的先淘汰；比整个预算还大的会话不缓存，检索照常走库。
func TestMessageVectorCacheBudget(t *testing.T) {
	ctx := context.Background()
	store := vectorStore(t)
	now := time.Unix(1_000_000, 0)
	store.vectorCache.now = func() time.Time { return now }
	var sessions []string
	for group := 0; group < 3; group++ {
		session := fmt.Sprintf("onebot-main:group:b%d", group)
		sessions = append(sessions, session)
		for index := 0; index < 20; index++ {
			id := fmt.Sprintf("m%02d", index)
			if err := store.AppendMessageEvent(ctx, session, vectorEvent(50, "b", id, id)); err != nil {
				t.Fatal(err)
			}
			vector := make([]float32, 32)
			vector[index%32] = 1
			if err := store.SaveMessageEventVector(ctx, session, id, "embed-v1", vector); err != nil {
				t.Fatal(err)
			}
		}
	}
	key := func(session string) messageVectorCacheKey {
		return messageVectorCacheKey{model: "embed-v1", session: session}
	}
	query := func(session string) assistant.MessageHistoryVectorQuery {
		vector := make([]float32, 32)
		vector[0] = 1
		return vectorCacheTestQuery(session, vector)
	}
	one := warmVectorCache(t, store, "embed-v1", sessions[0]).bytes
	if one <= 0 {
		t.Fatal("条目大小没记上")
	}
	// 预算只够两个会话：第三个装进来时淘汰最久没用的第一个。
	store.vectorCache.budget = 2*one + one/2
	now = now.Add(time.Second)
	warmVectorCache(t, store, "embed-v1", sessions[1])
	now = now.Add(time.Second)
	warmVectorCache(t, store, "embed-v1", sessions[2])
	if store.vectorCache.entries[key(sessions[0])] != nil || store.vectorCache.entries[key(sessions[2])] == nil {
		t.Fatal("应淘汰最久没用的会话")
	}
	// 比整个预算还大：标成不可用并释放数据，检索走库。
	store.vectorCache.budget = one / 2
	store.vectorCache.forget(key(sessions[1]))
	entry := warmVectorCache(t, store, "embed-v1", sessions[1])
	if !entry.unusable || len(entry.codes) != 0 {
		t.Fatal("超预算的会话应标成不可用并释放数据")
	}
	if store.cachedVectorHits(query(sessions[1])) != nil {
		t.Fatal("超预算的会话不应走缓存")
	}
	hits, err := store.SearchMessageEventVectorHits(ctx, query(sessions[1]))
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits=%d err=%v", len(hits), err)
	}
}

// 量化残差给出的上界必须罩得住真实点积。
func TestQuantizedMessageVectorBoundHolds(t *testing.T) {
	random := rand.New(rand.NewSource(5))
	for trial := 0; trial < 200; trial++ {
		dim := 1 + random.Intn(3072)
		raw := make([]float32, dim)
		query := make([]float32, dim)
		for index := range raw {
			raw[index] = float32(random.NormFloat64())
			query[index] = float32(random.NormFloat64())
		}
		vector := normalizeMessageVector(raw)
		query = normalizeMessageVector(query)
		codes := make([]int8, dim)
		scale, residual := quantizeMessageVector(vector, codes)
		exact := dotMessageVectorBytes(query, encodeMessageVector(vector))
		approx := float64(scale) * float64(dotQuantizedMessageVector(query, codes))
		if math.Abs(exact-approx) > float64(residual)+messageVectorBoundSlack {
			t.Fatalf("dim=%d exact=%v approx=%v residual=%v", dim, exact, approx, residual)
		}
	}
}
