// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/billing"
	"github.com/SuInk/diana/model/llm"
)

type stubBillingStore struct {
	applog.Writer
	mu       sync.Mutex
	settings billing.Settings
	rows     []billing.DailyRow
}

func (s *stubBillingStore) AppendLog(context.Context, applog.Entry) error { return nil }
func (s *stubBillingStore) BillingSettings(context.Context) (billing.Settings, error) {
	return s.settings, nil
}
func (s *stubBillingStore) SaveBillingSettings(context.Context, billing.Settings) error { return nil }
func (s *stubBillingStore) AddBillingDaily(_ context.Context, row billing.DailyRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, row)
	return nil
}
func (s *stubBillingStore) BillingDaily(context.Context, billing.SpendFilter, string, string) ([]billing.DailyRow, error) {
	return nil, nil
}

func billingRuntime(t *testing.T, store *stubBillingStore) (*Runtime, MessageEvent) {
	t.Helper()
	runtime := NewRuntime(BotConfig{ID: "qq"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetAppLogWriter(store)
	return runtime, MessageEvent{Kind: EventKindGroup, ProfileID: "qq", GroupID: "20001", UserID: "20002"}
}

// 记账把金额和当时的单价写进日志元数据，并按机器人、群、用途、模型累加进按日汇总。
func TestBillUsageRecordsCost(t *testing.T) {
	store := &stubBillingStore{settings: billing.Settings{Overrides: []billing.PriceOverride{{Model: "m", Input: 1000}}}}
	runtime, event := billingRuntime(t, store)
	metadata := map[string]any{}
	// 1000 美元/百万 token × 900 token = 0.9 美元。
	runtime.billUsage(context.Background(), event, "m", billing.Usage{Input: 900}, "reply", metadata)
	if metadata["cost_micros"] != int64(900_000) || metadata["price"] == nil {
		t.Fatalf("metadata = %#v", metadata)
	}
	row := store.rows[0]
	if len(store.rows) != 1 || row.GroupID != "20001" || row.ProfileID != "qq" || row.Purpose != "reply" || row.CostMicros != 900_000 || row.Calls != 1 {
		t.Fatalf("rows = %#v", store.rows)
	}
}

// 查不到价的模型记未定价，不记成 0 元；私聊不挂群。
func TestBillUsageMarksUnpriced(t *testing.T) {
	store := &stubBillingStore{}
	runtime, event := billingRuntime(t, store)
	event.Kind = EventKindPrivate
	metadata := map[string]any{}
	runtime.billUsage(context.Background(), event, "definitely-not-a-real-model-xyz", billing.Usage{Input: 10}, "", metadata)
	if metadata["cost_unpriced"] != true || len(store.rows) != 1 || store.rows[0].UnpricedCalls != 1 || store.rows[0].GroupID != "" {
		t.Fatalf("metadata = %#v rows = %#v", metadata, store.rows)
	}
}

// 控制台保存后作废缓存，下一笔立刻按新价算。
func TestBillUsagePicksUpSavedSettings(t *testing.T) {
	store := &stubBillingStore{settings: billing.Settings{Overrides: []billing.PriceOverride{{Model: "m", Input: 1}}}}
	runtime, event := billingRuntime(t, store)
	runtime.billUsage(context.Background(), event, "m", billing.Usage{Input: 1000}, "", map[string]any{})
	store.settings = billing.Settings{Overrides: []billing.PriceOverride{{Model: "m", Input: 2}}}
	runtime.InvalidateBillingSettings()
	runtime.billUsage(context.Background(), event, "m", billing.Usage{Input: 1000}, "", map[string]any{})
	if store.rows[0].CostMicros != 1000 || store.rows[1].CostMicros != 2000 {
		t.Fatalf("rows = %#v", store.rows)
	}
}

// 降级链记下最终答出调用的供应商，记账把它带进日志和按日汇总；没经过降级链的直连调用不挂供应商。
func TestRecordLLMUsageBillsServingProvider(t *testing.T) {
	store := &stubBillingStore{settings: billing.Settings{Overrides: []billing.PriceOverride{{Model: "m", Input: 1}}}}
	runtime, event := billingRuntime(t, store)
	ctx, _ := withLLMAttemptCollector(context.Background())
	noteLLMAttemptServed(ctx, llm.Profile{ID: "relay-b", Name: "备用中转"})
	runtime.recordLLMUsage(ctx, event, llm.ProviderOpenAIChat, "m", llm.Usage{InputTokens: 10}, "reply", 0, 0)
	runtime.recordLLMUsage(context.Background(), event, llm.ProviderOpenAIChat, "m", llm.Usage{InputTokens: 10}, "reply", 0, 0)
	if len(store.rows) != 2 || store.rows[0].ProviderID != "relay-b" || store.rows[0].ProviderName != "备用中转" || store.rows[1].ProviderID != "" {
		t.Fatalf("rows = %#v", store.rows)
	}
}
