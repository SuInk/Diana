// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestInboundConcurrencyDefaultsMatchTheOldConstants(t *testing.T) {
	cfg := BotConfig{}.WithDefaults()
	if cfg.InboundGroupConcurrency != 3 {
		t.Fatalf("group concurrency default = %d, want 3 (unchanged)", cfg.InboundGroupConcurrency)
	}
	if cfg.InboundPrivateConcurrency != 2 {
		t.Fatalf("private concurrency default = %d, want 2 (private bursts now merge)", cfg.InboundPrivateConcurrency)
	}
	if cfg.PrivateClosingGrace != defaultPrivateClosingGrace {
		t.Fatalf("private closing grace default = %d, want %d", cfg.PrivateClosingGrace, defaultPrivateClosingGrace)
	}
	limits := inboundConcurrencyForConfig(BotConfig{})
	if limits.Group != defaultInboundGroupConcurrency || limits.Private != defaultInboundPrivateConcurrency {
		t.Fatalf("unconfigured limits = %#v", limits)
	}
}

func TestInboundConcurrencyAndClosingGraceRoundTrip(t *testing.T) {
	source := BotConfig{
		InboundGroupConcurrency:   5,
		InboundPrivateConcurrency: 2,
		PrivateClosingGrace:       4,
	}
	restored := ConfigFromPayload(PayloadFromConfig(source), BotConfig{}).WithDefaults()
	if restored.InboundGroupConcurrency != 5 || restored.InboundPrivateConcurrency != 2 {
		t.Fatalf("concurrency did not survive the payload round trip: %#v", restored)
	}
	if restored.PrivateClosingGrace != 4 {
		t.Fatalf("private_closing_grace = %d, want 4", restored.PrivateClosingGrace)
	}
	if limits := inboundConcurrencyForConfig(restored); limits.Group != 5 || limits.Private != 2 {
		t.Fatalf("claim limits = %#v", limits)
	}
}

func TestInboundConcurrencyClampsAbsurdValues(t *testing.T) {
	cfg := BotConfig{InboundGroupConcurrency: 9999, InboundPrivateConcurrency: -3}.WithDefaults()
	if cfg.InboundGroupConcurrency != maxInboundSessionConcurrency {
		t.Fatalf("group concurrency = %d, want clamp to %d", cfg.InboundGroupConcurrency, maxInboundSessionConcurrency)
	}
	if cfg.InboundPrivateConcurrency != defaultInboundPrivateConcurrency {
		t.Fatalf("negative private concurrency = %d, want the default", cfg.InboundPrivateConcurrency)
	}
}

// concurrentBurstProvider 记录每次生成请求开始和结束的时刻，好看出两条私聊
// 是不是真的在并行生成。
type concurrentBurstProvider struct {
	mu       sync.Mutex
	cond     *sync.Cond
	active   int
	maxActiv int
	replies  int
	// wantParallel 是这次希望观察到的同时生成数。每次生成都在这里等，直到
	// 真的凑齐这么多路、或者等到 deadline——不靠 sleep 撞运气。
	wantParallel int
	wait         time.Duration
}

func newConcurrentBurstProvider(wantParallel int, wait time.Duration) *concurrentBurstProvider {
	p := &concurrentBurstProvider{wantParallel: wantParallel, wait: wait}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *concurrentBurstProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if requestMessagesContain(req.Messages, "你是机器人回复的发送前审核器") {
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: `{"send_confidence":0.99,"account_safe":true}`}, nil
	}
	if len(req.Tools) == 0 {
		// 后到那句的「是不是同一件事」判断在预处理阶段跑，不是生成回复的一轮，不计并发。
		return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: `{"relation":"independent","confidence":0.9}`}, nil
	}
	p.mu.Lock()
	p.active++
	p.replies++
	if p.active > p.maxActiv {
		p.maxActiv = p.active
	}
	p.cond.Broadcast()
	deadline := time.Now().Add(p.wait)
	if p.active < p.wantParallel {
		stop := time.AfterFunc(p.wait, func() { p.cond.Broadcast() })
		for p.active < p.wantParallel && time.Now().Before(deadline) {
			p.cond.Wait()
		}
		stop.Stop()
	}
	p.active--
	p.mu.Unlock()
	return asSendReply(req, &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: "回复"}), nil
}

