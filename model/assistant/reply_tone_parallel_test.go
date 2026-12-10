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

// parallelToneProvider 让改写和审核互相等对方开始：两者串行时谁都等不到，只能超时。
type parallelToneProvider struct {
	mu           sync.Mutex
	toneStarted  chan struct{}
	auditStarted chan struct{}
	auditReply   string
	toneCanceled bool
	purposes     []string
}

func newParallelToneProvider(auditReply string) *parallelToneProvider {
	return &parallelToneProvider{toneStarted: make(chan struct{}), auditStarted: make(chan struct{}), auditReply: auditReply}
}

func (p *parallelToneProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	purpose := llmUsagePurposeFromContext(ctx)
	p.mu.Lock()
	p.purposes = append(p.purposes, purpose)
	p.mu.Unlock()
	isAudit := false
	for _, message := range req.Messages {
		if strings.Contains(message.Content, "你是机器人回复的发送前审核器") {
			isAudit = true
		}
	}
	switch {
	case isAudit:
		close(p.auditStarted)
		select {
		case <-p.toneStarted:
		case <-time.After(2 * time.Second):
		}
		return &llm.GenerateResponse{Text: p.auditReply}, nil
	case purpose == PurposeReplyTone:
		close(p.toneStarted)
		select {
		case <-p.auditStarted:
		case <-time.After(2 * time.Second):
			return &llm.GenerateResponse{Text: "审核没有并行"}, nil
		}
		// 审核拦下时这条改写会被取消；没被取消就照常交稿。
		select {
		case <-ctx.Done():
			p.mu.Lock()
			p.toneCanceled = true
			p.mu.Unlock()
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		return &llm.GenerateResponse{Text: "改写后的回答"}, nil
	case purpose == PurposeReply:
		return asSendReply(req, &llm.GenerateResponse{Text: "草稿回答"}), nil
	}
	return &llm.GenerateResponse{Text: `{}`}, nil
}

func runParallelToneReply(t *testing.T, provider *parallelToneProvider) ([]OutgoingMessage, error) {
	t.Helper()
	disabled := false
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{
		BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true), BotReplyLoopDetectionEnabled: &disabled, ReplyComposer: "maibot",
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "m1", ToMe: true,
		RawMessage: "今天吃什么", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "今天吃什么"}}},
	}
	runtime.remember(event)
	_, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "m1-turn"), event, event.RawMessage, "replied")
	return channel.sentSnapshot(), err
}

func TestMaiBotToneRewriteRunsAlongsideSendAudit(t *testing.T) {
	provider := newParallelToneProvider(`{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`)
	start := time.Now()
	sent, err := runParallelToneReply(t, provider)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("tone rewrite and send audit ran one after another: %s", elapsed)
	}
	if len(sent) != 1 || sent[0].Text != "改写后的回答" {
		t.Fatalf("sent=%#v, want the rewritten reply", sent)
	}
}

func TestMaiBotToneRewriteIsCanceledWhenAuditBlocksReply(t *testing.T) {
	provider := newParallelToneProvider(`{"send_confidence":0.99,"account_safe":false,"account_risk":"explicit"}`)
	// 拦下后另有一条账号安全提示（account_safety_notice）照常发出，这里只管草稿和改写稿都不能发。
	sent, _ := runParallelToneReply(t, provider)
	for _, message := range sent {
		if message.Text == "改写后的回答" || message.Text == "草稿回答" {
			t.Fatalf("blocked reply was sent: %#v", sent)
		}
	}
	provider.mu.Lock()
	canceled := provider.toneCanceled
	provider.mu.Unlock()
	if !canceled {
		t.Fatal("pending tone rewrite should be canceled once the audit blocks the reply")
	}
}

// toneRecordingProvider 草稿轮交一段正文，改写轮回一句对空消息的反问，记下各轮用途。
type toneRecordingProvider struct {
	mu       sync.Mutex
	purposes []string
}

