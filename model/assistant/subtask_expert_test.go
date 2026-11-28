// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestSubtaskExpertModeHiddenUntilConfigured(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	tool := newDianaSubtaskTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"})
	if strings.Contains(tool.Description(), "mode=expert") {
		t.Fatalf("unconfigured expert must not advertise mode=expert: %s", tool.Description())
	}
	schemaBytes, _ := json.Marshal(tool.InputSchema())
	if strings.Contains(string(schemaBytes), `"expert"`) {
		t.Fatalf("unconfigured expert must not expose expert enum: %s", string(schemaBytes))
	}
	out, err := tool.Run(context.Background(), map[string]any{
		"tasks": []any{
			map[string]any{"id": "e1", "mode": "expert", "objective": "推导一个算法复杂度"},
		},
	})
	if err != nil {
		t.Fatalf("batch tool run should return per-task failure instead of aborting: %v", err)
	}
	var batch subtaskBatchResult
	if err := json.Unmarshal([]byte(out), &batch); err != nil {
		t.Fatalf("decode batch result: %v (%s)", err, out)
	}
	if len(batch.Results) != 1 || batch.Results[0].Status != "failed" || !strings.Contains(batch.Results[0].Error, "model_roles.expert") {
		t.Fatalf("unconfigured expert result = %#v", batch.Results)
	}
}

type expertTestLLMProvider func(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error)

func (fn expertTestLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return fn(ctx, req)
}

func TestSubtaskExpertRoutesToExpertModelAndEnforcesTurnCap(t *testing.T) {
	store := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "fast", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "k1", Model: "fast-flash"}},
			{ID: "strong", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIKey: "k2", Model: "strong-pro"}},
		},
	}}
	cfg := BotConfig{
		ID:         "bot-1",
		BotAccount: "42",
		ModelRoles: map[string]ModelRole{
			"chat":   {ProfileID: "fast", Model: "fast-flash"},
			"expert": {ProfileID: "strong", Model: "strong-pro", ReasoningEffort: "high"},
		},
	}
	var mu sync.Mutex
	var usedModels []string
	var usedPurposes []string
	var sawRequests []llm.GenerateRequest
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	runtime.SetLLMProviderConfigFactory(func(providerCfg llm.ProviderConfig) (LLMProvider, error) {
		return expertTestLLMProvider(func(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
			mu.Lock()
			usedModels = append(usedModels, providerCfg.Model)
			usedPurposes = append(usedPurposes, llmUsagePurposeFromContext(ctx))
			sawRequests = append(sawRequests, req)
			mu.Unlock()
			return &llm.GenerateResponse{
				Text:  "根因是锁顺序反转，统一按 muA -> muB 加锁即可。",
				Model: providerCfg.Model,
				Usage: llm.Usage{InputTokens: 900, OutputTokens: 120},
			}, nil
		}), nil
	})
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot-1", GroupID: "g1", UserID: "u1", MessageID: "m1"}
	tool := newDianaSubtaskTool(runtime, event)
	if !strings.Contains(tool.Description(), "mode=expert") {
		t.Fatalf("configured expert should advertise mode=expert: %s", tool.Description())
	}
	schemaBytes, _ := json.Marshal(tool.InputSchema())
	if !strings.Contains(string(schemaBytes), `"expert"`) {
		t.Fatalf("configured expert should expose expert enum: %s", string(schemaBytes))
	}

	// 单轮最多允许 2 次 expert 调用；第 3 次必须被限流拒绝。
	out, err := tool.Run(context.Background(), map[string]any{
		"max_concurrency": 1,
		"tasks": []any{
			map[string]any{"id": "e1", "mode": "expert", "objective": "分析死锁根因", "material": "goroutine 1: lock A -> lock B; goroutine 2: lock B -> lock A"},
			map[string]any{"id": "e2", "mode": "expert", "objective": "给出无锁队列替代方案"},
			map[string]any{"id": "e3", "mode": "expert", "objective": "第三次超出单轮上限"},
		},
	})
	if err != nil {
		t.Fatalf("expert batch run failed: %v", err)
	}
	var batch subtaskBatchResult
	if err := json.Unmarshal([]byte(out), &batch); err != nil {
		t.Fatalf("decode batch result: %v (%s)", err, out)
	}
	if len(batch.Results) != 3 {
		t.Fatalf("results len = %d, want 3", len(batch.Results))
	}
	if batch.Results[0].Status != "completed" || !strings.Contains(batch.Results[0].Output, "锁顺序反转") || batch.Results[0].ModelTurns != 1 {
		t.Fatalf("e1 = %#v", batch.Results[0])
	}
	if batch.Results[1].Status != "completed" {
		t.Fatalf("e2 = %#v", batch.Results[1])
	}
	if batch.Results[2].Status != "failed" || !strings.Contains(batch.Results[2].Error, "单轮最多调用") {
		t.Fatalf("e3 should be rejected by per-turn expert cap: %#v", batch.Results[2])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(usedModels) != 2 || usedModels[0] != "strong-pro" || usedModels[1] != "strong-pro" {
		t.Fatalf("usedModels = %#v, want 2 calls to strong-pro", usedModels)
	}
	if len(usedPurposes) != 2 || usedPurposes[0] != PurposeExpert || usedPurposes[1] != PurposeExpert {
		t.Fatalf("usedPurposes = %#v, want PurposeExpert", usedPurposes)
	}
	if len(sawRequests) != 2 || len(sawRequests[0].Messages) != 2 || sawRequests[0].Messages[0].Role != llm.RoleSystem {
		t.Fatalf("expert request should stay compact (1 system + 1 user): %#v", sawRequests)
	}
}

