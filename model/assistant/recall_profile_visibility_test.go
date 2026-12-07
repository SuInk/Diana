// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// recall 的画像和 relationship get 同一个口径：私聊里非主人只能看自己，群里只能看本群
// 成员。画像按机器人加账号全局存，以前填个账号就能读到任何人的居住地、职业。
func TestRecallProfilesFollowRelationshipVisibility(t *testing.T) {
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
		raw, err := newDianaRecallTool(runtime, event).Run(context.Background(), map[string]any{"user": "10005"})
		if err != nil {
			t.Fatal(err)
		}
		return raw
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
