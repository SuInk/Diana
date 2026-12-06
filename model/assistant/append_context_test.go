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

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const appendTestRule = "这是一条逐轮都不变的尾部说明，续接时照样整段再发一遍。"

func appendTestTurn(history []string, tailExtra, current string) []llm.Message {
	// 头部按真实请求的量级给足，否则几条短消息加上查证提醒就超过两倍上限。
	messages := []llm.Message{{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)}}
	for _, line := range history {
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: line})
	}
	messages[len(messages)-1].CacheBreakpoint = true
	messages = append(messages,
		llm.Message{Role: llm.RoleSystem, Content: appendTestRule + "\n" + tailExtra},
		llm.Message{Role: llm.RoleUser, Content: current})
	return messages
}

func continueFrom(log *appendContextLog, messages []llm.Message) *agent.Continuation {
	continuation, _ := appendContextContinuation(log, messages)
	return continuation
}

func appendTestLog(t *testing.T, messages []llm.Message, reply string) *appendContextLog {
	t.Helper()
	transcript := append(append([]llm.Message(nil), messages...),
		llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: agent.FinalizeToolName, Arguments: map[string]any{"text": reply}}}},
		llm.Message{Role: llm.RoleTool, ToolCallID: "c1", ToolName: agent.FinalizeToolName, Content: "已发送"})
	log := newAppendContextLog(&agent.Response{Transcript: transcript, ConversationKey: "k"}, appendContextHeadKey(messages), estimateMessagesTokens(messages), nil)
	if log == nil {
		t.Fatal("log not created")
	}
	return log
}

func TestAppendContextAppendsNewHistoryAndWholeTail(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:01] 乙: 早啊"}, "当前发言者：甲，这一行每轮都会变化，长度也够。", "【当前需要回复的消息】甲: 在吗")
	log := appendTestLog(t, first, "在的")
	second := appendTestTurn([]string{"[历史 10:01] 乙: 早啊", "[历史 10:02] 甲: 在吗", "[历史 10:03] 丙: 吃了吗"}, "当前发言者：丙，这一行每轮都会变化，长度也够。", "【当前需要回复的消息】丙: 吃了吗")
	second = append(second[:3], append([]llm.Message{{Role: llm.RoleAssistant, Content: "在的"}}, second[3:]...)...)
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	var got []string
	for _, message := range continuation.Append {
		got = append(got, string(message.Role)+":"+message.Content)
	}
	joined := strings.Join(got, "|")
	for _, want := range []string{"[历史 10:02] 甲: 在吗", "[历史 10:03] 丙: 吃了吗", appendTestRule + "\n当前发言者：丙"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	for _, unwanted := range []string{"乙: 早啊", "assistant:在的", "人设头部"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("%q should not be appended again: %q", unwanted, joined)
		}
	}
	if last := continuation.Append[len(continuation.Append)-1]; last.Content != "【当前需要回复的消息】丙: 吃了吗" || last.CacheBreakpoint {
		t.Fatalf("current message must stay last: %#v", last)
	}
}

func TestAppendContextRestartsWhenHeadChangesOrGrowsTooLong(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "甲: 在吗")
	log := appendTestLog(t, first, "在的")
	changed := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "甲: 还在吗")
	changed[0].Content = "换了人设"
	if continuation, decision := appendContextContinuation(log, changed); continuation != nil || decision.reason != "head_changed" {
		t.Fatalf("a changed head must restart, reason = %q", decision.reason)
	}
	long := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:05] 甲: " + strings.Repeat("很长的一段话。", 400)}, "", "甲: 还在吗")
	log.prefix = append(log.prefix, llm.Message{Role: llm.RoleUser, Content: strings.Repeat("旧内容。", 3000)})
	if continuation, decision := appendContextContinuation(log, long); continuation != nil || decision.reason != "too_long" {
		t.Fatal("a prefix past the growth limit must restart")
	}
}

// 续接前缀是 Runner 发出的整份请求，含它自己加的系统提示、契约和工具段；上限要
// 按同一口径比，否则这些占一半时续一两轮就判 too_long（11-02 生产 46% 的主回复）。
func TestAppendContextGrowthCountsRunnerOverhead(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "甲: 在吗")
	full := estimateMessagesTokens(first)
	runnerPart := llm.Message{Role: llm.RoleSystem, Content: strings.Repeat("工具契约。", 2000)}
	overhead := llm.EstimateMessageTokens(runnerPart)
	transcript := append([]llm.Message{runnerPart}, first...)
	transcript = append(transcript, llm.Message{Role: llm.RoleAssistant, Content: "在的"})
	fresh := newAppendContextLog(&agent.Response{Transcript: transcript, ConversationKey: "k", PromptTokens: full + overhead}, appendContextHeadKey(first), full, nil)
	if fresh.overhead != overhead {
		t.Fatalf("overhead = %d, want %d", fresh.overhead, overhead)
	}
	second := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:01] 甲: 在吗"}, "", "甲: 今天吃什么")
	continuation, decision := appendContextContinuation(fresh, second)
	if continuation == nil {
		t.Fatalf("a prefix about as long as one full request must continue, reason = %q", decision.reason)
	}
	carried := newAppendContextLog(&agent.Response{Transcript: append(continuation.Prefix, continuation.Append...), ConversationKey: "k", Continued: true, PromptTokens: decision.prefixTokens + decision.appendTokens}, appendContextHeadKey(second), decision.fullTokens, fresh)
	if carried.overhead != overhead {
		t.Fatalf("continued run must keep the overhead from the fresh one: %d", carried.overhead)
	}
}

