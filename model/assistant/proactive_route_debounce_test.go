// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func debounceTestEvent(id, user, text string, at time.Time) MessageEvent {
	return MessageEvent{
		Kind: EventKindGroup, GroupID: "group-1", UserID: user, MessageID: id, Time: at.Unix(),
		RawMessage: text,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

// 合并进来的消息原地标 burst="k"、逐条判断；机器人已经回过的标 bot_replied。
func TestProactiveReplyTranscriptNumbersBurst(t *testing.T) {
	age := func(v int64) *int64 { return &v }
	payload := proactiveReplyPayload{
		Addressing:    messageAddressing{ReplyTarget: "none"},
		CurrentText:   "重启试试",
		CurrentSender: "Carol",
		BotAliases:    []string{"嘉然"},
		RecentMessages: []proactiveReplyHistoryItem{
			{Sender: "嘉然", IsBot: true, Text: "好，你说", AgeSeconds: age(6), Addressing: messageAddressing{ReplyTarget: "other", ReplyMessageID: "m1"}},
			{MessageID: "m2", UserID: "u2", Sender: "Bob", Text: "那你帮我看看", AgeSeconds: age(8), Addressing: messageAddressing{ReplyTarget: "none"}},
			{MessageID: "m1", UserID: "u1", Sender: "Alice", Text: "我给你举个例子", AgeSeconds: age(12), Addressing: messageAddressing{ReplyTarget: "none"}},
			{Sender: "嘉然", IsBot: true, Text: "你说说看", AgeSeconds: age(20), Addressing: messageAddressing{ReplyTarget: "none", Mentions: []MessageMention{{UserID: "u1"}}}},
		},
		Candidates: []proactiveReplyCandidatePayload{{MessageID: "m1", UserID: "u1"}, {MessageID: "m2", UserID: "u2"}, {MessageID: "m3", IsCurrent: true}},
	}
	got := proactiveReplyTranscript(payload)
	for _, want := range []string{
		`[12秒前 #m1] Alice（u1）[burst=1][replied]: 我给你举个例子`,
		`[8秒前 #m2] Bob（u2）[burst=2]: 那你帮我看看` + "\n",
		`[刚刚] Carol[current]: 重启试试`,
		`burst_k: {"reason":`,
		`"directed": true 或 false, "expects_reply": true 或 false}`,
		`是不是在跟本人（嘉然）说话、是不是在等本人回应`,
		`只标了 [reply:某人]、[at:某人] 而没有 [reply:you]、[at:you] 的是在找别人`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("对话稿缺 %q：\n%s", want, got)
		}
	}
	if strings.Index(got, `burst_k: {"reason":`) > strings.Index(got, `"directed": true 或 false`) {
		t.Fatalf("burst_k 格式示例应把 reason 放在 directed 之前，避免非思考模型先拍板再圆场：\n%s", got)
	}
	payload.Candidates = nil
	if strings.Contains(proactiveReplyTranscript(payload), "连发") {
		t.Fatal("没有合并时对话稿不该变")
	}
}

// 合并评分每条连发都要有判断，缺一条按格式无效处理。
func TestParticipationRatingsBurstVerdicts(t *testing.T) {
	raw := `{"relevance":{"directed":false,"reason":"群友之间"},"chat_in":{"score":0.1,"reason":"不接"},"burst_1":{"directed":true,"reason":"在接嘉然的话"}}`
	ratings, err := parseParticipationRatings(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := ratings.requireBurst(1); err != nil {
		t.Fatalf("burst_1 应该齐了：%v", err)
	}
	if v := ratings.Burst[1]; v.Directed == nil || !*v.Directed {
		t.Fatalf("burst_1=%#v", v)
	}
	if err := ratings.requireBurst(2); err == nil {
		t.Fatal("缺 burst_2 应该报错")
	}
}

// 不同发送者在同一批都被判为在叫机器人时拆成各自独立的回复目标（burstPeers），避免单轮手写拆条回错人；
// 同一发送者的多条连发仍合并成同一轮（burstTargets）；判否的不跟进来。
func TestSplitBurstRepliesSendsTopicsSeparately(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	burst := []proactiveReplyCandidate{
		{Event: debounceTestEvent("m1", "u1", "攻击面管理", now.Add(-2*time.Second)), Text: "攻击面管理"},
		{Event: debounceTestEvent("m2", "u2", "晚上吃啥", now.Add(-time.Second)), Text: "晚上吃啥"},
	}
	current := debounceTestEvent("m3", "u3", "嘉然你觉得呢", now)
	yes, no := true, false
	ratings := participationRatings{Burst: map[int]participationRelevance{1: {Directed: &yes, Reason: "接嘉然的话"}, 2: {Directed: &no, Reason: "问别人"}}}

	primary, _, _, allowed := runtime.splitBurstReplies(current, "嘉然你觉得呢", burst, ratings, true)
	if !allowed || primary.MessageID != "m3" || !primary.burstSplit {
		t.Fatalf("primary=%s allowed=%v split=%v", primary.MessageID, allowed, primary.burstSplit)
	}
	if len(primary.burstTargets) != 0 {
		t.Fatalf("不同发送者的 m1 不应并进 m3 的同轮 burstTargets：%#v", primary.burstTargets)
	}
	if len(primary.burstPeers) != 1 || primary.burstPeers[0].Event.MessageID != "m1" || !primary.burstPeers[0].Event.routingDirected {
		t.Fatalf("不同发送者判为在叫的 m1 应拆为独立回复目标 burstPeers：%#v", primary.burstPeers)
	}

	// 同一发送者连发两条都判为在叫机器人（中间夹了别人）：合并成同发送者的一轮，最新那条作主对象。
	sameSenderBurst := []proactiveReplyCandidate{
		{Event: debounceTestEvent("s1", "u1", "我给你举个例子", now.Add(-2*time.Second)), Text: "我给你举个例子"},
		{Event: debounceTestEvent("s2", "u2", "哈哈", now.Add(-time.Second)), Text: "哈哈"},
	}
	sameSenderCurrent := debounceTestEvent("s3", "u1", "攻击面管理", now)
	primary, _, _, allowed = runtime.splitBurstReplies(sameSenderCurrent, "攻击面管理", sameSenderBurst, ratings, true)
	if !allowed || primary.MessageID != "s3" || len(primary.burstPeers) != 0 {
		t.Fatalf("同发送者合并 primary=%s allowed=%v peers=%#v", primary.MessageID, allowed, primary.burstPeers)
	}
	if len(primary.burstTargets) != 1 || primary.burstTargets[0].Event.MessageID != "s1" {
		t.Fatalf("同发送者前一条应放进 burstTargets：%#v", primary.burstTargets)
	}
	request := backlogReplyRequestText("攻击面管理", primary, primary.burstTargets)
	for _, want := range []string{"同一发言者几秒内连发的前置消息", "我给你举个例子"} {
		if !strings.Contains(request, want) {
			t.Fatalf("回复请求缺 %q：%s", want, request)
		}
	}
	if strings.Contains(request, "哈哈") {
		t.Fatal("判否的连发不该跟进这一轮")
	}

	// 当前消息不放行时，判为在叫的连发自己当回复对象。
	primary, _, _, allowed = runtime.splitBurstReplies(current, "嘉然你觉得呢", burst, ratings, false)
	if !allowed || primary.MessageID != "m1" || !primary.routingDirected || len(primary.burstTargets) != 0 || len(primary.burstPeers) != 0 {
		t.Fatalf("primary=%s allowed=%v directed=%v peers=%#v", primary.MessageID, allowed, primary.routingDirected, primary.burstPeers)
	}

	_, _, _, allowed = runtime.splitBurstReplies(current, "嘉然你觉得呢", burst[1:], participationRatings{Burst: map[int]participationRelevance{1: {Directed: &no, Reason: "问别人"}}}, false)
	if allowed {
		t.Fatal("都判否时不该回")
	}
}

// 整批不接话时，同批前面几条各自落下自己那一条逐条判断，不再只写「原因记在最后那条上」。
func TestProactiveBatchIgnoredRecordsPerMessageVerdict(t *testing.T) {
	runtime, _, _ := parkTestRuntime(t, BotConfig{BotAccount: "42"})
	now := time.Now()
	burst := []proactiveReplyCandidate{
		{Event: debounceTestEvent("m1", "u1", "我也有大群。", now.Add(-2*time.Second)), Text: "我也有大群。"},
		{Event: debounceTestEvent("m2", "u1", "我承认了。", now.Add(-time.Second)), Text: "我承认了。"},
	}
	current := debounceTestEvent("m3", "u2", "[图片]", now)
	no := false
	// 判断模型的理由带着题目前缀，聊天模型的理由是一句话，两种都要读得通。
	ratings := participationRatings{Burst: map[int]participationRelevance{
		1: {Directed: &no, Reason: `burst="1" 那条在跟本人说话：否（0.15）`},
		2: {Directed: &no, Reason: "在跟珂珂说话"},
	}}
	routed, _, _, allowed := runtime.splitBurstReplies(current, "[图片]", burst, ratings, false)
	if allowed {
		t.Fatal("都判否时不该回")
	}
	runtime.recordProactiveBatchIgnored(append(burst, proactiveReplyCandidate{Event: current, Text: "[图片]"}), routed, "ignored")

	first := latestEventRecord(runtime, "m1")
	if first.Outcome != "ignored" || !strings.Contains(first.Reason, "这条逐条判断：在跟机器人说话：否，在跟本人说话：否（0.15）") || strings.Contains(first.Reason, "burst=") {
		t.Fatalf("m1 应带自己那一条判断：%+v", first)
	}
	if second := latestEventRecord(runtime, "m2"); !strings.Contains(second.Reason, "在跟机器人说话：否，在跟珂珂说话") {
		t.Fatalf("m2 应带自己那一条判断：%+v", second)
	}
	if !strings.Contains(routed.routingReason, "连发1 在跟机器人说话：否，在跟本人说话：否（0.15）") {
		t.Fatalf("整批结论里逐条也要带理由：%s", routed.routingReason)
	}

	// 没有逐条判断的（规则触发、格式无效）退回指向整批结论那条。
	runtime.recordProactiveBatchIgnored(burst[:1], current, "ignored")
	if fallback := latestEventRecord(runtime, "m1"); !strings.Contains(fallback.Reason, "整批的原因记在消息 m3 上") {
		t.Fatalf("没有逐条判断时应指向整批结论：%+v", fallback)
	}
}

const quietRoute = `{"relevance":{"directed":false,"reason":"群友之间"},"chat_in":{"score":0.05,"reason":"没什么可接"},"burst_1":{"directed":false,"reason":"群友之间"},"burst_2":{"directed":false,"reason":"群友之间"}}`

// parkTestRuntime 起一个「运行中」的 runtime：等待批只在运行时启用。
func parkTestRuntime(t *testing.T, cfg BotConfig, replies ...string) (*Runtime, *sequenceLLMProvider, *memoryInboundEventStore) {
	t.Helper()
	provider := &sequenceLLMProvider{replies: replies}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		runtime.clearProactiveRouteParks()
	})
	runtime.mu.Lock()
	runtime.running = true
	runtime.runCtx = ctx
	runtime.mu.Unlock()
	store := newMemoryInboundEventStore()
	runtime.SetInboundEventStore(store)
	return runtime, provider, store
}

