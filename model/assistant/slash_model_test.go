// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func newSlashModelRuntime(t *testing.T) (*Runtime, *stubLLMProfileStore) {
	t.Helper()
	store := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "main", Name: "主配置", Group: "default", Config: llm.ProviderConfig{
				Provider: llm.ProviderOpenAICompatible, APIKey: "valid-key", Model: "example-chat-model",
				Models: []llm.ModelInfo{{ID: "example-chat-model"}, {ID: "example-pro-model"}},
			}},
		},
	}}
	runtime := NewRuntime(BotConfig{
		OwnerID:    "100200002",
		BotAccount: "100200001",
		ModelRoles: map[string]ModelRole{"chat": {ProfileID: "main", Model: "example-chat-model"}},
	}, nilChannel{}, newCommandPluginManager(), store, nil, &restoredConfigSaver{}, nil)
	runtime.SetLLMModelLister(func(context.Context, llm.ProviderConfig) ([]llm.ModelInfo, error) {
		return []llm.ModelInfo{{ID: "example-chat-model"}, {ID: "example-pro-model"}}, nil
	})
	// 换模型前的可用性探测走本地假客户端，不出网。
	runtime.SetLLMProviderConfigFactory(func(llm.ProviderConfig) (LLMProvider, error) {
		return &modelSwitchTestClient{LLMProvider: &privacyRequestProvider{reply: "OK"}}, nil
	})
	return runtime, store
}

func slashModelEvent(userID, text, messageID string) MessageEvent {
	return MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     userID,
		MessageID:  messageID,
		RawMessage: text,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

// /model 不带参数：先说现在用哪个对话模型，再列配置和用法。
func TestSlashModelShowsCurrentModelAndUsage(t *testing.T) {
	runtime, _ := newSlashModelRuntime(t)
	reply, handled := runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200002", "/model", "model-1"), "")
	if !handled {
		t.Fatal("/model not handled")
	}
	for _, want := range []string{"当前对话模型：主配置 / example-chat-model", "提供商配置列表", "/model <模型>"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("/model reply missing %q:\n%s", want, reply)
		}
	}
}

// /model <模型> 和 llm_config 工具走同一条路：测试可用后写进这台机器人的模型分配。
func TestSlashModelSwitchesChatModel(t *testing.T) {
	runtime, store := newSlashModelRuntime(t)
	reply, handled := runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200002", "/model example-pro-model", "model-2"), "")
	if !handled || !strings.Contains(reply, "已把对话模型换成 example-pro-model") {
		t.Fatalf("/model switch reply=%q handled=%v", reply, handled)
	}
	roles := normalizeModelRoles(runtime.ProfileConfig("").ModelRoles)
	if roles["chat"].Model != "example-pro-model" || roles["chat"].ProfileID != "main" {
		t.Fatalf("chat role = %#v", roles["chat"])
	}
	if got := store.Current(); got.Model != "example-chat-model" {
		t.Fatalf("/model 不该改提供商配置本身: %#v", got)
	}

	// 「配置名/模型」写法，和 OpenClaw、Hermes 的「提供商/模型」一致。
	reply, _ = runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200002", "/model 主配置/example-chat-model", "model-3"), "")
	if !strings.Contains(reply, "已把对话模型换成 example-chat-model") {
		t.Fatalf("/model <配置名>/<模型> reply=%q", reply)
	}
}

func TestSlashModelResolvesIndexAndSlashedModelIDs(t *testing.T) {
	runtime, store := newSlashModelRuntime(t)
	store.set.Profiles = append(store.set.Profiles, llm.Profile{ID: "router", Name: "路由", Group: "default", Config: llm.ProviderConfig{
		Provider: llm.ProviderOpenAICompatible, APIKey: "valid-key", Model: "vendor/example-model",
	}})
	cases := []struct {
		target            string
		wantID, wantModel string
	}{
		// 序号按 /model 列表里的编号，换成那套配置的默认模型。
		{target: "2", wantID: "router"},
		// 斜杠前面是配置 ID 也认。
		{target: "router/other-model", wantID: "router", wantModel: "other-model"},
		// 斜杠前面不是配置名时整串当模型名，OpenRouter 式模型 ID 不会被拆坏。
		{target: "vendor/example-model", wantModel: "vendor/example-model"},
		{target: "example-pro-model", wantModel: "example-pro-model"},
	}
	for _, tc := range cases {
		command := llmConfigCommand{}
		if reply := runtime.resolveSlashModelTarget(tc.target, &command); reply != "" {
			t.Fatalf("%s: reply=%q", tc.target, reply)
		}
		if command.ProviderID != tc.wantID || command.Model != tc.wantModel {
			t.Fatalf("%s: command=%#v", tc.target, command)
		}
	}
	for _, bad := range []string{"0", "3"} {
		if reply := runtime.resolveSlashModelTarget(bad, &llmConfigCommand{}); !strings.Contains(reply, "不在列表里") {
			t.Fatalf("序号 %s reply=%q", bad, reply)
		}
	}
	if list := runtime.renderSlashModel(slashModelEvent("100200002", "/model", "m")); !strings.Contains(list, "1. 主配置") || !strings.Contains(list, "2. 路由") {
		t.Fatalf("列表没有编号：\n%s", list)
	}
}

func TestSlashModelRejectsMembersAndBadArguments(t *testing.T) {
	runtime, _ := newSlashModelRuntime(t)
	if reply, _ := runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200003", "/model example-pro-model", "model-4"), ""); !strings.Contains(reply, "权限不足") {
		t.Fatalf("member /model reply=%q", reply)
	}
	if reply, _ := runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200002", "/model a b", "model-5"), ""); !strings.HasPrefix(reply, "用法：") {
		t.Fatalf("/model a b reply=%q", reply)
	}
	if reply, _ := runtime.handleSlashControlCommand(context.Background(), slashModelEvent("100200002", "/model 群 重置", "model-6"), ""); !strings.Contains(reply, "只能在群聊") {
		t.Fatalf("private /model 群 重置 reply=%q", reply)
	}
	if roles := normalizeModelRoles(runtime.ProfileConfig("").ModelRoles); roles["chat"].Model != "example-chat-model" {
		t.Fatalf("被拒的指令不该改模型分配: %#v", roles["chat"])
	}
}
