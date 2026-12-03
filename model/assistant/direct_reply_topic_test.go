package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

type topicTestProvider struct {
	base    *directReplyMergeProvider
	result  string
	err     error
	onTopic func(llm.GenerateRequest)
}

func (p *topicTestProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, m := range req.Messages {
		if strings.Contains(m.Content, directReplyTopicPrompt) {
			if p.onTopic != nil {
				p.onTopic(req)
			}
			return &llm.GenerateResponse{Text: p.result}, p.err
		}
	}
	return p.base.Generate(ctx, req)
}

func topicTestRuntime(p LLMProvider) *Runtime {
	return NewRuntime(BotConfig{BotAccount: "42"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return p, nil })
}

func TestDirectReplyTopicFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		err          error
		merge        bool
	}{
		{"supplement", `{"relation":"supplement","confidence":0.99}`, nil, true},
		{"repeat", `{"relation":"repeat","confidence":0.99}`, nil, true},
		{"correction", `{"relation":"correction","confidence":0.99}`, nil, true},
		{"independent", `{"relation":"independent","confidence":0.99}`, nil, false},
		{"uncertain", `{"relation":"uncertain","confidence":0.99}`, nil, false},
		{"repeat below threshold", `{"relation":"repeat","confidence":0.749}`, nil, false},
		{"repeat at threshold", `{"relation":"repeat","confidence":0.75}`, nil, true},
		{"correction at threshold", `{"relation":"correction","confidence":0.75}`, nil, true},
		{"supplement at threshold", `{"relation":"supplement","confidence":0.75}`, nil, true},
		{"observed supplement 78 percent", `{"relation":"supplement","confidence":0.78}`, nil, true},
		{"observed supplement 84 percent", `{"relation":"supplement","confidence":0.84}`, nil, true},
		{"observed supplement 86 percent", `{"relation":"supplement","confidence":0.86}`, nil, true},
		{"separate", `{"relation":"separate","confidence":0.99}`, nil, false},
		{"unknown", `{"relation":"unknown","confidence":0.99}`, nil, false},
		{"low confidence", `{"relation":"supplement","confidence":0.749}`, nil, false},
		{"missing confidence", `{"relation":"supplement"}`, nil, false},
		{"invalid confidence", `{"relation":"supplement","confidence":2}`, nil, false},
		{"malformed", `not json`, nil, false},
		{"failure", "", errors.New("offline"), false},
		{"timeout", "", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &topicTestProvider{result: tc.result, err: tc.err}
			r := topicTestRuntime(p)
			root := directedGroupMessage("root", "user", "解释 stdout")
			root.Time = 1_800_000_000
			ctx, finish := r.beginDirectReply(context.Background(), root)
			defer finish()
			// 隔得够久，不算紧接着说，合不合并只看判断器。
			follow := directedGroupMessage("follow", "user", "再举个 stdout 的例子")
			follow.Time = root.Time + int64(senderQuickFollowUpWindow/time.Second) + 30
			_, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage)
			if merged != tc.merge || (len(r.directReplySupplements(ctx)) == 1) != tc.merge {
				t.Fatalf("merged=%v, want %v", merged, tc.merge)
			}
		})
	}
}

func TestDirectReplyTopicCarriesQuotedMessageAsCurrentRequest(t *testing.T) {
	var captured map[string]any
	p := &topicTestProvider{
		result: `{"relation":"correction","confidence":0.99}`,
		onTopic: func(req llm.GenerateRequest) {
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &captured); err != nil {
				t.Fatal(err)
			}
		},
	}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "winter", "mba自带的充电器是45w的")
	follow := MessageEvent{
		Kind: EventKindGroup, GroupID: root.GroupID, UserID: "winter", MessageID: "follow",
		Segments: []MessageSegment{
			{Type: "reply", Data: map[string]string{"id": "quoted"}},
			{Type: "at", Data: map[string]string{"qq": "42"}},
		},
		Quoted: &QuotedMessage{
			MessageID: "quoted", UserID: "milk", SenderName: "MilkSU",
			Segments: []MessageSegment{
				{Type: "at", Data: map[string]string{"qq": "winter"}},
				{Type: "text", Data: map[string]string{"text": "按80w算吧"}},
			},
		},
	}
	if got := r.classifyDirectReplyTopic(context.Background(), root, nil, follow, ""); got != "correction" {
		t.Fatalf("relation=%q", got)
	}
	quoted, ok := captured["new_message_quoted"].(map[string]any)
	if !ok {
		t.Fatalf("quoted context missing: %#v", captured)
	}
	quotedText, _ := quoted["text"].(string)
	if !strings.Contains(quotedText, "按80w算吧") || quoted["sender"] != "MilkSU" {
		t.Fatalf("quoted context=%#v", quoted)
	}
	mentions, _ := quoted["mentioned_user_ids"].([]any)
	if len(mentions) != 1 || mentions[0] != "winter" {
		t.Fatalf("quoted mentions=%#v", mentions)
	}
}

