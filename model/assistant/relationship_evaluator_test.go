// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

func TestRelationshipEvaluationEffectiveDeltaAndPortrait(t *testing.T) {
	low := relationshipEvaluationDecision{ShouldUpdate: true, Delta: 3, Confidence: 0.5, Reason: "不确定"}
	if got := low.effectiveDelta(); got != 0 {
		t.Fatalf("low confidence effectiveDelta = %d, want 0", got)
	}
	high := relationshipEvaluationDecision{
		ShouldUpdate: true,
		Delta:        2,
		Confidence:   0.92,
		Reason:       "真诚感谢",
		Portrait: []relationshipPortraitObservation{
			{Field: "residence", Value: "住在杭州", Evidence: "我在杭州", Source: "stated", Confidence: 0.98},
			{Field: "occupation", Value: "做后端开发", Source: "inferred", Confidence: 0.6},
			{Field: "habit", Value: "习惯早睡", Source: "inferred", Confidence: 0.92},
		},
	}
	if got := high.effectiveDelta(); got != 2 {
		t.Fatalf("effectiveDelta = %d, want 2", got)
	}
	traits := high.portraitTraits(time.Now())
	if len(traits) != 2 {
		t.Fatalf("traits = %#v, want low-confidence inference dropped", traits)
	}
	if traits[0].Field != PortraitFieldResidence || traits[0].Label != "居住地点" {
		t.Fatalf("first trait = %#v", traits[0])
	}
	if traits[1].Field != PortraitFieldHabit {
		t.Fatalf("second trait = %#v", traits[1])
	}
}

func TestMergedWindowEvaluationUsesEventProfileModelRole(t *testing.T) {
	providerStore := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{
		{ID: "provider-a", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "model-a"}},
		{ID: "provider-b", Group: llm.GroupChat, Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "model-b"}},
	}}}
	botA := BotConfig{ID: "bot-a", Enabled: true, BotAccount: "bot-a", ModelRoles: map[string]ModelRole{"background": {ProfileID: "provider-a", Model: "model-a"}}}
	botB := BotConfig{ID: "bot-b", Enabled: true, BotAccount: "bot-b", ModelRoles: map[string]ModelRole{"background": {ProfileID: "provider-b", Model: "model-b"}}}
	runtime := NewRuntime(botA, nilChannel{}, NewPluginManager(), providerStore, nil, nil, nil)
	runtime.SetProfiles(ProfileSet{Profiles: []BotConfig{botA, botB}})
	memory := newMemoryUserMemoryStore()
	memory.profiles["user"] = UserMemoryProfile{UserID: "user", Favorability: 3, MessageCount: 1}
	runtime.SetUserMemoryStore(memory)
	structured := &testStructuredMemoryStore{}
	runtime.SetStructuredMemoryStore(structured)
	event := MessageEvent{
		Kind: EventKindPrivate, ProfileID: "bot-b", UserID: "user", MessageID: "message-b", ToMe: true,
		RawMessage: "继续说这周末的计划", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "继续说这周末的计划"}}},
	}
	selected := ""
	runtime.SetLLMProviderConfigFactory(func(cfg llm.ProviderConfig) (LLMProvider, error) {
		selected = cfg.Model
		return &capturingLLMProvider{reply: `{"memories":[],"relationships":[{"user_id":"user","should_update":false,"delta":0,"confidence":0.98,"reason":"普通消息"}]}`}, nil
	})
	if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{
		Kind: MemoryJobEvent, ProfileID: event.ProfileID, Session: sessionKey(event), Event: event,
	}}); err != nil {
		t.Fatal(err)
	}
	if selected != "model-b" {
		t.Fatalf("merged window evaluation selected %q for event profile %q, want model-b", selected, event.ProfileID)
	}
}

