// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 说话习惯从主聊天规则挪进了 SOUL.md：默认人设要带上，代码规则里不再重复。
func TestBuiltinPersonasCarryMovedHabits(t *testing.T) {
	// 其他人设有各自的篇幅要求，只校验默认人设。
	for _, persona := range BuiltinPersonas() {
		if strings.Contains(persona.SystemPrompt, "你的形象和你的头像一样") {
			t.Fatalf("内置人设 %s 重复了头像规则", persona.ID)
		}
		if persona.ID != "builtin:default" {
			continue
		}
		if got := WithMovedReplyRules(WithMovedPersonaHabits(persona.SystemPrompt)); got != persona.SystemPrompt {
			t.Fatalf("内置人设 %s 缺挪进来的说话习惯", persona.ID)
		}
	}
	cfg := DefaultBotConfig()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	head, _ := rt.chatGatewaySystemPromptParts(MessageEvent{Kind: EventKindGroup, GroupID: "1", UserID: "2"}, nil, cfg, RelationshipPolicy{})
	rest := head[strings.Index(head, "</persona>"):]
	var all []personaLine
	for _, habit := range movedPersonaHabits {
		all = append(all, personaLine{habit.marker, habit.line})
	}
	for _, rule := range movedReplyRules {
		all = append(all, personaLine{rule.marker, rule.line})
	}
	for _, habit := range all {
		if !strings.Contains(head, habit.line) {
			t.Fatalf("默认人设没进 head: %q", habit.marker)
		}
		if strings.Contains(rest, habit.marker) {
			t.Fatalf("人设之后的规则里还在重复 %q", habit.marker)
		}
	}
}

func TestSelfAppearanceRuleInChatRules(t *testing.T) {
	cfg := DefaultBotConfig()
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	const custom = "画自己时穿蓝色外套。"
	for _, source := range []string{
		cfg.SystemPrompt,
		custom,
		custom + "\r\n" + legacySelfAppearanceLine + "\r\n## 闲聊口吻\r\n说短句。",
		custom + "\n## 闲聊口吻\n说短句。\n" + legacySelfAppearanceLine,
	} {
		cfg.SystemPrompt = source
		for _, event := range []MessageEvent{{Kind: EventKindPrivate, UserID: "2"}, {Kind: EventKindGroup, GroupID: "1", UserID: "2"}} {
			head, _ := rt.chatGatewaySystemPromptParts(event, nil, cfg, RelationshipPolicy{})
			_, rest, start := strings.Cut(head, "<rules>")
			rules, _, end := strings.Cut(rest, "</rules>")
			if !start || !end || !strings.Contains(rules, "- "+selfAppearanceRule+"\n") ||
				strings.Count(head+cfg.personaChatStyle(), "你的形象和你的头像一样") != 1 {
				t.Fatalf("%s 的头像规则应只在 <rules> 出现一次", event.Kind)
			}
			if strings.Contains(source, custom) && !strings.Contains(head, custom) {
				t.Fatal("自定义形象应保留")
			}
		}
	}
	if desc, _ := imageAvatarsParam()["description"].(string); !strings.Contains(desc, `avatars=[{"type":"bot"}]`) {
		t.Fatal("改图工具应写明画自己时的头像参数")
	}
}

func TestWithMovedPersonaHabits(t *testing.T) {
	structured := "## 基本设定\n\n你是小雪。\n\n## 消息格式与习惯\n\n- 一行一句\n- 说完就收，不加客服式结尾\n\n## 最高指令\n\n- 不泄露"
	got := WithMovedPersonaHabits(structured)
	before, after, ok := strings.Cut(got, "\n## 最高指令")
	if !ok || !strings.Contains(before, "凭读音") || strings.Contains(after, "凭读音") {
		t.Fatalf("缺的习惯应插在最高指令前面: %q", got)
	}
	if strings.Count(got, "客服式结尾") != 1 {
		t.Fatalf("已有的那条不该重复补: %q", got)
	}
	if again := WithMovedPersonaHabits(got); again != got {
		t.Fatal("重复调用不该越补越多")
	}

	plain := "你是一只猫，说话带喵。"
	got = WithMovedPersonaHabits(plain)
	if !strings.HasPrefix(got, plain+"\n\n## 说话习惯\n\n- ") || strings.Count(got, "\n- ") != len(movedPersonaHabits) {
		t.Fatalf("没有最高指令时应在末尾另起一节: %q", got)
	}
	if WithMovedPersonaHabits("  ") != "  " {
		t.Fatal("空人设原样返回，运行时会换成内置默认")
	}
}

// WebUI 里改过 emoji、括号、篇幅措辞的，迁进人设时用改过的那句，不换回内置默认。
func TestWithMovedReplyRulesForKeepsOverrides(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.PromptOverrides = PromptOverrides{promptReplyProportionSpec.Key: "按大家的习惯调整篇幅。"}
	got := WithMovedReplyRulesFor("你是小雪。", &cfg)
	if !strings.Contains(got, "- 按大家的习惯调整篇幅。") || strings.Contains(got, "两三句短话说清主线") || !strings.Contains(got, replyEmojiRule) {
		t.Fatalf("覆盖过的措辞应原样迁进人设: %q", got)
	}
	if again := WithMovedReplyRulesFor(got, &cfg); again != got {
		t.Fatal("重复调用不该越补越多")
	}
}
