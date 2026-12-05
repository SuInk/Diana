// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/localembed"
	"github.com/SuInk/diana/model/llm"
)

// 语义检索:词面检索(FTS/n-gram)只能命中字面重合的消息,「有什么吃的推荐」
// 永远搜不到「凤爪味道不错」。把消息经 embedding 模型转成向量后按余弦相似度
// 找近邻,就能按意思召回。
//
// 接入方式全程可退化:
//   - 需要 dict/semantic 开关(semantic_search_enabled,默认关)和一个
//     embedding 分组的提供商配置档,两者缺一功能整体不生效;
//   - 向量化在后台批量做,消息热路径只投一个非阻塞队列,队列满了直接丢
//     (漏索引只影响该条消息的语义召回,词面检索不受影响);
//   - 检索时先走词面,再拿查询向量找近邻,RRF 融合两路排序;embedding 调用
//     失败或超时就只用词面结果,不报错。
//
// 向量检索在存储层是 Go 暴力余弦扫。万级消息不需要 HNSW:近似索引换来的
// 是常驻内存和构建维护成本,量级到十万以上再考虑。

// builtinEmbeddingProvider 标记内置本地模型。它不是真的提供商，不走 HTTP，
// 也不记用量和并发——不花钱，也不占谁的配额。
const builtinEmbeddingProvider llm.Provider = "builtin"

