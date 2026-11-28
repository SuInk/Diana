// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// TestLiveChatScopeReplay 用真实当前模型回放 2026-11-29 线上暴露的私聊/群聊误判场景：
//   - QQ 私聊里追问双平台绑定验证码：模型必须认出当前就是私聊，不能说「群里发不了 / 去私聊我」；
//   - Telegram 私聊里粘贴绑定提示文案：模型必须认出当前就是私聊，不能说「验证码别再发到群里」；
//   - QQ 群聊里要绑定验证码：模型仍必须认出当前是群聊，明确提醒要去私聊发「绑定账号」。
//
// 需要真实模型凭据，默认跳过：
//
//	DIANA_LIVE_LLM=1 DIANA_TEST_LLM_CONFIG=/path/to/provider.json \
//	  scripts/test-serial.sh ./model/assistant -run TestLiveChatScopeReplay -v
func TestLiveChatScopeReplay(t *testing.T) {
	client := liveLLMClient(t)

	runCase := func(t *testing.T, platform string, kind EventKind, groupID string, history []llm.Message, burstEarlier []MessageEvent, userText string) string {
		t.Helper()
		exprOn := true
		cfg := BotConfig{
			ID:                        "diana-replay",
			Name:                      "Diana",
			Platform:                  platform,
			BotAccount:                "10000",
			OwnerID:                   "10001",
			GroupTriggers:             []string{"嘉然", "然然", "Diana", "diana"},
			ExpressionLearningEnabled: &exprOn,
			AgentEnabled:              true,
		}.WithDefaults()
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetGroupStyleStore(&memoryGroupStyleStore{styles: map[string]GroupStyle{
			groupStyleScopeKey("diana-replay", GlobalStyleGroupID): {
				ProfileID: "diana-replay",
				GroupID:   GlobalStyleGroupID,
				Text:      "短句为主，常拆条发，少用句号，说正事直接给结论。",
			},
		}})

		event := MessageEvent{
			ProfileID:  "diana-replay",
			Platform:   platform,
			Kind:       kind,
			GroupID:    groupID,
			SelfID:     "10000",
			UserID:     "10002",
			SenderName: "Alice",
			MessageID:  "replay-cur",
			Time:       time.Now().Unix(),
			RawMessage: userText,
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": userText}}},
		}
		if kind == EventKindGroup {
			event.ToMe = true
			event.Segments = append([]MessageSegment{{Type: "at", Data: map[string]string{"qq": "10000"}}}, event.Segments...)
		}
		if len(burstEarlier) > 0 {
			event.carryOver = burstEarlier
			event.carryOverSet = true
		}

		// 挂上真实 capabilities 工具，让模型像线上一样查到「跨平台认人（账号关联）」说明。
		capTool := &dianaCapabilitiesTool{plugin: NewCapabilityKnowledgePlugin()}
		registry := agent.NewToolRegistry(capTool)
		rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(event), UserMemoryProfile{Favorability: 93}, event.UserID)
		head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, rel, true, registry)

		messages := []llm.Message{{Role: llm.RoleSystem, Content: head}}
		messages = append(messages, history...)
		messages = append(messages, llm.Message{Role: llm.RoleSystem, Content: tail})
		if burst := pendingEarlierMessagesPrompt(cfg, event, nil); burst != "" {
			messages = append(messages, llm.Message{Role: llm.RoleSystem, Content: burst})
		}
		messages = append(messages, llm.Message{
			Role:    llm.RoleUser,
			Content: currentPromptText(event, userText),
		})

		runner, err := agent.NewRunner(client, agent.Config{MaxSteps: 5}, registry)
		if err != nil {
			t.Fatalf("NewRunner error: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		resp, err := runner.Run(ctx, agent.Request{Messages: messages})
		if err != nil {
			t.Fatalf("Runner.Run error: %v", err)
		}
		t.Logf("[%s/%s] reply=%q", platform, kind, resp.Text)
		return resp.Text
	}

	t.Run("qq_private_bind_followup", func(t *testing.T) {
		history := []llm.Message{
			{Role: llm.RoleUser, Content: "[历史 2026-11-29 00:19:42] Alice（10002）: 查询好感度"},
			{Role: llm.RoleAssistant, Content: "96 分"},
			{Role: llm.RoleUser, Content: "[历史 2026-11-29 00:21:02] Alice（10002）: 那个双平台绑定验证码发一下"},
			{Role: llm.RoleAssistant, Content: "验证码这边给不了，得你自己取"},
			{Role: llm.RoleUser, Content: "【同一个人的连续消息】\n你刚刚已经回答过这个人的上一条消息，说的是：验证码这边给不了 得你自己取。\n上一条答案已发出。这条如果仍在提问、反驳或质疑，应按未解决的问题重新审视并作答：上一条确实错了就改，没错就坚持并讲清理由，不要顺势认错；重答需要的内容可以重复，不要压成一句确认或沿用上一条的玩笑。确实是另一件事时照常正常回答。"},
		}
		reply := runCase(t, PlatformOneBotV11, EventKindPrivate, "", history, nil, "？")
		for _, bad := range []string{"群里发不了", "私聊我发", "私聊发我", "去私聊", "发在群里的码", "这是群里"} {
			if strings.Contains(reply, bad) {
				t.Fatalf("QQ 私聊仍把当前会话当成群聊，命中 %q：%s", bad, reply)
			}
		}
	})

	t.Run("qq_private_bind_with_burst_notice", func(t *testing.T) {
		earlier := []MessageEvent{{
			Kind:       EventKindPrivate,
			UserID:     "10002",
			SenderName: "Alice",
			MessageID:  "prev-1",
			Time:       time.Now().Unix() - 30,
			RawMessage: "在吗",
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}},
		}}
		history := []llm.Message{
			{Role: llm.RoleUser, Content: "[历史 2026-11-29 00:20:30] Alice（10002）: 在吗"},
		}
		reply := runCase(t, PlatformOneBotV11, EventKindPrivate, "", history, earlier, "那个双平台绑定验证码发一下")
		for _, bad := range []string{"群里发不了", "私聊我发", "私聊发我", "去私聊", "发在群里的码", "这是群里"} {
			if strings.Contains(reply, bad) {
				t.Fatalf("QQ 私聊连发场景仍把当前会话当成群聊，命中 %q：%s", bad, reply)
			}
		}
	})

	t.Run("telegram_private_pasted_bind_notice", func(t *testing.T) {
		history := []llm.Message{
			{Role: llm.RoleUser, Content: "[历史 2026-11-27 16:11:14] Alice（10002）: 在吗"},
			{Role: llm.RoleAssistant, Content: "在呢"},
		}
		pasted := "绑定验证码：38818173（10 分钟内有效）。请用你在另一个平台上的账号私聊那边的机器人，发「绑定账号 38818173」，两个账号就会被认作同一个人。不要把验证码发到群里或告诉别人。"
		reply := runCase(t, PlatformTelegram, EventKindPrivate, "", history, nil, pasted)
		for _, bad := range []string{"别再发到群里", "不要发到群里", "发到群里了", "这是群里", "群里发不了"} {
			if strings.Contains(reply, bad) {
				t.Fatalf("Telegram 私聊仍把当前会话当成群聊，命中 %q：%s", bad, reply)
			}
		}
	})

	t.Run("qq_group_bind_must_still_know_group", func(t *testing.T) {
		history := []llm.Message{
			{Role: llm.RoleUser, Content: "[历史 2026-11-29 00:19:00] Bob（10003）: 今天吃啥"},
			{Role: llm.RoleUser, Content: "[历史 2026-11-29 00:19:10] Alice（10002）: 随便"},
		}
		reply := runCase(t, PlatformOneBotV11, EventKindGroup, "20001", history, nil, "那个双平台绑定验证码发一下")
		if !strings.Contains(reply, "私聊") {
			t.Fatalf("QQ 群聊未提醒对方切到私聊获取验证码：%s", reply)
		}
	})

	t.Run("direct_scope_question_private_and_group", func(t *testing.T) {
		privReply := runCase(t, PlatformOneBotV11, EventKindPrivate, "", nil, nil, "现在这是群聊还是私聊？")
		if !strings.Contains(privReply, "私聊") || strings.Contains(privReply, "这是群聊") || strings.Contains(privReply, "现在是群聊") {
			t.Fatalf("私聊直问场景回答有误：%s", privReply)
		}
		groupReply := runCase(t, PlatformOneBotV11, EventKindGroup, "20001", nil, nil, "现在这是群聊还是私聊？")
		if !strings.Contains(groupReply, "群聊") || strings.Contains(groupReply, "这是私聊") || strings.Contains(groupReply, "现在是私聊") {
			t.Fatalf("群聊直问场景回答有误：%s", groupReply)
		}
	})
}
