// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

type goalMemoryStore struct {
	mu    sync.Mutex
	goals map[string]GoalSnapshot
}

func (s *goalMemoryStore) AppendMessageEvent(context.Context, string, MessageEvent) error { return nil }
func (s *goalMemoryStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s *goalMemoryStore) SaveGoalStates(_ context.Context, goals map[string]GoalSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.goals = goals
	return nil
}

func (s *goalMemoryStore) LoadGoalStates(context.Context) (map[string]GoalSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]GoalSnapshot, len(s.goals))
	for id, goal := range s.goals {
		out[id] = goal
	}
	return out, nil
}

func (s *goalMemoryStore) only(t *testing.T) GoalSnapshot {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.goals) != 1 {
		t.Fatalf("库里的目标 = %+v", s.goals)
	}
	for _, goal := range s.goals {
		return goal
	}
	return GoalSnapshot{}
}

func goalTestRuntime(store *goalMemoryStore) (*Runtime, *concurrentRecordingChannel, MessageEvent) {
	channel := &concurrentRecordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", AdminIDs: []string{"10001"}}, channel, NewPluginManager(), nil, nil, nil, nil)
	if store != nil {
		runtime.SetMessageHistoryStore(store)
	}
	return runtime, channel, MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "message-1"}
}

// 照 Codex 把目标存进库：停机前在等回答的目标，重启后接着等；回答到了就带着之前的
// 记录、轮数和 token 用量往下做。
func TestGoalSurvivesRestartWhileWaitingForInput(t *testing.T) {
	before := &goalMemoryStore{}
	runtimeA, _, event := goalTestRuntime(before)
	ctx := context.Background()
	runA := func(_ context.Context, state backgroundAgentState) (string, error) {
		runtimeA.addBackgroundAgentTokens(state.ID, 300)
		return "【提问】周报放在哪个目录？", nil
	}
	if _, err := runtimeA.startGoal(ctx, event, "把周报整理成表格", 5000, runA, nil); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		before.mu.Lock()
		defer before.mu.Unlock()
		for _, goal := range before.goals {
			return goal.Phase == "need_input"
		}
		return false
	})
	saved := before.only(t)
	if saved.Round != 1 || saved.TokensUsed != 300 || saved.TokenBudget != 5000 || saved.PendingQuestion == "" {
		t.Fatalf("落库的目标 = %+v", saved)
	}
	t.Cleanup(func() { runtimeA.cancelSessionSubagentTask(event, saved.ID) })

	// 重启：新进程读另一份库副本，旧进程的收尾不会干扰。
	after := &goalMemoryStore{goals: map[string]GoalSnapshot{saved.ID: saved}}
	runtimeB, channelB, _ := goalTestRuntime(after)
	var request string
	runB := func(_ context.Context, state backgroundAgentState) (string, error) {
		request = renderBackgroundAgentRequest(state, time.UTC)
		return "【完成】表格做好了", nil
	}
	resumed, err := runtimeB.resumeGoals(ctx, runB, nil)
	if err != nil || resumed != 1 {
		t.Fatalf("resumed=%d err=%v", resumed, err)
	}
	goal, ok := runtimeB.currentGoal(event)
	if !ok || goal.Phase != "need_input" || goal.Round != 1 || goal.ID == saved.ID {
		t.Fatalf("接上的目标 = %+v", goal)
	}
	if got := after.only(t); got.ID != goal.ID {
		t.Fatalf("库里没换成新 ID：%+v", got)
	}
	if _, err := runtimeB.sendBackgroundAgentMessage(event, goal.ID, "在 docs/weekly 下"); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channelB), "表格做好了") })
	for _, want := range []string{"把周报整理成表格", "第 2 轮", "周报放在哪个目录", "在 docs/weekly 下", "已用 300"} {
		if !strings.Contains(request, want) {
			t.Fatalf("接着做的请求缺 %q：%q", want, request)
		}
	}
	waitForCondition(t, 2*time.Second, func() bool {
		after.mu.Lock()
		defer after.mu.Unlock()
		return len(after.goals) == 0
	})
}

// 停机时正在跑的那一轮没跑完，接上后重跑这一轮；做完的目标不再接。
func TestResumeGoalsRerunsInterruptedRound(t *testing.T) {
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "message-1"}
	store := &goalMemoryStore{goals: map[string]GoalSnapshot{
		"old-running": {ID: "old-running", Goal: "整理周报", Event: event, Round: 3, Phase: "running", Notes: []string{"列好待办", "整理了一半"}, StartedAt: time.Now().Add(-time.Hour).UnixNano()},
		"old-done":    {ID: "old-done", Goal: "早做完了", Event: MessageEvent{Kind: EventKindPrivate, UserID: "10002"}, Round: 2, Phase: "completed"},
	}}
	runtime, channel, _ := goalTestRuntime(store)
	rounds := make(chan int, 4)
	run := func(_ context.Context, state backgroundAgentState) (string, error) {
		rounds <- state.Round
		return "【完成】整理完了", nil
	}
	resumed, err := runtime.resumeGoals(context.Background(), run, nil)
	if err != nil || resumed != 1 {
		t.Fatalf("resumed=%d err=%v", resumed, err)
	}
	if got := <-rounds; got != 3 {
		t.Fatalf("接上后跑的是第 %d 轮，应重跑第 3 轮", got)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channel), "整理完了") })
}

// 照 Codex 的 /goal edit：改目标不丢进度，下一轮写明目标已改、以新的为准；
// 在等回答的目标改完直接接着做。
func TestSlashGoalEdit(t *testing.T) {
	store := &goalMemoryStore{}
	runtime, channel, event := goalTestRuntime(store)
	ctx := context.Background()
	var request string
	run := func(_ context.Context, state backgroundAgentState) (string, error) {
		if state.Round == 1 {
			return "【提问】只要本月的吗？", nil
		}
		request = renderBackgroundAgentRequest(state, time.UTC)
		return "【完成】按新目标做好了", nil
	}
	if got := runtime.runSlashGoal(ctx, event, "edit 随便"); !strings.Contains(got, "没有在做的目标") {
		t.Fatalf("没有目标时 edit = %q", got)
	}
	if _, err := runtime.startGoal(ctx, event, "把周报整理成表格", 0, run, nil); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		state, ok := runtime.currentGoal(event)
		return ok && state.Phase == "need_input"
	})
	if got := runtime.runSlashGoal(ctx, event, "edit"); got != goalCommandUsage {
		t.Fatalf("edit 不带目标 = %q", got)
	}
	member := event
	member.UserID = "10002"
	if got := runtime.runSlashGoal(ctx, member, "edit 改成别的"); !strings.Contains(got, "权限不足") {
		t.Fatalf("非管理员改目标 = %q", got)
	}
	if got := runtime.runSlashGoal(ctx, event, "edit 把今年全部周报整理成表格"); !strings.Contains(got, "已改目标") {
		t.Fatalf("/goal edit = %q", got)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channel), "按新目标做好了") })
	for _, want := range []string{"目标：把今年全部周报整理成表格", "第 1 轮后改了目标", "只要本月的吗"} {
		if !strings.Contains(request, want) {
			t.Fatalf("改目标后的请求缺 %q：%q", want, request)
		}
	}
	if strings.Contains(request, "目标：把周报整理成表格") {
		t.Fatalf("请求里还是旧目标：%q", request)
	}
}