func enqueueParkTestEvent(t *testing.T, store *memoryInboundEventStore, event MessageEvent) MessageEvent {
	t.Helper()
	id, _, err := store.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
	if err != nil {
		t.Fatal(err)
	}
	event.backlogProbe = &InboundQueueItem{ID: id, Session: sessionKey(event), Event: event, Attempts: 1, EnqueuedAt: time.Now()}
	return event
}

func waitRouterCalls(provider *sequenceLLMProvider, want int, within time.Duration) int {
	deadline := time.Now().Add(within)
	for {
		got := len(provider.requestsSnapshot())
		if got >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func routerInput(provider *sequenceLLMProvider, index int) string {
	request := provider.requestsSnapshot()[index]
	return request.Messages[len(request.Messages)-1].Content
}

// 三个人几秒内连发：每条都登记进等待批、worker 立刻收工，到期后只评一次，三条都在评分输入里。
func TestProactiveRouteParkMergesBurstIntoOneRoute(t *testing.T) {
	runtime, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.8}, quietRoute)
	runtime.proactiveRouteDebounce = 300 * time.Millisecond
	now := time.Now()
	texts := []string{"这个报错应该怎么处理？", "我也遇到了同样的报错", "重启试试"}
	for i, text := range texts {
		event := enqueueParkTestEvent(t, store, debounceTestEvent(fmt.Sprintf("message-%d", i+1), fmt.Sprintf("user-%d", i+1), text, now.Add(time.Duration(i-2)*time.Second)))
		started := time.Now()
		if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), event); handled || outcome != "merged_into_backlog_turn" {
			t.Fatalf("%s handled=%v outcome=%q", event.MessageID, handled, outcome)
		}
		if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
			t.Fatalf("登记等待批不该占着 worker，实际 %s", elapsed)
		}
	}
	if got := len(provider.requestsSnapshot()); got != 0 {
		t.Fatalf("还在等待窗口里就评分了：%d", got)
	}
	// 排队等评分的占位算「等待处理」，不能记成「未回复」。
	if record := latestEventRecord(runtime, "message-1"); record.Decision != "pending" || !strings.Contains(record.Reason, "排队等接话判断") {
		t.Fatalf("等待批占位应记成 pending：%+v", record)
	}
	if got := waitRouterCalls(provider, 1, 3*time.Second); got != 1 {
		t.Fatalf("router calls=%d, want 1", got)
	}
	input := routerInput(provider, 0)
	for _, want := range texts {
		if !strings.Contains(input, want) {
			t.Fatalf("评分输入缺 %q：%q", want, input)
		}
	}
	time.Sleep(400 * time.Millisecond)
	if got := len(provider.requestsSnapshot()); got != 1 {
		t.Fatalf("同一批只该评一次，实际 %d", got)
	}
}

func TestQuickFollowupPreservesOrdinaryWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{ChatLevel: "low", MergeWindowSeconds: 20, MergeMaxMessages: 6}}
		r, provider, store := parkTestRuntime(t, cfg, quietRoute, quietRoute)
		park := func(id, user, text string) {
			ev := enqueueParkTestEvent(t, store, debounceTestEvent(id, user, text, time.Now()))
			r.noteGroupInterruption(ev)
			if _, _, handled, result := r.prepareMessageEvent(context.Background(), ev); handled || result != "merged_into_backlog_turn" {
				t.Fatalf("unexpected route for %s: %s", id, result)
			}
		}
		park("other", "two", "今晚去哪里吃饭")
		time.Sleep(time.Second)
		r.markGroupReplied(debounceTestEvent("root", "one", "哪款合适", time.Now()))
		time.Sleep(9 * time.Second)
		park("correction", "one", "我问的是相机")
		time.Sleep(2 * time.Second)
		park("extra", "one", "只看微单")
		if len(provider.requestsSnapshot()) != 0 {
			t.Fatal("未留足补充时间")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := len(provider.requestsSnapshot()); got != 1 {
			t.Fatalf("追问 3 秒后应评分一次，实际 %d", got)
		}
		if input := routerInput(provider, 0); !strings.Contains(input, "我问的是相机") || !strings.Contains(input, "只看微单") {
			t.Fatalf("同一人的补充没一起评：%s", input)
		}
		if record := latestEventRecord(r, "other"); record.Decision != "pending" {
			t.Fatalf("其他群友不应提前评分：%+v", record)
		}
		time.Sleep(7 * time.Second)
		synctest.Wait()
		if got := len(provider.requestsSnapshot()); got != 2 || !strings.Contains(routerInput(provider, 1), "今晚去哪里吃饭") {
			t.Fatalf("普通消息应在原来的 20 秒时评分，实际调用 %d 次", got)
		}
	})
}

func TestQuickFollowupInterruptedByGroupMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{ChatLevel: "low", MergeWindowSeconds: 20}}
		r, provider, store := parkTestRuntime(t, cfg, quietRoute)
		event := func(id, user, text string) MessageEvent {
			return r.bindInboundEventIdentity(debounceTestEvent(id, user, text, time.Now()))
		}
		r.markGroupReplied(event("root", "one", "哪款合适"))
		time.Sleep(time.Second)
		if err := r.HandleEvent(context.Background(), event("other", "two", "今晚去哪里吃饭")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		ev := enqueueParkTestEvent(t, store, event("follow", "one", "我问的是镜头"))
		r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}})
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 0 {
			t.Fatal("别人插话后不应提前评分")
		}
		time.Sleep(17 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 1 {
			t.Fatal("被打断的追问仍应按普通窗口评分")
		}
		r.markGroupReplied(ev)
		if !r.recentGroupFollowup(event("next", "one", "那另一个呢"), "42", time.Now(), defaultQuickFollowupWindow) {
			t.Fatal("新回复应重新开启追问窗口")
		}
	})
}

