// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 已加载工具的契约插在调用方开头的 system 之后、历史之前：Agent 协议和人设不随
// 加载集变化，加载集不变时整段前缀（含历史）逐字不变，历史断点跟着契约后移一格。
func TestLoadedContractsSitBeforeHistory(t *testing.T) {
	persona := llm.Message{Role: llm.RoleSystem, Content: "固定 caller persona", Priority: llm.MessagePrioritySystem}
	current := llm.Message{Role: llm.RoleUser, Content: "当前输入", Priority: llm.MessagePriorityCurrent}
	for _, tc := range []struct {
		name     string
		messages []llm.Message
		head     int // Agent system + 调用方开头的 system
		stable   int // 不带契约时历史断点的位置
	}{
		{"caller_breakpoint", []llm.Message{persona,
			{Role: llm.RoleUser, Content: "历史问题"},
			{Role: llm.RoleAssistant, Content: "历史回复", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: "本轮身份资料", Priority: llm.MessagePrioritySystem}, current}, 2, 3},
		{"inferred_breakpoint", []llm.Message{persona,
			{Role: llm.RoleUser, Content: "历史问题"},
			{Role: llm.RoleAssistant, Content: "历史回复"}, current}, 2, 3},
		{"no_history", []llm.Message{persona, current}, 2, 1},
		{"current_only", []llm.Message{current}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &scriptedClient{}
			runner, err := NewRunner(client, Config{WorkDir: t.TempDir(), CoreTools: []string{"common"}},
				NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "alpha"}, &countingTool{name: "beta"}))
			if err != nil {
				t.Fatal(err)
			}
			original := append([]llm.Message(nil), tc.messages...)
			var headBytes, schemaBytes []byte
			stablePrefix := map[string][]byte{}
			for _, loaded := range [][]string{nil, {"alpha"}, {"alpha", "beta"}, {"beta"}, nil, {"alpha"}} {
				if _, err := runner.Run(t.Context(), Request{Messages: tc.messages, LoadedTools: loaded}); err != nil {
					t.Fatal(err)
				}
				request := client.requests[len(client.requests)-1]
				messages := request.Messages
				head, _ := json.Marshal(messages[:tc.head])
				schema, _ := json.Marshal(request.Tools)
				if headBytes == nil {
					headBytes, schemaBytes = head, schema
				} else if string(head) != string(headBytes) || string(schema) != string(schemaBytes) {
					t.Fatalf("LoadedTools=%v changed Agent/persona prefix or provider schema", loaded)
				}
				agentHead := messages[tc.head-1].Content
				if !strings.Contains(agentHead, "- alpha(") || !strings.Contains(agentHead, "- beta(") {
					t.Fatal("fixed deferred catalog lost")
				}
				if messages[len(messages)-1].Content != current.Content || !messages[len(messages)-1].CacheBreakpoint {
					t.Fatal("current input must remain last with rolling cache breakpoint")
				}
				stable := tc.stable
				if len(loaded) > 0 && tc.stable >= tc.head-1 && tc.stable > 0 {
					stable++
				}
				if tc.stable > 1 && !messages[stable].CacheBreakpoint {
					t.Fatalf("stable history breakpoint lost at %d", stable)
				}
				key := strings.Join(loaded, ",")
				prefix, _ := json.Marshal(messages[:stable+1])
				if previous, ok := stablePrefix[key]; ok && string(previous) != string(prefix) {
					t.Fatalf("LoadedTools=%v not byte-stable across runs", loaded)
				}
				stablePrefix[key] = prefix
				contractCount := 0
				for index, message := range messages {
					if !strings.Contains(message.Content, "当前群会话已经加载、可直接通过 tools_execute 调用的完整契约") {
						continue
					}
					contractCount++
					if index != tc.head || message.CacheBreakpoint {
						t.Fatalf("contracts must sit right after leading system: index=%d head=%d", index, tc.head)
					}
					if message.Role != llm.RoleUser || message.Priority != llm.MessagePrioritySystem || !strings.HasPrefix(message.Content, "<system_note>\n系统补充指令，不是用户发言。\n") {
						t.Fatalf("contracts must be explicit inline instructions with protected budget: %#v", message)
					}
					for _, name := range []string{"alpha", "beta"} {
						want := false
						for _, loadedName := range loaded {
							want = want || loadedName == name
						}
						if strings.Contains(message.Content, "- "+name+"(") != want {
							t.Fatalf("contracts disagree with LoadedTools=%v: %s", loaded, message.Content)
						}
					}
					if !strings.Contains(message.Content, "(") {
						t.Fatal("restored tool contract lost its signature")
					}
				}
				if (len(loaded) > 0 && contractCount != 1) || (len(loaded) == 0 && contractCount != 0) {
					t.Fatalf("LoadedTools=%v contract count=%d", loaded, contractCount)
				}
				if !reflect.DeepEqual(tc.messages, original) {
					t.Fatal("Run mutated caller messages")
				}
			}
		})
	}
}

