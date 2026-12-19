// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

func newRelevanceOnlyRuntime(provider *privateClosingProvider, chatLevel string) *Runtime {
	return NewRuntime(BotConfig{
		BotAccount: "42", OwnerID: "owner", BotReplyLoopDetectionEnabled: boolPointer(false),
		Participation: &ParticipationPreferences{Desire: 100, ChatLevel: chatLevel},
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
}

// routeCalls 跑一次接话评分，返回模型被调用的次数和沉默理由。
func routeCalls(t *testing.T, runtime *Runtime, provider *privateClosingProvider, messageID string) (int, string) {
	t.Helper()
	event := groupPlainEvent("30001", messageID, "那这个怎么弄")
	_, before := provider.counts()
	routed, _, _, _ := runtime.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: event, Text: event.RawMessage}})
	_, after := provider.counts()
	return after - before, routed.routingReason
}

// TestRelevanceOnlyRoutingNeedsRecentBotReply 语义判断下闲聊关时，机器人说话超过
// 30 分钟、之后又过了 3 条消息才不调接话评分；两个条件有一个没到就照常评分。
func TestRelevanceOnlyRoutingNeedsRecentBotReply(t *testing.T) {
	provider := &privateClosingProvider{}
	runtime := newRelevanceOnlyRuntime(provider, "off")
	if calls, reason := routeCalls(t, runtime, provider, "m1"); calls != 0 || !strings.Contains(reason, "30 分钟") {
		t.Fatalf("bot never spoke: calls=%d reason=%q, want no model call", calls, reason)
	}

	// 两小时前说的话，群里一直没人接：后面头 3 条消息还要评分。
	rememberGroupBotReply(runtime, "bot-old", time.Now().Add(-2*time.Hour))
	for i, id := range []string{"q1", "q2", "q3"} {
		if calls, _ := routeCalls(t, runtime, provider, id); calls == 0 {
			t.Fatalf("message %d after a quiet bot reply must still be rated", i+1)
		}
		runtime.remember(groupPlainEvent("30001", id, "那这个怎么弄"))
	}
	if calls, _ := routeCalls(t, runtime, provider, "q4"); calls != 0 {
		t.Fatalf("over 30 minutes and 3 messages since the bot spoke: calls=%d, want no model call", calls)
	}

	// 10 分钟前说的话，中间隔再多条也照常评分。
	rememberGroupBotReply(runtime, "bot-recent", time.Now().Add(-10*time.Minute))
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		runtime.remember(groupPlainEvent("30001", id, "聊别的"))
	}
	if calls, _ := routeCalls(t, runtime, provider, "r5"); calls == 0 {
		t.Fatal("bot spoke 10 minutes ago: the router must still judge follow-up questions")
	}
}

// TestRelevanceOnlyRoutingUsesSentReplyTime 热闹的群里机器人那句可能已被挤出最近历史，
// 回复发出时记下的时间照样能打开窗口。
func TestRelevanceOnlyRoutingUsesSentReplyTime(t *testing.T) {
	provider := &privateClosingProvider{}
	runtime := newRelevanceOnlyRuntime(provider, "off")
	runtime.markGroupReplied(groupPlainEvent("30001", "asked", "在吗"))
	if calls, _ := routeCalls(t, runtime, provider, "m1"); calls == 0 {
		t.Fatal("a reply was just sent in this group: the router must run")
	}

	other := groupPlainEvent("30001", "m2", "那这个怎么弄")
	other.GroupID = "other"
	if !runtime.relevanceOnlyDormant(other, runtime.effectiveConfigForEvent(other), time.Now()) {
		t.Fatal("a reply in one group must not open the window in another")
	}
}

// TestChatEnabledRoutingIgnoresReplyWindow 闲聊开着时每条消息都要评闲聊分，不受窗口限制。
func TestChatEnabledRoutingIgnoresReplyWindow(t *testing.T) {
	provider := &privateClosingProvider{}
	runtime := newRelevanceOnlyRuntime(provider, "low")
	if calls, _ := routeCalls(t, runtime, provider, "m1"); calls == 0 {
		t.Fatal("chat is on: the router must run even though the bot has been quiet")
	}
}

func newMentionFollowupRuntime(provider *privateClosingProvider, prefs ParticipationPreferences) *Runtime {
	prefs.TriggerMode = triggerModeMention
	return NewRuntime(BotConfig{
		BotAccount: "42", OwnerID: "owner", BotReplyLoopDetectionEnabled: boolPointer(false),
		Participation: &prefs,
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
}

// TestMentionOnlyWithoutFollowupNeverRates 仅 @ 和提及没开「回复后继续判断」时，
// 机器人刚说过话也不调接话评分。
func TestMentionOnlyWithoutFollowupNeverRates(t *testing.T) {
	provider := &privateClosingProvider{}
	runtime := newMentionFollowupRuntime(provider, ParticipationPreferences{})
	runtime.markGroupReplied(groupPlainEvent("30001", "asked", "在吗"))
	if calls, reason := routeCalls(t, runtime, provider, "m1"); calls != 0 || !strings.Contains(reason, "仅 @ 和提及") {
		t.Fatalf("calls=%d reason=%q, want no model call", calls, reason)
	}
}

// TestMentionOnlyFollowupRatesWithinWindow 开了之后，机器人说话后设定的分钟数内、
// 或之后头几条消息里照常评分，两个都过了就不调模型；评分只看是不是在跟它说话。
func TestMentionOnlyFollowupRatesWithinWindow(t *testing.T) {
	provider := &privateClosingProvider{}
	runtime := newMentionFollowupRuntime(provider, ParticipationPreferences{MentionFollowupEnabled: true, MentionFollowupMinutes: 5, MentionFollowupMessages: 2})
	if calls, _ := routeCalls(t, runtime, provider, "m1"); calls != 0 {
		t.Fatalf("bot never spoke: calls=%d, want no model call", calls)
	}

	rememberGroupBotReply(runtime, "bot-old", time.Now().Add(-time.Hour))
	for i, id := range []string{"q1", "q2"} {
		calls, reason := routeCalls(t, runtime, provider, id)
		if calls == 0 || !strings.Contains(reason, "继续判断") {
			t.Fatalf("message %d after the bot spoke: calls=%d reason=%q, want rated", i+1, calls, reason)
		}
		runtime.remember(groupPlainEvent("30001", id, "那这个怎么弄"))
	}
	if calls, _ := routeCalls(t, runtime, provider, "q3"); calls != 0 {
		t.Fatalf("over 5 minutes and 2 messages: calls=%d, want no model call", calls)
	}

	rememberGroupBotReply(runtime, "bot-recent", time.Now().Add(-3*time.Minute))
	for _, id := range []string{"r1", "r2", "r3"} {
		runtime.remember(groupPlainEvent("30001", id, "聊别的"))
	}
	if calls, _ := routeCalls(t, runtime, provider, "r4"); calls == 0 {
		t.Fatal("bot spoke 3 minutes ago: the router must still judge")
	}
}

func TestMentionFollowupWindowDefaults(t *testing.T) {
	window, messages, ok := ParticipationPreferences{TriggerMode: triggerModeMention, MentionFollowupEnabled: true}.mentionFollowupWindow()
	if !ok || window != relevanceOnlyActiveWindow || messages != relevanceOnlyFollowupMessages {
		t.Fatalf("defaults = %v/%d/%t", window, messages, ok)
	}
	if _, _, ok := (ParticipationPreferences{TriggerMode: triggerModeSemantic, MentionFollowupEnabled: true}).mentionFollowupWindow(); ok {
		t.Fatal("only mention mode uses the follow-up window")
	}
}
