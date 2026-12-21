// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type replyWaitProvider struct {
	mu       sync.Mutex
	replies  []string
	relation string
	calls    int
}

func (p *replyWaitProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, directReplyTopicPrompt) {
			return &llm.GenerateResponse{Text: `{"relation":"` + p.relation + `","confidence":0.99}`}, nil
		}
		if strings.Contains(message.Content, "你是机器人回复的发送前审核器") {
			return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	reply := p.replies[min(p.calls, len(p.replies)-1)]
	p.calls++
	return asSendReply(req, &llm.GenerateResponse{Text: reply}), nil
}

func (p *replyWaitProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type replyWaitTurn struct {
	runtime *Runtime
	channel *recordingChannel
	root    MessageEvent
	done    chan error
}

func startReplyWaitTurn(provider *replyWaitProvider) replyWaitTurn {
	disabled := false
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{
		BotAccount: "42", BotReplyLoopDetectionEnabled: &disabled,
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	turn := replyWaitTurn{runtime: runtime, channel: channel, root: directedGroupMessage("root", "user-1", "我跟你说个事"), done: make(chan error, 1)}
	runtime.remember(turn.root)
	go func() {
		_, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), turn.root, turn.root.RawMessage, "replied")
		turn.done <- err
	}()
	return turn
}

func (turn replyWaitTurn) awaitHold(t *testing.T) {
	t.Helper()
	key := directReplyMergeKey(turn.root)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		turn.runtime.replyInterruptMu.Lock()
		active := turn.runtime.activeDirectReplies[key]
		held := active != nil && active.waiting != nil
		turn.runtime.replyInterruptMu.Unlock()
		if held {
			return
		}
	}
	t.Fatal("reply was not held")
}

func (turn replyWaitTurn) awaitSent(t *testing.T, want string) {
	t.Helper()
	select {
	case err := <-turn.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reply did not finish")
	}
	if sent := turn.channel.sentSnapshot(); len(sent) != 1 || sent[0].Text != want {
		t.Fatalf("sent=%#v, want %q", sent, want)
	}
}

func TestReplyWaitSendsDraftWhenNothingFollows(t *testing.T) {
	provider := &replyWaitProvider{replies: []string{`你说<wait seconds="0.2"/>`}}
	turn := startReplyWaitTurn(provider)
	turn.awaitHold(t)
	turn.awaitSent(t, "你说")
	if calls := provider.callCount(); calls != 1 {
		t.Fatalf("model calls=%d, want the held draft reused", calls)
	}
}

func TestReplyWaitRewritesAsSoonAsMoreArrives(t *testing.T) {
	provider := &replyWaitProvider{replies: []string{`你说<wait seconds="60"/>`, "两句一起答"}}
	turn := startReplyWaitTurn(provider)
	turn.awaitHold(t)
	follow := textEvent("follow", "user-1", "昨天面试过了", turn.root.Time)
	if _, _, _, outcome := turn.runtime.prepareMessageEvent(context.Background(), follow); outcome != "merged_into_reply" {
		t.Fatalf("follow-up outcome=%q", outcome)
	}
	turn.awaitSent(t, "两句一起答")
	if calls := provider.callCount(); calls != 2 {
		t.Fatalf("model calls=%d, want 2", calls)
	}
}

func TestReplyWaitReleasesWhenSenderMovesOn(t *testing.T) {
	provider := &replyWaitProvider{replies: []string{`你说<wait seconds="60"/>`}, relation: "independent"}
	turn := startReplyWaitTurn(provider)
	turn.awaitHold(t)
	other := textEvent("other", "user-1", "看这个 https://example.com/a", turn.root.Time)
	if _, merged := turn.runtime.mergeIntoActiveDirectReply(context.Background(), other, other.RawMessage); merged {
		t.Fatal("an unrelated message must not merge")
	}
	turn.awaitSent(t, "你说")
}

// 生成慢加上等待会超过合并窗口，等着的那句仍要接得住。
func TestReplyWaitAcceptsFollowUpPastMergeRetention(t *testing.T) {
	provider := &replyWaitProvider{replies: []string{`你说<wait seconds="60"/>`, "两句一起答"}}
	turn := startReplyWaitTurn(provider)
	turn.awaitHold(t)
	turn.runtime.replyInterruptMu.Lock()
	turn.runtime.activeDirectReplies[directReplyMergeKey(turn.root)].startedAt = time.Now().Add(-directReplyMergeRetention - time.Second)
	turn.runtime.replyInterruptMu.Unlock()
	follow := textEvent("follow", "user-1", "昨天面试过了", turn.root.Time)
	if _, merged := turn.runtime.mergeIntoActiveDirectReply(context.Background(), follow, follow.RawMessage); !merged {
		t.Fatal("follow-up during the hold should merge")
	}
	turn.awaitSent(t, "两句一起答")
}