func TestQuickFollowupInterruptionScopeAndOrdering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _, store := parkTestRuntime(t, BotConfig{BotAccount: "42", MarkedBotIDs: []string{"marked"}})
		r.markGroupReplied(debounceTestEvent("root", "one", "问题", time.Now()))
		time.Sleep(time.Second)
		other := debounceTestEvent("other", "two", "群聊", time.Now())
		for name, change := range map[string]func(*MessageEvent){
			"same":     func(e *MessageEvent) { e.UserID = "one" },
			"group":    func(e *MessageEvent) { e.GroupID = "another" },
			"profile":  func(e *MessageEvent) { e.ProfileID = "another" },
			"bot":      func(e *MessageEvent) { e.SenderIsBot = true },
			"marked":   func(e *MessageEvent) { e.UserID = "marked" },
			"self":     func(e *MessageEvent) { e.UserID = "42" },
			"old":      func(e *MessageEvent) { e.Time -= 10 },
			"backfill": func(e *MessageEvent) { e.BackfillHistoryOnly = true },
		} {
			ev := other
			change(&ev)
			r.noteGroupInterruption(ev)
			if !r.recentGroupFollowup(debounceTestEvent("check", "one", "追问", time.Now()), "42", time.Now(), defaultQuickFollowupWindow) {
				t.Fatalf("%s 不应打断同一人的追问", name)
			}
		}
		early := enqueueParkTestEvent(t, store, debounceTestEvent("early", "one", "先到的追问", time.Now()))
		time.Sleep(200 * time.Millisecond)
		r.noteGroupInterruption(other)
		time.Sleep(200 * time.Millisecond)
		late := enqueueParkTestEvent(t, store, debounceTestEvent("late", "one", "后到的追问", time.Now()))
		r.noteGroupInterruption(late)
		if !r.recentGroupFollowup(early, "42", time.Now(), defaultQuickFollowupWindow) || r.recentGroupFollowup(late, "42", time.Now(), defaultQuickFollowupWindow) {
			t.Fatal("同一秒到达的消息应按入队时间判断，不能看处理先后")
		}
	})
}

func TestQuickFollowupTakenByMention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{ChatLevel: "low", MergeWindowSeconds: 20}}
		r, provider, store := parkTestRuntime(t, cfg, quietRoute)
		r.markGroupReplied(debounceTestEvent("root", "one", "问题", time.Now()))
		for _, user := range []string{"one", "two"} {
			ev := enqueueParkTestEvent(t, store, debounceTestEvent(user, user, "再问一下", time.Now()))
			r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}})
		}
		time.Sleep(time.Second)
		at := debounceTestEvent("at", "one", "", time.Now())
		at.Segments = []MessageSegment{{Type: "at", Data: map[string]string{"qq": "42"}}}
		got, _, handled, _ := r.prepareMessageEvent(context.Background(), enqueueParkTestEvent(t, store, at))
		if !handled || len(got.backlogTurn) != 1 || got.backlogTurn[0].Event.UserID != "one" {
			t.Fatal("补发 @ 应接走本人的追问")
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 0 {
			t.Fatal("已被 @ 接走的追问不应再触发评分")
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 1 {
			t.Fatal("其他人的消息仍应按原来的时间评分")
		}
	})
}

func TestQuickFollowupWaitsForBusyGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{ChatLevel: "low", MergeWindowSeconds: 20}}
		r, provider, store := parkTestRuntime(t, cfg, quietRoute, quietRoute)
		root := debounceTestEvent("root", "one", "之前的问题", time.Now())
		r.markGroupReplied(root)
		_, release, _ := r.acquireSessionTurn(context.Background(), debounceTestEvent("busy", "three", "别的问题", time.Now()))
		for i, user := range []string{"one", "two"} {
			ev := enqueueParkTestEvent(t, store, debounceTestEvent(user, user, []string{"我问的是镜头", "晚饭吃什么"}[i], time.Now()))
			r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}})
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 0 {
			t.Fatal("会话忙时不应抢先评分")
		}
		release()
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 1 || !strings.Contains(routerInput(provider, 0), "我问的是镜头") {
			t.Fatal("会话空闲后应立即判断追问")
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 2 || !strings.Contains(routerInput(provider, 1), "晚饭吃什么") {
			t.Fatal("其他群友的消息应保留原来的截止时间")
		}
	})
}

func TestQuickFollowupRespectsMergeSettings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prefs ParticipationPreferences
		want  time.Duration
	}{
		{"default", ParticipationPreferences{}, 3 * time.Second},
		{"off", ParticipationPreferences{QuickFollowupDisabled: true, QuickFollowupWaitSeconds: 1}, 15 * time.Second},
		{"custom", ParticipationPreferences{QuickFollowupWaitSeconds: 5}, 5 * time.Second},
		{"time", ParticipationPreferences{MergeTimeOnly: true, MergeMaxMessages: 1, QuickFollowupWaitSeconds: 2}, 2 * time.Second},
		{"earlier", ParticipationPreferences{MergeWindowSeconds: 4, QuickFollowupWaitSeconds: 7}, 4 * time.Second},
		{"short", ParticipationPreferences{MergeWindowSeconds: 1}, time.Second},
		{"count", ParticipationPreferences{MergeCountOnly: true, MergeMaxMessages: 2}, 0},
		{"disabled", ParticipationPreferences{MergeDisabled: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tc.prefs.ChatLevel = "low"
				r, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", Participation: &tc.prefs}, quietRoute)
				r.markGroupReplied(debounceTestEvent("root", "one", "问题", time.Now()))
				park := func(id string) bool {
					ev := enqueueParkTestEvent(t, store, debounceTestEvent(id, "one", "追问", time.Now()))
					parked, _ := r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}})
					return parked
				}
				if park("first") == tc.prefs.MergeDisabled {
					t.Fatal("合并开关未生效")
				}
				if tc.want == 0 {
					time.Sleep(time.Minute)
					synctest.Wait()
					if len(provider.requestsSnapshot()) != 0 || park("second") {
						t.Fatal("仅按条数或关闭合并时不应设定追问计时器")
					}
					return
				}
				time.Sleep(tc.want - time.Millisecond)
				if len(provider.requestsSnapshot()) != 0 {
					t.Fatal("过早评分")
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if len(provider.requestsSnapshot()) != 1 {
					t.Fatalf("应在 %s 开始评分", tc.want)
				}
			})
		})
	}
}

func TestQuickFollowupCustomWindow(t *testing.T) {
	for _, tc := range []struct {
		name      string
		window    int
		interrupt bool
		wait      time.Duration
	}{
		{"expired", 59, false, 15 * time.Second},
		{"extended", 60, false, 2 * time.Second},
		{"interrupted", 90, true, 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				prefs := &ParticipationPreferences{ChatLevel: "low", QuickFollowupWindowSeconds: tc.window, QuickFollowupWaitSeconds: 2}
				r, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", Participation: prefs}, quietRoute)
				r.markGroupReplied(debounceTestEvent("root", "one", "问题", time.Now()))
				time.Sleep(55 * time.Second)
				if tc.interrupt {
					r.noteGroupInterruption(debounceTestEvent("other", "two", "路过", time.Now()))
				}
				time.Sleep(5 * time.Second)
				ev := enqueueParkTestEvent(t, store, debounceTestEvent("follow", "one", "还有呢", time.Now()))
				r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}})
				time.Sleep(tc.wait - time.Millisecond)
				synctest.Wait()
				if len(provider.requestsSnapshot()) != 0 {
					t.Fatal("提前评分")
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if len(provider.requestsSnapshot()) != 1 {
					t.Fatalf("应等待 %s 后评分", tc.wait)
				}
			})
		})
	}
}

func TestTimeOnlyKeepsFirstDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prefs := &ParticipationPreferences{ChatLevel: "low", MergeTimeOnly: true, MergeMaxMessages: 1, MergeWindowSeconds: 8, QuickFollowupDisabled: true}
		// 满批需要给当前消息之前的每条候选返回结论，否则会触发格式重试。
		var ratings map[string]any
		if err := json.Unmarshal([]byte(quietRoute), &ratings); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < backlogMessageMaxItems; i++ {
			ratings[fmt.Sprintf("burst_%d", i)] = ratings["burst_1"]
		}
		reply, err := json.Marshal(ratings)
		if err != nil {
			t.Fatal(err)
		}
		r, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", Participation: prefs}, string(reply))
		r.markGroupReplied(debounceTestEvent("root", "one", "问题", time.Now()))
		for i := 0; i <= backlogMessageMaxItems; i++ {
			if i == 1 {
				time.Sleep(4 * time.Second)
			}
			ev := enqueueParkTestEvent(t, store, debounceTestEvent(fmt.Sprint(i), "one", fmt.Sprintf("补充%d", i), time.Now()))
			if parked, _ := r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: ev.RawMessage}}); !parked {
				t.Fatal("仅按时间不应该因条数提前评分")
			}
		}
		time.Sleep(4*time.Second - time.Millisecond)
		synctest.Wait()
		if len(provider.requestsSnapshot()) != 0 {
			t.Fatal("提前评分")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := len(provider.requestsSnapshot()); got != 1 {
			t.Fatalf("应从第一条计时，8 秒时评分一次，实际 %d 次", got)
		}
	})
}

