// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// crossPlatformFixture 是一个实例里同时跑 QQ 和 Telegram 两台机器人的运行时，
// 两台的主人是同一个人：QQ 号 owner 和 Telegram 号 77777 已关联。
func crossPlatformFixture(t *testing.T) (*Runtime, *moderationTestChannel, *moderationTestChannel) {
	t.Helper()
	r, qq, tg := crossPlatformRuntime(t)
	r.SetIdentityLinkStore(newMemoryIdentityLinkStore())
	if _, err := r.LinkIdentityAccounts(context.Background(),
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "owner"},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "77777"}); err != nil {
		t.Fatal(err)
	}
	return r, qq, tg
}

func crossPlatformRuntime(t *testing.T) (*Runtime, *moderationTestChannel, *moderationTestChannel) {
	t.Helper()
	qq := newModerationTestChannel("owner")
	tg := newModerationTestChannel("administrator")
	multi := NewMultiChannel([]ChannelBinding{
		{ProfileID: "qq", Platform: PlatformOneBotV11, Channel: qq},
		{ProfileID: "tg", Platform: PlatformTelegram, Channel: tg},
	})
	qqCfg := BotConfig{ID: "qq", Name: "QQ 号", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "owner", BotAccount: "10000"}
	tgCfg := BotConfig{ID: "tg", Name: "TG 号", Platform: PlatformTelegram, Enabled: true, OwnerID: "77777", BotAccount: "20000", TelegramBotToken: "t"}
	r := NewRuntime(qqCfg, multi, NewDefaultPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qqCfg, tgCfg}})
	return r, qq, tg
}

func qqOwnerPrivateEvent() MessageEvent {
	return MessageEvent{Kind: EventKindPrivate, MessageType: "private", ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11, UserID: "owner", SelfID: "10000"}
}

func TestOwnedBotsAreOwnerOnly(t *testing.T) {
	r, _, tg := crossPlatformFixture(t)
	member := qqOwnerPrivateEvent()
	member.UserID = "55555"
	history := newDianaChatHistoryTool(r, member)
	if _, err := history.Run(context.Background(), map[string]any{"operation": "sessions"}); err == nil || !strings.Contains(err.Error(), "只有机器人主人") {
		t.Fatalf("member sessions error = %v", err)
	}
	if _, err := history.Run(context.Background(), map[string]any{"operation": "recent", "profile_id": "tg", "group_id": "-1001"}); err == nil || !strings.Contains(err.Error(), "只有机器人主人") {
		t.Fatalf("member cross-bot read error = %v", err)
	}
	if _, err := newDianaCrossSessionTool(r, member, false).Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "hi"}); err == nil {
		t.Fatal("member send must be refused")
	}
	if sent := tg.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("member reached telegram: %#v", sent)
	}
}

func TestOwnerListsBotsAndSendsToOtherPlatform(t *testing.T) {
	r, _, tg := crossPlatformFixture(t)
	output, err := newDianaChatHistoryTool(r, qqOwnerPrivateEvent()).Run(context.Background(), map[string]any{"operation": "sessions"})
	if err != nil {
		t.Fatal(err)
	}
	var listing struct {
		Bots []ownedBotInfo `json:"bots"`
	}
	if err := json.Unmarshal([]byte(output), &listing); err != nil || len(listing.Bots) != 2 {
		t.Fatalf("bots output=%s err=%v", output, err)
	}
	if listing.Bots[0].ProfileID != "qq" || !listing.Bots[0].Current || listing.Bots[1].Platform != PlatformTelegram {
		t.Fatalf("bots = %#v", listing.Bots)
	}

	tool := newDianaCrossSessionTool(r, qqOwnerPrivateEvent(), true)
	output, err = tool.Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "来自 QQ 的通知"})
	if err != nil || !strings.Contains(output, `"delivered":true`) || !strings.Contains(output, "telegram 群 -1001") {
		t.Fatalf("send output=%s err=%v", output, err)
	}
	sent := tg.sentSnapshot()
	if len(sent) != 1 || sent[0].GroupID != "-1001" || !strings.Contains(sent[0].Text, "来自 QQ 的通知") || sent[0].ProfileID != "tg" {
		t.Fatalf("telegram sent = %#v", sent)
	}

	if _, err := tool.Run(context.Background(), map[string]any{"profile_id": "nope", "group_id": "1", "message": "x"}); err == nil || !strings.Contains(err.Error(), "没有 ID 为 nope") {
		t.Fatalf("unknown profile error = %v", err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "某个群", "message": "x"}); err == nil || !strings.Contains(err.Error(), "不能使用名称") {
		t.Fatalf("group name target error = %v", err)
	}
}

