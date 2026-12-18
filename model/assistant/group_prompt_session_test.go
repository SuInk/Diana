package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestGroupHistoryDoesNotShrinkAtLegacyMessageThreshold(t *testing.T) {
	setSideHistoryLookback(t, 3)
	r := NewRuntime(BotConfig{ContextSummaryThreshold: 5}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	e := MessageEvent{Kind: EventKindGroup, GroupID: "one", UserID: "member", Time: 1000}
	for i := 0; i < 12; i++ {
		item := e
		item.Time = int64(i + 1)
		item.MessageID = fmt.Sprint(i)
		item.RawMessage = "short public message"
		r.remember(item)
	}
	e.MessageID = "current"
	if history := r.promptContextHistory(e, r.effectiveConfigForEvent(e)); len(history) != 12 {
		t.Fatalf("warm history prematurely shrank to %d", len(history))
	}
	if err := r.clearSessionHistory(e); err != nil {
		t.Fatal(err)
	}
	if history := r.promptContextHistory(e, r.effectiveConfigForEvent(e)); len(history) != 0 {
		t.Fatal("cleared group restored history")
	}
}

func TestPromptCacheRoutingScope(t *testing.T) {
	e := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, ProfileID: "bot", SelfID: "self", GroupID: "sensitive-group", UserID: "alice"}
	key := promptCacheRoutingKey(e, "reply")
	e.UserID = "bob"
	if key != promptCacheRoutingKey(e, "reply") {
		t.Fatal("sender switch changed group route")
	}
	if key == promptCacheRoutingKey(e, "memory") {
		t.Fatal("different purposes share route")
	}
	if strings.Contains(key, e.GroupID) || len(key) > 64 {
		t.Fatal("routing key is not opaque/bounded")
	}
	e.GroupID = "other"
	if key == promptCacheRoutingKey(e, "reply") {
		t.Fatal("group route leaked")
	}
}

func TestGroupPromptRejectsForeignBotWithoutContextNamespace(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	first := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-one", GroupID: "same-number", MessageID: "source", UserID: "member", RawMessage: "not for bot two", Time: 1}
	r.remember(first)
	second := first
	second.ProfileID = "bot-two"
	second.MessageID = "current"
	second.Time = 2
	if history := r.promptContextHistory(second, r.effectiveConfigForEvent(second)); len(history) != 0 {
		t.Fatal("foreign profile leaked through short history fallback")
	}
	stable, _ := r.stableGroupHistory(context.Background(), second, r.effectiveConfigForEvent(second), []MessageEvent{first}, true, nil)
	if len(stable) != 0 {
		t.Fatal("foreign profile persisted")
	}
}

type promptSessionTestStore struct {
	*memoryMessageHistoryStore
	mu     sync.Mutex
	states map[string]GroupPromptSession
	loads  int
}

func (s *promptSessionTestStore) LoadGroupPromptSession(_ context.Context, key, _ string) (GroupPromptSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	var out GroupPromptSession
	data, _ := json.Marshal(s.states[key])
	_ = json.Unmarshal(data, &out)
	return out, nil
}
func (s *promptSessionTestStore) SaveGroupPromptSession(_ context.Context, key, _ string, state GroupPromptSession) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out GroupPromptSession
	data, _ := json.Marshal(state)
	_ = json.Unmarshal(data, &out)
	s.states[key] = out
	return true, nil
}

func TestGroupPromptCheckpointPersistsAndRestores(t *testing.T) {
	store := &promptSessionTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), states: map[string]GroupPromptSession{}}
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, ProfileID: "profile", SelfID: "bot", GroupID: "group"}
	first := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	first.SetMessageHistoryStore(store)
	first.contextSummaries[sessionKey(event)] = "Alice 负责上线，Bob 负责回归。"
	if got, _ := first.promptContextSummary(event, "", 1000); got == "" {
		t.Fatal("checkpoint was not stored")
	}

	second := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	second.SetMessageHistoryStore(store)
	if got, _ := second.promptContextSummary(event, "", 1000); got != "Alice 负责上线，Bob 负责回归。" {
		t.Fatalf("restored checkpoint = %q", got)
	}
}

func TestGroupPromptSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	store := &promptSessionTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), states: map[string]GroupPromptSession{}}
	cfg := BotConfig{BotAccount: "bot", CrossGroupMemoryEnabled: boolPointer(true)}.WithDefaults()
	newRuntime := func() *Runtime {
		r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		r.SetMessageHistoryStore(store)
		return r
	}
	r := newRuntime()
	current := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, ProfileID: "profile", SelfID: "bot", GroupID: "one", UserID: "alice", MessageID: "current", Time: 100}
	first := current
	first.MessageID = "old"
	first.Time = 50
	first.RawMessage = "共享旧消息"
	a, _ := r.stableGroupHistory(ctx, current, cfg, []MessageEvent{first}, true, nil)
	if len(a) != 1 {
		t.Fatalf("stable=%v", a)
	}
	s := r.groupPromptSession(current)
	s.rememberTools([]string{"read", "search"})
	s.rememberTools([]string{"search", "render"})
	s.rememberAnchor(messageHistoryDedupeKey(first))
	if store.loads != 1 {
		t.Fatalf("loaded %d times", store.loads)
	}
	r = newRuntime()
	current.UserID = "bob" // public group history/tool discovery belongs to the group
	second := first
	second.MessageID = "new"
	second.Time = 75
	second.RawMessage = "新增群消息"
	b, _ := r.stableGroupHistory(ctx, current, cfg, []MessageEvent{first, second}, true, nil)
	if len(b) != 2 || promptCacheCanonicalMessage(a[0]) != promptCacheCanonicalMessage(b[0]) {
		t.Fatalf("prefix changed: %v %v", a, b)
	}
	s = r.groupPromptSession(current)
	if !reflect.DeepEqual(s.loadedTools(), []string{"read", "search", "render"}) || s.anchor() != messageHistoryDedupeKey(first) {
		t.Fatalf("restart lost state: %+v", s.data)
	}
	for _, change := range []func(*MessageEvent){func(e *MessageEvent) { e.GroupID = "other" }, func(e *MessageEvent) { e.ProfileID = "other" }, func(e *MessageEvent) { e.Platform = PlatformTelegram }, func(e *MessageEvent) { e.SelfID = "other" }, func(e *MessageEvent) { e.ContextNamespace = "other" }} {
		other := current
		change(&other)
		if len(r.groupPromptSession(other).loadedTools()) != 0 {
			t.Fatal("session leaked tools")
		}
	}
}

func TestGroupPromptLateHistoryAppendsAndDeletedOrEditedHistoryInvalidates(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	e := MessageEvent{Kind: EventKindGroup, GroupID: "one", MessageID: "current", Time: 100}
	makeEvent := func(id, text string, at int64) MessageEvent {
		v := e
		v.MessageID = id
		v.RawMessage = text
		v.Time = at
		return v
	}
	a := makeEvent("a", "first", 50)
	b := makeEvent("b", "second", 60)
	late := makeEvent("late", "backfill", 40)
	project := func(items ...MessageEvent) []llm.Message {
		stable, _ := r.stableGroupHistory(context.Background(), e, r.effectiveConfigForEvent(e), items, true, nil)
		return stable
	}
	first := project(a, b)
	next := project(late, a, b)
	if len(next) != 3 || first[0].Content != next[0].Content || first[1].Content != next[1].Content || !strings.Contains(next[2].Content, "backfill") {
		t.Fatalf("late insertion broke prefix: %v", next)
	}
	a.RawMessage = "edited"
	next = project(a, b)
	if len(next) != 2 || !strings.Contains(next[0].Content, "edited") {
		t.Fatalf("edit/removal stale: %v", next)
	}
	if next = project(b); len(next) != 1 || strings.Contains(next[0].Content, "edited") {
		t.Fatal("deleted text retained")
	}
}

func TestGroupPromptConcurrentToolsAndReset(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	e := MessageEvent{Kind: EventKindGroup, GroupID: "one"}
	s := r.groupPromptSession(e)
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c", "a"} {
		wg.Add(1)
		go func(name string) { defer wg.Done(); s.rememberTools([]string{name}) }(name)
	}
	wg.Wait()
	if len(s.loadedTools()) != 3 {
		t.Fatal("concurrent load lost")
	}
	if err := r.clearSessionHistory(e); err != nil {
		t.Fatal(err)
	}
	s.rememberTools([]string{"late_callback"})
	if len(r.groupPromptSession(e).loadedTools()) != 0 {
		t.Fatal("in-flight run resurrected reset state")
	}
}

