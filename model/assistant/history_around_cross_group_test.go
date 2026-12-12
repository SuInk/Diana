// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// 跨群检索命中的消息，模型调 around 时漏传 group_id：权限允许就自动去那个群读前后文。
// 这几条用主人身份，非主人的成员校验见 TestHistoryAroundCrossGroupChecksRequesterMembership。
func TestHistoryAroundFindsMessageInOtherGroupWithoutGroupID(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(newSemanticTimelineStore())
	r.remember(chatHistoryTextEvent(100, "alice", "Alice", "before", "前一句"))
	r.remember(chatHistoryTextEvent(110, "alice", "Alice", "target", "那个 dsh 远程项目有 7.6k star"))
	r.remember(chatHistoryTextEvent(120, "bob", "Bob", "after", "后一句"))
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "owner", Time: 200}

	raw, err := newDianaChatHistoryTool(r, event).Run(context.Background(), map[string]any{"operation": "around", "message_id": "target", "before": 1, "after": 1})
	if err != nil {
		t.Fatalf("漏传 group_id 时应自动定位到其他群：%v", err)
	}
	got := decodeHistoryPage(t, raw)
	lines := historyLines(got)
	if len(lines) != 3 || !strings.HasSuffix(lines[1], ": 那个 dsh 远程项目有 7.6k star") {
		t.Fatalf("messages=%q", got.Messages)
	}
	if !strings.Contains(got.Message, "group-1") || !strings.Contains(lines[1], "[群 group-1] ") {
		t.Fatalf("结果要标明来自哪个群：message=%q line=%q", got.Message, lines[1])
	}
}

// 没开跨群记忆时不越界，报错提示跨群命中要带 group_id。
func TestHistoryAroundDoesNotLeaveCurrentGroupWithoutCrossGroupMemory(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(newSemanticTimelineStore())
	r.remember(chatHistoryTextEvent(110, "alice", "Alice", "target", "别的群的消息"))
	_, err := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "owner", Time: 200}).Run(context.Background(), map[string]any{"operation": "around", "message_id": "target"})
	if err == nil || !strings.Contains(err.Error(), "找不到消息 target") || !strings.Contains(err.Error(), "group_id") {
		t.Fatalf("err=%v", err)
	}
}

// 同一编号在多个群里都有：不猜，列出候选群让模型带 group_id 重试。
func TestHistoryAroundAmbiguousMessageAcrossGroups(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(newSemanticTimelineStore())
	first := chatHistoryTextEvent(110, "alice", "Alice", "target", "一群")
	second := chatHistoryTextEvent(120, "bob", "Bob", "target", "三群")
	second.GroupID = "group-3"
	r.remember(first)
	r.remember(second)
	_, err := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "owner", Time: 200}).Run(context.Background(), map[string]any{"operation": "around", "message_id": "target"})
	if err == nil || !strings.Contains(err.Error(), "group-1") || !strings.Contains(err.Error(), "group-3") {
		t.Fatalf("err=%v", err)
	}
}

type prefixLookupHistoryStore struct {
	*semanticTimelineStore
}

func (s prefixLookupHistoryStore) FindMessageEventsBySessionPrefix(_ context.Context, prefix, messageID string, limit int) ([]SessionMessageEvent, error) {
	var out []SessionMessageEvent
	for session, events := range s.events {
		if !strings.HasPrefix(session, prefix) {
			continue
		}
		for _, event := range events {
			if event.MessageID == messageID {
				out = append(out, SessionMessageEvent{Session: session, Event: event})
				break
			}
		}
	}
	return out, nil
}

