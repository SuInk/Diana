package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type resetHistoryTestStore struct {
	*memoryMessageHistoryStore
	offsets  map[string]int
	resetErr error
}

func (s *resetHistoryTestStore) ResetContextHistory(_ context.Context, session string, _ time.Time) error {
	if s.resetErr != nil {
		return s.resetErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offsets == nil {
		s.offsets = map[string]int{}
	}
	s.offsets[session] = len(s.events[session])
	return nil
}
func (s *resetHistoryTestStore) ListContextMessageEvents(_ context.Context, session string, limit int) ([]MessageEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	events := s.events[session][s.offsets[session]:]
	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return append([]MessageEvent(nil), events...), nil
}

func TestContextResetExcludesPersistentHistoryFromBothPromptPaths(t *testing.T) {
	store := &resetHistoryTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), offsets: map[string]int{}}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, ProfileID: "bot", GroupID: "one", UserID: "owner", MessageID: "old", Time: time.Now().Unix(), RawMessage: "旧话题"}
	other := event
	other.GroupID = "two"
	runtime.remember(event)
	runtime.remember(other)
	session := sessionKey(event)
	runtime.contextSummaries[session] = "旧摘要"
	runtime.agentCarryovers = map[string]agentRunCarryover{agentCarryoverKey(event): {entries: []string{"旧任务"}, at: time.Now()}}
	runtime.beginReplyTurn(event, time.Now())
	command := event
	command.MessageID = "reset"
	command.SelfUsername = "diana_bot"
	reply, handled := runtime.handleSlashControlCommand(context.Background(), command, "/new@diana_bot")
	if !handled || !strings.Contains(reply, "已开启新会话") {
		t.Fatalf("reply=%q handled=%v", reply, handled)
	}
	if runtime.contextSummary(event) != "" {
		t.Fatal("old summary retained")
	}
	if _, ok := runtime.agentCarryoverMessage(event); ok {
		t.Fatal("old agent task retained")
	}
	if _, ok := runtime.beginReplyTurn(event, time.Now()); ok {
		t.Fatal("old reply retained")
	}
	for _, restarted := range []bool{false, true} {
		if restarted {
			runtime = NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
			runtime.SetMessageHistoryStore(store)
		}
		if got := runtime.contextHistory(command); len(got) != 0 {
			t.Fatalf("restarted=%v recent=%v", restarted, got)
		}
		if got := runtime.promptContextHistory(command, runtime.ProfileConfig("")); len(got) != 0 {
			t.Fatalf("restarted=%v prompt=%v", restarted, got)
		}
		if got := runtime.contextHistory(other); len(got) != 1 {
			t.Fatalf("other session lost: %v", got)
		}
	}
	if len(store.events[session]) != 1 {
		t.Fatal("archive deleted")
	}
	next := event
	next.MessageID = "new"
	next.RawMessage = "新话题"
	runtime.remember(next)
	if got := runtime.contextHistory(command); len(got) != 1 || got[0].MessageID != "new" {
		t.Fatalf("new recent=%v", got)
	}
	if got := runtime.promptContextHistory(command, runtime.ProfileConfig("")); len(got) != 1 || got[0].MessageID != "new" {
		t.Fatalf("new prompt=%v", got)
	}
}

func TestContextResetFailureDoesNotClaimSuccessOrClearMemory(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
	store := &resetHistoryTestStore{memoryMessageHistoryStore: newMemoryMessageHistoryStore(), resetErr: errors.New("write failed")}
	runtime.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "owner", MessageID: "old", RawMessage: "保留"}
	runtime.remember(event)
	reply, handled := runtime.handleSlashControlCommand(context.Background(), event, "/new")
	if !handled || !strings.Contains(reply, "失败") {
		t.Fatalf("reply=%q", reply)
	}
	if len(runtime.history[sessionKey(event)]) != 1 {
		t.Fatal("memory cleared after failed durable reset")
	}
	stranger := event
	stranger.MessageID = "stranger-new"
	stranger.UserID = "stranger"
	if reply, handled := runtime.handleSlashControlCommand(context.Background(), stranger, "/new"); !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("non-owner reset reply=%q handled=%v", reply, handled)
	}
	if len(runtime.history[sessionKey(event)]) != 1 {
		t.Fatal("non-owner reset cleared memory")
	}
}