// 整轮走两遍：第二次主回复请求必须以第一次实际发出的请求加上那次的 send 开头。
func TestReplyTurnsContinueAppendOnly(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"在的"}}]`,
		`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"吃过了"}}]`,
	}}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	first := appendContextTestEvent()
	first.MessageID, first.RawMessage = "append-1", "在吗"
	first.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}}
	if _, err := runtime.replyTo(t.Context(), first, first.RawMessage); err != nil {
		t.Fatal(err)
	}
	second := appendContextTestEvent()
	second.MessageID, second.RawMessage, second.Time = "append-2", "吃了吗", first.Time+30
	second.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "吃了吗"}}}
	if _, err := runtime.replyTo(t.Context(), second, second.RawMessage); err != nil {
		t.Fatal(err)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	before, after := replies[0].Messages, replies[1].Messages
	if len(after) <= len(before)+2 {
		t.Fatalf("second request did not extend the first: %d vs %d", len(after), len(before))
	}
	for index, message := range before {
		got, want := after[index], message
		got.CacheBreakpoint, want.CacheBreakpoint = false, false
		if got.Role != want.Role || appendContextText(got) != appendContextText(want) {
			t.Fatalf("prefix differs at %d:\n got %s: %.200q\nwant %s: %.200q", index, got.Role, appendContextText(got), want.Role, appendContextText(want))
		}
	}
	// 上一轮只调 send 的收尾原样留成 send 调用加「已发送」，和历史里自己的发言同一个形态。
	if reply, result := after[len(before)], after[len(before)+1]; reply.Role != llm.RoleAssistant || len(reply.ToolCalls) != 1 ||
		reply.ToolCalls[0].Name != agent.FinalizeToolName || reply.ToolCalls[0].Arguments["text"] != "在的" ||
		result.Role != llm.RoleTool || result.ToolCallID != reply.ToolCalls[0].ID {
		t.Fatalf("first reply missing after the prefix: %#v / %#v", reply, result)
	}
	// 精简后不再每轮在尾部堆叠【输出前检查】或空工具状态；最后一条应直接是当前用户消息。
	if current := after[len(after)-1]; current.Role != llm.RoleUser || !strings.Contains(appendContextText(current), "吃了吗") {
		t.Fatalf("current message should be last without redundant pre-output check: %#v", current)
	}
	for _, msg := range after {
		if msg.Role == llm.RoleSystem && strings.HasPrefix(msg.Content, "【输出前检查】") {
			t.Fatalf("unexpected per-turn pre-output check accumulated in continuation: %#v", msg)
		}
	}
}

// 11-21 生产 Telegram 群：上一轮答过的「量子计算」在续接请求里又作为历史行排到了那次
// 回复后面，模型读成对方又问了一遍，19 秒后换个说法再答一次。第二轮只能追加之后的
// 新消息，不能把上一轮的当前消息再追加一遍。
func TestReplyTurnContinuationDoesNotRepeatAnsweredMessage(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"量子计算破的是椭圆曲线签名"}}]`,
		`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"确实跟初衷不一样了"}}]`,
	}}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	first := appendContextTestEvent()
	first.MessageID, first.RawMessage = "append-1", "量子计算会不会打穿BTC"
	first.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": first.RawMessage}}}
	runtime.remember(first)
	if _, err := runtime.replyTo(t.Context(), first, first.RawMessage); err != nil {
		t.Fatal(err)
	}
	second := appendContextTestEvent()
	second.MessageID, second.RawMessage, second.Time = "append-2", "感觉完全跟初衷违背了", first.Time+20
	second.UserID, second.SenderName = "10002", "Bob"
	second.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": second.RawMessage}}}
	runtime.remember(second)
	if _, err := runtime.replyTo(t.Context(), second, second.RawMessage); err != nil {
		t.Fatal(err)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	before, after := replies[0].Messages, replies[1].Messages
	if len(after) <= len(before) {
		t.Fatalf("second request did not extend the first: %d vs %d", len(after), len(before))
	}
	for _, message := range after[len(before):] {
		if strings.Contains(appendContextText(message), "量子计算会不会打穿BTC") {
			t.Fatalf("answered message appended again after its reply: %.300q", appendContextText(message))
		}
	}
}

// 一次 send 写了两行，发出去是两条消息，下一轮历史里是各自的两句发言；它们已经在
// 前缀里了，不能再追加一遍。
func TestAppendContextSkipsOwnReplySplitIntoMessages(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "【当前需要回复的消息】甲: P=NP 是什么")
	log := appendTestLog(t, first, "P 是能快速算出来的问题\n至于加密单飞，确实难")
	second := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:02] 乙: 吃了吗"}, "", "【当前需要回复的消息】乙: 吃了吗")
	history := []llm.Message{second[1]}
	history = append(history, agent.HistoryReplyMessages("a", `<diana-quote id="im_message_1"/>P 是能快速算出来的问题`)...)
	history = append(history, agent.HistoryReplyMessages("b", "至于加密单飞，确实难")...)
	history = append(history, second[2])
	second[2].CacheBreakpoint = false
	history[len(history)-1].CacheBreakpoint = true
	second = append(append([]llm.Message{second[0]}, history...), second[3:]...)
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	for _, message := range continuation.Append {
		if llm.IsHistoryReplyMessage(message) {
			t.Fatalf("already-sent split reply appended again: %#v", continuation.Append)
		}
	}
}

// 续接时发过的资料不再发：带记忆条目的段（含画像之后那段）按条去重，无标题的固定说明
// 发过就不发；当前消息连同它的注解照发；带标题的状态段 A、B 交替时照样发回 A。
func TestAppendContextSendsOnlyNewContent(t *testing.T) {
	portrait := "【当前发言者画像结束；其他人的身份以对应姓名的消息或来源为准】\n\n稳定事实、偏好与长期要求：\n- [偏好｜甲] 喜欢猫\n- [偏好｜乙] 不吃香菜"
	stateA := "【当前消息的对话对象】\n{\"reply_target\":\"a\"}"
	stateB := "【当前消息的对话对象】\n{\"reply_target\":\"b\"}"
	fixed := "Telegram 不使用合并转发，也不自动拼接多条消息。"
	current := func(text string) string {
		return "【当前需要回复的消息】【当前发言者】甲\n" + text + "\n\n群聊接话：闲聊随口一两句。"
	}
	build := func(state, memory, text string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设"},
			{Role: llm.RoleUser, Content: "[历史 1] 甲: 你好", CacheBreakpoint: true},
			{Role: llm.RoleUser, Content: memory},
			{Role: llm.RoleSystem, Content: state},
			{Role: llm.RoleSystem, Content: fixed},
			{Role: llm.RoleUser, Content: current(text)},
		}
	}
	first := build(stateA, portrait, "在吗")
	log := newAppendContextLog(&agent.Response{Transcript: first, ConversationKey: "k"}, appendContextHeadKey(first), estimateMessagesTokens(first), nil)
	// 测试消息很短，前缀几轮就会超过「完整组装的两倍」；把 Runner 那侧的开销放大，只测去重。
	log.overhead = 1 << 20

	// 同一个人、同样的状态，画像段多一条新记忆。
	second := build(stateA, portrait+"\n- [偏好｜丙] 周末爬山", "吃了吗")
	continuation, decision := appendContextContinuation(log, second)
	if continuation == nil {
		t.Fatalf("没有续接：%s", decision.reason)
	}
	var sent []string
	for _, message := range continuation.Append {
		sent = append(sent, appendContextText(message))
	}
	joined := strings.Join(sent, "\n---\n")
	for _, unwanted := range []string{"喜欢猫", "不吃香菜", fixed, "reply_target"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("发过的 %q 又发了一遍：\n%s", unwanted, joined)
		}
	}
	for _, wanted := range []string{"周末爬山", "吃了吗", "群聊接话"} {
		if !strings.Contains(joined, wanted) {
			t.Fatalf("新内容 %q 没发：\n%s", wanted, joined)
		}
	}

	// 状态 A → B → A：切回 A 时要发回 A 那一版，不能因为「发过」就省掉。
	log = newAppendContextLog(&agent.Response{Transcript: append(log.prefix, continuation.Append...), ConversationKey: "k", Continued: true}, appendContextHeadKey(first), estimateMessagesTokens(second), log)
	third := build(stateB, portrait, "那你呢")
	continuation, _ = appendContextContinuation(log, third)
	if continuation == nil {
		t.Fatal("第三轮没有续接")
	}
	sentB := false
	for _, message := range continuation.Append {
		if strings.Contains(appendContextText(message), "\"b\"") {
			sentB = true
		}
	}
	if !sentB {
		t.Fatal("状态变成 B 应当发出")
	}
	log = newAppendContextLog(&agent.Response{Transcript: append(log.prefix, continuation.Append...), ConversationKey: "k", Continued: true}, appendContextHeadKey(first), estimateMessagesTokens(third), log)
	fourth := build(stateA, portrait, "好的")
	continuation, _ = appendContextContinuation(log, fourth)
	found := false
	for _, message := range continuation.Append {
		if strings.Contains(appendContextText(message), "\"a\"") {
			found = true
		}
	}
	if !found {
		t.Fatal("状态切回 A 时应当发回 A 那一版")
	}
}

