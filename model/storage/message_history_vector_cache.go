// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/binary"
	"log"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// 单会话向量检索的内存缓存。
//
// 自动召回每轮都要在当前会话 7 天窗口里比一遍向量。线上最大的群 7 天就有 1.4 万条
// 3072 维向量、170MB BLOB，每条跨好几个溢出页，页缓存一冷就是 1–4 秒的随机读；
// 点积本身只占十几毫秒。所以缓存的是「不用读盘就能打分」的东西：每条向量量化成
// int8（体积四分之一），连同它的时间和量化残差的长度常驻内存。
//
// 量化分只用来剪枝，返回的分数和排序仍是原始 float32 向量算出的精确值：
// 查询向量 q 和一条向量 x 的量化版 x' 满足 |q·x − q·x'| ≤ |q|·|x − x'|，后者入缓存时
// 就算好了。按这个上界从高往低回表读原始向量精算，等到已精算的最高分不低于剩下
// 所有候选的上界，它就是真正的下一名。结果和全量精算逐条一致，回表的只有排在前面
// 的一两百条。
//
// 缓存按 (模型, 会话) 整段装载，在后台进行：装好之前、以及装载失败时，检索照旧走库
// 里扫描，所以不会比不缓存更慢；过期后也在后台重装，期间继续用旧条目。写向量和删
// 向量都在同一把写锁里先落库再改缓存，装载期间到达的改动先排队，装完再按顺序补上，
// 所以缓存里的向量和库里一致。消息行本身的时间、类型偶尔会被重投递改写：读 payload
// 那一步会在库里再核一遍会话、类型和时间窗，不会召回窗外的行；反方向（改写后才落进
// 窗口）靠条目定期重装兜住。跨会话检索覆盖的会话不固定，仍走库里扫描。

const (
	// messageVectorCacheBudget 是所有会话缓存加起来的上限，超了按最久没用的先淘汰。
	// 线上最大的群 2.6 万条 3072 维向量约 80MB。单个会话比上限还大就不缓存，走库。
	messageVectorCacheBudget = 256 << 20
	// messageVectorCacheTTL 到了就在后台整段重装，兜住消息行时间、类型被改写的少数情况。
	messageVectorCacheTTL = time.Hour
	// messageVectorCacheLoadTimeout 是一次后台装载的上限。
	messageVectorCacheLoadTimeout = 2 * time.Minute
	// messageVectorRescoreBatch 是回表精算时每批读几条原始向量。
	messageVectorRescoreBatch = 64
	// messageVectorBoundSlack 吸收 float32 累加的舍入误差，远大于实际误差。
	messageVectorBoundSlack = 1e-3
)

type messageVectorCacheKey struct {
	model   string
	session string
}

type messageVectorCacheOp struct {
	stale  bool // 这次改动没能同步，正在装的条目作废
	id     string
	delete bool
	time   int64
	notice bool
	vector []float32 // 已归一化；apply 当场量化，不留引用
}

// messageVectorCacheEntry 是一个会话的全部向量（不含 notice 行），按行平铺。
type messageVectorCacheEntry struct {
	key      messageVectorCacheKey
	dim      int
	ids      []string
	times    []int64
	scales   []float32
	residual []float32
	codes    []int8
	rows     map[string]int

	ready    bool
	unusable bool // 混了不同维度、比预算还大或装载出错，这个会话走库
	pending  []messageVectorCacheOp
	loadedAt time.Time
	lastUsed time.Time
	bytes    int
	// prev 是这个条目要替换的旧条目（过期重装时），next 是正在后台装的新条目。
	prev, next *messageVectorCacheEntry
}

type messageVectorCache struct {
	// writeMu 串起「写库 + 改缓存」，两次写同一条向量时缓存的先后和库里一致。
	writeMu sync.Mutex
	mu      sync.RWMutex
	entries map[messageVectorCacheKey]*messageVectorCacheEntry
	bytes   int
	budget  int
	now     func() time.Time
	// loaded 在每次后台装载收尾后调用，测试用它等装载结束。
	loaded func(*messageVectorCacheEntry)
	// 关库前取消并等完后台装载；关了之后不再开新的装载。
	ctx     context.Context
	cancel  context.CancelFunc
	loading sync.WaitGroup
	closed  bool
}

