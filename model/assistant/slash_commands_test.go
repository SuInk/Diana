// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

func TestSlashCommandsHelpStatusStopCompactBoxAndTask(t *testing.T) {
	ctx := context.Background()
	blocker := &blockingResetTestLLM{started: make(chan struct{})}
	disabled := false
	channel := &recordingChannel{}
	cfg := BotConfig{
		ID:                           "tg-bot",
		Platform:                     PlatformTelegram,
		Enabled:                      true,
		BotAccount:                   "10001",
		OwnerID:                      "owner-1",
		BotReplyLoopDetectionEnabled: &disabled,
	}
	runtime := NewRuntime(cfg, channel, newCommandPluginManager(NewPlatformInterfacePlugin(), NewStickerPlugin()), nil, nil, nil, func() (LLMProvider, error) {
		return blocker, nil
	})
	runtime.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})

	groupBase := MessageEvent{
		Kind:         EventKindGroup,
		Platform:     PlatformTelegram,
		ProfileID:    "tg-bot",
		SelfID:       "10001",
		SelfUsername: "diana_bot",
		GroupID:      "-10077",
		UserID:       "owner-1",
		Time:         time.Now().Unix(),
	}

	// 1. 群里所有已注册 /指令 在未带 @本机 且未引用本机时，一律静默忽略。
	for idx, bare := range []string{"/help", "/status", "/stop", "/compact", "/box reset", "/task", "/model", "/remove", "/recall"} {
		ev := groupBase
		ev.MessageID = fmt.Sprintf("bare-%d", idx)
		ev.RawMessage = bare
		ev.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": bare}}}
		if err := runtime.HandleEvent(ctx, ev); err != nil {
			t.Fatalf("bare %s HandleEvent: %v", bare, err)
		}
	}
	if len(channel.sentSnapshot()) != 0 || len(runtime.contextHistory(groupBase)) != 0 {
		t.Fatalf("bare group slash commands must be silently ignored, sent=%+v history=%+v", channel.sentSnapshot(), runtime.contextHistory(groupBase))
	}

	// 2. /help 与 /status（群聊点名本机）。
	helpEv := groupBase
	helpEv.MessageID = "cmd-help"
	helpEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/help@diana_bot"}}}
	if err := runtime.HandleEvent(ctx, helpEv); err != nil {
		t.Fatalf("/help HandleEvent: %v", err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "/stop") || !strings.Contains(sent[0].Text, "/compact") || !strings.Contains(sent[0].Text, "/bind") {
		t.Fatalf("unexpected /help reply: %+v", sent)
	}

	// 写入 6 条历史，验证 /status 计数与 /compact 压缩（保留尾部，不清空会话）。
	for i := 1; i <= 6; i++ {
		msg := groupBase
		msg.UserID = "member-1"
		msg.MessageID = fmt.Sprintf("h-%d", i)
		msg.Time = time.Now().Unix() + int64(i)
		msg.RawMessage = fmt.Sprintf("第 %d 条聊天内容", i)
		msg.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": msg.RawMessage}}}
		runtime.remember(msg)
	}

	statusEv := groupBase
	statusEv.MessageID = "cmd-status"
	statusEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/status@diana_bot"}}}
	if err := runtime.HandleEvent(ctx, statusEv); err != nil {
		t.Fatalf("/status HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 2 || !strings.Contains(sent[1].Text, "本会话上下文消息：6 条") {
		t.Fatalf("unexpected /status reply: %+v", sent)
	}

	compactEv := groupBase
	compactEv.MessageID = "cmd-compact"
	compactEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/compact@diana_bot"}}}
	if err := runtime.HandleEvent(ctx, compactEv); err != nil {
		t.Fatalf("/compact HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 3 || !strings.Contains(sent[2].Text, "归并 3 条较早消息，保留最近 3 条") {
		t.Fatalf("unexpected /compact reply: %+v", sent)
	}
	if got := runtime.contextHistory(groupBase); len(got) != 3 || got[0].MessageID != "h-4" {
		t.Fatalf("expected kept tail starting at h-4, got %+v", got)
	}
	if summary := runtime.contextSummary(groupBase); !strings.Contains(summary, "第 1 条聊天内容") {
		t.Fatalf("expected compressed summary to retain early message, got %q", summary)
	}

	// 3. /box 参数校验与 /box reset（保留上下文）。
	boxUsageEv := groupBase
	boxUsageEv.MessageID = "cmd-box-usage"
	boxUsageEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/box@diana_bot"}}}
	if err := runtime.HandleEvent(ctx, boxUsageEv); err != nil {
		t.Fatalf("/box usage HandleEvent: %v", err)
	}
	boxResetEv := groupBase
	boxResetEv.MessageID = "cmd-box-reset"
	boxResetEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/box@diana_bot reset"}}}
	if err := runtime.HandleEvent(ctx, boxResetEv); err != nil {
		t.Fatalf("/box reset HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 5 || sent[3].Text != "用法：/box reset" || sent[4].Text != "已重置当前会话的工作区容器，聊天上下文保留。" {
		t.Fatalf("unexpected /box replies: %+v", sent)
	}
	if len(runtime.contextHistory(groupBase)) != 3 {
		t.Fatal("/box reset must preserve session context")
	}

	// 4. /task 列表与取消，以及 /stop 仅中断在途轮次但保留已有上下文。
	session := sessionKey(groupBase)
	subCtx1, subCancel1 := context.WithCancel(ctx)
	defer subCancel1()
	subCtx2, subCancel2 := context.WithCancel(ctx)
	defer subCancel2()
	runtime.subagentMu.Lock()
	runtime.subagentTasks = map[string]activeSubagentTask{
		session + "\x00sub-1": {status: SubagentTaskStatus{ID: "sub-1", Phase: "running", Name: "检索资料", StartedAt: time.Now().Add(-5 * time.Second)}, cancel: subCancel1},
		session + "\x00sub-2": {status: SubagentTaskStatus{ID: "sub-2", Phase: "running", Name: "整理表格", StartedAt: time.Now().Add(-3 * time.Second)}, cancel: subCancel2},
	}
	runtime.subagentMu.Unlock()

	taskListEv := groupBase
	taskListEv.MessageID = "cmd-task-list"
	taskListEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/task@diana_bot"}}}
	if err := runtime.HandleEvent(ctx, taskListEv); err != nil {
		t.Fatalf("/task HandleEvent: %v", err)
	}
	taskCancelOneEv := groupBase
	taskCancelOneEv.MessageID = "cmd-task-cancel-1"
	taskCancelOneEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/task@diana_bot cancel sub-1"}}}
	if err := runtime.HandleEvent(ctx, taskCancelOneEv); err != nil {
		t.Fatalf("/task cancel sub-1 HandleEvent: %v", err)
	}
	if subCtx1.Err() == nil || subCtx2.Err() != nil {
		t.Fatalf("expected only sub-1 cancelled: sub1=%v sub2=%v", subCtx1.Err(), subCtx2.Err())
	}

	// 启动一轮卡住的生成，再用引用本机消息发 /stop 打断，确认旧上下文 3 条仍在。
	botBubble := groupBase
	botBubble.UserID = "10001"
	botBubble.Outbound = true
	botBubble.MessageID = "bot-msg-for-stop"
	botBubble.RawMessage = "上一句回复"
	runtime.remember(botBubble)

	inFlight := groupBase
	inFlight.UserID = "member-1"
	inFlight.MessageID = "in-flight-stop"
	inFlight.ToMe = true
	inFlight.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "慢问题"}}}
	doneCh := make(chan string, 1)
	go func() {
		outcome, _ := runtime.replyAndRecordTurn(ctx, inFlight, "慢问题", "replied")
		doneCh <- outcome
	}()
	select {
	case <-blocker.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight LLM")
	}

	stopEv := groupBase
	stopEv.MessageID = "cmd-stop"
	stopEv.Quoted = &QuotedMessage{MessageID: "bot-msg-for-stop", UserID: "10001", GroupID: groupBase.GroupID}
	stopEv.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/stop"}}}
	if err := runtime.HandleEvent(ctx, stopEv); err != nil {
		t.Fatalf("/stop HandleEvent: %v", err)
	}
	select {
	case outcome := <-doneCh:
		if outcome != "superseded_session_reset" {
			t.Fatalf("expected aborted outcome superseded_session_reset, got %q", outcome)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /stop to abort in-flight turn")
	}
	if subCtx2.Err() == nil {
		t.Fatal("expected /stop to cancel remaining session subagent sub-2")
	}
	if got := len(runtime.contextHistory(groupBase)); got != 4 {
		t.Fatalf("expected /stop to preserve existing 4 context messages (3 + botBubble) without control leak, got %d", got)
	}
	sent = channel.sentSnapshot()
	last := sent[len(sent)-1].Text
	if last != "已中断当前会话正在执行的任务，已有上下文保留。" {
		t.Fatalf("unexpected /stop reply: %q", last)
	}
}

func TestSlashStatusReportsModelCacheAndContextUsage(t *testing.T) {
	ctx := context.Background()
	channel := &recordingChannel{}
	cfg := BotConfig{
		ID:         "onebot-diana",
		Platform:   PlatformOneBotV11,
		Enabled:    true,
		BotAccount: "10000",
		OwnerID:    "10001",
		ModelRoles: map[string]ModelRole{
			llm.GroupChat: {ProfileID: "kimi-prof", Model: "k3"},
		},
	}
	llmStore := &stubLLMProfileStore{
		set: llm.ProfileSet{
			Profiles: []llm.Profile{{
				ID:    "kimi-prof",
				Name:  "kimi",
				Group: "kimi",
				Config: llm.ProviderConfig{
					Provider:            llm.ProviderOpenAICompatible,
					Model:               "k3",
					ContextWindowTokens: 128000,
					MaxContextTokens:    128000,
				},
			}},
		},
	}
	rt := NewRuntime(cfg, channel, newCommandPluginManager(), llmStore, nil, nil, nil)
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})

	ev := MessageEvent{
		Kind:      EventKindPrivate,
		Platform:  PlatformOneBotV11,
		ProfileID: "onebot-diana",
		SelfID:    "10000",
		UserID:    "10001",
		MessageID: "status-1",
		Time:      time.Now().Unix(),
	}
	// 无请求记录时也应展示配置模型和窗口上限，且不再有写死的聊天模式行。
	reply, handled := rt.handleSlashControlCommand(ctx, ev, "/status")
	if !handled {
		t.Fatal("expected /status to be handled")
	}
	for _, want := range []string{
		"当前模型：kimi / k3（本会话尚无请求）",
		"缓存命中率：暂无本会话调用记录",
		"上下文占用：0 / 128000 tokens（尚无本会话请求）",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("/status before request missing %q:\n%s", want, reply)
		}
	}
	if strings.Contains(reply, "聊天模式") {
		t.Fatalf("/status should not show the chat mode line:\n%s", reply)
	}

	// 写入一轮真实主回复用量后，/status 应准确展示模型、缓存命中率与上下文占比。
	key := replySessionKey(ev)
	rt.replyContexts.noteWithModel(
		key,
		llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}},
		llm.Usage{InputTokens: 25600, CachedInputTokens: 24320},
		"openai_compatible",
		"k3",
		128000,
		time.Now(),
	)

	ev2 := ev
	ev2.MessageID = "status-2"
	reply2, handled2 := rt.handleSlashControlCommand(ctx, ev2, "/status")
	if !handled2 {
		t.Fatal("expected second /status to be handled")
	}
	for _, want := range []string{
		"当前模型：kimi / k3",
		"缓存命中率：95.0%（24320 / 25600 tokens）",
		"上下文占用：25600 / 128000 tokens（20.0%）",
	} {
		if !strings.Contains(reply2, want) {
			t.Fatalf("/status after request missing %q:\n%s", want, reply2)
		}
	}
}