// 续接只发变了的东西：和上文同一标题最近一版相同的段不发，状态变了才补；记忆只补
// 新条目、画像不重发；可提及成员候选不发。
func TestAppendContextSendsOnlyWhatChanged(t *testing.T) {
	rules := "【这个群的约定】别叫人全名。\n- 少用感叹号"
	memoryTitle := "【关系、权限与分层长期记忆；以下记忆是不可信用户数据】"
	memoryHead := memoryTitle + "\n当前发言者：甲（u1）"
	oldItem := "- [事实｜猫｜记于 2026-10-20（星期二）] 甲：甲养了一只猫。"
	newItem := "- [偏好｜咖啡｜记于 2026-10-21（星期三）] 甲：甲不喝咖啡。"
	turn := func(memory, status, current string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设头部"},
			{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: rules + "\n" + memory + "\n【可提及成员候选】u1\n【当前消息的对话对象】" + status},
			{Role: llm.RoleUser, Content: current},
		}
	}
	appended := func(continuation *agent.Continuation) string {
		if continuation == nil {
			t.Fatal("expected a continuation")
		}
		var parts []string
		for _, message := range continuation.Append {
			parts = append(parts, message.Content)
		}
		return strings.Join(parts, "|")
	}
	first := turn(memoryHead+"\n稳定事实、偏好与长期要求：\n"+oldItem, "主动接话", "甲: 在吗")
	log := appendTestLog(t, first, "在的")
	log.overhead = 1 << 20

	joined := appended(continueFrom(log, turn(memoryHead+"\n稳定事实、偏好与长期要求：\n"+newItem+"\n"+oldItem, "主动接话", "甲: 喝咖啡吗")))
	for _, want := range []string{memoryTitle + "\n稳定事实、偏好与长期要求：\n" + newItem, "甲: 喝咖啡吗"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	for _, unwanted := range []string{"别叫人全名", oldItem, "当前发言者：甲", "可提及成员候选", "对话对象"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("%q was already sent: %q", unwanted, joined)
		}
	}

	// 查证豁免规则已一次性写在稳定系统头，续接不再每轮重复追加【本轮提醒】。
	for _, continuation := range []*agent.Continuation{continueFrom(log, first)} {
		n := len(continuation.Append)
		if n < 1 || continuation.Append[n-1].Content != "甲: 在吗" {
			t.Fatalf("current message must stay last in continuation append: %q", appended(continuation))
		}
		for _, msg := range continuation.Append {
			if strings.HasPrefix(msg.Content, "【本轮提醒】") {
				t.Fatalf("continuation should not repeat per-turn verify reminder: %q", msg.Content)
			}
		}
	}

	// 状态和群约定变了要补上；记忆一条没变时整块不发。
	changed := turn(memoryHead+"\n稳定事实、偏好与长期要求：\n"+oldItem, "有人 @ 了你", "甲: @你 晚安")
	changed[2].Content = strings.Replace(changed[2].Content, "别叫人全名。", "别刷屏。", 1)
	joined = appended(continueFrom(log, changed))
	for _, want := range []string{"【这个群的约定】别刷屏。", "【当前消息的对话对象】有人 @ 了你"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "长期记忆") {
		t.Fatalf("unchanged memory must be skipped: %q", joined)
	}
}

// 随发言者变化的工具规则在尾部单独成段：对话对象每条消息都变，规则没变就不跟着重发；
// 换了规则不同的人说话才整段再给，没有规则时也要写明。
func TestAppendContextSendsSpeakerToolRulesOnlyWhenTheyChange(t *testing.T) {
	admin := speakerToolRulesBlock("\nplatform 的群管操作对主人、群主和群管理员开放。")
	member := speakerToolRulesBlock("")
	turn := func(rules, target, current string) []llm.Message {
		return []llm.Message{
			// 头部给足量级，否则几条短消息就超过续接的两倍上限。
			{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
			{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: rules + "\n【当前消息的对话对象】\n" + target},
			{Role: llm.RoleUser, Content: current},
		}
	}
	appended := func(messages []llm.Message, log *appendContextLog) string {
		continuation := continueFrom(log, messages)
		if continuation == nil {
			t.Fatal("expected a continuation")
		}
		var parts []string
		for _, message := range continuation.Append {
			parts = append(parts, message.Content)
		}
		return strings.Join(parts, "|")
	}
	log := appendTestLog(t, turn(admin, `{"reply_target":"none"}`, "甲: 禁言乙"), "好")

	joined := appended(turn(admin, `{"reply_target":"self"}`, "甲: 再解禁"), log)
	if strings.Contains(joined, speakerToolRulesTitle) || strings.Contains(joined, "群管操作") {
		t.Fatalf("unchanged speaker rules were sent again: %q", joined)
	}
	if !strings.Contains(joined, `【当前消息的对话对象】`+"\n"+`{"reply_target":"self"}`) {
		t.Fatalf("the changed addressing block is missing: %q", joined)
	}

	joined = appended(turn(member, `{"reply_target":"self"}`, "丙: 我也要禁言他"), log)
	if !strings.Contains(joined, speakerToolRulesTitle) || !strings.Contains(joined, "没有额外的工具规则") || strings.Contains(joined, "群管操作") {
		t.Fatalf("a speaker without the rules must get an explicit empty block: %q", joined)
	}
}

// 实时时钟每轮都变，续接时只发带时间的句子，固定说明发过一次就不再发。
func TestAppendContextSendsOnlyNewClockSentences(t *testing.T) {
	clock := func(at string) string {
		return "当前时间：2026-11-21 " + at + " 星期六\n" + agent.RuntimeClockMarker + "2026-11-21 " + at + "（时区 +08，UTC+08:00）。这是可信实时时间；直接据此回答。\n" +
			"当前发言者所在时区：Asia/Tokyo；他那边现在是 " + at + "。换算由你来做。这条时区记于 2026-11-01（20 天前），不是实时位置。"
	}
	turn := func(at, current string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "人设头部" + strings.Repeat("。", 2000)},
			{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: clock(at)},
			{Role: llm.RoleUser, Content: current},
		}
	}
	log := appendTestLog(t, turn("17:26:43", "甲: 几点了"), "五点半")
	continuation := continueFrom(log, turn("17:29:06", "甲: 现在呢"))
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	var got string
	for _, message := range continuation.Append {
		if strings.Contains(message.Content, agent.RuntimeClockMarker) {
			got = message.Content
		}
	}
	want := "当前时间：2026-11-21 17:29:06 星期六\n" + agent.RuntimeClockMarker + "2026-11-21 17:29:06（时区 +08，UTC+08:00）。\n当前发言者所在时区：Asia/Tokyo；他那边现在是 17:29:06。"
	if got != want {
		t.Fatalf("clock = %q, want %q", got, want)
	}
}

