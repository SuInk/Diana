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
	// 接着做的目标沿用原任务号，事件页上还是原来那一行。
	if !ok || goal.Phase != "need_input" || goal.Round != 1 || goal.ID != saved.ID {
		t.Fatalf("接上的目标 = %+v", goal)
	}
	if got := after.only(t); got.ID != saved.ID || got.Kind != persistedKindGoal {
		t.Fatalf("库里的目标 = %+v", got)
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

// 照 Codex：已有目标在做时再设新目标，先让人选；replace 换掉从头做，edit 改目标保留进度，
// keep 保留旧的。
func TestSlashGoalOffersChoiceWhenGoalRunning(t *testing.T) {
	runtime, _, event := goalTestRuntime(nil)
	ctx := context.Background()
	block := func(ctx context.Context, state backgroundAgentState) (string, error) {
		if state.Round == 1 {
			return "【进度】做了一点", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	}
	first, err := runtime.startGoal(ctx, event, "整理周报", 0, block, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		state, ok := runtime.currentGoal(event)
		return ok && state.Round == 2
	})
	offer := runtime.runSlashGoal(ctx, event, "整理月报")
	for _, want := range []string{"已经有一个目标在做", "整理周报", "整理月报", "/goal replace", "/goal edit", "/goal keep"} {
		if !strings.Contains(offer, want) {
			t.Fatalf("选择提示缺 %q：%q", want, offer)
		}
	}
	if got := runtime.runSlashGoal(ctx, event, "keep"); !strings.Contains(got, "保留当前目标") {
		t.Fatalf("/goal keep = %q", got)
	}
	if got := runtime.runSlashGoal(ctx, event, "replace"); !strings.Contains(got, "没有待选") {
		t.Fatalf("keep 之后 replace = %q", got)
	}

	// edit：用暂存的新目标改，进度留着。
	runtime.runSlashGoal(ctx, event, "整理月报")
	if got := runtime.runSlashGoal(ctx, event, "edit"); !strings.Contains(got, "已改目标") {
		t.Fatalf("/goal edit = %q", got)
	}
	state, _ := runtime.currentGoal(event)
	if state.ID != first || state.Goal != "整理月报" || state.Round != 2 {
		t.Fatalf("edit 后 = %+v", state)
	}

	// replace：旧目标结束，新目标从头做。
	runtime.runSlashGoal(ctx, event, "整理年报")
	if got := runtime.runSlashGoal(ctx, event, "replace"); !strings.Contains(got, "已设目标") {
		t.Fatalf("/goal replace = %q", got)
	}
	current, _ := runtime.currentGoal(event)
	if current.ID == first || current.Goal != "整理年报" {
		t.Fatalf("replace 后 = %+v", current)
	}
	for _, s := range runtime.backgroundAgentsFor(event) {
		if s.ID == first && s.Phase != "cancelled" {
			t.Fatalf("旧目标没结束：%+v", s)
		}
	}
	runtime.runSlashGoal(ctx, event, "clear")
}

// 等回答不设时限：一直等到回答或被取消。
func TestBackgroundAgentWaitsForInputWithoutDeadline(t *testing.T) {
	runtime, _, event := backgroundTestRuntime()
	state := &backgroundAgentState{wakeCh: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- runtime.waitForBackgroundInput(ctx, state) }()
	select {
	case <-done:
		t.Fatal("没回答也没取消就不等了")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if <-done {
		t.Fatal("取消后应返回 false")
	}
	_ = event
}

// 运行时停了（重启、改连接参数）不算取消：后台脚本挂起、不回报，库里留着；新进程用
// 同一个任务号、同一条触发消息把脚本整段重跑，跑完照常回报。
func TestBackgroundJobSuspendsOnStopAndResumesWithSameID(t *testing.T) {
	before := &goalMemoryStore{}
	runtimeA, channelA, event := goalTestRuntime(before)
	rootCtx, stop := context.WithCancel(context.Background())
	runtimeA.mu.Lock()
	runtimeA.runCtx = rootCtx
	runtimeA.mu.Unlock()

	started := make(chan struct{})
	blocking := func(ctx context.Context, _ backgroundAgentState) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	handoff := func(_ context.Context, _ backgroundAgentState, phase, body string) (string, error) {
		return "回报：" + phase + " " + body, nil
	}
	id, err := runtimeA.startBackgroundJob(context.Background(), event, "等实验跑完", `return 1;`, blocking, handoff)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	saved := before.only(t)
	if saved.ID != id || saved.Kind != persistedKindJob || saved.Goal != `return 1;` {
		t.Fatalf("落库的 job = %+v", saved)
	}

	stop()
	waitForCondition(t, 2*time.Second, func() bool {
		runtimeA.subagentMu.Lock()
		defer runtimeA.subagentMu.Unlock()
		return runtimeA.backgroundAgents[id].suspended
	})
	if got := before.only(t); got.ID != id || backgroundAgentFinished(got.Phase) {
		t.Fatalf("停机后 job 不该收尾：%+v", got)
	}
	if text := sentText(channelA); text != "" {
		t.Fatalf("停机不该回报：%q", text)
	}

	after := &goalMemoryStore{goals: map[string]GoalSnapshot{saved.ID: saved}}
	runtimeB, channelB, _ := goalTestRuntime(after)
	var reran string
	done := func(_ context.Context, state backgroundAgentState) (string, error) {
		reran = state.Goal
		return "42", nil
	}
	resumed, err := runtimeB.resumeBackgroundTasks(context.Background(), nil, done, handoff)
	if err != nil || resumed != 1 {
		t.Fatalf("resumed=%d err=%v", resumed, err)
	}
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channelB), "回报：completed 42") })
	if reran != `return 1;` {
		t.Fatalf("重跑的脚本 = %q", reran)
	}
	runtimeB.subagentMu.Lock()
	state, ok := runtimeB.backgroundAgents[id]
	runtimeB.subagentMu.Unlock()
	if !ok || state.ID != id {
		t.Fatalf("接着跑的 job 没沿用任务号 %s", id)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		after.mu.Lock()
		defer after.mu.Unlock()
		return len(after.goals) == 0
	})
}

// 发起人主动取消照常收尾：回报已停止，库里去掉，重启后不再接。
func TestBackgroundJobCancelledByUserIsNotResumed(t *testing.T) {
	store := &goalMemoryStore{}
	runtime, channel, event := goalTestRuntime(store)
	started := make(chan struct{})
	blocking := func(ctx context.Context, _ backgroundAgentState) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	id, err := runtime.startBackgroundJob(context.Background(), event, "等实验跑完", `return 1;`, blocking, func(context.Context, backgroundAgentState, string, string) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	runtime.cancelSessionSubagentTask(event, id)
	waitForCondition(t, 2*time.Second, func() bool { return strings.Contains(sentText(channel), "已停止") })
	waitForCondition(t, 2*time.Second, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.goals) == 0
	})
}