func TestRuntimeAppliesNaturalInteractionFavorabilityViaMergedWindow(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"action":"final","content":"我来帮你整理。"}`,
		`{"memories":[],"relationships":[{"user_id":"user","should_update":true,"delta":1,"confidence":0.96,"reason":"初识阶段的真实任务互动"}]}`,
	}}
	memory := newMemoryUserMemoryStore()
	structured := &testStructuredMemoryStore{}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionAll}, BotAccount: "bot", OwnerID: "owner", AgentEnabled: true, ReplySafetyMasterEnabled: boolPointer(false)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetUserMemoryStore(memory)
	runtime.SetStructuredMemoryStore(structured)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	event := MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     "user",
		MessageID:  "message",
		SenderName: "Alice",
		RawMessage: "帮我整理一下今天的学习计划",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "帮我整理一下今天的学习计划"}}},
	}

	prepared, text, handled, outcome := runtime.prepareMessageEvent(context.Background(), event)
	profile := memory.profiles[event.UserID]
	if !handled || outcome != "replied" || profile.Favorability != 0 || profile.MessageCount != 1 {
		t.Fatalf("handled=%v outcome=%q profile=%#v", handled, outcome, profile)
	}
	if _, err := runtime.replyAndRecord(context.Background(), prepared, text, outcome); err != nil {
		t.Fatal(err)
	}
	// 回复完成后不再立刻逐条发第二次评估请求，只调用了 1 次主回复模型。
	if len(provider.requests) != 1 {
		t.Fatalf("reply path should not trigger per-message relationship LLM call: got %d calls", len(provider.requests))
	}
	if len(structured.enqueued) != 1 {
		t.Fatalf("enqueued window jobs = %d, want 1", len(structured.enqueued))
	}
	if err := runtime.processEventMemoryJobs(context.Background(), structured, structured.enqueued); err != nil {
		t.Fatal(err)
	}
	profile = memory.profiles[event.UserID]
	if profile.Favorability != 1 || profile.MessageCount != 1 {
		t.Fatalf("profile after merged window evaluation = %#v", profile)
	}
	changes := memory.favorabilityChanges[event.UserID]
	if len(changes) != 1 || changes[0].Delta != 1 || changes[0].Source != "interaction" || changes[0].Reason != "初识阶段的真实任务互动" || changes[0].MessageID != "message" {
		t.Fatalf("favorability changes = %#v", changes)
	}
	var relationshipLog *applog.Entry
	for index := range logs.entries {
		if logs.entries[index].Action == "relationship_evaluation" {
			relationshipLog = &logs.entries[index]
			break
		}
	}
	if relationshipLog == nil || relationshipLog.Metadata["delta"] != 1 {
		t.Fatalf("logs = %#v", logs.entries)
	}
}

func TestRelationshipQuestionUsesNormalLLMReply(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"action":"none","prompt":""}`,
		"按我们最近的相处来看，现在是朋友；你离下一阶段还差一点稳定互动。",
	}}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{AgentEnabled: false, OwnerID: "owner", PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionAll}, ReplySafetyMasterEnabled: boolPointer(false)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	memory := newMemoryUserMemoryStore()
	memory.profiles["user"] = UserMemoryProfile{UserID: "user", DisplayName: "Alice", Favorability: 60, MessageCount: 30}
	runtime.SetUserMemoryStore(memory)
	event := MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     "user",
		MessageID:  "question",
		SenderName: "Alice",
		RawMessage: "我和最高关系还有哪些差距？",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "我和最高关系还有哪些差距？"}}},
	}
	reply, err := runtime.replyTo(context.Background(), event, PlainText(event.Segments))
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 || reply != "按我们最近的相处来看，现在是朋友；你离下一阶段还差一点稳定互动" {
		t.Fatalf("reply=%q requests=%#v", reply, provider.requests)
	}
	if !requestMessagesContain(provider.requests[1].Messages, "好感度：60") {
		t.Fatalf("relationship context missing: %#v", provider.requests[1].Messages)
	}
}

func requestMessagesContain(messages []llm.Message, want string) bool {
	for _, message := range messages {
		if strings.Contains(message.Content, want) {
			return true
		}
	}
	return false
}

// 主人的好感度和画像照常在短窗合批里评估与记录：等级仍由身份决定，分数如实反映最近相处。
func TestMergedWindowScoresOwnerLikeAnyoneElse(t *testing.T) {
	provider := &capturingLLMProvider{reply: `{"memories":[],"relationships":[{"user_id":"owner","should_update":true,"delta":3,"confidence":0.99,"reason":"主人夸了我","portrait":[{"field":"occupation","value":"做后端开发","evidence":"我平时写 Go","source":"stated","confidence":0.97}]}]}`}
	memory := newMemoryUserMemoryStore()
	memory.profiles["owner"] = UserMemoryProfile{UserID: "owner", Favorability: 100, MessageCount: 40}
	structured := &testStructuredMemoryStore{}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetUserMemoryStore(memory)
	runtime.SetStructuredMemoryStore(structured)
	event := MessageEvent{
		Kind:       EventKindPrivate,
		UserID:     "owner",
		MessageID:  "message",
		SenderName: "主人",
		RawMessage: "我平时写 Go 后端",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "我平时写 Go 后端"}}},
	}

	if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{
		Kind: MemoryJobEvent, Session: sessionKey(event), Event: event,
	}}); err != nil {
		t.Fatal(err)
	}
	after := memory.profiles["owner"]
	if after.Favorability != 103 {
		t.Fatalf("owner favorability should move like anyone else: %#v", after)
	}
	if len(after.Portrait) != 1 || after.Portrait[0].Field != PortraitFieldOccupation {
		t.Fatalf("owner portrait = %#v", after.Portrait)
	}
	if !requestMessagesContain(provider.request.Messages, `"field":"residence"`) {
		t.Fatalf("system prompt did not carry hoisted portrait field table: %#v", provider.request.Messages)
	}
}