func newMessageVectorCache() *messageVectorCache {
	ctx, cancel := context.WithCancel(context.Background())
	return &messageVectorCache{
		entries: make(map[messageVectorCacheKey]*messageVectorCacheEntry),
		budget:  messageVectorCacheBudget,
		now:     time.Now,
		ctx:     ctx,
		cancel:  cancel,
	}
}

// close 取消正在进行的后台装载并等它们退出，之后的检索都走库。
func (c *messageVectorCache) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.loading.Wait()
}

// startLoad 在持有 c.mu 写锁时开一次后台装载。库已关闭时返回 false。
func (c *messageVectorCache) startLoad(s *SQLiteStore, entry *messageVectorCacheEntry) bool {
	if c.closed {
		return false
	}
	c.loading.Add(1)
	go func() {
		defer c.loading.Done()
		defer recoverGoroutinePanic("vector_cache_load")
		c.load(s, entry)
	}()
	return true
}

// quantizeMessageVector 把归一化向量按最大绝对值线性量化成 int8，返回缩放系数和
// 残差长度 |x − scale·codes|。
func quantizeMessageVector(vector []float32, codes []int8) (float32, float32) {
	var peak float64
	for _, value := range vector {
		peak = math.Max(peak, math.Abs(float64(value)))
	}
	if peak == 0 {
		clear(codes)
		return 0, 0
	}
	scale := peak / 127
	var residual float64
	for index, value := range vector {
		code := math.Max(-127, math.Min(127, math.Round(float64(value)/scale)))
		codes[index] = int8(code)
		diff := float64(value) - code*scale
		residual += diff * diff
	}
	return float32(scale), float32(math.Sqrt(residual))
}

func dotQuantizedMessageVector(query []float32, codes []int8) float32 {
	var s0, s1, s2, s3 float32
	index := 0
	for ; index+4 <= len(query); index += 4 {
		s0 += query[index] * float32(codes[index])
		s1 += query[index+1] * float32(codes[index+1])
		s2 += query[index+2] * float32(codes[index+2])
		s3 += query[index+3] * float32(codes[index+3])
	}
	for ; index < len(query); index++ {
		s0 += query[index] * float32(codes[index])
	}
	return (s0 + s1) + (s2 + s3)
}

// decodeMessageVectorBlob 把 float32 小端 BLOB 解进 buffer（容量不够就新分配），
// 长度不是 4 的倍数时返回 nil。
func decodeMessageVectorBlob(buffer []float32, blob []byte) []float32 {
	if len(blob) == 0 || len(blob)%4 != 0 {
		return nil
	}
	n := len(blob) / 4
	if cap(buffer) < n {
		buffer = make([]float32, n)
	}
	buffer = buffer[:n]
	for index := range buffer {
		buffer[index] = math.Float32frombits(binary.LittleEndian.Uint32(blob[index*4:]))
	}
	return buffer
}

// disable 让这个会话改走库里扫描，并释放已装的数据。条目留着，免得每次检索都重装，
// 到期后照常重装。
func (entry *messageVectorCacheEntry) disable() {
	entry.unusable = true
	entry.ids, entry.times, entry.scales, entry.residual, entry.codes = nil, nil, nil, nil, nil
	entry.rows = map[string]int{}
}

// apply 把一次改动落到条目上。装好的条目要持有 c.mu 写锁；装载中的条目只有装载的
// goroutine 碰它的数据。
func (entry *messageVectorCacheEntry) apply(op messageVectorCacheOp) {
	if entry.unusable {
		return
	}
	row, exists := entry.rows[op.id]
	if op.delete || op.notice {
		if !exists {
			return
		}
		last := len(entry.ids) - 1
		if row != last {
			entry.ids[row] = entry.ids[last]
			entry.times[row] = entry.times[last]
			entry.scales[row] = entry.scales[last]
			entry.residual[row] = entry.residual[last]
			copy(entry.codes[row*entry.dim:(row+1)*entry.dim], entry.codes[last*entry.dim:])
			entry.rows[entry.ids[row]] = row
		}
		entry.ids = entry.ids[:last]
		entry.times = entry.times[:last]
		entry.scales = entry.scales[:last]
		entry.residual = entry.residual[:last]
		entry.codes = entry.codes[:last*entry.dim]
		delete(entry.rows, op.id)
		return
	}
	if entry.dim == 0 {
		entry.dim = len(op.vector)
	}
	if len(op.vector) != entry.dim {
		entry.disable()
		return
	}
	if !exists {
		row = len(entry.ids)
		entry.ids = append(entry.ids, op.id)
		entry.times = append(entry.times, 0)
		entry.scales = append(entry.scales, 0)
		entry.residual = append(entry.residual, 0)
		entry.codes = slices.Grow(entry.codes, entry.dim)[:len(entry.codes)+entry.dim]
		entry.rows[op.id] = row
	}
	entry.times[row] = op.time
	entry.scales[row], entry.residual[row] = quantizeMessageVector(op.vector, entry.codes[row*entry.dim:(row+1)*entry.dim])
}