func TestContextResetGroupCommandRequiresAddressingSelf(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "owner", BotAccount: "42"}, nilChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "one", UserID: "owner", SelfID: "42", SelfUsername: "diana_bot"}
	if runtime.shouldHandleChatTrigger(event, "/new") {
		t.Fatal("bare group /new must not trigger")
	}
	if !runtime.shouldHandleChatTrigger(event, "/new@diana_bot") {
		t.Fatal("addressed group /new@diana_bot did not trigger")
	}
}

func TestContextResetChecksCurrentProfileOwner(t *testing.T) {
	runtime := NewRuntime(BotConfig{OwnerID: "default-owner"}, nilChannel{}, newCommandPluginManager(), nil, nil, nil, nil)
	runtime.profileConfigs = map[string]BotConfig{"other": {OwnerID: "profile-owner"}}
	event := MessageEvent{Kind: EventKindPrivate, ProfileID: "other", MessageID: "m1", UserID: "default-owner"}
	if reply, handled := runtime.handleSlashControlCommand(context.Background(), event, "/new"); !handled || !strings.Contains(reply, "权限不足") {
		t.Fatalf("default profile owner must not reset another profile: reply=%q handled=%v", reply, handled)
	}
	event.MessageID = "m2"
	event.UserID = "profile-owner"
	if reply, handled := runtime.handleSlashControlCommand(context.Background(), event, "/new"); !handled || !strings.Contains(reply, "已开启新会话") {
		t.Fatalf("profile owner reset: %q handled=%v", reply, handled)
	}
}

type blockingResetTestLLM struct {
	started chan struct{}
	once    sync.Once
}

