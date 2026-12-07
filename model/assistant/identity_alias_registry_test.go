// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 只追加续接把前几轮的请求原样带着走。上一轮登记过的号码这一轮不在历史窗口里，
// 也必须换成同一个别名，否则前缀从那里断开、真实号码漏给上游。
func TestIdentityAliasesStayStableAfterLeavingWindow(t *testing.T) {
	enabled := true
	runtime := NewRuntime(BotConfig{LLMIdentityMaskingEnabled: &enabled}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	base := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "2000002", GroupID: "5000005", Time: 1}

	first := base
	first.UserID, first.MessageID = "3000003", "-77700001"
	scope1 := identityPrivacyScopeFromContext(runtime.withIdentityPrivacyContext(context.Background(), first, nil))
	line := "[跨群历史] 远山（3000003）: 看 message_id=-77700001，价格 1999 元"
	before := scope1.protectText(line)
	if strings.Contains(before, "3000003") || strings.Contains(before, "77700001") || !strings.Contains(before, "1999") {
		t.Fatalf("第一轮脱敏不对: %s", before)
	}

	// 下一轮换了发言者，那个号码和消息都不在本轮窗口里；别的群也一样认得。
	for _, groupID := range []string{"5000005", "6000006"} {
		next := base
		next.GroupID, next.UserID, next.MessageID = groupID, "4000004", "77700002"
		scope := identityPrivacyScopeFromContext(runtime.withIdentityPrivacyContext(context.Background(), next, nil))
		if after := scope.protectText(line); after != before {
			t.Fatalf("群 %s 同一行脱敏结果变了:\n%s\n%s", groupID, before, after)
		}
		// 模型照抄别名调工具，要还原得回真实号码。
		alias := scope1.register("3000003", "user")
		if got := scope.restoreText(alias); got != "3000003" {
			t.Fatalf("别名还原失败: %q", got)
		}
	}
}

// 短号码不进全局名单：Telegram 六位递增的消息 ID 收进来，正文里同样的数字也会被换掉。
func TestIdentityAliasRegistrySkipsShortNumbers(t *testing.T) {
	var registry identityAliasRegistry
	registry.remember("265075", "message")
	registry.remember("12345678", "user")
	if _, ok := registry.role("265075"); ok {
		t.Fatal("六位号码不该进全局名单")
	}
	if role, ok := registry.role("12345678"); !ok || role != "user" {
		t.Fatalf("八位号码应当记住: %q %v", role, ok)
	}
	// 短用户名可能和普通英文词冲突，不能进全局正文扫描名单；QQ 官方 32 位十六进制
	// openid 和 E.164 手机号格式明确，应当进全局名单。
	registry.remember("alice", "user")
	registry.remember("bob_123", "user")
	registry.remember("A1B2C3D4E5F60718293A4B5C6D7E8F90", "user")
	registry.remember("+8613800000000", "user")
	if _, ok := registry.role("alice"); ok {
		t.Fatal("短用户名不该进全局名单")
	}
	if _, ok := registry.role("bob_123"); ok {
		t.Fatal("短带数字用户名不该进全局名单")
	}
	if role, ok := registry.role("A1B2C3D4E5F60718293A4B5C6D7E8F90"); !ok || role != "user" {
		t.Fatalf("32 位 hex openid 应当记住: %q %v", role, ok)
	}
	if role, ok := registry.role("+8613800000000"); !ok || role != "user" {
		t.Fatalf("E.164 手机号应当记住: %q %v", role, ok)
	}
}

