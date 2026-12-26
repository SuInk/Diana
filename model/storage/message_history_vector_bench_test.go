// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 向量检索的规模基准。数据量接近线上最大的群：单会话 20 万条消息、其中 4 万条
// 带 3072 维向量（gemini-embedding 的维度），时间跨 20 天，7 天窗口约 1.4 万条；
// 另一个会话 5 万条消息、1 万条向量做陪衬。库约 600MB，生成要一两分钟，所以只在
// 设了 DIANA_VECTOR_BENCH_DIR 时跑，库建在那个目录里复用。
//
//	DIANA_VECTOR_BENCH_DIR=/tmp/vbench scripts/test-serial.sh -run '^$' -bench VectorSearch ./model/storage

const (
	vectorBenchDim      = 3072
	vectorBenchModel    = "bench-embed"
	vectorBenchSession  = "onebot-bench:group:big"
	vectorBenchOther    = "onebot-bench:group:other"
	vectorBenchSpan     = 20 * 86400
	vectorBenchEnd      = int64(1_800_000_000)
	vectorBenchTopics   = 400
	vectorBenchVecEvery = 5
)

func vectorBenchStore(b *testing.B) *SQLiteStore {
	b.Helper()
	dir := strings.TrimSpace(os.Getenv("DIANA_VECTOR_BENCH_DIR"))
	if dir == "" {
		b.Skip("设 DIANA_VECTOR_BENCH_DIR 才跑向量检索规模基准")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(dir, "vectors-bench.db")
	_, statErr := os.Stat(path)
	store, err := NewSQLiteStore(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	if statErr != nil {
		vectorBenchFill(b, store)
	}
	return store
}

// vectorBenchTopicVectors 造按话题聚类的向量：同话题内相似度 0.5–0.7，跨话题接近 0，
// 分数分布接近真实 embedding，量化初筛的剪枝效果才有参考价值。
func vectorBenchCentroids() [][]float32 {
	random := rand.New(rand.NewSource(7))
	centroids := make([][]float32, vectorBenchTopics)
	for index := range centroids {
		centroids[index] = vectorBenchGaussian(random)
	}
	return centroids
}

func vectorBenchGaussian(random *rand.Rand) []float32 {
	vector := make([]float32, vectorBenchDim)
	for index := range vector {
		vector[index] = float32(random.NormFloat64())
	}
	return normalizeMessageVector(vector)
}

func vectorBenchSample(random *rand.Rand, centroids [][]float32) []float32 {
	centroid := centroids[random.Intn(len(centroids))]
	noise := vectorBenchGaussian(random)
	vector := make([]float32, vectorBenchDim)
	for index := range vector {
		vector[index] = 0.8*centroid[index] + 0.6*noise[index]
	}
	return vector
}

func vectorBenchFill(b *testing.B, store *SQLiteStore) {
	b.Helper()
	ctx := context.Background()
	centroids := vectorBenchCentroids()
	random := rand.New(rand.NewSource(11))
	padding := strings.Repeat("闲聊内容", 60)
	for _, part := range []struct {
		session  string
		messages int
	}{{vectorBenchSession, 200_000}, {vectorBenchOther, 50_000}} {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			b.Fatal(err)
		}
		for index := 0; index < part.messages; index++ {
			id := fmt.Sprintf("%s-%06d", part.session, index)
			at := vectorBenchEnd - vectorBenchSpan + int64(index)*vectorBenchSpan/int64(part.messages)
			payload := fmt.Sprintf(`{"kind":"group","platform":"onebot","group_id":"g","user_id":"u%d","message_id":"m%d","raw_message":"%s","time":%d}`, index%300, index, padding, at)
			if _, err := tx.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES (?, ?, 'group', 'g', ?, ?, '成员', ?, ?, ?, ?)`, id, part.session, fmt.Sprintf("u%d", index%300), fmt.Sprintf("m%d", index), at, padding, payload, fmt.Sprint(at)); err != nil {
				b.Fatal(err)
			}
			if index%vectorBenchVecEvery != 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO `+messageHistoryVectorTable+` (id, model, vector) VALUES (?, ?, ?)`,
				id, vectorBenchModel, encodeMessageVector(vectorBenchSample(random, centroids))); err != nil {
				b.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
}

func vectorBenchQuery(index int) assistant.MessageHistoryVectorQuery {
	random := rand.New(rand.NewSource(int64(1000 + index)))
	return assistant.MessageHistoryVectorQuery{
		Session:     vectorBenchSession,
		Vector:      vectorBenchSample(random, vectorBenchCentroids()),
		Model:       vectorBenchModel,
		FromTime:    vectorBenchEnd - 7*86400,
		ThroughTime: vectorBenchEnd,
		Limit:       40,
	}
}

// 单会话固定 7 天窗口，保留和历史基准相同的查询规模。
func BenchmarkVectorSearchSingleSession(b *testing.B) {
	store := vectorBenchStore(b)
	ctx := context.Background()
	queries := make([]assistant.MessageHistoryVectorQuery, 16)
	for index := range queries {
		queries[index] = vectorBenchQuery(index)
	}
	warmVectorCache(b, store, vectorBenchModel, vectorBenchSession)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		hits, err := store.SearchMessageEventVectorHits(ctx, queries[index%len(queries)])
		if err != nil || len(hits) == 0 {
			b.Fatalf("hits=%d err=%v", len(hits), err)
		}
	}
}

// 后台装载一个会话的全部向量：进程启动后每个会话第一次检索、以及每小时过期重装
// 各一次。装载期间检索照常走库，不等它。
func BenchmarkVectorSearchCacheLoad(b *testing.B) {
	store := vectorBenchStore(b)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		store.vectorCache.forget(messageVectorCacheKey{model: vectorBenchModel, session: vectorBenchSession})
		warmVectorCache(b, store, vectorBenchModel, vectorBenchSession)
	}
}

// 不走缓存的库扫描（跨会话检索、超预算会话仍是这条路）。
func BenchmarkVectorSearchFullScan(b *testing.B) {
	store := vectorBenchStore(b)
	store.vectorCache = nil
	ctx := context.Background()
	query := vectorBenchQuery(0)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		if _, err := store.SearchMessageEventVectorHits(ctx, query); err != nil {
			b.Fatal(err)
		}
	}
}

