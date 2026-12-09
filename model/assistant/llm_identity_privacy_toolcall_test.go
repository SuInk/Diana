// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

// 插件跟评沿用入站阶段的脱敏作用域，但插件会先发出一张新的外层卡片。跟评入口
// 必须刷新同一个作用域，否则模型看到的卡片别名无法恢复为可引用的数字 ID。
func TestPluginFollowUpRefreshesExistingIdentityPrivacyScope(t *testing.T) {
	provider := &sequenceLLMProvider{replies: []string{"SKIP"}}
	runtime := NewRuntime(
		BotConfig{LLMIdentityMaskingEnabled: boolPointer(true)},
		nilChannel{}, NewPluginManager(), nil, nil, nil,
		func() (LLMProvider, error) { return provider, nil },
	)
	source := MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "10002"}
	ctx := runtime.withIdentityPrivacyContext(context.Background(), source, nil)
	scope := identityPrivacyScopeFromContext(ctx)

	// 模拟解析器发送完成后，历史中新出现的外层合并转发卡片。
	source.replyHistoryLoaded = true
	source.replyHistory = []MessageEvent{{
		Kind: EventKindGroup, GroupID: source.GroupID, UserID: "42", MessageID: "816825089", botReply: "解析结果",
	}}
	runtime.followUpComment(ctx, followUpKindPlugin, source, "解析结果")

	scope.mu.Lock()
	alias := scope.realToAlias["816825089"]
	scope.mu.Unlock()
	if !strings.HasPrefix(alias, identityAlias("message")) {
		t.Fatalf("follow-up did not register the newly delivered card: alias=%q", alias)
	}
}

// 提示词告诉模型「原样复制别名，本地代理会在执行工具前自动恢复真实标识」。以前只
// 还原了回复正文，别名原封不动地进了工具，提醒工具收到 im_user_xxx 只能报「必须是
// 有效 QQ 号」。工具参数必须一起还原。
func TestIdentityPrivacyRestoresToolCallArguments(t *testing.T) {
	scope := newIdentityPrivacyScope()
	alias := scope.register("10001", "user")
	if alias == "10001" {
		t.Fatal("id should have been aliased")
	}

	calls := []llm.ToolCall{{
		ID:   "call-1",
		Name: "reminder",
		Arguments: map[string]any{
			"operation":      "create",
			"delay":          "5m",
			"target_user_id": alias,
			// 嵌套结构里的别名同样要还原。
			"targets": []any{alias, map[string]any{"user_id": alias}},
			// 非字符串保持原样。
			"count": float64(3),
		},
	}}
	restored := scope.restoreToolCalls(calls)
	if got := restored[0].Arguments["target_user_id"]; got != "10001" {
		t.Fatalf("target_user_id = %v", got)
	}
	nested, _ := restored[0].Arguments["targets"].([]any)
	if len(nested) != 2 || nested[0] != "10001" {
		t.Fatalf("nested slice not restored: %#v", nested)
	}
	inner, _ := nested[1].(map[string]any)
	if inner["user_id"] != "10001" {
		t.Fatalf("nested map not restored: %#v", inner)
	}
	if restored[0].Arguments["count"] != float64(3) {
		t.Fatalf("non-string argument mutated: %#v", restored[0].Arguments["count"])
	}
	// 不能就地改坏调用方的那份。
	if calls[0].Arguments["target_user_id"] != alias {
		t.Fatal("original tool call was mutated")
	}
}

// 反向的同一个漏洞：Agent 循环会把上一轮的工具调用回放进历史，那些参数已经被还原成
// 真实 QQ 号，不重新替换回别名就会漏回模型，隐私代理等于白做。
func TestIdentityPrivacyProtectsReplayedToolCallArguments(t *testing.T) {
	scope := newIdentityPrivacyScope()
	alias := scope.register("10001", "user")

	request := llm.GenerateRequest{Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: "系统"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call-1", Name: "reminder",
			Arguments: map[string]any{"target_user_id": "10001"},
		}}},
	}}
	protected := scope.protectRequest(request)

	var assistant llm.Message
	for _, message := range protected.Messages {
		if message.Role == llm.RoleAssistant {
			assistant = message
		}
	}
	if len(assistant.ToolCalls) != 1 {
		t.Fatalf("assistant tool calls missing: %#v", protected.Messages)
	}
	if got := assistant.ToolCalls[0].Arguments["target_user_id"]; got != alias {
		t.Fatalf("real id leaked back to the model: %v", got)
	}
	// 原请求不能被就地改写。
	if request.Messages[1].ToolCalls[0].Arguments["target_user_id"] != "10001" {
		t.Fatal("original request was mutated")
	}
}

