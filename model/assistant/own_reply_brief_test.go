// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"reflect"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func briefSendCall(id string, parts ...string) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: agent.FinalizeToolName, Arguments: map[string]any{"messages": parts}}
}

func TestBriefOwnReplyTextKeepsFirstClausePerLine(t *testing.T) {
	cases := map[string]string{
		"黑产这行现在蹲号子的速度比出金快多了，条子顺着链子摸人一抓一个准。真手痒就去打靶场": "黑产这行现在蹲号子的速度比出金快多了",
		"诶，这个我也想知道答案到底是什么呢真的很好奇这个问题到底应该怎么回答才算对吧":    "诶，这个我也想知道答案到底是什么呢真的很好奇这个问题到底应该",
		"不干": "不干",
		`<diana-quote id="m_1"/>不去不去，这玩笑接不了（）<diana-message/>刚还在说灰帽披露都被起诉，真往黑了干那是进去吃饭的问题`: `<diana-quote id="m_1"/>不去不去` + "\n" + "刚还在说灰帽披露都被起诉",
	}
	for input, want := range cases {
		if got := briefOwnReplyText(input); got != want {
			t.Errorf("briefOwnReplyText(%q) = %q, want %q", input, got, want)
		}
	}
}

// 群聊主回复里，机器人以前说过的话（纯文本、send 调用、按聊天记录拼的历史发言调用）每行只留
// 第一个分句；真干过活的工具调用和本轮工具循环原样不动。
func TestBriefOwnRepliesOnlyTouchesPastReplies(t *testing.T) {
	history := agent.HistoryReplyMessages("h1", "早上好呀，今天也要元气满满<diana-message/>记得吃早饭")
	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设，规则很长"},
		{Role: llm.RoleUser, Content: "[12-07 10:00:00 #m_1] 晴天（u_1）: 早，今天好冷"},
		history[0], history[1],
		{Role: llm.RoleAssistant, Content: "第一句很长很长，后面还有补充\n第二句也很长，再补一句"},
		{Role: llm.RoleUser, Content: "[12-07 10:02:00 #m_3] 雨天（u_2）: 查一下"},
		{Role: llm.RoleAssistant, Content: "我去查查，等一下", ToolCalls: []llm.ToolCall{{ID: llm.HistoryToolCallIDPrefix + "x", Name: "search"}}},
		{Role: llm.RoleTool, ToolCallID: llm.HistoryToolCallIDPrefix + "x", ToolName: "search", Content: "（结果略）"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{briefSendCall("s1", "查到这个项目了，是去年开源的", "链接在这")}},
		{Role: llm.RoleTool, ToolCallID: "s1", ToolName: agent.FinalizeToolName, Content: "已发送"},
		{Role: llm.RoleUser, Content: "[12-07 10:03:00 #m_4] 晴天（u_1）: 当前消息"},
		{Role: llm.RoleAssistant, Content: "本轮中途消息，很长很长很长", ToolCalls: []llm.ToolCall{briefSendCall("s2", "本轮中途消息，很长很长很长")}},
	}
	got := briefOwnReplies(messages)
	if got[2].ToolCalls[0].Arguments["messages"].([]string)[0] != "早上好呀" || got[2].ToolCalls[0].Arguments["messages"].([]string)[1] != "记得吃早饭" {
		t.Fatalf("历史发言调用没压短: %#v", got[2].ToolCalls[0].Arguments)
	}
	if got[4].Content != "第一句很长很长\n第二句也很长" {
		t.Fatalf("纯文本发言没压短: %q", got[4].Content)
	}
	if !reflect.DeepEqual(got[6], messages[6]) || !reflect.DeepEqual(got[7], messages[7]) {
		t.Fatalf("干活的工具调用要原样保留: %#v", got[6:8])
	}
	if parts := got[8].ToolCalls[0].Arguments["messages"].([]string); !reflect.DeepEqual(parts, []string{"查到这个项目了", "链接在这"}) {
		t.Fatalf("send 调用没压短: %#v", parts)
	}
	for _, index := range []int{0, 1, 3, 5, 9, 10, 11} {
		if !reflect.DeepEqual(got[index], messages[index]) {
			t.Fatalf("第 %d 条不该动: %#v", index, got[index])
		}
	}
	if messages[4].Content != "第一句很长很长，后面还有补充\n第二句也很长，再补一句" || messages[8].ToolCalls[0].Arguments["messages"].([]string)[0] != "查到这个项目了，是去年开源的" {
		t.Fatal("不能改到调用方的原切片")
	}
	plain := []llm.Message{{Role: llm.RoleUser, Content: "早"}, {Role: llm.RoleAssistant, Content: "早呀"}, {Role: llm.RoleUser, Content: "在吗"}}
	if same := briefOwnReplies(plain); &same[0] != &plain[0] {
		t.Fatal("没有要改的应原样返回")
	}
}

