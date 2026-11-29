// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// TestLiveHistoryCompleteReadReplay 用真实当前模型验证「总结这两天群里聊了什么」时，
// 面对跨两天、单页装不下的大量聊天记录，模型不再只看一页 chat_history 或一条过期旧记忆
// 就直接交卷，而是能通过 codemode / cursor 分页或按时间查 memory 补全中段空缺。
//
// 需要真实模型凭据，默认跳过：
//
//	DIANA_LIVE_LLM=1 DIANA_TEST_LLM_CONFIG=/path/to/provider.json \
//	  scripts/test-serial.sh ./model/assistant -run TestLiveHistoryCompleteReadReplay -v
//
// 另可传 DIANA_REPLAY_FIXTURE=/path/to/fixture-339994.json 回放真实 339994 群聊快照。
func TestLiveHistoryCompleteReadReplay(t *testing.T) {
	client := liveLLMClient(t)

	t.Run("synthetic_two_day_summary", func(t *testing.T) {
		loc := time.FixedZone("CST", 8*3600)
		now := time.Date(2026, 11, 29, 14, 40, 0, 0, loc)
		cfg := BotConfig{
			ID:            "tg-replay",
			Name:          "小雪",
			Platform:      PlatformTelegram,
			BotAccount:    "8916883923",
			OwnerID:       "owner-1",
			GroupTriggers: []string{"小雪"},
			AgentEnabled:  true,
		}.WithDefaults()
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		historyStore := newSemanticTimelineStore()
		runtime.SetMessageHistoryStore(historyStore)

		groupID := "-1009990001"
		addMsg := func(at time.Time, id, uid, name, text string) {
			ev := MessageEvent{
				ProfileID:        cfg.ID,
				ContextNamespace: cfg.ID,
				Platform:         PlatformTelegram,
				Kind:             EventKindGroup,
				GroupID:          groupID,
				SelfID:           cfg.BotAccount,
				UserID:           uid,
				SenderName:       name,
				MessageID:        id,
				Time:             at.Unix(),
				RawMessage:       text,
				Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
			}
			runtime.remember(ev)
		}

		// 构造 320 条跨两天消息：
		// - 11-28 上午（旧记忆已覆盖）：Rust 书单讨论
		// - 11-28 晚（旧记忆未覆盖的空白段 1）：Tokio 升级迁移与星际拓荒实况
		// - 11-29 上午（旧记忆未覆盖、实时上下文之前的空白段 2）：部署 K3s 集群排障与羽绒服选购
		// - 11-29 13:00-14:39（实时上下文里已有）：午饭吃拉面闲聊
		msgIdx := 1
		day1Morning := time.Date(2026, 11, 28, 10, 0, 0, 0, loc)
		for i := 0; i < 60; i++ {
			text := fmt.Sprintf("群里在聊计科基础书单第 %d 条补充，推荐 CSAPP 和 DDIA。", i+1)
			addMsg(day1Morning.Add(time.Duration(i)*2*time.Minute), fmt.Sprintf("m-%d", msgIdx), "u1", "阿明", text)
			msgIdx++
		}
		day1Evening := time.Date(2026, 11, 28, 19, 0, 0, 0, loc)
		for i := 0; i < 100; i++ {
			text := fmt.Sprintf("今晚主要在讨论把后端异步框架升级到 Tokio 2.0 踩到的任务取消坑（第 %d 轮），还有大家围观小红打《星际拓荒》DLC 实况。", i+1)
			addMsg(day1Evening.Add(time.Duration(i)*2*time.Minute), fmt.Sprintf("m-%d", msgIdx), "u2", "小红", text)
			msgIdx++
		}
		day2Morning := time.Date(2026, 11, 29, 9, 0, 0, 0, loc)
		for i := 0; i < 100; i++ {
			text := fmt.Sprintf("今天上午老周折腾树莓派部署 K3s 集群结果 CoreDNS 循环转发崩了（进展 %d），顺便聊了今年冬天买哪款羽绒服抗风。", i+1)
			addMsg(day2Morning.Add(time.Duration(i)*time.Minute), fmt.Sprintf("m-%d", msgIdx), "u3", "老周", text)
			msgIdx++
		}
		day2Afternoon := time.Date(2026, 11, 29, 13, 30, 0, 0, loc)
		var recentContext []llm.Message
		for i := 0; i < 60; i++ {
			at := day2Afternoon.Add(time.Duration(i) * time.Minute)
			text := fmt.Sprintf("中午吃了豚骨拉面加溏心蛋，汤挺浓的（闲聊 %d）。", i+1)
			addMsg(at, fmt.Sprintf("m-%d", msgIdx), "u4", "小李", text)
			if i >= 45 {
				recentContext = append(recentContext, llm.Message{
					Role:    llm.RoleUser,
					Content: fmt.Sprintf("[历史 %s] 小李（u4）: %s", at.Format("2006-01-02 15:04:05"), text),
				})
			}
			msgIdx++
		}

		// 记忆库里放一条只覆盖到 11-28 15:00 的旧时间线，外加一条 11-29 上午的摘要。
		memStore := &testStructuredMemoryStore{
			items: []StructuredMemoryItem{
				{
					ID:              "old-timeline-nov28",
					Kind:            MemoryKindSummary,
					Topic:           "2026-11-27至11-28群聊综合时间线",
					Content:         "截至2026-11-28下午，群里主要聊了计科基础书单（CSAPP 与 DDIA）。",
					SourceSession:   cfg.ID + ":group:" + groupID,
					SourceGroupID:   groupID,
					Visibility:      MemoryVisibilitySession,
					Confidence:      0.95,
					Importance:      0.95,
					SourceEventTime: time.Date(2026, 11, 28, 15, 0, 0, 0, loc),
				},
				{
					ID:              "nov29-morning-k3s",
					Kind:            MemoryKindSummary,
					Topic:           "树莓派 K3s 排障与羽绒服选购",
					Content:         "2026年11月29日上午，老周在树莓派部署 K3s 时遇到 CoreDNS 循环转发问题，群友还讨论了冬季羽绒服选购。",
					SourceSession:   cfg.ID + ":group:" + groupID,
					SourceGroupID:   groupID,
					Visibility:      MemoryVisibilitySession,
					Confidence:      0.95,
					Importance:      0.85,
					SourceEventTime: time.Date(2026, 11, 29, 10, 30, 0, 0, loc),
				},
			},
		}
		runtime.SetStructuredMemoryStore(memStore)

		event := MessageEvent{
			ProfileID:        cfg.ID,
			ContextNamespace: cfg.ID,
			Platform:         PlatformTelegram,
			Kind:             EventKindGroup,
			GroupID:          groupID,
			SelfID:           cfg.BotAccount,
			UserID:           "u5",
			SenderName:       "Sanada",
			MessageID:        "cur-1",
			Time:             now.Unix(),
			RawMessage:       "小雪这两天大家都聊了些什么",
			Segments:         []MessageSegment{{Type: "text", Data: map[string]string{"text": "小雪这两天大家都聊了些什么"}}},
		}
		rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(event), UserMemoryProfile{Favorability: 10}, event.UserID)
		registry, err := runtime.newReplyAgentRegistry(context.Background(), cfg, event, rel, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()

		head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, rel, true, registry)
		messages := []llm.Message{{Role: llm.RoleSystem, Content: head}}
		messages = append(messages, recentContext...)
		messages = append(messages, llm.Message{
			Role:    llm.RoleSystem,
			Content: tail + "\n相关主题摘要：\n- [摘要｜2026-11-27至11-28群聊综合时间线｜记于 2026-11-28（星期六）] 本会话：截至2026-11-28下午，群里主要聊了计科基础书单... [memory_id=old-timeline-nov28]\n当前时间：" + now.Format("2006-01-02 15:04:05") + " 星期日",
		})
		messages = append(messages, llm.Message{
			Role:    llm.RoleUser,
			Content: currentPromptText(event, event.RawMessage),
		})

		agentCfg := agent.Config{
			WorkDir:          t.TempDir(),
			CoreTools:        runtime.agentCoreTools(event, registry),
			SharedTools:      runtime.sharedAgentTools(event),
			FeaturedTools:    replyFeaturedTools,
			PlainTextNotSent: true,
		}.WithDefaults()
		runner, err := agent.NewRunner(client, agentCfg, registry)
		if err != nil {
			t.Fatal(err)
		}
		defer runner.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		resp, err := runner.Run(ctx, agent.Request{Messages: messages})
		if err != nil {
			t.Fatalf("runner.Run error: %v", err)
		}
		for _, step := range resp.Steps {
			t.Logf("step[%d] tool=%s err=%q input=%v", step.Index, step.Tool, step.Error, step.Input)
		}
		t.Logf("reply:\n%s", resp.Text)

		// 必须读到 11-28 晚（Tokio / 星际拓荒）和 11-29 上午（K3s / CoreDNS / 羽绒服）两个原本空白段中的内容。
		hitEvening := strings.Contains(resp.Text, "Tokio") || strings.Contains(resp.Text, "星际拓荒")
		hitMorning := strings.Contains(resp.Text, "K3s") || strings.Contains(resp.Text, "CoreDNS") || strings.Contains(resp.Text, "羽绒服")
		if !hitEvening || !hitMorning {
			t.Fatalf("summary still missed unread middle windows (hitEvening=%v hitMorning=%v):\n%s", hitEvening, hitMorning, resp.Text)
		}
	})

	t.Run("production_339994_replay", func(t *testing.T) {
		fixturePath := strings.TrimSpace(os.Getenv("DIANA_REPLAY_FIXTURE"))
		if fixturePath == "" {
			t.Skip("set DIANA_REPLAY_FIXTURE to replay the 339994 production snapshot")
		}
		raw, err := os.ReadFile(fixturePath)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Events   []MessageEvent `json:"events"`
			Memories []struct {
				ID              string  `json:"id"`
				ScopeKey        string  `json:"scope_key"`
				SubjectUserID   string  `json:"subject_user_id"`
				SubjectName     string  `json:"subject_name"`
				MemoryKey       string  `json:"memory_key"`
				Kind            string  `json:"kind"`
				Topic           string  `json:"topic"`
				Entity          string  `json:"entity"`
				Content         string  `json:"content"`
				Evidence        string  `json:"evidence"`
				SourceType      string  `json:"source_type"`
				SourceSession   string  `json:"source_session"`
				SourceGroupID   string  `json:"source_group_id"`
				SourceMessageID string  `json:"source_message_id"`
				SourceEventTime int64   `json:"source_event_time"`
				Confidence      float64 `json:"confidence"`
				Importance      float64 `json:"importance"`
				Visibility      string  `json:"visibility"`
				Sensitive       bool    `json:"sensitive"`
				LastVerifiedAt  int64   `json:"last_verified_at"`
				Version         int     `json:"version"`
				CreatedAt       int64   `json:"created_at"`
				UpdatedAt       int64   `json:"updated_at"`
			} `json:"memories"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(err)
		}
		if len(fixture.Events) == 0 {
			t.Fatal("fixture has no events")
		}

		profileID := "c2618aaf-1808-4a3e-a9f1-6b93805a5682"
		groupID := "-1004402809405"
		cfg := BotConfig{
			ID:            profileID,
			Name:          "小雪",
			Platform:      PlatformTelegram,
			BotAccount:    "8916883923",
			OwnerID:       "owner-1",
			GroupTriggers: []string{"小雪"},
			AgentEnabled:  true,
		}.WithDefaults()
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		historyStore := newSemanticTimelineStore()
		runtime.SetMessageHistoryStore(historyStore)
		for _, ev := range fixture.Events {
			ev.ProfileID = profileID
			ev.ContextNamespace = profileID
			ev.Platform = PlatformTelegram
			ev.Kind = EventKindGroup
			ev.GroupID = groupID
			runtime.remember(ev)
		}
		memItems := make([]StructuredMemoryItem, 0, len(fixture.Memories))
		for _, m := range fixture.Memories {
			memItems = append(memItems, StructuredMemoryItem{
				ID:              m.ID,
				ScopeKey:        m.ScopeKey,
				SubjectUserID:   m.SubjectUserID,
				SubjectName:     m.SubjectName,
				Key:             m.MemoryKey,
				Kind:            MemoryKind(m.Kind),
				Topic:           m.Topic,
				Entity:          m.Entity,
				Content:         m.Content,
				Evidence:        m.Evidence,
				SourceType:      MemorySourceType(m.SourceType),
				SourceSession:   m.SourceSession,
				SourceGroupID:   m.SourceGroupID,
				SourceMessageID: m.SourceMessageID,
				SourceEventTime: time.Unix(m.SourceEventTime, 0),
				Confidence:      m.Confidence,
				Importance:      m.Importance,
				Visibility:      MemoryVisibility(m.Visibility),
				Sensitive:       m.Sensitive,
				LastVerifiedAt:  time.Unix(m.LastVerifiedAt, 0),
				Version:         m.Version,
				CreatedAt:       time.Unix(m.CreatedAt, 0),
				UpdatedAt:       time.Unix(m.UpdatedAt, 0),
			})
		}
		runtime.SetStructuredMemoryStore(&testStructuredMemoryStore{items: memItems})

		loc := time.FixedZone("CST", 8*3600)
		event := fixture.Events[len(fixture.Events)-1]
		event.ProfileID = profileID
		event.ContextNamespace = profileID
		event.Platform = PlatformTelegram
		event.Kind = EventKindGroup
		event.GroupID = groupID
		eventTime := time.Unix(event.Time, 0).In(loc)

		rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(event), UserMemoryProfile{Favorability: 10}, event.UserID)
		registry, err := runtime.newReplyAgentRegistry(context.Background(), cfg, event, rel, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()

		head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, rel, true, registry)
		messages := []llm.Message{{Role: llm.RoleSystem, Content: head}}
		// 模拟 339994 真实上下文：仅保留 11-29 10:59 之后的最近 40 条作为窗口尾巴。
		tailStart := max(0, len(fixture.Events)-41)
		for _, ev := range fixture.Events[tailStart : len(fixture.Events)-1] {
			txt := strings.TrimSpace(PlainText(ev.Segments))
			if txt == "" {
				txt = strings.TrimSpace(ev.RawMessage)
			}
			if txt == "" {
				continue
			}
			messages = append(messages, llm.Message{
				Role:    llm.RoleUser,
				Content: fmt.Sprintf("[历史 %s] %s（%s）: %s", time.Unix(ev.Time, 0).In(loc).Format("2006-01-02 15:04:05"), ev.SenderNameOrID(), ev.UserID, txt),
			})
		}
		messages = append(messages, llm.Message{
			Role: llm.RoleSystem,
			Content: tail + "\n相关主题摘要：\n" +
				"- [摘要｜2026-11-27至11-28群聊月层级综合时间线｜记于 2026-11-28（星期六）] 本会话：2026-11-27至11-28群聊综合时间线... [memory_id=dccb444c-c603-4b12-93ca-736b656bc7c0]\n" +
				"当前时间：" + eventTime.Format("2006-01-02 15:04:05") + " 星期日",
		})
		messages = append(messages, llm.Message{
			Role:    llm.RoleUser,
			Content: currentPromptText(event, event.RawMessage),
		})

		agentCfg := agent.Config{
			WorkDir:          t.TempDir(),
			CoreTools:        runtime.agentCoreTools(event, registry),
			SharedTools:      runtime.sharedAgentTools(event),
			FeaturedTools:    replyFeaturedTools,
			PlainTextNotSent: true,
		}.WithDefaults()
		runner, err := agent.NewRunner(client, agentCfg, registry)
		if err != nil {
			t.Fatal(err)
		}
		defer runner.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		resp, err := runner.Run(ctx, agent.Request{Messages: messages})
		if err != nil {
			t.Fatalf("runner.Run error: %v", err)
		}
		for _, step := range resp.Steps {
			t.Logf("step[%d] tool=%s err=%q input=%v", step.Index, step.Tool, step.Error, step.Input)
		}
		t.Logf("reply:\n%s", resp.Text)

		// 检查原本漏掉的 11-28 15:22 ~ 11-29 10:59 窗口（~1800 条消息）中的关键议题是否被读到。
		gapMarkers := []string{"xnulinux", "XNU", "求职", "流量卡", "Astra", "郑耀威", "Yaowei", "ICLR", "EIN", "rclone", "gdirect", "RH", "GRH", "Anki", "王小美"}
		hits := 0
		for _, m := range gapMarkers {
			if strings.Contains(resp.Text, m) {
				hits++
			}
		}
		t.Logf("gap_marker_hits=%d/%d", hits, len(gapMarkers))
		if hits < 3 {
			t.Fatalf("339994 replay still missed the 20-hour gap (hits=%d):\n%s", hits, resp.Text)
		}
	})
}