func (p *blockingResetTestLLM) Generate(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestNewSessionControlCommandAuthEpochTargetAndZeroContextLeak(t *testing.T) {
	ctx := context.Background()
	store := &resetHistoryTestStore{
		memoryMessageHistoryStore: newMemoryMessageHistoryStore(),
		offsets:                   map[string]int{},
	}
	channel := &recordingChannel{}
	cfg := BotConfig{
		ID:         "tg-bot",
		Platform:   PlatformTelegram,
		Enabled:    true,
		BotAccount: "10001",
		OwnerID:    "owner-1",
	}
	runtime := NewRuntime(cfg, channel, newCommandPluginManager(), nil, nil, nil, nil)
	runtime.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	runtime.SetMessageHistoryStore(store)

	seed := MessageEvent{
		Kind:         EventKindGroup,
		Platform:     PlatformTelegram,
		ProfileID:    "tg-bot",
		SelfID:       "10001",
		SelfUsername: "diana_bot",
		GroupID:      "-10088",
		UserID:       "member-1",
		MessageID:    "m-seed",
		Time:         time.Now().Unix(),
		RawMessage:   "上一轮聊的话题",
		Segments:     []MessageSegment{{Type: "text", Data: map[string]string{"text": "上一轮聊的话题"}}},
	}
	runtime.remember(seed)

	// 1. 群聊里单独发 /new（包括管理员和非管理员）、/new@other_bot、@other /new 一律静默忽略：
	// 不重置、不回“权限不足”、不进上下文、也不触发回复。
	bareMember := seed
	bareMember.UserID = "member-1"
	bareMember.MessageID = "m-bare-member"
	bareMember.RawMessage = "/new"
	bareMember.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new"}}}
	if err := runtime.HandleEvent(ctx, bareMember); err != nil {
		t.Fatalf("bare group /new (member) HandleEvent: %v", err)
	}
	bareOwner := seed
	bareOwner.UserID = "owner-1"
	bareOwner.MessageID = "m-bare-owner"
	bareOwner.RawMessage = "/new"
	bareOwner.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new"}}}
	if err := runtime.HandleEvent(ctx, bareOwner); err != nil {
		t.Fatalf("bare group /new (owner) HandleEvent: %v", err)
	}
	otherTarget := seed
	otherTarget.MessageID = "m-other-tg"
	otherTarget.RawMessage = "/new@other_bot"
	otherTarget.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@other_bot"}}}
	otherTarget.MentionTargets = []MessageMention{{Username: "other_bot", Target: "other"}}
	if err := runtime.HandleEvent(ctx, otherTarget); err != nil {
		t.Fatalf("/new@other_bot HandleEvent: %v", err)
	}
	otherOneBot := seed
	otherOneBot.MessageID = "m-other-qq"
	otherOneBot.Segments = []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "99999"}},
		{Type: "text", Data: map[string]string{"text": " /new"}},
	}
	if err := runtime.HandleEvent(ctx, otherOneBot); err != nil {
		t.Fatalf("@other /new HandleEvent: %v", err)
	}
	// 引用群里别人/别的机器人的消息发单独 /new 也必须忽略。
	quoteOther := seed
	quoteOther.UserID = "owner-1"
	quoteOther.MessageID = "m-quote-other"
	quoteOther.RawMessage = "/new"
	quoteOther.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new"}}}
	quoteOther.Quoted = &QuotedMessage{MessageID: "other-msg", UserID: "99999", GroupID: seed.GroupID}
	if err := runtime.HandleEvent(ctx, quoteOther); err != nil {
		t.Fatalf("quote other /new HandleEvent: %v", err)
	}

	// 2. 编辑过的 /new 与其他机器人发的 /new@diana_bot 一律忽略。
	editedCmd := seed
	editedCmd.UserID = "owner-1"
	editedCmd.MessageID = "m-edited"
	editedCmd.Edited = true
	editedCmd.RawMessage = "/new@diana_bot"
	editedCmd.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot"}}}
	editedCmd.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "10001", Target: "self"}}
	if parsed, ok := runtime.parseSlashControlCommand(editedCmd, ""); ok {
		t.Fatalf("edited /new must be ignored, got %+v", parsed)
	}
	botCmd := seed
	botCmd.UserID = "owner-1"
	botCmd.SenderIsBot = true
	botCmd.MessageID = "m-bot"
	botCmd.RawMessage = "/new@diana_bot"
	botCmd.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot"}}}
	botCmd.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "10001", Target: "self"}}
	if err := runtime.HandleEvent(ctx, botCmd); err != nil {
		t.Fatalf("bot /new HandleEvent: %v", err)
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("ignored commands must not send replies, got %d", got)
	}
	if got := runtime.contextHistory(seed); len(got) != 1 || got[0].MessageID != "m-seed" {
		t.Fatalf("ignored /new variants must neither reset nor enter context, got %+v", got)
	}

	// 3. 普通群成员点名本机发 /new@diana_bot 返回“权限不足”，不清空上下文，且控制指令与回执都不进上下文。
	unauth := seed
	unauth.UserID = "member-1"
	unauth.MessageID = "m-unauth"
	unauth.RawMessage = "/new@diana_bot"
	unauth.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot"}}}
	unauth.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "10001", Target: "self"}}
	if err := runtime.HandleEvent(ctx, unauth); err != nil {
		t.Fatalf("unauthorized /new@diana_bot HandleEvent: %v", err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].Text != "权限不足：此操作仅限主人。" {
		t.Fatalf("expected owner-only permission denied reply, got %+v", sent)
	}
	if got := runtime.contextHistory(seed); len(got) != 1 || got[0].MessageID != "m-seed" {
		t.Fatalf("unauthorized /new must neither reset nor enter context, got %+v", got)
	}

	// 4. 管理员在群里发 /new@diana_bot extra 返回“用法：/new”，不重置上下文，也不污染上下文。
	badUsage := seed
	badUsage.UserID = "owner-1"
	badUsage.MessageID = "m-usage"
	badUsage.RawMessage = "/new@diana_bot extra"
	badUsage.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot extra"}}}
	badUsage.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "10001", Target: "self"}}
	if err := runtime.HandleEvent(ctx, badUsage); err != nil {
		t.Fatalf("usage /new HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 2 || sent[1].Text != "用法：/new" {
		t.Fatalf("expected usage reply, got %+v", sent)
	}
	if got := runtime.contextHistory(seed); len(got) != 1 || got[0].MessageID != "m-seed" {
		t.Fatalf("usage /new must neither reset nor enter context, got %+v", got)
	}

	// 5. 主人发 /new@diana_bot 成功开启新会话，且重复投递同一 message_id 不会重复回执。
	ownerNew1 := seed
	ownerNew1.UserID = "owner-1"
	ownerNew1.MessageID = "m-new-1"
	ownerNew1.RawMessage = "/new@diana_bot"
	ownerNew1.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot"}}}
	ownerNew1.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "10001", Target: "self"}}
	if err := runtime.HandleEvent(ctx, ownerNew1); err != nil {
		t.Fatalf("owner /new@diana_bot HandleEvent: %v", err)
	}
	if err := runtime.HandleEvent(ctx, ownerNew1); err != nil {
		t.Fatalf("duplicate /new HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 3 || sent[2].Text != "已开启新会话，当前上下文已清空。" {
		t.Fatalf("expected new session reply once, got %+v", sent)
	}

	// 模拟接入端把机器人刚发出的控制回执回推给 observeSelfMessage，验证仍被拦在上下文外。
	runtime.markConsumedControlMessageID(sessionKey(seed), "echo-out-1")
	selfEcho := seed
	selfEcho.UserID = "10001"
	selfEcho.MessageID = "echo-out-1"
	selfEcho.RawMessage = "已开启新会话，当前上下文已清空。"
	selfEcho.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "已开启新会话，当前上下文已清空。"}}}
	runtime.observeSelfMessage(ctx, selfEcho)

	if got := runtime.contextHistory(seed); len(got) != 0 {
		t.Fatalf("expected completely clean context after /new (zero control leak), got %+v", got)
	}
	if got := runtime.promptContextHistory(seed, runtime.effectiveConfigForEvent(seed)); len(got) != 0 {
		t.Fatalf("expected completely clean prompt history after /new, got %+v", got)
	}

	// 6. OneBot 形式 @本机 /NEW 再次重置。
	midMsg := seed
	midMsg.MessageID = "m-mid"
	midMsg.RawMessage = "第二轮消息"
	runtime.remember(midMsg)
	ownerNew2 := seed
	ownerNew2.UserID = "owner-1"
	ownerNew2.MessageID = "m-new-2"
	ownerNew2.Segments = []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": "10001"}},
		{Type: "text", Data: map[string]string{"text": " /NEW"}},
	}
	if err := runtime.HandleEvent(ctx, ownerNew2); err != nil {
		t.Fatalf("owner @self /NEW HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 4 || sent[3].Text != "已开启新会话，当前上下文已清空。" || len(runtime.contextHistory(seed)) != 0 {
		t.Fatalf("expected second reset to clear midMsg and reply, got sent=%+v history=%+v", sent, runtime.contextHistory(seed))
	}

	// 6b. 群聊里直接引用本机发过的消息并发送单独 /new（含 OneBot 仅带 reply 段、需反查历史的情况），同样可触发重置。
	botMsg := seed
	botMsg.UserID = "10001"
	botMsg.Outbound = true
	botMsg.MessageID = "bot-reply-99"
	botMsg.RawMessage = "我是机器人上一条回复"
	botMsg.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "我是机器人上一条回复"}}}
	runtime.remember(botMsg)

	ownerQuoteBot := seed
	ownerQuoteBot.UserID = "owner-1"
	ownerQuoteBot.MessageID = "m-quote-self"
	ownerQuoteBot.Segments = []MessageSegment{
		{Type: "reply", Data: map[string]string{"id": "bot-reply-99"}},
		{Type: "text", Data: map[string]string{"text": "/new"}},
	}
	if err := runtime.HandleEvent(ctx, ownerQuoteBot); err != nil {
		t.Fatalf("owner quote bot /new HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 5 || sent[4].Text != "已开启新会话，当前上下文已清空。" || len(runtime.contextHistory(seed)) != 0 {
		t.Fatalf("expected quote-bot /new to clear botMsg and reply, got sent=%+v history=%+v", sent, runtime.contextHistory(seed))
	}

	// 7. 私聊场景下主人直接发 /new（无需 @本机）正常重置。
	privCmd := MessageEvent{
		Kind:       EventKindPrivate,
		Platform:   PlatformTelegram,
		ProfileID:  "tg-bot",
		SelfID:     "10001",
		UserID:     "owner-1",
		MessageID:  "m-priv-new",
		Time:       time.Now().Unix(),
		RawMessage: "/new",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new"}}},
	}
	if err := runtime.HandleEvent(ctx, privCmd); err != nil {
		t.Fatalf("private owner /new HandleEvent: %v", err)
	}
	sent = channel.sentSnapshot()
	if len(sent) != 6 || sent[5].Text != "已开启新会话，当前上下文已清空。" {
		t.Fatalf("expected private /new reply, got %+v", sent)
	}
}

