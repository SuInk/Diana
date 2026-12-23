// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestStripOwnHistoryLaugh(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"句尾", "手气不错www", "手气不错"},
		{"多行", "第一句wwww\n第二句 WWW", "第一句\n第二句"},
		{"夹在两句中间", "去了也是送分www你们缺人吗", "去了也是送分 你们缺人吗"},
		{"后面有标点或空格", "笑死www，走了www 再见", "笑死，走了 再见"},
		{"网址", "看 www.example.com 和 https://www.example.com/a", "看 www.example.com 和 https://www.example.com/a"},
		{"账号名", "@demowww 和 demowwwbot", "@demowww 和 demowwwbot"},
		{"代码", "用 `echo www` 试试\n```\nwww\n```", "用 `echo www` 试试\n```\nwww\n```"},
		{"只有笑声", "www", "www"},
		{"两个 w 不算", "好耶ww", "好耶ww"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripOwnHistoryLaugh(tc.in); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// 历史回复和上一轮回复都要清，别人的发言原样保留；同一句回复不能因此重复出现。
func TestTranscriptStripsOnlyOwnLaugh(t *testing.T) {
	cfg := BotConfig{Name: "Diana", BotAccount: "10000"}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "30001", MessageID: "9", Time: 500}
	key := replySessionKey(event)
	build := func(current string) transcriptBuild {
		return r.transcriptContext(key, event, cfg, []llm.Message{
			{Role: llm.RoleUser, Content: "[12-21 20:00:00 #1] 小明（30001）: 群友笑www", Priority: llm.MessagePriorityHistory, SourceKey: "1", HistoryTime: 100},
			{Role: llm.RoleAssistant, Content: "旧回复www", Priority: llm.MessagePriorityHistory, SourceKey: "2", HistoryTime: 101},
			{Role: llm.RoleUser, Content: current, Priority: llm.MessagePriorityCurrent},
		})
	}
	first := build("接着说")
	first.turn.setReply("新回复www", "", 0)
	r.transcriptTurns.putUndoable(nil, key, first.generation, first.turn)
	next := r.transcriptContext(key, event, cfg, []llm.Message{
		{Role: llm.RoleAssistant, Content: "新回复www", Priority: llm.MessagePriorityHistory, SourceKey: "3", HistoryTime: 501},
		{Role: llm.RoleUser, Content: "然后呢", Priority: llm.MessagePriorityCurrent},
	})
	for _, got := range []string{first.messages[0].Content, next.messages[0].Content} {
		if !strings.Contains(got, "群友笑www") || !strings.Contains(got, "旧回复") || strings.Contains(got, "回复www") {
			t.Fatalf("只该去掉自己的 www: %s", got)
		}
	}
	if got := next.messages[0].Content; strings.Count(got, "新回复") != 1 {
		t.Fatalf("上一轮回复应只出现一次: %s", got)
	}
}

func TestHistoryEventStripsOnlyOwnLaugh(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "10000", MessageID: "1", Outbound: true, RawMessage: "去看看www"}
	if got := historyPromptText(event); strings.Contains(got, "www") {
		t.Fatalf("自己的 www 应去掉: %s", got)
	}
	event.UserID, event.Outbound = "30001", false
	if got := historyPromptText(event); !strings.Contains(got, "去看看www") {
		t.Fatalf("别人的 www 应保留: %s", got)
	}
}

type laughProvider struct {
	mu       sync.Mutex
	requests []llm.GenerateRequest
}

func (p *laughProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	for _, message := range req.Messages {
		if strings.Contains(message.Content, "你是机器人回复的发送前审核器") {
			return &llm.GenerateResponse{Text: `{"send_confidence":0.99,"account_safe":true,"count_refusal":false}`}, nil
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	return asSendReply(req, &llm.GenerateResponse{Text: "这也太巧了www"}), nil
}

// 发出去的原话不改，下一轮请求里自己那句不带 www，也不会因为清过而重复出现；群友的照留。
func TestNextTurnDoesNotSeeOwnLaugh(t *testing.T) {
	disabled := false
	provider, channel := &laughProvider{}, &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", BotReplyLoopDetectionEnabled: &disabled},
		channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	base := time.Now().Unix()
	for i, text := range []string{"我们今天撞衫了www", "那明天穿什么"} {
		event := directedGroupMessage([]string{"first", "second"}[i], "user-1", text)
		event.Time = base + int64(i*5)
		runtime.remember(event)
		if _, err := runtime.replyAndRecord(withOutboundTurn(context.Background(), event.MessageID), event, text, "replied"); err != nil {
			t.Fatal(err)
		}
	}
	if sent := channel.sentSnapshot(); len(sent) != 2 || sent[0].Text != "这也太巧了www" {
		t.Fatalf("sent=%#v", sent)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	last := provider.requests[len(provider.requests)-1]
	var prompt strings.Builder
	for _, message := range last.Messages {
		prompt.WriteString(llmMessageText(message) + "\n")
	}
	text := prompt.String()
	if strings.Contains(text, "这也太巧了www") || strings.Count(text, "这也太巧了") != 1 {
		t.Fatalf("own reply should appear once without the laugh: %s", text)
	}
	if !strings.Contains(text, "我们今天撞衫了www") {
		t.Fatalf("other people's words must stay untouched: %s", text)
	}
}

// 历史里那份已经清过，上一轮存的是原文：两边要认得出是同一句，不能各出现一遍。
func TestTranscriptReplyKeyIgnoresOwnLaugh(t *testing.T) {
	if transcriptReplyKey("第一句www，第二句") != transcriptReplyKey(stripOwnHistoryLaugh("第一句www，第二句")) {
		t.Fatal("the cleaned history line must match the stored reply")
	}
}

// 群友引用机器人旧发言时，附的原文同样不带 www；引用别人的照留。
func TestQuotedOwnMessageDropsLaugh(t *testing.T) {
	quote := func(userID string) *QuotedMessage {
		return &QuotedMessage{UserID: userID, SenderName: "某人", RawMessage: "手气不错www"}
	}
	event := textEvent("ask", "10001", "什么意思", 1_800_000_000)
	event.SelfID = "42"
	for userID, want := range map[string]bool{"42": false, "10002": true} {
		event.Quoted = quote(userID)
		if got := historyPromptTextAt(event, event.Time); !strings.Contains(got, "手气不错") || strings.Contains(got, "www") != want {
			t.Errorf("quoted %s: %q", userID, got)
		}
	}
}