func TestDirectReplyRepeatReusesPendingGeneration(t *testing.T) {
	for _, proactive := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "proactive"}[proactive], func(t *testing.T) {
			base := &directReplyMergeProvider{firstStarted: make(chan struct{}), releaseFirst: make(chan struct{})}
			p := &topicTestProvider{base: base, result: `{"relation":"repeat","confidence":0.98,"reason":"同一请求仅增加点名"}`}
			r := topicTestRuntime(p)
			root := directedGroupMessage("root", "user", "茯砖茶是啥")
			root.Time = 1_800_000_000
			outcome := "replied"
			if proactive {
				root.ToMe = false
				root.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": root.RawMessage}}}
				root.proactiveReply = true
				outcome = "replied_proactive"
			}
			r.remember(root)
			done := make(chan error, 1)
			go func() {
				_, err := r.replyAndRecord(context.Background(), root, root.RawMessage, outcome)
				done <- err
			}()
			defer func() {
				close(base.releaseFirst)
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(5 * time.Second):
					t.Error("pending reply did not finish")
				}
				if sent := r.channel.(*recordingChannel).sentSnapshot(); len(sent) != 1 || sent[0].Text != "只回答第一条" {
					t.Errorf("repeat changed delivery: %#v", sent)
				}
				if calls := len(base.requestsSnapshot()); calls != 1 {
					t.Errorf("repeat regenerated: %d calls", calls)
				}
			}()
			select {
			case <-base.firstStarted:
			case <-time.After(3 * time.Second):
				t.Fatal("generation did not start")
			}
			r.noteRecalledInbound(root)
			p.onTopic = func(req llm.GenerateRequest) {
				var payload map[string]any
				if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"same_sender", "same_session", "original_recalled"} {
					if payload[key] != true {
						t.Errorf("missing state %s: %#v", key, payload)
					}
				}
				if payload["original_reply_sent"] != false {
					t.Error("missing unsent state")
				}
			}
			// 隔得够久才会去问判断器；紧跟着的重复由规则认，见 TestQuickFollowUpRepeatsByRule。
			follow := directedGroupMessage("follow", "user", "茯砖茶是啥@机器人")
			follow.Time = root.Time + int64(senderQuickFollowUpWindow/time.Second) + 30
			r.noteDirectedInbound(follow)
			_, _, handled, result := r.prepareMessageEvent(context.Background(), follow)
			if handled || result != "merged_into_reply" {
				t.Fatalf("handled=%v outcome=%s", handled, result)
			}
		})
	}
}

func TestDirectReplyRepeatDoesNotMaskCorrection(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"repeat","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "安排两天行程")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	repeat := directedGroupMessage("repeat", "user", "安排两天行程@机器人")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, repeat, repeat.RawMessage); !merged {
		t.Fatal("repeat not merged")
	}
	if !r.directReplyIncludesMessage(ctx, "repeat") {
		t.Fatal("repeat identity not retained")
	}
	if run := ctx.Value(directReplyRunContextKey{}).(directReplyRunContext); run.active.generation != 0 {
		t.Fatal("repeat invalidated generation")
	}
	p.result = `{"relation":"correction","confidence":0.99}`
	correction := directedGroupMessage("correction", "user", "改成三天")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, correction, correction.RawMessage); !merged {
		t.Fatal("correction not merged")
	}
	if !r.directReplyHasNewSupplements(ctx) {
		t.Fatal("correction did not invalidate generation")
	}
}