func TestQuickFollowupGroupPreferences(t *testing.T) {
	bot := BotConfig{Participation: &ParticipationPreferences{ChatLevel: "low", QuickFollowupWindowSeconds: 70, QuickFollowupWaitSeconds: 7}}
	inherited := bot.WithGroupOverrides("123", GroupConfig{}).participationPreferences()
	if window, wait := inherited.quickFollowupTimings(); window != 70*time.Second || wait != 7*time.Second {
		t.Fatalf("群应继承机器人设置: %+v", inherited)
	}
	var custom ParticipationPreferences
	if err := json.Unmarshal([]byte(`{"chat_level":"low","merge_time_only":true,"quick_followup_disabled":true,"quick_followup_window_seconds":600,"quick_followup_wait_seconds":180}`), &custom); err != nil {
		t.Fatal(err)
	}
	group := bot.WithGroupOverrides("123", GroupConfig{Participation: &custom}).participationPreferences()
	data, err := json.Marshal(group)
	if err != nil {
		t.Fatal(err)
	}
	var saved ParticipationPreferences
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.MergeTimeOnly || !saved.QuickFollowupDisabled || saved.QuickFollowupWindowSeconds != 300 || saved.QuickFollowupWaitSeconds != 120 || bot.Participation.QuickFollowupDisabled {
		t.Fatalf("群设置保存异常: %s", data)
	}
}

func TestRecentGroupFollowupScope(t *testing.T) {
	r := &Runtime{}
	ev := debounceTestEvent("reply", "one", "再问一下", time.Now())
	r.markGroupReplied(ev)
	at := r.groupReplies[chatInCooldownKey(ev)].last
	r.markGroupReplied(debounceTestEvent("another", "two", "另一个问题", time.Now()))
	ev.Time = at.Unix()
	if !r.recentGroupFollowup(ev, "42", at.Add(45*time.Second), defaultQuickFollowupWindow) || r.recentGroupFollowup(ev, "42", at.Add(45*time.Second+time.Nanosecond), defaultQuickFollowupWindow) {
		t.Fatal("同一人应保留独立的 45 秒追问窗口")
	}
	for name, change := range map[string]func(*MessageEvent){
		"user":  func(e *MessageEvent) { e.UserID = "three" },
		"group": func(e *MessageEvent) { e.GroupID = "other" },
		"bot":   func(e *MessageEvent) { e.ProfileID = "other" },
		"old":   func(e *MessageEvent) { e.Time-- },
		"quote": func(e *MessageEvent) { e.Quoted = &QuotedMessage{UserID: "two"} },
		"mention": func(e *MessageEvent) {
			e.Segments = []MessageSegment{{Type: "at", Data: map[string]string{"qq": "two"}}}
		},
	} {
		other := ev
		change(&other)
		if r.recentGroupFollowup(other, "42", at.Add(time.Second), defaultQuickFollowupWindow) {
			t.Errorf("%s 不应触发快速判断", name)
		}
	}
}

// 自定义时间阈值从首条入批算起。
func TestProactiveRouteParkCustomWindow(t *testing.T) {
	cfg := BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.8,
		Participation: &ParticipationPreferences{Desire: 25, CooldownSeconds: 30, ChatLevel: "low", MergeWindowSeconds: 2}}
	runtime, provider, store := parkTestRuntime(t, cfg)
	runtime.proactiveRouteDebounce = 50 * time.Millisecond
	now := time.Now()
	first := enqueueParkTestEvent(t, store, debounceTestEvent("message-1", "user-1", "今天吃什么", now))
	runtime.prepareMessageEvent(context.Background(), first)
	time.Sleep(300 * time.Millisecond)
	second := enqueueParkTestEvent(t, store, debounceTestEvent("message-2", "user-2", "火锅吧", now))
	runtime.prepareMessageEvent(context.Background(), second)
	time.Sleep(300 * time.Millisecond)
	if got := len(provider.requestsSnapshot()); got != 0 {
		t.Fatalf("没到时间阈值就评分了：%d", got)
	}
	if got := waitRouterCalls(provider, 1, 4*time.Second); got < 1 {
		t.Fatal("等待结束后应该评分")
	}
	input := routerInput(provider, 0)
	if !strings.Contains(input, "今天吃什么") || !strings.Contains(input, "火锅吧") {
		t.Fatalf("两条应该在同一次评分里：%q", input)
	}
}

// 攒满条数上限就在当前 worker 里当场评，等着的一起带上。
func TestProactiveRouteParkMaxMessagesRoutesImmediately(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{{0, 6}, {1, 1}, {10, 10}, {25, 20}} {
		t.Run(fmt.Sprintf("limit_%d", tc.limit), func(t *testing.T) {
			cfg := BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.8,
				Participation: &ParticipationPreferences{Desire: 25, CooldownSeconds: 30, ChatLevel: "low", MergeWindowSeconds: 15, MergeMaxMessages: tc.limit}}
			runtime, provider, store := parkTestRuntime(t, cfg)
			runtime.proactiveRouteDebounce = time.Second
			now := time.Now()
			texts := make([]string, tc.want)
			for i := range texts {
				texts[i] = fmt.Sprintf("群消息%d。", i+1)
			}
			var outcome string
			for i, text := range texts {
				event := enqueueParkTestEvent(t, store, debounceTestEvent(fmt.Sprintf("message-%d", i+1), fmt.Sprintf("user-%d", i+1), text, now))
				_, _, _, outcome = runtime.prepareMessageEvent(context.Background(), event)
				if i < tc.want-1 && outcome != "merged_into_backlog_turn" {
					t.Fatalf("过早评分 %d: %s", i+1, outcome)
				}
			}
			if outcome == "merged_into_backlog_turn" {
				t.Fatal("已达到条数上限，应该当场评分")
			}
			if got := len(provider.requestsSnapshot()); got < 1 {
				t.Fatal("攒满后应该已经评过分")
			}
			input := routerInput(provider, 0)
			for _, want := range texts {
				if !strings.Contains(input, want) {
					t.Fatalf("评分输入缺 %q：%q", want, input)
				}
			}
			runtime.routeParkMu.Lock()
			left := len(runtime.routeParks)
			runtime.routeParkMu.Unlock()
			if left != 0 {
				t.Fatalf("等待批应该清空，还剩 %d", left)
			}
		})
	}
}

// @ 机器人的消息不等，进来时只接走同一发送者的等待候选；其他群友的等待候选留在原批里照常评分。
func TestProactiveRouteParkTakenByDirectMessage(t *testing.T) {
	runtime, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.8}, quietRoute)
	runtime.proactiveRouteDebounce = 200 * time.Millisecond
	now := time.Now()
	sameUser := enqueueParkTestEvent(t, store, debounceTestEvent("message-1", "user-1", "有人知道怎么配代理吗", now))
	otherUser := enqueueParkTestEvent(t, store, debounceTestEvent("message-other", "user-2", "另一位群友的提问", now))
	if _, _, _, outcome := runtime.prepareMessageEvent(context.Background(), sameUser); outcome != "merged_into_backlog_turn" {
		t.Fatalf("sameUser outcome=%q", outcome)
	}
	if _, _, _, outcome := runtime.prepareMessageEvent(context.Background(), otherUser); outcome != "merged_into_backlog_turn" {
		t.Fatalf("otherUser outcome=%q", outcome)
	}
	direct := debounceTestEvent("message-2", "user-1", "看看这个", now)
	direct.Segments = append([]MessageSegment{{Type: "at", Data: map[string]string{"qq": "42"}}}, direct.Segments...)
	direct = enqueueParkTestEvent(t, store, direct)
	started := time.Now()
	event, _, handled, _ := runtime.prepareMessageEvent(context.Background(), direct)
	if !handled {
		t.Fatal("@ 机器人应该直接进回复")
	}
	if elapsed := time.Since(started); elapsed > 150*time.Millisecond {
		t.Fatalf("@ 消息不该等，实际 %s", elapsed)
	}
	if len(event.backlogTurn) != 1 || event.backlogTurn[0].Event.MessageID != "message-1" {
		t.Fatalf("同一发送者等着的候选应该并进这一轮，不能把其他人的也抢走：%+v", event.backlogTurn)
	}
	if record := latestEventRecord(runtime, "message-1"); !strings.Contains(record.Reason, "message-2") || strings.Contains(record.Reason, "排队等接话判断") {
		t.Fatalf("接走的候选应该指向 @ 那条，不能还挂着占位：%+v", record)
	}
	// 其他发送者的 message-other 留在等待批里，防抖到期后应单独走一次接话评分，不漏判。
	if got := waitRouterCalls(provider, 1, 2*time.Second); got != 1 {
		t.Fatalf("其他群友的等待消息应照常评分一次，实际 router calls=%d", got)
	}
	input := routerInput(provider, 0)
	if !strings.Contains(input, "另一位群友的提问") {
		t.Fatalf("评分输入应包含留下的其他群友消息：%q", input)
	}
	if strings.Contains(input, "有人知道怎么配代理吗") && strings.Contains(input, `burst="1"`) {
		t.Fatalf("已经被同一发送者 @ 那轮接走的消息不该再次进入评分候选：%q", input)
	}
}

