// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// earlierRecallStore 是只给更早原话召回用的消息库：向量命中按给定分数返回，时间线按秒区间取。
type earlierRecallStore struct {
	windowStart int64
	windowLimit int
	searchQuery MessageHistorySearchQuery
	results     []MessageEvent
	resetAt     time.Time
	hits        []MessageVectorHit
	timeline    []MessageEvent
	query       MessageHistoryVectorQuery
	calls       int
}

func (s *earlierRecallStore) RecentMessageWindowStart(_ context.Context, _ string, from, _ int64, limit int) (int64, error) {
	s.windowLimit = limit
	return max(s.windowStart, from), nil
}

func (s *earlierRecallStore) SearchMessageEvents(_ context.Context, q MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.searchQuery = q
	return s.results, len(s.results), nil
}

func (s *earlierRecallStore) ContextResetAt(context.Context, string) (time.Time, error) {
	return s.resetAt, nil
}

func (s *earlierRecallStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (s *earlierRecallStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *earlierRecallStore) SaveMessageEventVector(context.Context, string, string, string, []float32) error {
	return nil
}

func (s *earlierRecallStore) SearchMessageEventsByVector(context.Context, MessageHistoryVectorQuery) ([]MessageEvent, error) {
	return nil, nil
}

func (s *earlierRecallStore) SearchMessageEventVectorHits(_ context.Context, query MessageHistoryVectorQuery) ([]MessageVectorHit, error) {
	s.calls++
	s.query = query
	return append([]MessageVectorHit(nil), s.hits...), nil
}

func (s *earlierRecallStore) ListMessageEventsBetween(_ context.Context, _ string, fromTime, throughTime int64) ([]MessageEvent, error) {
	var out []MessageEvent
	for _, item := range s.timeline {
		if item.Time >= fromTime && item.Time <= throughTime {
			out = append(out, item)
		}
	}
	return out, nil
}

func newEarlierRecallRuntime(t *testing.T, enabled bool, store *earlierRecallStore, embedded *[]string) *Runtime {
	t.Helper()
	profiles := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "chat", Name: "chat", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-x", APIKey: "k"}},
			{ID: "embed", Name: "embed", Group: llm.GroupEmbedding, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "embed-v1", APIKey: "k"}},
		},
	}}
	runtime := NewRuntime(BotConfig{SemanticSearchEnabled: boolPointer(enabled)}, nilChannel{}, NewPluginManager(), profiles, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	runtime.embedTexts = func(_ context.Context, _ llm.ProviderConfig, texts []string) ([][]float32, error) {
		*embedded = append(*embedded, texts...)
		vectors := make([][]float32, len(texts))
		for index := range vectors {
			vectors[index] = []float32{1, 0}
		}
		return vectors, nil
	}
	return runtime
}

// noiseHits 是一批有内容、但和当前消息没关系的命中，分数挤在一起。
func noiseHits(count int, score float64) []MessageVectorHit {
	hits := make([]MessageVectorHit, count)
	for index := range hits {
		hits[index] = MessageVectorHit{
			Event: semanticTestEvent(int64(100+index), fmt.Sprintf("noise-%d", index), fmt.Sprintf("随便聊聊第%d句话", index)),
			Score: score - float64(index)*0.002,
		}
	}
	return hits
}

