// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

func TestMatchedAliasesInTextSmartKeepsDirectCalls(t *testing.T) {
	aliases := []string{"diana"}
	cases := []string{
		"diana",
		"diana 帮我看看这个报错",
		"diana，在吗",
		"diana你怎么看",
		"diana说说今天的安排",
		"在吗 diana",
		"这题怎么做啊 diana？",
		"diana 查一下明天天气",
	}
	for _, text := range cases {
		if got := matchedAliasesInText(text, aliases, AliasTriggerSmart); len(got) == 0 {
			t.Errorf("smart 模式漏掉了直接呼叫：%q", text)
		}
	}
}

func TestMatchedAliasesInTextSmartDropsQuotedMention(t *testing.T) {
	aliases := []string{"diana"}
	// 被引号整个括起来是在引述这个词本身，这是结构判断，保留。
	for _, text := range []string{"「diana」这个名字挺好听", "他说的“diana”是哪个"} {
		if got := matchedAliasesInText(text, aliases, AliasTriggerSmart); len(got) != 0 {
			t.Errorf("smart 模式应把整词引述当作没提到：%q（命中 %v）", text, got)
		}
	}
}

func TestMatchedAliasesInTextNoLongerGuessesDiscussionFromWording(t *testing.T) {
	aliases := []string{"diana"}
	// 「diana 的/说的/刚才」算谈论、「diana 帮/你/看看」算呼叫，这层区分以前靠三张
	// 中文词表。本项目不允许用关键词判断语义意图，那段判断已经删除：这些消息现在
	// 一律触发。要恢复区分应当由主动回复路由来判，而不是在代码里数词。
	for _, text := range []string{
		"diana 刚才那句话好怪",
		"diana的回复越来越慢了",
		"diana说的那个方案我觉得不行",
	} {
		if got := matchedAliasesInText(text, aliases, AliasTriggerSmart); len(got) == 0 {
			t.Errorf("称呼出现即应命中：%q", text)
		}
	}
}

func TestMatchedAliasesInTextLooseKeepsLegacyBehaviour(t *testing.T) {
	aliases := []string{"diana"}
	// 谈论类消息在 loose 档下必须仍然触发，这是升级前的行为。
	for _, text := range []string{"diana 刚才那句话好怪", "diana的回复越来越慢了"} {
		if got := matchedAliasesInText(text, aliases, AliasTriggerLoose); len(got) == 0 {
			t.Errorf("loose 模式应保持原行为并触发：%q", text)
		}
	}
}

func TestMatchedAliasesInTextStrictRequiresVocativePosition(t *testing.T) {
	aliases := []string{"diana"}
	if got := matchedAliasesInText("diana 帮我看看", aliases, AliasTriggerStrict); len(got) == 0 {
		t.Fatal("strict 模式应接受句首呼语")
	}
	if got := matchedAliasesInText("这题 diana 应该会做吧我猜", aliases, AliasTriggerStrict); len(got) != 0 {
		t.Fatalf("strict 模式不应接受夹在句中的称呼，命中 %v", got)
	}
}

func TestMatchedAliasesInTextRespectsASCIIWordBoundary(t *testing.T) {
	aliases := []string{"diana"}
	for _, text := range []string{"dianabc 是什么", "看看 https://example.com/diana2 这个", "adiana"} {
		if got := matchedAliasesInText(text, aliases, AliasTriggerSmart); len(got) != 0 {
			t.Errorf("ASCII 称呼不应粘在更长的词里命中：%q（命中 %v）", text, got)
		}
	}
	if got := matchedAliasesInText("diana-酱 在吗", aliases, AliasTriggerSmart); len(got) == 0 {
		t.Error("连字符不是单词字符，应该正常命中")
	}
}

func TestMatchedAliasesInTextNonASCIIAliasIgnoresWordBoundary(t *testing.T) {
	if got := matchedAliasesInText("小满帮我看看", []string{"小满"}, AliasTriggerSmart); len(got) == 0 {
		t.Fatal("中文称呼没有词边界概念，应正常命中")
	}
	// 「小满刚才说的那个」以前被词表判成谈论而不触发。语义判断已经交出去，中文称呼
	// 同样只按结构判定，出现即命中。
	if got := matchedAliasesInText("小满刚才说的那个", []string{"小满"}, AliasTriggerSmart); len(got) == 0 {
		t.Fatal("中文称呼出现即应命中")
	}
	if got := matchedAliasesInText("「小满」这名字不错", []string{"小满"}, AliasTriggerSmart); len(got) != 0 {
		t.Fatalf("整词引述仍应视为没提到，命中 %v", got)
	}
}

func TestNormalizeAliasTriggerModeFallsBackToSmart(t *testing.T) {
	for _, mode := range []AliasTriggerMode{"", "  ", "nonsense"} {
		if got := normalizeAliasTriggerMode(mode); got != AliasTriggerSmart {
			t.Errorf("normalizeAliasTriggerMode(%q) = %q，期望 smart", mode, got)
		}
	}
	if got := normalizeAliasTriggerMode(" LOOSE "); got != AliasTriggerLoose {
		t.Errorf("normalizeAliasTriggerMode 未忽略大小写和空白，得到 %q", got)
	}
}