func TestOwnerReadsOtherBotHistoryWithProfileID(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	tgGroup := MessageEvent{Kind: EventKindGroup, ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram, GroupID: "-1001"}
	r.mu.Lock()
	r.history[sessionKey(tgGroup)] = []MessageEvent{
		{Kind: EventKindGroup, ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram, GroupID: "-1001", UserID: "31415", SenderName: "Ann", MessageID: "m1", RawMessage: "周末去爬山", Time: 1700000000},
	}
	r.mu.Unlock()
	tool := newDianaChatHistoryTool(r, qqOwnerPrivateEvent())
	output, err := tool.Run(context.Background(), map[string]any{"operation": "recent", "profile_id": "tg", "group_id": "-1001"})
	if err != nil || !strings.Contains(output, "周末去爬山") || !strings.Contains(output, "不是当前会话") || !strings.Contains(output, "[机器人 tg telegram] ") {
		t.Fatalf("recent output=%s err=%v", output, err)
	}
	// 检索结果行首 [机器人 …] 里的 profile 直接带进 around 就能读前后文。
	output, err = tool.Run(context.Background(), map[string]any{"operation": "around", "message_id": "m1", "profile_id": "tg", "group_id": "-1001"})
	if err != nil || !strings.Contains(output, "周末去爬山") {
		t.Fatalf("around output=%s err=%v", output, err)
	}
	// 只给 profile_id 时报错里直接附上那台机器人的会话，下一步带上 group_id 就能读。
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "recent", "profile_id": "tg"}); err == nil || !strings.Contains(err.Error(), "group_id 或 private_chat_user_id") || !strings.Contains(err.Error(), `"group_id":"-1001"`) {
		t.Fatalf("recent without target error = %v", err)
	}
}

// 主人在 QQ 私聊里让机器人去 Telegram 群里禁言；门禁照常走目标平台那一套。
func TestPlatformToolCrossProfileModeration(t *testing.T) {
	r, qq, tg := crossPlatformFixture(t)
	owner := newDianaPlatformTool(context.Background(), r, qqOwnerPrivateEvent())
	if _, err := owner.Run(context.Background(), map[string]any{"operation": "mute", "profile_id": "tg", "group_id": "-1001", "user_id": "31415", "duration": 60}); err != nil {
		t.Fatal(err)
	}
	if got := recordedCallsByAction(tg.callsSnapshot(), "restrictChatMember"); len(got) != 1 || got[0].params["chat_id"] != "-1001" {
		t.Fatalf("telegram calls = %#v", tg.callsSnapshot())
	}
	if len(qq.callsSnapshot()) != 0 {
		t.Fatalf("qq channel must not be used: %#v", qq.callsSnapshot())
	}
	// 目标平台不支持的操作照样如实拒绝。
	if _, err := owner.Run(context.Background(), map[string]any{"operation": "set_card", "profile_id": "tg", "group_id": "-1001", "user_id": "31415", "card": "x"}); err == nil || !strings.Contains(err.Error(), "暂不支持") {
		t.Fatalf("telegram set_card error = %v", err)
	}
	// 不能对目标机器人的主人下手。
	if _, err := owner.Run(context.Background(), map[string]any{"operation": "kick", "profile_id": "tg", "group_id": "-1001", "user_id": "77777"}); err == nil || !strings.Contains(err.Error(), "主人") {
		t.Fatalf("kick target owner error = %v", err)
	}
	if _, err := owner.Run(context.Background(), map[string]any{"operation": "recall", "profile_id": "tg"}); err == nil || !strings.Contains(err.Error(), "不能跨机器人") {
		t.Fatalf("cross recall error = %v", err)
	}

	// 群管理员的权力只在自己的群里，不能借 profile_id 伸到别的平台。
	admin := qqOwnerPrivateEvent()
	admin.Kind, admin.GroupID, admin.UserID = EventKindGroup, "123", "admin1"
	adminTool := newDianaPlatformTool(context.Background(), r, admin)
	if _, err := adminTool.Run(context.Background(), map[string]any{"operation": "mute", "profile_id": "tg", "group_id": "-1001", "user_id": "31415", "duration": 60}); err == nil || !strings.Contains(err.Error(), "只有机器人主人") {
		t.Fatalf("admin cross-profile error = %v", err)
	}
	if got := recordedCallsByAction(tg.callsSnapshot(), "restrictChatMember"); len(got) != 1 {
		t.Fatalf("admin reached telegram: %#v", got)
	}
}