func TestSubtaskExpertValidatesInputBudget(t *testing.T) {
	_, err := parseBatchSubtask(map[string]any{
		"id":        "e-big-obj",
		"mode":      "expert",
		"objective": strings.Repeat("难", maximumExpertObjectiveRunes+1),
	})
	if err == nil || !strings.Contains(err.Error(), "expert objective") {
		t.Fatalf("oversized objective err = %v", err)
	}
	_, err = parseBatchSubtask(map[string]any{
		"id":        "e-big-mat",
		"mode":      "expert",
		"objective": "帮我修 bug",
		"material":  strings.Repeat("码", maximumExpertMaterialRunes+1),
	})
	if err == nil || !strings.Contains(err.Error(), "expert material") {
		t.Fatalf("oversized material err = %v", err)
	}
}

func TestReplyRunHooksSuggestExpertAfterConsecutiveToolFailures(t *testing.T) {
	cfgWithExpert := BotConfig{
		ModelRoles: map[string]ModelRole{
			"chat":   {ProfileID: "fast", Model: "fast-flash"},
			"expert": {ProfileID: "strong", Model: "strong-pro"},
		},
	}
	hooks := newReplyRunHooks(botHasExpertModel(cfgWithExpert))
	hooks.AfterToolCall(context.Background(), agent.Step{Tool: "run_command", Error: "exit 1"})
	req1, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "修一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if requestMessagesContain(req1.Messages, "mode=expert") {
		t.Fatalf("single tool failure should not suggest expert yet: %#v", req1.Messages)
	}
	hooks.AfterToolCall(context.Background(), agent.Step{Tool: "run_command", Error: "exit 2"})
	req2, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "修一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !requestMessagesContain(req2.Messages, "mode=expert") {
		t.Fatalf("two consecutive tool failures should remind model of mode=expert: %#v", req2.Messages)
	}
	// 成功一次后连续失败清零，不再提示。
	hooks.AfterToolCall(context.Background(), agent.Step{Tool: "run_command", Output: "ok"})
	req3, err := hooks.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "修一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if requestMessagesContain(req3.Messages, "mode=expert") {
		t.Fatalf("successful tool call should reset consecutive failure reminder: %#v", req3.Messages)
	}

	// 未配置专家模型时不提示。
	hooksNoExpert := newReplyRunHooks(botHasExpertModel(BotConfig{}))
	hooksNoExpert.AfterToolCall(context.Background(), agent.Step{Tool: "run_command", Error: "e1"})
	hooksNoExpert.AfterToolCall(context.Background(), agent.Step{Tool: "run_command", Error: "e2"})
	reqNoExpert, err := hooksNoExpert.PrepareRequest(context.Background(), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "修一下"}}})
	if err != nil {
		t.Fatal(err)
	}
	if requestMessagesContain(reqNoExpert.Messages, "mode=expert") {
		t.Fatalf("unconfigured expert should never emit reminder: %#v", reqNoExpert.Messages)
	}
}