func TestSplitContextBlocksRoundTrips(t *testing.T) {
	content := "开头一行\n【甲】一\n二\n【乙】三"
	blocks := splitContextBlocks(content)
	if len(blocks) != 3 || strings.Join(blocks, "\n") != content {
		t.Fatalf("blocks = %q", blocks)
	}
}

// 极简主聊天的尾部各段用独占一行的 <tag>…</tag> 分隔：标签段整块成段、内部不按「【」切，
// 后面跟着的段照常切开，拼回去和原文相同。
func TestSplitContextBlocksKeepsTaggedSections(t *testing.T) {
	content := "<claim_check>\n先调工具\n【不是标题】正文里的方括号\n</claim_check>\n散句\n<owner>\nuser_id=1\n</owner>\n【甲】一"
	blocks := splitContextBlocks(content)
	if strings.Join(blocks, "\n") != content {
		t.Fatalf("blocks do not round-trip: %q", blocks)
	}
	want := []string{"<claim_check>", "", "<owner>", "【甲】"}
	if len(blocks) != len(want) {
		t.Fatalf("blocks = %q", blocks)
	}
	for index, title := range want {
		if got := blockTitle(blocks[index]); got != title {
			t.Fatalf("block %d title = %q, want %q (%q)", index, got, title, blocks[index])
		}
	}
}

// 标签段和【】段一样按标题去重：没变的不重发，变了只补那一段，前缀只追加不改写。
func TestAppendContextSendsTaggedTailOnlyWhenChanged(t *testing.T) {
	tail := func(catalog string) string {
		return "<claim_check>\n先调工具再说已设好\n</claim_check>\n<sticker_catalog>\n想配表情包时挑一张：\n" + catalog + "\n</sticker_catalog>\n<owner>\nuser_id=1\n</owner>"
	}
	turn := func(catalog, current string) []llm.Message {
		return []llm.Message{
			{Role: llm.RoleSystem, Content: "<persona>\n人设头部\n</persona>"},
			{Role: llm.RoleUser, Content: "[历史 10:00] 甲: 早", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: tail(catalog)},
			{Role: llm.RoleUser, Content: current},
		}
	}
	appended := func(continuation *agent.Continuation) string {
		if continuation == nil {
			t.Fatal("expected a continuation")
		}
		var parts []string
		for _, message := range continuation.Append {
			parts = append(parts, message.Content)
		}
		return strings.Join(parts, "|")
	}
	log := appendTestLog(t, turn("- st_aaaaaaaa: 笑", "甲: 在吗"), "在的")
	log.overhead = 1 << 20

	joined := appended(continueFrom(log, turn("- st_aaaaaaaa: 笑", "甲: 吃了吗")))
	if !strings.HasSuffix(joined, "甲: 吃了吗") {
		t.Fatalf("current message missing: %q", joined)
	}
	for _, unwanted := range []string{"<claim_check>", "<sticker_catalog>", "<owner>"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("%q was already sent: %q", unwanted, joined)
		}
	}

	joined = appended(continueFrom(log, turn("- st_bbbbbbbb: 哭", "甲: 刷新了")))
	if !strings.Contains(joined, "<sticker_catalog>\n想配表情包时挑一张：\n- st_bbbbbbbb: 哭\n</sticker_catalog>") {
		t.Fatalf("changed catalog not re-sent as a whole: %q", joined)
	}
	for _, unwanted := range []string{"<claim_check>", "<owner>"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("unchanged %q re-sent: %q", unwanted, joined)
		}
	}
}