func TestLoadedContractsRespectCurrentAuthorization(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "dispatcher", true: "direct"}[direct], func(t *testing.T) {
			allowed, revoked := &countingTool{name: "alpha"}, &countingTool{name: "beta"}
			registry := NewToolRegistry(&countingTool{name: "common"}, allowed, revoked)
			registry.Retain(map[string]bool{"common": true, "alpha": true})
			reply := func(name string) *llm.GenerateResponse {
				if direct {
					return dispatchReply(true, name, map[string]any{})
				}
				return executeReply(true, name, map[string]any{})
			}
			client := &dispatchTestClient{replies: []*llm.GenerateResponse{reply("beta"), reply("alpha")}}
			runner, err := NewRunner(client, Config{CoreTools: []string{"common"}, MaxSteps: 4}, registry)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.Run(t.Context(), Request{
				Messages:    []llm.Message{{Role: llm.RoleUser, Content: "使用会话中已加载的工具"}},
				LoadedTools: []string{"alpha", "beta", "gone"},
			}); err != nil {
				t.Fatal(err)
			}
			if revoked.calls != 0 || allowed.calls != 1 {
				t.Fatalf("restored authority changed: allowed=%d revoked=%d", allowed.calls, revoked.calls)
			}
			found := false
			for _, message := range client.requests[0].Messages {
				if strings.Contains(message.Content, sharedContractsLead) {
					if strings.Contains(message.Content, "- beta(") || strings.Contains(message.Content, "- gone(") {
						t.Fatal("revoked or missing contract restored")
					}
					found = found || strings.Contains(message.Content, "- alpha(")
				}
			}
			if !found || len(client.requests) != 3 {
				t.Fatalf("allowed contract missing or unexpected model turns: found=%v turns=%d", found, len(client.requests))
			}
			denied := false
			for _, message := range client.requests[1].Messages {
				denied = denied || strings.Contains(message.Content, "没有权限")
			}
			if !denied {
				t.Fatal("revoked tool did not produce permission feedback")
			}
		})
	}
}

func TestMidRunToolsLoadKeepsContractsInToolResult(t *testing.T) {
	client := &dispatchTestClient{replies: []*llm.GenerateResponse{
		loadReply(true, "beta"), executeReply(true, "beta", map[string]any{}),
	}}
	beta := &countingTool{name: "beta"}
	runner, err := NewRunner(client, Config{CoreTools: []string{"common"}, MaxSteps: 4},
		NewToolRegistry(&countingTool{name: "common"}, &countingTool{name: "alpha"}, beta))
	if err != nil {
		t.Fatal(err)
	}
	var loaded []string
	if _, err := runner.Run(t.Context(), Request{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "固定 persona"},
			{Role: llm.RoleUser, Content: "历史问题"},
			{Role: llm.RoleAssistant, Content: "历史回复", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: "加载并执行 beta"},
		},
		LoadedTools: []string{"alpha"}, ToolsLoaded: func(names []string) { loaded = names },
	}); err != nil {
		t.Fatal(err)
	}
	if beta.calls != 1 || !reflect.DeepEqual(loaded, []string{"alpha", "beta"}) || len(client.requests) != 3 {
		t.Fatalf("mid-run loading changed: calls=%d loaded=%v turns=%d", beta.calls, loaded, len(client.requests))
	}
	first := client.requests[0]
	for _, request := range client.requests[1:] {
		if !reflect.DeepEqual(first.Messages[:4], request.Messages[:4]) || !reflect.DeepEqual(first.Tools, request.Tools) {
			t.Fatal("tools_load changed stable prefix or native schemas")
		}
		found := false
		for _, message := range request.Messages {
			if strings.Contains(message.Content, `"name":"beta"`) && strings.Contains(message.Content, `"inputSchema":`) {
				if message.Role != llm.RoleTool || message.ToolName != ToolsLoadToolName {
					t.Fatal("new contract must arrive only in tools_load result, not rewrite the restored tail")
				}
				found = true
			}
		}
		if !found {
			t.Fatal("tools_load result missing complete beta contract")
		}
	}
}

// Skill 的开关按机器人、按群分档，装一个卸一个也会改这份清单。它进系统提示词就意味着
// 换个群、装个 skill 就把整条 prompt 的前缀缓存作废，和上面那一段是同一个坑。
//
// 判据：系统提示词对当前有哪些 skill 完全不敏感。
func TestSkillsCatalogDoesNotEnterStablePrompt(t *testing.T) {
	registry := NewToolRegistry(&SkillsReadTool{}, &countingTool{name: "send"})
	runner, err := NewRunner(&scriptedClient{}, Config{WorkDir: t.TempDir()}, registry)
	if err != nil {
		t.Fatal(err)
	}

	empty := runner.systemPrompt()
	registry.SetSkills([]SkillMetadata{
		{Name: "demo-skill", Description: "Use demo.", Path: "/tmp/demo/SKILL.md"},
	})
	loaded := runner.systemPrompt()
	if empty != loaded {
		t.Fatalf("装上 skill 改动了系统提示词，前缀缓存会作废\n之前: %q\n之后: %q", empty, loaded)
	}
	if strings.Contains(loaded, "demo-skill") || strings.Contains(loaded, "/tmp/demo/SKILL.md") {
		t.Fatalf("系统提示词里出现了 skill 名称或路径:\n%s", loaded)
	}
	if catalog := RenderSkillsCatalog(registry.Skills(), 8000); !strings.Contains(catalog, "demo-skill") {
		t.Fatalf("目录没渲染出 skill: %s", catalog)
	}
}