// 上午有人说要把投影幕布扛上 15 楼，下午连发「扛上来了」「扛着爬了15楼」「投影仪也到了」：
// 那段已经滑出最近消息窗口，向量里明显比噪声高的那句连同前后几条要补回来。
func TestEarlierHistoryRecallBringsBackRelatedEarlierMessages(t *testing.T) {
	anchor := semanticTestEvent(500, "m-anchor", "吊不进去")
	store := &earlierRecallStore{
		hits: append([]MessageVectorHit{
			// 纯表情和纯链接跟什么都像，分数再高也不算命中，也不拉高噪声水平。
			{Event: semanticTestEvent(300, "face", "[CQ:face,id=351]"), Score: 0.80},
			{Event: semanticTestEvent(310, "link", "https://example.com/t/1"), Score: 0.79},
			{Event: anchor, Score: 0.73},
		}, noiseHits(12, 0.64)...),
		timeline: []MessageEvent{
			semanticTestEvent(470, "m-1", "这是投影幕布"),
			semanticTestEvent(480, "m-2", "我家住在15楼"),
			semanticTestEvent(490, "m-3", "问问物业有没有"),
			anchor,
			semanticTestEvent(510, "m-5", "外包 ("),
			semanticTestEvent(900, "m-late", "窗口里的消息"),
		},
	}
	var embedded []string
	runtime := newEarlierRecallRuntime(t, true, store, &embedded)
	history := []MessageEvent{
		semanticTestEvent(900, "m-late", "窗口里的消息"),
		semanticTestEvent(1000, "b-1", "扛上来了"),
		semanticTestEvent(1010, "b-2", "扛着爬了15楼"),
	}
	event := semanticTestEvent(1020, "current", "投影仪也到了")

	recalled := runtime.earlierHistoryRecall(context.Background(), event, "投影仪也到了", history)

	if len(embedded) != 1 || !strings.Contains(embedded[0], "扛着爬了15楼") || !strings.Contains(embedded[0], "投影仪也到了") {
		t.Fatalf("the query should carry the sender's burst, got %q", embedded)
	}
	if store.query.ThroughTime != 899 || store.query.Model != "embed-v1" {
		t.Fatalf("search should stop before the recent window: %+v", store.query)
	}
	var texts []string
	for _, item := range recalled {
		texts = append(texts, historyPlainText(item))
	}
	got := strings.Join(texts, "|")
	if got != "这是投影幕布|我家住在15楼|问问物业有没有|吊不进去|外包 (" {
		t.Fatalf("recalled = %q", got)
	}

	rendered := renderEarlierHistoryRecall(context.Background(), event, BotConfig{}, recalled)
	if !strings.HasPrefix(rendered, earlierRecallPromptPrefix) || !strings.Contains(rendered, "甲（u1）: 这是投影幕布") || !strings.HasSuffix(rendered, earlierRecallPromptSuffix) {
		t.Fatalf("rendered block = %s", rendered)
	}
}

// 没有哪条明显高出噪声时什么都不带：分数都挤在一起，说明没找到相关的。
func TestEarlierHistoryRecallSkipsWhenNothingStandsOut(t *testing.T) {
	store := &earlierRecallStore{hits: noiseHits(20, 0.585)}
	var embedded []string
	runtime := newEarlierRecallRuntime(t, true, store, &embedded)
	event := semanticTestEvent(1020, "current", "今天晚上吃什么好")

	if recalled := runtime.earlierHistoryRecall(context.Background(), event, "今天晚上吃什么好", nil); len(recalled) != 0 {
		t.Fatalf("noise should not be recalled: %#v", recalled)
	}
}

// 没开语义检索的机器人不多花这次 embedding。
func TestEarlierHistoryRecallNeedsSemanticSearch(t *testing.T) {
	store := &earlierRecallStore{hits: noiseHits(20, 0.9)}
	var embedded []string
	runtime := newEarlierRecallRuntime(t, false, store, &embedded)
	event := semanticTestEvent(1020, "current", "投影仪也到了")

	if recalled := runtime.earlierHistoryRecall(context.Background(), event, "投影仪也到了", nil); len(recalled) != 0 || len(embedded) != 0 || store.calls != 0 {
		t.Fatalf("recall must stay off without semantic search: recalled=%d embedded=%d calls=%d", len(recalled), len(embedded), store.calls)
	}
}