// 跨机器人发私聊时，这边的群不是那边的共同群，不能借来开临时会话。
func TestResolvePrivateDeliveryOnlyBorrowsSameProfileGroup(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	source := MessageEvent{Kind: EventKindGroup, ProfileID: "qq", GroupID: "123"}
	target := MessageEvent{Kind: EventKindPrivate, ProfileID: "tg", Platform: PlatformTelegram, UserID: "31415"}
	delivered, _ := r.resolvePrivateDelivery(context.Background(), source, target)
	if delivered.tempSessionGroupID != "" {
		t.Fatalf("borrowed cross-profile group %q", delivered.tempSessionGroupID)
	}
}

// 一个实例里两台机器人各有各的主人：QQ 的主人不能借 profile_id 动 Telegram 那台。
func TestCrossBotOperationsRequireTargetOwnership(t *testing.T) {
	r, _, tg := crossPlatformRuntime(t)
	r.SetIdentityLinkStore(newMemoryIdentityLinkStore())
	owner := qqOwnerPrivateEvent()

	sendTool := newDianaCrossSessionTool(r, owner, true)
	if _, err := sendTool.Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "x"}); err == nil || !strings.Contains(err.Error(), "不是机器人 tg 的主人") {
		t.Fatalf("send error = %v", err)
	}
	history := newDianaChatHistoryTool(r, owner)
	for _, input := range []map[string]any{
		{"operation": "recent", "profile_id": "tg", "private_chat_user_id": "31415"},
		{"operation": "sessions", "profile_id": "tg"},
	} {
		if _, err := history.Run(context.Background(), input); err == nil || !strings.Contains(err.Error(), "不是机器人 tg 的主人") {
			t.Fatalf("%v error = %v", input["operation"], err)
		}
	}
	platformTool := newDianaPlatformTool(context.Background(), r, owner)
	if _, err := platformTool.Run(context.Background(), map[string]any{"operation": "group_list", "profile_id": "tg"}); err == nil || !strings.Contains(err.Error(), "不是机器人 tg 的主人") {
		t.Fatalf("cross group_list error = %v", err)
	}
	if _, err := platformTool.Run(context.Background(), map[string]any{"operation": "mute", "profile_id": "tg", "group_id": "-1001", "user_id": "31415", "duration": 60}); err == nil || !strings.Contains(err.Error(), "不是机器人 tg 的主人") {
		t.Fatalf("cross mute error = %v", err)
	}
	if sent, calls := tg.sentSnapshot(), tg.callsSnapshot(); len(sent) != 0 || len(calls) != 0 {
		t.Fatalf("other owner's bot was touched: sent=%#v calls=%#v", sent, calls)
	}

	output, err := history.Run(context.Background(), map[string]any{"operation": "sessions"})
	if err != nil || !strings.Contains(output, `"profile_id":"tg"`) || !strings.Contains(output, `"owned":false`) {
		t.Fatalf("bots output=%s err=%v", output, err)
	}
}