// LocalEmbedder 是内置向量模型，由 localembed.Manager 实现。
type LocalEmbedder interface {
	// Ready 报告能不能马上用；没准备好时在后台开始准备，不阻塞。
	Ready() bool
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

const (
	semanticIndexQueueSize  = 512
	semanticIndexBatchSize  = 16
	semanticIndexFlushEvery = 2 * time.Second
	semanticIndexTimeout    = 20 * time.Second
	semanticQueryTimeout    = 3 * time.Second
	semanticSearchOverfetch = 40
	semanticMinTextRunes    = 4
	// semanticIndexDescriptionTimeout 限制入库路径上读图片描述的那次点查：
	// 索引是尽力而为的后台活，不该拖住消息处理。
	semanticIndexDescriptionTimeout = 2 * time.Second

	// 对话窗口语义切分参数：群聊单条消息往往只有半句（「绝味轩」「重启就好了」），
	// 单条向量化既丢失上文问题，命中后也看不见紧跟的回答。参照雨夹雪（小雪）的窗口召回：
	// 同一会话内相邻间隔不超过 30 分钟的连续发言归入同一对话窗口（最多 800 字 / 8 条消息），
	// 索引时将当前消息与紧邻上文及引用、缓存图片/表情包描述拼成窗口文本送入 embedding；
	// 相关性检索命中锚点消息后，按同一 30 分钟静默边界自动带出该窗口内的前后相邻对话。
	semanticWindowMaxGapSeconds = 30 * 60
	semanticWindowMaxRunes      = 800
	semanticWindowMaxMessages   = 8
	semanticWindowExpandBefore  = 2
	semanticWindowExpandAfter   = 3
	semanticWindowMaxAnchors    = 5
)

type semanticIndexItem struct {
	session   string
	messageID string
	text      string
	// invalidate is ordered on the same queue as vector writes. An edited
	// message must delete the previous vector only after every older embedding
	// job has finished, otherwise that older job can write the stale vector back.
	invalidate bool
	// embedding 是入队时按这条消息所属机器人解析出的向量模型。不同机器人可以
	// 在模型分配里各选各的，同一批要按它分组调用。
	embedding llm.ProviderConfig
}

// messageHistoryVectorDeleteStore is an optional extension implemented by the
// durable vector store. Keeping it separate preserves compatibility with small
// in-memory MessageHistoryVectorStore implementations.
type messageHistoryVectorDeleteStore interface {
	DeleteMessageEventVector(ctx context.Context, session, messageID string) error
}

func (r *Runtime) semanticSearchActive(cfg BotConfig) bool {
	if !boolValue(cfg.SemanticSearchEnabled, false) {
		return false
	}
	_, ok := r.embeddingProviderConfig(cfg)
	return ok
}

// embeddingProviderConfig 返回这台机器人语义检索用的向量模型。
//
// 模型分配里「向量嵌入」那一档选了就用它；没选时沿用以前的做法，取 embedding
// 分组下的第一个配置档，升级不改变已开语义检索的机器人。选了却找不到对应的
// 提供商时如实当作没配，不悄悄换成别的模型——向量按模型名存取，换了模型旧向量
// 就搜不到了。
//
// 没选、也没有 embedding 分组时用内置的本地模型，不用另配 API 就能开语义检索。
// 内置模型第一次用要先下载，下载和加载完成前当作没配，各处照旧只走词面检索。
func (r *Runtime) embeddingProviderConfig(cfg BotConfig) (llm.ProviderConfig, bool) {
	var set llm.ProfileSet
	if r.llmStore != nil {
		set = r.llmStore.Profiles()
	}
	if role, ok := normalizeModelRoles(cfg.ModelRoles)[llm.GroupEmbedding]; ok && !role.FollowChat {
		model := mediaSlotModel(role)
		if role.Disabled || model == "" {
			return llm.ProviderConfig{}, false
		}
		profiles := mediaSlotProfiles(set, role)
		if len(profiles) == 0 {
			return llm.ProviderConfig{}, false
		}
		config := profiles[0].Config
		config.Model = model
		return config, true
	}
	for _, profile := range set.Profiles {
		if strings.EqualFold(strings.TrimSpace(profile.Group), llm.GroupEmbedding) &&
			strings.TrimSpace(profile.Config.Model) != "" {
			return profile.Config, true
		}
	}
	return r.builtinEmbeddingConfig(cfg)
}

// builtinEmbeddingConfig 在内置模型就绪时返回它；没就绪时让它在后台开始准备。
// 只在开了语义检索时才算数：别处（比如模型目录）问一句向量模型是谁，不该因此
// 下载 95 MB。
func (r *Runtime) builtinEmbeddingConfig(cfg BotConfig) (llm.ProviderConfig, bool) {
	if !boolValue(cfg.SemanticSearchEnabled, false) {
		return llm.ProviderConfig{}, false
	}
	r.mu.RLock()
	embedder := r.localEmbedder
	r.mu.RUnlock()
	if embedder == nil || !embedder.Ready() {
		return llm.ProviderConfig{}, false
	}
	return llm.ProviderConfig{Provider: builtinEmbeddingProvider, Model: localembed.ModelName}, true
}

// SetLocalEmbedder 接上内置向量模型。不接时没配 embedding 就没有语义检索。
func (r *Runtime) SetLocalEmbedder(embedder LocalEmbedder) {
	r.mu.Lock()
	r.localEmbedder = embedder
	r.mu.Unlock()
}

func (r *Runtime) messageVectorStore() MessageHistoryVectorStore {
	r.mu.RLock()
	store := r.messageStore
	r.mu.RUnlock()
	vectorStore, ok := store.(MessageHistoryVectorStore)
	if !ok {
		return nil
	}
	return vectorStore
}

// enqueueSemanticIndex 把一条已落库的消息投给后台向量化。普通消息在队列满时
// 直接丢弃；编辑不能丢 tombstone，因此会等待队列接收。
func (r *Runtime) enqueueSemanticIndex(event MessageEvent) {
	r.enqueueSemanticIndexForSession(event, sessionKey(event))
}

// enqueueSemanticIndexForSession lets durable edit handling use the session of
// the row it actually refreshed. That matters for legacy rows whose stored
// session predates ContextNamespace: invalidating the live session would leave
// an older in-flight vector able to recreate the legacy row's stale embedding.
func (r *Runtime) enqueueSemanticIndexForSession(event MessageEvent, session string) {
	// 戳一戳、赞踩反馈没有可检索的内容，正文只是一句固定的旁白。
	if strings.TrimSpace(event.MessageID) == "" || event.Kind == EventKindNotice || isPokeHistoryEvent(event) || isQQFeedbackHistoryEvent(event) {
		return
	}
	session = strings.TrimSpace(session)
	if session == "" {
		session = sessionKey(event)
	}
	store := r.messageVectorStore()
	if store == nil {
		return
	}
	item := semanticIndexItem{
		session:    session,
		messageID:  event.MessageID,
		invalidate: event.Edited && event.EditRefreshOnly,
	}
	botConfig := r.effectiveConfigForEvent(event)
	active := r.semanticSearchActive(botConfig)
	// 已知编辑只刷新历史和词面索引，不触发新的模型调用。语义侧只排一个
	// tombstone；无论新正文长短，都不会为这次 edit 再请求 embedding。
	if !item.invalidate && active && !r.groupDormant(event) && !r.statusCommandActive(event, PlainText(event.Segments)) {
		// 纯图片消息的正文是空的，只有图片描述能代表它。描述是后台异步生成的：
		// 第一次入库时通常还没有，等描述落库后 refreshMessageImageSearchText 会把
		// 这条消息重新排一次索引，那时才真正进向量库。
		lookupCtx, cancel := context.WithTimeout(context.Background(), semanticIndexDescriptionTimeout)
		text := semanticIndexText(lookupCtx, r, event)
		cancel()
		if len([]rune(text)) >= semanticMinTextRunes {
			embedCfg, ok := r.embeddingProviderConfig(botConfig)
			if ok && !r.semanticIndexBreaker.isCoolingDown(semanticBreakerKey(embedCfg), time.Now()) {
				item.text = text
				item.embedding = embedCfg
			}
		}
	}
	// 普通短消息从来没有向量，不必排队。已知消息的编辑无论新正文长短
	// 都必须排 tombstone，清掉旧版本已经生成的向量。
	if item.text == "" && !item.invalidate {
		return
	}
	if item.invalidate {
		if _, ok := store.(messageHistoryVectorDeleteStore); !ok && item.text == "" {
			return
		}
	}
	r.semanticIndexOnce.Do(func() {
		r.semanticIndexQueue = make(chan semanticIndexItem, semanticIndexQueueSize)
		go func() {
			defer recoverGoroutinePanic("semanticSearch.indexer")
			r.runSemanticIndexer()
		}()
	})
	if item.invalidate {
		// 编辑不能像普通消息一样在队列满时丢弃。等出一个位置，才能保证它排在
		// 所有已接收的旧向量任务之后，最终状态一定对应最新正文。
		r.semanticIndexQueue <- item
		return
	}
	select {
	case r.semanticIndexQueue <- item:
	default:
	}
}

// semanticSingleEventText 提取单条消息进向量窗口的文本：正文、引用原文与已缓存的图片/表情包描述。
func semanticSingleEventText(ctx context.Context, r *Runtime, event MessageEvent) string {
	text := strings.TrimSpace(historyPlainText(event))
	if quoted := strings.TrimSpace(quotedPlainText(event.Quoted)); quoted != "" && !strings.Contains(text, quoted) {
		if text == "" {
			text = quoted
		} else {
			text = "引用(" + quoted + ")\n" + text
		}
	}
	descriptions := r.messageImageDescriptionText(ctx, event)
	if descriptions == "" {
		return text
	}
	if text == "" {
		return descriptions
	}
	return text + "\n" + descriptions
}

func semanticWindowLine(text string, event MessageEvent) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if sender := strings.TrimSpace(event.SenderNameOrID()); sender != "" {
		return sender + ": " + text
	}
	return text
}

