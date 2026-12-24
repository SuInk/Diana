// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func pokeEnvelope(t *testing.T) oneBotEnvelope {
	t.Helper()
	raw := []byte(`{
		"post_type": "notice",
		"notice_type": "notify",
		"sub_type": "poke",
		"group_id": 20002,
		"user_id": 10005,
		"target_id": 10000,
		"self_id": 10000,
		"time": 1700000000
	}`)
	var envelope oneBotEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestMessageEventFromEnvelopeParsesPoke(t *testing.T) {
	event := messageEventFromEnvelope(pokeEnvelope(t))
	if event.Kind != EventKindNotice || event.SubType != "poke" {
		t.Fatalf("event = %#v", event)
	}
	if event.UserID != "10005" || event.TargetID != "10000" || event.GroupID != "20002" {
		t.Fatalf("ids = %#v", event)
	}
}

func pokeTestEvent() MessageEvent {
	return MessageEvent{
		Kind:     EventKindNotice,
		SubType:  "poke",
		SelfID:   "10000",
		UserID:   "10005",
		TargetID: "10000",
		GroupID:  "20002",
	}
}

// 被戳走主聊天：人设、发言者身份和最近聊天都和平常回复一样。12-07 生产里主人戳
// 机器人，旧的旁路提示词只带昵称，模型回「怎么啦 Winter」，没认出是主人。
func TestHandlePokeNoticeGoesThroughMainChat(t *testing.T) {
	for _, tc := range []struct {
		userID string
		owner  bool
	}{{"10005", true}, {"10006", false}} {
		channel := &recordingChannel{}
		const joke = "想涨回去就多夸夸我嘛"
		const comeback = "这可不算夸我哦"
		provider := &capturingLLMProvider{reply: comeback}
		runtime := NewRuntime(BotConfig{
			BotAccount:       "10000",
			OwnerID:          "10005",
			PokeReplyEnabled: boolPointer(true),
			SystemPrompt:     "你是猫娘",
		}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		poke := pokeTestEvent()
		poke.UserID, poke.Time = tc.userID, time.Now().Unix()
		question := textEvent("111", tc.userID, "那我怎么涨分呀", poke.Time-15)
		question.GroupID, question.SelfID = poke.GroupID, poke.SelfID
		runtime.remember(question)
		previous := textEvent("112", poke.SelfID, joke, poke.Time-5)
		previous.GroupID, previous.SelfID, previous.Outbound = poke.GroupID, poke.SelfID, true
		runtime.remember(previous)
		if err := runtime.handleNotice(context.Background(), poke); err != nil {
			t.Fatal(err)
		}
		if sent := waitForSentText(t, channel, comeback); sent.GroupID != "20002" {
			t.Fatalf("sent = %#v", sent)
		}
		var prompt strings.Builder
		for _, message := range provider.requestSnapshot().Messages {
			prompt.WriteString(message.Content + "\n")
		}
		text := prompt.String()
		for _, want := range []string{"你是猫娘", question.RawMessage, joke, pokeCurrentMessageText, fmt.Sprintf(pokeTurnStatus, "[刚刚] ", "[刚刚] ")} {
			if !strings.Contains(text, want) {
				t.Fatalf("user %s main chat prompt missing %q:\n%s", tc.userID, want, text)
			}
		}
		if strings.Count(text, pokeResponseOptions) != 1 || strings.Contains(text, "可以得意一下") || strings.Contains(text, "按你俩平时") {
			t.Fatal("戳一戳应只提示一次回应选项，不附加接话脚本")
		}
		if got := strings.Contains(text, currentSpeakerIdentityMarker+promptSpeakerOwner); got != tc.owner {
			t.Fatalf("user %s owner marker = %v, want %v:\n%s", tc.userID, got, tc.owner, text)
		}

		if calls := recordedCallsByAction(channel.callsSnapshot(), "group_poke"); len(calls) != 0 {
			t.Fatalf("unexpected poke alongside text reply: %#v", calls)
		}

		// 冷却期内的第二次戳只进历史，不再触发回复。
		calls := provider.callCount()
		if err := runtime.handleNotice(context.Background(), poke); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if provider.callCount() != calls {
			t.Fatalf("user %s cooldown poke reached the model", tc.userID)
		}
	}
}

func TestHandlePokeNoticeGates(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: "嗯？"}
	factory := func() (LLMProvider, error) { return provider, nil }

	// 开关默认关：一言不发。
	off := NewRuntime(BotConfig{BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, factory)
	if err := off.handleNotice(context.Background(), pokeTestEvent()); err != nil {
		t.Fatal(err)
	}

	// 戳的不是机器人：不掺和别人互戳。
	on := NewRuntime(BotConfig{BotAccount: "10000", PokeReplyEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, factory)
	other := pokeTestEvent()
	other.TargetID = "10006"
	if err := on.handleNotice(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	// 机器人戳自己（有实现会回环）：同样忽略。
	self := pokeTestEvent()
	self.UserID = "10000"
	if err := on.handleNotice(context.Background(), self); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if len(channel.sentSnapshot()) != 0 || provider.callCount() != 0 {
		t.Fatalf("gated pokes replied: %#v", channel.sentSnapshot())
	}
}

func TestClaimPokeReplyCooldown(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	if !runtime.claimPokeReply("bot", "10005", now) {
		t.Fatal("first claim rejected")
	}
	if runtime.claimPokeReply("bot", "10005", now.Add(pokeReplyCooldown/2)) {
		t.Fatal("cooldown not enforced")
	}
	// 不同的人互不影响，冷却过了再戳能回。
	if !runtime.claimPokeReply("bot", "10006", now) {
		t.Fatal("other user blocked")
	}
	if !runtime.claimPokeReply("bot", "10005", now.Add(pokeReplyCooldown+time.Second)) {
		t.Fatal("expired cooldown still blocking")
	}
}

// 线上排队期间，上轮已经答完。戳一戳不应接管上轮，也不该检索同名的旧记忆。
func TestPokeTurnDoesNotCarryEarlierQuestion(t *testing.T) {
	channel := &recordingChannel{}
	provider := &chatGatewayScriptProvider{handler: func(_ context.Context, index int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
		if index == 0 {
			return &llm.GenerateResponse{Text: "戳回去，顺带说一句上个话题", ToolCalls: []llm.ToolCall{{
				ID: "back", Name: "social", Arguments: map[string]any{"action": "poke"},
			}}}, nil
		}
		return &llm.GenerateResponse{Text: `<silent reason="已回应"/>`}, nil
	}}
	rt := NewRuntime(BotConfig{BotAccount: "10000", Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	now := time.Now().Unix()
	question := textEvent("123", "10005", "科研世家是不是最厉害的", now-30)
	question.Platform, question.GroupID, question.SelfID = PlatformOneBotV11, "20002", "10000"
	rt.remember(question)
	notice := pokeTestEvent()
	notice.Time, notice.Platform = now, question.Platform
	event, ok := rt.rememberReceivedPoke(notice)
	if !ok {
		t.Fatal("missing poke")
	}
	event.RawMessage = pokeCurrentMessageText
	event.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": pokeCurrentMessageText}}}
	if len(pendingEarlierMessages([]MessageEvent{question, event}, event, 1)) != 1 {
		t.Fatal("fixture should reproduce the pending question before the poke")
	}
	if memoryRetrievalText(event, pokeCurrentMessageText) != "" || earlierRecallQuery(event, pokeCurrentMessageText, []MessageEvent{question}) != "" {
		t.Fatal("poke triggered memory recall")
	}
	// 模拟戳一戳到达后才发完的上一轮答案，不能把它当成对方在接的梗。
	answer := textEvent("124", event.SelfID, "科研世家总属性最高", now+1)
	answer.Platform, answer.GroupID, answer.SelfID, answer.Outbound = event.Platform, event.GroupID, event.SelfID, true
	rt.remember(answer)
	if _, err := rt.replyAndRecord(context.Background(), event, pokeCurrentMessageText, "replied_poke"); err != nil {
		t.Fatal(err)
	}
	if len(provider.calls) != 1 || len(channel.sentSnapshot()) != 0 {
		t.Fatalf("回戳不应附带进度消息或再次调用模型，调用 %d 次，发出 %v", len(provider.calls), channel.sentSnapshot())
	}
	req := provider.calls[0].req
	if requestMessagesContain(req.Messages, "<burst_carry>") || !requestMessagesContain(req.Messages, queuedPokeTurnStatus) || requestMessagesContain(req.Messages, "戳你的人上次发言") || requestMessagesContain(req.Messages, "当轮没有发出回复") {
		t.Fatal("expected only the poke instruction, without a carry-over reminder")
	}
	var description string
	for _, tool := range req.Tools {
		if tool.Name == "social" {
			description = tool.Description
		}
	}
	if !strings.Contains(description, "user_id 默认为当前发送者") || strings.Contains(description, "顺手用") {
		t.Fatalf("missing poke rules in social: %s", description)
	}
	calls := recordedCallsByAction(channel.callsSnapshot(), "group_poke")
	if len(calls) != 1 || stringFromAny(calls[0].params["user_id"]) != event.UserID || len(channel.sentSnapshot()) != 0 {
		t.Fatalf("expected only a poke back, got %#v and %#v", calls, channel.sentSnapshot())
	}
}

func TestPokeDoesNotClaimPhotosOrPolluteLaterRecall(t *testing.T) {
	rt := pokeTestRuntime(&recordingChannel{})
	poke := textEvent("local-poke-id", "555", pokeCurrentMessageText, 1000)
	poke.SubType = pokeHistorySubType
	photo := photoEvent("photo", "555", 995)
	next := textEvent("question", "555", "这图怎么样", 1002)
	history := []MessageEvent{photo, poke}
	if got := rt.replyDependencyImages(history, poke, nil, "10000", nil); len(got) != 0 {
		t.Fatalf("poke took over photos: %v", got)
	}
	if got := rt.replyDependencyImages(history, next, nil, "10000", nil); len(got) != 1 {
		t.Fatalf("normal question lost photo: %v", got)
	}
	if got := earlierRecallQuery(next, next.RawMessage, history); strings.Contains(got, "戳一戳") || !strings.Contains(got, next.RawMessage) {
		t.Fatalf("unexpected recall query: %q", got)
	}
}

// 同样是顺手戳一下，只有被戳时的回戳才算完成回复。
func TestPrivatePokeBackEndsTurnButOrdinaryPokeDoesNot(t *testing.T) {
	for _, tc := range []struct {
		name, subtype, text     string
		wantCalls, wantMessages int
	}{
		{"回戳", pokeHistorySubType, pokeCurrentMessageText, 1, 0},
		{"普通聊天主动戳人", "normal", "我回来啦", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &recordingChannel{}
			provider := &chatGatewayScriptProvider{handler: func(_ context.Context, index int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				if index == 0 {
					return &llm.GenerateResponse{ToolCalls: []llm.ToolCall{{
						ID: "poke", Name: "social", Arguments: map[string]any{"action": "poke"},
					}}}, nil
				}
				return &llm.GenerateResponse{Text: "欢迎回来"}, nil
			}}
			rt := NewRuntime(BotConfig{BotAccount: "10000", Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
				return provider, nil
			})
			event := textEvent("123", "555", tc.text, time.Now().Unix())
			event.Kind, event.GroupID, event.SubType = EventKindPrivate, "", tc.subtype
			event.Platform, event.SelfID = PlatformOneBotV11, "10000"
			if _, err := rt.replyAndRecord(context.Background(), event, tc.text, "replied"); err != nil {
				t.Fatal(err)
			}
			calls := recordedCallsByAction(channel.callsSnapshot(), "friend_poke")
			if len(calls) != 1 || len(provider.calls) != tc.wantCalls || len(channel.sentSnapshot()) != tc.wantMessages {
				t.Fatalf("戳人 %d 次，调用模型 %d 次，文字 %v", len(calls), len(provider.calls), channel.sentSnapshot())
			}
		})
	}
}

func TestPrivatePokeSilenceDoesNotCloseConversation(t *testing.T) {
	channel := &recordingChannel{}
	provider := &capturingLLMProvider{reply: `<silent reason="刚聊完"/>`}
	rt := NewRuntime(BotConfig{BotAccount: "10000", Platform: PlatformOneBotV11}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := textEvent("local-poke-id", "555", pokeCurrentMessageText, time.Now().Unix())
	event.Kind, event.GroupID, event.SubType = EventKindPrivate, "", pokeHistorySubType
	event.Platform, event.SelfID = PlatformOneBotV11, "10000"
	outcome, err := rt.replyAndRecord(context.Background(), event, pokeCurrentMessageText, "replied_poke")
	if err != nil || outcome != "ignored_model_silent" || len(channel.sentSnapshot()) != 0 || rt.privateClosingCount(event, time.Now()) != 0 {
		t.Fatalf("private poke outcome = %s, err = %v, sent = %v, closing = %d", outcome, err, channel.sentSnapshot(), rt.privateClosingCount(event, time.Now()))
	}
}

func TestPokeTurnConversationTiming(t *testing.T) {
	rt := &Runtime{}
	cfg := BotConfig{BotAccount: "10000"}
	fresh := fmt.Sprintf(pokeTurnStatus, "[刚刚] ", "[刚刚] ")
	const now = 9000
	poke := textEvent("poke", "10005", pokeCurrentMessageText, now)
	poke.SelfID, poke.SubType = "10000", pokeHistorySubType
	praise := textEvent("one", poke.UserID, "你真厉害", now-15)
	answer := textEvent("two", poke.SelfID, "嘿嘿，那当然", now-10)
	answer.Outbound = true
	old, oldAnswer := praise, answer
	old.Time, oldAnswer.Time = now-37*60, now-37*60+5
	other := textEvent("other", "10006", "轮到我了", now-8)
	toOther := answer
	toOther.Quoted = &QuotedMessage{UserID: other.UserID}
	memberToOther := praise
	memberToOther.MentionTargets = []MessageMention{{UserID: other.UserID}}
	priorPoke := poke
	priorPoke.MessageID, priorPoke.Time = "prior", now-3
	queued := answer
	queued.Time = now + 1
	unknown := praise
	unknown.Time = 0
	for _, tc := range []struct {
		name    string
		history []MessageEvent
		want    string
	}{
		{"刚夸完", []MessageEvent{praise, answer, poke}, fresh},
		{"刚聊完又发了表情", []MessageEvent{praise, answer, stickerEvent("sticker", poke.SelfID, now-5)}, fresh},
		{"同一人隔久了仍给出间隔", []MessageEvent{old, oldAnswer}, fmt.Sprintf(pokeTurnStatus, "[37分钟前] ", "[36分钟前] ")},
		{"两边按各自时间", []MessageEvent{old, answer}, fmt.Sprintf(pokeTurnStatus, "[37分钟前] ", "[刚刚] ")},
		{"中间已经换人", []MessageEvent{old, oldAnswer, other, toOther}, standalonePokeTurnStatus},
		{"没有时间戳", []MessageEvent{unknown, answer}, standalonePokeTurnStatus},
		{"群友换人", []MessageEvent{praise, answer, other}, standalonePokeTurnStatus},
		{"机器人在回别人", []MessageEvent{praise, toOther}, standalonePokeTurnStatus},
		{"夸的是别人", []MessageEvent{memberToOther, answer}, standalonePokeTurnStatus},
		{"上次戳过", []MessageEvent{praise, answer, priorPoke}, standalonePokeTurnStatus},
		{"排队优先", []MessageEvent{praise, answer, queued}, queuedPokeTurnStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rt.pokeTurnHint(poke, tc.history, cfg); got != tc.want {
				t.Fatalf("提示不符：%s", got)
			}
		})
	}
	// 私聊发出和收到都可能以对方账号存档。
	poke.Kind, praise.Kind, answer.Kind = EventKindPrivate, EventKindPrivate, EventKindPrivate
	poke.GroupID, praise.GroupID, answer.GroupID = "", "", ""
	answer.UserID = poke.UserID
	if got := rt.pokeTurnHint(poke, []MessageEvent{praise, answer}, cfg); got != fresh {
		t.Fatalf("私聊误判发言方：%s", got)
	}
}

func TestPokeChecksLastDirectMessageBeforeSuggestingAnswer(t *testing.T) {
	cfg := BotConfig{BotAccount: "10000"}
	poke := textEvent("poke", "10005", pokeCurrentMessageText, 8000)
	poke.SelfID, poke.SubType = cfg.BotAccount, pokeHistorySubType
	question := textEvent("10101", poke.UserID, "怎么算面积？", 7700)
	question.ToMe = true
	other := textEvent("10102", "10006", "路过", 7900)
	card := textEvent("10103", poke.SelfID, "视频简介", 7902)
	card.Outbound = true
	answered := textEvent("10104", poke.UserID, "谢谢", 7950)
	queued := card
	queued.Time = 8001
	history := []MessageEvent{question, other, card}
	for _, tc := range []struct {
		name, outcome string
		delivered     OutboundDelivery
		extra         []MessageEvent
		want          bool
	}{
		{"错误后有其他消息", "error_silent", OutboundDelivery{}, nil, true},
		{"模型未作答", "ignored_model_silent", OutboundDelivery{}, nil, true},
		{"已发图", "ignored_model_silent", OutboundDelivery{Images: 1}, nil, false},
		{"已答", "replied", OutboundDelivery{}, nil, false},
		{"并入另一轮", "superseded_follow_up", OutboundDelivery{}, nil, false},
		{"尚在处理", "pending", OutboundDelivery{}, nil, false},
		{"后来本人已换话题", "error_silent", OutboundDelivery{}, []MessageEvent{answered}, false},
		{"排队期间已经回答", "error_silent", OutboundDelivery{}, []MessageEvent{queued}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := EventRecord{Kind: question.Kind, UserID: question.UserID, GroupID: question.GroupID, MessageID: question.MessageID, Outcome: tc.outcome, Delivery: tc.delivered}
			rt := &Runtime{recent: []EventRecord{rec}}
			got := rt.pokeTurnHint(poke, append(history, tc.extra...), cfg)
			if strings.Contains(got, "当轮没有发出回复") != tc.want || (tc.want && (!strings.Contains(got, "10101") || !strings.Contains(got, "5分钟前"))) {
				t.Fatal(got)
			}
			rt.recent[0].GroupID = "99999"
			if got := rt.pokeTurnHint(poke, history, cfg); got != standalonePokeTurnStatus {
				t.Fatal("串了其他群的记录", got)
			}
		})
	}
}