func TestEarlierRecallUsesMessageWindowAndRespectsReset(t *testing.T) {
	anchor := semanticTestEvent(500, "anchor", "读书会定在东楼")
	before := semanticTestEvent(480, "before", "读书会旧安排")
	store := &earlierRecallStore{
		hits:     append(noiseHits(12, 0.6), MessageVectorHit{Event: anchor, Score: 0.85}),
		timeline: []MessageEvent{before, anchor},
	}
	var embedded []string
	r := newEarlierRecallRuntime(t, true, store, &embedded)
	now := semanticTestEvent(90*86400, "now", "读书会在哪")
	history := []MessageEvent{semanticTestEvent(now.Time-30, "recent", "最近的聊天")}
	recall := func() []MessageEvent {
		return r.earlierHistoryRecall(context.Background(), now, now.RawMessage, history)
	}
	if got := recall(); len(got) != 2 || got[1].MessageID != "anchor" || store.query.FromTime != 0 ||
		store.query.ThroughTime != history[0].Time-1 || store.windowLimit != 20_000 || store.query.Limit != 40 {
		t.Fatalf("低频会话应能取到几个月前的原话：%+v，查询 %+v", got, store.query)
	}
	store.resetAt = time.Unix(490, 0)
	if got := recall(); len(got) != 1 || got[0].MessageID != "anchor" || store.query.FromTime != 491 {
		t.Fatalf("前后文越过重置边界：%+v，查询 %+v", got, store.query)
	}
	store.resetAt = time.Unix(now.Time-20, 0)
	if got := recall(); len(got) != 0 || store.calls != 2 || len(embedded) != 2 {
		t.Fatalf("重置后没有窗口外消息，不应检索：%+v", got)
	}
}

func TestEarlierRecallChecksNamesakeAgainstUnindexedOriginal(t *testing.T) {
	current := semanticTestEvent(90*86400, "now", "薄荷海盐饼干")
	current.SenderName = "Blue Fox"
	other := semanticTestEvent(700, "other", "薄荷饼干是这个")
	other.SenderName, other.UserID = "Blue fox", "u2"
	mine := semanticTestEvent(500, "mine", "薄荷饼干")
	before := semanticTestEvent(300, "before", "薄荷饼干")
	differentThread := semanticTestEvent(600, "thread", "薄荷饼干")
	differentThread.MessageThreadID = "elsewhere"
	quoted := semanticTestEvent(650, "quote", "饼干在哪里")
	quoted.Quoted = &QuotedMessage{RawMessage: "薄荷饼干"}
	store := &earlierRecallStore{
		windowStart: 400,
		hits:        append(noiseHits(12, 0.60), MessageVectorHit{Event: other, Score: 0.86}),
		results:     []MessageEvent{other, quoted, differentThread, before, mine},
	}
	var embedded []string
	r := newEarlierRecallRuntime(t, true, store, &embedded)
	recall := func() []MessageEvent {
		return r.earlierHistoryRecall(context.Background(), current, current.RawMessage, nil)
	}
	got := recall()
	q := store.searchQuery
	if len(got) != 1 || got[0].MessageID != mine.MessageID || q.Session != sessionKey(current) || q.CrossSession ||
		len(q.SenderUserIDs) != 1 || q.SenderUserIDs[0] != current.UserID || q.FromTime != 400 || q.ThroughTime != current.Time-1 ||
		store.query.FromTime != q.FromTime || !strings.Contains(q.Text, "薄荷") || !strings.Contains(q.Text, "饼干") {
		t.Fatalf("补查应只取窗口内本人的原话：%+v，查询 %+v", got, q)
	}
	store.results = nil
	got = recall()
	rendered := renderEarlierHistoryRecall(context.Background(), current, BotConfig{}, got)
	if !strings.Contains(rendered, "[与当前发言人同名，账号不同]") || !strings.Contains(rendered, other.RawMessage) {
		t.Fatalf("补查无结果时保留并标明其他账号：%s", rendered)
	}
	current.SenderName = "不重名"
	store.searchQuery = MessageHistorySearchQuery{}
	if got = recall(); len(got) != 1 || store.searchQuery.Session != "" {
		t.Fatalf("没有同名冲突不补查：%+v", store.searchQuery)
	}
}

