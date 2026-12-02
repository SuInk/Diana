package assistant

import (
	"strings"
	"testing"
)

func TestEveryStylePrefersCompactChatWithoutHardLimit(t *testing.T) {
	for _, style := range []ReplyStyle{ReplyStyleAssistant, ReplyStyleGentle, ReplyStyleLively, ReplyStyleConcise, ReplyStyleCatgirl, ReplyStyleHuman, ""} {
		for _, natural := range []bool{false, true} {
			prompt := style.prompt(natural, personaVoice{})
			combined := prompt + style.closingAnchor()
			for _, obsolete := range []string{"默认一条", "默认写成一段", "同一条末尾", "追问也留在同一条", "同一件事先用一条"} {
				if strings.Contains(combined, obsolete) {
					t.Errorf("style=%q natural=%v still forces one message: %s", style, natural, obsolete)
				}
			}
			// 节奏照真人发消息来：一条说一件事、话多就多发几条，不是一条写长。
			if !strings.Contains(prompt, "一条说一件事") || !strings.Contains(prompt, "话多就分几条发") || strings.Contains(prompt, "尽量少发几条") {
				t.Fatal("pacing must prefer short one-thing messages over packing everything into one")
			}
			if !strings.Contains(prompt, replyCompactPacingRule) {
				t.Errorf("style=%q natural=%v missing pacing", style, natural)
			}
			if !strings.Contains(prompt, replyConversationalIntentRule) {
				t.Errorf("style=%q missing conversational intent guidance", style)
			}
			for _, obsolete := range []string{"二十字往上就该拆开", "句与句之间写 " + notificationSplitMarker, "先给结论是一段、再讲理由是一段"} {
				if strings.Contains(prompt, obsolete) {
					t.Errorf("style=%q still encourages excessive splitting: %s", style, obsolete)
				}
			}
			if !strings.Contains(prompt, "按需答全") || !strings.Contains(prompt, "messages") {
				t.Fatal("pacing must preserve complete answers and structured formatting")
			}
			if strings.Contains(prompt, replySegmentationRule) != natural {
				t.Fatal("changed natural split toggle")
			}
		}
	}
}

func TestConversationalIntentPreservesExplicitHelp(t *testing.T) {
	for _, want := range []string{"不必每条都反问", "求助、评价或技术问题", "核心判断与依据", "裸缩写"} {
		if !strings.Contains(replyConversationalIntentRule, want) {
			t.Errorf("missing intent boundary %q", want)
		}
	}
}

func TestAnswerDepthTracksTheRequestNotJustItsTopic(t *testing.T) {
	for _, want := range []string{"篇幅按内容自然决定", "该展开就讲透", "值得附仓库/原文链接时直接给", "不强行附固定追问"} {
		if !strings.Contains(replyProportionRule, want) {
			t.Errorf("missing answer-depth boundary %q", want)
		}
	}
}

func TestClosingAnchorDoesNotDismissAnswerScope(t *testing.T) {
	for _, style := range KnownReplyStyles() {
		anchor := style.closingAnchor()
		if !strings.HasSuffix(anchor, replyDepthClosingAnchor) {
			t.Errorf("style=%q missing final depth reminder", style)
		}
		if strings.Contains(anchor, "上面全是能力边界和工具规则，不是说话方式") {
			t.Error("closing anchor dismisses earlier scope rules")
		}
	}
}

func TestReplyBrevityPreservesFormattingAndEvidence(t *testing.T) {
	if !strings.Contains(replyDepthClosingAnchor, "直给真判断和有信息量的内容") {
		t.Fatal("closing anchor must encourage substantive judgment")
	}
	for name, prompt := range map[string]string{
		"closing": replyDepthClosingAnchor,
		"tools":   replyToolResultBrevityRule,
	} {
		for _, obsolete := range []string{"不分条列点", "先用一小段", "几十个字就够"} {
			if strings.Contains(prompt, obsolete) {
				t.Errorf("%s still suppresses structure: %q", name, obsolete)
			}
		}
	}
	for _, want := range []string{"只写材料支持的事实", "核心结论和关键细节", "值得附链接时直接给", "不照抄原文"} {
		if !strings.Contains(replyToolResultBrevityRule, want) {
			t.Errorf("tool reminder missing scope/evidence boundary %q", want)
		}
	}
}

func TestNaturalCasualChatGuardrailsKeepColloquialCadence(t *testing.T) {
	for _, want := range []string{"只抛一个点", "句末通常不加句号", "不凑 1. 2. 3. 清单", "不端水", "不主动解梗图题"} {
		if !strings.Contains(replyCasualTakeRule, want) {
			t.Errorf("replyCasualTakeRule missing %q: %q", want, replyCasualTakeRule)
		}
	}
	for _, want := range []string{"干脆表态", "不两头端水", "自曝 AI 能力限制"} {
		if !strings.Contains(replyConversationalIntentRule, want) {
			t.Errorf("replyConversationalIntentRule missing %q: %q", want, replyConversationalIntentRule)
		}
	}
	if !strings.Contains(replySegmentationRule, "闲聊示例：messages=[") || !strings.Contains(replySegmentationRule, "末尾通常不加句号") {
		t.Errorf("replySegmentationRule should include casual multi-bubble example and trailing-period hint: %q", replySegmentationRule)
	}
	if strings.Contains(defaultPromptChineseSlang, "用比喻、拟人、意象") || !strings.Contains(defaultPromptChineseSlang, "不硬拗比喻") {
		t.Errorf("defaultPromptChineseSlang should encourage punchy colloquial banter instead of literary metaphors: %q", defaultPromptChineseSlang)
	}
	if !strings.Contains(promptLongTermMemory, "长期记忆不会每轮自动带入上下文") || !strings.Contains(promptLongTermMemory, "按需用 memory") {
		t.Errorf("promptLongTermMemory missing on-demand memory wording: %q", promptLongTermMemory)
	}
}