func (p *concurrentBurstProvider) stats() (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.replies, p.maxActiv
}

// TestPrivateBurstFoldsIntoActiveDirectReply：私聊连发的补充或重复现在并入正在生成的回复。
func TestPrivateBurstFoldsIntoActiveDirectReply(t *testing.T) {
	provider := &capturingLLMProvider{reply: `{"relation":"repeat","confidence":0.95,"reason":"同一个请求再说一遍"}`}
	runtime := NewRuntime(BotConfig{BotAccount: "42", OwnerID: "owner"},
		nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	root := privateEvent("30004", "burst-1", "戳我一下")
	if key := directReplyMergeKey(root); key == "" {
		t.Fatal("private chat has no direct reply merge key")
	}
	ctx, finish := runtime.beginDirectReply(context.Background(), root)
	defer finish()

	for _, follow := range []string{"burst-2", "burst-3"} {
		event := privateEvent("30004", follow, "戳我")
		if rootID, merged := runtime.mergeIntoActiveDirectReply(ctx, event, event.RawMessage); !merged || rootID != "burst-1" {
			t.Fatalf("private follow-up %s merged=%v root=%q", follow, merged, rootID)
		}
	}
	// 别人的私聊不会并进这个人的回复。
	if _, merged := runtime.mergeIntoActiveDirectReply(ctx, privateEvent("999", "other", "戳我"), "戳我"); merged {
		t.Fatal("another user's private message merged into this reply")
	}
}

// TestPrivateBurstUnderConcurrency 在真实队列上跑一遍连发三句，只验证并发档位本身。
// 这里的模型不会把连发判成重复或补充；合并由上面那个测试覆盖。
// 三句的消息时间各隔两分钟，超出连发取代的窗口（sender_burst.go），取代由
// sender_burst_test.go 覆盖——否则还没开始生成的那句会等后一句的结果，并发数就测不准了。
//
// 串行档位下一句处理完才取下一句，每句各回一条。并行档位下后面的句子会在前一轮还在
// 生成时预处理完，私聊算直接找机器人，按 session_turn_gate.go 接进正在跑的那一轮：
// 赶上被下一步取走就和前面一起答成一条，赶上收尾就另起一轮补答。走哪条看时机，所以
// 这里不卡发送条数，只卡「同一时刻只有一轮在生成」和「每句不是自己回了就是接进了
// 一轮」——接进来的消息怎么取走、怎么补答由 session_turn_gate_test.go 覆盖。
// 补答在后台另起一轮（replySteerLeftovers），那时入站记录早已结算，所以 runPrivateBurst
// 等记录结算后还要等会话安静下来才停，否则补答会被半路停掉，只剩生成没有发送。
func TestPrivateBurstUnderConcurrency(t *testing.T) {
	t.Run("serial", func(t *testing.T) {
		replies, maxActive, sent, _ := runPrivateBurst(t, 1)
		if replies != 3 || len(sent) != 3 {
			t.Fatalf("serial burst produced %d replies / %d sends, want 3 / 3%s", replies, len(sent), describeSentMessages(sent))
		}
		if maxActive != 1 {
			t.Fatalf("serial burst ran %d generations at once, want 1", maxActive)
		}
	})
	t.Run("parallel", func(t *testing.T) {
		replies, maxActive, sent, outcomes := runPrivateBurst(t, 2)
		answered := 0
		for _, outcome := range outcomes {
			switch outcome {
			case "replied":
				answered++
			case inboundOutcomeSteeredIntoTurn:
			default:
				t.Fatalf("parallel burst outcomes = %q, want each message replied or steered into the running turn%s", outcomes, describeSentMessages(sent))
			}
		}
		if answered == 0 || len(sent) < 1 || len(sent) > 3 || replies < len(sent) {
			t.Fatalf("parallel burst produced %d replies / %d sends with outcomes %q, want 1-3 sends and at least one message answered on its own%s", replies, len(sent), outcomes, describeSentMessages(sent))
		}
		// 预处理可以并行，生成回复的轮次一个会话同一时刻只有一轮（session_turn_gate.go）。
		if maxActive != 1 {
			t.Fatalf("max concurrent generations = %d, want 1: one reply turn per session", maxActive)
		}
	})
}

// describeSentMessages 把每条发送的对象和正文列出来。只报条数的话，多出来的一条
// 是同一句回复发了两遍、分条补发，还是别处串进来的通知，从失败信息里分不出来。
func describeSentMessages(sent []OutgoingMessage) string {
	var builder strings.Builder
	for index, msg := range sent {
		fmt.Fprintf(&builder, "\n  send[%d]: user=%q group=%q text=%q", index, msg.UserID, msg.GroupID, truncateRunes(msg.Text, 120))
	}
	return builder.String()
}

func runPrivateBurst(t *testing.T, privateConcurrency int) (replies, maxActive int, sent []OutgoingMessage, outcomes []string) {
	t.Helper()
	store := newMemoryInboundEventStore()
	channel := newQueueTestChannel()
	provider := newConcurrentBurstProvider(privateConcurrency, 2*time.Second)
	runtime := NewRuntime(BotConfig{
		PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionAll},
		Enabled:          true, BotAccount: "42", MaxBotConcurrency: 4, InboundPrivateConcurrency: privateConcurrency,
		OneBotAccessToken: "test-token",
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.SetInboundEventStore(store)

	ids := make([]string, 0, 3)
	var turnKey string
	base := time.Now().Add(-4 * time.Minute).Unix()
	for index, messageID := range []string{"p-1", "p-2", "p-3"} {
		event := MessageEvent{
			Kind: EventKindPrivate, Time: base + int64(index)*int64((2*time.Minute)/time.Second), SelfID: "42", UserID: "30004",
			MessageID: messageID, RawMessage: "连发一句",
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "连发一句"}}},
		}
		id, inserted, err := store.EnqueueInboundEvent(context.Background(), sessionKey(event), event)
		if err != nil || !inserted {
			t.Fatalf("enqueue %s inserted=%v err=%v", messageID, inserted, err)
		}
		ids = append(ids, id)
		turnKey = sessionTurnKey(event)
	}
	startTestRuntime(t, runtime)
	// 等到 done 就够了：回复在 CompleteInboundEvent 之前同步发完，done 之后这条链路
	// 不会再补发。条数对不上时先看失败信息里每条发送的对象，见 #711。
	waitForCondition(t, 10*time.Second, func() bool {
		for _, id := range ids {
			if !store.isDone(id) {
				return false
			}
		}
		return true
	})
	waitForSessionQuiet(t, runtime, provider, turnKey)
	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}

	replies, maxActive = provider.stats()
	channel.mu.Lock()
	sent = append([]OutgoingMessage(nil), channel.sent...)
	channel.mu.Unlock()
	for _, id := range ids {
		outcome, _ := store.outcomeAndAttempts(id)
		outcomes = append(outcomes, outcome)
	}
	return replies, maxActive, sent, outcomes
}

// waitForSessionQuiet 等这个会话没有在跑、也没有排队的回复轮，模型也不在生成，并且
// 连续 quietFor 都是这样。接进来没赶上的消息由前一轮收尾时起协程补答，协程要等前一轮
// 放开回复权才去排队，中间那一下闸门是空的；要求持续安静一小段就不会把这个空当当成结束。
func waitForSessionQuiet(t *testing.T, runtime *Runtime, provider *concurrentBurstProvider, turnKey string) {
	t.Helper()
	const quietFor = 300 * time.Millisecond
	var quietSince time.Time
	waitForCondition(t, 10*time.Second, func() bool {
		runtime.turnGateMu.Lock()
		gate := runtime.turnGates[turnKey]
		busy := gate != nil && (len(gate.active) > 0 || len(gate.waiters) > 0)
		runtime.turnGateMu.Unlock()
		provider.mu.Lock()
		generating := provider.active > 0
		provider.mu.Unlock()
		if busy || generating || runtime.activeCount() > 0 {
			quietSince = time.Time{}
			return false
		}
		if quietSince.IsZero() {
			quietSince = time.Now()
		}
		return time.Since(quietSince) >= quietFor
	})
}