// semanticIndexText 构建一条消息进向量库时的对话窗口文本：当前消息正文及图片描述达到最低字数时，
// 向前吸收同一会话 30 分钟静默边界内的紧邻对话（最多 8 条、800 字），让提问与简短接话落在同一向量里。
func semanticIndexText(ctx context.Context, r *Runtime, event MessageEvent) string {
	ownText := semanticSingleEventText(ctx, r, event)
	if len([]rune(ownText)) < semanticMinTextRunes || r == nil || event.Time <= 0 {
		return ownText
	}
	history := r.sessionHistory(event)
	if len(history) == 0 {
		return ownText
	}
	currentLine := semanticWindowLine(ownText, event)
	totalRunes := len([]rune(currentLine))
	lines := make([]string, 0, semanticWindowMaxMessages)
	nextTime := event.Time
	for i := len(history) - 1; i >= 0 && len(lines)+1 < semanticWindowMaxMessages; i-- {
		item := history[i]
		if item.MessageID == event.MessageID || item.Kind == EventKindNotice || isPokeHistoryEvent(item) || isQQFeedbackHistoryEvent(item) {
			continue
		}
		if item.Time <= 0 || item.Time > nextTime {
			continue
		}
		if nextTime-item.Time > semanticWindowMaxGapSeconds {
			break
		}
		itemText := semanticSingleEventText(ctx, r, item)
		if itemText == "" {
			continue
		}
		line := semanticWindowLine(itemText, item)
		lineRunes := len([]rune(line))
		if totalRunes+1+lineRunes > semanticWindowMaxRunes {
			break
		}
		lines = append(lines, line)
		totalRunes += 1 + lineRunes
		nextTime = item.Time
	}
	if len(lines) == 0 {
		return ownText
	}
	var builder strings.Builder
	for i := len(lines) - 1; i >= 0; i-- {
		builder.WriteString(lines[i])
		builder.WriteByte('\n')
	}
	builder.WriteString(currentLine)
	return builder.String()
}