// QQ 官方 32 位 hex openid 掉出窗口后、以及进程重启后首次读回落盘前缀时，必须产出
// 逐字节相同的别名，否则只追加续接的前缀会反复在原 ID 和别名间翻来覆去。
func TestIdentityAliasesStayStableForQQOfficialOpenIDs(t *testing.T) {
	enabled := true
	runtime1 := NewRuntime(BotConfig{LLMIdentityMaskingEnabled: &enabled}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime1.aliasSalt = "fixed-salt-for-restart-test"
	base := MessageEvent{
		Kind:     EventKindGroup,
		Platform: PlatformQQOfficial,
		SelfID:   "101010102020202030303030AAAABBBB",
		GroupID:  "AAAABBBBCCCCDDDD1111222233334444",
		Time:     1,
	}

	const (
		openID1 = "A1B2C3D4E5F60718293A4B5C6D7E8F90"
		openID2 = "11223344556677889900AABBCCDDEEFF"
		openID3 = "FFEEDDCCBBAA00998877665544332211"
		phone   = "+8613800000000"
	)

	first := base
	first.UserID = openID1
	scope1 := identityPrivacyScopeFromContext(runtime1.withIdentityPrivacyContext(context.Background(), first, nil))
	scope1.register(openID2, "user")
	scope1.register(phone, "user")

	historyLine := "[历史 2026-11-28 17:43:51] 成员甲（" + openID1 + "）: 港币还是，联系 " + phone
	mediaLine := "附言：@成员乙⭐🐈‍⬛🪼（" + openID2 + "） <diana-at id=\"" + openID3 + "\"/>"
	beforeHistory := scope1.protectText(historyLine)
	beforeMedia := scope1.protectText(mediaLine)
	for _, raw := range []string{openID1, openID2, openID3, phone} {
		if strings.Contains(beforeHistory, raw) || strings.Contains(beforeMedia, raw) {
			t.Fatalf("第一轮脱敏漏掉了 %s:\n%s\n%s", raw, beforeHistory, beforeMedia)
		}
	}

	// 换一个完全不同的发言者（openID1/openID2/phone 都不在本轮事件和窗口里）：全局名单要接住。
	next := base
	next.UserID = "0123456789ABCDEF0123456789ABCDEF"
	scope2 := identityPrivacyScopeFromContext(runtime1.withIdentityPrivacyContext(context.Background(), next, nil))
	if got := scope2.protectText(historyLine); got != beforeHistory {
		t.Fatalf("滑出窗口后历史行脱敏漂移:\nwant: %s\ngot : %s", beforeHistory, got)
	}
	if got := scope2.protectText(mediaLine); got != beforeMedia {
		t.Fatalf("滑出窗口后媒体索引脱敏漂移:\nwant: %s\ngot : %s", beforeMedia, got)
	}
	alias1 := scope1.register(openID1, "user")
	if restored := scope2.restoreText(alias1); restored != openID1 {
		t.Fatalf("openid 别名还原失败: got %q want %q", restored, openID1)
	}

	// 模拟进程重启：新的 Runtime 全局名单为空，但盐相同；落盘前缀里的历史行和 @ 提及
	// 在第一轮也要靠结构化模式直接识别出同一别名，避免重启第一轮发原 ID、第二轮翻转。
	runtime2 := NewRuntime(BotConfig{LLMIdentityMaskingEnabled: &enabled}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime2.aliasSalt = runtime1.aliasSalt
	scopeRestart := identityPrivacyScopeFromContext(runtime2.withIdentityPrivacyContext(context.Background(), next, nil))
	if got := scopeRestart.protectText(mediaLine); got != beforeMedia {
		t.Fatalf("重启后第一轮媒体索引脱敏漂移:\nwant: %s\ngot : %s", beforeMedia, got)
	}
	restartHistoryOnly := "[历史 2026-11-28 17:43:51] 成员甲（" + openID1 + "）: 港币还是"
	if got, want := scopeRestart.protectText(restartHistoryOnly), scope1.protectText(restartHistoryOnly); got != want {
		t.Fatalf("重启后第一轮历史行脱敏漂移:\nwant: %s\ngot : %s", want, got)
	}
}

// 同一份请求里靠后消息才结构化出现某个 ID 时，先扫整份请求能保证前面消息当轮就替换，
// 避免第一轮前半段发原 ID、第二轮才翻成别名。
func TestIdentityPrivacyProtectRequestPreScansLaterMessages(t *testing.T) {
	const openID = "AA11BB22CC33DD44EE55FF6677889900"
	scope := newIdentityPrivacyScopeWithSalt("fixed-salt")
	req := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "早先提到过 " + openID},
		{Role: llm.RoleUser, Content: `{"user_id":"` + openID + `"}`},
	}})
	for _, msg := range req.Messages {
		if strings.Contains(msg.Content, openID) {
			t.Fatalf("前置消息仍泄漏原始 openid: %s", msg.Content)
		}
	}
	// 系统提示词里的示例占位符 <diana-at id="user_id"/> 绝不能把 "user_id" 登记成账号并改写 JSON 键名。
	placeholderReq := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: `示例：<diana-at id="user_id"/>`},
		{Role: llm.RoleUser, Content: `{"user_id":"10002","display_name":"Alice"}`},
	}})
	if !strings.Contains(placeholderReq.Messages[1].Content, `"user_id":"u_`) {
		t.Fatalf("占位符误匹配破坏了 JSON user_id 键名: %s", placeholderReq.Messages[1].Content)
	}
}

// 生产 2026-12-07：Telegram 群号是负数（超级群 -100 开头），既不像 QQ 号也不含字母，
// 隐私层不给它换别名，模型看到的是真群号，和旁边的 g_ 别名格式不一样，就自己补了个
// g_ 前缀去调工具，结果被当成伪造别名清空。现在负数群号也换成 g_ 别名，调工具时还原。
func TestIdentityPrivacyMasksTelegramNegativeGroupIDs(t *testing.T) {
	enabled := true
	runtime := NewRuntime(BotConfig{LLMIdentityMaskingEnabled: &enabled}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	const groupID = "-100200123456"
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformTelegram, SelfID: "2000002", GroupID: groupID, UserID: "3000003", MessageID: "88", Time: 1}
	scope := identityPrivacyScopeFromContext(runtime.withIdentityPrivacyContext(context.Background(), event, nil))

	masked := scope.protectText(`{"group_id":"` + groupID + `"} 群 ` + groupID + ` 里气温 -123456 度`)
	if strings.Contains(masked, "100200123456") {
		t.Fatalf("负数群号没脱敏: %s", masked)
	}
	alias := scope.register(groupID, "group")
	if !strings.HasPrefix(alias, "g_") || strings.Count(masked, alias) != 2 {
		t.Fatalf("群号要连负号一起换成 g_ 别名 %s: %s", alias, masked)
	}
	if !strings.Contains(masked, "-123456 度") {
		t.Fatalf("正文里没登记过的负数不能动: %s", masked)
	}
	restored := scope.restoreToolCalls([]llm.ToolCall{{Name: "chat_history", Arguments: map[string]any{"group_id": alias}}})
	if got := restored[0].Arguments["group_id"]; got != groupID {
		t.Fatalf("调工具时要还原真群号: %v", got)
	}

	// 下一轮这个群不在事件里，跨会话结果里的群号照全局名单换成同一个别名。
	other := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "2000002", GroupID: "5000005", UserID: "4000004", MessageID: "99", Time: 2}
	next := identityPrivacyScopeFromContext(runtime.withIdentityPrivacyContext(context.Background(), other, nil))
	if got := next.protectText("sessions: group_id=" + groupID); got != "sessions: group_id="+alias {
		t.Fatalf("下一轮要换成同一个别名: %s", got)
	}
	// 太短的负数（四位）不当群号。
	if isNegativeChatIdentifier("-1001") || isNegativeChatIdentifier("-0123456") || !isNegativeChatIdentifier(groupID) {
		t.Fatal("负数群号识别范围不对")
	}
}
