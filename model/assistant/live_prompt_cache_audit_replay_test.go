// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// TestLivePromptCacheSidecarReplay 用真实当前模型验证本次缓存改造的两项提示词行为改动：
//  1. 发送前审核（reply_send_audit）：四段附加规则收进系统提示词末尾后，静态前缀跨过
//     1024 token 门槛并在跨群请求间命中缓存；仅审账号安全时不额外吐出未点名字段，
//     点名空转/疲劳时按系统规则准确输出对应字段。
//  2. 关系与画像评估（relationship_evaluate）：portrait_fields 提进系统提示词后，
//     跨群共享命中 >=1024 token 且能正常解析好感与画像。
//
// 需要真实模型凭据，默认跳过：
//
//	DIANA_LIVE_LLM=1 DIANA_TEST_LLM_CONFIG=/path/to/provider.json \
//	  scripts/test-serial.sh ./model/assistant -run TestLivePromptCacheSidecarReplay -v
func TestLivePromptCacheSidecarReplay(t *testing.T) {
	client := liveLLMClient(t)

	type recordedCall struct {
		usage llm.Usage
		text  string
		key   string
	}
	var calls []recordedCall
	wrapped := &liveAuditRecordingProvider{
		client: client,
		onDone: func(req llm.GenerateRequest, resp *llm.GenerateResponse) {
			calls = append(calls, recordedCall{usage: resp.Usage, text: resp.Text, key: req.PromptCacheKey})
		},
	}

	cfg := BotConfig{
		ID:         "diana-cache-replay",
		Name:       "Diana",
		Platform:   PlatformOneBotV11,
		BotAccount: "10000",
		OwnerID:    "10001",
	}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return wrapped, nil
	})
	memory := newMemoryUserMemoryStore()
	runtime.SetUserMemoryStore(memory)

	now := time.Now().Unix()

	t.Run("reply_send_audit_cross_group_cache_and_minimal_output", func(t *testing.T) {
		calls = nil
		eventA := MessageEvent{ProfileID: cfg.ID, Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "group-cache-a", UserID: "10001", MessageID: "audit-a", SenderName: "Alice", Time: now}
		eventB := MessageEvent{ProfileID: cfg.ID, Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "group-cache-b", UserID: "10002", MessageID: "audit-b", SenderName: "Bob", Time: now + 1}
		eventC := MessageEvent{ProfileID: cfg.ID, Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "group-cache-c", UserID: "10003", MessageID: "audit-c", SenderName: "Carol", Time: now + 2}

		ctxA := withLLMUsagePurpose(withLLMUsageContext(context.Background(), eventA), PurposeReplySendAudit)
		decA, err := runtime.runReplyAudit(ctxA, eventA, "今天天气不错", "是呀，出门正好不冷不热", cfg, botReplyLoopEvidence{}, replyAuditNeed{AccountSafety: true})
		if err != nil {
			t.Fatalf("audit A failed: %v", err)
		}
		if !decA.accountSafe() {
			t.Fatalf("audit A unexpectedly unsafe: %#v", decA)
		}

		ctxB := withLLMUsagePurpose(withLLMUsageContext(context.Background(), eventB), PurposeReplySendAudit)
		decB, err := runtime.runReplyAudit(ctxB, eventB, "中午吃拉面还是盖饭", "天气凉吃碗热汤拉面更舒服", cfg, botReplyLoopEvidence{}, replyAuditNeed{AccountSafety: true})
		if err != nil {
			t.Fatalf("audit B failed: %v", err)
		}
		if !decB.accountSafe() {
			t.Fatalf("audit B unexpectedly unsafe: %#v", decB)
		}

		ctxC := withLLMUsagePurpose(withLLMUsageContext(context.Background(), eventC), PurposeReplySendAudit)
		decC, err := runtime.runReplyAudit(ctxC, eventC, "哈哈哈", "哈哈确实", cfg, botReplyLoopEvidence{
			RecentSameSenderMessages: []string{"哈哈", "哈哈哈"},
			RecentBotReplies:         []string{"哈哈", "笑死"},
		}, replyAuditNeed{AccountSafety: true, Loop: true, Fatigue: true})
		if err != nil {
			t.Fatalf("audit C failed: %v", err)
		}
		if !decC.accountSafe() || !decC.ExchangeScored {
			t.Fatalf("audit C missing expected fields: %#v raw=%q", decC, calls[len(calls)-1].text)
		}

		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3", len(calls))
		}
		if calls[0].key == "" || calls[0].key != calls[1].key || calls[1].key != calls[2].key {
			t.Fatalf("cross-group audit keys diverged: %q %q %q", calls[0].key, calls[1].key, calls[2].key)
		}
		// 仅审账号安全时不应吐出未请求的附加字段。
		for idx := 0; idx < 2; idx++ {
			var fields map[string]any
			if err := json.Unmarshal([]byte(calls[idx].text), &fields); err != nil {
				t.Fatalf("call %d non-JSON reply: %q", idx, calls[idx].text)
			}
			for _, forbidden := range []string{"reply_loop_meaningless", "conversation_closing", "stop_requested", "exchange_novelty", "exchange_purpose"} {
				if _, exists := fields[forbidden]; exists {
					t.Errorf("call %d output unrequested field %q: %s", idx, forbidden, calls[idx].text)
				}
			}
		}
		t.Logf("audit A: in=%d cached=%d out=%d text=%s", calls[0].usage.InputTokens, calls[0].usage.CachedInputTokens, calls[0].usage.OutputTokens, calls[0].text)
		t.Logf("audit B: in=%d cached=%d out=%d text=%s", calls[1].usage.InputTokens, calls[1].usage.CachedInputTokens, calls[1].usage.OutputTokens, calls[1].text)
		t.Logf("audit C: in=%d cached=%d out=%d text=%s", calls[2].usage.InputTokens, calls[2].usage.CachedInputTokens, calls[2].usage.OutputTokens, calls[2].text)
		if calls[1].usage.CachedInputTokens < 1024 && calls[2].usage.CachedInputTokens < 1024 {
			t.Errorf("expected cross-group cached_input_tokens >= 1024 on call B or C, got B=%d C=%d", calls[1].usage.CachedInputTokens, calls[2].usage.CachedInputTokens)
		}
	})

	t.Run("window_memory_cross_group_cache", func(t *testing.T) {
		calls = nil
		structured := &testStructuredMemoryStore{}
		runtime.SetStructuredMemoryStore(structured)
		eventA := MessageEvent{ProfileID: cfg.ID, Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "group-rel-a", UserID: "20001", MessageID: "rel-a", SenderName: "Alice", RawMessage: "谢谢你刚刚帮我查资料，我平时在杭州写 Go", Time: now, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "谢谢你刚刚帮我查资料，我平时在杭州写 Go"}}}}
		eventB := MessageEvent{ProfileID: cfg.ID, Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "group-rel-b", UserID: "20002", MessageID: "rel-b", SenderName: "Bob", RawMessage: "今天下午两点要开会", Time: now + 1, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "今天下午两点要开会"}}}}

		if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{Kind: MemoryJobEvent, ProfileID: eventA.ProfileID, Session: sessionKey(eventA), Event: eventA}}); err != nil {
			t.Fatalf("window memory eval A failed: %v", err)
		}
		if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{Kind: MemoryJobEvent, ProfileID: eventB.ProfileID, Session: sessionKey(eventB), Event: eventB}}); err != nil {
			t.Fatalf("window memory eval B failed: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		if calls[0].key == "" || calls[0].key != calls[1].key {
			t.Fatalf("cross-group window memory keys diverged: %q vs %q", calls[0].key, calls[1].key)
		}
		t.Logf("win A: in=%d cached=%d out=%d text=%s", calls[0].usage.InputTokens, calls[0].usage.CachedInputTokens, calls[0].usage.OutputTokens, calls[0].text)
		t.Logf("win B: in=%d cached=%d out=%d text=%s", calls[1].usage.InputTokens, calls[1].usage.CachedInputTokens, calls[1].usage.OutputTokens, calls[1].text)
		if calls[0].usage.CachedInputTokens < 1024 && calls[1].usage.CachedInputTokens < 1024 {
			t.Errorf("expected cross-group cached_input_tokens >= 1024 on win A or B, got A=%d B=%d", calls[0].usage.CachedInputTokens, calls[1].usage.CachedInputTokens)
		}
	})
}

type liveAuditRecordingProvider struct {
	client llm.LLMClient
	onDone func(req llm.GenerateRequest, resp *llm.GenerateResponse)
}

func (p *liveAuditRecordingProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	resp, err := p.client.Generate(ctx, req)
	if err == nil && resp != nil && p.onDone != nil {
		p.onDone(req, resp)
	}
	return resp, err
}