// runSemanticIndexer 攒批调用 embedding 接口,把向量写回存储。
func (r *Runtime) runSemanticIndexer() {
	batch := make([]semanticIndexItem, 0, semanticIndexBatchSize)
	timer := time.NewTimer(semanticIndexFlushEvery)
	defer timer.Stop()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		r.flushSemanticIndexBatch(batch)
		batch = batch[:0]
	}
	for {
		select {
		case item, ok := <-r.semanticIndexQueue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, item)
			if len(batch) >= semanticIndexBatchSize {
				flush()
			}
		case <-timer.C:
			flush()
			timer.Reset(semanticIndexFlushEvery)
		}
	}
}

func (r *Runtime) flushSemanticIndexBatch(batch []semanticIndexItem) {
	store := r.messageVectorStore()
	if store == nil {
		return
	}
	// 同一批里可能混着几台机器人的消息，按各自的向量模型分组调用。
	type embedGroup struct {
		cfg     llm.ProviderConfig
		texts   []string
		indexes []int
	}
	var groups []*embedGroup
	groupByKey := map[string]*embedGroup{}
	for index, item := range batch {
		if item.text == "" || strings.TrimSpace(item.embedding.Model) == "" {
			continue
		}
		key := string(item.embedding.Provider) + "\x00" + item.embedding.BaseURL + "\x00" + item.embedding.APIKey + "\x00" + item.embedding.Model
		group := groupByKey[key]
		if group == nil {
			group = &embedGroup{cfg: item.embedding}
			groupByKey[key] = group
			groups = append(groups, group)
		}
		group.texts = append(group.texts, item.text)
		group.indexes = append(group.indexes, index)
	}

	vectorsByItem := make(map[int][]float32, len(batch))
	for _, group := range groups {
		breakerKey := semanticBreakerKey(group.cfg)
		if !r.semanticIndexBreaker.allow(breakerKey, time.Now()) {
			continue
		}
		vectors, err := r.embedTextsWithRetry(group.cfg, group.texts)
		r.semanticIndexBreaker.record(breakerKey, err == nil && len(vectors) == len(group.texts), time.Now())
		if err != nil {
			log.Printf("semantic index embed failed (%d items dropped): %v", len(group.texts), err)
			r.recordBackgroundFailure("semantic_index_failed", "语义检索的向量生成失败，这批消息以后按语义搜不到", "", err,
				map[string]any{"dropped": len(group.texts), "model": group.cfg.Model})
		} else if len(vectors) == len(group.texts) {
			for index, vector := range vectors {
				vectorsByItem[group.indexes[index]] = vector
			}
		}
	}

	// embedding 可能吃满自己的超时，删除旧向量不能复用那个已取消的 ctx。
	// 按原始队列顺序执行 save/delete/save，才能让同批里的编辑覆盖旧任务。
	writeCtx, cancel := context.WithTimeout(context.Background(), semanticIndexTimeout)
	defer cancel()
	deleteStore, _ := store.(messageHistoryVectorDeleteStore)
	for index, item := range batch {
		if item.invalidate && deleteStore != nil {
			if err := deleteStore.DeleteMessageEventVector(writeCtx, item.session, item.messageID); err != nil {
				log.Printf("semantic index invalidate failed: %v", err)
				r.recordBackgroundFailure("semantic_index_failed", "语义检索的旧向量删除失败", "semantic_index_delete_failed", err,
					map[string]any{"message_id": item.messageID})
			}
		}
		vector, ok := vectorsByItem[index]
		if !ok {
			continue
		}
		if err := store.SaveMessageEventVector(writeCtx, item.session, item.messageID, item.embedding.Model, vector); err != nil {
			log.Printf("semantic index save failed: %v", err)
			r.recordBackgroundFailure("semantic_index_failed", "语义检索的向量写入失败，这条消息以后按语义搜不到", "semantic_index_save_failed", err,
				map[string]any{"message_id": item.messageID, "model": item.embedding.Model})
		}
	}
}