// size 估算条目占的内存：量化码、每行的定长字段、id 字符串和索引。
func (entry *messageVectorCacheEntry) size() int {
	return cap(entry.codes) + 32*cap(entry.ids) + 96*len(entry.rows)
}

// push 在持有 c.mu 写锁时交给条目一次改动：装好的直接改，装载中的排队；正在后台
// 重装的新条目也排一份。
func (c *messageVectorCache) push(entry *messageVectorCacheEntry, op messageVectorCacheOp) {
	if entry.ready {
		if !op.stale {
			entry.apply(op)
		}
	} else {
		entry.pending = append(entry.pending, op)
	}
	if entry.next != nil {
		entry.next.pending = append(entry.next.pending, op)
	}
}

// update 在写库成功之后调用，把这次改动同步到该会话的缓存。会话没缓存时什么都不做：
// 之后装载读到的就是库里的新状态。调用方必须持有 writeMu。
func (c *messageVectorCache) update(key messageVectorCacheKey, op messageVectorCacheOp) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		c.push(entry, op)
		c.resize(entry)
	}
}

// cached 报告这个模型+会话有没有条目（含正在装载的），写向量时据此决定要不要
// 额外查一次消息行的时间和类型。
func (c *messageVectorCache) cached(key messageVectorCacheKey) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.entries[key] != nil
}

// deleteIDs 把这些 id 从该会话的缓存条目里删掉，keepModel 那个模型的条目除外。
// 删向量时只知道 id，不知道它属于哪个模型。调用方必须持有 writeMu。
func (c *messageVectorCache) deleteIDs(session string, ids []string, keepModel string) {
	if len(ids) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		if key.session != session || key.model == keepModel {
			continue
		}
		for _, id := range ids {
			c.push(entry, messageVectorCacheOp{id: id, delete: true})
		}
		c.resize(entry)
	}
}

// forget 作废一个会话的缓存（含正在装的），下次检索重新装载。
func (c *messageVectorCache) forget(key messageVectorCacheKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		c.push(entry, messageVectorCacheOp{stale: true})
		if entry.ready {
			c.drop(entry)
		}
	}
}

// resize 在持有 c.mu 写锁时重算装好的条目的大小，超出预算就淘汰最久没用的条目。
func (c *messageVectorCache) resize(entry *messageVectorCacheEntry) {
	if !entry.ready || c.entries[entry.key] != entry {
		return
	}
	if entry.size() > c.budget {
		entry.disable()
	}
	size := entry.size()
	c.bytes += size - entry.bytes
	entry.bytes = size
	for c.bytes > c.budget {
		var oldest *messageVectorCacheEntry
		for _, candidate := range c.entries {
			if candidate.ready && candidate != entry && (oldest == nil || candidate.lastUsed.Before(oldest.lastUsed)) {
				oldest = candidate
			}
		}
		if oldest == nil {
			return
		}
		c.drop(oldest)
	}
}

func (c *messageVectorCache) drop(entry *messageVectorCacheEntry) {
	if c.entries[entry.key] == entry {
		delete(c.entries, entry.key)
		c.bytes -= entry.bytes
	}
}

