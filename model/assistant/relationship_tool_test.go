// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestDianaRelationshipToolUsesMentionedMemberAsTarget(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	memory.profiles["10005"] = UserMemoryProfile{
		UserID:       "10005",
		DisplayName:  "Alice",
		MessageCount: 18,
	}
	channel := &recordingChannel{apiResponses: map[string]map[string]any{
		"get_group_member_info": {
			"group_id": 20002,
			"user_id":  10005,
			"nickname": "Alice",
			"role":     "member",
		},
	}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)
	event := MessageEvent{
		Kind:    EventKindGroup,
		SelfID:  "10000",
		UserID:  "10001",
		GroupID: "20002",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "Diana看下"}},
			{Type: "at", Data: map[string]string{"qq": "10005"}},
			{Type: "text", Data: map[string]string{"text": " 的互动次数"}},
		},
	}

	raw, err := newDianaRelationshipTool(runtime, event).Run(context.Background(), map[string]any{"operation": "get"})
	if err != nil {
		t.Fatal(err)
	}
	var result dianaRelationshipResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Target == nil || result.Target.UserID != "10005" || result.Target.DisplayName != "Alice" {
		t.Fatalf("target = %#v", result.Target)
	}
	if result.Target.MessageCount != 18 {
		t.Fatalf("relationship = %#v", result.Target)
	}
	if result.Target.Mention != "<at>10005</at>" || !result.Target.HasHistory {
		t.Fatalf("mention/history = %#v", result.Target)
	}
}

