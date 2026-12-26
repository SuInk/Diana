// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// 更早原话召回：每轮回复前，拿当前消息去向量库里找本群已经滑出最近消息窗口的相关
// 原话，连同前后几条一起放进上下文。
//
// 滑出窗口的聊天以前只剩两条路回来：做梦写成的摘要（按字面命中才进记忆线索），和模型
// 自己想到去 search 翻。12-10 生产里有人上午说要把投影幕布扛上 15 楼，下午说「扛上来
// 了」「投影仪也到了」，两条路都没走通，模型把扛上楼的东西认成了投影仪。向量索引里
// 那几句原话一直都在。
const (
	// 只在最近消息窗口之前再取这么多条做向量比较。低频会话也能找回几个月前的
	// 原话，高频会话在缓存未就绪时不用读完整个会话的向量。
	earlierRecallMessageLimit = 20_000
	// earlierRecallBurstWindow / earlierRecallBurstMax：同一个人在这段时间里连发的几条
	// 并进查询。只拿最后一条查，「投影仪也到了」在生产回放里查出来全是噪声；带上前面
	// 的「扛着爬了15楼」，早上那段对话排到了第一。
	earlierRecallBurstWindow = 5 * time.Minute
	earlierRecallBurstMax    = 4
	// earlierRecallCandidates 是取回来估噪声的候选数。
	earlierRecallCandidates = 40
	// earlierRecallMinCandidates：候选太少时估不出噪声水平，不召回。
	earlierRecallMinCandidates = 8
	// earlierRecallMargin 是命中要比候选的中位数高出多少才算数。不用固定分数线：同一个
	// 向量模型里，无关的「今天晚上吃什么好」最高也有 0.585，真正相关的是 0.73，而中位数
	// 分别在 0.55 和 0.62 上下；换个向量模型，分数整体平移，差值还站得住。
	earlierRecallMargin = 0.06
	// earlierRecallAnchors 是最多取几处命中，每处再带前后文。
	earlierRecallAnchors = 2
	// earlierRecallNeighborSpan / earlierRecallNeighbors：命中前后这段时间里各带几条。
	// 单独一句「吊不进去」看不懂，前后几条才说得清在吊什么。
	earlierRecallNeighborSpan = 3 * time.Minute
	earlierRecallNeighbors    = 3
	// earlierRecallMaxLines 是整块最多几行。
	earlierRecallMaxLines = 12
)

const earlierRecallPromptPrefix = "<earlier_messages>\n本会话更早的相关片段，按时间排列。只凭片段不能断定谁从哪天开始、第一次或从没说过。问到时间可按账号查原话，区分本会话和别处，只说查到的记录。\n"

const earlierRecallPromptSuffix = "</earlier_messages>"

// earlierRecallNoisePattern 去掉链接和 CQ 码再数字数：只有链接或表情的消息跟什么都像。
var earlierRecallNoisePattern = regexp.MustCompile(`https?://\S+|\[CQ:[^\]]*\]`)

type earlierRecallWindowStore interface {
	RecentMessageWindowStart(ctx context.Context, session string, from, through int64, limit int) (int64, error)
}