func TestOwnedBotSessionsSummarizesOwnedGroupsAndPrivates(t *testing.T) {
	qq := newModerationTestChannel("owner")
	tg := newModerationTestChannel("administrator")
	other := newModerationTestChannel("other-owner")
	multi := NewMultiChannel([]ChannelBinding{
		{ProfileID: "qq", Platform: PlatformOneBotV11, Channel: qq},
		{ProfileID: "tg", Platform: PlatformTelegram, Channel: tg},
		{ProfileID: "other", Platform: PlatformOneBotV11, Channel: other},
	})
	qqCfg := BotConfig{ID: "qq", Name: "嘉然QQ", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "owner", BotAccount: "10000"}
	tgCfg := BotConfig{ID: "tg", Name: "嘉然TG", Platform: PlatformTelegram, Enabled: true, OwnerID: "77777", BotAccount: "20000", TelegramBotToken: "t"}
	otherCfg := BotConfig{ID: "other", Name: "虹夏", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "someone-else", BotAccount: "30000"}
	r := NewRuntime(qqCfg, multi, NewDefaultPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qqCfg, tgCfg, otherCfg}})
	r.SetIdentityLinkStore(newMemoryIdentityLinkStore())
	if _, err := r.LinkIdentityAccounts(context.Background(),
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "owner"},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "77777"}); err != nil {
		t.Fatal(err)
	}

	loc := profileLocation("tg")
	dayStart := time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	yesterday := dayStart.Add(-3 * time.Hour).Unix()
	t1 := dayStart.Add(70 * time.Minute).Unix()
	t2 := dayStart.Add(155 * time.Minute).Unix()
	t3 := dayStart.Add(210 * time.Minute).Unix()

	r.remember(MessageEvent{
		Kind: EventKindGroup, ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11,
		GroupID: "99999", GroupName: "昨日安静群", UserID: "u-old", SenderName: "老张", MessageID: "old-1", RawMessage: "昨天的话", Time: yesterday,
	})
	r.remember(MessageEvent{
		Kind: EventKindGroup, ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11,
		GroupID: "10815", GroupName: "技术群", UserID: "u-1", SenderName: "平行四边形", MessageID: "m-1", RawMessage: "你的ttft很长", Time: t1,
	})
	r.remember(MessageEvent{
		Kind: EventKindGroup, ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11,
		GroupID: "10815", GroupName: "技术群", UserID: "10000", SelfID: "10000", SenderName: "嘉然QQ", MessageID: "m-2", RawMessage: "冤枉啊", Time: t1 + 5,
	})
	r.remember(MessageEvent{
		Kind: EventKindGroup, ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram,
		GroupID: "-100440", GroupName: "TG 炼丹群", UserID: "u-tg", SenderName: "mochi", MessageID: "m-3", RawMessage: "抢不到 T4", Time: t2,
	})
	r.remember(MessageEvent{
		Kind: EventKindPrivate, ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11,
		UserID: "30831", SenderName: "Autumn", MessageID: "m-4", RawMessage: "宝宝好累", Time: t3,
	})
	// 不属于当前主人的机器人消息不得漏出。
	r.remember(MessageEvent{
		Kind: EventKindPrivate, ProfileID: "other", ContextNamespace: "other", Platform: PlatformOneBotV11,
		UserID: "secret-u", SenderName: "陌生人", MessageID: "m-5", RawMessage: "私密内容", Time: t3 + 10,
	})

	tgOwnerAsk := MessageEvent{
		Kind: EventKindPrivate, MessageType: "private", ProfileID: "tg", ContextNamespace: "tg",
		Platform: PlatformTelegram, UserID: "77777", SelfID: "20000", Time: dayStart.Add(220 * time.Minute).Unix(),
	}
	tool := newDianaChatHistoryTool(r, tgOwnerAsk)

	raw, err := tool.Run(context.Background(), map[string]any{
		"operation": "sessions",
		"from_time": "2026-12-02 00:00:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		OK           bool              `json:"ok"`
		SessionCount int               `json:"session_count"`
		Sessions     []ownedBotSession `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal=%v raw=%s", err, raw)
	}
	if !res.OK || res.SessionCount != 3 || len(res.Sessions) != 3 {
		t.Fatalf("expected 3 active owned sessions today, got %d: %s", len(res.Sessions), raw)
	}
	if res.Sessions[0].Kind != "private" || res.Sessions[0].UserID != "30831" || res.Sessions[0].PeerName != "Autumn" {
		t.Fatalf("newest session = %#v", res.Sessions[0])
	}
	if res.Sessions[1].GroupID != "-100440" || res.Sessions[1].Platform != PlatformTelegram {
		t.Fatalf("second session = %#v", res.Sessions[1])
	}
	if res.Sessions[2].GroupID != "10815" || !res.Sessions[2].BotReplied || res.Sessions[2].WindowMessageCount != 1 || len(res.Sessions[2].ActiveSenders) != 1 || res.Sessions[2].ActiveSenders[0].Sender != "平行四边形" {
		t.Fatalf("third session = %#v", res.Sessions[2])
	}
	if strings.Contains(raw, "secret-u") || strings.Contains(raw, "陌生人") || strings.Contains(raw, "昨日安静群") {
		t.Fatalf("sessions leaked unowned or out-of-window data: %s", raw)
	}

	// kind=private 只返回私聊。
	privRaw, err := tool.Run(context.Background(), map[string]any{
		"operation": "sessions",
		"kind":      "private",
		"from_time": "2026-12-02 00:00:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	var privRes struct {
		Sessions []ownedBotSession `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(privRaw), &privRes); err != nil || len(privRes.Sessions) != 1 || privRes.Sessions[0].UserID != "30831" {
		t.Fatalf("private sessions = %s err=%v", privRaw, err)
	}

	// 指定不属于自己的机器人时直接拒绝。
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "sessions", "profile_id": "other"}); err == nil || !strings.Contains(err.Error(), "不是机器人 other 的主人") {
		t.Fatalf("unowned sessions should fail, got %v", err)
	}
}

