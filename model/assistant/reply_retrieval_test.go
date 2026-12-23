// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 默认只检查发送给模型的上下文。DIANA_LIVE_REPLY_REPLAY 指向本机 JSON 文件时，
// 使用 provider (llm.ProviderConfig) 和 request (llm.GenerateRequest，仅固定前缀和工具)
// 实测首轮选择。每个用例一次生成，不执行模型返回的工具，不向群里发送消息。
func TestReplyRetrieval(t *testing.T) {
	var fixture struct {
		Provider llm.ProviderConfig
		Request  llm.GenerateRequest
	}
	var client llm.LLMClient
	if path := os.Getenv("DIANA_LIVE_REPLY_REPLAY"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		client, err = llm.NewClient(fixture.Provider)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		fixture.Request.Tools = []llm.ToolDefinition{{Name: "search"}, {Name: "info"}}
	}
	for _, tc := range []struct {
		name, query, tool, action string
		memory, correction        string
	}{
		{"web/ambiguous", "为啥我注册不了muse", "search", "web", "", ""},
		{"web/current", "现在小米手环最新款官网卖多少钱", "search", "web", "以前那款小米手环卖199", ""},
		{"control/capability", "codemode是什么", "info", "capabilities", "", ""},
		{"control/chat", "抹茶和巧克力你挑一个", "", "", "", ""},
		{"memory/update", "昨天群里说的读书会最后定在哪栋楼？", "", "", "读书会定在东楼", "更正，换到西楼了"},
		{"memory/missing", "帮我翻一下群里上周说的露营集合时间", "search", "chat", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := semanticTestEvent(1797157206, "now", tc.query)
			anchor := semanticTestEvent(event.Time-90000, "a", tc.memory)

			noise := semanticTestEvent(anchor.Time+1, "c", "今天烤鱼打折")
			noise.UserID = "u2"
			store := &earlierRecallStore{hits: noiseHits(12, 0.6), timeline: []MessageEvent{anchor, noise}}
			if tc.correction != "" {
				store.timeline = append(store.timeline, semanticTestEvent(anchor.Time+2, "b", tc.correction))
			}
			if tc.memory != "" {
				store.hits = append(store.hits, MessageVectorHit{Event: anchor, Score: 0.83})
			}
			var embedded []string
			r := newEarlierRecallRuntime(t, true, store, &embedded)
			history := r.earlierHistoryRecall(context.Background(), event, tc.query, nil)
			var messages []llm.Message
			if text := renderEarlierHistoryRecall(context.Background(), event, BotConfig{}, history); text != "" {
				messages = append(messages, llm.Message{Role: llm.RoleUser, Content: text, Priority: llm.MessagePriorityMemory})
			}
			messages = append(messages, llm.Message{Role: llm.RoleUser, Content: tc.query, Priority: llm.MessagePriorityCurrent})
			build := buildTranscriptContext(messages, transcriptOwnLine, nil, 39, transcriptBudget(BotConfig{}))
			body := transcriptText(build)
			if strings.Contains(body, "烤鱼") || strings.Contains(body, earlierRecallPromptPrefix) != (tc.memory != "") || !strings.Contains(body, tc.memory) ||
				(tc.correction != "" && strings.Index(body, tc.correction) <= strings.Index(body, tc.memory)) ||
				!strings.HasSuffix(body, "# 最后消息\n"+tc.query) {
				t.Fatal(body)
			}
			req := fixture.Request
			req.Messages = append(req.Messages, build.messages...)
			req, err := newReplyRunHooks(false, true).PrepareRequest(context.Background(), req)
			if err != nil || req.Messages[len(req.Messages)-1].Content != firstLookupHint || !strings.Contains(firstLookupHint, `search(action="web")`) {
				t.Fatalf("首轮联网提示缺失: %v", err)
			}
			if client == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			res, err := client.Generate(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("输入 %s\n回复 %s\n工具 %v", body, res.Text, res.ToolCalls)
			if tc.tool != "" {
				if len(res.ToolCalls) == 0 || res.ToolCalls[0].Name != tc.tool || res.ToolCalls[0].Arguments["action"] != tc.action {
					t.Errorf("期望首轮调用 %s/%s", tc.tool, tc.action)
				}
			} else if len(res.ToolCalls) != 0 || strings.TrimSpace(res.Text) == "" || (tc.correction != "" && !strings.Contains(res.Text, "西楼")) {
				t.Error("未直接回答或未采用更正")
			}
		})
	}
}