// earlierHistoryRecall 返回要补进上下文的更早原话，按时间排好。history 是本轮的
// 最近消息窗口：只在它最早那条之前找，窗口里的模型本来就看得到。
func (r *Runtime) earlierHistoryRecall(ctx context.Context, event MessageEvent, queryText string, history []MessageEvent) []MessageEvent {
	if event.Kind != EventKindGroup && event.Kind != EventKindPrivate {
		return nil
	}
	cfg := r.effectiveConfigForEvent(event)
	if !r.semanticSearchActive(cfg) {
		return nil
	}
	hitStore, ok := r.messageVectorStore().(MessageHistoryVectorHitStore)
	if !ok {
		return nil
	}
	embedding, ok := r.embeddingProviderConfig(cfg)
	if !ok {
		return nil
	}
	query := earlierRecallQuery(event, queryText, history, cfg)
	if query == "" {
		return nil
	}
	current := event.Time
	if current <= 0 {
		current = r.clock().Unix()
	}
	through := current - 1
	if len(history) > 0 && history[0].Time > 0 && history[0].Time <= through {
		through = history[0].Time - 1
	}
	session := sessionKey(event)
	var from int64
	if resets, ok := hitStore.(contextResetTimeReader); ok {
		at, err := resets.ContextResetAt(ctx, session)
		if err != nil {
			return nil
		}
		if !at.IsZero() {
			from = at.Unix() + 1
		}
	}
	if through < from || through <= 0 {
		return nil
	}
	if windows, ok := hitStore.(earlierRecallWindowStore); ok {
		start, err := windows.RecentMessageWindowStart(ctx, session, from, through, earlierRecallMessageLimit)
		if err != nil {
			return nil
		}
		from = max(from, start)
	}

	embedCtx, cancel := context.WithTimeout(ctx, semanticQueryTimeout)
	embedCtx = withLLMUsagePurpose(withLLMUsageContext(embedCtx, event), "earlier_recall")
	vector, err := r.embedQueryText(embedCtx, embedding, query)
	cancel()
	if err != nil {
		return nil
	}
	hits, err := hitStore.SearchMessageEventVectorHits(ctx, MessageHistoryVectorQuery{
		Session:     session,
		Vector:      vector,
		Model:       embedding.Model,
		FromTime:    from,
		ThroughTime: through,
		Limit:       earlierRecallCandidates,
	})
	if err != nil {
		return nil
	}
	anchors := earlierRecallAnchorHits(hits, event, current)
	if len(anchors) == 0 {
		return nil
	}
	if search, ok := hitStore.(MessageHistorySearchStore); ok {
		earlierRecallResolveNamesake(ctx, search, event, anchors, from, through)
	}
	timeline, _ := hitStore.(MessageTimelineStore)
	return earlierRecallWithNeighbors(ctx, timeline, session, anchors, from, through, current, query)
}

func earlierRecallNamesake(event, item MessageEvent) bool {
	name := strings.TrimSpace(event.SenderName)
	return event.Kind == EventKindGroup && name != "" && event.UserID != "" && item.UserID != "" &&
		!item.Outbound && item.UserID != event.UserID && strings.EqualFold(name, strings.TrimSpace(item.SenderName))
}

// 同名的旧发言可能恰好有向量而本人的没有。只在这种冲突下按账号补查一次，
// 用本人也说过的共同词确认正文，不能拿引用、昵称或图片描述的命中顶替发言。
func earlierRecallResolveNamesake(ctx context.Context, search MessageHistorySearchStore, event MessageEvent, anchors []MessageVectorHit, from, through int64) {
	if event.Quoted != nil {
		return
	}
	for i, anchor := range anchors {
		if !earlierRecallNamesake(event, anchor.Event) {
			continue
		}
		var shared []string
		old := strings.ToLower(historyPlainText(anchor.Event))
		for _, term := range structuredMemorySearchTerms(historyPlainText(event), 24) {
			if strings.Contains(old, term) {
				shared = append(shared, term)
			}
		}
		if len(shared) < 2 {
			continue
		}
		session := sessionKey(event)
		load, cancel := context.WithTimeout(ctx, memoryCueFetchTimeout)
		items, _, err := search.SearchMessageEvents(load, MessageHistorySearchQuery{
			Session: session, SenderUserIDs: []string{event.UserID}, Text: strings.Join(shared, " "),
			FromTime: from, ThroughTime: through, Sort: "newest", Limit: 12,
		})
		cancel()
		if err != nil {
			return
		}
		for _, item := range items {
			if item.Kind != EventKindGroup || item.UserID != event.UserID || item.Outbound || item.EditRefreshOnly || !samePromptGroupScope(event, item) ||
				item.Time < from || item.Time > through || item.MessageThreadID != event.MessageThreadID || sessionKey(item) != session {
				continue
			}
			text := strings.ToLower(historyPlainText(item))
			matches := 0
			for _, term := range shared {
				if strings.Contains(text, term) {
					matches++
				}
			}
			if matches >= 2 {
				anchors[i] = MessageVectorHit{Event: item}
				return
			}
		}
		return
	}
}