// 11-02 生产样本：触发消息「起义嘛」之后三秒同一人补了「有点意思」，它入站就进了
// 历史，几秒后又被判成补充接进 Agent 的下一步，请求里出现两遍。本轮历史应跳过它，
// 别人的消息和触发之前的消息照常保留。
func TestTurnHistorySkipsSenderMessagesAfterTrigger(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	at := func(id, user, text string, unix int64) MessageEvent {
		return MessageEvent{Kind: EventKindGroup, GroupID: "40001", MessageID: id, UserID: user, SenderName: user, RawMessage: text, Time: unix}
	}
	earlier := at("50001", "30001", "y 字天团", 1793585300)
	current := at("50002", "30001", "起义嘛", 1793585363)
	other := at("50003", "30002", "在呢，怎么啦？", 1793585364)
	supplement := at("50004", "30001", "有点意思", 1793585366)
	history := []MessageEvent{earlier, current, other, supplement}
	// 补充还在路由里，连发登记表里有它。
	r.noteSenderTurnArrival(supplement)
	skip := r.withLaterSenderMessages(map[string]bool{"50009": true}, history, current)
	if !skip["50004"] || !skip["50009"] || skip["50001"] || skip["50003"] {
		t.Fatalf("skip = %v", skip)
	}
	stable, _ := r.stableGroupHistory(context.Background(), current, r.effectiveConfigForEvent(current), history, true, skip)
	var joined strings.Builder
	for _, message := range stable {
		joined.WriteString(message.Content)
		joined.WriteString("\n")
	}
	if strings.Contains(joined.String(), "有点意思") {
		t.Fatalf("later supplement stayed in history:\n%s", joined.String())
	}
	for _, want := range []string{"y 字天团", "在呢，怎么啦？"} {
		if !strings.Contains(joined.String(), want) {
			t.Fatalf("missing %q:\n%s", want, joined.String())
		}
	}
	if got := r.withLaterSenderMessages(nil, []MessageEvent{earlier, current, other}, current); got != nil {
		t.Fatalf("nothing later from sender, skip = %v", got)
	}
}

// 12-09 生产：群友喊大家定时给自己发生日祝福，6 秒后同一人补了日期；补的那条单独
// 过路由判了不接话、登记已注销，既不会以【补充】接进来也没人再回。本轮历史又跳过
// 它，机器人反问是哪天。已定案的后续消息要留在历史里。
func TestTurnHistoryKeepsSettledLaterSenderMessages(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	at := func(id, user, text string, unix int64) MessageEvent {
		return MessageEvent{Kind: EventKindGroup, GroupID: "40001", MessageID: id, UserID: user, SenderName: user, RawMessage: text, Time: unix}
	}
	current := at("10021", "30001", "大家帮我定个生日祝福帖", 1793585400)
	settled := at("10022", "30001", "12 月 18", 1793585406)
	other := at("10023", "30002", "哪天呀", 1793585406)
	pending := at("10024", "30001", "再补一句", 1793585408)
	r.noteSenderTurnArrival(settled)
	r.finishSenderTurn(settled)
	r.noteSenderTurnArrival(pending)
	history := []MessageEvent{current, settled, other, pending}
	skip := r.withLaterSenderMessages(nil, history, current)
	if skip["10022"] || skip["10023"] || !skip["10024"] {
		t.Fatalf("skip = %v", skip)
	}
	stable, _ := r.stableGroupHistory(context.Background(), current, r.effectiveConfigForEvent(current), history, true, skip)
	var joined strings.Builder
	for _, message := range stable {
		joined.WriteString(message.Content)
		joined.WriteString("\n")
	}
	if !strings.Contains(joined.String(), "12 月 18") {
		t.Fatalf("settled later message dropped from history:\n%s", joined.String())
	}
	if strings.Contains(joined.String(), "再补一句") {
		t.Fatalf("pending supplement stayed in history:\n%s", joined.String())
	}
}

// 已加载工具不能只增不减：久未使用的退回按需目录，最多留几个最近用过的，
// 留下的保持原顺序（契约按这个顺序渲染，顺序不动前缀才稳）。
func TestGroupLoadedToolsExpireAndCap(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	restore := groupPromptSessionNow
	groupPromptSessionNow = func() time.Time { return now }
	defer func() { groupPromptSessionNow = restore }()

	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	s := r.groupPromptSession(MessageEvent{Kind: EventKindGroup, GroupID: "10001", UserID: "20002"})
	s.data.LoadedTools = []string{"legacy"} // 升级前写入、没有时间记录的
	s.rememberTools([]string{"legacy", "chat_history", "platform"})
	if got := s.loadedTools(); !reflect.DeepEqual(got, []string{"chat_history", "platform"}) {
		t.Fatalf("legacy entry kept: %v", got)
	}

	now = now.Add(loadedToolIdleTTL - time.Hour)
	s.touchTools([]agent.Step{{Tool: "platform"}, {Tool: "chat_history", Skipped: true}, {Tool: "unknown"}})
	now = now.Add(2 * time.Hour)
	if got := s.loadedTools(); !reflect.DeepEqual(got, []string{"platform"}) {
		t.Fatalf("idle tool kept or used tool dropped: %v", got)
	}
	if _, ok := s.data.ToolLastUsed["chat_history"]; ok {
		t.Fatal("expired tool timestamp kept")
	}

	var names []string
	for i := range maxPersistedLoadedTools + 3 {
		now = now.Add(time.Minute)
		name := fmt.Sprintf("tool_%02d", i)
		names = append(names, name)
		s.rememberTools([]string{name})
	}
	got := s.loadedTools()
	want := names[len(names)-maxPersistedLoadedTools:]
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cap kept %v, want %v", got, want)
	}
}