func TestEarlierRecallRanksRelevantHitsByAccountAndAge(t *testing.T) {
	now := semanticTestEvent(90*86400, "now", "读书会在哪")
	hit := func(id, user string, at int64, score float64) MessageVectorHit {
		event := semanticTestEvent(at, id, "读书会地点")
		event.UserID = user
		return MessageVectorHit{Event: event, Score: score}
	}
	mine := hit("mine", now.UserID, 500, 0.79)
	mine.Event.SenderName = "曾用名"
	other := hit("same-name", "u2", 500, 0.80)
	recent := hit("recent", "u3", now.Time-600, 0.80)
	outbound := hit("outbound", now.UserID, now.Time-600, 0.79)
	outbound.Event.Outbound = true
	hits := append(noiseHits(15, 0.60), other, recent, mine, outbound)
	got := earlierRecallAnchorHits(hits, now, now.Time)
	if len(got) != 2 || got[0].Event.MessageID != "mine" || got[1].Event.MessageID != "recent" || got[0].Score != mine.Score {
		t.Fatalf("同账号和新近消息应在相似度接近时优先，保留原始相似度：%+v", got)
	}
	strong := hit("strong", "u2", 500, 0.92)
	got = earlierRecallAnchorHits(append(hits, strong), now, now.Time)
	if len(got) != 2 || got[0].Event.MessageID != "strong" {
		t.Fatalf("语义明显更相关时应优先：%+v", got)
	}
	weak := hit("weak", now.UserID, now.Time-600, 0.63)
	if got := earlierRecallAnchorHits(append(noiseHits(15, 0.60), weak), now, now.Time); len(got) != 0 {
		t.Fatalf("本人近期消息也必须过原始相似度门槛：%+v", got)
	}
}

func TestEarlierRecallChecksOldBlocksIndependently(t *testing.T) {
	old := semanticTestEvent(1000, "a", "它终于到了")
	other := semanticTestEvent(5000, "b", "今天也终于到了")
	store := &earlierRecallStore{timeline: []MessageEvent{old, semanticTestEvent(1001, "c", "显卡已经签收"), other}}
	anchors := []MessageVectorHit{{Event: old}, {Event: other}}
	for _, tc := range []struct {
		query string
		now   int64
		want  int
	}{
		{"显卡装好了吗", 200000, 2},
		{"编译器兼容吗", 200000, 0},
		{"送到哪了", 6000, 3},
		{"GPU 型号", 200000, 0},
		{"到", 200000, 0},
		{"？", 200000, 0},
		{"到", 6000, 3},
	} {
		got := earlierRecallWithNeighbors(context.Background(), store, "group", anchors, 0, 5500, tc.now, tc.query)
		if len(got) != tc.want {
			t.Fatalf("%q: got %d want %d", tc.query, len(got), tc.want)
		}
	}
	got := earlierRecallWithNeighbors(context.Background(), nil, "group", anchors, 0, 5500, 200000, "终于到了")
	if len(got) != 2 {
		t.Fatalf("without timeline got %d", len(got))
	}
}

func TestEarlierRecallQueryUsesOnlyPendingBurst(t *testing.T) {
	old := semanticTestEvent(93, "a", "上一件事")
	boundary := semanticTestEvent(94, "b", "别人的回复")
	boundary.UserID = "u2"
	prev := semanticTestEvent(95, "c", "我的新问题")
	cur := semanticTestEvent(96, "d", "怎么解决")
	future := semanticTestEvent(97, "e", "后来的补充")
	history := []MessageEvent{old, boundary, prev, cur, future}
	if got := earlierRecallQuery(cur, cur.RawMessage, history); got != "我的新问题\n怎么解决" {
		t.Fatal(got)
	}
	cur.Quoted = &QuotedMessage{MessageID: "q", RawMessage: "引用对象"}
	if got := earlierRecallQuery(cur, cur.RawMessage, history); strings.Contains(got, prev.RawMessage) || !strings.Contains(got, "引用对象") {
		t.Fatal(got)
	}
	cur.Quoted = nil
	cur.carryOverSet = true
	if got := earlierRecallQuery(cur, cur.RawMessage, history); got != cur.RawMessage {
		t.Fatal(got)
	}
}

