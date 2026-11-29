// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func consecutiveTestEvent(userID string) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: userID}
}

// 截图里的那一幕：同一个人连发「内容是什么？」和「@Diana」，两轮并发生成，
// 第二轮开跑时第一轮的答案还没写进历史，于是把同一件事完整答了两遍。
func TestBeginReplyTurnSeesAnInFlightTurnFromTheSameSpeaker(t *testing.T) {
	runtime := &Runtime{}
	event := consecutiveTestEvent("10001")
	now := time.Now()

	if _, ok := runtime.beginReplyTurn(event, now); ok {
		t.Fatal("第一轮不该看到上一轮")
	}
	previous, ok := runtime.beginReplyTurn(event, now.Add(2*time.Second))
	if !ok {
		t.Fatal("紧接着的第二轮没有看到上一轮")
	}
	if !previous.inFlight() {
		t.Fatalf("上一轮还没答完，应当标成 in-flight: %#v", previous)
	}
	block := consecutiveReplyContext(previous, event, time.Time{})
	if !strings.Contains(block, "正在回答") {
		t.Fatalf("并发那一路的提示词没说清状态: %q", block)
	}
	if !strings.Contains(block, "不要再说一遍") {
		t.Fatalf("提示词缺少「别重说」这条约束: %q", block)
	}
}

// 上一轮已经答完时，把答案开头带进提示词——让模型认出「这件事我答过」。
func TestBeginReplyTurnCarriesTheFinishedReply(t *testing.T) {
	runtime := &Runtime{}
	event := consecutiveTestEvent("10001")
	now := time.Now()

	runtime.beginReplyTurn(event, now)
	runtime.finishReplyTurn(event, "珂珂刚才撤回的内容是「海王」喵", now.Add(time.Second))

	previous, ok := runtime.beginReplyTurn(event, now.Add(3*time.Second))
	if !ok {
		t.Fatal("第二轮没有看到上一轮")
	}
	if previous.inFlight() {
		t.Fatalf("上一轮已经答完，不该还是 in-flight: %#v", previous)
	}
	block := consecutiveReplyContext(previous, event, time.Time{})
	if !strings.Contains(block, "海王") {
		t.Fatalf("上一轮的答案没有带进提示词: %q", block)
	}
	if !strings.Contains(block, "已经回答过") {
		t.Fatalf("提示词 = %q", block)
	}
}

// 过了时间窗就是新问题，不该被要求从简。
func TestBeginReplyTurnIgnoresStaleTurns(t *testing.T) {
	runtime := &Runtime{}
	event := consecutiveTestEvent("10001")
	now := time.Now()

	runtime.beginReplyTurn(event, now)
	runtime.finishReplyTurn(event, "上一轮说过的话", now.Add(time.Second))

	if _, ok := runtime.beginReplyTurn(event, now.Add(consecutiveReplyWindow+time.Second)); ok {
		t.Fatal("超出时间窗的上一轮仍然被算作「刚问过」")
	}
	// 过期痕迹要顺手清掉，不能靠「下次被读到」才删——不再开口的人会一直挂着。
	runtime.replyTurnMu.Lock()
	remaining := len(runtime.replyTurns)
	runtime.replyTurnMu.Unlock()
	if remaining != 1 {
		t.Fatalf("过期痕迹没有被清理，剩余 %d 条", remaining)
	}
}

// 群里两个人先后问不同的问题，本来就该各答各的。
func TestBeginReplyTurnDoesNotCrossSpeakers(t *testing.T) {
	runtime := &Runtime{}
	now := time.Now()

	runtime.beginReplyTurn(consecutiveTestEvent("10001"), now)
	if _, ok := runtime.beginReplyTurn(consecutiveTestEvent("10002"), now.Add(time.Second)); ok {
		t.Fatal("另一个人的轮次被算作了同一个人的连续消息")
	}
}

// 认不出发言人时不记：那会退回一个人人都命中的公共桶，
// 反而让不相干的两个人互相压制。
func TestBeginReplyTurnSkipsAnonymousEvents(t *testing.T) {
	runtime := &Runtime{}
	anonymous := MessageEvent{Kind: EventKindGroup, GroupID: "123456"}
	now := time.Now()

	runtime.beginReplyTurn(anonymous, now)
	if _, ok := runtime.beginReplyTurn(anonymous, now.Add(time.Second)); ok {
		t.Fatal("没有发言人身份的事件被记进了痕迹表")
	}
	runtime.replyTurnMu.Lock()
	tracked := len(runtime.replyTurns)
	runtime.replyTurnMu.Unlock()
	if tracked != 0 {
		t.Fatalf("匿名事件被记了 %d 条痕迹", tracked)
	}
}

