// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 便签里按「称呼（账号）」写出的人，要在保护时按文字本身认出来：本轮窗口里没有他、
// 进程刚重启（内存名单为空）时，同一段文字也得到同一个别名，不漏真号、不撕前缀缓存。
// 括号里的普通词和便签之外的数字不动。
func TestPromptNoteIdentitiesMaskedStablyAcrossScopes(t *testing.T) {
	note := sessionThreadPromptPrefix + "争论各自作息（aLiCe（20002）自述四点睡九点起），Alice（20001）问（主人）的作息"
	other := "价格（1234567）"

	protect := func() (string, string, *identityPrivacyScope) {
		scope := newIdentityPrivacyScopeWithSalt("lookalike")
		scope.known = &identityAliasRegistry{}
		return scope.protectText(note), scope.protectText(other), scope
	}
	gotNote, gotOther, scope := protect()
	alias := scope.register("20002", "user")
	if alias == "20002" || !strings.Contains(gotNote, "aLiCe（"+alias+"）") {
		t.Fatalf("便签里的账号应换成别名 %s：\n%s", alias, gotNote)
	}
	if strings.Contains(gotNote, "20002") || strings.Contains(gotNote, "20001") {
		t.Fatalf("真实账号不应发给模型：\n%s", gotNote)
	}
	if !strings.Contains(gotNote, "（主人）") {
		t.Fatalf("括号里的普通词不应当成账号：%s", gotNote)
	}
	if gotOther != other {
		t.Fatalf("便签之外的数字不应被改写：%q", gotOther)
	}

	againNote, _, _ := protect()
	if againNote != gotNote {
		t.Fatalf("全新 scope（模拟重启）重组结果应逐字相同：\n%s\n%s", againNote, gotNote)
	}
}
