// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// QQ 成员资料里的 is_robot 要记进成员缓存：第一条消息查不到时放行并后台查一次，
// 查回来之后同一个人就认作机器人。
func TestMemberCacheLearnsRobotFlagFromMemberInfo(t *testing.T) {
	done := make(chan struct{})
	cache := newMemberCache(func(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
		defer close(done)
		return map[string]any{"nickname": "小鲸", "is_robot": true}, nil
	})
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200", UserID: "30003"}
	if robot, known := cache.RobotFor(event); robot || known {
		t.Fatal("还没查过时应报告未知")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("没有查成员资料")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if robot, known := cache.RobotFor(event); known {
			if !robot {
				t.Fatal("is_robot=true 应认作机器人")
			}
			if !cache.cachedRobot("100200", "30003") {
				t.Fatal("只读缓存也应认出机器人")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("回填后应知道是不是机器人")
}

// 只给 is_robot 不给等级和名字的实现也要记下来，否则每条消息都白查一次。
// 被动记录等级时不能把已经查到的机器人标记冲掉。
func TestMemberCacheKeepsRobotFlagAcrossObserve(t *testing.T) {
	done := make(chan struct{})
	cache := newMemberCache(func(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
		defer close(done)
		return map[string]any{"is_robot": float64(0)}, nil
	})
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200", UserID: "10002"}
	cache.RobotFor(event)
	<-done
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, known := cache.RobotFor(event); known {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if robot, known := cache.RobotFor(event); !known || robot {
		t.Fatalf("is_robot=0 应记成「查过、不是」，得到 robot=%v known=%v", robot, known)
	}

	bot := MessageEvent{Kind: EventKindGroup, GroupID: "100200", UserID: "30003", SenderIsBot: true}
	cache.Observe(bot)
	cache.Observe(groupEvent("100200", "30003", 5))
	if robot, known := cache.RobotFor(bot); !known || !robot {
		t.Fatal("被动记录等级不该冲掉机器人标记")
	}
}

func TestParseMemberRobotFlag(t *testing.T) {
	cases := []struct {
		in           any
		robot, known bool
	}{
		{true, true, true}, {false, false, true}, {float64(1), true, true}, {float64(0), false, true},
		{"1", true, true}, {"false", false, true}, {nil, false, false}, {"", false, false},
	}
	for _, c := range cases {
		if robot, known := parseMemberRobotFlag(c.in); robot != c.robot || known != c.known {
			t.Errorf("%#v: 得到 %v/%v，想要 %v/%v", c.in, robot, known, c.robot, c.known)
		}
	}
}

// 平台标明的 QQ 机器人和管理员标记的一样：没 @、没引用本机就要先判是不是在叫本机，
// 明确 @ 了本机就直接进回复流程。
func TestQQRobotNeedsMentionJudgmentLikeMarkedBot(t *testing.T) {
	cfg := BotConfig{BotAccount: "90001"}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	plain := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200",
		UserID: "30003", SelfID: "90001", MessageID: "m1", SenderIsBot: true,
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "那你说说看嘛"}}},
	}
	if !runtime.requiresTelegramBotMentionJudgment(plain) {
		t.Fatal("QQ 标明的机器人普通发言应走语义判定")
	}
	atSelf := plain
	atSelf.Segments = []MessageSegment{{Type: "at", Data: map[string]string{"qq": "90001"}}, {Type: "text", Data: map[string]string{"text": " 在吗"}}}
	if runtime.requiresTelegramBotMentionJudgment(atSelf) {
		t.Fatal("明确 @ 本机时应直接放行")
	}
	human := plain
	human.SenderIsBot = false
	if runtime.requiresTelegramBotMentionJudgment(human) {
		t.Fatal("真人群友不该走机器人判定")
	}
}

// 另一台机器人的发言在对话稿里标 bot="true"，本人的照旧只标 self。
func TestProactiveReplyTranscriptMarksOtherBots(t *testing.T) {
	age := func(v int64) *int64 { return &v }
	payload := proactiveReplyPayload{
		Addressing:         messageAddressing{ReplyTarget: "none"},
		CurrentText:        "那你说说看嘛",
		CurrentSender:      "小鲸",
		CurrentSenderIsBot: true,
		BotAliases:         []string{"嘉然"},
		RecentMessages: []proactiveReplyHistoryItem{
			{Sender: "嘉然", IsBot: true, Text: "我才不说", AgeSeconds: age(20), Addressing: messageAddressing{ReplyTarget: "none"}},
			{Sender: "小鲸", OtherBot: true, Text: "你猜我在想什么", AgeSeconds: age(40), Addressing: messageAddressing{ReplyTarget: "none"}},
			{Sender: "Alice", Text: "早", AgeSeconds: age(90), Addressing: messageAddressing{ReplyTarget: "none"}},
		},
	}
	got := proactiveReplyTranscript(payload)
	for _, want := range []string{
		`<msg age="1分钟前" from="Alice">早</msg>`,
		`<msg age="40秒前" from="小鲸" bot="true">你猜我在想什么</msg>`,
		`<msg age="20秒前" from="嘉然" self="true">我才不说</msg>`,
		`<msg age="刚刚" from="小鲸" bot="true" current="true">那你说说看嘛</msg>`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("对话稿缺少 %s：\n%s", want, got)
		}
	}
	if !strings.Contains(got, `bot="true" 的是另一台机器人`) {
		t.Fatal("图例应说明 bot 属性")
	}
}

// 平台标明的机器人和管理员标记的一样，回得密时要把密度交给审核问「有没有目的」。
func TestReplyAuditAsksPurposeForPlatformBots(t *testing.T) {
	enabled := true
	cfg := BotConfig{BotAccount: "90001", BotReplyLoopDetectionEnabled: &enabled}
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{
		Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200",
		UserID: "30003", SelfID: "90001", MessageID: "m1", SenderIsBot: true,
		Segments: []MessageSegment{{Type: "at", Data: map[string]string{"qq": "90001"}}, {Type: "text", Data: map[string]string{"text": " 那你说说看嘛"}}},
	}
	now := time.Now()
	for _, id := range []string{"a", "b", "c"} {
		sent := event
		sent.MessageID = id
		runtime.recordReplyDensitySend(sent, now)
	}
	need := runtime.replyAuditNeed(event, "那你说说看嘛", runtime.effectiveConfigForEvent(event), false)
	if !need.Loop || !need.MarkedBot || need.Density == nil {
		t.Fatalf("平台标明的机器人应带上密度问目的：loop=%v marked=%v density=%v", need.Loop, need.MarkedBot, need.Density)
	}
	human := event
	human.SenderIsBot = false
	need = runtime.replyAuditNeed(human, "那你说说看嘛", runtime.effectiveConfigForEvent(human), false)
	if need.MarkedBot || need.Density != nil {
		t.Fatal("真人不问目的")
	}
}