// 这一轮最后没开口时不该留下「刚答过」：下一条消息会被无故要求从简。
func TestFinishReplyTurnIgnoresEmptyReplies(t *testing.T) {
	runtime := &Runtime{}
	event := consecutiveTestEvent("10001")
	now := time.Now()

	runtime.beginReplyTurn(event, now)
	runtime.finishReplyTurn(event, "   ", now.Add(time.Second))

	previous, ok := runtime.beginReplyTurn(event, now.Add(2*time.Second))
	if !ok {
		t.Fatal("同一时间窗内的上一轮应当仍然可见")
	}
	// 没说出口的轮次留在 in-flight 状态即可，但不能凭空多出一段「你说过的话」。
	if strings.TrimSpace(previous.reply) != "" {
		t.Fatalf("空回复被记了下来: %#v", previous)
	}
}

// 提示词要留出「这确实是另一件事」的余地，否则连续两个不同问题的第二个会被压成一句话。
func TestConsecutiveReplyContextAllowsGenuineNewTopics(t *testing.T) {
	block := consecutiveReplyContext(replyTurnRecord{startedAt: time.Now(), finishedAt: time.Now(), reply: "上一轮的答案"}, consecutiveTestEvent("10001"), time.Time{})
	if !strings.Contains(block, "另一件事") {
		t.Fatalf("提示词把所有后续消息都当成了追问: %q", block)
	}
}

// 只带答案开头：带全文既费预算，又会诱导模型照着改写一遍。
func TestTruncateReplyExcerptKeepsItShortAndSingleLine(t *testing.T) {
	long := strings.Repeat("很长的回答", 60)
	excerpt := truncateReplyExcerpt(long, consecutiveReplyExcerptRunes)
	if len([]rune(excerpt)) > consecutiveReplyExcerptRunes+1 {
		t.Fatalf("摘录过长: %d", len([]rune(excerpt)))
	}
	if !strings.HasSuffix(excerpt, "…") {
		t.Fatalf("截断没有留下省略号: %q", excerpt)
	}
	if got := truncateReplyExcerpt("第一行\n第二行", 100); got != "第一行 第二行" {
		t.Fatalf("换行没有压平: %q", got)
	}
}

// 并发登记不能打架：这条路径本来就是两轮同时开跑。
func TestBeginReplyTurnIsConcurrencySafe(t *testing.T) {
	runtime := &Runtime{}
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			event := consecutiveTestEvent("1000" + string(rune('0'+index%4)))
			runtime.beginReplyTurn(event, now)
			runtime.finishReplyTurn(event, "答案", now)
		}(i)
	}
	wg.Wait()
	runtime.replyTurnMu.Lock()
	tracked := len(runtime.replyTurns)
	runtime.replyTurnMu.Unlock()
	if tracked != 4 {
		t.Fatalf("并发登记后的痕迹数 = %d, want 4", tracked)
	}
}

// 答案发出前就补的那句交回来单独一轮时，要按「上一条没看到它」处理：已顾及就静默，
// 有新增只补新增，不能当成看了答案以后的追问。
func TestConsecutiveReplyContextForSupplementSentBeforeAnswer(t *testing.T) {
	finished := time.Unix(1_800_000_100, 0)
	previous := replyTurnRecord{startedAt: finished.Add(-5 * time.Second), finishedAt: finished, reply: "怎么啦？"}
	event := consecutiveTestEvent("10001")
	block := consecutiveReplyContext(previous, event, finished.Add(-2*time.Second))
	if !strings.Contains(block, "没看到它") || !strings.Contains(block, "怎么啦？") || !strings.Contains(block, "选择静默") || !strings.Contains(block, "只回应新增的部分") {
		t.Fatalf("supplement framing missing: %s", block)
	}
	if strings.Contains(block, "反驳或质疑") {
		t.Fatalf("supplement framed as a follow-up after reading the answer: %s", block)
	}
	after := consecutiveReplyContext(previous, event, finished.Add(10*time.Second))
	if !strings.Contains(after, "上一条答案已发出") || strings.Contains(after, "没看到它") {
		t.Fatalf("message sent after the answer must keep the follow-up framing: %s", after)
	}
}