func TestStableGroupHistoryCoalescesConsecutiveBotReplies(t *testing.T) {
	ctx := context.Background()
	cfg := BotConfig{BotAccount: "10000"}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	current := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "30001", MessageID: "cur", Time: 500}

	userMsg := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "30001", SenderName: "甲", MessageID: "u1", RawMessage: "说说看", Time: 100}
	// 同一次回复拆成 3 条气泡：第一条带工具调用和引用，后两条纯气泡，应合并进同一次 send。
	b1 := MessageEvent{
		Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, MessageID: "b1", Time: 102,
		Segments:  []MessageSegment{{Type: "reply", Data: map[string]string{"id": "u1"}}, {Type: "text", Data: map[string]string{"text": "先说结论"}}},
		ToolCalls: []ReplyToolCall{{Tool: "web_search", Summary: "测试", Call: "web_search", Arguments: map[string]any{"query": "测试"}}},
	}
	b2 := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, MessageID: "b2", RawMessage: "第一点细节", Time: 104}
	b3 := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, MessageID: "b3", RawMessage: "第二点细节", Time: 106}
	// 新的一轮主动发言（带 Initiative）或隔了很久的发言、带新引用的发言都不能被并进前面。
	proactive := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, Initiative: "follow_up", MessageID: "p1", RawMessage: "顺便提一句", Time: 110}
	later := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, Initiative: "follow_up", MessageID: "p2", RawMessage: "过了很久又补一句", Time: 250}
	otherQuote := MessageEvent{
		Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", Outbound: true, Initiative: "follow_up", MessageID: "p3", Time: 255,
		Segments: []MessageSegment{{Type: "reply", Data: map[string]string{"id": "u1"}}, {Type: "text", Data: map[string]string{"text": "再回前面那条"}}},
	}

	history := []MessageEvent{userMsg, b1, b2, b3, proactive, later, otherQuote}
	stable, _ := r.stableGroupHistory(ctx, current, cfg, history, true, nil)

	var sendTexts []string
	toolCalls := 0
	for _, msg := range stable {
		if msg.Role == llm.RoleAssistant && llm.IsHistoryToolMessage(msg) {
			toolCalls++
		}
		if msg.Role == llm.RoleAssistant && llm.IsHistoryReplyMessage(msg) {
			sendTexts = append(sendTexts, llm.HistoryReplyText(msg))
		}
	}
	if toolCalls != 1 {
		t.Fatalf("toolCalls = %d, want 1", toolCalls)
	}
	wantFirst := "<quote id='u1'/>先说结论\n第一点细节\n第二点细节"
	if len(sendTexts) != 4 || sendTexts[0] != wantFirst || sendTexts[1] != "顺便提一句" || sendTexts[2] != "过了很久又补一句" || !strings.HasPrefix(sendTexts[3], `<quote id='u1'/>`) {
		t.Fatalf("sendTexts = %#v", sendTexts)
	}

	// 再次渲染必须保持稳定，且合并过程没有污染会话缓存里的单条原始条目。
	s := r.groupPromptSession(current)
	for _, entry := range s.data.History {
		if entry.Key == messageHistoryDedupeKey(b1) {
			for _, msg := range entry.Messages {
				if msg.Role == llm.RoleAssistant && llm.IsHistoryReplyMessage(msg) && strings.Contains(llm.HistoryReplyText(msg), "第一点细节") {
					t.Fatalf("cached entry for b1 was mutated in place: %q", llm.HistoryReplyText(msg))
				}
			}
		}
	}
	again, _ := r.stableGroupHistory(ctx, current, cfg, history, true, nil)
	if len(again) != len(stable) {
		t.Fatalf("second render drifted: %d vs %d", len(again), len(stable))
	}
	for i := range stable {
		if promptCacheCanonicalMessage(stable[i]) != promptCacheCanonicalMessage(again[i]) {
			t.Fatalf("message %d drifted across renders", i)
		}
	}
}
