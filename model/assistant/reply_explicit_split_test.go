package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestReplyPromptsUseTheActualEventSplitMode(t *testing.T) {
	for _, natural := range []bool{true, false} {
		cfg := BotConfig{NaturalReplySplitEnabled: boolPointer(natural)}.WithDefaults()
		r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		for _, event := range []MessageEvent{
			{Kind: EventKindGroup},
			{Kind: EventKindGroup, proactiveReply: true},
			{Kind: EventKindGroup, proactiveReply: true, chatInReply: true},
			{Kind: EventKindPrivate},
		} {
			wantsNatural := natural
			mainPrompt := r.systemPromptWithMode(event, nil, event.proactiveReply)
			persona := r.withUserFacingPersona(event, []llm.Message{{Role: llm.RoleUser, Content: "test"}})
			for _, prompt := range []string{mainPrompt, persona[0].Content} {
				if strings.Contains(prompt, replySegmentationRule) != wantsNatural || strings.Contains(prompt, replySegmentationMarkerOnlyRule) == wantsNatural {
					t.Fatalf("natural=%v kind=%s casual=%v prompt disagrees with delivery", natural, event.Kind, event.chatInReply)
				}
			}
		}
	}
}

func TestCasualChatUsesMarkersForIndependentUtterances(t *testing.T) {
	parts := []string{"唔……在呢喵", "这么晚了还没睡呀，怎么啦喵？", "本喵有点困困的，正慢吞吞听着呢喵~"}
	event := MessageEvent{Kind: EventKindGroup, proactiveReply: true, chatInReply: true}
	got := splitEventChatReply(strings.Join(parts, notificationSplitMarker), BotConfig{}.WithDefaults(), event)
	if len(got) != len(parts) || strings.Join(got, "\n") != strings.Join(parts, "\n") {
		t.Fatalf("explicit utterances were joined or altered: %q", got)
	}
	list := "1. 检查连接" + notificationLineMarker + "2. 查看日志"
	got = splitEventChatReply(list, BotConfig{}.WithDefaults(), event)
	if len(got) != 1 || got[0] != "1. 检查连接\n2. 查看日志" {
		t.Fatalf("list layout was flattened or split: %q", got)
	}
}

func TestProactiveRepliesHonorExplicitMarkers(t *testing.T) {
	for _, natural := range []bool{true, false} {
		cfg := BotConfig{NaturalReplySplitEnabled: boolPointer(natural), ReplyMaxBubbles: 1}.WithDefaults()
		for _, casual := range []bool{true, false} {
			event := MessageEvent{Kind: EventKindGroup, proactiveReply: true, chatInReply: casual}
			got := splitEventChatReply("第一句"+notificationSplitMarker+"第二句"+notificationSplitMarker+"第三句", cfg, event)
			if !natural {
				if len(got) != 1 || got[0] != "第一句\n第二句\n第三句" {
					t.Fatalf("disabled multi-message: %q", got)
				}
				continue
			}
			if len(got) != 3 || strings.Join(got, "|") != "第一句|第二句|第三句" {
				t.Fatalf("natural=%v casual=%v explicit splits=%q", natural, casual, got)
			}
		}
	}
}

// 真实换行等同 <diana-br/>：两句普通话之间的换行和标记一样拆成两条。
func TestRoutedRequestRawNewlineActsAsLineMarker(t *testing.T) {
	for _, natural := range []bool{true, false} {
		cfg := BotConfig{NaturalReplySplitEnabled: boolPointer(natural), ReplyMaxBubbles: 4}.WithDefaults()
		event := MessageEvent{Kind: EventKindGroup, proactiveReply: true}
		got := splitEventChatReply("先给结论\n再补充理由", cfg, event)
		want := splitEventChatReply("先给结论"+notificationLineMarker+"再补充理由", cfg, event)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("natural=%v raw newline controlled delivery: %q", natural, got)
		}
	}
}

func TestCasualReplyUsesLineMarkersInsideCodeFences(t *testing.T) {
	text := "说明" + notificationSplitMarker + "```txt" + notificationLineMarker + "literal" + notificationLineMarker + "```" + notificationSplitMarker + "结尾"
	got := splitEventChatReply(text, BotConfig{}.WithDefaults(), MessageEvent{Kind: EventKindGroup, chatInReply: true})
	if len(got) != 3 || got[1] != "```txt\nliteral\n```" {
		t.Fatalf("code layout marker was not restored: %q", got)
	}
}