var semanticIndexRetryBackoffs = []time.Duration{time.Second, 3 * time.Second}

func isRetryableSemanticEmbedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{
		"429", "resource exhausted", "rate limit", "too many requests",
		"502", "503", "504", "overloaded", "unavailable",
		"tls handshake timeout", "unexpected eof", "eof", "connection reset", "broken pipe", "timeout",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func (r *Runtime) embedTextsWithRetry(cfg llm.ProviderConfig, texts []string) ([][]float32, error) {
	fn := r.embedTextsFunc()
	var vectors [][]float32
	var err error
	for attempt := 0; ; attempt++ {
		embedCtx, cancel := context.WithTimeout(context.Background(), semanticIndexTimeout)
		embedCtx = withLLMUsagePurpose(embedCtx, "semantic_index")
		vectors, err = fn(embedCtx, cfg, texts)
		cancel()
		if err == nil || attempt >= len(semanticIndexRetryBackoffs) || !isRetryableSemanticEmbedError(err) {
			return vectors, err
		}
		delay := semanticIndexRetryBackoffs[attempt]
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		<-timer.C
	}
}

func (r *Runtime) embedTextsFunc() func(context.Context, llm.ProviderConfig, []string) ([][]float32, error) {
	if r.embedTexts != nil {
		return r.embedTexts
	}
	return func(ctx context.Context, cfg llm.ProviderConfig, texts []string) ([][]float32, error) {
		if cfg.Provider == builtinEmbeddingProvider {
			r.mu.RLock()
			embedder := r.localEmbedder
			r.mu.RUnlock()
			if embedder == nil {
				return nil, errors.New("内置向量模型没有接上")
			}
			return embedder.Embed(ctx, texts)
		}
		started := time.Now()
		// embedding 也占着同一份供应商配额，并发计数和下面的用量记账一样要在这里补。
		release := r.llmConcurrency.begin(string(cfg.Provider), cfg.Model, started)
		vectors, usage, err := llm.EmbedTextsWithUsage(ctx, cfg, texts)
		release()
		if err == nil {
			// embedding 不走文本 provider 链，装饰器记不到，在这里补记。
			var event MessageEvent
			if state := llmUsageFromContext(ctx); state != nil {
				event = state.event
			}
			r.recordLLMUsage(ctx, event, cfg.Provider, cfg.Model, usage, llmCallPurpose(ctx), time.Since(started), 0)
		}
		return vectors, err
	}
}

// semanticSearchEvents 把查询转成向量后按相似度召回历史消息。
// 任一环节失败都返回 nil,调用方只用词面结果。
func (r *Runtime) semanticSearchEvents(ctx context.Context, event MessageEvent, query string, fromTime, throughTime int64, crossSession bool, extraPrefixes []string) []MessageEvent {
	botConfig := r.effectiveConfigForEvent(event)
	if !r.semanticSearchActive(botConfig) {
		return nil
	}
	store := r.messageVectorStore()
	if store == nil {
		return nil
	}
	cfg, ok := r.embeddingProviderConfig(botConfig)
	if !ok {
		return nil
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	embedCtx, cancel := context.WithTimeout(ctx, semanticQueryTimeout)
	embedCtx = withLLMUsagePurpose(withLLMUsageContext(embedCtx, event), "semantic_search")
	vector, err := r.embedQueryText(embedCtx, cfg, query)
	cancel()
	if err != nil {
		return nil
	}
	matched, err := store.SearchMessageEventsByVector(ctx, MessageHistoryVectorQuery{
		Session:              sessionKey(event),
		SessionPrefix:        groupHistorySessionPrefix(event),
		Vector:               vector,
		Model:                cfg.Model,
		FromTime:             fromTime,
		ThroughTime:          throughTime,
		Limit:                semanticSearchOverfetch,
		CrossSession:         crossSession,
		ExtraSessionPrefixes: extraPrefixes,
	})
	if err != nil {
		return nil
	}
	return matched
}

// mergeSearchResultsRRF 用 Reciprocal Rank Fusion 融合词面与语义两路结果:
// 每条消息的得分是它在各路排名的 1/(60+rank) 之和,两路都靠前的排最前。
// 60 是 RRF 的常用平滑常数,防止单路第一名碾压另一路的稳定命中。
func mergeSearchResultsRRF(keyword, semantic []MessageEvent, limit int) []MessageEvent {
	if len(semantic) == 0 {
		if limit > 0 && len(keyword) > limit {
			return keyword[:limit]
		}
		return keyword
	}
	type entry struct {
		event MessageEvent
		score float64
	}
	key := func(event MessageEvent) string {
		if id := strings.TrimSpace(event.MessageID); id != "" {
			return event.GroupID + ":" + id
		}
		return event.GroupID + ":" + event.UserID + ":" + historyPlainText(event)
	}
	merged := make(map[string]*entry, len(keyword)+len(semantic))
	order := make([]string, 0, len(keyword)+len(semantic))
	accumulate := func(events []MessageEvent) {
		for rank, event := range events {
			id := key(event)
			item, ok := merged[id]
			if !ok {
				item = &entry{event: event}
				merged[id] = item
				order = append(order, id)
			}
			item.score += 1.0 / float64(60+rank+1)
		}
	}
	accumulate(keyword)
	accumulate(semantic)
	results := make([]MessageEvent, 0, len(order))
	for _, id := range order {
		results = append(results, merged[id].event)
	}
	sortStableByScore(results, func(event MessageEvent) float64 { return merged[key(event)].score })
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results
}

func sortStableByScore(events []MessageEvent, score func(MessageEvent) float64) {
	for left := 1; left < len(events); left++ {
		for right := left; right > 0 && score(events[right]) > score(events[right-1]); right-- {
			events[right], events[right-1] = events[right-1], events[right]
		}
	}
}