func TestEarlierRecallConversationEvidence(t *testing.T) {
	anchor := semanticTestEvent(500, "a", "读书会地点定在东楼")
	anchor.Quoted = &QuotedMessage{MessageID: "q"}
	question := semanticTestEvent(498, "q", "地点定了吗")
	noise := semanticTestEvent(499, "b", "我的快递刚到")
	update := semanticTestEvent(501, "c", "改了，最后定在西楼")
	update.Quoted = &QuotedMessage{MessageID: "a"}
	related := semanticTestEvent(502, "d", "读书会我也参加")
	thread := semanticTestEvent(503, "e", "读书会取消了")
	thread.MessageThreadID = "other"
	for _, m := range []*MessageEvent{&question, &noise, &update, &related} {
		m.UserID = "u2"
	}
	store := &earlierRecallStore{
		timeline: []MessageEvent{question, noise, anchor, update, related, thread},
		hits:     append([]MessageVectorHit{{Event: thread, Score: 0.99}, {Event: anchor, Score: 0.86}}, noiseHits(12, 0.62)...),
	}
	var embedded []string
	r := newEarlierRecallRuntime(t, true, store, &embedded)
	event := semanticTestEvent(200000, "now", "读书会在哪")
	got := r.earlierHistoryRecall(context.Background(), event, event.RawMessage, nil)
	var ids []string
	for _, item := range got {
		ids = append(ids, item.MessageID)
	}
	if strings.Join(ids, ",") != "q,a,c,d" || len(embedded) != 1 || store.calls != 1 {
		t.Fatalf("证据顺序 %v，向量请求 %d，检索 %d", ids, len(embedded), store.calls)
	}
}

// 召回的发言带上机器人当时的回话，机器人的回话带上它接的那句；中间插进来的别人不带。
func TestEarlierRecallKeepsExchangeWithBot(t *testing.T) {
	ask := semanticTestEvent(1000, "ask", "我决定了 熬通宵然后去吃早餐接着睡")
	ask.UserID = "error"
	noise := semanticTestEvent(1001, "noise", "今天天气不错")
	noise.UserID = "other"
	reply := semanticTestEvent(1002, "reply", "都六点半了还通宵呀")
	reply.UserID, reply.SelfID = "bot", "bot"
	later := semanticTestEvent(1003, "later", "我先去洗澡")
	later.UserID = "other"
	question := semanticTestEvent(1004, "question", "那周末去哪玩")
	question.UserID = "x"
	answer := semanticTestEvent(1005, "answer", "去海边吧")
	answer.UserID, answer.SelfID = "bot", "bot"
	thread := []MessageEvent{ask, noise, reply, later, question, answer}

	keep := []bool{true, false, false, false, false, true}
	earlierRecallKeepExchanges(thread, keep)
	want := []bool{true, false, true, false, true, true}
	for index := range want {
		if keep[index] != want[index] {
			t.Fatalf("keep = %v, want %v", keep, want)
		}
	}

	// 那人自己又开口了，后面机器人的话就不一定是在回他。
	again := semanticTestEvent(1001, "again", "算了还是睡吧")
	again.UserID = "error"
	keep = []bool{true, false, false}
	earlierRecallKeepExchanges([]MessageEvent{ask, again, reply}, keep)
	if keep[2] {
		t.Fatalf("bot line after the speaker spoke again must not be paired: %v", keep)
	}
}