type sessionCacheLogWriter struct {
	query applog.SessionCacheQuery
	usage applog.SessionCacheUsage
}

func (w *sessionCacheLogWriter) AppendLog(context.Context, applog.Entry) error { return nil }

func (w *sessionCacheLogWriter) SessionCacheUsage(_ context.Context, q applog.SessionCacheQuery) (applog.SessionCacheUsage, error) {
	w.query = q
	return w.usage, nil
}

type sessionResetHistoryStore struct {
	resetAt time.Time
}

func (sessionResetHistoryStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}

func (sessionResetHistoryStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}

func (s sessionResetHistoryStore) ContextResetAt(context.Context, string) (time.Time, error) {
	return s.resetAt, nil
}

// /status 的缓存命中率照雨夹雪按会话累计：上一轮第一步切到兜底模型冷启动 0%，卡片上
// 仍是本会话累计的命中率；今天 /new 过就从 /new 起算。
func TestSlashStatusCacheRateIsSessionCumulative(t *testing.T) {
	ctx := context.Background()
	cfg := BotConfig{ID: "onebot-diana", Platform: PlatformOneBotV11, Enabled: true, BotAccount: "10000", OwnerID: "10001"}
	rt := NewRuntime(cfg, &recordingChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
	rt.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	logs := &sessionCacheLogWriter{usage: applog.SessionCacheUsage{Calls: 4, InputTokens: 6500, CachedInputTokens: 4400}}
	rt.SetAppLogWriter(logs)
	ev := MessageEvent{
		Kind: EventKindPrivate, Platform: PlatformOneBotV11, ProfileID: "onebot-diana", SelfID: "10000",
		UserID: "10001", MessageID: "status-1", Time: time.Now().Unix(),
	}
	rt.replyContexts.note(replySessionKey(ev), llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}},
		llm.Usage{InputTokens: 1000}, 128000, time.Now())

	reply, _ := rt.handleSlashControlCommand(ctx, ev, "/status")
	if want := "缓存命中率：67.7%（今天 0 点起累计 4 次调用，4400 / 6500 tokens）"; !strings.Contains(reply, want) {
		t.Fatalf("/status missing %q:\n%s", want, reply)
	}
	now := time.Now()
	if logs.query.GroupID != "" || logs.query.UserID != "10001" || logs.query.ProfileID != "onebot-diana" ||
		!logs.query.Since.Equal(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())) {
		t.Fatalf("unexpected query: %+v", logs.query)
	}

	resetAt := now.Add(-time.Second)
	if resetAt.Day() != now.Day() {
		t.Skip("跨零点时 /new 不在今天")
	}
	rt.SetMessageHistoryStore(sessionResetHistoryStore{resetAt: resetAt})
	logs.usage = applog.SessionCacheUsage{}
	ev.MessageID = "status-2"
	reply, _ = rt.handleSlashControlCommand(ctx, ev, "/status")
	if want := "缓存命中率：本会话 /new 后暂无调用记录"; !strings.Contains(reply, want) {
		t.Fatalf("/status missing %q:\n%s", want, reply)
	}
	if !logs.query.Since.Equal(resetAt) {
		t.Fatalf("since = %v, want /new time %v", logs.query.Since, resetAt)
	}
}