// 消息只在持久化记录里（内存历史早就滚掉了）时，也能通过存储定位到所在群。
func TestHistoryAroundLocatesOtherGroupThroughStore(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	base := newSemanticTimelineStore()
	target := chatHistoryTextEvent(110, "alice", "Alice", "stored-only", "只在库里")
	if err := base.AppendMessageEvent(context.Background(), sessionKey(target), target); err != nil {
		t.Fatal(err)
	}
	r.SetMessageHistoryStore(prefixLookupHistoryStore{semanticTimelineStore: base})
	if groups := r.groupsContainingMessage(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "group-2"}, "stored-only"); len(groups) != 1 || groups[0] != "group-1" {
		t.Fatalf("groups=%v", groups)
	}
	raw, err := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "owner", Time: 200}).Run(context.Background(), map[string]any{"operation": "around", "message_id": "stored-only"})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeHistoryPage(t, raw); len(historyLines(got)) == 0 || !strings.HasSuffix(historyLines(got)[0], ": 只在库里") {
		t.Fatalf("got=%+v", got)
	}
}

// 非主人只能读自己也在的群：在 group-1 里的成员能展开 group-1，不在的人不能。
func TestHistoryAroundCrossGroupChecksRequesterMembership(t *testing.T) {
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"group-1|member": true}}
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(newSemanticTimelineStore())
	r.remember(chatHistoryTextEvent(110, "alice", "Alice", "target", "一群的消息"))
	input := map[string]any{"operation": "around", "group_id": "group-1", "message_id": "target"}

	member := MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "member", Time: 200}
	raw, err := newDianaChatHistoryTool(r, member).Run(context.Background(), input)
	if err != nil {
		t.Fatalf("group-1 的成员应当能展开 group-1：%v", err)
	}
	if got := decodeHistoryPage(t, raw); len(historyLines(got)) == 0 || !strings.HasSuffix(historyLines(got)[0], ": 一群的消息") {
		t.Fatalf("got=%+v", got)
	}

	stranger := MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "stranger", Time: 200}
	if _, err := newDianaChatHistoryTool(r, stranger).Run(context.Background(), input); err == nil || !strings.Contains(err.Error(), "不在群 group-1") {
		t.Fatalf("不在 group-1 的人不该读到那里的记录：err=%v", err)
	}
	// 漏传 group_id 自动定位时同样只认自己在的群。
	if _, err := newDianaChatHistoryTool(r, stranger).Run(context.Background(), map[string]any{"operation": "around", "message_id": "target"}); err == nil {
		t.Fatal("自动定位绕过了成员校验")
	}
}

// 主人有全部权限：别人和机器人的私聊，带 private_chat_user_id 就能看前后文和原文；
// 漏传时按消息编号自动找到那个私聊。其他人一律读不了。
func TestHistoryOwnerReadsOtherPrivateChat(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(prefixLookupHistoryStore{semanticTimelineStore: newSemanticTimelineStore()})
	for _, item := range []struct {
		at        int64
		id, text  string
		fromAlice bool
	}{
		{100, "p-before", "帮我记一下", true},
		{110, "p-target", "我的理发师是3号", true},
		{120, "p-after", "记好啦", false},
	} {
		event := chatHistoryTextEvent(item.at, "alice", "Alice", item.id, item.text)
		event.Kind, event.GroupID = EventKindPrivate, ""
		if !item.fromAlice {
			event.SenderName, event.Outbound = "Diana", true
		}
		r.remember(event)
	}
	owner := MessageEvent{Kind: EventKindPrivate, UserID: "owner", Time: 200}
	tool := newDianaChatHistoryTool(r, owner)

	for name, input := range map[string]map[string]any{
		"explicit": {"operation": "around", "message_id": "p-target", "private_chat_user_id": "alice", "before": 1, "after": 1},
		"located":  {"operation": "around", "message_id": "p-target", "before": 1, "after": 1},
	} {
		raw, err := tool.Run(context.Background(), input)
		if err != nil {
			t.Fatalf("%s: 主人应能读别人私聊的前后文：%v", name, err)
		}
		got := decodeHistoryPage(t, raw)
		lines := historyLines(got)
		if len(lines) != 3 || !strings.HasSuffix(lines[1], ": 我的理发师是3号") || !strings.Contains(lines[1], "[私聊 alice] ") || !strings.Contains(got.Message, "alice") {
			t.Fatalf("%s: message=%q messages=%q", name, got.Message, got.Messages)
		}
	}
	raw, err := tool.Run(context.Background(), map[string]any{"ids": []any{"p-target"}, "private_chat_user_id": "alice"})
	if err != nil {
		t.Fatalf("主人应能按编号读别人私聊的原文：%v", err)
	}
	if got := decodeHistoryPage(t, raw); len(historyLines(got)) != 1 || !strings.Contains(got.Messages, "[私聊 alice] ") {
		t.Fatalf("ids messages=%q", got.Messages)
	}

	stranger := newDianaChatHistoryTool(r, MessageEvent{Kind: EventKindPrivate, UserID: "bob", Time: 200})
	if _, err := stranger.Run(context.Background(), map[string]any{"operation": "around", "message_id": "p-target", "private_chat_user_id": "alice"}); err == nil || !strings.Contains(err.Error(), "主人") {
		t.Fatalf("非主人不能读别人的私聊：err=%v", err)
	}
	if _, err := stranger.Run(context.Background(), map[string]any{"operation": "around", "message_id": "p-target"}); err == nil {
		t.Fatal("非主人漏传参数时也不能自动跳进别人的私聊")
	}
}