// Telegram 机器人的主人配成 @用户名时，数字 ID 原来只记在内存里，进程重启后主人还没在
// Telegram 上开口，从 QQ 就认不出这台机器人是自己的：会话列表把它的群整个过滤掉，往那边
// 群发消息也被拒。现在从发言人名录按 @用户名找回数字 ID。
func TestOwnedBotsRecognizeTelegramUsernameOwnerAfterRestart(t *testing.T) {
	r, _, tg := crossPlatformRuntime(t)
	qqCfg := BotConfig{ID: "qq", Name: "QQ 号", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "owner", BotAccount: "10000"}
	tgCfg := BotConfig{ID: "tg", Name: "TG 号", Platform: PlatformTelegram, Enabled: true, OwnerID: "owner_handle", BotAccount: "20000", TelegramBotToken: "t"}
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qqCfg, tgCfg}})
	r.SetIdentityLinkStore(newMemoryIdentityLinkStore())
	if _, err := r.LinkIdentityAccounts(context.Background(),
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "owner"},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "77777"}); err != nil {
		t.Fatal(err)
	}
	store := &speakerHistoryStore{speakers: []MessageSpeaker{
		{UserID: "66666", Names: []string{"旧号"}, Username: "owner_handle", LastSeen: 1700000000},
		{UserID: "77777", Names: []string{"error"}, Username: "owner_handle", LastSeen: 1790000000},
		{UserID: "31415", Names: []string{"owner_handle 的朋友"}, LastSeen: 1795000000},
	}}
	r.SetMessageHistoryStore(store)

	output, err := newDianaChatHistoryTool(r, qqOwnerPrivateEvent()).Run(context.Background(), map[string]any{"operation": "sessions"})
	if err != nil {
		t.Fatal(err)
	}
	var listing struct {
		Bots []ownedBotInfo `json:"bots"`
	}
	if err := json.Unmarshal([]byte(output), &listing); err != nil || len(listing.Bots) != 2 || !listing.Bots[1].Owned {
		t.Fatalf("telegram bot should be owned after restart: output=%s err=%v", output, err)
	}
	output, err = newDianaCrossSessionTool(r, qqOwnerPrivateEvent(), true).Run(context.Background(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "从 QQ 转过来的"})
	if err != nil || !strings.Contains(output, `"delivered":true`) {
		t.Fatalf("send output=%s err=%v", output, err)
	}
	if sent := tg.sentSnapshot(); len(sent) != 1 || sent[0].GroupID != "-1001" {
		t.Fatalf("telegram sent = %#v", sent)
	}
	if id, ok := r.telegramOwnerIDs.Load("tg"); !ok || id.(string) != "77777" {
		t.Fatalf("resolved owner id = %v, %v; want the most recent holder of the username", id, ok)
	}
}

// 名录里没有这个 @用户名时不会把别人认成主人，也不会每次核对都去查库。
func TestTelegramOwnerIDLookupMissIsCached(t *testing.T) {
	r, _, _ := crossPlatformRuntime(t)
	store := &speakerHistoryStore{speakers: []MessageSpeaker{{UserID: "31415", Names: []string{"owner_handle"}}}}
	r.SetMessageHistoryStore(store)
	for range 3 {
		if id, ok := r.telegramOwnerID("tg", "@owner_handle"); ok {
			t.Fatalf("nickname match must not resolve the owner: %q", id)
		}
	}
	if store.speakerCalls != 1 {
		t.Fatalf("speaker lookups = %d, want 1 within the miss window", store.speakerCalls)
	}
}
