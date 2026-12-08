// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 重跑的入站消息要让模型知道上次失败了，第一次处理不带这句提示。
func TestInboundRetryNoticeReachesModelOnlyOnRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
		manual   bool
		want     bool
	}{
		{"first attempt", 1, false, false},
		{"queue retry", 2, false, true},
		{"manual retry", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := newQueueTestChannel()
			provider := &capturingLLMProvider{reply: "好"}
			runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
				return provider, nil
			})
			event := MessageEvent{
				Kind: EventKindGroup, GroupID: "123", UserID: "10001", SelfID: "42",
				MessageID: "m-" + tc.name, Time: time.Now().Unix(),
				RawMessage: "[CQ:at,qq=42] 画个圣诞树",
				Segments: []MessageSegment{
					{Type: "at", Data: map[string]string{"qq": "42"}},
					{Type: "text", Data: map[string]string{"text": " 画个圣诞树"}},
				},
				ManualRetry: tc.manual,
			}
			if _, err := runtime.processInboundQueueItem(context.Background(), InboundQueueItem{ID: "q-" + tc.name, Event: event, Attempts: tc.attempts}); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(provider.requestSnapshot().Messages)
			if len(provider.requestSnapshot().Messages) == 0 {
				t.Fatal("model was not called")
			}
			if got := strings.Contains(string(raw), "【重试】"); got != tc.want {
				t.Fatalf("retry notice present=%v, want %v: %s", got, tc.want, raw)
			}
		})
	}
}