func TestNewSessionControlAbortsInFlightTurnSubagentAndPendingQueues(t *testing.T) {
	ctx := context.Background()
	blocker := &blockingResetTestLLM{started: make(chan struct{})}
	disabled := false
	channel := &recordingChannel{}
	cfg := BotConfig{
		ID:                           "bot",
		Platform:                     PlatformTelegram,
		Enabled:                      true,
		BotAccount:                   "42",
		OwnerID:                      "owner",
		BotReplyLoopDetectionEnabled: &disabled,
	}
	runtime := NewRuntime(cfg, channel, newCommandPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return blocker, nil
	})
	runtime.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})

	inFlight := MessageEvent{
		Kind:      EventKindGroup,
		Platform:  PlatformTelegram,
		ProfileID: "bot",
		SelfID:    "42",
		GroupID:   "-10099",
		UserID:    "member",
		MessageID: "in-flight-1",
		Time:      time.Now().Unix(),
		ToMe:      true,
		Segments:  []MessageSegment{{Type: "text", Data: map[string]string{"text": "写一篇很长的分析"}}},
	}
	session := sessionKey(inFlight)

	// 预置后台运行中与排队中的子代理任务、积压消息、接话防抖定时器。
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	runtime.subagentMu.Lock()
	runtime.subagentTasks = map[string]activeSubagentTask{
		session + "\x00running": {status: SubagentTaskStatus{ID: "running"}, cancel: subCancel},
		session + "\x00queued":  {status: SubagentTaskStatus{ID: "queued"}, cancel: nil},
		"other:group:1\x00keep": {status: SubagentTaskStatus{ID: "keep"}, cancel: nil},
	}
	runtime.subagentMu.Unlock()

	runtime.backlogMu.Lock()
	runtime.backlogMessages = map[string][]backlogMessage{
		session: {{proactiveReplyCandidate: proactiveReplyCandidate{Event: inFlight, Text: "积压旧消息"}}},
	}
	runtime.backlogMu.Unlock()

	parkTimer := time.NewTimer(time.Hour)
	defer parkTimer.Stop()
	runtime.routeParkMu.Lock()
	runtime.routeParks = map[string]*proactiveRoutePark{
		proactiveRouteParkKey(inFlight): {items: []proactiveReplyCandidate{{Event: inFlight}}, timer: parkTimer},
	}
	runtime.routeParkMu.Unlock()

	type turnResult struct {
		outcome string
		err     error
	}
	doneCh := make(chan turnResult, 1)
	go func() {
		outcome, err := runtime.replyAndRecordTurn(ctx, inFlight, "写一篇很长的分析", "replied")
		doneCh <- turnResult{outcome: outcome, err: err}
	}()

	select {
	case <-blocker.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight LLM turn to start")
	}

	resetCmd := inFlight
	resetCmd.SelfUsername = "diana_bot"
	resetCmd.UserID = "owner"
	resetCmd.MessageID = "cmd-new"
	resetCmd.RawMessage = "/new@diana_bot"
	resetCmd.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "/new@diana_bot"}}}
	resetCmd.MentionTargets = []MessageMention{{Username: "diana_bot", UserID: "42", Target: "self"}}
	if err := runtime.HandleEvent(ctx, resetCmd); err != nil {
		t.Fatalf("/new HandleEvent failed: %v", err)
	}

	select {
	case res := <-doneCh:
		if res.err != nil || res.outcome != "superseded_session_reset" {
			t.Fatalf("expected aborted turn to finish cleanly with superseded_session_reset, got outcome=%q err=%v", res.outcome, res.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /new to abort in-flight turn")
	}

	if subCtx.Err() == nil {
		t.Fatal("expected running session subagent context to be cancelled")
	}
	runtime.subagentMu.Lock()
	_, queuedRemains := runtime.subagentTasks[session+"\x00queued"]
	_, otherRemains := runtime.subagentTasks["other:group:1\x00keep"]
	runtime.subagentMu.Unlock()
	if queuedRemains || !otherRemains {
		t.Fatalf("subagent queue cleanup mismatch: queuedRemains=%v otherRemains=%v", queuedRemains, otherRemains)
	}

	runtime.backlogMu.Lock()
	backlogLeft := len(runtime.backlogMessages[session])
	runtime.backlogMu.Unlock()
	if backlogLeft != 0 {
		t.Fatalf("expected session backlog to be cleared, got %d", backlogLeft)
	}
	runtime.routeParkMu.Lock()
	_, parkLeft := runtime.routeParks[proactiveRouteParkKey(inFlight)]
	runtime.routeParkMu.Unlock()
	if parkLeft {
		t.Fatal("expected proactive route park for session to be cleared")
	}

	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].Text != "已开启新会话，当前上下文已清空。" {
		t.Fatalf("expected only /new reply without stale pre-reset output, got %+v", sent)
	}

	// 验证并发重置 busy 保护与 stopping 保护。
	runtime.sessionControlMu.Lock()
	runtime.sessionResetting = map[string]bool{session: true}
	runtime.sessionControlMu.Unlock()
	busyCmd := resetCmd
	busyCmd.MessageID = "cmd-busy"
	if reply, handled := runtime.handleSlashControlCommand(ctx, busyCmd, "/new@diana_bot"); !handled || reply != "正在重置会话，请稍候。" {
		t.Fatalf("expected busy guard reply, got reply=%q handled=%v", reply, handled)
	}
	runtime.sessionControlMu.Lock()
	delete(runtime.sessionResetting, session)
	runtime.sessionControlMu.Unlock()

	stopCtx, stopCancel := context.WithCancel(context.Background())
	stopCancel()
	runtime.mu.Lock()
	runtime.runCtx = stopCtx
	runtime.mu.Unlock()
	stopCmd := resetCmd
	stopCmd.MessageID = "cmd-stopping"
	if reply, handled := runtime.handleSlashControlCommand(ctx, stopCmd, "/new@diana_bot"); !handled || reply != "服务正在停止，无法开启新会话。" {
		t.Fatalf("expected stopping guard reply, got reply=%q handled=%v", reply, handled)
	}
}
