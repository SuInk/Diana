// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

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

// 接入口（session_turn_gate.go）的测试，以及以前散在连发交接、追发合并测试里、
// 别的测试还在用的几样辅助。

// burstReplyProvider 记下每一次回复生成的请求，统一回一句固定的话；发送前审核放行。
type burstReplyProvider struct {
	mu       sync.Mutex
	requests []llm.GenerateRequest
}

func (p *burstReplyProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	body := requestText(req)
	if strings.Contains(body, "发送前审核器") {
		return &llm.GenerateResponse{Model: "test", Text: `{"send_confidence":0.99,"account_safe":true,"reason":"ok"}`}, nil
	}
	p.mu.Lock()
	p.requests = append(p.requests, cloneGenerateRequestForTest(req))
	p.mu.Unlock()
	return asSendReply(req, &llm.GenerateResponse{Model: "test", Text: "几条一起回答"}), nil
}

func (p *burstReplyProvider) sawPrompt(parts ...string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, req := range p.requests {
		body := requestText(req)
		matched := true
		for _, part := range parts {
			if !strings.Contains(body, part) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func burstTestRuntime(provider LLMProvider) (*Runtime, *recordingChannel) {
	disabled := false
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{
		BotAccount: "42", GroupTriggers: []string{"Diana"}, BotReplyLoopDetectionEnabled: &disabled,
	}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	return runtime, channel
}

type directReplyMergeProvider struct {
	mu           sync.Mutex
	calls        int
	firstStarted chan struct{}
	releaseFirst chan struct{}
	requests     []llm.GenerateRequest
}

func (p *directReplyMergeProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, "你是机器人回复的发送前审核器") {
			return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
		}
	}
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if call == 1 {
		close(p.firstStarted)
		select {
		case <-p.releaseFirst:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return asSendReply(req, &llm.GenerateResponse{Text: "只回答第一条"}), nil
	}
	return asSendReply(req, &llm.GenerateResponse{Text: "两条一起回答"}), nil
}

func (p *directReplyMergeProvider) requestsSnapshot() []llm.GenerateRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.GenerateRequest(nil), p.requests...)
}

// topicTestProvider 以前还替话题判断器作答；话题判断删了以后只是把主回复转给 base。
type topicTestProvider struct {
	base   *directReplyMergeProvider
	result string
}

func (p *topicTestProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if p.base == nil {
		return asSendReply(req, &llm.GenerateResponse{Text: "收到"}), nil
	}
	return p.base.Generate(ctx, req)
}

