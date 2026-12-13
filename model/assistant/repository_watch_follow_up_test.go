// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func repositoryWatchFollowUpRuntime(replies ...string) (*Runtime, *recordingChannel, *sequenceLLMProvider) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: replies}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	return runtime, channel, provider
}

func TestRepositoryWatchFollowUpSeesTargetConversationHistory(t *testing.T) {
	// 跟评的门槛写在「和会话里正在聊的事对得上」。不把该会话的历史交给模型，
	// 这个条件永远无法成立，功能等于关着。
	runtime, _, provider := repositoryWatchFollowUpRuntime("SKIP")
	target := MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", MessageID: "m1", RawMessage: "谁知道那个转发的 bug 修好没"}
	target.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": target.RawMessage}}}
	runtime.remember(target)

	runtime.followUpComment(context.Background(), followUpKindRepositoryWatch, target, "【仓库动态】SuInk/Diana 合并了 #120")

	requests := provider.requestsSnapshot()
	if len(requests) == 0 {
		t.Fatal("跟评没有到达模型")
	}
	var sawHistory bool
	for _, msg := range requests[len(requests)-1].Messages {
		if strings.Contains(msg.Content, "谁知道那个转发的 bug 修好没") {
			sawHistory = true
		}
	}
	if !sawHistory {
		t.Fatal("跟评提示词里没有目标会话的历史")
	}
}

func TestRepositoryWatchFollowUpJudgesEachTargetSeparately(t *testing.T) {
	// 订阅可能建在一个会话而推送到另外几个会话，每个目标要用自己的上下文各判一次。
	runtime, channel, provider := repositoryWatchFollowUpRuntime("SKIP", "这不就是刚才说的那个")
	item := Reminder{
		UserID: "u1",
		NotificationTargetsJSON: encodeReminderDeliveryTargets([]ReminderDeliveryTarget{
			{GroupID: "g1"},
			{GroupID: "g2"},
		}),
	}

	runtime.maybeSendRepositoryWatchFollowUp(context.Background(), item, "【仓库动态】SuInk/Diana 合并了 #120", "")

	if got := len(provider.requestsSnapshot()); got != 2 {
		t.Fatalf("每个通知目标都应各判定一次，实际请求 %d 次", got)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("只有第二个目标该开口，实际发出 %#v", sent)
	}
	if sent[0].GroupID != "g2" || sent[0].Text != "这不就是刚才说的那个" {
		t.Fatalf("跟评发错了目标或内容：%#v", sent[0])
	}
}

func TestRepositoryWatchFollowUpUsesExplicitChatSegmentation(t *testing.T) {
	withFastSendTiming(t)
	reply := "这次看起来是在把桌面端自动更新整套串起来喵，包含各平台的发布产物、更新提示和安装流程，Linux还补了专门的应用逻辑喵" + notificationSplitMarker +
		"范围不小，合并前最好重点过一遍更新包校验、版本匹配和失败回退这些边界喵"
	runtime, channel, _ := repositoryWatchFollowUpRuntime(reply)
	item := Reminder{Kind: ReminderKindRepositoryWatch, GroupID: "g1", UserID: "u1"}

	runtime.maybeSendRepositoryWatchFollowUp(context.Background(), item, "GitHub 动态：SuInk/Diana", "")

	sent := channel.sentSnapshot()
	want := []string{
		"这次看起来是在把桌面端自动更新整套串起来喵",
		"包含各平台的发布产物、更新提示和安装流程，Linux还补了专门的应用逻辑喵",
		"范围不小，合并前最好重点过一遍更新包校验、版本匹配和失败回退这些边界喵",
	}
	if len(sent) != len(want) {
		t.Fatalf("跟评应保留显式分界并拆开第一段长句，实际发出 %d 条", len(sent))
	}
	for i, msg := range sent {
		if msg.Text != want[i] || msg.ReplyMessageID != "" {
			t.Fatalf("第 %d 条内容或引用不对：%q %q", i+1, msg.Text, msg.ReplyMessageID)
		}
		if i == 0 && msg.MentionUserID != "u1" || i > 0 && msg.MentionUserID != "" {
			t.Fatalf("订阅者应只在第一条被 @：第 %d 条 @%q", i+1, msg.MentionUserID)
		}
	}
}

