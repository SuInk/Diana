// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestRuntimeModelToolReadsActualProfileSelection(t *testing.T) {
	failover, err := newProfileFailoverLLMProvider([]llm.Profile{
		{ID: "first", Name: "主力配置", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, APIFormat: llm.APIFormatResponses, Model: "gpt-5.3"}},
		{ID: "second", Name: "备用配置", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderAnthropic, Model: "claude-sonnet"}},
	}, func(llm.ProviderConfig) (LLMProvider, error) { return &capturingLLMProvider{reply: "ok"}, nil }, false, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	failover.current = 1
	provider := &runtimeAgentLLMProvider{providers: map[string]LLMProvider{llm.GroupChat: failover}, lastGroup: llm.GroupChat}
	result, err := newDianaRuntimeModelTool(provider).Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// 模型 ID、供应商、配置名分成三个字段：以前 provider 里装的是配置显示名，
	// 模型照着念，用户问「什么模型」拿到的是一个配置名。
	for _, want := range []string{
		`"model_id":"claude-sonnet"`,
		`"provider":"anthropic"`,
		`"config_name":"备用配置"`,
		`"group":"default"`,
		`"group_label":"对话"`,
	} {
		if !strings.Contains(result, want) {
			t.Fatalf("result %q does not contain %q", result, want)
		}
	}
}