func topicTestRuntime(p LLMProvider) *Runtime {
	return NewRuntime(BotConfig{BotAccount: "42"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
}

func voiceEvent(messageID, userID string, at int64, transcript string) MessageEvent {
	data := map[string]string{"file": messageID + ".amr"}
	if transcript != "" {
		data[voiceSTTTranscriptKey] = transcript
	}
	return MessageEvent{
		Kind: EventKindGroup, GroupID: "123456", UserID: userID, MessageID: messageID, Time: at,
		RawMessage: "[CQ:record,file=" + messageID + ".amr]",
		Segments:   []MessageSegment{{Type: "record", Data: data}},
	}
}

// prefixCommandPlugin 只认整句「#cmd」，和 #diana 状态卡片一样是严格格式的指令。
type prefixCommandPlugin struct{}

func (prefixCommandPlugin) Manifest() PluginManifest {
	return PluginManifest{ID: "prefix-command-test", Name: "prefix command", BuiltIn: true}
}

func (prefixCommandPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (prefixCommandPlugin) ShouldHandle(_ MessageEvent, text string) bool {
	return strings.TrimSpace(text) == "#cmd"
}

type lifecycleResolverPlugin struct{ duplicateResolverPlugin }

func (lifecycleResolverPlugin) Handle(_ context.Context, req PluginRequest) (*PluginResponse, error) {
	if !hasKnownResolverPlatformURL(req.Event, req.Text) {
		return nil, nil
	}
	return &PluginResponse{Handled: true, Reply: "链接已解析：Mujica 总集篇", FollowUp: true}, nil
}

type lifecycleFollowUpProvider struct {
	started, release chan struct{}
}

func (p *lifecycleFollowUpProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	body := requestText(req)
	if strings.Contains(body, "你刚刚把下面这条内容发到了这个会话里") {
		close(p.started)
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &llm.GenerateResponse{Text: "旧的自然跟评"}, nil
	}
	if strings.Contains(body, "发送前审核器") {
		return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true}`}, nil
	}
	return asSendReply(req, &llm.GenerateResponse{Text: "与 TV 的区别：电影是重新剪辑的总集篇。"}), nil
}

// 机器人刚建的 Issue 下一轮被订阅报回来：卡片照发，跟评跳过。
func TestRepositoryWatchFollowUpSkipsBotsOwnNewIssue(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	now := time.Now()
	marker := repositoryIssueOperationMarkerWithPayload("create", strings.Repeat("a", 64), strings.Repeat("b", 64))
	own := repositoryWatchChange{Repository: "SuInk/Diana", Issues: []repositoryWatchIssue{{
		Number: 821, Title: "连发回复重复", Body: "现象……\n\n" + marker, Status: "opened", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}}}
	if !runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", own, now) {
		t.Fatal("an issue the bot just created should skip the follow-up")
	}
	// 同一个 Issue 如果是很久以前建的，这一轮的更新来自别人，照常跟评。
	stale := own
	stale.Issues = []repositoryWatchIssue{own.Issues[0]}
	stale.Issues[0].CreatedAt = now.Add(-2 * time.Hour)
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", stale, now) {
		t.Fatal("an old bot issue updated by someone else should still get a follow-up")
	}
	// 刚评论过的（正文没有标记）靠内存登记认出来。
	commented := repositoryWatchChange{Repository: "SuInk/Diana", Issues: []repositoryWatchIssue{{Number: 700, Status: "updated", CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now.Add(-time.Second)}}}
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", commented, now) {
		t.Fatal("unrelated update should not be treated as the bot's own")
	}
	runtime.noteOwnRepositoryWriteResult(repositoryIssueResult{OK: true, Operation: "comment", Repository: "SuInk/Diana", RequestedNumber: 700})
	if !runtime.repositoryWatchChangeOnlyOwnRecentWrites("suink/diana", commented, now) {
		t.Fatal("an issue the bot just commented on should skip the follow-up")
	}
	// 机器人评论之后别人又评论了：最后一次动静不是机器人的，照常跟评。
	later := commented
	later.Issues = []repositoryWatchIssue{commented.Issues[0]}
	later.Issues[0].UpdatedAt = now.Add(3 * time.Minute)
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", later, now.Add(4*time.Minute)) {
		t.Fatal("someone else's comment after the bot's write must still get a follow-up")
	}
	// 别人紧跟着（十秒后）评论，也不能被当成机器人自己的那次写入。
	quick := commented
	quick.Issues = []repositoryWatchIssue{commented.Issues[0]}
	quick.Issues[0].UpdatedAt = time.Now().Add(10 * time.Second)
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", quick, time.Now().Add(20*time.Second)) {
		t.Fatal("a comment ten seconds after the bot's write must still get a follow-up")
	}
	// 机器人刚建的 Issue 建完又被别人动过，同样照常跟评。
	touched := own
	touched.Issues = []repositoryWatchIssue{own.Issues[0]}
	touched.Issues[0].UpdatedAt = now
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", touched, now) {
		t.Fatal("a bot-created issue touched by someone else should still get a follow-up")
	}
	// 混着别人的动态就照常跟评。
	mixed := own
	mixed.Issues = append(append([]repositoryWatchIssue(nil), own.Issues...), repositoryWatchIssue{Number: 822, Status: "opened", CreatedAt: now, UpdatedAt: now})
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", mixed, now) {
		t.Fatal("a round with someone else's issue should still get a follow-up")
	}
	withCommit := own
	withCommit.Commits = []repositoryWatchCommit{{SHA: "abc", Title: "fix"}}
	if runtime.repositoryWatchChangeOnlyOwnRecentWrites("SuInk/Diana", withCommit, now) {
		t.Fatal("a round with commits should still get a follow-up")
	}
}

// 提醒或事件触发任务刚 @ 过这个人：对他的主动接话放掉，直接叫机器人的照常回。
func TestProactiveReplySkippedAfterRecentTriggeredDelivery(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	reminded := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001"}
	runtime.noteTriggeredDelivery(reminded)

	chatIn := textEvent("20071", "10001", "好的我知道了", 1_800_000_000)
	chatIn.proactiveReply, chatIn.chatInReply = true, true
	gated := withReplyTriggerGate(context.Background())
	if err := runtime.interruptedReplyError(gated, chatIn); !errors.Is(err, errProactiveReplyCoveredByTrigger) {
		t.Fatalf("chat-in right after a reminder to the same user should be dropped, got %v", err)
	}
	direct := directedGroupMessage("20072", "10001", "那明天几点")
	if err := runtime.interruptedReplyError(gated, direct); err != nil {
		t.Fatalf("a direct @ must still be answered: %v", err)
	}
	otherUser := textEvent("20073", "10002", "我也要提醒", 1_800_000_001)
	otherUser.proactiveReply = true
	if err := runtime.interruptedReplyError(gated, otherUser); err != nil {
		t.Fatalf("chat-in to another user is unaffected: %v", err)
	}
	otherGroup := chatIn
	otherGroup.GroupID = "654321"
	if err := runtime.interruptedReplyError(gated, otherGroup); err != nil {
		t.Fatalf("chat-in in another group is unaffected: %v", err)
	}
}

// 提醒刚找过这个人时：随口的主动接话在回复入口被放掉；评分判定「就是在跟机器人
// 说话」的主动接话照常回。
func TestReminderSuppressesOnlyLowIntentChatIn(t *testing.T) {
	provider := &burstReplyProvider{}
	runtime, channel := burstTestRuntime(provider)
	chatIn := textEvent("20091", "10001", "好的我知道了", 1_800_000_000)
	chatIn.proactiveReply, chatIn.chatInReply = true, true
	runtime.remember(chatIn)
	runtime.noteTriggeredDelivery(chatIn)

	if outcome, err := runtime.replyAndRecord(context.Background(), chatIn, "好的我知道了", "replied_proactive"); err != nil || outcome != "ignored_trigger_covered" {
		t.Fatalf("low-intent chat-in outcome=%q err=%v", outcome, err)
	}
	directed := textEvent("20092", "10001", "那你明天再提醒我一次行吗", 1_800_000_010)
	directed.proactiveReply, directed.routingDirected = true, true
	runtime.remember(directed)
	if outcome, err := runtime.replyAndRecord(context.Background(), directed, "那你明天再提醒我一次行吗", "replied_proactive"); err != nil || outcome != "replied_proactive" {
		t.Fatalf("router-directed chat-in outcome=%q err=%v", outcome, err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 {
		t.Fatalf("only the router-directed turn should reply: %#v", sent)
	}
}

// 主人命令只有一张表：执行和纯判断都从它走。表里每一条都得被纯判断认出来，
// 执行那边也确实接得住（这里只跑没有副作用的几条）。
func TestOwnerCommandTableDrivesBothPaths(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42", OwnerID: "10001"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, text := range []string{"/help", "/status", "/new", "/stop", "/compact", "/box reset", "/task", "/model", "/remove"} {
		event := privateEvent("10001", "20321-"+text, text)
		if !runtime.wouldHandleOwnerCommand(event, text) {
			t.Fatalf("slash command %q is not recognised by the pure check", text)
		}
		if _, handled := runtime.handleSlashControlCommand(context.Background(), privateEvent("10001", "20323-"+text, text), text); !handled {
			t.Fatalf("handleSlashControlCommand did not handle %q", text)
		}
	}
	if runtime.wouldHandleOwnerCommand(privateEvent("10001", "20324", "今天天气怎么样"), "今天天气怎么样") {
		t.Fatal("ordinary chat is not an owner command")
	}
}

func TestDescribeMergedIntoReplyOutcome(t *testing.T) {
	decision, reason, handled := DescribeEventOutcome("merged_into_reply")
	if decision != "not_replied" || handled || !strings.Contains(reason, "已并入") {
		t.Fatalf("decision=%q reason=%q handled=%v", decision, reason, handled)
	}
}

// 同一个人在这一轮跑着时接着说的话（没 @）接进这一轮；别人没 @ 的闲聊不接，
// 等这一轮结束再评要不要接话。
func TestSteerTakesSameSenderButNotOthersChatter(t *testing.T) {
	r, _ := burstTestRuntime(&burstReplyProvider{})
	root := directedGroupMessage("20401", "10001", "帮我查下明天天气")
	ctx, release, _ := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-1"), root)
	defer release()
	r.noteSessionTurnSender(ctx, root)
	if !r.steerIntoRunningTurn(textEvent("20402", "10001", "要上海的", 0), "要上海的", false) {
		t.Fatal("the sender being answered should be steered in without @")
	}
	if r.steerIntoRunningTurn(textEvent("20403", "10002", "今天好热", 0), "今天好热", false) {
		t.Fatal("someone else's chatter must wait for the ambient judgement")
	}
	if !r.steerIntoRunningTurn(directedGroupMessage("20404", "10002", "我也想知道"), "我也想知道", true) {
		t.Fatal("someone else calling the bot should be steered in")
	}
	if got := len(r.steeredTurnEvents(ctx, root)); got != 2 {
		t.Fatalf("steered events = %d, want 2", got)
	}
	// 引用候选只算同一个人接进来的。
	if got := r.replyQuoteCandidates(ctx, root); len(got) != 2 || got[1].MessageID != "20402" {
		t.Fatalf("quote candidates = %+v", got)
	}
	// 接进来的消息不再出现在这一轮的历史里，免得同一句话出现两遍。
	if skip := r.withSteeredMessages(ctx, root, nil); !skip["20402"] || !skip["20404"] {
		t.Fatalf("steered messages should be skipped from history: %v", skip)
	}
}

// 插件指令、主人命令、待确认的草稿码得在自己那一轮生效，不接进正在跑的对话。
func TestSteerSkipsCommands(t *testing.T) {
	plugin := NewRepositoryPublishPlugin(nil)
	disabled := false
	r := NewRuntime(BotConfig{BotAccount: "42", OwnerID: "10001", GroupTriggers: []string{"diana"}, BotReplyLoopDetectionEnabled: &disabled},
		&recordingChannel{}, NewPluginManager(prefixCommandPlugin{}, plugin), nil, nil, nil, func() (LLMProvider, error) { return &burstReplyProvider{}, nil })
	if _, err := plugin.saveDraft(context.Background(), repositoryIssueDraft{GroupID: "123456", Repository: "acme/demo", ConfirmationCode: "a1b2c3"}); err != nil {
		t.Fatal(err)
	}
	root := directedGroupMessage("20411", "10001", "随便聊聊")
	ctx, release, _ := r.acquireSessionTurn(withOutboundTurn(context.Background(), "turn-1"), root)
	defer release()
	r.noteSessionTurnSender(ctx, root)
	for _, event := range []MessageEvent{
		directedGroupMessage("20412", "10001", "#cmd"),
		textEvent("20413", "10001", "diana #cmd", 0),
		directedGroupMessage("20414", "10001", "/help"),
		directedGroupMessage("20415", "10001", "a1b2c3"),
	} {
		if r.steerIntoRunningTurn(event, directedInboundText(event), true) {
			t.Fatalf("%q must not be steered into a chat turn", directedInboundText(event))
		}
	}
	if !r.steerIntoRunningTurn(directedGroupMessage("20416", "10001", "今天吃什么"), "今天吃什么", true) {
		t.Fatal("ordinary chat should be steered in")
	}
}

// 接入口从拿到回复权起就开着：Agent 还没开跑时进来的，第一步规划前取走；这一轮
// 结束时还没取走的，另起一轮回答。
func TestSteerOpensWithTurnAndLeftoversGetTheirOwnTurn(t *testing.T) {
	provider := &burstReplyProvider{}
	r, channel := burstTestRuntime(provider)
	root := directedGroupMessage("20421", "10001", "在吗")
	_, release, _ := r.acquireSessionTurn(context.Background(), root)
	if !r.steerIntoRunningTurn(directedGroupMessage("20422", "10002", "我有个问题"), "我有个问题", true) {
		t.Fatal("steer should be open as soon as the turn holds the gate")
	}
	release()
	waitForCondition(t, 5*time.Second, func() bool { return len(channel.sentSnapshot()) == 1 })
	if !provider.sawPrompt("我有个问题") {
		t.Fatal("leftover message was not answered in its own turn")
	}
}

// 完整插件链路：链接解析那一轮跑着时问了新问题，接进来；解析那一轮不跑对话，
// 新问题在它结束后另起一轮回答，事实投递照常，可选跟评不抢答。
func TestResolverFollowUpLeavesNewQuestionToDialogue(t *testing.T) {
	withFastSendTiming(t)
	p := &lifecycleFollowUpProvider{started: make(chan struct{}), release: make(chan struct{})}
	channel := &recordingChannel{}
	disabled := false
	r := NewRuntime(BotConfig{BotAccount: "42", BotReplyLoopDetectionEnabled: &disabled}, channel, NewPluginManager(lifecycleResolverPlugin{}), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
	root := directedGroupMessage("root", "user", "https://x.com/example/status/123456789")
	r.noteDirectedInbound(root)
	done := make(chan error, 1)
	go func() {
		_, err := r.replyAndRecord(context.Background(), root, root.RawMessage, "replied")
		done <- err
	}()
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("follow-up did not start")
	}
	follow := directedGroupMessage("follow", "user", "这个和 TV 版什么区别")
	r.noteDirectedInbound(follow)
	_, _, handled, outcome := r.prepareMessageEvent(context.Background(), follow)
	if handled || outcome != inboundOutcomeSteeredIntoTurn {
		t.Fatalf("new question handled=%v outcome=%q", handled, outcome)
	}
	close(p.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reply did not finish")
	}
	waitForCondition(t, 5*time.Second, func() bool { return len(channel.sentSnapshot()) >= 2 })
	sent := channel.sentSnapshot()
	if len(sent) != 2 || !strings.Contains(sent[0].Text, "链接已解析") || !strings.Contains(sent[1].Text, "与TV的区别") {
		t.Fatalf("lost question or sent obsolete commentary: %#v", sent)
	}
}
