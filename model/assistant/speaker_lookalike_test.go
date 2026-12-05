// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestLookalikeNameKeyFoldsCaseWidthAndSpace(t *testing.T) {
	want := lookalikeNameKey("Alice")
	for _, name := range []string{"aLiCe", "ＡＬＩＣＥ", " ali ce ", "Ali​ce"} {
		if got := lookalikeNameKey(name); got != want {
			t.Fatalf("lookalikeNameKey(%q) = %q, want %q", name, got, want)
		}
	}
	if lookalikeNameKey("W") != "" {
		t.Fatal("单字昵称不参与撞名比较")
	}
}

// 群里 Alice 和 aLiCe 是两个账号，模型曾把 aLiCe 说的作息安到
// 当前发言者 Alice 头上。当前发言者撞名时，尾部要点名另一个账号。
func TestSpeakerLookalikePromptNamesOtherAccount(t *testing.T) {
	store := &mentionNamesSpeakerStubStore{speakers: []MessageSpeaker{
		{UserID: "20001", Names: []string{"Alice"}},
		{UserID: "20002", Names: []string{"aLiCe"}},
		{UserID: "10003", Names: []string{"Carol"}},
		{UserID: "10000", Names: []string{"alice"}}, // 机器人自己，不算
	}}
	r := NewRuntime(BotConfig{Name: "Diana", BotAccount: "10000"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetMessageHistoryStore(store)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "10000", GroupID: "30001", UserID: "20001", SenderName: "Alice"}

	got := r.speakerLookalikePrompt(context.Background(), r.effectiveConfigForEvent(event), event)
	if !strings.HasPrefix(got, "【同名提醒】") || !strings.Contains(got, "Alice（20001）") || !strings.Contains(got, "aLiCe（20002）") {
		t.Fatalf("撞名提醒应点名当前发言者和另一个账号：%q", got)
	}
	if strings.Contains(got, "Carol") || strings.Contains(got, "10000") {
		t.Fatalf("撞名提醒不应列出无关账号或机器人自己：%q", got)
	}

	carol := event
	carol.UserID, carol.SenderName = "10003", "Carol"
	if got := r.speakerLookalikePrompt(context.Background(), r.effectiveConfigForEvent(carol), carol); got != "" {
		t.Fatalf("没有撞名时不应输出：%q", got)
	}
}

// 便签和撞名提醒里按「称呼（账号）」写出的人，要在保护时按文字本身认出来：本轮窗口
// 里没有他、进程刚重启（内存名单为空）时，同一段文字也得到同一个别名，不漏真号、
// 不撕前缀缓存。括号里的普通词和标记段之外的数字不动。
func TestPromptNoteIdentitiesMaskedStablyAcrossScopes(t *testing.T) {
	note := sessionThreadPromptPrefix + "争论各自作息（aLiCe（20002）自述四点睡九点起），Alice（20001）问（主人）的作息"
	tail := "【同名提醒】当前发言者 Alice（20001） 和这些账号的昵称几乎一样，但不是同一个人：aLiCe（20002）。\n订单（1234567）"
	other := "价格（1234567）"

	protect := func() (string, string, string, *identityPrivacyScope) {
		scope := newIdentityPrivacyScopeWithSalt("lookalike")
		scope.known = &identityAliasRegistry{}
		return scope.protectText(note), scope.protectText(tail), scope.protectText(other), scope
	}
	gotNote, gotTail, gotOther, scope := protect()
	alias := scope.register("20002", "user")
	if alias == "20002" || !strings.Contains(gotNote, "aLiCe（"+alias+"）") || !strings.Contains(gotTail, "aLiCe（"+alias+"）") {
		t.Fatalf("便签和撞名提醒里的账号应换成别名 %s：\n%s\n%s", alias, gotNote, gotTail)
	}
	if strings.Contains(gotNote, "20002") || strings.Contains(gotNote, "20001") || strings.Contains(gotTail, "20002") {
		t.Fatalf("真实账号不应发给模型：\n%s\n%s", gotNote, gotTail)
	}
	if !strings.Contains(gotNote, "（主人）") {
		t.Fatalf("括号里的普通词不应当成账号：%s", gotNote)
	}
	if !strings.Contains(gotTail, "订单（1234567）") || gotOther != other {
		t.Fatalf("标记段之外的数字不应被改写：%q / %q", gotTail, gotOther)
	}

	againNote, againTail, _, _ := protect()
	if againNote != gotNote || againTail != gotTail {
		t.Fatalf("全新 scope（模拟重启）重组结果应逐字相同：\n%s\n%s", againNote, gotNote)
	}
}