func latestEventRecord(runtime *Runtime, messageID string) EventRecord {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	for _, record := range runtime.recent {
		if record.MessageID == messageID {
			return record
		}
	}
	return EventRecord{}
}

// 整批评完决定接话：跟着那一轮一起回的指向回复对象，没被选上的记成不回，都不再挂着占位。
func TestRecordProactiveBatchRoutedSettlesPlaceholders(t *testing.T) {
	runtime, _, _ := parkTestRuntime(t, BotConfig{BotAccount: "42"})
	now := time.Now()
	batch := []proactiveReplyCandidate{
		{Event: debounceTestEvent("message-1", "user-1", "早上好", now), Text: "早上好"},
		{Event: debounceTestEvent("message-2", "user-2", "这个怎么配", now), Text: "这个怎么配"},
		{Event: debounceTestEvent("message-3", "user-3", "我也想知道", now), Text: "我也想知道"},
	}
	routed := batch[1].Event
	routed.backlogTurn = batch[2:]
	runtime.recordProactiveBatchRouted(batch, routed)

	if record := latestEventRecord(runtime, "message-2"); record.MessageID != "" {
		t.Fatalf("回复对象自己的结果由回复那一轮记：%+v", record)
	}
	joined := latestEventRecord(runtime, "message-3")
	if joined.Outcome != "merged_into_backlog_turn" || !strings.Contains(joined.Reason, "message-2") {
		t.Fatalf("一起回的那条应该指向回复对象：%+v", joined)
	}
	skipped := latestEventRecord(runtime, "message-1")
	if skipped.Outcome != "ignored" || !strings.Contains(skipped.Reason, "没被选上") {
		t.Fatalf("没被选上的应该记成不回：%+v", skipped)
	}
}

func TestProactiveRouteFixedWindowAndCountOnly(t *testing.T) {
	for _, only := range []bool{false, true} {
		cfg := BotConfig{BotAccount: "42", Participation: &ParticipationPreferences{ChatLevel: "low", MergeCountOnly: only, MergeMaxMessages: 3}}
		r, _, store := parkTestRuntime(t, cfg)
		for i := 1; i <= 3; i++ {
			ev := enqueueParkTestEvent(t, store, debounceTestEvent(fmt.Sprint(i), "one", "消息", time.Now()))
			parked, items := r.parkProactiveRoute(ev, []proactiveReplyCandidate{{Event: ev, Text: "消息"}})
			if i == 1 {
				r.routeParkMu.Lock()
				p := r.routeParks[proactiveRouteParkKey(ev)]
				if p != nil {
					p.started = time.Now().Add(-time.Minute)
				}
				valid := p != nil && (p.timer == nil) == only
				r.routeParkMu.Unlock()
				if !parked || !valid {
					t.Fatalf("countOnly=%v timer mismatch", only)
				}
			}
			if !parked {
				if len(items) != i || (only && i != 3) || (!only && i != 2) {
					t.Fatalf("countOnly=%v flushed at %d", only, i)
				}
				break
			}
			if i == 3 {
				t.Fatal("条数达到阈值仍在等待")
			}
		}
	}
}

func TestMergeProactiveRouteCandidatesOrder(t *testing.T) {
	now := time.Now()
	merged := mergeProactiveRouteCandidates(
		[]proactiveReplyCandidate{{Event: debounceTestEvent("m2", "u2", "b", now.Add(-3*time.Second))}},
		[]proactiveReplyCandidate{{Event: debounceTestEvent("m1", "u1", "a", now.Add(-8*time.Second))}, {Event: debounceTestEvent("m2", "u2", "b", now.Add(-3*time.Second))}},
	)
	if len(merged) != 2 || merged[0].Event.MessageID != "m1" {
		t.Fatalf("merged=%+v", merged)
	}
}

func TestParticipationMergeThresholds(t *testing.T) {
	for _, tc := range []struct {
		prefs          ParticipationPreferences
		seconds, limit int
	}{
		{ParticipationPreferences{}, 15, 6},
		{ParticipationPreferences{MergeWindowSeconds: 5, MergeMaxMessages: 10}, 5, 10},
		{ParticipationPreferences{MergeWindowSeconds: 6, MergeMaxMessages: 5}, 6, 5},
		{ParticipationPreferences{MergeTimeOnly: true, MergeMaxMessages: 1}, 15, 0},
		{ParticipationPreferences{MergeTimeOnly: true, MergeWindowSeconds: 8}, 8, 0},
		{ParticipationPreferences{MergeTimeOnly: true, MergeCountOnly: true}, 0, 6},
		{ParticipationPreferences{MergeWindowSeconds: 130}, 120, 6},
		{ParticipationPreferences{MergeCountOnly: true, MergeWindowSeconds: 6}, 0, 6},
		{ParticipationPreferences{MergeDisabled: true, MergeCountOnly: true}, 0, 1},
		{ParticipationPreferences{TriggerMode: "rules", MergeCountOnly: true}, 3, 20},
	} {
		tc.prefs.ChatLevel = "low"
		cfg := BotConfig{Participation: &tc.prefs}
		w, n := proactiveMergeThresholds(cfg.participationPreferences(), cfg.ruleTriggerEnabled(), defaultProactiveRouteDebounce)
		if w != time.Duration(tc.seconds)*time.Second || n != tc.limit {
			t.Fatalf("%+v got %v %d", tc, w, n)
		}
	}
}

func TestBareWakeFollowupIsSenderScoped(t *testing.T) {
	for _, mention := range []bool{true, false} {
		r, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", GroupTriggers: []string{"Diana"}})
		now := time.Now()
		wake := debounceTestEvent("wake", "one", "Diana", now)
		if mention {
			wake.Segments = []MessageSegment{{Type: "at", Data: map[string]string{"qq": "42"}}}
			wake.RawMessage = "[CQ:at,qq=42]"
		}
		wake = enqueueParkTestEvent(t, store, wake)
		if _, _, handled, outcome := r.prepareMessageEvent(context.Background(), wake); handled || outcome != "merged_into_backlog_turn" {
			t.Fatalf("wake mention=%v handled=%v outcome=%s", mention, handled, outcome)
		}
		other := enqueueParkTestEvent(t, store, debounceTestEvent("other", "two", "路过", now))
		if _, _, handled, _ := r.prepareMessageEvent(context.Background(), other); handled {
			t.Fatal("其他人不能接走唤醒")
		}
		next := enqueueParkTestEvent(t, store, debounceTestEvent("next", "one", "今天星期几", now))
		got, _, handled, _ := r.prepareMessageEvent(context.Background(), next)
		if !handled || len(got.backlogTurn) != 1 || got.backlogTurn[0].Event.MessageID != "wake" || len(provider.requestsSnapshot()) != 0 {
			t.Fatalf("未合并同一人补充 mention=%v handled=%v count=%d", mention, handled, len(got.backlogTurn))
		}
		if r.takeBareWake(next, true) != nil {
			t.Fatal("一次唤醒只能接走一次")
		}
	}
}