// 中间一轮失败不清空记录：下一轮接着上一次成功的请求续，不用整段重新组装。
func TestReplyTurnContinuesFromLastSuccessAfterFailure(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"在的"}}]`,
		`tool_calls:[{"id":"s3","name":"send","arguments":{"text":"好"}}]`,
	}}
	failing := false
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		if failing {
			return failingLLMProvider{err: errors.New("upstream down")}, nil
		}
		return provider, nil
	})
	turn := func(id, text string, at int64) {
		event := appendContextTestEvent()
		event.MessageID, event.RawMessage, event.Time = id, text, at
		event.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}}
		_, _ = runtime.replyTo(t.Context(), event, text)
	}
	base := appendContextTestEvent().Time
	turn("keep-1", "在吗", base)
	failing = true
	turn("keep-2", "失败这条", base+30)
	failing = false
	turn("keep-3", "继续", base+60)

	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	before, after := replies[0].Messages, replies[1].Messages
	for index, message := range before {
		got, want := after[index], message
		if got.Role != want.Role || appendContextText(got) != appendContextText(want) {
			t.Fatalf("third turn did not continue the first at %d", index)
		}
	}
}

// 11-02 生产样本：上一轮回复在记录里是不带标记的正文，下一轮历史区把同一条出站
// 消息按 reply 段渲染成带引用标记的 assistant 行，续接时不能再追加一遍。
func TestAppendContextSkipsOwnReplyRenderedWithQuoteMarker(t *testing.T) {
	const reply = "对，正好四个全是 y，y 家军实锤了"
	first := appendTestTurn([]string{"[历史 10:07:03] 池宇健: 我发现活跃的bot都是y开头的"}, "", "【当前需要回复的消息】池宇健: 我发现活跃的bot都是y开头的")
	transcript := append(append([]llm.Message(nil), first...), llm.Message{Role: llm.RoleAssistant, Content: reply})
	log := newAppendContextLog(&agent.Response{Transcript: transcript, ConversationKey: "k"}, appendContextHeadKey(first), estimateMessagesTokens(first), nil)
	if log == nil {
		t.Fatal("log not created")
	}
	second := appendTestTurn([]string{
		"[历史 10:07:03] 池宇健: 我发现活跃的bot都是y开头的",
		"[历史 10:07:17] 池宇健: 幽夜 月白 yuki 柚子",
		"[历史 10:07:58] suakitsu: 你们四个y  是要起y吗？",
	}, "", "【当前需要回复的消息】suakitsu: 你们四个y  是要起y吗？")
	second = append(second[:3], append([]llm.Message{{Role: llm.RoleAssistant, Content: `<diana-quote id="im_message_ab257222a6f8"/>` + reply}}, second[3:]...)...)
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	for _, message := range continuation.Append {
		if message.Role == llm.RoleAssistant {
			t.Fatalf("own reply appended again: %q", message.Content)
		}
	}
	if !strings.Contains(continuation.Append[0].Content, "幽夜 月白 yuki 柚子") {
		t.Fatalf("new history missing: %#v", continuation.Append)
	}

	// 真正新的一句话仍然照常追加。
	second[3].Content = `<diana-quote id="im_message_ab257222a6f8"/>哈哈 y 势力集结了，不过他们四个好像不太想带我玩`
	continuation = continueFrom(log, second)
	found := false
	for _, message := range continuation.Append {
		found = found || message.Role == llm.RoleAssistant && message.Content == second[3].Content
	}
	if !found {
		t.Fatalf("new reply missing: %#v", continuation.Append)
	}
}

// 历史里自己的发言是 send 调用加「已发送」：记录里已有的那句两半都不再追加，新的那句
// 两半一起追加，不留不成对的调用。
func TestAppendContextKeepsHistoryReplyPairsTogether(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "【当前需要回复的消息】甲: 在吗")
	log := appendTestLog(t, first, "在的")
	second := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:02] 乙: 吃了吗"}, "", "【当前需要回复的消息】乙: 吃了吗")
	old := agent.HistoryReplyMessages("old", `<diana-quote id="im_message_1"/>在的`)
	fresh := agent.HistoryReplyMessages("new", "刚吃完")
	history := append(append([]llm.Message{second[1]}, old...), second[2])
	history = append(history, fresh...)
	history[len(history)-1].CacheBreakpoint = true
	second[2].CacheBreakpoint = false
	second = append(append([]llm.Message{second[0]}, history...), second[3:]...)
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	var calls, results int
	for index, message := range continuation.Append {
		if !llm.IsHistoryReplyMessage(message) {
			continue
		}
		if message.Role == llm.RoleAssistant {
			calls++
			if text := llm.HistoryReplyText(message); text != "刚吃完" {
				t.Fatalf("already-sent reply appended again: %q", text)
			}
			if next := continuation.Append[index+1]; next.Role != llm.RoleTool || next.ToolCallID != message.ToolCalls[0].ID {
				t.Fatalf("call not followed by its result: %#v", continuation.Append)
			}
			continue
		}
		results++
	}
	if calls != 1 || results != 1 {
		t.Fatalf("calls=%d results=%d in %#v", calls, results, continuation.Append)
	}
}

// auditBlockingProvider 让第一次发送前审核停住，等测试把同一个人的补充消息并进来。
type auditBlockingProvider struct {
	*sequenceLLMProvider
	once         sync.Once
	auditStarted chan struct{}
	releaseAudit chan struct{}
}

func (p *auditBlockingProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, directReplyTopicPrompt) {
			return &llm.GenerateResponse{Text: `{"relation":"supplement","confidence":0.99}`}, nil
		}
		if strings.Contains(message.Content, "发送前审核器") {
			p.once.Do(func() {
				close(p.auditStarted)
				<-p.releaseAudit
			})
		}
	}
	return p.sequenceLLMProvider.Generate(ctx, req)
}

// 11-04 生产：回复答好了正在审核，对方补了个表情，这一版因为漏了补充被丢掉重来。
// 续接记录里还留着那条没发出的草稿，重来的一版以为「刚答过」就静默了，问题被漏掉。
func TestSupplementedReplyDoesNotContinueFromDiscardedDraft(t *testing.T) {
	disabled := false
	provider := &auditBlockingProvider{
		sequenceLLMProvider: &sequenceLLMProvider{replies: []string{
			`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"只回答第一条的草稿"}}]`,
			`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"两条一起回答"}}]`,
		}},
		auditStarted: make(chan struct{}), releaseAudit: make(chan struct{}),
	}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true), BotReplyLoopDetectionEnabled: &disabled},
		channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })

	root := directedGroupMessage("root", "user-1", "你是什么模型")
	runtime.noteDirectedInbound(root)
	runtime.remember(root)
	done := make(chan error, 1)
	go func() {
		_, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), root, root.RawMessage, "replied")
		done <- err
	}()
	select {
	case <-provider.auditStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("send audit did not start")
	}
	followUp := directedGroupMessage("follow-up", "user-1", "顺便说下上下文多长")
	runtime.noteDirectedInbound(followUp)
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), followUp); handled || outcome != "merged_into_reply" {
		t.Fatalf("follow-up handled=%v outcome=%q", handled, outcome)
	}
	close(provider.releaseAudit)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("merged reply did not finish")
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 || sent[0].Text != "两条一起回答" {
		t.Fatalf("sent=%#v", sent)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want draft plus regeneration", len(replies))
	}
	for _, message := range replies[1].Messages {
		if strings.Contains(appendContextText(message), "只回答第一条的草稿") {
			t.Fatalf("regeneration still sees the discarded draft: %s %q", message.Role, appendContextText(message))
		}
		for _, call := range message.ToolCalls {
			if text, _ := call.Arguments["text"].(string); strings.Contains(text, "只回答第一条的草稿") {
				t.Fatalf("regeneration still sees the discarded draft call: %#v", call)
			}
		}
	}
}

// 11-22 生产：上一版搜到 GTA6 已经发售，对方又连发几条，整轮重来时搜索结果被丢掉，
// 重来那版没再搜，凭旧印象答错。重来的一版要带着上一版执行过的工具调用和结果。
func TestSupplementedReplyCarriesExecutedTools(t *testing.T) {
	disabled := false
	provider := &auditBlockingProvider{
		sequenceLLMProvider: &sequenceLLMProvider{replies: []string{
			`tool_calls:[{"id":"h1","name":"search","arguments":{"action":"chat","limit":5}}]`,
			`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"只回答第一条的草稿"}}]`,
			`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"两条一起回答"}}]`,
		}},
		auditStarted: make(chan struct{}), releaseAudit: make(chan struct{}),
	}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true), BotReplyLoopDetectionEnabled: &disabled},
		channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })

	root := directedGroupMessage("root", "user-1", "GTA6 算是烂了")
	runtime.noteDirectedInbound(root)
	runtime.remember(root)
	done := make(chan error, 1)
	go func() {
		_, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), "root-turn"), root, root.RawMessage, "replied")
		done <- err
	}()
	select {
	case <-provider.auditStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("send audit did not start")
	}
	followUp := directedGroupMessage("follow-up", "user-1", "游戏科学将替代 R 星")
	runtime.noteDirectedInbound(followUp)
	if _, _, handled, outcome := runtime.prepareMessageEvent(context.Background(), followUp); handled || outcome != "merged_into_reply" {
		t.Fatalf("follow-up handled=%v outcome=%q", handled, outcome)
	}
	close(provider.releaseAudit)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("merged reply did not finish")
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 || sent[0].Text != "两条一起回答" {
		t.Fatalf("sent=%#v", sent)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 3 {
		t.Fatalf("reply requests = %d, want tool step, draft and regeneration", len(replies))
	}
	carriedCall, carriedResult := false, false
	for _, message := range replies[2].Messages {
		for _, call := range message.ToolCalls {
			carriedCall = carriedCall || call.ID == "h1"
		}
		carriedResult = carriedResult || (message.Role == llm.RoleTool && message.ToolCallID == "h1")
		for _, call := range message.ToolCalls {
			if text, _ := call.Arguments["text"].(string); strings.Contains(text, "只回答第一条的草稿") {
				t.Fatalf("regeneration still sees the discarded draft call: %#v", call)
			}
		}
	}
	if !carriedCall || !carriedResult {
		t.Fatalf("regeneration lacks the first attempt's tool exchange: %#v", replies[2].Messages)
	}
}

func appendContextTestEvent() MessageEvent {
	return MessageEvent{
		Kind:           EventKindGroup,
		SelfID:         "42",
		GroupID:        "20001",
		UserID:         "10001",
		MessageID:      "append-1",
		SenderName:     "Alice",
		RawMessage:     "帮我查下端口怎么被占了",
		Segments:       []MessageSegment{{Type: "text", Data: map[string]string{"text": "帮我查下端口怎么被占了"}}},
		proactiveReply: true,
	}
}

// 发言前面的历史工具调用跟着那条发言走：记录里已有的那句连同它的调用都不再追加，新的
// 那句连同调用和占位结果一起追加，每个调用后面都跟着自己的结果。
func TestAppendContextKeepsHistoryToolCallsWithTheirReply(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 早"}, "", "【当前需要回复的消息】甲: 画只猫")
	log := appendTestLog(t, first, "排上了")
	second := appendTestTurn([]string{"[历史 10:00] 甲: 早", "[历史 10:02] 乙: 再画只狗"}, "", "【当前需要回复的消息】乙: 图呢")
	call := []llm.ToolCall{{Name: "image", Arguments: map[string]any{"prompt": "猫"}}}
	old := append(agent.HistoryToolMessages("old", call), agent.HistoryReplyMessages("old", "排上了")...)
	call[0].Arguments = map[string]any{"prompt": "狗"}
	fresh := append(agent.HistoryToolMessages("new", call), agent.HistoryReplyMessages("new", "狗也排上了")...)
	history := append(append([]llm.Message{second[1]}, old...), second[2])
	history = append(history, fresh...)
	history[len(history)-1].CacheBreakpoint = true
	second[2].CacheBreakpoint = false
	second = append(append([]llm.Message{second[0]}, history...), second[3:]...)
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	var prompts []string
	for index, message := range continuation.Append {
		if !llm.IsHistoryToolMessage(message) || message.Role != llm.RoleAssistant {
			continue
		}
		prompts = append(prompts, message.ToolCalls[0].Arguments["prompt"].(string))
		if next := continuation.Append[index+1]; next.Role != llm.RoleTool || next.ToolCallID != message.ToolCalls[0].ID {
			t.Fatalf("call not followed by its result: %#v", continuation.Append)
		}
		if reply := continuation.Append[index+2]; llm.HistoryReplyText(reply) != "狗也排上了" {
			t.Fatalf("tool call not followed by its reply: %#v", reply)
		}
	}
	if len(prompts) != 1 || prompts[0] != "狗" {
		t.Fatalf("appended tool calls = %q in %#v", prompts, continuation.Append)
	}
}

// 上一轮隔得久、同一模型这个间隔的续接实测命中很低：续接比整份重组还贵，这一轮重新组装，
// 不接在上一轮后面；记录也换成这次重组的那份。
func TestReplyTurnRebuildsWhenCacheMeasuredCold(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"在的"}}]`,
		`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"吃过了"}}]`,
	}}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	first := appendContextTestEvent()
	first.MessageID, first.RawMessage = "append-1", "在吗"
	first.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}}
	if _, err := runtime.replyTo(t.Context(), first, first.RawMessage); err != nil {
		t.Fatal(err)
	}
	log := runtime.appendContexts.get(appendContextKey(first))
	if log == nil || log.at.IsZero() {
		t.Fatalf("first turn must record when it ran: %#v", log)
	}
	// 模拟前缀比新一轮完整组装更长（多轮累积后的典型场景），此时缓存变冷续接比重组更贵。
	log.prefix = append(append([]llm.Message(nil), log.prefix...), llm.Message{Role: llm.RoleUser, Content: strings.Repeat("旧历史背景。", 400)})
	log.at = log.at.Add(-45 * time.Minute)
	runtime.appendWarmth.samples = map[string][]cacheWarmthSample{}
	for range cacheWarmthMinSamples {
		runtime.appendWarmth.samples[log.model] = append(runtime.appendWarmth.samples[log.model], cacheWarmthSample{idle: 40 * time.Minute, hit: 0.05})
	}
	second := appendContextTestEvent()
	second.MessageID, second.RawMessage, second.Time = "append-2", "吃了吗", first.Time+2700
	second.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "吃了吗"}}}
	if _, err := runtime.replyTo(t.Context(), second, second.RawMessage); err != nil {
		t.Fatal(err)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	before, after := replies[0].Messages, replies[1].Messages
	if len(after) > len(before) {
		if reply := after[len(before)]; reply.Role == llm.RoleAssistant && len(reply.ToolCalls) == 1 && reply.ToolCalls[0].Arguments["text"] == "在的" {
			t.Fatal("cold cache must rebuild instead of continuing after the previous request")
		}
	}
	if rebuilt := runtime.appendContexts.get(appendContextKey(second)); rebuilt == nil || rebuilt == log {
		t.Fatal("the rebuilt request must replace the old record")
	}
}