// 取媒体、存附件按 around 同一口径跨会话找消息：主人私聊里能拿到 scope=all 检索到的群消息
// 和别人私聊里的消息，群成员只能拿自己也在的群；同号消息落在多个会话里不猜。
func TestHistoryMediaFindsMessageOutsideSessionWithAroundVisibility(t *testing.T) {
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"group-1|member": true}}
	r := NewRuntime(BotConfig{OwnerID: "owner", CrossGroupMemoryEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(prefixLookupHistoryStore{semanticTimelineStore: newSemanticTimelineStore()})
	file := chatHistoryTextEvent(110, "xiaoxue", "小霜", "file-msg", "")
	file.Segments = []MessageSegment{{Type: "file", Data: map[string]string{"name": "xiaoxue-live-system-prompt.md"}}}
	r.remember(file)
	private := chatHistoryTextEvent(120, "alice", "Alice", "alice-msg", "私聊里的文件")
	private.Kind, private.GroupID = EventKindPrivate, ""
	r.remember(private)

	find := func(event MessageEvent, messageID string) (MessageEvent, bool, bool) {
		return newDianaHistoryImagesTool(r, event).findSourceEvent(context.Background(), messageID)
	}
	owner := MessageEvent{Kind: EventKindPrivate, UserID: "owner", Time: 200}
	source, found, persist := find(owner, "file-msg")
	if !found || source.GroupID != "group-1" || len(source.Segments) != 1 || source.Segments[0].Type != "file" {
		t.Fatalf("主人私聊应能取到群里的文件消息：found=%v source=%+v", found, source)
	}
	if persist {
		t.Fatal("别的会话里的消息不该把状态回写到当前会话")
	}
	if source, found, _ := find(owner, "alice-msg"); !found || source.UserID != "alice" {
		t.Fatalf("主人应能取到别人私聊里的消息：found=%v source=%+v", found, source)
	}

	if _, found, _ := find(MessageEvent{Kind: EventKindGroup, GroupID: "group-2", UserID: "member", Time: 200}, "file-msg"); !found {
		t.Fatal("group-1 的成员在别的群里应能取到 group-1 的消息")
	}
	for name, event := range map[string]MessageEvent{
		"stranger in group": {Kind: EventKindGroup, GroupID: "group-2", UserID: "stranger", Time: 200},
		"member in private": {Kind: EventKindPrivate, UserID: "member", Time: 200},
	} {
		if _, found, _ := find(event, "file-msg"); found {
			t.Fatalf("%s: 不该越过跨群检索的权限拿到附件", name)
		}
		if _, found, _ := find(event, "alice-msg"); found {
			t.Fatalf("%s: 非主人不能拿别人私聊里的消息", name)
		}
	}

	duplicate := chatHistoryTextEvent(130, "bob", "Bob", "file-msg", "三群同号")
	duplicate.GroupID = "group-3"
	r.remember(duplicate)
	if _, found, _ := find(owner, "file-msg"); found {
		t.Fatal("同号消息在多个群里时不该猜一条")
	}
}