func TestBareWakeTimeoutRepliesDirectly(t *testing.T) {
	r, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", GroupTriggers: []string{"Diana"}}, "咋啦")
	r.proactiveRouteDebounce = 100 * time.Millisecond
	wake := enqueueParkTestEvent(t, store, debounceTestEvent("wake", "one", "Diana", time.Now()))
	if _, _, handled, _ := r.prepareMessageEvent(context.Background(), wake); handled {
		t.Fatal("不能立即回应")
	}
	if waitRouterCalls(provider, 1, 3*time.Second) != 1 || strings.Contains(routerInput(provider, 0), "Intent Recognition") {
		t.Fatal("超时应走直接回复")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if latestEventRecord(r, "wake").Outcome == "replied" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout outcome=%s", latestEventRecord(r, "wake").Outcome)
}

// 合并评分把回复对象切到批里更早的 burst 消息时，防抖协程必须把调试轨迹、SSE 进度推送、
// LLM 用量归属和出站幂等账本都切到真正要回复的那条消息上，并在进入生成前把事件状态更新为 pending。
func TestFlushProactiveRouteParkRebindsTraceProgressOutboundAndPendingOnBurstTarget(t *testing.T) {
	cfg := BotConfig{
		BotAccount:              "42",
		DebugModeEnabled:        boolPointer(true),
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
		Participation: &ParticipationPreferences{
			Desire:             25,
			CooldownSeconds:    30,
			ChatLevel:          "minimal",
			MergeWindowSeconds: 1,
		},
	}
	routerReply := `{"relevance":{"directed":false,"reason":"批尾消息不是在问机器人"},"chat_in":{"score":0.05,"reason":"不插嘴"},"burst_1":{"reason":"在向机器人追问","directed":true}}`
	agentReply := "好的，我来回答 m1"
	runtime, provider, store := parkTestRuntime(t, cfg, routerReply, agentReply)
	runtime.proactiveRouteDebounce = 40 * time.Millisecond
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	var progressMu = make(chan EventProgress, 64)
	runtime.SetEventProgressListener(func(p EventProgress) {
		select {
		case progressMu <- p:
		default:
		}
	})
	var recordsMu = make(chan EventRecord, 64)
	runtime.SetEventListener(func(rec EventRecord) {
		select {
		case recordsMu <- rec:
		default:
		}
	})

	now := time.Now()
	m1 := enqueueParkTestEvent(t, store, debounceTestEvent("m1", "user-1", "嘉然怎么回事", now.Add(-2*time.Second)))
	m2 := enqueueParkTestEvent(t, store, debounceTestEvent("m2", "user-2", "旁边路过一句", now))
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m1); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m1 handled=%v outcome=%q", handled, outcome)
	}
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m2); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m2 handled=%v outcome=%q", handled, outcome)
	}

	// 等待评分 + 回复两次模型调用完成，并等到 m1 最终结果落库。
	if got := waitRouterCalls(provider, 2, 5*time.Second); got < 2 {
		t.Fatalf("llm calls = %d, want >= 2 (router + reply)", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	var m1Records []EventRecord
	for time.Now().Before(deadline) {
		for {
			select {
			case rec := <-recordsMu:
				if rec.MessageID == "m1" {
					m1Records = append(m1Records, rec)
				}
			default:
				goto drained
			}
		}
	drained:
		if len(m1Records) > 0 && m1Records[len(m1Records)-1].Outcome == "replied_proactive" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(m1Records) == 0 || m1Records[len(m1Records)-1].Outcome != "replied_proactive" {
		t.Fatalf("m1 records = %#v, want final replied_proactive", m1Records)
	}
	sawProcessing := false
	for _, rec := range m1Records {
		if rec.Outcome == "merged_into_backlog_turn" && rec.Decision == "processing" && strings.Contains(rec.Reason, "正在生成回复") {
			sawProcessing = true
			break
		}
	}
	if !sawProcessing {
		t.Fatalf("m1 should emit processing progress record before final reply, got: %#v", m1Records)
	}

	// 检查调试轨迹：批尾 m2 只记录自己的收件与路由器调用；真正回复的 m1 必须拿到切换节点和 reply 模型轨迹，不能漏到 m2 名下。
	var m1Phases, m2Phases []string
	m1SawReplyModel := false
	m2SawReplyModel := false
	for _, entry := range logs.entriesSnapshot() {
		if entry.Action != "debug_trace" {
			continue
		}
		phase, _ := entry.Metadata["phase"].(string)
		purpose, _ := entry.Metadata["purpose"].(string)
		switch entry.Target {
		case "m1":
			m1Phases = append(m1Phases, phase+":"+purpose)
			if phase == "model_request" && purpose != "proactive_reply_router" {
				m1SawReplyModel = true
			}
		case "m2":
			m2Phases = append(m2Phases, phase+":"+purpose)
			if phase == "model_request" && purpose != "proactive_reply_router" {
				m2SawReplyModel = true
			}
		}
	}
	if !m1SawReplyModel {
		t.Fatalf("m1 trace missing reply model call; m1=%v m2=%v", m1Phases, m2Phases)
	}
	if m2SawReplyModel {
		t.Fatalf("m2 trace leaked reply model call belonging to m1; m1=%v m2=%v", m1Phases, m2Phases)
	}
	sawSelected := false
	for _, p := range m1Phases {
		if strings.HasPrefix(p, "proactive_route_selected:") {
			sawSelected = true
			break
		}
	}
	if !sawSelected {
		t.Fatalf("m1 trace missing proactive_route_selected marker: %v", m1Phases)
	}

	// 检查 SSE 进度推送：切目标后的进度必须推给 m1。
	close(progressMu)
	m1Progress := 0
	for p := range progressMu {
		if p.MessageID == "m1" {
			m1Progress++
		}
	}
	if m1Progress < 2 {
		t.Fatalf("m1 progress events = %d, want >= 2 (selected + reply steps)", m1Progress)
	}
}

// 攒满条数上限在当前 worker 当场评分、并把回复目标切到批里更早的消息时，返回的 context
// 也必须把调试轨迹、LLM 用量归属和出站账本切到新目标上。
func TestPrepareMessageEventWithContextRebindsOnImmediateBurstRoute(t *testing.T) {
	cfg := BotConfig{
		BotAccount:              "42",
		DebugModeEnabled:        boolPointer(true),
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
		Participation: &ParticipationPreferences{
			Desire:             25,
			CooldownSeconds:    30,
			ChatLevel:          "minimal",
			MergeWindowSeconds: 3,
		},
	}
	routerReply := `{"relevance":{"directed":false,"reason":"批尾没问机器人"},"chat_in":{"score":0.05,"reason":"不接"},"burst_1":{"reason":"明确在问机器人","directed":true}}`
	runtime, _, store := parkTestRuntime(t, cfg, routerReply)
	runtime.proactiveRouteDebounce = time.Second
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	now := time.Now()
	m1 := enqueueParkTestEvent(t, store, debounceTestEvent("m1", "user-1", "帮我看下这个", now.Add(-time.Second)))
	m2 := enqueueParkTestEvent(t, store, debounceTestEvent("m2", "user-2", "路过", now))
	m2.backlogProbe.Attempts = 2 // 重试当场评，带上已登记的第一条。

	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m1); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m1 handled=%v outcome=%q", handled, outcome)
	}
	ctx := withLLMUsageContext(context.Background(), m2)
	ctx = runtime.withDebugTraceContext(ctx, m2)
	ctx = withOutboundTurn(ctx, m2.backlogProbe.ID)

	reboundCtx, routed, _, handled, outcome := runtime.prepareMessageEventWithContext(ctx, m2)
	if !handled || outcome != "replied_proactive" || routed.MessageID != "m1" {
		t.Fatalf("routed=%s handled=%v outcome=%q", routed.MessageID, handled, outcome)
	}
	if state := debugTraceFromContext(reboundCtx); state == nil || state.event.MessageID != "m1" {
		t.Fatalf("debugTrace state = %#v, want bound to m1", state)
	}
	if turn := outboundTurnID(reboundCtx); turn != m1.backlogProbe.ID {
		t.Fatalf("outboundTurnID = %q, want m1 probe ID %q (not m2 %q)", turn, m1.backlogProbe.ID, m2.backlogProbe.ID)
	}
	if usage := llmUsageFromContext(reboundCtx); usage == nil || usage.event.MessageID != "m1" {
		t.Fatalf("llmUsageFromContext = %#v, want m1", usage)
	}
}

type proactivePurposeLLMProvider struct {
	mu          sync.Mutex
	routerReply string
	replyCalls  map[string]int
}

func (p *proactivePurposeLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	purpose := llmUsagePurposeFromContext(ctx)
	msgID := ""
	if usage := llmUsageFromContext(ctx); usage != nil {
		msgID = strings.TrimSpace(usage.event.MessageID)
	}
	for _, msg := range req.Messages {
		if strings.Contains(msg.Content, "发送前审核器") {
			return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: `{"send_confidence":0.99,"reason":"审核放行"}`}, nil
		}
	}
	if purpose == "proactive_reply_router" {
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: p.routerReply}, nil
	}
	if purpose == PurposeReply {
		p.mu.Lock()
		if p.replyCalls == nil {
			p.replyCalls = map[string]int{}
		}
		p.replyCalls[msgID]++
		p.mu.Unlock()
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: "独立回复给消息 " + msgID}, nil
	}
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: `{"send_confidence":0.99,"reason":"默认通过"}`}, nil
}