// acquire 返回能用的条目。没有就开始后台装载、过期就开始后台重装；返回 nil 表示这次
// 走库里扫描。
func (c *messageVectorCache) acquire(s *SQLiteStore, key messageVectorCacheKey) *messageVectorCacheEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry == nil {
		entry = &messageVectorCacheEntry{key: key, rows: map[string]int{}}
		if c.startLoad(s, entry) {
			c.entries[key] = entry
		}
		return nil
	}
	if !entry.ready {
		return nil
	}
	entry.lastUsed = c.now()
	if entry.next == nil && c.now().Sub(entry.loadedAt) >= messageVectorCacheTTL {
		next := &messageVectorCacheEntry{key: key, rows: map[string]int{}, prev: entry}
		if c.startLoad(s, next) {
			entry.next = next
		}
	}
	if entry.unusable {
		return nil
	}
	return entry
}

// load 在后台装一个会话的全部向量。条目先登记再开查询：查询快照之后提交的改动
// 都会排进 pending，装完按顺序补上；快照之前已提交的改动重复补一遍也无妨。
func (c *messageVectorCache) load(s *SQLiteStore, entry *messageVectorCacheEntry) {
	ctx, cancel := context.WithTimeout(c.ctx, messageVectorCacheLoadTimeout)
	loadErr := c.fill(ctx, s, entry)
	cancel()
	c.mu.Lock()
	hook := c.loaded
	defer func() {
		c.mu.Unlock()
		if hook != nil {
			hook(entry)
		}
	}()
	stale := false
	if loadErr == nil {
		for _, op := range entry.pending {
			if op.stale {
				stale = true
				break
			}
			entry.apply(op)
		}
	} else {
		if c.ctx.Err() == nil {
			log.Printf("storage: message vector cache load skipped: %v", loadErr)
		}
		// 出错的会话先走库，到期再试，免得每次检索都重装。
		entry.disable()
	}
	entry.pending = nil
	entry.ready = true
	entry.loadedAt = c.now()
	entry.lastUsed = entry.loadedAt
	if prev := entry.prev; prev != nil {
		entry.prev = nil
		prev.next = nil
		if stale || c.entries[entry.key] != prev {
			entry.disable()
			return
		}
		c.drop(prev)
		c.entries[entry.key] = entry
	} else if stale || c.entries[entry.key] != entry {
		// 装载期间被作废：丢掉，下次检索重新装。
		entry.disable()
		c.drop(entry)
		return
	}
	c.resize(entry)
}

