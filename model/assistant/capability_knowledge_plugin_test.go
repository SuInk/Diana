// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCapabilityKnowledgePluginRetrievesRelevantCapabilities(t *testing.T) {
	plugin := NewCapabilityKnowledgePlugin()
	tool := plugin.AgentTools()[0]
	raw, err := tool.Run(context.Background(), map[string]any{"query": "你能看懂并解析视频吗", "limit": 3})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Items []capabilitySearchHit `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) == 0 || result.Items[0].ID != "core:media" {
		t.Fatalf("items=%#v", result.Items)
	}
}

func TestCapabilityKnowledgeUsesCurrentPlatformOnly(t *testing.T) {
	plugin := NewCapabilityKnowledgePlugin()
	tool := capabilityToolForConfig(plugin.AgentTools()[0], BotConfig{Platform: PlatformTelegram}.WithDefaults())
	raw, err := tool.Run(context.Background(), map[string]any{"query": "当前窗口支持 Markdown 吗", "limit": 8})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"id":"runtime:platform-output"`) || !strings.Contains(raw, "当前会话运行在 Telegram") {
		t.Fatalf("current platform capability missing: %s", raw)
	}
	if strings.Contains(raw, "OneBot v11 消息不渲染 Markdown") {
		t.Fatalf("another platform rule leaked into capability result: %s", raw)
	}
}

func TestImageCapabilityRequiresFamiliarRelationship(t *testing.T) {
	for _, document := range coreCapabilityDocuments {
		if document.ID != "core:image" {
			continue
		}
		if document.Required != "熟悉" || !strings.Contains(document.Content, "熟悉等级可生成和编辑图片") {
			t.Fatalf("image capability = %#v", document)
		}
		return
	}
	t.Fatal("core:image capability missing")
}

func TestDefaultPluginManagerExposesCapabilityRAGAndLivePluginStates(t *testing.T) {
	manager := NewDefaultPluginManager()
	state, ok := manager.Get(capabilityKnowledgePluginID)
	if !ok || !state.Installed || !state.Enabled {
		t.Fatalf("state=%#v ok=%v", state, ok)
	}
	var toolFound bool
	tools, err := manager.AgentToolsWithOverrides(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name() != "capabilities" {
			continue
		}
		toolFound = true
		raw, err := tool.Run(context.Background(), map[string]any{"query": "有哪些链接解析插件"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(raw, resolverPluginID) || !strings.Contains(raw, `"source":"plugin_manifest"`) {
			t.Fatalf("raw=%s", raw)
		}
	}
	if !toolFound {
		t.Fatal("capabilities tool missing")
	}
}

func TestRuntimeAgentUsesCapabilityRAGForSelfKnowledge(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"gw-cap","name":"use_tool","arguments":{"category":"other","task":"查询机器人是否能解析视频"}}]`,
		`{"action":"tool","tool":"capabilities","input":{"query":"你能解析视频吗","limit":3}}`,
		`{"action":"final","content":"能解析视频并抽取多帧理解内容。"}`,
		`可以，我能读取视频并抽取多帧理解内容。`,
	}}
	runtime := NewRuntime(BotConfig{OwnerID: "owner", AgentEnabled: true, ReplySafetyMasterEnabled: boolPointer(false)}, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindPrivate, UserID: "user", MessageID: "capability", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "你能解析视频吗"}}}}
	reply, err := runtime.replyTo(context.Background(), event, "你能解析视频吗")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "抽取多帧") || len(provider.requests) != 4 {
		t.Fatalf("reply=%q requests=%d", reply, len(provider.requests))
	}
	if !requestMessagesContain(provider.requests[2].Messages, `"id":"core:media"`) {
		t.Fatalf("retrieval missing: %#v", provider.requests[2].Messages)
	}
	foundCapGuidance := requestMessagesContain(provider.requests[1].Messages, "问能做什么、某功能怎么运作")
	for _, tool := range provider.requests[1].Tools {
		if strings.Contains(tool.Description, "问能做什么、某功能怎么运作") {
			foundCapGuidance = true
		}
	}
	if !foundCapGuidance {
		t.Fatalf("capability guidance missing from worker tools/messages: tools=%#v", provider.requests[1].Tools)
	}
}

func TestCapabilityKnowledgeRecommendsSnowLumaForQQDeployment(t *testing.T) {
	plugin := NewCapabilityKnowledgePlugin()
	tool := plugin.AgentTools()[0]
	for _, query := range []string{"部署 Diana 接 QQ 用哪个 OneBot 客户端", "QQ 机器人怎么部署"} {
		raw, err := tool.Run(context.Background(), map[string]any{"query": query, "limit": 3})
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Items []capabilitySearchHit `json:"items"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) == 0 || result.Items[0].ID != "core:qq-onebot-client" {
			t.Fatalf("query %q: items=%#v", query, result.Items)
		}
	}
}

