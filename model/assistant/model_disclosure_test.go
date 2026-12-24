// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 主聊天走 chatGatewaySystemPromptParts，那句「不透露模型」以前只加在直连路径上，
// 设成仅主人后群友问起，模型没收到任何约束。
func TestChatGatewayPromptHidesModelByDisclosure(t *testing.T) {
	for _, kind := range []EventKind{EventKindGroup, EventKindPrivate} {
		for _, tc := range []struct {
			mode           ModelDisclosure
			rel            RelationshipPolicy
			hidden, member bool
		}{
			{"", RelationshipPolicy{}, false, false},
			{ModelDisclosureEveryone, RelationshipPolicy{}, false, false},
			{ModelDisclosureOwner, RelationshipPolicy{}, false, true},
			{ModelDisclosureOwner, RelationshipPolicy{Owner: true}, false, false},
			{ModelDisclosureOwner, RelationshipPolicy{Admin: true}, false, false},
			{ModelDisclosureNone, RelationshipPolicy{}, true, false},
			{ModelDisclosureNone, RelationshipPolicy{Owner: true}, true, false},
		} {
			cfg := BotConfig{ModelDisclosure: tc.mode}
			rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
			head, tail := rt.chatGatewaySystemPromptParts(MessageEvent{Kind: kind, GroupID: "30001", UserID: "20001"}, nil, cfg, tc.rel)
			if got := strings.Contains(head, promptModelHidden); got != tc.hidden {
				t.Errorf("%s mode=%q rel=%+v: hidden rule in head = %v", kind, tc.mode, tc.rel, got)
			}
			if got := strings.Contains(tail, promptModelUndisclosed); got != tc.member {
				t.Errorf("%s mode=%q rel=%+v: undisclosed rule in tail = %v", kind, tc.mode, tc.rel, got)
			}
			// 随发言者变的那句不能进群里共用的头部，关闭时那句也不必在尾部重复。
			if strings.Contains(head, promptModelUndisclosed) || strings.Contains(tail, promptModelHidden) {
				t.Errorf("%s mode=%q rel=%+v: rule placed in the wrong section", kind, tc.mode, tc.rel)
			}
		}
	}
}

func modelDisclosureTestRuntime(t *testing.T, mode ModelDisclosure) *Runtime {
	t.Helper()
	set := llm.ProfileSet{Profiles: []llm.Profile{{
		ID: "main", Name: "主对话", Group: llm.GroupChat,
		Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "k3", Models: []llm.ModelInfo{{ID: "k3"}, {ID: "k3-vision"}}},
	}}}
	return NewRuntime(BotConfig{OwnerID: "10001", ModelDisclosure: mode}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: set}, nil, nil, nil)
}

func TestHideModelIdentityBySpeaker(t *testing.T) {
	cause := llmProviderAttemptError{profile: "主对话", provider: llm.ProviderOpenAICompatible, model: "k3", cause: errors.New(`status=404 model "upstream-k3-0711" not found`)}
	raw := publicChatErrorMessage(cause)
	timeout := publicChatErrorMessage(llmProviderAttemptError{profile: "主对话", provider: llm.ProviderOpenAICompatible, model: "k3", cause: context.DeadlineExceeded})
	for _, text := range []string{raw, timeout} {
		if !strings.Contains(text, "k3") {
			t.Fatalf("test input no longer carries the model: %q", text)
		}
	}
	member := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "20001"}
	owner := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "10001"}
	for _, tc := range []struct {
		mode   ModelDisclosure
		event  MessageEvent
		hidden bool
	}{
		{ModelDisclosureEveryone, member, false},
		{ModelDisclosureOwner, owner, false},
		{ModelDisclosureOwner, member, true},
		{ModelDisclosureNone, owner, true},
		{ModelDisclosureNone, member, true},
	} {
		rt := modelDisclosureTestRuntime(t, tc.mode)
		for _, text := range []string{raw, timeout} {
			got := rt.hideModelIdentity(tc.event, text)
			if !tc.hidden {
				if got != text {
					t.Errorf("mode=%q user=%s: text changed to %q", tc.mode, tc.event.UserID, got)
				}
				continue
			}
			for _, leak := range []string{"k3", "主对话", string(llm.ProviderOpenAICompatible)} {
				if strings.Contains(got, leak) {
					t.Errorf("mode=%q user=%s: %q leaked in %q", tc.mode, tc.event.UserID, leak, got)
				}
			}
		}
	}

	rt := modelDisclosureTestRuntime(t, ModelDisclosureOwner)
	for input, want := range map[string]string{
		"上游模型服务请求超时，请稍后重试。（配置档“主对话”(openai_compatible · k3)）": "上游模型服务请求超时，请稍后重试。",
		"openai_compatible · k3 调用失败：EOF":                     "模型服务 调用失败：EOF",
		"识图模型 k3-vision 没收到图片":                                "识图模型 [模型] 没收到图片",
		"用k3时出错":                                              "用[模型]时出错",
		"task3 失败，编号 k31，model is overloaded":                 "task3 失败，编号 k31，model is overloaded",
	} {
		if got := rt.hideModelIdentity(member, input); got != want {
			t.Errorf("hideModelIdentity(%q) = %q, want %q", input, got, want)
		}
	}
}