// 主人的分能降下来，等级不跟着掉——等级看身份，分数看相处。
func TestRuntimeAppliesOwnerFavorabilityDrop(t *testing.T) {
	memory := newMemoryUserMemoryStore()
	memory.profiles["owner"] = UserMemoryProfile{UserID: "owner", Favorability: 100, MessageCount: 40}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetUserMemoryStore(memory)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "owner", SenderName: "主人"}

	profile, ok := runtime.applyEvaluatedRelationshipUpdate(event, -3, "主人在骂我", nil)
	if !ok || profile.Favorability != 97 {
		t.Fatalf("owner favorability = %#v ok=%v", profile, ok)
	}
	if policy := RelationshipPolicyFor(profile, "owner", "owner"); !policy.Owner || policy.Score != 97 {
		t.Fatalf("主人身份由账号决定，不随分数变化: %#v", policy)
	}
}

func TestMergedWindowSendsKnownPortraitAndSharesCacheKey(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{
		`{"memories":[],"relationships":[{"user_id":"user-a","should_update":false,"delta":0,"confidence":0.95,"reason":"闲聊","portrait":[]}]}`,
		`{"memories":[],"relationships":[{"user_id":"user-b","should_update":false,"delta":0,"confidence":0.95,"reason":"闲聊","portrait":[]}]}`,
	}}
	memory := newMemoryUserMemoryStore()
	memory.profiles["user-a"] = UserMemoryProfile{
		UserID: "user-a", Favorability: 10, MessageCount: 2,
		Portrait: []UserPortraitTrait{{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在杭州", Source: PortraitSourceStated}},
	}
	memory.profiles["user-b"] = UserMemoryProfile{UserID: "user-b", Favorability: 20, MessageCount: 5}
	structured := &testStructuredMemoryStore{}
	runtime := NewRuntime(BotConfig{ID: "bot-a", BotAccount: "bot", OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetUserMemoryStore(memory)
	runtime.SetStructuredMemoryStore(structured)

	for i := 0; i < 20; i++ {
		runtime.remember(MessageEvent{
			Kind: EventKindGroup, ProfileID: "bot-a", GroupID: "group-1",
			UserID: fmt.Sprintf("u%d", i%3), SenderName: fmt.Sprintf("群友%d", i%3),
			MessageID: fmt.Sprintf("h%d", i), Time: int64(1000 + i*10),
			Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": fmt.Sprintf("第%02d条历史发言", i)}}},
		})
	}

	eventA := MessageEvent{
		Kind: EventKindGroup, ProfileID: "bot-a", GroupID: "group-1", UserID: "user-a", MessageID: "m1",
		SenderName: "Alice", RawMessage: "今天杭州天气真不错", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "今天杭州天气真不错"}}},
	}
	eventB := MessageEvent{
		Kind: EventKindGroup, ProfileID: "bot-a", GroupID: "group-2", UserID: "user-b", MessageID: "m2",
		SenderName: "Bob", RawMessage: "晚饭大家准备吃什么好", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "晚饭大家准备吃什么好"}}},
	}
	if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{
		Kind: MemoryJobEvent, ProfileID: "bot-a", Session: sessionKey(eventA), GroupID: "group-1", Event: eventA,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{
		Kind: MemoryJobEvent, ProfileID: "bot-a", Session: sessionKey(eventB), GroupID: "group-2", Event: eventB,
	}}); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(provider.requests))
	}
	reqA, reqB := provider.requests[0], provider.requests[1]
	if !strings.Contains(reqA.Messages[0].Content, `"field":"residence"`) {
		t.Fatalf("static portrait_fields must be hoisted into system prompt: %q", reqA.Messages[0].Content)
	}
	if !strings.Contains(reqA.Messages[1].Content, `"known_portrait"`) || !strings.Contains(reqA.Messages[1].Content, "住在杭州") {
		t.Fatalf("known portrait missing from payload: %q", reqA.Messages[1].Content)
	}
	if tokens := llm.EstimateMessageTokens(reqA.Messages[0]); tokens < 1024 {
		t.Fatalf("hoisted static system prompt tokens = %d, want >= 1024 for prefix cache eligibility", tokens)
	}
	if reqA.PromptCacheKey == "" || reqA.PromptCacheKey != reqB.PromptCacheKey {
		t.Fatalf("different groups should share memory_extract cache key: A=%q B=%q", reqA.PromptCacheKey, reqB.PromptCacheKey)
	}
	userMsg := reqA.Messages[1].Content
	start := strings.Index(userMsg, "{")
	var decoded memoryGatePayload
	if err := json.Unmarshal([]byte(userMsg[start:]), &decoded); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if len(decoded.RecentMessages) > memoryGateRecentMax {
		t.Fatalf("recent_messages len = %d, want <= %d", len(decoded.RecentMessages), memoryGateRecentMax)
	}
}
