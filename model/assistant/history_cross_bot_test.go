// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// crossBotHistoryStore 是按会话记发言人的历史存储替身：名录照 SQLite 实现认
// SessionPrefix 加 ExtraSessionPrefixes，检索返回一条 Telegram 那台机器人群里的消息。
type crossBotHistoryStore struct {
	capturingHistorySearchStore
	// speakers 是「会话 → 账号|昵称」。
	speakers     map[string]string
	speakerQuery MessageSpeakerQuery
}

func (s *crossBotHistoryStore) ListMessageSpeakers(_ context.Context, query MessageSpeakerQuery) ([]MessageSpeaker, error) {
	s.speakerQuery = query
	prefixes := append([]string{query.SessionPrefix}, query.ExtraSessionPrefixes...)
	var out []MessageSpeaker
	for session, entry := range s.speakers {
		userID, name, _ := strings.Cut(entry, "|")
		if !strings.Contains(name, query.Name) {
			continue
		}
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return prefix != "" && strings.HasPrefix(session, prefix) }) {
			out = append(out, MessageSpeaker{UserID: userID, Names: []string{name}, ExactMatch: name == query.Name})
		}
	}
	return out, nil
}

func (s *crossBotHistoryStore) SearchMessageEvents(_ context.Context, query MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.calls++
	s.query = query
	event := chatHistoryTextEvent(100, "31415", "雨天", "m1", "周末去爬山")
	event.Kind, event.GroupID = EventKindGroup, "-1001"
	event.Segments = append(event.Segments, MessageSegment{Type: "image", Data: map[string]string{"url": "data:image/png;base64,Yg=="}})
	event.ProfileID, event.ContextNamespace, event.Platform = "tg", "tg", PlatformTelegram
	return []MessageEvent{event}, 1, nil
}

// crossBotHistoryRuntime 是 QQ、Telegram 两台机器人的运行时，两台都开了跨群记忆；
// linked 为真时 QQ 主人和 Telegram 主人关联成同一个人。
func crossBotHistoryRuntime(t *testing.T, linked bool) (*Runtime, *crossBotHistoryStore) {
	t.Helper()
	r, _, _ := crossPlatformRuntime(t)
	qqCfg := BotConfig{ID: "qq", Name: "QQ 号", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "owner", BotAccount: "10000", CrossGroupMemoryEnabled: boolPointer(true)}
	tgCfg := BotConfig{ID: "tg", Name: "TG 号", Platform: PlatformTelegram, Enabled: true, OwnerID: "77777", BotAccount: "20000", TelegramBotToken: "t", CrossGroupMemoryEnabled: boolPointer(true)}
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qqCfg, tgCfg}})
	r.SetIdentityLinkStore(newMemoryIdentityLinkStore())
	if linked {
		if _, err := r.LinkIdentityAccounts(context.Background(),
			IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "owner"},
			IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "77777"}); err != nil {
			t.Fatal(err)
		}
	}
	store := &crossBotHistoryStore{speakers: map[string]string{
		"tg:group:-1001":  "31415|雨天",
		"qq:group:100200": "50002|晴天",
	}}
	r.SetMessageHistoryStore(store)
	return r, store
}

func qqGroupEvent(userID string) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, MessageType: "group", ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11, GroupID: "100200", UserID: userID, SelfID: "10000", MessageID: "q1", Time: 200}
}

// 生产 2026-12-07：主人在 QQ 群里让机器人看某个 Telegram 群友最近说了什么。scope=all
// 只搜 QQ 那台机器人自己的群，按昵称找人报「没有这个发言人」，按账号查也是 0 条，
// 可主人明明有权读那台机器人的群。现在主人的跨对话检索带上他名下其他机器人
// 的群和私聊，命中的消息标出来自哪台机器人。
func TestOwnerCrossSessionSearchCoversOwnedOtherBots(t *testing.T) {
	r, store := crossBotHistoryRuntime(t, true)
	owner := qqGroupEvent("owner")
	history := newDianaChatHistoryTool(r, owner)
	output, err := history.Run(context.Background(), map[string]any{"scope": "all", "sender_name": "雨天"})
	if len(history.ToolResultParts(output)) != 0 {
		t.Fatal("检索无需带回图片")
	}
	if err != nil {
		t.Fatalf("主人要能按昵称找到 Telegram 群里的人：%v", err)
	}
	want := []string{privateHistorySessionPrefix(owner), "tg:group:", "tg:private:"}
	if !slices.Equal(store.speakerQuery.ExtraSessionPrefixes, want) || !slices.Equal(store.query.ExtraSessionPrefixes, want) {
		t.Fatalf("名录和检索都要带上 tg 的群和私聊：speakers=%+v search=%+v", store.speakerQuery.ExtraSessionPrefixes, store.query.ExtraSessionPrefixes)
	}
	if !slices.Equal(store.query.SenderUserIDs, []string{"31415"}) {
		t.Fatalf("按昵称解析出的账号不对：%+v", store.query.SenderUserIDs)
	}
	for _, fragment := range []string{"[机器人 tg telegram] ", "你名下所有机器人", "传 profile_id"} {
		if !strings.Contains(output, fragment) {
			t.Fatalf("输出缺少 %s：%s", fragment, output)
		}
	}
}

// 两台机器人各有各的主人（账号没关联）时，QQ 的主人不能借检索读 Telegram 那台的会话，
// 和读其他机器人会话（profile_id）的主人核对一致；非主人照旧只搜可见的群。
func TestCrossSessionSearchSkipsBotsOwnedBySomeoneElse(t *testing.T) {
	r, store := crossBotHistoryRuntime(t, false)
	owner := qqGroupEvent("owner")
	if _, err := newDianaChatHistoryTool(r, owner).Run(context.Background(), map[string]any{"scope": "all", "sender_name": "雨天"}); err == nil || !strings.Contains(err.Error(), "没有昵称") {
		t.Fatalf("别人名下的机器人不能搜：err=%v", err)
	}
	if !slices.Equal(store.speakerQuery.ExtraSessionPrefixes, []string{privateHistorySessionPrefix(owner)}) {
		t.Fatalf("只带本机器人的私聊：%+v", store.speakerQuery.ExtraSessionPrefixes)
	}

	r, store = crossBotHistoryRuntime(t, true)
	member := qqGroupEvent("50002")
	history := newDianaChatHistoryTool(r, member)
	if _, err := history.Run(context.Background(), map[string]any{"scope": "all", "query": "爬山"}); err != nil {
		t.Fatal(err)
	}
	if len(history.ToolResultParts("")) != 0 {
		t.Fatal("非主人不能读取其他机器人的图片")
	}
	if len(store.query.ExtraSessionPrefixes) != 0 {
		t.Fatalf("非主人不搜私聊，也不搜其他机器人：%+v", store.query.ExtraSessionPrefixes)
	}
}
