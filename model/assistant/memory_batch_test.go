// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func batchMemoryRuntime(t *testing.T, reply string) (*Runtime, *testStructuredMemoryStore, *capturingLLMProvider) {
	t.Helper()
	memory := &testStructuredMemoryStore{}
	provider := &capturingLLMProvider{reply: reply}
	runtime := NewRuntime(BotConfig{BotAccount: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetStructuredMemoryStore(memory)
	return runtime, memory, provider
}

func batchPayload(messageID, text string, at int64) MemoryJobPayload {
	return MemoryJobPayload{Kind: MemoryJobEvent, Session: "group:123", Event: MessageEvent{
		Kind:       EventKindGroup,
		GroupID:    "123",
		UserID:     "user",
		SenderName: "Alice",
		MessageID:  messageID,
		Time:       at,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}}
}

func TestMemoryPayloadsByProfileNeverMixesModelContexts(t *testing.T) {
	payloads := []MemoryJobPayload{
		batchPayload("a1", "来自 A", 100),
		batchPayload("b1", "来自 B", 200),
		batchPayload("a2", "来自 A 的第二条", 300),
	}
	payloads[0].Event.ProfileID = "bot-a"
	payloads[1].Event.ProfileID = "bot-b"
	payloads[2].Event.ProfileID = "bot-a"
	batches := memoryPayloadsByProfile(payloads)
	if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
		t.Fatalf("profile batches = %#v", batches)
	}
	if got := batches[0][0].Event.ProfileID; got != "bot-a" {
		t.Fatalf("first batch profile = %q", got)
	}
	if got := batches[1][0].Event.ProfileID; got != "bot-b" {
		t.Fatalf("second batch profile = %q", got)
	}
}

// 攒批的意义在于一次调用覆盖多条消息：三条消息只能产生一次 LLM 请求，
// 固定前缀和 existing_memories 才不会被重复付费三遍。
func TestMemoryGateBatchesSeveralMessagesIntoOneCall(t *testing.T) {
	reply := `{"memories":[
		{"action":"upsert","key":"profile.pet.cat","kind":"fact","topic":"宠物","content":"Alice养了一只猫","evidence":"我养了只猫","source_type":"explicit","confidence":0.95,"importance":0.6,"visibility":"session","sensitive":false,"source_index":0},
		{"action":"upsert","key":"preference.food.spicy","kind":"preference","topic":"饮食偏好","content":"Alice不吃辣","evidence":"我不吃辣","source_type":"explicit","confidence":0.95,"importance":0.6,"visibility":"session","sensitive":false,"source_index":2}
	]}`
	runtime, memory, provider := batchMemoryRuntime(t, reply)
	payloads := []MemoryJobPayload{
		batchPayload("m1", "我养了只猫", 100),
		batchPayload("m2", "今天下雨了", 200),
		batchPayload("m3", "我不吃辣", 300),
	}
	if err := runtime.processEventMemoryJobs(context.Background(), memory, payloads); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("LLM 调用次数 = %d，攒批应该只有 1 次", provider.calls)
	}
	user := ""
	for _, message := range provider.request.Messages {
		if message.Role == llm.RoleUser {
			user = message.Content
		}
	}
	if !strings.Contains(user, `"current_batch"`) || strings.Contains(user, `"current":{`) {
		t.Fatalf("批量提示词应只给 current_batch：%q", user[:min(len(user), 400)])
	}
	for _, text := range []string{"我养了只猫", "今天下雨了", "我不吃辣"} {
		if !strings.Contains(user, text) {
			t.Fatalf("批次里缺了 %q", text)
		}
	}
	// 候选按 source_index 回到各自的来源消息，出处不能张冠李戴。
	if len(memory.applied) != 2 {
		t.Fatalf("applied = %#v", memory.applied)
	}
	bySource := map[string]string{}
	for _, request := range memory.applied {
		if len(request.Candidates) != 1 {
			t.Fatalf("request = %#v", request)
		}
		bySource[request.SourceMessageID] = request.Candidates[0].Key
	}
	if bySource["m1"] != "profile.pet.cat" || bySource["m3"] != "preference.food.spicy" || len(bySource) != 2 {
		t.Fatalf("来源归属错了：%#v", bySource)
	}
}

// 单人批次遗漏或错填下标时，可用本人原话恢复来源。
func TestMemoryGateBatchFallsBackToMatchingEvidence(t *testing.T) {
	reply := `{"memories":[
		{"action":"upsert","key":"profile.city","kind":"fact","topic":"居住地","content":"Alice住在杭州","evidence":"我在杭州","source_type":"explicit","confidence":0.95,"importance":0.6,"visibility":"session","sensitive":false},
		{"action":"upsert","key":"profile.job","kind":"fact","topic":"职业","content":"Alice在写后端","evidence":"我写后端","source_type":"explicit","confidence":0.95,"importance":0.6,"visibility":"session","sensitive":false,"source_index":9}
	]}`
	runtime, memory, _ := batchMemoryRuntime(t, reply)
	payloads := []MemoryJobPayload{batchPayload("m1", "我在杭州", 100), batchPayload("m2", "我写后端", 200)}
	if err := runtime.processEventMemoryJobs(context.Background(), memory, payloads); err != nil {
		t.Fatal(err)
	}
	if len(memory.applied) != 2 || memory.applied[0].SourceMessageID != "m1" || memory.applied[1].SourceMessageID != "m2" ||
		memory.applied[0].Candidates[0].Key != "profile.city" || memory.applied[1].Candidates[0].Key != "profile.job" {
		t.Fatalf("applied = %#v", memory.applied)
	}
}