// earlierRecallQuery 是拿去查的文本：当前这条（带引用），前面接上同一个人刚连发的几条。
func earlierRecallQuery(event MessageEvent, queryText string, history []MessageEvent, configs ...BotConfig) string {
	if isPokeHistoryEvent(event) {
		return ""
	}
	var parts []string
	// 引用已明确了指代。其余情况只接上这一轮尚未回复的连续发言。
	if event.Quoted == nil && strings.TrimSpace(event.UserID) != "" && event.Time > 0 {
		earlier := event.carryOver
		if !event.carryOverSet {
			earlier = pendingEarlierMessages(history, event, earlierRecallBurstMax, configs...)
		}
		for _, item := range earlier[max(0, len(earlier)-earlierRecallBurstMax):] {
			if item.Time <= 0 || item.Time > event.Time || event.Time-item.Time > int64(earlierRecallBurstWindow/time.Second) || item.MessageThreadID != event.MessageThreadID {
				parts = nil
				continue
			}
			if text := strings.TrimSpace(memoryRetrievalText(item, historyPlainText(item))); text != "" {
				parts = append(parts, text)
			}
		}
	}
	if current := strings.TrimSpace(memoryRetrievalText(event, queryText)); current != "" {
		parts = append(parts, current)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// earlierRecallAnchorHits 挑出明显高出噪声的命中：先剔掉没有实际内容的（纯表情、纯链接、
// 一两个字），用剩下的中位数当噪声水平，高出 earlierRecallMargin 的取前几个。
func earlierRecallAnchorHits(hits []MessageVectorHit, event MessageEvent, current int64) []MessageVectorHit {
	content := make([]MessageVectorHit, 0, len(hits))
	for _, hit := range hits {
		if hit.Event.MessageThreadID == event.MessageThreadID && earlierRecallHasContent(hit.Event) {
			content = append(content, hit)
		}
	}
	if len(content) < earlierRecallMinCandidates {
		return nil
	}
	sort.SliceStable(content, func(left, right int) bool { return content[left].Score > content[right].Score })
	median := content[len(content)/2].Score
	if len(content)%2 == 0 {
		median = (content[len(content)/2-1].Score + median) / 2
	}
	// 先用原始相似度过噪声线。只给过线的候选排序，身份和新近程度各最多加
	// 半个、四分之一个噪声间距，不能把无关的本人发言提上来。一天后时间加分减半。
	n := sort.Search(len(content), func(i int) bool { return content[i].Score < median+earlierRecallMargin })
	eligible := content[:n]
	sender := strings.TrimSpace(event.UserID)
	rank := func(hit MessageVectorHit) float64 {
		ageDays := float64(max(0, current-hit.Event.Time)) / (24 * time.Hour).Seconds()
		score := hit.Score + earlierRecallMargin/4/(1+ageDays)
		if sender != "" && !hit.Event.Outbound && historySenderUserID(hit.Event) == sender {
			score += earlierRecallMargin / 2
		}
		return score
	}
	sort.SliceStable(eligible, func(i, j int) bool { return rank(eligible[i]) > rank(eligible[j]) })
	return eligible[:min(len(eligible), earlierRecallAnchors)]
}

// earlierRecallHasContent 判断一条消息有没有能比较的文字：去掉链接和 CQ 码后至少三个字。
func earlierRecallHasContent(event MessageEvent) bool {
	text := earlierRecallNoisePattern.ReplaceAllString(historyPlainText(event), " ")
	letters := 0
	for _, char := range text {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			letters++
			if letters >= 3 {
				return true
			}
		}
	}
	return false
}

// earlierRecallWithNeighbors 给每处命中带上前后几条，去重后按时间排好。拿不到时间线
// 时只放命中本身。through 之后的是最近消息窗口里的，不重复带。
func earlierRecallWithNeighbors(ctx context.Context, timeline MessageTimelineStore, session string, anchors []MessageVectorHit, from, through, current int64, query string) []MessageEvent {
	seen := map[string]bool{}
	var out []MessageEvent
	add := func(item MessageEvent) {
		key := messageHistoryDedupeKey(item)
		if key == "" || seen[key] || item.Time < from || item.Time > through {
			return
		}
		seen[key] = true
		out = append(out, item)
	}
	terms := analyzeStructuredMemoryQuery(earlierRecallNoisePattern.ReplaceAllString(query, " "))
	span := int64(earlierRecallNeighborSpan / time.Second)
	for _, anchor := range anchors {
		var around []MessageEvent
		if timeline != nil && anchor.Event.Time > 0 {
			loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			around, _ = timeline.ListMessageEventsBetween(loadCtx, session, max(from, anchor.Event.Time-span), min(anchor.Event.Time+span, through))
			cancel()
		}
		position := -1
		anchorKey := messageHistoryDedupeKey(anchor.Event)
		for index, item := range around {
			if messageHistoryDedupeKey(item) == anchorKey {
				position = index
				break
			}
		}
		block := []MessageEvent{anchor.Event}
		if position >= 0 {
			start := max(0, position-earlierRecallNeighbors)
			end := min(len(around), position+earlierRecallNeighbors+1)
			block = around[start:end]
		}
		// 时间相邻不代表在聊同一件事。先隔离话题串，再保留命中、同人补充、
		// 直接引用以及和查询有共同词的发言。隔日片段仍需有文字证据。
		thread := block[:0:0]
		for _, item := range block {
			if item.MessageThreadID == anchor.Event.MessageThreadID {
				thread = append(thread, item)
			}
		}
		keep := make([]bool, len(thread))
		matched := false
		for index, item := range thread {
			topic := earlierRecallSharesTerm(terms, item)
			matched = matched || topic
			keep[index] = topic || messageHistoryDedupeKey(item) == anchorKey ||
				(item.UserID != "" && item.UserID == anchor.Event.UserID) ||
				(item.MessageID != "" && item.MessageID == quotedMessageID(anchor.Event.Quoted)) ||
				(anchor.Event.MessageID != "" && anchor.Event.MessageID == quotedMessageID(item.Quoted))
		}
		if current-anchor.Event.Time > int64(24*time.Hour/time.Second) && !matched {
			continue
		}
		earlierRecallKeepExchanges(thread, keep)
		for index, item := range thread {
			if keep[index] {
				add(item)
			}
		}
	}
	sort.SliceStable(out, func(left, right int) bool { return out[left].Time < out[right].Time })
	if len(out) > earlierRecallMaxLines {
		out = out[len(out)-earlierRecallMaxLines:]
	}
	return out
}

// earlierRecallKeepExchanges 把留下的发言和机器人对它的回话配成一来一回：别人的一句
// 带上机器人随后的第一句回话（中间那人没再开口），机器人的一句带上它前面紧挨着的
// 别人那句。12-14 生产只召回了「我决定了 熬通宵然后去吃早餐」这一句，机器人当时的回话
// 没跟着回来，模型把这件事和别处的「你主人…」拼到了主人头上。
func earlierRecallKeepExchanges(thread []MessageEvent, keep []bool) {
	picked := append([]bool(nil), keep...)
	for index, item := range thread {
		if !picked[index] {
			continue
		}
		if historySenderRole(item) == "bot" {
			if index > 0 && historySenderRole(thread[index-1]) != "bot" {
				keep[index-1] = true
			}
			continue
		}
		for next := index + 1; next < len(thread); next++ {
			if historySenderRole(thread[next]) == "bot" {
				keep[next] = true
				break
			}
			if thread[next].UserID == item.UserID {
				break
			}
		}
	}
}

func earlierRecallSharesTerm(query structuredMemoryQueryAnalysis, event MessageEvent) bool {
	text := earlierRecallNoisePattern.ReplaceAllString(historyPlainText(event), " ")
	text = memoryRetrievalMarkerPattern.ReplaceAllString(text, " ")
	for term := range structuredMemoryMatchedTerms(text, query.terms) {
		if !structuredMemorySingleRuneTerm(term) {
			return true
		}
	}
	return false
}

// renderEarlierHistoryRecall 把召回的原话写成和最近消息同样格式的行。每条消息都在身份
// 隐私代理里登记，消息号和账号跟历史一样换成别名。
func renderEarlierHistoryRecall(ctx context.Context, current MessageEvent, cfg BotConfig, events []MessageEvent) string {
	if len(events) == 0 {
		return ""
	}
	scope := identityPrivacyScopeFromContext(ctx)
	var lines []string
	for _, item := range events {
		if scope != nil {
			scope.registerEvent(item)
		}
		if line := strings.TrimSpace(historyPromptTextAt(item, current.Time, cfg)); line != "" {
			if earlierRecallNamesake(current, item) {
				if prefix := historyLinePrefix(item); strings.HasPrefix(line, prefix) {
					line = prefix + "[与当前发言人同名，账号不同] " + strings.TrimPrefix(line, prefix)
				}
			}
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return earlierRecallPromptPrefix + strings.Join(lines, "\n") + "\n" + earlierRecallPromptSuffix
}
