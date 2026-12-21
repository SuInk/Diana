// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"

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
	first.turn.setReply("新回复www")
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