func TestRepositoryWatchReleaseFollowUpUsesGroupSplitSettings(t *testing.T) {
	withFastSendTiming(t)
	const first = "生图能出竖版和横版了"
	const second = "日志页也能翻页搜索了"
	for _, tc := range []struct {
		name           string
		reply          string
		natural, lines bool
		want           []string
	}{
		{"换行分条", first + "\n" + second, true, true, []string{first, second}},
		{"仅显式分条", first + notificationSplitMarker + second, true, false, []string{first, second}},
		{"关闭多条发送", first + "\n" + second, false, true, []string{first + "\n" + second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime, channel, _ := repositoryWatchFollowUpRuntime(tc.reply)
			runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
				"g1": {GroupID: "g1", Enabled: true, NaturalReplySplitEnabled: boolPointer(tc.natural), ReplyLineSplitEnabled: boolPointer(tc.lines)},
			}})
			item := Reminder{Kind: ReminderKindRepositoryWatch, GroupID: "g1", UserID: "u1"}
			runtime.maybeSendRepositoryWatchFollowUp(context.Background(), item, "GitHub 动态：SuInk/Diana\nRelease v0.9.9", "Release v0.9.9 更新说明：\n- 生图支持竖版和横版\n- 日志页支持翻页搜索")

			var got []string
			for _, msg := range channel.sentSnapshot() {
				got = append(got, msg.Text)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("版本跟评分条 = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestRepositoryWatchFollowUpStaysQuietOnSkip(t *testing.T) {
	runtime, channel, provider := repositoryWatchFollowUpRuntime("SKIP")

	comment := runtime.followUpComment(context.Background(), followUpKindRepositoryWatch, MessageEvent{Kind: EventKindGroup, GroupID: "g1"}, "【仓库动态】SuInk/Diana 合并了 #120")

	if comment != "" {
		t.Fatalf("模型回 SKIP 时不该产出跟评：%q", comment)
	}
	if len(provider.requestsSnapshot()) != 1 {
		t.Fatal("跟评应当判定一次")
	}
	if got := channel.sentSnapshot(); len(got) != 0 {
		t.Fatalf("模型回 SKIP 时不该发言：%#v", got)
	}
}

func TestRepositoryWatchFollowUpPromptCarriesTheNotification(t *testing.T) {
	runtime, _, provider := repositoryWatchFollowUpRuntime("SKIP")
	notification := "【仓库动态】SuInk/Diana 合并了 #120"

	runtime.followUpComment(context.Background(), followUpKindRepositoryWatch, MessageEvent{Kind: EventKindGroup, GroupID: "g1"}, notification)

	requests := provider.requestsSnapshot()
	if len(requests) == 0 {
		t.Fatal("跟评没有到达模型")
	}
	last := requests[len(requests)-1].Messages
	final := last[len(last)-1]
	if final.Role != llm.RoleUser || !strings.Contains(final.Content, notification) {
		t.Fatalf("跟评提示词里缺少通知正文：%#v", final)
	}
}

func TestRepositoryWatchFollowUpSkipsWatchWithoutDeliveryTarget(t *testing.T) {
	// 线上 d4af1cd4：WebUI 建的订阅关了通知、不填群也不填人。卡片那边早就跳过了，
	// 跟评却回落到 UserID 为空的私聊目标，白跑一次模型再报 invalid user id ""。
	runtime, channel, provider := repositoryWatchFollowUpRuntime("这版修得挺快")
	item := Reminder{ID: "d4af1cd4", Kind: ReminderKindRepositoryWatch, Repository: "SuInk/Diana"}

	if err := runtime.sendRepositoryWatch(context.Background(), item, "GitHub 动态：SuInk/Diana"); err != nil {
		t.Fatalf("没有投递对象时卡片应直接跳过：%v", err)
	}
	runtime.maybeSendRepositoryWatchFollowUp(context.Background(), item, "GitHub 动态：SuInk/Diana", "")
	if err := runtime.notifyRepositoryWatchFailure(context.Background(), item, errors.New("boom")); err != nil {
		t.Fatalf("没有投递对象时失败告警应视为不必发：%v", err)
	}

	if got := len(provider.requestsSnapshot()); got != 0 {
		t.Fatalf("没有投递对象不该请求模型，实际 %d 次", got)
	}
	if got := channel.sentSnapshot(); len(got) != 0 {
		t.Fatalf("没有投递对象不该发送：%#v", got)
	}
}
