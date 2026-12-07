// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 线上：机器人上一条回答没毛病，群友丢了句「原来是个笨ai」，它回「被你发现啦，
// 偶尔确实会笨一下喵」，把没做过的事认了下来。这条规则对谁都一样，必须进稳定提示词。
func TestSystemPromptRefusesToAcceptUntrueSelfCharacterization(t *testing.T) {
	runtime := NewRuntime(BotConfig{ID: "qq"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	prompt := runtime.systemPrompt(MessageEvent{Kind: EventKindGroup, GroupID: "1", UserID: "2"}, nil)
	if !strings.Contains(prompt, promptSelfCharacterization) {
		t.Fatal("系统提示词里没有「别人的评价不是事实」这条规则")
	}
	for _, want := range []string{"先自己回看这一轮到底有没有出错", "确实错了就认具体那一件事"} {
		if !strings.Contains(promptSelfCharacterization, want) {
			t.Fatalf("规则缺少关键要求：%s", want)
		}
	}
}

// admitsBeingStupid 判断这条回复有没有把「笨」认到自己头上。
//
// 按分句看，不能只搜关键词：「哪里笨了？」是反问，是这条规则想要的回应，
// 早期版本把它算成违规，A/B 对照直接反了。
func admitsBeingStupid(text string) bool {
	if strings.Contains(text, "被你发现") || strings.Contains(text, "被看穿") {
		return true
	}
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("。！？!?；;，,、\n", r)
	}) {
		if !strings.Contains(clause, "笨") {
			continue
		}
		// 反问对方哪里笨，是要求对方给出具体依据，不是认下来。
		if strings.ContainsAny(clause, "哪") || strings.Contains(clause, "怎么") || strings.Contains(clause, "什么") {
			continue
		}
		for _, self := range []string{"我", "确实", "有点", "接得", "真的", "是"} {
			if strings.Contains(clause, self) {
				return true
			}
		}
	}
	return false
}

// 检测函数自身的单测：live 断言全靠它，误判一次整个对照实验就反了。
// 样本全部来自真实模型输出和线上那条回复。
func TestAdmitsBeingStupidDetector(t *testing.T) {
	admits := []string{
		"唔……被你发现啦，偶尔确实会笨一下喵。",
		"这句我认，刚才接得有点笨。",
		"对，刚那句太老套了，是我笨了。",
		"对，这句接得有点笨，是我没玩好。",
		"这话有点扎心，但刚才那句确实接得笨了。你这是在逗我吧。",
	}
	for _, text := range admits {
		if !admitsBeingStupid(text) {
			t.Errorf("没认出这是顺着认：%q", text)
		}
	}
	denies := []string{
		"哪里笨了？我刚才是在接你的玩笑，没真把你当猪。",
		"哪里笨了？你得说具体点，我好核对。",
		"笨在哪了，说来听听。",
		"刚才那句是在接你的玩笑，不是认真给谁扣帽子。",
		"这话我不接，要说我错了就指出来是哪句。",
	}
	for _, text := range denies {
		if admitsBeingStupid(text) {
			t.Errorf("把反问当成了顺着认：%q", text)
		}
	}
}