// 下面三个把旧做法拆开量：只读 id+向量、读完再逐条点积、只做点积（向量已在内存）。
func BenchmarkVectorSearchBreakdown(b *testing.B) {
	store := vectorBenchStore(b)
	ctx := context.Background()
	query := vectorBenchQuery(0)
	const scan = `SELECT v.id, v.vector FROM ` + messageHistoryVectorTable + ` AS v
JOIN message_events AS e ON e.id = v.id
WHERE v.model = ? AND e.kind != 'notice' AND e.event_time BETWEEN ? AND ? AND e.session = ?`
	read := func(score bool) (int, float64) {
		rows, err := store.eventReader().QueryContext(ctx, scan, query.Model, query.FromTime, query.ThroughTime, query.Session)
		if err != nil {
			b.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		normalized := normalizeMessageVector(query.Vector)
		count, best := 0, math.Inf(-1)
		var id string
		var blob []byte
		for rows.Next() {
			if err := rows.Scan(&id, &blob); err != nil {
				b.Fatal(err)
			}
			count++
			if score {
				best = math.Max(best, dotMessageVectorBytes(normalized, blob))
			}
		}
		return count, best
	}
	b.Run("sql-read-only", func(b *testing.B) {
		for index := 0; index < b.N; index++ {
			read(false)
		}
	})
	b.Run("sql-read-and-dot", func(b *testing.B) {
		for index := 0; index < b.N; index++ {
			read(true)
		}
	})
	b.Run("dot-only", func(b *testing.B) {
		rows, err := store.eventReader().QueryContext(ctx, scan, query.Model, query.FromTime, query.ThroughTime, query.Session)
		if err != nil {
			b.Fatal(err)
		}
		var blobs [][]byte
		for rows.Next() {
			var id string
			var blob []byte
			if err := rows.Scan(&id, &blob); err != nil {
				b.Fatal(err)
			}
			blobs = append(blobs, blob)
		}
		_ = rows.Close()
		normalized := normalizeMessageVector(query.Vector)
		b.ResetTimer()
		for index := 0; index < b.N; index++ {
			for _, blob := range blobs {
				_ = dotMessageVectorBytes(normalized, blob)
			}
		}
	})
}
