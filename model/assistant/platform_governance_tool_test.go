// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func governanceToolEvent(platform string) MessageEvent {
	return MessageEvent{Kind: EventKindGroup, UserID: "owner", GroupID: "123", SelfID: "10000", Platform: platform}
}

func governanceToolFor(t *testing.T, platform, selfRole string) (*dianaPlatformTool, *Runtime, *moderationTestChannel) {
	t.Helper()
	channel := newModerationTestChannel(selfRole)
	tool, runtime, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: platform}, channel, governanceToolEvent(platform))
	return tool, runtime, channel
}

func TestPlatformToolGovernanceMapsToOneBotActions(t *testing.T) {
	tool, _, channel := governanceToolFor(t, PlatformOneBotV11, "owner")
	tool.event.Quoted = &QuotedMessage{MessageID: "m-9", UserID: "555"}
	steps := []map[string]any{
		{"operation": "announce", "content": "今晚八点开会"},
		{"operation": "announce_delete", "notice_id": "n-1"},
		{"operation": "essence_set"},
		{"operation": "essence_unset", "message_id": "m-8"},
		{"operation": "set_card", "user_id": "555", "card": "新名片"},
		{"operation": "set_title", "user_id": "555", "title": "头衔"},
		{"operation": "mute_all"},
		{"operation": "unmute_all"},
	}
	for _, input := range steps {
		if _, err := tool.Run(context.Background(), input); err != nil {
			t.Fatalf("%v error = %v", input["operation"], err)
		}
	}
	calls := channel.callsSnapshot()
	want := map[string]func(map[string]any) bool{
		"_send_group_notice": func(p map[string]any) bool { return p["content"] == "今晚八点开会" },
		"_del_group_notice":  func(p map[string]any) bool { return p["notice_id"] == "n-1" },
		"set_essence_msg":    func(p map[string]any) bool { return fmt.Sprint(p["message_id"]) == "m-9" },
		"delete_essence_msg": func(p map[string]any) bool { return fmt.Sprint(p["message_id"]) == "m-8" },
		"set_group_card":     func(p map[string]any) bool { return p["card"] == "新名片" },
		"set_group_special_title": func(p map[string]any) bool {
			return p["special_title"] == "头衔" && p["duration"] == -1
		},
	}
	for action, check := range want {
		got := recordedCallsByAction(calls, action)
		if len(got) != 1 || !check(got[0].params) {
			t.Fatalf("%s calls = %#v", action, got)
		}
	}
	whole := recordedCallsByAction(calls, "set_group_whole_ban")
	if len(whole) != 2 || whole[0].params["enable"] != true || whole[1].params["enable"] != false {
		t.Fatalf("set_group_whole_ban calls = %#v", whole)
	}
}

// QQ 的专属头衔只有群主能发，管理员身份要在门口拒掉，不去碰接口。
func TestPlatformToolSetTitleNeedsGroupOwnerOnQQ(t *testing.T) {
	tool, _, channel := governanceToolFor(t, PlatformOneBotV11, "admin")
	_, err := tool.Run(context.Background(), map[string]any{"operation": "set_title", "user_id": "555", "title": "x"})
	if err == nil || !strings.Contains(err.Error(), "只有群主") {
		t.Fatalf("set_title as admin error = %v", err)
	}
	if got := recordedCallsByAction(channel.callsSnapshot(), "set_group_special_title"); len(got) != 0 {
		t.Fatalf("must not call set_group_special_title: %#v", got)
	}
}

func TestPlatformToolGovernanceOnTelegram(t *testing.T) {
	tool, _, channel := governanceToolFor(t, PlatformTelegram, "administrator")
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "announce", "content": "x"}); err == nil || !strings.Contains(err.Error(), "暂不支持") {
		t.Fatalf("telegram announce error = %v", err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "set_card", "user_id": "555", "card": "x"}); err == nil || !strings.Contains(err.Error(), "暂不支持") {
		t.Fatalf("telegram set_card error = %v", err)
	}
	for _, input := range []map[string]any{
		{"operation": "essence_set", "message_id": "77"},
		{"operation": "mute_all"},
		{"operation": "unmute_all"},
	} {
		if _, err := tool.Run(context.Background(), input); err != nil {
			t.Fatalf("%v error = %v", input["operation"], err)
		}
	}
	calls := channel.callsSnapshot()
	if pins := recordedCallsByAction(calls, "pinChatMessage"); len(pins) != 1 {
		t.Fatalf("pinChatMessage calls = %#v", pins)
	}
	perms := recordedCallsByAction(calls, "setChatPermissions")
	if len(perms) != 2 {
		t.Fatalf("setChatPermissions calls = %#v", perms)
	}
	muted, _ := perms[0].params["permissions"].(map[string]any)
	restored, _ := perms[1].params["permissions"].(map[string]any)
	if muted["can_send_messages"] != false || restored["can_send_messages"] != true {
		t.Fatalf("permissions = %#v / %#v", muted, restored)
	}
	// 解除全员禁言恢复的是群默认权限，不能顺手把改群资料的权力发给所有人。
	if restored["can_change_info"] != false || restored["can_pin_messages"] != false {
		t.Fatalf("unmute_all granted admin-like permissions: %#v", restored)
	}
}