func TestRuntimeAgentQueriesMentionedUsersRelationship(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	memory.profiles["10005"] = UserMemoryProfile{
		UserID:       "10005",
		DisplayName:  "Alice",
		MessageCount: 18,
	}
	channel := &recordingChannel{apiResponses: map[string]map[string]any{
		"get_group_member_info": {
			"group_id": 20002,
			"user_id":  10005,
			"nickname": "Alice",
		},
	}}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"exec-1","name":"social","arguments":{"action":"relationship","operation":"get"}}]`,
		`[CQ:at,qq=10005] 互动了18次。`,
	}}
	runtime := NewRuntime(BotConfig{
		OwnerID:      "10001",
		BotAccount:   "10000",
		AgentEnabled: true,
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetUserMemoryStore(memory)
	event := MessageEvent{
		Kind:      EventKindGroup,
		SelfID:    "10000",
		UserID:    "10001",
		GroupID:   "20002",
		MessageID: "30004",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "Diana看下"}},
			{Type: "at", Data: map[string]string{"qq": "10005"}},
			{Type: "text", Data: map[string]string{"text": " 的互动次数"}},
		},
	}

	reply, err := runtime.replyTo(context.Background(), event, PlainText(event.Segments))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "[CQ:at,qq=10005]") || !strings.Contains(reply, "互动了18次") {
		t.Fatalf("reply = %q", reply)
	}
	if len(provider.requests) != 2 || !requestMessagesContain(provider.requests[1].Messages, `"message_count": 18`) {
		t.Fatalf("requests = %#v", provider.requests)
	}
	// 提示词不再要求把工具结果逐字段念出来——那正是回复读起来像填表的原因。
	for _, unwanted := range []string{"最终回复必须同时说明", "不得省略工具结果中的 permissions", "必须简明列出结果中的 permissions"} {
		if requestMessagesContain(provider.requests[1].Messages, unwanted) {
			t.Fatalf("relationship guidance still mandates a field dump (%q)", unwanted)
		}
	}
}

func TestDianaRelationshipToolSharesPortraitWithGroupMembers(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	memory.profiles["10005"] = UserMemoryProfile{
		UserID:       "10005",
		DisplayName:  "Alice",
		MessageCount: 40,
		Portrait: []UserPortraitTrait{
			{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在杭州", Source: PortraitSourceStated},
		},
	}
	channel := &recordingChannel{apiResponses: map[string]map[string]any{
		"get_group_member_info": {"group_id": 20002, "user_id": 10005, "nickname": "Alice", "role": "member"},
		"get_group_member_list": {"members": []any{
			map[string]any{"group_id": "20002", "user_id": "10005", "nickname": "Alice"},
		}},
	}}
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)

	strangerEvent := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10009"}
	raw, err := newDianaRelationshipTool(runtime, strangerEvent).Run(context.Background(), map[string]any{
		"operation": "get", "target_user_id": "10005",
	})
	if err != nil {
		t.Fatal(err)
	}
	var result dianaRelationshipResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.Target == nil {
		t.Fatalf("public relationship data should still be readable: %#v", result.Target)
	}
	if len(result.Target.Portrait) != 1 || !strings.Contains(raw, "住在杭州") {
		t.Fatalf("an ordinary member should be able to read another member's portrait: %s", raw)
	}

	ownerEvent := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10001"}
	// 本人和主人自然也查得到。
	selfEvent := MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10005"}
	selfRaw, err := newDianaRelationshipTool(runtime, selfEvent).Run(context.Background(), map[string]any{"operation": "get"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(selfRaw, "住在杭州") {
		t.Fatalf("the person themselves cannot read their own portrait: %s", selfRaw)
	}
	ownerRaw, err := newDianaRelationshipTool(runtime, ownerEvent).Run(context.Background(), map[string]any{
		"operation": "get", "target_user_id": "10005",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ownerRaw, "住在杭州") {
		t.Fatalf("bot owner cannot read a member portrait: %s", ownerRaw)
	}
}

func TestDianaRelationshipToolRecordsAndForgetsPortrait(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)
	event := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10005", SenderName: "Alice"}
	tool := newDianaRelationshipTool(runtime, event)

	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "portrait_set", "portrait_field": "occupation", "portrait_value": "做后端开发",
	}); err != nil {
		t.Fatal(err)
	}
	stored := memory.profiles["10005"].Portrait
	if len(stored) != 1 || stored[0].Field != PortraitFieldOccupation || stored[0].Source != PortraitSourceManual {
		t.Fatalf("portrait was not recorded: %#v", stored)
	}
	// 当面记下的画像不算一次新的互动，互动次数不该被它顶上去。
	if memory.profiles["10005"].MessageCount != 0 {
		t.Fatalf("portrait write bumped the interaction count: %#v", memory.profiles["10005"])
	}

	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "portrait_forget", "portrait_field": "occupation",
	}); err != nil {
		t.Fatal(err)
	}
	if len(memory.profiles["10005"].Portrait) != 0 {
		t.Fatalf("portrait was not cleared: %#v", memory.profiles["10005"].Portrait)
	}

	// 别人的画像只有主人能改。
	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "portrait_set", "target_user_id": "10006", "portrait_field": "residence", "portrait_value": "住在上海",
	}); err == nil {
		t.Fatal("a member must not be able to edit someone else's portrait")
	}
	ownerTool := newDianaRelationshipTool(runtime, MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "10001"})
	if _, err := ownerTool.Run(context.Background(), map[string]any{
		"operation": "portrait_set", "target_user_id": "10006", "portrait_field": "residence", "portrait_value": "住在上海",
	}); err != nil {
		t.Fatal(err)
	}
	if len(memory.profiles["10006"].Portrait) != 1 {
		t.Fatalf("owner edit did not land: %#v", memory.profiles["10006"])
	}
}

func TestDianaRelationshipToolForgetsSinglePortraitValue(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	runtime := NewRuntime(BotConfig{OwnerID: "10001", BotAccount: "10000"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)
	tool := newDianaRelationshipTool(runtime, MessageEvent{Kind: EventKindGroup, SelfID: "10000", GroupID: "20002", UserID: "10005"})
	for _, value := range []string{"牙齿不太好", "对猫毛过敏", "左撇子"} {
		if _, err := tool.Run(context.Background(), map[string]any{
			"operation": "portrait_set", "portrait_field": "other", "portrait_value": value,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 模型转述的措辞和记下的不一样，靠包含关系认出是哪一条。
	raw, err := tool.Run(context.Background(), map[string]any{
		"operation": "portrait_forget", "portrait_field": "other", "portrait_value": "牙齿不太",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "牙齿不太好") {
		t.Fatalf("result should name the removed entry: %s", raw)
	}
	got := portraitValues(memory.profiles["10005"].Portrait)
	if strings.Join(got, ",") != "对猫毛过敏,左撇子" && strings.Join(got, ",") != "左撇子,对猫毛过敏" {
		t.Fatalf("forgetting one entry must keep the rest of the field: %v", got)
	}

	// 对不上就不删，并把现有条目交回模型。
	_, err = tool.Run(context.Background(), map[string]any{
		"operation": "portrait_forget", "portrait_field": "other", "portrait_value": "怕冷",
	})
	if err == nil || !strings.Contains(err.Error(), "对猫毛过敏") {
		t.Fatalf("unmatched value should fail and list entries, got %v", err)
	}
	if len(memory.profiles["10005"].Portrait) != 2 {
		t.Fatalf("unmatched forget must not touch the portrait: %#v", memory.profiles["10005"].Portrait)
	}

	// 不带 portrait_value 仍是清空整栏。
	if _, err := tool.Run(context.Background(), map[string]any{
		"operation": "portrait_forget", "portrait_field": "other",
	}); err != nil {
		t.Fatal(err)
	}
	if len(memory.profiles["10005"].Portrait) != 0 {
		t.Fatalf("field forget did not clear: %#v", memory.profiles["10005"].Portrait)
	}
}

func portraitValues(traits []UserPortraitTrait) []string {
	values := make([]string, 0, len(traits))
	for _, trait := range traits {
		values = append(values, trait.Value)
	}
	return values
}

func runRelationshipGet(t *testing.T, ctx context.Context, runtime *Runtime, event MessageEvent, input map[string]any) dianaRelationshipResult {
	t.Helper()
	input["operation"] = "get"
	raw, err := newDianaRelationshipTool(runtime, event).Run(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	var result dianaRelationshipResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Target == nil {
		t.Fatalf("bad result %s: %v", raw, err)
	}
	return result
}

func TestRetiredSocialLookupReply(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"不应根据历史猜测分数"}}
	rt := NewRuntime(BotConfig{BotAccount: "10000", AgentEnabled: true}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{
		Kind: EventKindGroup, ToMe: true, UserID: "10001", SelfID: "10000", GroupID: "20002", MessageID: "10003",
		Segments: []MessageSegment{
			{Type: "reply", Data: map[string]string{"id": "10002"}},
			{Type: "at", Data: map[string]string{"qq": "10000"}},
			{Type: "text", Data: map[string]string{"text": " 我说好感度的"}},
		},
	}
	reply, err := rt.replyTo(context.Background(), event, PlainText(event.Segments))
	if err != nil || len(provider.requests) != 0 || len(channel.sent) != 1 || !strings.Contains(reply, "不再计分") {
		t.Fatalf("reply=%q, sent=%d, requests=%d, err=%v", reply, len(channel.sent), len(provider.requests), err)
	}
	private := MessageEvent{Kind: EventKindPrivate}
	for _, query := range []string{"查一下我的好感度", "好感度排行榜", "生成互动圈", "本群的群聊关系图"} {
		if reply := retiredSocialLookupReply(private, query, "10000"); !strings.Contains(reply, "停用") {
			t.Errorf("missing retirement notice for %q", query)
		}
	}
	for _, text := range []string{"游戏里怎么刷好感度", "查一下好感度和我的画像", "查我的消息数", "生成词云"} {
		if reply := retiredSocialLookupReply(private, text, "10000"); reply != "" {
			t.Errorf("intercepted %q: %q", text, reply)
		}
	}
	if reply := retiredSocialLookupReply(MessageEvent{Kind: EventKindGroup}, "互动圈", "10000"); reply != "" {
		t.Errorf("intercepted non-directed group message: %q", reply)
	}
}

func TestRetiredSocialFeatureStatusOnlyWhenMentioned(t *testing.T) {
	for _, text := range []string{"我说好感度的", "查询互动圈", "生成群聊关系图"} {
		status := turnStatusMessage(context.Background(), nil, retiredSocialFeatureStatus(text))
		if !status.Transient || !strings.Contains(status.Content, "已下线") {
			t.Errorf("missing transient status for %q: %q", text, status.Content)
		}
	}
	for _, text := range []string{"我住在哪", "群聊词云", "看看我的画像", "我对这款游戏有好感"} {
		if notice := retiredSocialFeatureStatus(text); notice != "" {
			t.Errorf("unexpected status for %q: %q", text, notice)
		}
	}
}

func TestRelationshipOnlyOffersPortraitOperations(t *testing.T) {
	rt := NewRuntime(BotConfig{OwnerID: "10001"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetUserMemoryStore(newMemoryUserMemoryStore())
	tool := newDianaRelationshipTool(rt, MessageEvent{Kind: EventKindPrivate, UserID: "10001"})
	schema, err := json.Marshal(tool.InputSchema())
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"set", "adjust", "list", "rank"} {
		if strings.Contains(string(schema), `"`+operation+`"`) {
			t.Fatalf("obsolete operation %q still advertised: %s", operation, schema)
		}
		if _, err := tool.Run(context.Background(), map[string]any{"operation": operation}); err == nil {
			t.Fatalf("accepted %q", operation)
		}
	}
	raw, err := tool.Run(context.Background(), map[string]any{"operation": "get"})
	if err != nil || strings.Contains(raw, "favorability") || strings.Contains(raw, "recent_changes") {
		t.Fatalf("user snapshot: %s err=%v", raw, err)
	}
}