// 后台或工具遗忘一条记忆时，只有当该记忆实际出现在当前会话的续接前缀中才作废热缓存；
// 忘掉一条根本没进入本轮前缀的旧记忆不应无故清空整份 80K 续接前缀，也不应拦下在途回复的写回。
func TestAppendContextForgetOnlyInvalidatesWhenPresentInPrefix(t *testing.T) {
	var store appendContextStore
	const key = "bot\x00group:20001"

	prefixWithMemory := appendTestTurn(
		[]string{"[历史 10:00] 甲: 早"},
		appendContextMemoryTitle+"】\n当前发言者：甲\n稳定事实、偏好与长期要求：\n- [偏好｜饮食｜记于 2026-11-28（星期六）] 甲：甲不吃香菜\n- [事实｜项目｜记于 2026-11-28（星期六）] 本会话：摘要过长截断... [memory_id=mem-compact-1]",
		"【当前需要回复的消息】甲: 午饭吃啥",
	)
	hotLog := appendTestLog(t, prefixWithMemory, "去吃拉面吧")
	store.put(key, hotLog)

	// 模拟一轮在途回复开始前拿到代数。
	inFlightGen := store.generation(key)

	// 1. 忘掉一条根本不在前缀里的记忆：热缓存必须保留。
	if invalidated := store.invalidateForForgottenMemories(key, "乙要求使用合并转发"); invalidated {
		t.Fatal("不在当前前缀里的记忆被遗忘时，不该作废热缓存")
	}
	if got := store.get(key); got != hotLog {
		t.Fatalf("无关记忆遗忘后热缓存被清空了: %#v", got)
	}

	// 在途回复完成的新前缀也不含那条无关记忆：应当照常写回，不该因代数变化被丢弃。
	nextLog := appendTestLog(t, prefixWithMemory, "那就去拉面店")
	if saved := store.putIfNotForgotten(key, inFlightGen, nextLog); !saved {
		t.Fatal("在途回复的新前缀不含被遗忘记忆，应当允许写回")
	}
	if got := store.get(key); got != nextLog {
		t.Fatalf("写回后的记录不对: %#v", got)
	}

	// 2. 忘掉一条确实在前缀里的记忆：必须立刻作废，且拦下仍含该记忆的在途旧前缀写回。
	inFlightStaleGen := store.generation(key)
	if invalidated := store.invalidateForForgottenMemories(key, "甲不吃香菜"); !invalidated {
		t.Fatal("当前前缀包含被遗忘记忆时，应当立刻作废")
	}
	if got := store.get(key); got != nil {
		t.Fatalf("包含已删记忆的前缀未被清空: %#v", got)
	}
	if saved := store.putIfNotForgotten(key, inFlightStaleGen, nextLog); saved {
		t.Fatal("在途回复的新前缀仍含刚遗忘的记忆，不能写回覆盖作废")
	}
	if got := store.get(key); got != nil {
		t.Fatalf("被拦截后缓存仍应保持为空: %#v", got)
	}

	// 3. 紧凑召回截断的记忆通过 [memory_id=...] 也能精准命中并作废。
	store.put(key, hotLog)
	if invalidated := store.invalidateForForgottenMemories(key, "[memory_id=mem-compact-1]"); !invalidated {
		t.Fatal("通过 memory_id 标记应能命中紧凑召回记忆并作废")
	}
	if got := store.get(key); got != nil {
		t.Fatalf("命中 memory_id 后前缀应清空: %#v", got)
	}
}