// 单条时的提示词形状必须保持不变：还是 current，没有 current_batch。
func TestMemoryGateSingleMessageKeepsCurrentShape(t *testing.T) {
	runtime, memory, provider := batchMemoryRuntime(t, `{"memories":[]}`)
	if err := runtime.processEventMemoryJobs(context.Background(), memory, []MemoryJobPayload{batchPayload("m1", "我养了只猫", 100)}); err != nil {
		t.Fatal(err)
	}
	user := ""
	for _, message := range provider.request.Messages {
		if message.Role == llm.RoleUser {
			user = message.Content
		}
	}
	if strings.Contains(user, "current_batch") {
		t.Fatalf("单条不该走批量形状：%q", user)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(user[strings.Index(user, "{"):]), &payload); err != nil {
		t.Fatalf("上下文不是合法 JSON：%v", err)
	}
	if _, ok := payload["current"]; !ok {
		t.Fatalf("单条必须给 current：%v", payload)
	}
}

func TestMemoryGateOmitsBotAnswersFromHistoryAndQuotes(t *testing.T) {
	runtime, memory, provider := batchMemoryRuntime(t, `{"memories":[]}`)
	guess := batchPayload("r1", "我猜是甲", 110).Event
	guess.UserID, guess.SenderName, guess.Outbound = "bot", "Diana", true
	input := []MemoryJobPayload{batchPayload("m1", "讲讲吧", 100), batchPayload("m2", "不是甲", 120)}
	input[1].Event.Quoted = &QuotedMessage{UserID: "bot", MessageID: "r1", RawMessage: "我猜是甲"}
	input[1].Event.replyHistoryLoaded = true
	input[1].Event.replyHistory = []MessageEvent{input[0].Event, guess}
	if err := runtime.processEventMemoryJobs(context.Background(), memory, input); err != nil {
		t.Fatal(err)
	}
	body := provider.request.Messages[1].Content
	var payload memoryGatePayload
	if err := json.Unmarshal([]byte(body[strings.Index(body, "{"):]), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.RecentMessages) != 1 || !payload.RecentMessages[0].FromBot || strings.Contains(body, "我猜是甲") ||
		len(payload.CurrentBatch) != 2 || payload.CurrentBatch[1].Text != "不是甲" || payload.CurrentBatch[1].Quoted != "[引用机器人回复]" ||
		strings.Index(body, `"recent_messages"`) > strings.Index(body, `"current_batch"`) {
		t.Fatalf("门控不应收到机器人猜测，只保留引用关系和用户的纠正: %s", body)
	}
}

func TestMemoryGateOnlyAcceptsEvidenceFromIndexedSpeaker(t *testing.T) {
	runtime, memory, _ := batchMemoryRuntime(t, `{"memories":[
		{"key":"bad.quote","action":"upsert","source_type":"explicit","source_index":0,"evidence":"我是机器人"},
		{"key":"bad.other","action":"upsert","source_type":"explicit","source_index":0,"evidence":"我喜欢红茶"},
		{"key":"bad.empty","action":"upsert","source_type":"explicit","source_index":0},
		{"key":"bad.join","action":"upsert","source_type":"explicit","source_index":0,"evidence":"猜错了 / 我喜欢红茶"},
		{"key":"bad.index","action":"forget","source_index":8},
		{"key":"bad.missing","action":"forget"},
		{"key":"valid","action":"upsert","source_type":"explicit","source_index":1,"evidence":"我喜欢红茶"}
	]}`)
	input := []MemoryJobPayload{batchPayload("1", "猜错了", 100), batchPayload("2", "我喜欢红茶", 101)}
	input[1].Event.UserID = "bob"
	input[1].Event.SenderName = "Bob"
	if err := runtime.processEventMemoryJobs(context.Background(), memory, input); err != nil {
		t.Fatal(err)
	}
	if len(memory.applied) != 1 || memory.applied[0].SubjectUserID != "bob" || len(memory.applied[0].Candidates) != 1 || memory.applied[0].Candidates[0].Key != "valid" {
		t.Fatalf("写入了无关来源: %#v", memory.applied)
	}
	if memoryEventEligible(BotConfig{}, MessageEvent{Kind: EventKindPrivate, UserID: "alice", Outbound: true}, "我是机器人") {
		t.Fatal("私聊出站消息不能作为对方的自述")
	}
}

// 账本只记真正失效的记忆：没找到对应条目的 forget 不能写成已遗忘。
func TestMemoryGateLedgerRecordsOnlyAppliedForgets(t *testing.T) {
	runtime, memory, _ := batchMemoryRuntime(t, `{"memories":[
		{"key":"profile.school","action":"forget","kind":"fact","topic":"学校","source_type":"explicit","confidence":0.95,"importance":0.6},
		{"key":"profile.missing","action":"forget","kind":"fact","topic":"学校","source_type":"explicit","confidence":0.95,"importance":0.6}
	]}`)
	memory.items = []StructuredMemoryItem{{ID: "school", SubjectUserID: "user", Key: "profile.school", Kind: MemoryKindFact, Content: "Alice 在甲校"}}
	store := &testLedgerMemoryStore{testStructuredMemoryStore: memory}
	runtime.SetStructuredMemoryStore(store)
	if err := runtime.processEventMemoryJobs(context.Background(), store, []MemoryJobPayload{batchPayload("m1", "那是别人的，记错了", 100)}); err != nil {
		t.Fatal(err)
	}
	if len(store.ledgers) != 1 || len(store.ledgers[0].MemoryChanges) != 1 ||
		store.ledgers[0].MemoryChanges[0].Action != "forgotten" || store.ledgers[0].MemoryChanges[0].Key != "profile.school" {
		t.Fatalf("ledger = %#v", store.ledgers)
	}
}