// 改写只看消息本身：下一轮续接时前缀是上一轮请求加上上一轮的回复，改写后的前缀要和
// 上一轮实际发出的请求逐条一致，前缀缓存才命中。
func TestBriefOwnRepliesKeepsContinuationPrefixStable(t *testing.T) {
	turn := []llm.Message{
		{Role: llm.RoleSystem, Content: "人设"},
		{Role: llm.RoleUser, Content: "[12-07 10:00:00 #m_1] 晴天（u_1）: 早"},
		{Role: llm.RoleAssistant, Content: "早呀，今天起得好早，是要去上课吗"},
		{Role: llm.RoleUser, Content: "[12-07 10:01:00 #m_2] 晴天（u_1）: 在吗"},
		{Role: llm.RoleSystem, Content: "现在是 10:01"},
	}
	sent := briefOwnReplies(append([]llm.Message(nil), turn...))
	next := append(append([]llm.Message(nil), turn...),
		llm.Message{Role: llm.RoleAssistant, Content: "在的在的，刚刚在看番，有什么事情找我吗"},
		llm.Message{Role: llm.RoleUser, Content: "[12-07 10:02:00 #m_3] 雨天（u_2）: 好"},
	)
	resent := briefOwnReplies(next)
	if !reflect.DeepEqual(resent[:len(sent)], sent) {
		t.Fatalf("续接前缀变了:\nsent=%#v\nnext=%#v", sent, resent)
	}
	if resent[len(sent)].Content != "在的在的" {
		t.Fatalf("上一轮的回复也要压短: %#v", resent[len(sent)])
	}
}

type briefReplyCaptureProvider struct{ messages []llm.Message }

func (p *briefReplyCaptureProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.messages = req.Messages
	return &llm.GenerateResponse{Text: "ok"}, nil
}

// 只改群聊主回复：私聊是一对一对话，后台、子任务这些旁路调用也不动。
func TestBriefOwnRepliesOnlyForGroupReplies(t *testing.T) {
	r := NewRuntime(BotConfig{Name: "Diana"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	messages := []llm.Message{
		{Role: llm.RoleUser, Content: "早"},
		{Role: llm.RoleAssistant, Content: "早上好呀，今天起得好早"},
		{Role: llm.RoleUser, Content: "在吗"},
	}
	run := func(ctx context.Context) []llm.Message {
		capture := &briefReplyCaptureProvider{}
		wrapped := r.withBriefOwnRepliesRun(ctx, func(provider LLMProvider) (string, error) {
			_, err := provider.Generate(ctx, llm.GenerateRequest{Messages: messages})
			return "", err
		})
		if _, err := wrapped(capture); err != nil {
			t.Fatal(err)
		}
		return capture.messages
	}
	group := withModelConfigEvent(context.Background(), MessageEvent{Kind: EventKindGroup, GroupID: "100200"})
	if got := run(group); got[1].Content != "早上好呀" {
		t.Fatalf("群聊主回复要压短: %#v", got)
	}
	private := withModelConfigEvent(context.Background(), MessageEvent{Kind: EventKindPrivate, UserID: "10001"})
	if got := run(private); got[1].Content != messages[1].Content {
		t.Fatalf("私聊不改: %#v", got)
	}
	if got := run(withLLMUsagePurpose(group, "memory_extract")); got[1].Content != messages[1].Content {
		t.Fatalf("旁路调用不改: %#v", got)
	}
}