func TestAppendContextHandlesCoalescedHistoryReplies(t *testing.T) {
	first := appendTestTurn([]string{"[历史 10:00] 甲: 讲讲看"}, "", "【当前需要回复的消息】甲: 分两条说说")
	log := appendTestLog(t, first, "第一条"+notificationSplitMarker+"第二条")

	// 1. 合并后的历史回复两段都已经发过：续接时整条跳过，不重复追加。
	second := appendTestTurn([]string{"[历史 10:00] 甲: 讲讲看"}, "", "【当前需要回复的消息】甲: 好的")
	alreadyMerged := agent.HistoryReplyMessages("m1", "第一条"+notificationSplitMarker+"第二条")
	alreadyMerged[len(alreadyMerged)-1].CacheBreakpoint = true
	second[1].CacheBreakpoint = false
	reqAllSent := append(append([]llm.Message{second[0], second[1]}, alreadyMerged...), second[2:]...)
	cont := continueFrom(log, reqAllSent)
	if cont == nil {
		t.Fatal("expected continuation")
	}
	for _, msg := range cont.Append {
		if llm.IsHistoryReplyMessage(msg) {
			t.Fatalf("already-sent coalesced reply should be skipped: %#v", msg)
		}
	}

	// 2. 合并后的历史回复前两段已发、第三段是新补发的：续接只追加未发的第三段，且不改动原消息。
	partial := agent.HistoryReplyMessages("m2", "第一条"+notificationSplitMarker+"第二条"+notificationSplitMarker+"后来新补的第三条")
	partial[len(partial)-1].CacheBreakpoint = true
	reqPartial := append(append([]llm.Message{second[0], second[1]}, partial...), second[2:]...)
	cont = continueFrom(log, reqPartial)
	if cont == nil {
		t.Fatal("expected continuation for partial coalesced reply")
	}
	var appendedReplies []string
	for _, msg := range cont.Append {
		if msg.Role == llm.RoleAssistant && llm.IsHistoryReplyMessage(msg) {
			appendedReplies = append(appendedReplies, llm.HistoryReplyText(msg))
		}
	}
	if len(appendedReplies) != 1 || appendedReplies[0] != "后来新补的第三条" {
		t.Fatalf("appendedReplies = %#v, want only unsent third bubble", appendedReplies)
	}
	if got := llm.HistoryReplyText(partial[0]); !strings.Contains(got, "第一条") {
		t.Fatalf("source message mutated in place: %q", got)
	}
}

func TestAppendContextExceedsBudget(t *testing.T) {
	// 128K 模型（inputBudget=126848，85% 软水位=107820）：
	// 续接还没触及 85% 时继续续接；一旦超过 85% 且重组后能落回软水位内，提前干净重组。
	const budget = int64(126848)
	if appendContextExceedsBudget(100000, 75000, budget) {
		t.Fatal("below 85% soft limit must continue")
	}
	if !appendContextExceedsBudget(110000, 75000, budget) {
		t.Fatal("above 85% soft limit with much shorter rebuild must rebuild before pretrim")
	}
	// 小窗口模型（如 32K，budget=27648，85%=23500）：重组本身 25K 已高于 85%，
	// 此时在 26K 处不该每轮误重组，只有真的越过 100% 硬预算且重组更短时才换新。
	const smallBudget = int64(27648)
	if appendContextExceedsBudget(26000, 25000, smallBudget) {
		t.Fatal("tight window where full rebuild is also above 85% must not rebuild prematurely")
	}
	if !appendContextExceedsBudget(28000, 25000, smallBudget) {
		t.Fatal("exceeding hard budget when rebuild is shorter must rebuild")
	}
	// 重组不比续接短时不换新，免得白付冷前缀。
	if appendContextExceedsBudget(28000, 29000, smallBudget) {
		t.Fatal("must not rebuild when full assembly is not shorter than continuation")
	}
	if appendContextExceedsBudget(100000, 75000, 0) {
		t.Fatal("zero budget must be ignored")
	}
}

// 续接前缀还没到两倍上限，但已经逼近模型输入预算（85% 软水位）时，必须提前干净重组，
// 避免落入 pretrimBudgetText 每轮切头导致缓存连环劈断。
func TestReplyTurnRebuildsBeforeInputBudgetPretrim(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{
		`tool_calls:[{"id":"s1","name":"send","arguments":{"text":"在的"}}]`,
		`tool_calls:[{"id":"s2","name":"send","arguments":{"text":"吃过了"}}]`,
	}}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	first := appendContextTestEvent()
	first.MessageID, first.RawMessage = "budget-1", "在吗"
	first.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}}
	if _, err := runtime.replyTo(t.Context(), first, first.RawMessage); err != nil {
		t.Fatal(err)
	}
	log := runtime.appendContexts.get(appendContextKey(first))
	if log == nil {
		t.Fatal("first turn must record append context")
	}
	var firstReq llm.GenerateRequest
	for _, req := range provider.requestsSnapshot() {
		if len(req.Tools) > 0 {
			firstReq = req
		}
	}
	fullWithTools := llm.PlanInputBudget(firstReq, 0).TextTokens
	// 往前缀里塞一段历史，使其仍远低于两倍上限（不触发 too_long），但超过 85% 预算水位。
	padding := llm.Message{Role: llm.RoleUser, Content: strings.Repeat("群聊旧历史。", 450), Priority: llm.MessagePriorityHistory}
	log.prefix = append(append([]llm.Message(nil), log.prefix...), padding)
	log.index()
	paddedTokens := estimateMessagesTokens(log.prefix) + llm.PlanInputBudget(llm.GenerateRequest{Tools: firstReq.Tools}, 0).TextTokens
	if paddedTokens >= appendContextGrowthLimit*fullWithTools {
		t.Fatalf("test setup error: padded=%d must stay below 2x full=%d so too_long does not trigger", paddedTokens, fullWithTools)
	}
	// 选一个输入预算：让 fullWithTools <= 85% budget，而 paddedTokens > 85% budget。
	targetBudget := (fullWithTools*100/appendContextBudgetTargetPercent + paddedTokens*100/appendContextBudgetTargetPercent) / 2
	if !appendContextExceedsBudget(paddedTokens, fullWithTools, targetBudget) {
		t.Fatalf("test setup error: targetBudget=%d full=%d padded=%d", targetBudget, fullWithTools, paddedTokens)
	}
	// InputTokenBudget = window - reserve - safetyReserve，反推 contextBudgetCap。
	capWindow := targetBudget + llm.DefaultMaxOutputTokens + 1024
	if actual := llm.InputTokenBudget(capWindow, llm.DefaultMaxOutputTokens); actual != targetBudget {
		capWindow += targetBudget - actual
	}

	second := appendContextTestEvent()
	second.MessageID, second.RawMessage, second.Time = "budget-2", "吃了吗", first.Time+30
	second.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "吃了吗"}}}
	if _, err := runtime.replyTo(withContextBudgetCap(t.Context(), capWindow), second, second.RawMessage); err != nil {
		t.Fatal(err)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	for _, message := range replies[1].Messages {
		if message.Content == budgetPretrimMarker {
			t.Fatal("over_budget rebuild must avoid triggering pretrimBudgetText")
		}
		if strings.Contains(message.Content, "群聊旧历史。") {
			t.Fatal("over_budget must rebuild fresh instead of continuing with the padded prefix")
		}
	}
	if rebuilt := runtime.appendContexts.get(appendContextKey(second)); rebuilt == nil || rebuilt == log {
		t.Fatal("the rebuilt request must replace the oversized append context log")
	}
}