// 同一防抖批里多个不同发送者都被判为在跟机器人说话时，按发送者各自独立发起回复轮次，
// 各自拥有独立的回复正文、调试轨迹、SSE 进度推送与最终事件记录，不靠单轮手写拆条。
func TestFlushProactiveRouteParkRepliesCrossSenderTargetsIndependently(t *testing.T) {
	cfg := BotConfig{
		BotAccount:              "42",
		DebugModeEnabled:        boolPointer(true),
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
		Participation: &ParticipationPreferences{
			Desire:             25,
			CooldownSeconds:    30,
			ChatLevel:          "minimal",
			MergeWindowSeconds: 1,
		},
	}
	provider := &proactivePurposeLLMProvider{
		routerReply: `{"relevance":{"directed":true,"reason":"user-2 在问机器人"},"chat_in":{"score":0.10,"reason":"不需要闲聊"},"burst_1":{"reason":"user-1 也在问机器人","directed":true}}`,
	}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		runtime.clearProactiveRouteParks()
	})
	runtime.mu.Lock()
	runtime.running = true
	runtime.runCtx = ctx
	runtime.mu.Unlock()
	store := newMemoryInboundEventStore()
	runtime.SetInboundEventStore(store)
	runtime.proactiveRouteDebounce = 40 * time.Millisecond
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	recordsCh := make(chan EventRecord, 64)
	runtime.SetEventListener(func(rec EventRecord) {
		select {
		case recordsCh <- rec:
		default:
		}
	})

	now := time.Now()
	m1 := enqueueParkTestEvent(t, store, debounceTestEvent("m1", "user-1", "嘉然帮我看下问题一", now.Add(-time.Second)))
	m2 := enqueueParkTestEvent(t, store, debounceTestEvent("m2", "user-2", "嘉然也帮我看下问题二", now))
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m1); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m1 handled=%v outcome=%q", handled, outcome)
	}
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m2); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m2 handled=%v outcome=%q", handled, outcome)
	}

	deadline := time.Now().Add(4 * time.Second)
	finalByID := map[string]EventRecord{}
	for time.Now().Before(deadline) {
		for {
			select {
			case rec := <-recordsCh:
				if rec.Outcome == "replied_proactive" {
					finalByID[rec.MessageID] = rec
				}
			default:
				goto checked
			}
		}
	checked:
		if finalByID["m1"].Outcome == "replied_proactive" && finalByID["m2"].Outcome == "replied_proactive" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if finalByID["m1"].Outcome != "replied_proactive" || finalByID["m2"].Outcome != "replied_proactive" {
		t.Fatalf("both m1 and m2 should finish with replied_proactive, got: %#v", finalByID)
	}
	if !strings.Contains(finalByID["m1"].Reply, "m1") || !strings.Contains(finalByID["m2"].Reply, "m2") {
		t.Fatalf("each target must receive its own independent reply: m1=%q m2=%q", finalByID["m1"].Reply, finalByID["m2"].Reply)
	}

	replyTraceCount := map[string]int{}
	sawM1Selected := false
	for _, entry := range logs.entriesSnapshot() {
		if entry.Action != "debug_trace" {
			continue
		}
		phase, _ := entry.Metadata["phase"].(string)
		purpose, _ := entry.Metadata["purpose"].(string)
		if entry.Target == "m1" && phase == "proactive_route_selected" {
			sawM1Selected = true
		}
		if phase == "model_request" && purpose == PurposeReply {
			replyTraceCount[entry.Target]++
		}
	}
	if !sawM1Selected {
		t.Fatal("m1 trace missing proactive_route_selected marker")
	}
	if replyTraceCount["m1"] < 1 || replyTraceCount["m2"] < 1 {
		t.Fatalf("each independent target must record its own reply model trace, got: %#v", replyTraceCount)
	}
}