func TestHoldReplySharesOneBudgetAcrossRewrites(t *testing.T) {
	r := topicTestRuntime(&topicTestProvider{})
	root := directedGroupMessage("root", "user", "我跟你说个事")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	ctx = withReplyWaitState(ctx)
	state := ctx.Value(replyWaitStateKey{}).(*replyWaitState)
	state.deadline = time.Now().Add(-time.Second)
	started := time.Now()
	if r.holdReplyForMore(ctx, root, 30*time.Second) || time.Since(started) > 5*time.Second {
		t.Fatal("an exhausted budget must not hold the reply again")
	}
	// 已经封口的一轮接不了补充，等也白等。
	state.deadline = time.Time{}
	r.sealDirectReply(ctx)
	if r.holdReplyForMore(ctx, root, 30*time.Second) || time.Since(started) > 5*time.Second {
		t.Fatal("a sealed turn must not hold the reply")
	}
}

func TestTakeReplyWait(t *testing.T) {
	for _, tc := range []struct {
		in, text string
		wait     time.Duration
	}{
		{"你说", "你说", 0},
		{`你说<wait seconds="6"/>`, "你说", 6 * time.Second},
		{"你说\n\n<wait seconds='2.5'></wait>", "你说", 2500 * time.Millisecond},
		{`你说<wait seconds="600"/>`, "你说", replyWaitTotal},
		{"你说<wait/>", "你说", 0},
		{"写成 `<wait seconds=\"6\"/>` 就行", "写成 `<wait seconds=\"6\"/>` 就行", 0},
	} {
		if text, wait := takeReplyWait(tc.in); text != tc.text || wait != tc.wait {
			t.Fatalf("takeReplyWait(%q)=%q,%s", tc.in, text, wait)
		}
	}
	if got := stripLeakedChatTags(`你说<wait seconds="6"/>`, nil); got != "你说" {
		t.Fatalf("leaked wait tag: %q", got)
	}
}

func TestOffersReplyWait(t *testing.T) {
	off := false
	group := MessageEvent{Kind: EventKindGroup}
	private := MessageEvent{Kind: EventKindPrivate, Platform: PlatformTelegram}
	call := MessageEvent{Kind: EventKindGroup, voiceCall: true}
	if !offersReplyWait(BotConfig{}, group) || offersReplyWait(BotConfig{}, call) {
		t.Fatal("groups can hold a reply, calls cannot")
	}
	if offersReplyWait(BotConfig{}, private) || !offersReplyWait(BotConfig{LLMStreamingEnabled: &off}, private) {
		t.Fatal("a streamed private reply is already visible and cannot be held")
	}
}

// 模型有时只写标记不写正文：等到了照样重写，没等到就不说话，标记不能发出去。
func TestReplyWaitWithoutDraftStaysSilent(t *testing.T) {
	provider := &replyWaitProvider{replies: []string{`<wait seconds="0.2"/>`}}
	turn := startReplyWaitTurn(provider)
	turn.awaitHold(t)
	select {
	case <-turn.done:
	case <-time.After(10 * time.Second):
		t.Fatal("turn did not finish")
	}
	if sent := turn.channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("sent=%#v, want nothing", sent)
	}
}

// 群里默认同时处理 3 条：最多压 2 条，留一个位给补的话。
func TestReplyWaitLeavesRoomForFollowUps(t *testing.T) {
	r := topicTestRuntime(&topicTestProvider{})
	event := directedGroupMessage("new", "user", "我跟你说个事")
	hold := func(user string, group string) {
		root := directedGroupMessage("root-"+user, user, "等下")
		root.GroupID = group
		r.activeDirectReplies[directReplyMergeKey(root)] = &activeDirectReply{root: root, waiting: make(chan struct{})}
	}
	r.replyInterruptMu.Lock()
	defer r.replyInterruptMu.Unlock()
	r.activeDirectReplies = map[string]*activeDirectReply{}
	hold("a", event.GroupID)
	hold("b", "another-group")
	if !r.replyWaitRoomLocked(event) {
		t.Fatal("one held reply still leaves a slot free")
	}
	hold("c", event.GroupID)
	if r.replyWaitRoomLocked(event) {
		t.Fatal("holding a third reply would block the follow-up itself")
	}
}