func (p *toneRecordingProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	purpose := llmUsagePurposeFromContext(ctx)
	p.mu.Lock()
	p.purposes = append(p.purposes, purpose)
	p.mu.Unlock()
	if purpose == PurposeReplyTone {
		return &llm.GenerateResponse{Text: "诶？"}, nil
	}
	return &llm.GenerateResponse{Text: "刚看到一个说法，猫一天要睡十几个小时，你们家猫是不是也这样"}, nil
}

func (p *toneRecordingProvider) toneCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, purpose := range p.purposes {
		if purpose == PurposeReplyTone {
			count++
		}
	}
	return count
}

// 冷场主动开口的事件是凭空构造的，没有要回复的消息。开着回复口吻时它不能进改写：
// 改写模型会把它当成一条空消息，回一句「诶？」把草稿扔掉（issue #1928）。
func TestProactiveMessageSkipsMaiBotToneRewrite(t *testing.T) {
	provider := &toneRecordingProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplyComposer: "maibot"}, &recordingChannel{},
		NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	cfg := runtime.ProfileConfigs()[0]
	event := MessageEvent{Kind: EventKindGroup, MessageType: "group", GroupID: "group-1", GroupName: "猫群", ProfileID: cfg.ID, SelfID: "42", Time: time.Now().Unix()}

	text, err := runtime.generateProactiveMessage(context.Background(), cfg, event, proactivePlan{}, proactiveNews{})
	if err != nil {
		t.Fatalf("generateProactiveMessage: %v", err)
	}
	if !strings.Contains(text, "猫一天要睡十几个小时") {
		t.Fatalf("主动开口应发出草稿内容，实际 %q", text)
	}
	if calls := provider.toneCalls(); calls != 0 {
		t.Fatalf("没有要回复的消息时不该走改写，实际改写 %d 次", calls)
	}
}

// 有要回复的消息时照常改写，包括机器人主动插话回复真实消息的情形。
func TestMaiBotToneRewriteStillRunsForRealMessages(t *testing.T) {
	provider := &toneRecordingProvider{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplyComposer: "maibot"}, &recordingChannel{},
		NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	cfg := runtime.ProfileConfigs()[0]
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: "m1", RawMessage: "猫为什么老睡觉",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "猫为什么老睡觉"}}},
	}
	event.proactiveReply = true
	messages := []llm.Message{{Role: llm.RoleUser, Content: event.RawMessage, Priority: llm.MessagePriorityCurrent}}

	if _, err := runtime.composeAndPrepareReply(context.Background(), cfg, event, messages, "草稿"); err != nil {
		t.Fatalf("composeAndPrepareReply: %v", err)
	}
	if calls := provider.toneCalls(); calls != 1 {
		t.Fatalf("回复真实消息时应改写一次，实际 %d 次", calls)
	}
}

// 投递前才扶正的 @ 写法（<@ID>、群里的「@成员ID」）要在改写前就扶正：改写稿的 @ 是
// 按草稿里的标准标记还原的，没扶正就会随改写丢掉。
func TestMaiBotToneRewriteKeepsLooseMentions(t *testing.T) {
	for name, draft := range map[string]string{
		"angle": "<@10002> 你说的对",
		"plain": "@10002 你说的对",
	} {
		t.Run(name, func(t *testing.T) {
			provider := &toneRecordingProvider{}
			runtime := NewRuntime(BotConfig{BotAccount: "42", ReplyComposer: "maibot"}, &recordingChannel{},
				NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			cfg := runtime.ProfileConfigs()[0]
			runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "10002", MessageID: "m0", RawMessage: "猫是液体", Time: time.Now().Unix()})
			event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "10003", MessageID: "m1", RawMessage: "是吗", Time: time.Now().Unix()}

			got := runtime.composeMaiBotReply(context.Background(), cfg, event, nil, draft)
			if provider.toneCalls() != 1 {
				t.Fatalf("应改写一次，实际 %d 次", provider.toneCalls())
			}
			if !strings.HasPrefix(got, mentionMarkerFor("10002")) {
				t.Fatalf("改写稿应保留草稿里的 @10002，实际 %q", got)
			}
		})
	}
}