// 消息 ID 也要脱敏，否则模型手里握着一批真实 ID。难点在于它可以是负数，而且必须能
// 原路还原——不然模型写的 <diana-quote id="别名"/> 会因为不是纯数字而被丢弃，引用悄悄失效。
func TestIdentityPrivacyMasksMessageIDsRoundTrip(t *testing.T) {
	scope := newIdentityPrivacyScope()
	scope.registerEvent(MessageEvent{
		Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "1145141919",
		Quoted: &QuotedMessage{MessageID: "-810975", UserID: "10002"},
	})

	for _, sample := range []string{
		"<diana-quote id=\"1145141919\"/> 收到",
		"<diana-quote id=\"-810975\"/> 负数 ID",
		`{"message_id":"1145141919","quoted_message_id":"-810975"}`,
		// 事件里没登记、只在历史文本里出现过的也要认出来。
		"<diana-quote id=\"2233445566\"/> 旧消息",
		// 媒体索引和 history_media 结果里的写法，短号也要认。
		"- message_id=81097<message_time value=\"2026-11-22 00:54:06（UTC+08:00）\"/> Alice · 图片×1",
		"<media message_id=\"81097\" summary=\"图片×1\"/>",
		"<message_id value=\"-810975\"/>当前消息",
		"message_id=-810975 第1张：猫",
	} {
		masked := scope.protectText(sample)
		if strings.Contains(masked, "1145141919") || strings.Contains(masked, "810975") || strings.Contains(masked, "2233445566") || strings.Contains(masked, "81097<") || strings.Contains(masked, "\"81097\"") {
			t.Fatalf("message id leaked: %q -> %q", sample, masked)
		}
		if !strings.Contains(masked, "m_") {
			t.Fatalf("message id not aliased: %q -> %q", sample, masked)
		}
		if restored := scope.restoreText(masked); restored != sample {
			t.Fatalf("round trip broken: %q -> %q -> %q", sample, masked, restored)
		}
	}
}

// 续接把前几轮的媒体索引原样带进新请求，这一轮的 scope 可能没登记过里面的短号。
// 不管登记没登记，同一行发出去都得一样，否则前缀从这里断开、后面整段缓存失效。
func TestIdentityPrivacyMasksCarriedMediaIndexLinesStably(t *testing.T) {
	line := "【更早的图片与文件索引，已不在下面的聊天记录里】\n- message_id=323568<message_time value=\"2026-11-22 00:53:58（UTC+08:00）\"/> Alice · 图片×1"
	registered := newIdentityPrivacyScopeWithSalt("salt")
	registered.registerEvent(MessageEvent{Kind: EventKindGroup, GroupID: "123456", UserID: "10001", MessageID: "323568"})
	fresh := newIdentityPrivacyScopeWithSalt("salt")

	want := registered.protectText(line)
	if strings.Contains(want, "323568") {
		t.Fatalf("message id leaked: %q", want)
	}
	if got := fresh.protectText(line); got != want {
		t.Fatalf("carried line masked differently without registration:\n got %q\nwant %q", got, want)
	}
	if restored := fresh.restoreText(want); restored != line {
		t.Fatalf("round trip broken: %q", restored)
	}
}

// 端到端：模型原样复制别名标记，代理还原后必须能解析出真正的回复目标。
func TestIdentityPrivacyReplyMarkerSurvivesMasking(t *testing.T) {
	scope := newIdentityPrivacyScope()
	alias := scope.registerMessageID("1145141919")
	if alias == "1145141919" {
		t.Fatal("message id should have been aliased")
	}
	// 别名直接交给出站解析会被拒（不是纯数字），这正是必须先还原的原因。
	if _, _, ok := extractOutgoingReplyMarker(replyMarkerFor(alias) + " 看到了"); ok {
		t.Fatal("alias should not parse as a reply target before restoration")
	}
	id, rest, ok := extractOutgoingReplyMarker(scope.restoreText(replyMarkerFor(alias) + " 看到了"))
	if !ok || id != "1145141919" || rest != "看到了" {
		t.Fatalf("reply marker broken after restoration: id=%q rest=%q ok=%v", id, rest, ok)
	}
}

// 消息 ID 允许负号，QQ 号不允许；两者的判定不能混用。
func TestIsLikelyMessageID(t *testing.T) {
	for _, valid := range []string{"1145141919", "-810975", "1234"} {
		if !isLikelyMessageID(valid) {
			t.Fatalf("%q should be a message id", valid)
		}
	}
	for _, invalid := range []string{"", "123", "abc", "-", "12a45", "-12a45"} {
		if isLikelyMessageID(invalid) {
			t.Fatalf("%q should not be a message id", invalid)
		}
	}
	// QQ 号判定仍然拒绝负数。
	if isLikelyChatIdentifier("-810975") {
		t.Fatal("negative value must not be treated as a QQ id")
	}
}

func TestIdentityPrivacyDeferredExecuteRoundTrip(t *testing.T) {
	scope := newIdentityPrivacyScope()
	input := map[string]any{}
	for kind, real := range map[string]string{"user": "10001", "group": "123456", "message": "1145141919"} {
		input[kind] = scope.register(real, kind)
	}
	calls := []llm.ToolCall{{ID: "execute-1", Name: "tools_execute", Arguments: map[string]any{"name": "mcp__test__identity", "input": input}}}
	restored := scope.restoreToolCalls(calls)
	inner := restored[0].Arguments["input"].(map[string]any)
	if inner["user"] != "10001" || inner["group"] != "123456" || inner["message"] != "1145141919" {
		t.Fatalf("not restored: %#v", inner)
	}
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleAssistant, ToolCalls: restored}}})
	for _, m := range protected.Messages {
		if len(m.ToolCalls) > 0 {
			call := m.ToolCalls[0]
			if call.Name != "tools_execute" || call.ID != "execute-1" {
				t.Fatal("envelope changed")
			}
			for kind, alias := range input {
				if call.Arguments["input"].(map[string]any)[kind] != alias {
					t.Fatal("identity leaked")
				}
			}
		}
	}
}