func TestCasualPacingPromptDoesNotApplyToRoutedRequests(t *testing.T) {
	r := NewRuntime(DefaultBotConfig(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, casual := range []bool{true, false} {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "100", UserID: "200", proactiveReply: true, chatInReply: casual}
		prompt := r.systemPromptWithMode(event, nil, true)
		if strings.Contains(prompt, proactiveReplyPacingPrompt) != casual {
			t.Fatalf("casual=%v pacing prompt applied to wrong route", casual)
		}
		if !strings.Contains(prompt, proactiveReplyToolResultPrompt) {
			t.Fatal("tool-result truthfulness rule was lost")
		}
		if !strings.Contains(prompt, notificationSplitMarker) || !strings.Contains(prompt, notificationLineMarker) || strings.Contains(prompt, "不使用分条标记") || strings.Contains(prompt, "最终只发送一条") {
			t.Fatalf("casual=%v prompt still suppresses explicit splitting", casual)
		}
	}
}

// 11-29 生产群里出 5 道练习题写了 4 个 <diana-message/>，但「题 1（…）」没认成小节标题、
// 「(1)/(2)/(3)」没认成列表项，结果 splitReplyBlocks 按行拆成 41 条刷屏。认出题号标题与
// 括号序号后，导语、各道题与参考答案各自成条，不再把每一小问拆碎。
func TestExamSectionAndParenthesizedListStayGrouped(t *testing.T) {
	reply := strings.Join([]string{
		"给你出 3 道贴近真题难度的练习题，最后附简明参考答案",
		"题 1（静态特性与精度选型）\n某压力传感器标定结果如下：\n0 kPa：正 0.00，反 0.02\n50 kPa：正 5.05，反 5.13\n(1) 计算线性度\n(2) 计算迟滞误差\n(3) 比较两块压力表选型\n\n题 2（电阻应变片全桥）\n四片相同应变片组成直流全桥。\n（1）说明接入位置\n（2）推导输出关系",
		"第 3 题 差动电容传感器\n某差动变极距平板电容初始极距 0.5 mm。\n(a) 推导灵敏度表达式\n(b) 估算相对非线性误差",
		"参考答案要点：\n1. (1) 线性度 ±0.9%\n   (2) 迟滞误差 ±0.4%\n2. (1) 对臂同号、邻臂异号\n   (2) 消除非线性与零点温漂",
	}, notificationSplitMarker)

	got := splitEventChatReply(reply, BotConfig{Platform: PlatformOneBotV11}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	if len(got) != 5 {
		t.Fatalf("expected 5 grouped bubbles (intro + 3 problems + answers), got %d: %#v", len(got), got)
	}
	if !strings.Contains(got[1], "题 1（静态特性与精度选型）") || !strings.Contains(got[1], "(3) 比较两块压力表选型") {
		t.Fatalf("problem 1 was split unexpectedly: %q", got[1])
	}
	if !strings.Contains(got[2], "题 2（电阻应变片全桥）") || !strings.Contains(got[2], "（2）推导输出关系") {
		t.Fatalf("problem 2 was split unexpectedly: %q", got[2])
	}
	if !strings.Contains(got[3], "第 3 题") || !strings.Contains(got[3], "(b) 估算相对非线性误差") {
		t.Fatalf("problem 3 was split unexpectedly: %q", got[3])
	}
	if !strings.Contains(got[4], "参考答案要点") || !strings.Contains(got[4], "消除非线性与零点温漂") {
		t.Fatalf("answer key was split unexpectedly: %q", got[4])
	}

	// 普通括号旁白不能误判为括号序号列表。
	aside := splitEventChatReply("（翻了眼官网）\n确实还没发公告", BotConfig{Platform: PlatformOneBotV11}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	if len(aside) != 2 {
		t.Fatalf("parenthetical aside must not be treated as list item: %#v", aside)
	}

	// 中文顿号序号列表和括号中文序号保留在同条。
	cnList := splitEventChatReply("步骤如下：\n一、先拉取代码\n二、运行测试\n（一）确认无报错", BotConfig{Platform: PlatformOneBotV11}.WithDefaults(), MessageEvent{Kind: EventKindGroup})
	if len(cnList) != 1 {
		t.Fatalf("chinese numeral list was split: %#v", cnList)
	}
}