// 生产回归：339213(问 +91) 刚回完 339216(印度)，1 秒后 339217 显式引用更早的
// 339212(人棍那条) 问「何意味，你搜索了吗」。不能再把它当成对 339216 的质疑或补充。
func TestConsecutiveReplyContextExplicitlyQuotingEarlierMessageDoesNotBindToPreviousReply(t *testing.T) {
	runtime := &Runtime{}
	now := time.Unix(1_800_000_100, 0)

	prevEvent := consecutiveTestEvent("10001")
	prevEvent.SelfID = "90001"
	prevEvent.MessageID = "339213"
	runtime.beginReplyTurn(prevEvent, now)
	runtime.finishReplyTurn(prevEvent, "印度，+91 是印度区号", now.Add(10*time.Second), "339216")

	nextEvent := consecutiveTestEvent("10001")
	nextEvent.SelfID = "90001"
	nextEvent.MessageID = "339217"
	nextEvent.Segments = []MessageSegment{
		{Type: "reply", Data: map[string]string{"id": "339212"}},
		{Type: "text", Data: map[string]string{"text": "何意味，你搜索了吗"}},
	}
	nextEvent.Quoted = &QuotedMessage{
		MessageID:  "339212",
		UserID:     "90001",
		GroupID:    "123456",
		SenderName: "Diana",
		RawMessage: "只是镜头切太近加抱膝缩成一团吧，别吓人（",
	}

	previous, ok := runtime.beginReplyTurn(nextEvent, now.Add(11*time.Second))
	if !ok {
		t.Fatal("时间窗内应读到上一轮记录")
	}
	// 无论是在上一条发出后还是发出前到达，显式引用了更早消息时都必须以被引用消息为对象。
	for name, arrivedAt := range map[string]time.Time{
		"after_finish":  now.Add(11 * time.Second),
		"before_finish": now.Add(9 * time.Second),
	} {
		block := consecutiveReplyContext(previous, nextEvent, arrivedAt)
		if !strings.Contains(block, "显式引用了另一条消息") || !strings.Contains(block, "不要顺着上一条回复的话题答偏") {
			t.Fatalf("%s: 缺少转向被引用消息的提醒: %s", name, block)
		}
		if strings.Contains(block, "反驳或质疑") || strings.Contains(block, "选择静默") || strings.Contains(block, "+91") {
			t.Fatalf("%s: 不应继续按上一条回复的追问/补发引导或重复上一条无关正文: %s", name, block)
		}
	}
}

// 显式引用刚发出的回复、上一轮触发消息或仅由运行时推断的语义指代，仍保持追问语义。
func TestConsecutiveReplyContextKeepsFollowUpWhenQuotingPreviousTurnOrSemantic(t *testing.T) {
	now := time.Unix(1_800_000_100, 0)
	previous := replyTurnRecord{
		startedAt:        now,
		finishedAt:       now.Add(5 * time.Second),
		reply:            "印度，+91 是印度区号",
		triggerMessageID: "339213",
		mergedTriggerIDs: []string{"339213b"},
		sentMessageIDs:   []string{"339216", "339216b"},
	}

	cases := map[string]*QuotedMessage{
		"quotes_previous_reply": {MessageID: "339216", UserID: "90001", GroupID: "123456"},
		"quotes_second_bubble":  {MessageID: "339216b", UserID: "90001", GroupID: "123456"},
		"quotes_own_trigger":    {MessageID: "339213", UserID: "10001", GroupID: "123456"},
		"quotes_merged_trigger": {MessageID: "339213b", UserID: "10001", GroupID: "123456"},
		"semantic_quote_only":   {MessageID: "339212", UserID: "90001", GroupID: "123456", Semantic: true},
	}
	for name, quoted := range cases {
		event := consecutiveTestEvent("10001")
		event.SelfID = "90001"
		event.MessageID = "339220"
		event.Quoted = quoted
		block := consecutiveReplyContext(previous, event, now.Add(8*time.Second))
		if !strings.Contains(block, "上一条答案已发出") || strings.Contains(block, "显式引用了另一条消息") {
			t.Fatalf("%s: 应当保持对上一条回复的追问语境: %s", name, block)
		}
	}
}