// 识图失败的原因会截断到固定长度，模型名要在截断之前去掉，否则剩半个认不出来。
func TestImageFailureDetailHidesModelBeforeTruncating(t *testing.T) {
	rt := modelDisclosureTestRuntime(t, ModelDisclosureOwner)
	member := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "20001"}
	hide := func(text string) string { return rt.hideModelIdentity(member, text) }
	if got := imageFailureDetail(newVisionNotDeliveredError("k3-vision", "no image"), hide); strings.Contains(got, "k3") || !strings.Contains(got, "没收到图片") {
		t.Fatalf("not delivered detail = %q", got)
	}
	long := strings.Repeat("错", imageFailureDetailLimit-6) + " k3-vision 不可用"
	if got := imageFailureDetail(errors.New(long), hide); strings.Contains(got, "k3") {
		t.Fatalf("truncated detail = %q", got)
	}
}

func TestSlashStatusModelLineFollowsDisclosure(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "20001"}
	for _, tc := range []struct {
		mode    ModelDisclosure
		manager bool
		want    bool
	}{
		{ModelDisclosureEveryone, false, true},
		{ModelDisclosureOwner, false, false},
		{ModelDisclosureOwner, true, true},
		{ModelDisclosureNone, true, false},
	} {
		got := modelDisclosureTestRuntime(t, tc.mode).renderSlashStatus(context.Background(), event, tc.manager)
		if strings.Contains(got, "当前模型") != tc.want || strings.Contains(got, "k3") != tc.want {
			t.Errorf("mode=%q manager=%v: status = %q", tc.mode, tc.manager, got)
		}
		if !strings.Contains(got, "缓存命中率") {
			t.Errorf("mode=%q: other status lines are gone: %q", tc.mode, got)
		}
	}
}

// 选「关闭」后主人的 admin 族里也没有查模型，配置工具不列当前模型；切换模型仍然能用。
func TestModelHiddenFromOwnerTools(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	cfg := standardModeBotConfig()
	cfg.OwnerID, cfg.ModelDisclosure = "10001", ModelDisclosureNone
	cfg.ModelRoles = map[string]ModelRole{"chat": {ProfileID: "main", Model: "k3"}}
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), modelDisclosureTestRuntime(t, "").llmStore, nil, nil, nil)
	defer rt.closeAgentRegistryCache()
	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "10001"}
	reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicyFor("10001", "10001"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	admin, ok := reg.Get(dianaAdminFamilyName)
	if !ok {
		t.Fatal("admin family not registered")
	}
	schema, _ := json.Marshal(admin.(interface{ InputSchema() map[string]any }).InputSchema())
	if strings.Contains(admin.Description(), "当前模型") || strings.Contains(admin.Description(), runtimeModelFamilyMember.Summary) {
		t.Fatalf("admin family still offers model lookup: %s", admin.Description())
	}
	if !strings.Contains(string(schema), "llm_config") {
		t.Fatal("llm_config must stay available for switching models")
	}
	_, tail := rt.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{Owner: true}, true, reg)
	if !strings.Contains(tail, promptModelHidden) {
		t.Fatal("direct path must carry the hidden rule for the owner")
	}
	// 主人说「查一下配置念给我」时，两个配置工具都不能交出模型、供应商和可选清单。
	list, err := newDianaLLMConfigTool(rt, event).Run(context.Background(), map[string]any{"operation": "list"})
	if err != nil || strings.Contains(list, "k3") || strings.Contains(list, "主对话") || strings.Contains(list, "providers") {
		t.Fatalf("llm_config list = %s, %v", list, err)
	}
	rt.SetConsoleConfigManager(&testConsoleConfigManager{})
	defer rt.SetConsoleConfigManager(nil)
	provider := map[string]any{"operation": "get", "resource": "provider"}
	if body, err := newDianaBotConfigTool(rt, event).Run(context.Background(), provider); err == nil || !strings.Contains(err.Error(), "不公开") {
		t.Fatalf("provider resource = %s, %v", body, err)
	}
	for _, section := range []string{"all", "bot", "llm"} {
		body, err := newDianaBotConfigTool(rt, event).Run(context.Background(), map[string]any{"operation": "get", "section": section})
		if err != nil || strings.Contains(body, "k3") || strings.Contains(body, "主对话") {
			t.Fatalf("bot_config %s = %s, %v", section, body, err)
		}
	}
	// WebUI 管理会话要登录，照常能看；其他档位的主人也照常。
	adminTool := newDianaBotConfigTool(rt, event)
	adminTool.admin = true
	if body, err := adminTool.Run(context.Background(), map[string]any{"operation": "get", "section": "bot"}); err != nil || !strings.Contains(body, "k3") {
		t.Fatalf("admin console view = %s, %v", body, err)
	}
	cfg.ModelDisclosure = ModelDisclosureOwner
	open := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), rt.llmStore, nil, nil, nil)
	defer open.closeAgentRegistryCache()
	if list, err := newDianaLLMConfigTool(open, event).Run(context.Background(), map[string]any{"operation": "list"}); err != nil || !strings.Contains(list, "model_roles") {
		t.Fatalf("owner mode list = %s, %v", list, err)
	}
}