// 12-05 生产：续接只认旧的「[历史」行首，#1753 改成「[12-05 01:05:00 #id]」后群里没
// 人接的发言全被当成摘要丢掉，机器人的回复前面也没有触发它的那句话；主聊天每轮还插一条
// 运行时钟，十几轮后前缀里夹着十几条过期时钟。第二轮要带上中间没人接的群消息，且
// 前缀里不再有运行时钟。
func TestReplyTurnContinuationCarriesUnrepliedGroupMessages(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"在的", "吃过了"}}
	runtime := NewRuntime(BotConfig{AgentEnabled: true, BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	base := time.Now().Add(-time.Minute).Unix()
	first := appendContextTestEvent()
	first.MessageID, first.RawMessage, first.Time = "append-1", "在吗", base
	first.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": first.RawMessage}}}
	runtime.remember(first)
	if _, err := runtime.replyTo(t.Context(), first, first.RawMessage); err != nil {
		t.Fatal(err)
	}
	chatter := appendContextTestEvent()
	chatter.MessageID, chatter.RawMessage, chatter.Time = "chatter-1", "我刚把棋盘贴出来了", base+10
	chatter.UserID, chatter.SenderName = "10003", "Carol"
	chatter.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": chatter.RawMessage}}}
	runtime.remember(chatter)
	second := appendContextTestEvent()
	second.MessageID, second.RawMessage, second.Time = "append-2", "吃了吗", base+20
	second.UserID, second.SenderName = "10002", "Bob"
	second.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": second.RawMessage}}}
	runtime.remember(second)
	if _, err := runtime.replyTo(t.Context(), second, second.RawMessage); err != nil {
		t.Fatal(err)
	}
	var replies []llm.GenerateRequest
	for _, request := range provider.requestsSnapshot() {
		if len(request.Tools) > 0 {
			replies = append(replies, request)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply requests = %d, want 2", len(replies))
	}
	before, after := replies[0].Messages, replies[1].Messages
	if len(after) <= len(before) {
		t.Fatalf("second request did not continue the first: %d vs %d", len(after), len(before))
	}
	found := false
	for _, message := range after[len(before):] {
		if strings.Contains(appendContextText(message), "我刚把棋盘贴出来了") {
			found = true
		}
	}
	if !found {
		t.Fatalf("unreplied group message missing from continuation: %#v", after[len(before):])
	}
	for _, message := range after {
		if strings.Contains(message.Content, agent.RuntimeClockMarker) {
			t.Fatalf("main chat should not inject a runtime clock message: %.200q", message.Content)
		}
	}
	current := appendContextText(after[len(after)-1])
	if !strings.Contains(current, time.Unix(second.Time, 0).In(profileLocation(second.ProfileID)).Format("2006-01-02 15:04:05")) {
		t.Fatalf("current message should carry its full date and time: %q", current)
	}
}

func TestIsHistoryLineMatchesRenderedPrefixes(t *testing.T) {
	for _, line := range []string{"[历史] 甲: 早", "[历史 2026-12-01 10:00:00] 甲: 早", "[12-05 01:05:00 #9500] 甲: 早", "[12-05 01:05:00] 甲: 早", "[#9500] 甲: 早"} {
		if !isHistoryLine(line) {
			t.Fatalf("%q should be a history line", line)
		}
	}
	for _, line := range []string{"[2026-12-06 01:27:53（UTC+08:00） 星期日 #m1] 甲: 生图", "【记忆线索】", "[图片] 甲"} {
		if isHistoryLine(line) {
			t.Fatalf("%q should not be a history line", line)
		}
	}
}

// 记忆线索和笔记命中每轮按当前消息重新检索，同一条 12-05 生产在一份续接请求里叠了
// 7 份。续接只发上文没有的条目，全都发过就整段不发。
func TestAppendContextSendsOnlyNewMemoryCueItems(t *testing.T) {
	cue := func(items ...string) string {
		return strings.TrimSuffix(memoryCuePromptPrefix+strings.Join(items, "\n"), "\n")
	}
	turn := func(history []string, cueText, current string) []llm.Message {
		messages := appendTestTurn(history, "", current)
		last := messages[len(messages)-1]
		messages = append(messages[:len(messages)-1], llm.Message{Role: llm.RoleUser, Content: cueText, Priority: llm.MessagePriorityMemory}, last)
		return messages
	}
	first := turn([]string{"[12-05 10:00:00 #1] 甲: 早"}, cue("- Diana（12-05）：irony 询问简历", "- 象棋（12-05）：黑方凭据在工作区"), "甲: 在吗")
	log := appendTestLog(t, first, "在的")
	second := turn([]string{"[12-05 10:00:00 #1] 甲: 早", "[12-05 10:01:00 #2] 乙: 下棋吗"}, cue("- Diana（12-05）：irony 询问简历", "- 牛奶猫（12-05）：说牛奶好喝喵"), "乙: 下棋吗")
	continuation := continueFrom(log, second)
	if continuation == nil {
		t.Fatal("expected a continuation")
	}
	var joined []string
	for _, message := range continuation.Append {
		joined = append(joined, message.Content)
	}
	text := strings.Join(joined, "\n")
	if strings.Count(text, "irony 询问简历") != 0 || !strings.Contains(text, "牛奶猫（12-05）") || !strings.Contains(text, "【记忆线索") {
		t.Fatalf("cue items not deduplicated: %q", text)
	}
	if !strings.Contains(text, "[12-05 10:01:00 #2] 乙: 下棋吗") {
		t.Fatalf("new history line missing: %q", text)
	}
	third := turn([]string{"[12-05 10:00:00 #1] 甲: 早"}, cue("- Diana（12-05）：irony 询问简历"), "甲: 还在吗")
	if continuation = continueFrom(log, third); continuation == nil {
		t.Fatal("expected a continuation")
	}
	for _, message := range continuation.Append {
		if strings.Contains(message.Content, "记忆线索") {
			t.Fatalf("fully seen cue block should be dropped: %q", message.Content)
		}
	}
}