// 攒满条数上限当场评分且命中多个不同发送者时，主目标返回给当前 worker，其余发送者各自起独立回复。
func TestPrepareMessageEventWithContextLaunchesCrossSenderPeerIndependently(t *testing.T) {
	cfg := BotConfig{
		BotAccount:              "42",
		DebugModeEnabled:        boolPointer(true),
		ProactiveReplyChance:    1,
		ProactiveReplyThreshold: 0.8,
		Participation: &ParticipationPreferences{
			Desire:             25,
			CooldownSeconds:    30,
			ChatLevel:          "minimal",
			MergeWindowSeconds: 3,
		},
	}
	routerReply := `{"relevance":{"directed":true,"reason":"user-2 在问机器人"},"chat_in":{"score":0.10,"reason":"不闲聊"},"burst_1":{"reason":"user-1 也在问机器人","directed":true}}`
	runtime, provider, store := parkTestRuntime(t, cfg, routerReply, "单独回给 user-1")
	runtime.proactiveRouteDebounce = time.Second
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)

	recordsCh := make(chan EventRecord, 32)
	runtime.SetEventListener(func(rec EventRecord) {
		select {
		case recordsCh <- rec:
		default:
		}
	})

	now := time.Now()
	m1 := enqueueParkTestEvent(t, store, debounceTestEvent("m1", "user-1", "嘉然帮我看下", now.Add(-time.Second)))
	m2 := enqueueParkTestEvent(t, store, debounceTestEvent("m2", "user-2", "嘉然也回我一下", now))
	m2.backlogProbe.Attempts = 2 // 重试当场评，带上已登记的第一条。
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), m1); handled || outcome != "merged_into_backlog_turn" {
		t.Fatalf("m1 handled=%v outcome=%q", handled, outcome)
	}
	ctx := runtime.withDebugTraceContext(withLLMUsageContext(context.Background(), m2), m2)
	_, routed, _, handled, outcome := runtime.prepareMessageEventWithContext(ctx, m2)
	if !handled || outcome != "replied_proactive" || routed.MessageID != "m2" {
		t.Fatalf("primary routed=%s handled=%v outcome=%q", routed.MessageID, handled, outcome)
	}
	if len(routed.backlogTurn) != 0 || len(routed.burstPeers) != 0 {
		t.Fatalf("m2 不应夹带 m1（m1 已独立发起回复）：backlogTurn=%#v burstPeers=%#v", routed.backlogTurn, routed.burstPeers)
	}
	if got := waitRouterCalls(provider, 2, 5*time.Second); got < 2 {
		t.Fatalf("expected peer m1 to run independent reply, llm calls=%d", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	m1Replied := false
	for time.Now().Before(deadline) && !m1Replied {
		select {
		case rec := <-recordsCh:
			if rec.MessageID == "m1" && rec.Outcome == "replied_proactive" {
				m1Replied = true
			}
		case <-time.After(15 * time.Millisecond):
		}
	}
	if !m1Replied {
		t.Fatal("independent peer m1 did not complete with replied_proactive")
	}
}

// 连发批次里前面有带图吐槽、尾条是群友互相 @（如「发截图 → 真笑死了 → @别人 宝宝」），
// chat_in.target 指向 burst_1 时，应把 burst_1 作为闲聊插话目标，保留它的原图并避开无关尾条。
func TestSplitBurstRepliesSelectsChatInBurstTarget(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	imgEvent := debounceTestEvent("m1", "u1", "", now.Add(-6*time.Second))
	imgEvent.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.com/push-screenshot.png"}}}
	burst := []proactiveReplyCandidate{
		{Event: imgEvent, Text: "[图片]"},
		{Event: debounceTestEvent("m2", "u1", "真笑死了", now.Add(-3*time.Second)), Text: "真笑死了"},
	}
	current := debounceTestEvent("m3", "u1", "@Bob 宝宝", now)
	current.proactiveReply = true
	current.chatInReply = true

	no := false
	score := 0.82
	ratings := participationRatings{
		Relevance: participationRelevance{Directed: &no, Reason: "在喊 Bob"},
		ChatIn:    participationRating{Score: &score, Reason: "推送截图很有槽点", Target: "burst_1"},
		Burst: map[int]participationRelevance{
			1: {Directed: &no, Reason: "全群分享截图"},
			2: {Directed: &no, Reason: "配文吐槽"},
		},
	}

	primary, primaryText, _, allowed := runtime.splitBurstReplies(current, "@Bob 宝宝", burst, ratings, true)
	if !allowed {
		t.Fatal("expected burst_1 chat_in target to be allowed")
	}
	if primary.MessageID != "m1" || primaryText != "[图片]" {
		t.Fatalf("primary=%s text=%q, want m1/[图片]", primary.MessageID, primaryText)
	}
	if !primary.chatInReply || !primary.proactiveReply || primary.routingDirected {
		t.Fatalf("flags chatIn=%v proactive=%v directed=%v, want true/true/false", primary.chatInReply, primary.proactiveReply, primary.routingDirected)
	}
	if len(primary.burstPeers) != 0 || len(primary.burstTargets) != 0 {
		t.Fatalf("unexpected peers=%#v targets=%#v", primary.burstPeers, primary.burstTargets)
	}

	// 支持按消息 ID 或 burst=k 写法指定目标。
	ratings.ChatIn.Target = "m1"
	primary, _, _, allowed = runtime.splitBurstReplies(current, "@Bob 宝宝", burst, ratings, true)
	if !allowed || primary.MessageID != "m1" {
		t.Fatalf("message_id target got primary=%s allowed=%v, want m1", primary.MessageID, allowed)
	}
	ratings.ChatIn.Target = "burst=2"
	primary, _, _, allowed = runtime.splitBurstReplies(current, "@Bob 宝宝", burst, ratings, true)
	if !allowed || primary.MessageID != "m2" {
		t.Fatalf("burst=2 target got primary=%s allowed=%v, want m2", primary.MessageID, allowed)
	}

	// 未指定、指向 current 或越界时回落到 current。
	for _, fallbackTarget := range []string{"", "current", "burst_99"} {
		ratings.ChatIn.Target = fallbackTarget
		primary, _, _, allowed = runtime.splitBurstReplies(current, "@Bob 宝宝", burst, ratings, true)
		if !allowed || primary.MessageID != "m3" {
			t.Fatalf("target=%q got primary=%s allowed=%v, want fallback m3", fallbackTarget, primary.MessageID, allowed)
		}
	}

	// 不同发送者：burst_2 明确叫机器人，同时 chat_in.target 指向 burst_1，两条拆成各自独立目标。
	yes := true
	burst[1].Event.UserID = "u2"
	ratings.ChatIn.Target = "burst_1"
	ratings.Burst[2] = participationRelevance{Directed: &yes, Reason: "在叫机器人"}
	primary, _, _, allowed = runtime.splitBurstReplies(current, "@Bob 宝宝", burst, ratings, true)
	if !allowed || primary.MessageID != "m1" || !primary.chatInReply {
		t.Fatalf("coexistence primary=%s chatIn=%v allowed=%v, want m1 chatIn", primary.MessageID, primary.chatInReply, allowed)
	}
	if len(primary.burstPeers) != 1 || primary.burstPeers[0].Event.MessageID != "m2" || !primary.burstPeers[0].Event.routingDirected {
		t.Fatalf("coexistence peers=%#v, want directed m2", primary.burstPeers)
	}
}

// 合并评分里没在等回应的连发不单独拉起回复；闲聊分达标、又被选为插话目标时才接，仍记成在跟它说话。
func TestSplitBurstRepliesAsideNeedsChatScore(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	burst := []proactiveReplyCandidate{{Event: debounceTestEvent("m1", "u1", "恶心啊", now.Add(-time.Second)), Text: "恶心啊"}}
	current := debounceTestEvent("m2", "u2", "晚上吃啥", now)
	yes, no, score := true, false, 0.8
	ratings := participationRatings{
		Relevance: participationRelevance{Directed: &no, Reason: "问别人"},
		ChatIn:    participationRating{Score: &score, Reason: "接着吐槽", Target: "burst_1"},
		Burst:     map[int]participationRelevance{1: {Directed: &yes, ExpectsReply: &no, Reason: "接机器人的话吐槽"}},
	}
	routed, _, _, allowed := runtime.splitBurstReplies(current, "晚上吃啥", burst, ratings, false)
	if allowed {
		t.Fatalf("没在等回应的连发不该必回：%s", routed.MessageID)
	}
	if !strings.Contains(routed.routingReason, "没在等回应") {
		t.Fatalf("日志没写明为什么没回：%s", routed.routingReason)
	}
	current.proactiveReply, current.chatInReply = true, true
	routed, _, _, allowed = runtime.splitBurstReplies(current, "晚上吃啥", burst, ratings, true)
	if !allowed || routed.MessageID != "m1" || !routed.chatInReply || !routed.routingDirected || len(routed.burstPeers) != 0 {
		t.Fatalf("primary=%s allowed=%v chatIn=%v directed=%v peers=%d", routed.MessageID, allowed, routed.chatInReply, routed.routingDirected, len(routed.burstPeers))
	}
}

// 批量路由附带图片按 current → quoted → burst 顺序标注并最多保留 4 张，对话稿里带出图序映射。
func TestCollectProactiveRouteMediaOrderAndCap(t *testing.T) {
	now := time.Now()
	imgMsg := func(id, user, url string) proactiveReplyCandidate {
		ev := debounceTestEvent(id, user, "", now)
		ev.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"url": url}}}
		return proactiveReplyCandidate{Event: ev, Text: "[图片]"}
	}
	b1 := imgMsg("m1", "u1", "https://example.com/1.png")
	b2 := imgMsg("m2", "u1", "https://example.com/2.png")
	b3 := imgMsg("m3", "u1", "https://example.com/3.png")
	cur := imgMsg("m4", "u2", "https://example.com/cur.png")
	cur.Event.Quoted = &QuotedMessage{
		MessageID: "m0",
		Segments:  []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.com/quoted.png"}}},
	}

	extraURLs, labels := collectProactiveRouteMedia([]proactiveReplyCandidate{b1, b2, b3, cur})
	// current 占 1 张、quoted 占 1 张，burst 最多补最近 2 张（m2、m3），总计 4 张。
	if len(extraURLs) != 2 || extraURLs[0] != "https://example.com/2.png" || extraURLs[1] != "https://example.com/3.png" {
		t.Fatalf("extraURLs = %#v, want [2.png, 3.png]", extraURLs)
	}
	wantLabels := []string{
		"图1=[current] 的图片",
		"图2=[current] 引用消息的图片",
		"图3=[burst=2] 的图片",
		"图4=[burst=3] 的图片",
	}
	if strings.Join(labels, "|") != strings.Join(wantLabels, "|") {
		t.Fatalf("labels = %#v, want %#v", labels, wantLabels)
	}

	payload := proactiveReplyPayload{
		CurrentText:      "这图啥情况",
		CurrentSender:    "Bob",
		RouteMediaLabels: labels,
		Candidates: []proactiveReplyCandidatePayload{
			{MessageID: "m1", UserID: "u1"},
			{MessageID: "m2", UserID: "u1"},
			{MessageID: "m3", UserID: "u1"},
			{MessageID: "m4", UserID: "u2", IsCurrent: true},
		},
	}
	transcript := proactiveReplyTranscript(payload)
	if !strings.Contains(transcript, `附带图片按顺序对应：图1=[current] 的图片，图2=[current] 引用消息的图片，图3=[burst=2] 的图片，图4=[burst=3] 的图片`) {
		t.Fatalf("transcript missing route media label mapping:\n%s", transcript)
	}
}

const chatInRoute = `{"relevance":{"directed":false,"reason":"群友之间"},"chat_in":{"score":0.95,"reason":"正好能接"}}`

// 12-15 自审：禁言期间照常判断时，不点名的消息进了等待批，到点直接生成回复，生成完才在
// 发送那步被禁言拦下。现在当场评，评中了也只记「判断该回」，不生成。
func TestMutedJudgeOnlySkipsRouteParkAndGeneration(t *testing.T) {
	runtime, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.5, MutedReplyJudgmentEnabled: boolPointer(true)}, chatInRoute, "不该生成的回复")
	runtime.proactiveRouteDebounce = 300 * time.Millisecond
	event := enqueueParkTestEvent(t, store, debounceTestEvent("message-1", "user-1", "这个报错应该怎么处理？", time.Now()))
	runtime.setBotMute(event, botMuteState{PersonalUntil: time.Now().Add(10 * time.Minute), CheckedAt: time.Now()})

	_, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), event)
	if handled || outcome == "merged_into_backlog_turn" {
		t.Fatalf("muted judge-only must not park or reply: handled=%v outcome=%q", handled, outcome)
	}
	time.Sleep(500 * time.Millisecond)
	if got := len(provider.requestsSnapshot()); got != 1 {
		t.Fatalf("only the judgment should call the model, calls=%d", got)
	}
}

// 已经在等待批里的消息，等的这几秒机器人被禁言了：到点不评也不生成。
func TestRouteParkFlushSkipsWhenMuted(t *testing.T) {
	runtime, provider, store := parkTestRuntime(t, BotConfig{BotAccount: "42", ProactiveReplyChance: 1, ProactiveReplyThreshold: 0.5}, chatInRoute, "不该生成的回复")
	runtime.proactiveRouteDebounce = 300 * time.Millisecond
	event := enqueueParkTestEvent(t, store, debounceTestEvent("message-1", "user-1", "这个报错应该怎么处理？", time.Now()))
	if _, _, _, outcome := runtime.prepareMessageEvent(context.Background(), event); outcome != "merged_into_backlog_turn" {
		t.Fatalf("outcome=%q", outcome)
	}
	runtime.setBotMute(event, botMuteState{PersonalUntil: time.Now().Add(10 * time.Minute), CheckedAt: time.Now()})
	time.Sleep(700 * time.Millisecond)
	if got := len(provider.requestsSnapshot()); got != 0 {
		t.Fatalf("muted park flush still called the model %d times", got)
	}
	if record := latestEventRecord(runtime, "message-1"); record.Outcome != "ignored_bot_muted" {
		t.Fatalf("park placeholder should settle as muted: %+v", record)
	}
}