// 问命令行时要检索到 CLI 条目：知识库以前没有这块，机器人就说 Diana 没有 CLI。
func TestCapabilityKnowledgeFindsCLI(t *testing.T) {
	plugin := NewCapabilityKnowledgePlugin()
	tool := plugin.AgentTools()[0]
	for _, query := range []string{"终端命令 命令行 执行 diana 命令", "Diana 有 CLI 子命令吗", "diana doctor 是干嘛的", "管理员密码忘了怎么重置"} {
		raw, err := tool.Run(context.Background(), map[string]any{"query": query, "limit": 3})
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Items []capabilitySearchHit `json:"items"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) == 0 || result.Items[0].ID != "core:cli" {
			t.Fatalf("query %q: items=%#v", query, result.Items)
		}
	}
}

func TestCapabilityDiscoveryExplainsHostAccessWithoutGrantingIt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		owner, safe bool
		reason      string
	}{
		{"member", false, false, "需要机器人主人权限"},
		{"safe", true, true, "安全模式"},
		{"owner", true, false, "默认可用"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := BotConfig{OwnerID: "owner", AgentEnabled: true}
			if tc.safe {
				cfg.AgentMode = AgentModeSafe
			}
			r := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
			user := "member"
			if tc.owner {
				user = "owner"
			}
			event := MessageEvent{UserID: user, Kind: EventKindPrivate}
			policy := RelationshipPolicyFor(UserMemoryProfile{}, "owner", user)
			registry, err := r.newReplyAgentRegistry(context.Background(), r.ProfileConfig(""), event, policy, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Close()
			tool, ok := registry.Get("capabilities")
			if !ok {
				t.Fatal("public discovery unavailable")
			}
			raw, err := tool.Run(context.Background(), map[string]any{"query": "宿主机文件磁盘命令执行权限", "limit": 3})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(raw, "core:host-access") || !strings.Contains(raw, tc.reason) {
				t.Fatal(raw)
			}
			_, callable := registry.Get(hostAccessToolName)
			want := tc.owner && !tc.safe
			if callable != want {
				t.Fatalf("callable=%v want=%v", callable, want)
			}
			if !want && !registry.PolicyDenied(hostAccessToolName) {
				t.Fatal("unavailable tool reported as nonexistent")
			}
			// 宿主机权限说明已统一走 capabilities 工具与稳定头部静态规则，不再每轮动态注入尾部。
			prompt := relationshipPermissionContext(policy, r.ProfileConfig(""))
			if strings.Contains(prompt, "宿主机访问能力存在") {
				t.Fatalf("dynamic host_access line should not be injected per turn: %s", prompt)
			}
		})
	}
}

func TestHostAccessSelfFactDoesNotRequireToolCall(t *testing.T) {
	for _, query := range []string{"你能查看宿主机吗", "帮我执行终端命令", "查询磁盘"} {
		text := capabilitySelfFactContext(query)
		if !strings.Contains(text, "host_access") || !strings.Contains(text, "普通用户") {
			t.Fatal(text)
		}
	}
}
