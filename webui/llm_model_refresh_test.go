// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func autoSyncTestStore(autoSync bool) *MemoryLLMProfileStore {
	store := NewMemoryLLMProfileStore(llm.ProviderConfig{
		Provider:       llm.ProviderOpenAICompatible,
		APIKey:         "valid-key-123",
		BaseURL:        "https://relay.example/v1",
		Model:          "old",
		AutoSyncModels: autoSync,
		Models:         []llm.ModelInfo{{ID: "old"}, {ID: "pinned", Disabled: true}},
	})
	return store
}

func modelIDs(models []llm.ModelInfo) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

func TestModelAutoSyncRefreshesEnabledProfiles(t *testing.T) {
	store := autoSyncTestStore(true)
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
		return []llm.ModelInfo{{ID: "new-a"}, {ID: "new-b"}}, nil
	})
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	handler.syncAutoModels(context.Background(), now)

	cfg := store.Profiles().Profiles[0].Config
	// 只加不删：上游没返回的 old 也留着，哪怕它没有 custom 标记。
	if got := modelIDs(cfg.Models); len(got) != 4 || got[0] != "new-a" || got[1] != "new-b" || got[2] != "pinned" || got[3] != "old" {
		t.Fatalf("models = %v, want upstream list plus every stored entry", got)
	}
	if !cfg.ModelsSyncedAt.Equal(now) {
		t.Fatalf("synced at = %v, want %v", cfg.ModelsSyncedAt, now)
	}
	// 默认模型由用户选定，同步不替人换。
	if cfg.Model != "old" {
		t.Fatalf("model = %q, want unchanged", cfg.Model)
	}
}

func TestModelAutoSyncSkipsDisabledProfilesAndFailures(t *testing.T) {
	cases := map[string]struct {
		autoSync bool
		models   []llm.ModelInfo
		err      error
	}{
		"toggle off":     {autoSync: false, models: []llm.ModelInfo{{ID: "new"}}},
		"upstream error": {autoSync: true, err: errors.New("boom")},
		"empty list":     {autoSync: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := autoSyncTestStore(tc.autoSync)
			handler := NewLLMConfigHandler(store)
			handler.SetModelListFactory(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
				return tc.models, tc.err
			})
			handler.syncAutoModels(context.Background(), time.Now())
			cfg := store.Profiles().Profiles[0].Config
			if got := modelIDs(cfg.Models); len(got) != 2 || got[0] != "old" {
				t.Fatalf("models = %v, want untouched", got)
			}
			if !cfg.ModelsSyncedAt.IsZero() {
				t.Fatalf("synced at = %v, want zero", cfg.ModelsSyncedAt)
			}
		})
	}
}

// 拉清单期间用户改了地址，旧地址的清单不能写到新配置上。
func TestModelAutoSyncDropsResultWhenProfileChangedMeanwhile(t *testing.T) {
	store := autoSyncTestStore(true)
	handler := NewLLMConfigHandler(store)
	handler.SetModelListFactory(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
		set := store.Profiles()
		set.Profiles[0].Config.BaseURL = "https://other.example/v1"
		if err := store.SaveProfiles(set); err != nil {
			t.Fatal(err)
		}
		return []llm.ModelInfo{{ID: "stale"}}, nil
	})
	handler.syncAutoModels(context.Background(), time.Now())
	if got := modelIDs(store.Profiles().Profiles[0].Config.Models); len(got) != 2 || got[0] != "old" {
		t.Fatalf("models = %v, want untouched", got)
	}
}

// 开关随保存落库；不提交这个字段的旧客户端保存时沿用原值，同步时间也不被清掉。
func TestLLMConfigSaveKeepsAutoSyncSettings(t *testing.T) {
	store := autoSyncTestStore(false)
	syncedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	set := store.Profiles()
	set.Profiles[0].Config.ModelsSyncedAt = syncedAt
	if err := store.SaveProfiles(set); err != nil {
		t.Fatal(err)
	}
	id := store.Profiles().Profiles[0].ID
	router := testRouter(NewLLMConfigHandler(store))
	save := func(body string) llmConfigPayload {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/llm/config", bytes.NewReader([]byte(body)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var payload llmConfigPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Profiles[0]
	}

	saved := save(`{"id":"` + id + `","provider":"openai_compatible","base_url":"https://relay.example/v1","model":"old","auto_sync_models":true}`)
	if saved.AutoSyncModels == nil || !*saved.AutoSyncModels || saved.ModelsSyncedAt != "2026-12-01T00:00:00Z" {
		t.Fatalf("saved = auto %v at %q", saved.AutoSyncModels, saved.ModelsSyncedAt)
	}
	save(`{"id":"` + id + `","provider":"openai_compatible","base_url":"https://relay.example/v1","model":"old"}`)
	if cfg := store.Profiles().Profiles[0].Config; !cfg.AutoSyncModels || !cfg.ModelsSyncedAt.Equal(syncedAt) {
		t.Fatalf("legacy save cleared auto sync: %+v", cfg)
	}
	save(`{"id":"` + id + `","provider":"openai_compatible","base_url":"https://relay.example/v1","model":"old","auto_sync_models":false}`)
	if store.Profiles().Profiles[0].Config.AutoSyncModels {
		t.Fatal("explicit false did not turn auto sync off")
	}
}

// 列表上的一键刷新分两步：先预览不落库，确认后只加进确认过的模型；不要求打开自动
// 同步，只加不删。预览和确认之间上游新冒出来的模型不会被带进来。
func TestLLMRefreshModelsPreviewThenConfirm(t *testing.T) {
	store := autoSyncTestStore(false)
	handler := NewLLMConfigHandler(store)
	upstream := []llm.ModelInfo{{ID: "old"}, {ID: "fresh", Name: "Fresh"}}
	handler.SetModelListFactory(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
		return upstream, nil
	})
	router := testRouter(handler)
	id := store.Profiles().Profiles[0].ID
	refresh := func(body string) (*httptest.ResponseRecorder, llmModelsRefreshPayload) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/llm/config/refresh-models", bytes.NewReader([]byte(body)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var payload llmModelsRefreshPayload
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		return rec, payload
	}

	rec, preview := refresh(`{"id":"` + id + `","preview":true}`)
	if rec.Code != http.StatusOK || len(preview.AddedModels) != 1 || preview.AddedModels[0].ID != "fresh" || preview.AddedModels[0].Name != "Fresh" {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	if got := modelIDs(store.Profiles().Profiles[0].Config.Models); len(got) != 2 {
		t.Fatalf("preview saved models: %v", got)
	}

	upstream = append(upstream, llm.ModelInfo{ID: "sneaky"})
	rec, applied := refresh(`{"id":"` + id + `","add":["fresh"]}`)
	if rec.Code != http.StatusOK || len(applied.AddedModels) != 1 || applied.AddedModels[0].ID != "fresh" || applied.Profiles[0].ModelsSyncedAt == "" {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body.String())
	}
	cfg := store.Profiles().Profiles[0].Config
	if got := modelIDs(cfg.Models); len(got) != 3 || got[0] != "old" || got[1] != "fresh" || got[2] != "pinned" {
		t.Fatalf("models = %v", got)
	}
	if cfg.AutoSyncModels {
		t.Fatal("refresh must not turn on auto sync")
	}
	if rec, _ := refresh(`{"id":"missing","preview":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing profile status = %d", rec.Code)
	}
}