func TestRuntimeModelToolReadsRegistrySelectionThroughRetryWrapper(t *testing.T) {
	registry := llm.NewProviderRegistry()
	adapter := &retryRegistryAdapter{succeedAt: 1}
	if err := registry.RegisterProvider(llm.ProviderDefinition{
		ID: "sub2api", Name: "Sub2API", Protocol: llm.ProtocolOpenAIResponses, Enabled: true,
	}, adapter); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterModel(llm.ModelDefinition{
		ID: "sub2api:gpt-test", ProviderID: "sub2api", ModelID: "gpt-test", Name: "gpt-test",
	}); err != nil {
		t.Fatal(err)
	}
	selected := registryLLMProvider(registry, llm.AgentModelConfig{ProviderID: "sub2api", ModelID: "sub2api:gpt-test"}, true)
	provider := &runtimeAgentLLMProvider{providers: map[string]LLMProvider{llm.GroupChat: selected}, lastGroup: llm.GroupChat}
	result, err := newDianaRuntimeModelTool(provider).Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"provider":"sub2api"`, `"config_name":"Sub2API"`, `"model_id":"gpt-test"`, `"group":"default"`} {
		if !strings.Contains(result, want) {
			t.Fatalf("result %q does not contain %q", result, want)
		}
	}
}

func TestRuntimeModelToolIsSemanticToolWithoutPromptMatching(t *testing.T) {
	tool := newDianaRuntimeModelTool(nil)
	if tool.Name() != dianaRuntimeModelToolName || !strings.Contains(tool.Description(), "用户问模型") {
		t.Fatalf("unexpected tool metadata: %q %q", tool.Name(), tool.Description())
	}
}

// 换到识图用途时报的是那一档实际用的模型，不是对话模型。
func TestRuntimeModelToolFollowsTheGroupInUse(t *testing.T) {
	build := func(model string) LLMProvider {
		failover, err := newProfileFailoverLLMProvider([]llm.Profile{
			{ID: model, Name: model, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: model}},
		}, func(llm.ProviderConfig) (LLMProvider, error) { return &capturingLLMProvider{reply: "ok"}, nil }, false, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		return failover
	}
	provider := &runtimeAgentLLMProvider{
		providers: map[string]LLMProvider{llm.GroupChat: build("chat-model"), llm.GroupVision: build("vision-model")},
		lastGroup: llm.GroupVision,
	}
	result, err := newDianaRuntimeModelTool(provider).Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, `"model_id":"vision-model"`) || !strings.Contains(result, `"group":"vision"`) {
		t.Fatalf("result = %q", result)
	}
	if !strings.Contains(result, `"group_label":"视觉理解"`) {
		t.Fatalf("group label missing: %q", result)
	}
}

// 配置名不是模型名：这条守的是「知道自己的配置、却说不出模型 ID」那个表现。
func TestRuntimeModelToolSeparatesModelIDFromConfigName(t *testing.T) {
	failover, err := newProfileFailoverLLMProvider([]llm.Profile{
		{ID: "chat", Name: "主对话模型", Config: llm.ProviderConfig{
			Provider: llm.ProviderOpenAICompatible, APIFormat: llm.APIFormatResponses, Model: "gpt-5.6-sol",
		}},
	}, func(llm.ProviderConfig) (LLMProvider, error) { return &capturingLLMProvider{reply: "ok"}, nil }, false, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	provider := &runtimeAgentLLMProvider{providers: map[string]LLMProvider{llm.GroupChat: failover}, lastGroup: llm.GroupChat}
	identity, err := provider.currentModelIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if identity.ModelID != "gpt-5.6-sol" {
		t.Fatalf("model id = %q", identity.ModelID)
	}
	if identity.ConfigName != "主对话模型" || identity.Provider != "openai_compatible" {
		t.Fatalf("identity = %+v", identity)
	}
	// 结果自带一句用法说明，免得模型拿配置名当模型名回答。
	if !strings.Contains(identity.ReplyGuidance, "model_id") || !strings.Contains(identity.ReplyGuidance, "config_name") {
		t.Fatalf("reply guidance = %q", identity.ReplyGuidance)
	}
}

// 模型分组配上后备路由之后走的是 registryFailoverLLMProvider。这个分支以前不在
// 类型 switch 里，于是用户问「你是什么模型」只会得到「当前 Provider 未公开模型身份」，
// 而身份其实就存在当前候选里。
func TestRuntimeModelToolReadsRegistryFailoverSelection(t *testing.T) {
	registry := llm.NewProviderRegistry()
	for _, item := range []struct{ id, model string }{{"primary", "gpt-fast"}, {"backup", "gpt-stable"}} {
		if err := registry.RegisterProvider(llm.ProviderDefinition{
			ID: item.id, Name: "供应商-" + item.id, Protocol: llm.ProtocolOpenAIResponses, Enabled: true,
		}, &retryRegistryAdapter{succeedAt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := registry.RegisterModel(llm.ModelDefinition{
			ID: item.id + ":" + item.model, ProviderID: item.id, ModelID: item.model, Name: item.model,
		}); err != nil {
			t.Fatal(err)
		}
	}
	failover, err := newRegistryFailoverLLMProvider(registry, []llm.Profile{
		{ID: "primary", Group: llm.GroupChat, Config: llm.ProviderConfig{Model: "gpt-fast"}},
		{ID: "backup", Group: llm.GroupChat, Config: llm.ProviderConfig{Model: "gpt-stable"}},
	}, true, true)
	if err != nil {
		t.Fatal(err)
	}

	provider := &runtimeAgentLLMProvider{providers: map[string]LLMProvider{llm.GroupChat: failover}, lastGroup: llm.GroupChat}
	result, err := newDianaRuntimeModelTool(provider).Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("主路由的模型身份读不出来：%v", err)
	}
	if !strings.Contains(result, `"model_id":"gpt-fast"`) {
		t.Fatalf("result = %q，期望报告主路由 gpt-fast", result)
	}

	// 切到后备之后要报告后备那条，而不是继续念主路由。
	failover.current = 1
	result, err = newDianaRuntimeModelTool(provider).Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("后备路由的模型身份读不出来：%v", err)
	}
	if !strings.Contains(result, `"model_id":"gpt-stable"`) || !strings.Contains(result, `"provider":"backup"`) {
		t.Fatalf("result = %q，期望报告后备路由 gpt-stable/backup", result)
	}
}

// 仅主人模式下，对非主人在尾部明说不透露模型；主人和公开模式下不出现。
// 早期的 none 档已并入 owner：主人始终能看。「被问模型就去查」不再单独成段，
// 写在 runtime_model 的描述和 info 族说明里。
func TestModelDisclosureGatesPromptBySpeaker(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "1"}
	registry := agent.NewToolRegistry(newDianaRuntimeModelTool(nil))
	cases := []struct {
		mode     ModelDisclosure
		owner    bool
		agent    bool
		wantHide bool
	}{
		{ModelDisclosureOwner, false, true, true},
		{ModelDisclosureOwner, false, false, true},
		{"none", false, true, true},
		{ModelDisclosureOwner, true, true, false},
		{"none", true, true, false},
		{"", false, true, false},
		{ModelDisclosureEveryone, false, true, false},
	}
	for _, tc := range cases {
		runtime := NewRuntime(BotConfig{ModelDisclosure: tc.mode}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{Owner: tc.owner}, tc.agent, registry)
		if strings.Contains(head, promptModelUndisclosed) {
			t.Fatalf("mode=%q owner=%v: undisclosed rule must stay out of the shared head", tc.mode, tc.owner)
		}
		if got := strings.Contains(tail, promptModelUndisclosed); got != tc.wantHide {
			t.Fatalf("mode=%q owner=%v agent=%v: undisclosed rule in tail=%v", tc.mode, tc.owner, tc.agent, got)
		}
		if strings.Contains(head+tail, "必须调 runtime_model") {
			t.Fatalf("mode=%q owner=%v: removed runtime_model rule came back", tc.mode, tc.owner)
		}
	}
}

func TestModelDisclosedTo(t *testing.T) {
	for _, tc := range []struct {
		mode  ModelDisclosure
		owner bool
		want  bool
	}{
		{"", true, true},
		{"", false, true},
		{ModelDisclosureOwner, false, false},
		{"bogus", false, false},
		{"none", true, true},
		{"none", false, false},
		{ModelDisclosureEveryone, false, true},
	} {
		if got := modelDisclosedTo(BotConfig{ModelDisclosure: tc.mode}, tc.owner); got != tc.want {
			t.Fatalf("mode=%q owner=%v: got %v", tc.mode, tc.owner, got)
		}
	}
}