// 上一轮还在生成中时，新消息如果显式引用了更早的消息，不能被当成对正在处理那条的补充。
func TestConsecutiveReplyContextInFlightWithExplicitDifferentQuote(t *testing.T) {
	runtime := &Runtime{}
	now := time.Unix(1_800_000_100, 0)

	first := consecutiveTestEvent("10001")
	first.MessageID = "339213"
	runtime.beginReplyTurn(first, now)

	second := consecutiveTestEvent("10001")
	second.MessageID = "339217"
	second.Quoted = &QuotedMessage{MessageID: "339212", UserID: "90001", GroupID: "123456"}
	previous, ok := runtime.beginReplyTurn(second, now.Add(2*time.Second))
	if !ok || !previous.inFlight() {
		t.Fatalf("期望看到仍在进行的上一轮: ok=%v previous=%#v", ok, previous)
	}
	block := consecutiveReplyContext(previous, second, now.Add(2*time.Second))
	if !strings.Contains(block, "显式引用了别的消息") || strings.Contains(block, "合并回复") {
		t.Fatalf("进行中的上一轮不应把显式引用旧消息的新消息当成补充: %s", block)
	}
}

// 前一轮在长任务处理中时，如果当前消息显式引用了别的消息，提示词要提醒不要当成催进度。
func TestRunningReplyNoteDetectsExplicitDifferentQuote(t *testing.T) {
	runtime := &Runtime{}
	first := consecutiveTestEvent("10001")
	first.MessageID = "339213"
	ctx := withOutboundTurn(context.Background(), "turn-1")
	_, stop := runtime.startReplyProgress(ctx, first, nil)
	defer stop()

	quotedOther := consecutiveTestEvent("10001")
	quotedOther.MessageID = "339217"
	quotedOther.Quoted = &QuotedMessage{MessageID: "339212", UserID: "90001", GroupID: "123456"}
	note, quotedDifferent := runtime.runningReplyNote(quotedOther)
	if note == "" || !quotedDifferent {
		t.Fatalf("应当识别到显式引用了另一条消息: note=%q quotedDifferent=%v", note, quotedDifferent)
	}
	block := runningReplyContext(note, quotedDifferent)
	if !strings.Contains(block, "不是在催上一条") || strings.Contains(block, "根据实际进度简短回答") {
		t.Fatalf("runningReplyContext 未切换为按被引用消息作答: %s", block)
	}

	plainFollowUp := consecutiveTestEvent("10001")
	plainFollowUp.MessageID = "339218"
	if _, different := runtime.runningReplyNote(plainFollowUp); different {
		t.Fatal("未显式引用其他消息的催问不应标成 quotedDifferent")
	}
}

// 旧轮次晚结束时不能覆盖掉已经开始的新轮次记录。
func TestFinishReplyTurnDoesNotClobberNewerTurn(t *testing.T) {
	runtime := &Runtime{}
	now := time.Unix(1_800_000_100, 0)

	first := consecutiveTestEvent("10001")
	first.MessageID = "m1"
	second := consecutiveTestEvent("10001")
	second.MessageID = "m2"

	runtime.beginReplyTurn(first, now)
	runtime.beginReplyTurn(second, now.Add(time.Second))
	runtime.finishReplyTurn(first, "第一轮回复", now.Add(2*time.Second), "r1")

	third := consecutiveTestEvent("10001")
	third.MessageID = "m3"
	previous, ok := runtime.beginReplyTurn(third, now.Add(3*time.Second))
	if !ok {
		t.Fatal("应看到第二轮记录")
	}
	if previous.triggerMessageID != "m2" || !previous.inFlight() {
		t.Fatalf("第一轮结束覆盖了仍在进行的第二轮: %#v", previous)
	}
}