func (c *messageVectorCache) fill(ctx context.Context, s *SQLiteStore, entry *messageVectorCacheEntry) error {
	// 从消息表的会话索引出发，每条按主键找向量；不能让规划器从向量表的模型索引
	// 出发把所有会话的向量都过一遍。
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT e.id, e.event_time, v.vector
FROM message_events AS e
CROSS JOIN `+messageHistoryVectorTable+` AS v ON v.id = e.id
WHERE e.session = ? AND e.kind != ? AND v.model = ?`, entry.key.session, string(assistant.EventKindNotice), entry.key.model)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	// RawBytes 不再复制一遍 BLOB，解码缓冲也复用：一个大群几万条向量，不复用就是
	// 上 GB 的临时分配。
	var blob sql.RawBytes
	var buffer []float32
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at, &blob); err != nil {
			return err
		}
		if entry.unusable {
			continue
		}
		buffer = decodeMessageVectorBlob(buffer, blob)
		entry.apply(messageVectorCacheOp{id: id, time: at, vector: buffer})
		if entry.size() > c.budget {
			entry.disable()
		}
	}
	return rows.Err()
}

// messageVectorCandidate 是初筛留下的一条：id 和精确分的上界。
type messageVectorCandidate struct {
	id    string
	upper float64
}

// candidates 在条目上用量化分初筛：时间窗内、上界还够得着阈值的行，按上界从高到低。
// 查询维度和缓存不一致时返回 ok=false，交给库里扫描（原来的做法会把它们全滤掉，
// 结果一样是空，但走库不用替这种情况维护第二套逻辑）。
func (c *messageVectorCache) candidates(entry *messageVectorCacheEntry, query []float32, from, through int64, minSimilarity float64) ([]messageVectorCandidate, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if entry.unusable {
		return nil, false
	}
	if len(entry.ids) == 0 {
		return nil, true
	}
	if len(query) != entry.dim {
		return nil, false
	}
	var norm float64
	for _, value := range query {
		norm += float64(value) * float64(value)
	}
	norm = math.Sqrt(norm)
	candidates := make([]messageVectorCandidate, 0, 256)
	for row, at := range entry.times {
		if at < from || at > through {
			continue
		}
		approx := float64(entry.scales[row]) * float64(dotQuantizedMessageVector(query, entry.codes[row*entry.dim:(row+1)*entry.dim]))
		upper := approx + norm*float64(entry.residual[row]) + messageVectorBoundSlack
		// 原逻辑丢掉 score <= 0 或低于阈值的；上界都够不着的一定会被丢。
		if upper <= 0 || upper < minSimilarity {
			continue
		}
		candidates = append(candidates, messageVectorCandidate{id: entry.ids[row], upper: upper})
	}
	sort.Slice(candidates, func(left, right int) bool { return candidates[left].upper > candidates[right].upper })
	return candidates, true
}

// messageVectorScoredHeap 是已精算的命中，分数高的在堆顶。
type messageVectorScoredHeap []messageVectorHit

func (h messageVectorScoredHeap) Len() int           { return len(h) }
func (h messageVectorScoredHeap) Less(i, j int) bool { return h[i].score > h[j].score }
func (h messageVectorScoredHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *messageVectorScoredHeap) Push(x any)        { *h = append(*h, x.(messageVectorHit)) }
func (h *messageVectorScoredHeap) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

// boundedVectorHits 按精确分从高到低吐出命中，只回表精算必要的候选。
type boundedVectorHits struct {
	store         *SQLiteStore
	model         string
	query         []float32
	minSimilarity float64
	candidates    []messageVectorCandidate
	next          int
	scored        messageVectorScoredHeap
}

func (b *boundedVectorHits) take(ctx context.Context, n int) ([]messageVectorHit, error) {
	out := make([]messageVectorHit, 0, n)
	for len(out) < n {
		if len(b.scored) > 0 && (b.next == len(b.candidates) || b.scored[0].score >= b.candidates[b.next].upper) {
			out = append(out, heap.Pop(&b.scored).(messageVectorHit))
			continue
		}
		if b.next == len(b.candidates) {
			break
		}
		if err := b.rescore(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rescore 读下一批候选的原始向量算精确分。库里已经没有、或者换了模型的行跳过，
// 和全量扫描时它们不会出现一致。
func (b *boundedVectorHits) rescore(ctx context.Context) error {
	batch := b.candidates[b.next:min(b.next+messageVectorRescoreBatch, len(b.candidates))]
	b.next += len(batch)
	args := make([]any, 0, len(batch)+1)
	args = append(args, b.model)
	for _, candidate := range batch {
		args = append(args, candidate.id)
	}
	rows, err := b.store.eventReader().QueryContext(ctx, `
SELECT id, vector FROM `+messageHistoryVectorTable+`
WHERE model = ? AND id IN (`+placeholders(len(batch))+`)`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var blob sql.RawBytes
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &blob); err != nil {
			return err
		}
		score := dotMessageVectorBytes(b.query, blob)
		if score <= 0 || score < b.minSimilarity {
			continue
		}
		heap.Push(&b.scored, messageVectorHit{id: id, score: score})
	}
	return rows.Err()
}

// cachedVectorHits 用缓存检索单会话。返回 nil 表示这次不走缓存。
func (s *SQLiteStore) cachedVectorHits(query assistant.MessageHistoryVectorQuery) *boundedVectorHits {
	if s.vectorCache == nil || query.CrossSession {
		return nil
	}
	entry := s.vectorCache.acquire(s, messageVectorCacheKey{model: query.Model, session: query.Session})
	if entry == nil {
		return nil
	}
	queryVector := normalizeMessageVector(query.Vector)
	candidates, ok := s.vectorCache.candidates(entry, queryVector, query.FromTime, query.ThroughTime, query.MinSimilarity)
	if !ok {
		return nil
	}
	return &boundedVectorHits{
		store: s, model: query.Model, query: queryVector, minSimilarity: query.MinSimilarity,
		candidates: candidates,
	}
}

// vectorCacheEventMeta 读一条消息行的时间和类型，写向量后同步缓存用。
func vectorCacheEventMeta(ctx context.Context, db *sql.DB, id string) (int64, bool, error) {
	var at int64
	var kind string
	err := db.QueryRowContext(ctx, `SELECT event_time, kind FROM message_events WHERE id = ?`, id).Scan(&at, &kind)
	return at, strings.TrimSpace(kind) == string(assistant.EventKindNotice), err
}
