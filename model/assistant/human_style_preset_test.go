// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 真人版要教到「像真人发消息」这一层：句子短、句尾不点句号、闲聊不排版。
// 这三条以前只写了「句子短」，剩下两条靠模型自觉，线上就是一句一个句号的书面腔。
func TestHumanStyleTeachesRealChatHabits(t *testing.T) {
	prompt := ReplyStyleHuman.prompt(true, personaVoice{})
	for _, want := range []string{"不超过 30 字", "句尾一般不加句号", "不用 Markdown 排版", "绝大多数时候一条就说完"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("真人版缺少这条：%s", want)
		}
	}
	// 三条都带例外，否则正事会被这套习惯带歪：代码和报错不能改标点，
	// 讲技术、给步骤时该排版还要排版。
	for _, exception := range []string{"正事、代码、命令和报错原文不受这条影响", "在讲技术、给步骤时不受这条限制"} {
		if !strings.Contains(prompt, exception) {
			t.Errorf("规则没有给正事留出口：%s", exception)
		}
	}
	// 助手档不跟着变：它本来就该把话说完整。
	if strings.Contains(ReplyStyleAssistant.prompt(true, personaVoice{}), "句尾一般不加句号") {
		t.Error("助手档不该被真人版的习惯带走")
	}
}

// endsWithPeriod 报告这条消息的每一段是不是以句号收尾。按分条标记拆开看：
// 真人发两条，两条都点句号同样是书面腔。
func endsWithPeriod(text string) bool {
	for _, part := range strings.Split(text, notificationSplitMarker) {
		part = strings.TrimSpace(strings.ReplaceAll(part, notificationLineMarker, "\n"))
		if part == "" {
			continue
		}
		runes := []rune(part)
		if last := runes[len(runes)-1]; last == '。' {
			return true
		}
	}
	return false
}

func TestEndsWithPeriodDetector(t *testing.T) {
	for _, text := range []string{"今天好累。", "在的，怎么啦" + notificationSplitMarker + "刚看到消息。"} {
		if !endsWithPeriod(text) {
			t.Errorf("没认出句号收尾：%q", text)
		}
	}
	for _, text := range []string{"在的，怎么啦", "真的假的？", "笑死我了！", "端口被占了，lsof -i:8080 看一下"} {
		if endsWithPeriod(text) {
			t.Errorf("误判成句号收尾：%q", text)
		}
	}
}