func TestDirectReplySeparateTopicKeepsOriginalAnswer(t *testing.T) {
	base := &directReplyMergeProvider{firstStarted: make(chan struct{}), releaseFirst: make(chan struct{})}
	p := &topicTestProvider{base: base, result: `{"relation":"separate","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "你搜索下 x.com")
	root.Time = 1_800_000_000
	root.replyHistoryLoaded = true
	root.replyHistory = []MessageEvent{directedGroupMessage("earlier", "user", "OpenAI 产品经理 Tibo 怎么还在发言")}
	p.onTopic = func(req llm.GenerateRequest) {
		if !strings.Contains(req.Messages[1].Content, "Tibo") {
			t.Error("topic classifier lost original question context")
		}
	}
	r.noteDirectedInbound(root)
	r.remember(root)
	done := make(chan error, 1)
	go func() {
		_, err := r.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), root, root.RawMessage, "replied")
		done <- err
	}()
	select {
	case <-base.firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first generation did not start")
	}
	follow := directedGroupMessage("follow", "user", "是 x 的产品经理换了，然后收益模式改了")
	follow.Time = root.Time + int64(senderQuickFollowUpWindow/time.Second) + 30
	r.noteDirectedInbound(follow)
	_, _, handled, outcome := r.prepareMessageEvent(context.Background(), follow)
	close(base.releaseFirst)
	if !handled || outcome == "merged_into_reply" {
		t.Errorf("independent question consumed: handled=%v outcome=%s", handled, outcome)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("original reply did not finish")
	}
	if sent := r.channel.(*recordingChannel).sentSnapshot(); len(sent) != 1 || sent[0].Text != "只回答第一条" {
		t.Fatalf("original answer lost: %#v", sent)
	}
	if _, err := r.replyAndRecord(withOutboundTurn(context.Background(), "follow-turn"), follow, follow.RawMessage, "replied"); err != nil {
		t.Fatal(err)
	}
	if sent := r.channel.(*recordingChannel).sentSnapshot(); len(sent) != 2 {
		t.Fatalf("independent question did not get its own answer: %#v", sent)
	}
}

func TestDirectReplyTopicRechecksAfterClassification(t *testing.T) {
	for _, mode := range []string{"finished", "sealed", "replaced", "changed"} {
		t.Run(mode, func(t *testing.T) {
			p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
			r := topicTestRuntime(p)
			root := directedGroupMessage("root", "user", "stdout")
			root.Time = 1_800_000_000
			ctx, finish := r.beginDirectReply(context.Background(), root)
			defer finish()
			p.onTopic = func(llm.GenerateRequest) {
				switch mode {
				case "finished":
					finish()
				case "sealed":
					r.sealDirectReply(ctx)
				case "replaced":
					_, end := r.beginDirectReply(context.Background(), root)
					defer end()
				case "changed":
					r.replyInterruptMu.Lock()
					r.activeDirectReplies[directReplyMergeKey(root)].generation++
					r.replyInterruptMu.Unlock()
				}
			}
			follow := directedGroupMessage("follow", "user", "example")
			follow.Time = root.Time + int64(senderQuickFollowUpWindow/time.Second) + 30
			if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); merged {
				t.Fatal("stale classification consumed follow-up")
			}
		})
	}
}

// 分类期间同一个人另一条追发先并进了同一轮（推进了 generation），当前追发应带着最新
// supplements 重新判定并合入同一轮，不再因为版本号变化而被拒、另起并发任务。
func TestDirectReplyMergeRetriesWhenSameTurnGenerationAdvances(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.9}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "我们来玩压缩雪球")
	root.Time = 1_800_000_000
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()

	other := directedGroupMessage("other", "user", "收集50个雪球冻一晚上")
	other.Time = root.Time + 2
	calls := 0
	p.onTopic = func(llm.GenerateRequest) {
		calls++
		if calls > 1 {
			return
		}
		r.replyInterruptMu.Lock()
		active := r.activeDirectReplies[directReplyMergeKey(root)]
		active.generation++
		active.supplements = append(active.supplements, proactiveReplyCandidate{Event: other, Text: other.RawMessage, Generation: active.generation})
		r.replyInterruptMu.Unlock()
	}

	follow := directedGroupMessage("follow", "user", "@Diana 你们怎么看")
	follow.Time = root.Time + int64(senderQuickFollowUpWindow/time.Second) + 30
	rootID, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage)
	if !merged || rootID != root.MessageID {
		t.Fatalf("merged=%v rootID=%q, want true and %q", merged, rootID, root.MessageID)
	}
	if calls != 2 {
		t.Fatalf("classifier calls = %d, want 2 (initial + retry with updated supplements)", calls)
	}
	if !r.directReplyIncludesMessage(ctx, follow.MessageID) {
		t.Fatal("retried follow-up missing from active supplements")
	}
}

func TestDirectReplyConcurrentTurnsKeepSupplements(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"supplement","confidence":0.99}`}
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "stdout")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	follow := directedGroupMessage("follow", "user", "stdout example")
	if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged {
		t.Fatal("not merged")
	}
	next, end := r.beginDirectReply(context.Background(), directedGroupMessage("next", "user", "another topic"))
	defer end()
	if len(r.directReplySupplements(ctx)) != 1 || len(r.directReplySupplements(next)) != 0 {
		t.Fatal("overlapping turn lost or inherited another turn's supplements")
	}
	if !r.directReplyHasNewSupplements(ctx) {
		t.Fatal("old turn lost generation state")
	}
	attempt := r.directReplyAttemptContext(ctx)
	if r.directReplyHasNewSupplements(attempt) {
		t.Fatal("generation not acknowledged")
	}
	r.replyInterruptMu.Lock()
	accepting := attempt.Value(directReplyRunContextKey{}).(directReplyRunContext).active.accepting
	r.replyInterruptMu.Unlock()
	if accepting {
		t.Fatal("send gate did not seal turn")
	}
}

