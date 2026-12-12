package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// 补充被接受也不取消正在生成的这一版：掐掉请求会让流出去的字留成半截消息。
// 这一版跑完、发送前才判出落后，带着补充整轮重来。
func TestDirectReplySupplementDoesNotCancelAttempt(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "stdout")
	ctx, finish := r.beginDirectReply(withReplyTriggerGate(context.Background()), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	follow := directedGroupMessage("follow", "user", "stdout example")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged {
		t.Fatal("not merged")
	}
	if attempt.Err() != nil {
		t.Fatalf("attempt canceled: %v", context.Cause(attempt))
	}
	if err := r.interruptedReplyError(attempt, root); !errors.Is(err, errDirectReplySupplemented) {
		t.Fatalf("stale unsent answer passed the send gate: %v", err)
	}
	if !directReplyAttemptSupplemented(errDirectReplySupplemented) {
		t.Fatal("supplement error not recognised")
	}
}

// 这一版已经写过外部系统时不再重来：照发，补充结算时交回队列另起一轮。
func TestDirectReplySendGateKeepsAnswerAfterSideEffect(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "stdout")
	ctx, finish := r.beginDirectReply(withExternalSideEffectLedger(withReplyTriggerGate(context.Background())), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	follow := directedGroupMessage("follow", "user", "stdout example")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged {
		t.Fatal("not merged")
	}
	markExternalSideEffect(attempt)
	if err := r.interruptedReplyError(attempt, root); err != nil {
		t.Fatalf("answer with an external write was discarded: %v", err)
	}
}

// 重复的消息不需要重写，发送前也不判落后。
func TestDirectReplyRepeatDoesNotInvalidate(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"repeat","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "茯砖茶是啥")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	follow := directedGroupMessage("follow", "user", "茯砖茶是啥")
	r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage)
	if r.directReplyHasNewSupplements(attempt) {
		t.Fatal("repeat invalidated the answer")
	}
}

// Agent 正在跑时补充等着接进下一步规划，取走后这一版就覆盖到了。
func TestDirectReplySupplementJoinsRunningAgent(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "介绍下这款茶")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	interjections, stop := r.startDirectReplyInterjections(attempt, root, r.effectiveConfigForEvent(root))
	defer stop()
	for _, follow := range []MessageEvent{
		directedGroupMessage("follow", "user", "茶农今年收了20斤"),
		directedGroupMessage("next", "user", "分给了邻居一半"),
	} {
		if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged {
			t.Fatalf("not merged: %s", follow.MessageID)
		}
	}
	if attempt.Err() != nil {
		t.Fatalf("attempt canceled: %v", context.Cause(attempt))
	}
	if !interjections.Pending() {
		t.Fatal("agent not told a supplement is waiting")
	}
	taken := interjections.Take()
	if len(taken) != 1 || interjections.Pending() {
		t.Fatalf("taken = %#v", taken)
	}
	prompt, payload, ok := strings.Cut(strings.TrimPrefix(taken[0].Content, "<interjections>\n"), "\n")
	if !ok || !strings.Contains(prompt, "省略的主语") || !strings.Contains(prompt, "谁对谁") || !strings.Contains(prompt, "对象和范围") {
		t.Fatalf("missing guidance for split sentences: %s", prompt)
	}
	var requests []replyRequestContext
	if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</interjections>")), &requests); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].UserID != root.UserID || requests[1].UserID != root.UserID ||
		!strings.Contains(requests[0].Text, "茶农今年收了20斤") || !strings.Contains(requests[1].Text, "分给了邻居一半") {
		t.Fatalf("supplements lost their speaker or order: %+v", requests)
	}
	if r.directReplyHasNewSupplements(attempt) {
		t.Fatal("answer judged stale after taking the supplement")
	}
}

// Agent 没来得及取走补充就结束了，发送前照旧判成落后去整轮重写。
func TestDirectReplyUntakenInterjectionStillStale(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "介绍下这款茶")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	_, stop := r.startDirectReplyInterjections(attempt, root, r.effectiveConfigForEvent(root))
	follow := directedGroupMessage("follow", "user", "顺便说下价格")
	r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage)
	stop()
	if !r.directReplyHasNewSupplements(attempt) {
		t.Fatal("untaken supplement treated as answered")
	}
}

// 带图片的补充要随用户消息进提示词，不接进 Agent，也不取消，等这一版跑完整轮重写。
func TestDirectReplyMediaSupplementWaitsForRewrite(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "这茶怎么样")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	interjections, stop := r.startDirectReplyInterjections(attempt, root, r.effectiveConfigForEvent(root))
	defer stop()
	follow := directedGroupMessage("follow", "user", "就是这个")
	follow.Segments = append(follow.Segments, MessageSegment{Type: "image", Data: map[string]string{"url": "https://example.com/a.png"}})
	r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage)
	if attempt.Err() != nil {
		t.Fatalf("media supplement canceled the attempt: %v", context.Cause(attempt))
	}
	if interjections.Pending() {
		t.Fatal("media supplement interjected")
	}
	if !r.directReplyHasNewSupplements(attempt) {
		t.Fatal("media supplement not marked for rewrite")
	}
}

// attempt 开始后、Agent 启动前接受的补充：拼提示词时已经读进去，就算这一版覆盖到了，
// 发送前不能再判落后丢掉重来（线上 TG 354680/354682：路由卡了 45 秒，补充进了提示词，
// 完整回复仍被当成漏补充丢弃）。没读进提示词的照旧判落后。
func TestDirectReplySupplementReadIntoPromptCountsAsCovered(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "草这样吗")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	stale := r.directReplyAttemptContext(ctx)
	read := r.directReplyAttemptContext(ctx)
	follow := directedGroupMessage("follow", "user", "要不要换成这个玩一玩")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged {
		t.Fatal("not merged")
	}
	supplements := r.directReplySupplementsForPrompt(read)
	if len(supplements) != 1 || supplements[0].Event.MessageID != "follow" {
		t.Fatalf("supplements = %#v", supplements)
	}
	if !r.directReplyHasNewSupplements(stale) {
		t.Fatal("attempt that never read the supplement treated as answered")
	}
	if r.directReplyHasNewSupplements(read) {
		t.Fatal("supplement already in the prompt still judged stale")
	}
}

// 群友先在接别人的话，补发时才转向机器人。两批分别判断，不能把
// 第二批的提问也按旁听处理。
func TestChatInInterjectionCanTurnIntoDirectQuestion(t *testing.T) {
	r := topicTestRuntime(&topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`})
	root := MessageEvent{Kind: EventKindGroup, GroupID: "12345", UserID: "22", MessageID: "root", RawMessage: "我试过了", chatInReply: true, proactiveReply: true}
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	attempt := r.directReplyAttemptContext(ctx)
	j, stop := r.startDirectReplyInterjections(attempt, root, r.effectiveConfigForEvent(root))
	defer stop()
	follow := MessageEvent{Kind: EventKindGroup, GroupID: root.GroupID, UserID: root.UserID, MessageID: "more", RawMessage: "刚才又试了一次"}
	for _, direct := range []bool{false, true} {
		if direct {
			follow = directedGroupMessage("ask", root.UserID, "你帮忙看看？")
			follow.GroupID = root.GroupID
		}
		if _, ok := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !ok {
			t.Fatalf("补充未并入 %s", follow.MessageID)
		}
		got := j.Take()
		if len(got) != 1 || strings.Contains(got[0].Content, "<silent ") == direct || strings.Contains(got[0].Content, "合在一起回复") != direct {
			t.Fatalf("明确提问=%v，补充提示=%+v", direct, got)
		}
	}
}