func TestPlatformToolReadsCurrentTelegramPinnedMessage(t *testing.T) {
	tool, _, channel := governanceToolFor(t, PlatformTelegram, "member")
	channel.apiResponses["getChat"] = map[string]any{
		"id": int64(-100123),
		"pinned_message": map[string]any{
			"message_id": int64(77), "message_thread_id": int64(9), "date": int64(1_800_000_000),
			"text": "今晚八点开会", "from": map[string]any{"id": int64(555), "first_name": "Alice"},
		},
	}
	out, err := tool.Run(context.Background(), map[string]any{"operation": platformOpAnnounceList})
	if err != nil {
		t.Fatalf("announce_list error = %v", err)
	}
	var result struct {
		Data    *telegramPinnedMessageView `json:"data"`
		Message string                     `json:"message"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Data == nil || result.Data.MessageID != "77" || result.Data.MessageThreadID != "9" || result.Data.Text != "今晚八点开会" || result.Data.SenderUserID != "555" {
		t.Fatalf("result = %s", out)
	}
	if !strings.Contains(result.Message, "不提供历史") {
		t.Fatalf("missing Telegram limitation: %s", out)
	}
	if calls := recordedCallsByAction(channel.callsSnapshot(), "getChat"); len(calls) != 1 || fmt.Sprint(calls[0].params["chat_id"]) != "123" {
		t.Fatalf("getChat calls = %#v", calls)
	}
}

func TestPlatformToolReportsNoTelegramPinnedMessage(t *testing.T) {
	tool, _, channel := governanceToolFor(t, PlatformTelegram, "member")
	channel.apiResponses["getChat"] = map[string]any{"id": int64(-100123)}
	out, err := tool.Run(context.Background(), map[string]any{"operation": platformOpAnnounceList})
	if err != nil || !strings.Contains(out, "当前没有置顶消息") || !strings.Contains(out, `"data":null`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

func TestPlatformToolGovernanceRefusesNonOwnerAndNonAdminBot(t *testing.T) {
	// 普通成员：平台实时查到的是 member，哪怕事件里自称 admin 也不作数。
	channel := newRoleTestChannel(map[string]string{"10000": "admin"})
	event := governanceToolEvent(PlatformOneBotV11)
	event.UserID, event.SenderRole = "member", "admin"
	tool, _, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: PlatformOneBotV11}, channel, event)
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "announce", "content": "x"}); err == nil || !strings.Contains(err.Error(), "主人、群主或群管理员") {
		t.Fatalf("non-owner announce error = %v", err)
	}

	plain, _, plainChannel := governanceToolFor(t, PlatformOneBotV11, "member")
	if _, err := plain.Run(context.Background(), map[string]any{"operation": "mute_all"}); err == nil || !strings.Contains(err.Error(), "不是这个群的管理员") {
		t.Fatalf("bot-not-admin error = %v", err)
	}
	if len(recordedCallsByAction(channel.callsSnapshot(), "_send_group_notice")) != 0 || len(recordedCallsByAction(plainChannel.callsSnapshot(), "set_group_whole_ban")) != 0 {
		t.Fatal("refused operations must not reach the platform API")
	}
}

func TestPlatformToolRecallMessagesByUser(t *testing.T) {
	tool, runtime, channel := governanceToolFor(t, PlatformOneBotV11, "admin")
	for i := 1; i <= 4; i++ {
		runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "555", MessageID: fmt.Sprintf("spam-%d", i), RawMessage: "刷屏"})
	}
	runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "666", MessageID: "normal-1", RawMessage: "正常发言"})

	out, err := tool.Run(context.Background(), map[string]any{"operation": "recall_messages", "user_id": "555", "count": 3})
	if err != nil {
		t.Fatalf("recall_messages error = %v", err)
	}
	deleted := recordedCallsByAction(channel.callsSnapshot(), "delete_msg")
	if len(deleted) != 3 {
		t.Fatalf("delete_msg calls = %#v", deleted)
	}
	for i, id := range []string{"spam-4", "spam-3", "spam-2"} {
		if got := fmt.Sprint(deleted[i].params["message_id"]); got != id {
			t.Fatalf("delete #%d = %s, want %s", i, got, id)
		}
	}
	if !strings.Contains(out, "已撤回 3 条") {
		t.Fatalf("result = %s", out)
	}

	// 历史里没有的 ID 不认：模型编一个数字就可能删掉别人的正常发言。
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "recall_messages", "message_id": "made-up"}); err == nil || !strings.Contains(err.Error(), "找不到") {
		t.Fatalf("unknown message_id error = %v", err)
	}
}

// 普通群成员发错消息（如无码图或过 2 分钟时限）时，可在机器人是群管理员的前提下撤回自己的消息，
// 但绝不能借 recall_messages 撤回别人的消息；机器人自己的消息提示改用 recall。
func TestPlatformToolMemberCanRecallOwnMessagesOnly(t *testing.T) {
	channel := newRoleTestChannel(map[string]string{
		"10000":  "admin",
		"member": "member",
		"other":  "member",
	})
	event := MessageEvent{
		Kind:     EventKindGroup,
		UserID:   "member",
		GroupID:  "123",
		SelfID:   "10000",
		Platform: PlatformOneBotV11,
		Quoted:   &QuotedMessage{MessageID: "own-1", UserID: "member"},
	}
	tool, runtime, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: PlatformOneBotV11}, channel, event)
	runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "member", MessageID: "own-1", RawMessage: "发错图了"})
	runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "other", MessageID: "other-1", RawMessage: "别人的话"})
	runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "10000", MessageID: "bot-1", Outbound: true, RawMessage: "机器人的话"})

	out, err := tool.Run(context.Background(), map[string]any{"operation": "recall_messages"})
	if err != nil {
		t.Fatalf("member self recall error = %v", err)
	}
	if !strings.Contains(out, `"requester_access":"member_self"`) || !strings.Contains(out, "已撤回 1 条") {
		t.Fatalf("unexpected self recall output: %s", out)
	}
	deleted := recordedCallsByAction(channel.callsSnapshot(), "delete_msg")
	if len(deleted) != 1 || fmt.Sprint(deleted[0].params["message_id"]) != "own-1" {
		t.Fatalf("delete_msg calls = %#v", deleted)
	}

	// 普通成员试图撤回别人的消息必须被拒。
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "recall_messages", "message_id": "other-1"}); err == nil || !strings.Contains(err.Error(), "主人、群主或群管理员") {
		t.Fatalf("member recalling someone else error = %v", err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "recall_messages", "user_id": "other"}); err == nil || !strings.Contains(err.Error(), "主人、群主或群管理员") {
		t.Fatalf("member recalling someone else by user_id error = %v", err)
	}
	if len(recordedCallsByAction(channel.callsSnapshot(), "delete_msg")) != 1 {
		t.Fatal("refused recall must not call delete_msg")
	}

	// 群管或主人误用 recall_messages 撤机器人自己的消息时提示改用 recall。
	adminTool, _, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: PlatformOneBotV11}, channel, governanceToolEvent(PlatformOneBotV11))
	adminTool.runtime.remember(MessageEvent{Kind: EventKindGroup, GroupID: "123", SelfID: "10000", Platform: PlatformOneBotV11, UserID: "10000", MessageID: "bot-2", Outbound: true, RawMessage: "机器人的话"})
	if _, err := adminTool.Run(context.Background(), map[string]any{"operation": "recall_messages", "message_id": "bot-2"}); err == nil || !strings.Contains(err.Error(), `operation="recall"`) {
		t.Fatalf("bot outbound recall_messages error = %v", err)
	}
}

// 能力矩阵：每个平台的每个写操作都要表态，新增平台或操作时这里先红。
var expectedPlatformWriteOperations = map[string][]string{
	PlatformOneBotV11: {
		platformOpRecall, platformOpMute, platformOpUnmute, platformOpKick,
		platformOpAnnounce, platformOpAnnounceList, platformOpAnnounceDelete,
		platformOpEssenceSet, platformOpEssenceUnset, platformOpSetCard, platformOpSetTitle,
		platformOpMuteAll, platformOpUnmuteAll, platformOpRecallMessages,
		platformOpSetGroupName, platformOpSetAdmin, platformOpUnsetAdmin,
		platformOpLeaveGroup, platformOpFriendList,
	},
	// 没有群公告、没有群名片、没有好友列表；精华对应置顶，头衔对应管理员自定义头衔。
	PlatformTelegram: {
		platformOpRecall, platformOpMute, platformOpUnmute, platformOpKick,
		platformOpAnnounceList,
		platformOpEssenceSet, platformOpEssenceUnset, platformOpSetTitle,
		platformOpMuteAll, platformOpUnmuteAll, platformOpRecallMessages,
		platformOpSetGroupName, platformOpInviteLink, platformOpSetAdmin, platformOpUnsetAdmin,
		platformOpLeaveGroup,
	},
	// 频道能做的全集；QQ 群里只有 recall、mute、unmute、kick，由 qqOfficialSceneSupports 再挡一次。
	PlatformQQOfficial: {
		platformOpRecall, platformOpMute, platformOpUnmute, platformOpKick,
		platformOpEssenceSet, platformOpEssenceUnset,
		platformOpMuteAll, platformOpUnmuteAll, platformOpRecallMessages,
	},
	// 微信 iLink 只有私聊，没有群，群管写操作无从谈起。
	PlatformWeixin: nil,
	// OneBot v11 扩展复用标准 OneBot v11 写操作集。
	PlatformOneBotV11Ext: {
		platformOpRecall, platformOpMute, platformOpUnmute, platformOpKick,
		platformOpAnnounce, platformOpAnnounceList, platformOpAnnounceDelete,
		platformOpEssenceSet, platformOpEssenceUnset,
		platformOpSetCard, platformOpSetTitle,
		platformOpMuteAll, platformOpUnmuteAll, platformOpRecallMessages,
		platformOpSetGroupName, platformOpSetAdmin, platformOpUnsetAdmin,
		platformOpLeaveGroup, platformOpFriendList,
	},
	// iMessage 本身没有群管理（踢人、禁言、公告、置顶都没有），BlueBubbles 也没有对应接口。
	PlatformIMessage: nil,
	// 内置机器人不接平台，本地群是 Diana 自己的会话，没有平台群管。
	PlatformLocal: nil,
}

func TestPlatformWriteOperationMatrix(t *testing.T) {
	all := append([]string{platformOpRecall, platformOpAnnounceList, platformOpFriendList}, platformModerationOperations...)
	for _, def := range SupportedPlatforms() {
		declared, ok := expectedPlatformWriteOperations[def.ID]
		if !ok {
			t.Errorf("平台 %q 没有在群管能力表里表态", def.ID)
			continue
		}
		want := map[string]bool{}
		for _, op := range declared {
			want[op] = true
		}
		for _, op := range all {
			if got := platformSupportsOperation(def.ID, op); got != want[op] {
				t.Errorf("%s %s：实现 = %v，能力表 = %v", def.ID, op, got, want[op])
			}
		}
	}
}

// writableGroupConfigStore 让全员禁言快照能落进群配置，验证重启后照样还原。
type writableGroupConfigStore struct {
	mu      sync.Mutex
	configs map[string]GroupConfig
}

func (s *writableGroupConfigStore) ConfigForGroup(_, groupID string) (GroupConfig, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.configs[groupID]
	return cfg, ok
}

func (s *writableGroupConfigStore) SaveGroupConfig(cfg GroupConfig, _ BotConfig) (GroupConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configs[cfg.GroupID] = cfg
	return cfg, nil
}

// Telegram 解除全员禁言按禁言前的快照还原，群里原本关掉的链接、投票不会被放开；
// 快照写进群配置，换一个运行时（重启）也能还原。
func TestTelegramUnmuteAllRestoresSnapshot(t *testing.T) {
	original := map[string]any{"can_send_messages": true, "can_send_polls": false, "can_add_web_page_previews": false, "can_invite_users": false}
	store := &writableGroupConfigStore{configs: map[string]GroupConfig{"123": {GroupID: "123", Enabled: true, EnabledSet: true}}}

	tool, runtime, channel := governanceToolFor(t, PlatformTelegram, "administrator")
	runtime.SetGroupConfigStore(store)
	channel.apiResponses["getChat"] = map[string]any{"id": int64(123), "permissions": original}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "mute_all"}); err != nil {
		t.Fatalf("mute_all error = %v", err)
	}
	// 再按一次 mute_all 读到的是禁言后的权限，不能覆盖掉原来的快照。
	channel.apiResponses["getChat"] = map[string]any{"id": int64(123), "permissions": telegramMutedPermissions()}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "mute_all"}); err != nil {
		t.Fatalf("second mute_all error = %v", err)
	}
	if saved, _ := store.ConfigForGroup("", "123"); saved.WholeMuteRestorePermissions["can_send_polls"] != false || len(saved.WholeMuteRestorePermissions) != len(original) {
		t.Fatalf("persisted snapshot = %#v", saved.WholeMuteRestorePermissions)
	}

	// 换一个运行时模拟重启：内存快照没了，从群配置里还原。
	restarted, _, restartedChannel := governanceToolFor(t, PlatformTelegram, "administrator")
	restarted.runtime.SetGroupConfigStore(store)
	out, err := restarted.Run(context.Background(), map[string]any{"operation": "unmute_all"})
	if err != nil {
		t.Fatalf("unmute_all error = %v", err)
	}
	perms := recordedCallsByAction(restartedChannel.callsSnapshot(), "setChatPermissions")
	if len(perms) != 1 {
		t.Fatalf("setChatPermissions calls = %#v", perms)
	}
	restored, _ := perms[0].params["permissions"].(map[string]any)
	for key, want := range original {
		if restored[key] != want {
			t.Fatalf("restored %s = %v, want %v (all: %#v)", key, restored[key], want, restored)
		}
	}
	if strings.Contains(out, "默认成员权限") {
		t.Fatalf("snapshot restore reported default fallback: %s", out)
	}
	if saved, _ := store.ConfigForGroup("", "123"); len(saved.WholeMuteRestorePermissions) != 0 {
		t.Fatalf("snapshot not cleared after restore: %#v", saved.WholeMuteRestorePermissions)
	}

	// 没有快照时退回默认，并在结果里说明。
	again, err := restarted.Run(context.Background(), map[string]any{"operation": "unmute_all"})
	if err != nil || !strings.Contains(again, "默认成员权限") {
		t.Fatalf("fallback unmute_all = %s, %v", again, err)
	}
}

// 生产里主人在私聊说「去某群发个公告」，announce 被「只能在群里执行」挡掉，模型只好改发普通消息。
// 主人带 group_id 时应当像在那个群里一样执行，非主人私聊照旧拒绝。
func TestPlatformToolOwnerRunsGroupOpsFromPrivateChat(t *testing.T) {
	channel := newModerationTestChannel("admin")
	event := MessageEvent{Kind: EventKindPrivate, UserID: "owner", SelfID: "10000", Platform: PlatformOneBotV11}
	tool, _, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: PlatformOneBotV11}, channel, event)
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "announce", "group_id": "100200301", "content": "今晚八点开会"}); err != nil {
		t.Fatalf("owner private announce error = %v", err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "mute", "group_id": "100200301", "user_id": "100200555", "duration": 60}); err != nil {
		t.Fatalf("owner private mute error = %v", err)
	}
	calls := channel.callsSnapshot()
	notices := recordedCallsByAction(calls, "_send_group_notice")
	if len(notices) != 1 || fmt.Sprint(notices[0].params["group_id"]) != "100200301" {
		t.Fatalf("notice calls = %#v", notices)
	}
	if bans := recordedCallsByAction(calls, "set_group_ban"); len(bans) != 1 || fmt.Sprint(bans[0].params["group_id"]) != "100200301" {
		t.Fatalf("ban calls = %#v", bans)
	}
	if tool.event.Kind != EventKindPrivate {
		t.Fatal("scoping must not leak into the shared tool instance")
	}

	strangerChannel := newModerationTestChannel("admin")
	stranger := MessageEvent{Kind: EventKindPrivate, UserID: "100200999", SelfID: "10000", Platform: PlatformOneBotV11}
	other, _, _ := platformToolFor(t, BotConfig{OwnerID: "owner", BotAccount: "10000", Platform: PlatformOneBotV11}, strangerChannel, stranger)
	if _, err := other.Run(context.Background(), map[string]any{"operation": "announce", "group_id": "100200301", "content": "x"}); err == nil || !strings.Contains(err.Error(), "只能在群里执行") {
		t.Fatalf("non-owner private announce error = %v", err)
	}
	if len(recordedCallsByAction(strangerChannel.callsSnapshot(), "_send_group_notice")) != 0 {
		t.Fatal("non-owner private announce must not reach the platform API")
	}
}