func TestOutboundTurnRecordsUniqueSentMessageIDs(t *testing.T) {
	if got := outboundTurnFromContext(context.Background()).sentMessageIDsSnapshot(); len(got) != 0 {
		t.Fatalf("nil turn 应返回空切片: %v", got)
	}
	ctx := withOutboundTurn(context.Background(), "turn-ids")
	turn := outboundTurnFromContext(ctx)
	turn.recordSentMessageID("")
	turn.recordSentMessageID(" 339216 ")
	turn.recordSentMessageID("339216")
	turn.recordSentMessageID("339217")
	got := turn.sentMessageIDsSnapshot()
	if len(got) != 2 || got[0] != "339216" || got[1] != "339217" {
		t.Fatalf("sentMessageIDsSnapshot = %v, want [339216 339217]", got)
	}
}

// 端到端回归：上一轮经真实发送链路记下送达的 message_id（42），紧接着下一轮显式
// 引用更早的 339212 时，发给模型的提示词不得按上一轮回复的追问或「接着上一条」引导。
func TestReplyToExplicitQuoteEarlierMessageEndToEnd(t *testing.T) {
	provider := &sequenceLLMProvider{
		replies: []string{"印度，+91 是印度区号", "没搜，是看刚才视频关键帧猜的"},
	}
	channel := &recordingChannel{}
	disabled := false
	cfg := BotConfig{
		Platform:                     PlatformTelegram,
		BotAccount:                   "90001",
		AgentEnabled:                 false,
		BotReplyLoopDetectionEnabled: &disabled,
		ReplyReferenceMode:           ReplyDecorationAuto,
	}.WithDefaults()
	runtime := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	now := time.Now().Unix()
	runtime.remember(MessageEvent{
		Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "123456",
		SelfID: "90001", UserID: "90001", MessageID: "339212", Time: now - 30,
		Outbound: true, RawMessage: "只是镜头切太近加抱膝缩成一团吧，别吓人（",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "只是镜头切太近加抱膝缩成一团吧，别吓人（"}}},
	})

	first := MessageEvent{
		Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "123456",
		SelfID: "90001", UserID: "10001", MessageID: "339213", Time: now - 10,
		RawMessage: "91是哪个国家",
		Segments: []MessageSegment{
			{Type: "reply", Data: map[string]string{"id": "339212"}},
			{Type: "text", Data: map[string]string{"text": "91是哪个国家"}},
		},
		Quoted: &QuotedMessage{
			MessageID: "339212", UserID: "90001", GroupID: "123456",
			SenderName: "Diana", RawMessage: "只是镜头切太近加抱膝缩成一团吧，别吓人（",
		},
	}
	if _, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "turn-339213"), first, first.RawMessage, "replied"); err != nil {
		t.Fatalf("first reply failed: %v", err)
	}

	second := MessageEvent{
		Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "123456",
		SelfID: "90001", UserID: "10001", MessageID: "339217", Time: now,
		RawMessage: "何意味，你搜索了吗",
		Segments: []MessageSegment{
			{Type: "reply", Data: map[string]string{"id": "339212"}},
			{Type: "text", Data: map[string]string{"text": "何意味，你搜索了吗"}},
		},
		Quoted: &QuotedMessage{
			MessageID: "339212", UserID: "90001", GroupID: "123456",
			SenderName: "Diana", RawMessage: "只是镜头切太近加抱膝缩成一团吧，别吓人（",
		},
	}
	if _, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "turn-339217"), second, second.RawMessage, "replied"); err != nil {
		t.Fatalf("second reply failed: %v", err)
	}
	var secondPrompt string
	for _, req := range provider.requestsSnapshot() {
		body := requestText(req)
		if strings.Contains(body, "何意味，你搜索了吗") && !strings.Contains(body, "发送前审核器") {
			secondPrompt = body
		}
	}
	if secondPrompt == "" {
		t.Fatal("未抓到第二轮主回复请求")
	}
	if !strings.Contains(secondPrompt, "显式引用了另一条消息") || !strings.Contains(secondPrompt, "不要顺着上一条回复的话题答偏") {
		t.Fatalf("第二轮提示词未转向被引用消息: %s", secondPrompt)
	}
	if strings.Contains(secondPrompt, "反驳或质疑") {
		t.Fatalf("第二轮提示词仍把显式引用旧消息当成追问上一条: %s", secondPrompt)
	}
	if strings.Contains(secondPrompt, "上一条刚回过 TA：接着上一条往下说") {
		t.Fatalf("第二轮提示词不应保留「上一条刚回过 TA」: %s", secondPrompt)
	}
}
