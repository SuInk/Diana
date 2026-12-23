// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 单独保存人设只能动目标机器人的正文，凭据、名称和别的机器人都原样保留。
func TestSetProfileSystemPromptOnlyTouchesPrompt(t *testing.T) {
	config := assistant.DefaultBotConfig()
	config.Enabled = false
	config.OneBotAccessToken = "persona-save-token"
	runtime := assistant.NewRuntime(config, blockingChannel{}, assistant.NewDefaultPluginManager(), nil, nil, nil, nil)
	t.Cleanup(func() { _ = runtime.Stop() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := NewBotHandlerWithFactory(ctx, runtime, func(assistant.BotConfig) assistant.Channel { return blockingChannel{} })
	router := botTestRouter(h)

	set := h.profiles.Profiles()
	other := set.Profiles[0]
	other.ID, other.Name = "other", "另一台"
	other.ConnectionProfileID = set.Profiles[0].ID
	set.Profiles = append(set.Profiles, other)
	if err := h.profiles.SaveProfiles(set); err != nil {
		t.Fatal(err)
	}
	before := h.profiles.Profiles().WithDefaults()
	id := before.Profiles[0].ID

	post := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/assistant/config/system-prompt", bytes.NewReader(raw)))
		return response
	}

	if response := post(map[string]any{"profile_id": id, "system_prompt": "  新的人设  "}); response.Code != http.StatusOK {
		t.Fatalf("save: %d %s", response.Code, response.Body.String())
	}
	want := before
	want.Profiles = append([]assistant.BotConfig(nil), before.Profiles...)
	want.Profiles[0].SystemPrompt = "新的人设"
	if got := h.profiles.Profiles().WithDefaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("saving the prompt changed other settings\n got: %+v\nwant: %+v", got, want)
	}

	// 漏传字段不能当成清空。
	if response := post(map[string]any{"profile_id": id}); response.Code != http.StatusBadRequest {
		t.Fatalf("missing prompt: %d", response.Code)
	}
	if response := post(map[string]any{"profile_id": "missing", "system_prompt": "x"}); response.Code != http.StatusNotFound {
		t.Fatalf("missing profile: %d", response.Code)
	}
	if got := h.profiles.Profiles().Profiles[0].SystemPrompt; got != "新的人设" {
		t.Fatalf("rejected requests changed the prompt to %q", got)
	}

	// 清空则回到默认人设。
	if response := post(map[string]any{"profile_id": id, "system_prompt": ""}); response.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", response.Code, response.Body.String())
	}
	if got := h.profiles.Profiles().Profiles[0].SystemPrompt; got != assistant.DefaultBotConfig().SystemPrompt {
		t.Fatalf("cleared prompt = %q, want default", got)
	}
}