// 先 @ 一下、几秒后才说正事，或者一句夸完紧跟一句：同一个人紧接着说的话都并进还没
// 发出的这一轮，不再各回一遍。判断器现在根本不问，它说什么、调用失不失败都不影响。
func TestQuickFollowUpBySameSenderMergesWhateverJudgeSays(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		err          error
	}{
		{"independent", `{"relation":"independent","confidence":0.99}`, nil},
		{"uncertain", `{"relation":"uncertain","confidence":0.45}`, nil},
		{"failure", "", errors.New("offline")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := topicTestRuntime(&topicTestProvider{result: tc.result, err: tc.err})
			root := directedGroupMessage("root", "user", "")
			root.Time = 1_800_000_000
			ctx, finish := r.beginDirectReply(context.Background(), root)
			defer finish()
			follow := textEvent("follow", "user", "网站更新了", root.Time+4)
			if rootID, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); !merged || rootID != "root" {
				t.Fatalf("quick follow-up should merge, merged=%v root=%q", merged, rootID)
			}
			if !r.directReplyHasNewSupplements(ctx) {
				t.Fatal("a merged follow-up must make the pending answer regenerate")
			}
			// 窗口从这一轮里他最近那一条算起，连着说的第三句也接得住。
			third := textEvent("third", "user", "这次把审阅模式单独拆出来了", root.Time+30)
			if _, merged := r.mergeIntoActiveDirectReply(ctx, third, third.RawMessage); !merged {
				t.Fatal("a third line right after the second should merge too")
			}
		})
	}
}

func TestQuickFollowUpRuleLeavesOthersToTheJudge(t *testing.T) {
	r := topicTestRuntime(&topicTestProvider{result: `{"relation":"independent","confidence":0.99}`})
	root := directedGroupMessage("root", "user", "这个怎么配")
	root.Time = 1_800_000_000
	_, finish := r.beginDirectReply(context.Background(), root)
	defer finish()

	late := textEvent("late", "user", "另外问下明天开会吗", root.Time+int64(senderQuickFollowUpWindow/time.Second)+1)
	other := textEvent("other", "someone", "我也想知道", root.Time+3)
	link := textEvent("link", "user", "看这个 https://example.com/a", root.Time+3)
	mentionOther := MessageEvent{
		Kind: EventKindGroup, GroupID: root.GroupID, UserID: "user", MessageID: "mention", Time: root.Time + 3,
		RawMessage: "[CQ:at,qq=10002] 你来说",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10002"}},
			{Type: "text", Data: map[string]string{"text": " 你来说"}},
		},
	}
	quoteOther := textEvent("quote", "user", "这条呢", root.Time+3)
	quoteOther.Quoted = &QuotedMessage{MessageID: "unrelated"}
	for _, follow := range []MessageEvent{late, other, link, mentionOther, quoteOther} {
		if r.quickFollowUpBySameSender(root, time.Time{}, nil, follow, time.Time{}, follow.RawMessage) {
			t.Fatalf("%s should not merge by the quick follow-up rule", follow.MessageID)
		}
	}
	quoteRoot := textEvent("quote-root", "user", "就是这条", root.Time+3)
	quoteRoot.Quoted = &QuotedMessage{MessageID: "root"}
	if !r.quickFollowUpBySameSender(root, time.Time{}, nil, quoteRoot, time.Time{}, quoteRoot.RawMessage) {
		t.Fatal("quoting the pending message itself is still talking to the bot")
	}
}