// groupAliasEvent 构造一条群内纯文本消息，用于走完整的触发判定链路。
func groupAliasEvent(text string) MessageEvent {
	return MessageEvent{
		Kind:       EventKindGroup,
		GroupID:    "123",
		UserID:     "10001",
		RawMessage: text,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
}

func TestShouldHandleChatTriggerUsesStructuralAliasMatchOnly(t *testing.T) {
	runtime := NewRuntime(BotConfig{GroupTriggers: []string{"Diana"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	called := groupAliasEvent("Diana 帮我看看这个报错")
	if !runtime.shouldHandleChatTrigger(called, PlainText(called.Segments)) {
		t.Fatal("默认档位漏掉了直接呼叫")
	}

	// 「Diana 刚才那句话好怪」以前被词表判成谈论而不触发。用关键词判断语义意图已经
	// 从项目里移除，闸门只剩结构判断：称呼出现即触发。
	discussed := groupAliasEvent("Diana 刚才那句话好怪")
	if !runtime.shouldHandleChatTrigger(discussed, PlainText(discussed.Segments)) {
		t.Fatal("称呼出现即应触发")
	}

	// 整词引述仍然按结构排除。
	quoted := groupAliasEvent("「Diana」这名字挺好听")
	if runtime.shouldHandleChatTrigger(quoted, PlainText(quoted.Segments)) {
		t.Fatal("整词引述不该被当成呼叫")
	}
}

func TestShouldHandleChatTriggerLooseModeKeepsLegacyBehaviour(t *testing.T) {
	runtime := NewRuntime(
		BotConfig{GroupTriggers: []string{"Diana"}, GroupTriggerMode: AliasTriggerLoose},
		nilChannel{}, NewPluginManager(), nil, nil, nil, nil,
	)
	discussed := groupAliasEvent("Diana 刚才那句话好怪")
	if !runtime.shouldHandleChatTrigger(discussed, PlainText(discussed.Segments)) {
		t.Fatal("宽松档应保持升级前的行为")
	}
}

func TestReplyDecisionReasonMatchesTriggerGate(t *testing.T) {
	runtime := NewRuntime(BotConfig{GroupTriggers: []string{"Diana"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	// 判定理由和闸门必须用同一套匹配，否则后台会显示一条并不成立的触发原因。
	quoted := groupAliasEvent("「Diana」这名字挺好听")
	if reason := runtime.replyDecisionReason(quoted, PlainText(quoted.Segments), "replied"); reason == "群消息命中了触发称呼“Diana”" {
		t.Fatalf("判定理由仍然报告了已被闸门丢弃的称呼命中：%q", reason)
	}
	called := groupAliasEvent("Diana 帮我看看这个报错")
	if reason := runtime.replyDecisionReason(called, PlainText(called.Segments), "replied"); reason != "群消息命中了触发称呼“Diana”" {
		t.Fatalf("命中称呼时判定理由 = %q", reason)
	}
}

// 复现 2026-11-28 生产：发送「github.com/suink/diana」时，斜杠被当成词边界命中了触发词
// "diana"，绕过接话评分抢答。网址、域名、邮箱和文件路径里的称呼都不应触发。
func TestMatchedAliasesInTextIgnoresURLsAndPaths(t *testing.T) {
	aliases := []string{"diana", "Diana"}
	for _, text := range []string{
		"github.com/suink/diana",
		"看看github.com/suink/diana吧",
		"https://github.com/SuInk/Diana",
		"https://example.com/diana/issues",
		"diana.dev",
		"看看 diana.go 里面",
		"pkg.diana",
		"发邮件给 foo@diana.com",
		"发邮件给 diana@example.com",
		"/srv/diana",
		"./diana",
		"model/assistant/diana",
	} {
		for _, mode := range []AliasTriggerMode{AliasTriggerSmart, AliasTriggerLoose} {
			if got := matchedAliasesInText(text, aliases, mode); len(got) != 0 {
				t.Errorf("mode=%s 不应在网址或路径中命中：%q（命中 %v）", mode, text, got)
			}
		}
	}
	// 同一条消息里既有网址又有真实呼叫，或者带正常标点时，仍应命中。
	for _, text := range []string{
		"diana 帮我看看 github.com/suink/diana",
		"看看 github.com/suink/diana 吧 diana",
		"在吗 diana.",
		"diana: 帮我查一下",
		"diana/yuki 谁来答一下",
		"diana-酱 在吗",
	} {
		if got := matchedAliasesInText(text, aliases, AliasTriggerSmart); len(got) == 0 {
			t.Errorf("正常呼叫被误拦：%q", text)
		}
	}
}
