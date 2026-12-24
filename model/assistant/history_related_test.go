// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// history 附带的画像和 relationship get 同一个口径：私聊里非主人只能看自己，群里只能看本群
// 成员。画像按机器人加账号全局存，以前填个账号就能读到任何人的居住地、职业。
func TestHistoryRelatedProfilesFollowRelationshipVisibility(t *testing.T) {
	newRuntime := func(memberLookupUserID string) *Runtime {
		memory := newMemoryUserMemoryStore()
		memory.profiles["10005"] = UserMemoryProfile{
			UserID: "10005", DisplayName: "Alice",
			Portrait: []UserPortraitTrait{
				{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在杭州", Source: PortraitSourceStated},
			},
		}
		channel := &recordingChannel{apiResponses: map[string]map[string]any{
			"get_group_member_info": {"group_id": 20002, "user_id": memberLookupUserID, "nickname": "Someone", "role": "member"},
		}}
		runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetUserMemoryStore(memory)
		return runtime
	}
	recall := func(runtime *Runtime, event MessageEvent) string {
		t.Helper()
		related := (&historyRelatedLookup{runtime: runtime, event: event}).lookup(context.Background(), "", "10005", nil)
		if related == nil {
			return ""
		}
		raw, err := json.Marshal(related)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	privateStranger := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10009"}
	if raw := recall(newRuntime("10005"), privateStranger); strings.Contains(raw, "住在杭州") {
		t.Fatalf("私聊里非主人不该读到别人的画像: %s", raw)
	}
	groupEvent := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10009"}
	// 群成员接口核实不到 10005 在本群。
	if raw := recall(newRuntime("99999"), groupEvent); strings.Contains(raw, "住在杭州") {
		t.Fatalf("群里不该读到本群以外的人的画像: %s", raw)
	}
	if raw := recall(newRuntime("10005"), groupEvent); !strings.Contains(raw, "住在杭州") {
		t.Fatalf("本群成员的画像应照常可读: %s", raw)
	}
	privateOwner := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10001"}
	if raw := recall(newRuntime("99999"), privateOwner); !strings.Contains(raw, "住在杭州") {
		t.Fatalf("主人应能读任何人的画像: %s", raw)
	}
	self := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10005"}
	if raw := recall(newRuntime("99999"), self); !strings.Contains(raw, "住在杭州") {
		t.Fatalf("本人应能读自己的画像: %s", raw)
	}
}

// 两个人的昵称只差大小写时，按原样写的只带出那一个人的画像；都不一致才忽略大小写。
func TestHistoryRelatedProfilesPreferSameCaseName(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	event := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10009"}
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)
	for _, member := range []struct{ id, name string }{{"10005", "Maple"}, {"10006", "mApLe"}, {"10007", "Cedar"}} {
		memory.profiles[member.id] = UserMemoryProfile{
			UserID: member.id, DisplayName: member.name,
			Portrait: []UserPortraitTrait{{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在杭州", Source: PortraitSourceStated}},
		}
		runtime.history[sessionKey(event)] = append(runtime.history[sessionKey(event)], MessageEvent{
			Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: member.id, SenderName: member.name, RawMessage: "嗨",
		})
	}
	for user, want := range map[string]string{
		"Maple": "10005",
		"mApLe": "10006",
		"maple": "10005,10006",
		"cedar": "10007",
	} {
		var got []string
		if related := (&historyRelatedLookup{runtime: runtime, event: event}).lookup(context.Background(), "", user, nil); related != nil {
			for _, profile := range related.Profiles {
				got = append(got, profile.UserID)
			}
		}
		if strings.Join(got, ",") != want {
			t.Errorf("user=%q profiles = %v, want %s", user, got, want)
		}
	}
}

// 读消息翻页用 cursor：range/search 以前收到 offset 一声不吭地忽略，模型拿 offset
// 循环读，每次读回第一页。现在直接报错并指向 cursor；speakers/reactions 照旧认 offset。
func TestHistoryRejectsOffsetOutsideStats(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10009"}
	for _, input := range []map[string]any{
		{"operation": "range", "offset": 61},
		{"query": "部署", "offset": 20},
	} {
		_, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), input)
		if err == nil || !strings.Contains(err.Error(), "cursor=next_cursor") {
			t.Fatalf("input=%v err=%v", input, err)
		}
	}
	if _, err := newDianaChatHistoryTool(runtime, event).Run(context.Background(), map[string]any{"operation": "range", "offset": 0}); err != nil && strings.Contains(err.Error(), "offset") {
		t.Fatalf("offset=0 should be harmless: %v", err)
	}
}

// 当前消息里出现的词条已经自动注入，related 不再重复给；引用消息里的也算。
func TestHistoryRelatedSkipsNotebookAlreadyInjected(t *testing.T) {
	event := MessageEvent{
		Kind: EventKindGroup, GroupID: "30001", UserID: "10002",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "把提到洗衣机的消息都翻出来"}}},
		Quoted:   &QuotedMessage{RawMessage: "今晚去打舞萌"},
	}
	lookup := &historyRelatedLookup{event: event}
	got := lookup.notInjectedNotebook([]recallNotebookHit{
		{Title: "洗衣机", Content: "舞萌机台"},
		{Title: "出勤", Aliases: []string{"舞萌"}, Content: "去机厅"},
		{Title: "大肥鱼", Content: "群友外号"},
	})
	if len(got) != 1 || got[0].Title != "大肥鱼" {
		t.Fatalf("notInjectedNotebook = %#v, want only 大肥鱼", got)
	}
}