// 2026-10-28 线上：「嘉然」→「@远野 打电话吗」→「陪你谈谈心」，第三句接的是远野，
// 却凭快速追发规则并进了叫嘉然的那一轮，嘉然以为是对自己说的。中间夹着一条没并进
// 这一轮的话时，后面那句得交给话题判断。
func TestQuickFollowUpYieldsAfterLineToSomeoneElse(t *testing.T) {
	asked := 0
	p := &topicTestProvider{result: `{"relation":"independent","confidence":0.99}`}
	p.onTopic = func(llm.GenerateRequest) { asked++ }
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "嘉然")
	root.Time = 1_800_000_000
	r.noteSenderTurnArrival(root)
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()

	mention := MessageEvent{
		Kind: EventKindGroup, GroupID: root.GroupID, UserID: "user", MessageID: "mention", Time: root.Time + 8,
		RawMessage: "[CQ:at,qq=10002] 打电话吗",
		Segments: []MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "10002"}},
			{Type: "text", Data: map[string]string{"text": " 打电话吗"}},
		},
	}
	follow := textEvent("follow", "user", "陪你谈谈心", root.Time+11)
	r.noteSenderTurnArrival(mention)
	r.noteSenderTurnArrival(follow)
	if _, merged := r.mergeIntoActiveDirectReply(ctx, mention, mention.RawMessage); merged {
		t.Fatal("a line @-ing someone else must not merge")
	}
	asked = 0
	if _, merged := r.mergeIntoActiveDirectReply(ctx, follow, follow.RawMessage); merged {
		t.Fatal("a line after one to someone else must not merge by the quick rule")
	}
	if asked != 1 {
		t.Fatalf("the follow-up should go to the topic classifier, asked=%d", asked)
	}
}

// 紧跟着的追发不问判断器：判断器平均要十来秒，等它说完旧版早生成完了。2026-10-28
// 「发个md表哥」4 秒后补「表格」，判断用了 6.9 秒，第一版白白生成完才被扔掉。
func TestQuickFollowUpSkipsTopicClassifier(t *testing.T) {
	p := &topicTestProvider{result: `{"relation":"independent","confidence":0.99}`}
	p.onTopic = func(llm.GenerateRequest) { t.Error("quick follow-up asked the topic classifier") }
	r := topicTestRuntime(p)
	root := directedGroupMessage("root", "user", "发个md表哥")
	root.Time = 1_800_000_000
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()

	supplement := directedGroupMessage("supplement", "user", "表格")
	supplement.Time = root.Time + 4
	if _, merged := r.mergeIntoActiveDirectReply(ctx, supplement, supplement.RawMessage); !merged {
		t.Fatal("quick supplement not merged")
	}
	run := ctx.Value(directReplyRunContextKey{}).(directReplyRunContext)
	if run.active.generation != 1 {
		t.Fatalf("supplement must invalidate the pending answer, generation=%d", run.active.generation)
	}
	nudge := directedGroupMessage("nudge", "user", "？？")
	nudge.Time = root.Time + 6
	if _, merged := r.mergeIntoActiveDirectReply(ctx, nudge, nudge.RawMessage); !merged {
		t.Fatal("quick repeat not merged")
	}
	if run.active.generation != 1 {
		t.Fatalf("repeat must not restart the answer, generation=%d", run.active.generation)
	}
}

func TestQuickFollowUpRepeatsByRule(t *testing.T) {
	root := directedGroupMessage("root", "user", "粉蓝白安排一下")
	for _, tc := range []struct {
		text   string
		repeat bool
	}{
		{"粉蓝白安排一下@机器人", true},
		{"粉蓝白", true},
		{"？？", true},
		{"在吗", false},
		{"嗯嗯", false},
		{"6", false},
		{"666", false},
		{"哈哈哈", false},
		{"表格", false},
		{"再加个黑色", false},
		{"粉蓝白安排一下，要竖版", false},
		{"粉", false},
	} {
		follow := directedGroupMessage("follow", "user", tc.text)
		if got := quickFollowUpRepeats(root, nil, follow, tc.text); got != tc.repeat {
			t.Errorf("%q repeat=%v, want %v", tc.text, got, tc.repeat)
		}
	}
	// 带图、带引用的追发有新内容，哪怕文字重复前文也不算重复。
	withImage := directedGroupMessage("img", "user", "粉蓝白")
	withImage.Segments = append(withImage.Segments, MessageSegment{Type: "image", Data: map[string]string{"file": "a.png"}})
	if quickFollowUpRepeats(root, nil, withImage, "粉蓝白") {
		t.Error("image follow-up treated as repeat")
	}
	quoting := directedGroupMessage("quote", "user", "粉蓝白")
	quoting.Quoted = &QuotedMessage{MessageID: "q", UserID: "other", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "这个"}}}}
	if quickFollowUpRepeats(root, nil, quoting, "粉蓝白") {
		t.Error("quoting follow-up treated as repeat")
	}
}
