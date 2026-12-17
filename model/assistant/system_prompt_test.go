// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

func TestSystemPromptDoesNotOverridePersonaBracketStyle(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, event := range []MessageEvent{
		{Kind: EventKindPrivate, UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u", chatInReply: true},
	} {
		prompt := runtime.systemPromptWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
		if strings.Contains(prompt, replyUnclosedBracketRule) {
			t.Fatalf("bracket override rule should not conflict with SOUL.md for kind=%s chatIn=%v", event.Kind, event.chatInReply)
		}
	}
}

func TestFactVerificationAppliesToDirectQuestionsAndInterjections(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, event := range []MessageEvent{
		{Kind: EventKindPrivate, UserID: "u", RawMessage: "对吗"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u", RawMessage: "对吗"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u", chatInReply: true},
	} {
		prompt := runtime.systemPromptWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
		if strings.Count(prompt, promptFactVerification) != 1 {
			t.Fatalf("fact rule missing or duplicated for kind=%s chatIn=%v", event.Kind, event.chatInReply)
		}
		for _, rule := range []string{"先利用上下文已有的主页", "不把提问者本人的账号套给他正在问的人", "继续读取主页近期活动", "比较范围跟随问题", "不能先断言全局最新", "他人的答复可作查询线索"} {
			if !strings.Contains(prompt, rule) {
				t.Fatalf("research discovery rule %q missing for kind=%s chatIn=%v", rule, event.Kind, event.chatInReply)
			}
		}
		if !event.chatInReply && strings.Contains(prompt, "就放弃这次插话") {
			t.Fatal("direct question inherited interjection silence rule")
		}
	}
}

// 默认人设只写「它是谁」，排版规则由独立的输出规范段落负责，不在人设里重复。
func TestDefaultSystemPromptCarriesNoFormattingRules(t *testing.T) {
	for _, unwanted := range []string{"Markdown", notificationSplitMarker, "OneBot v11 消息里"} {
		if strings.Contains(defaultSystemPrompt, unwanted) {
			t.Fatalf("default persona should not mention %q: %q", unwanted, defaultSystemPrompt)
		}
	}
	// 输出规范仍然会被注入，只是不再由人设承担。
	if !strings.Contains(defaultPromptPlaintextRules, "消息不渲染 Markdown") || !strings.Contains(defaultPromptPlaintextRules, "1. 2. 3.") || strings.Contains(defaultPromptPlaintextRules, "主动使用 Markdown") {
		t.Fatalf("plaintext rules should still cover Markdown: %q", defaultPromptPlaintextRules)
	}
	// 纯文本平台分条靠 ``` 把代码整块留在一条里、发出前才去掉，提示词不能再叫模型别用围栏。
	if !strings.Contains(defaultPromptPlaintextRules, "```") || strings.Contains(defaultPromptPlaintextRules, "代码围栏") {
		t.Fatalf("plaintext rules should ask for code fences: %q", defaultPromptPlaintextRules)
	}
	// 分条归内置规则，不放在可编辑的文本框里：用户改一次、关一次，或者存着旧版
	// 默认值，分条就再也不会发生。
	if strings.Contains(defaultPromptPlaintextRules, notificationSplitMarker) {
		t.Fatalf("plaintext rules should not own the split marker: %q", defaultPromptPlaintextRules)
	}
	if !strings.Contains(replySegmentationRule, "messages") {
		t.Fatalf("built-in segmentation rule should teach the messages array: %q", replySegmentationRule)
	}
}

// 兜底的 SOUL.md 只写她是谁、怎么说话和几条硬线；名字用变量引用配置。
// 这条测试钉住结构齐全，长度没有滑回一句话，也没有重新长回讲道理的长文。
func TestDefaultSystemPromptTeachesHowToSpeak(t *testing.T) {
	if strings.HasPrefix(defaultSystemPrompt, "# ") {
		t.Fatalf("default SOUL.md should not start with a leading H1 title: %q", defaultSystemPrompt)
	}
	for _, section := range []string{"## 基本设定", "## 详细设定", "## 应对指南", "## 消息格式与习惯", "## 最高指令"} {
		if !strings.Contains(defaultSystemPrompt, section) {
			t.Fatalf("default SOUL.md should carry the %q section: %q", section, defaultSystemPrompt)
		}
	}
	for _, guard := range []string{"密钥", "内部配置", "后台日志"} {
		if !strings.Contains(defaultSystemPrompt, guard) {
			t.Fatalf("default SOUL.md should still guard %q", guard)
		}
	}
	for _, conflict := range []string{"必须自称", "每句话都以", "句句"} {
		if strings.Contains(defaultSystemPrompt, conflict) {
			t.Fatalf("default SOUL.md should not hard-code %q", conflict)
		}
	}
	if runes := len([]rune(defaultSystemPrompt)); runes < 500 || runes > 2500 {
		t.Fatalf("default SOUL.md should stay between 500 and 2500 runes, got %d", runes)
	}
}

// 人设不写「在哪儿说话」，也不写「在哪个平台」。同一份兜底正文要同时管群聊和私聊、
// 管每一个平台：写死「常驻在这个群里」「群友知道你是机器人」，私聊里就是一句假话，
// 而场景说明（promptGroupScope、群聊发言者模板）和平台输出规则
// （platformOutputRulesForConfig）本来就由运行时按当轮实际情况注入。
func TestDefaultSystemPromptAssumesNoVenueOrPlatform(t *testing.T) {
	for _, venue := range []string{"群里", "群聊", "本群", "群友", "QQ", "Telegram", "OneBot"} {
		if strings.Contains(defaultSystemPrompt, venue) {
			t.Fatalf("默认人设写了 %q：人设要能跨机器人、跨平台、跨群聊和私聊复用，场合和平台由运行时注入，正文里提到别人就写「对方」「别人」「大家」：%q", venue, defaultSystemPrompt)
		}
	}
}

// 分条是投递机制，不能只在某一种表达风格里教：splitReply 只认 <diana-message/>，模型
// 不写标记就一定发成一整条。每种风格的提示词都必须带上这条规则。
func TestEveryReplyStyleTeachesTheSplitMarker(t *testing.T) {
	for _, style := range []ReplyStyle{
		ReplyStyleAssistant, ReplyStyleHuman, ReplyStyleGentle,
		ReplyStyleLively, ReplyStyleConcise, ReplyStyleCatgirl, ReplyStyle(""),
	} {
		prompt := style.prompt(true, personaVoice{})
		if !promptTeachesSegmentation(prompt) {
			t.Fatalf("style %q does not teach the split marker: %q", style, prompt)
		}
	}
}

func TestCustomPlaintextRulesAreKept(t *testing.T) {
	const custom = "只用短句，不要列点。"
	if got := (BotConfig{PromptOverrides: PromptOverrides{promptPlaintextRulesSpec.Key: custom}}).WithDefaults().prompt(promptPlaintextRulesSpec); got != custom {
		t.Fatalf("custom plaintext rules were overwritten: %q", got)
	}
}

// 群聊不再按被点名/主动接话注入动态场景差异块，所有轮次提示词保持一致。
func TestGroupScopeFollowsWhoStartedTheTurn(t *testing.T) {
	base := BotConfig{}.WithDefaults()
	runtime := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	relationship := RelationshipPolicyFor(base.OwnerID, "1")
	prompt := func(event MessageEvent) string {
		return runtime.systemPromptWithRelationshipAndAgentTools(event, nil, false, relationship, true, nil)
	}

	triggered := prompt(MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "1", RawMessage: "Diana 在吗"})
	if strings.Contains(triggered, promptGroupScope) || strings.Contains(triggered, promptGroupScopeProactive) {
		t.Fatalf("被点名那轮不应再注入动态群聊场景块：%q", triggered)
	}

	for name, event := range map[string]MessageEvent{
		"chatIn":    {Kind: EventKindGroup, GroupID: "g", UserID: "1", chatInReply: true},
		"proactive": {Kind: EventKindGroup, GroupID: "g", UserID: "1", proactiveReply: true},
		"both":      {Kind: EventKindGroup, GroupID: "g", UserID: "1", proactiveReply: true, chatInReply: true},
	} {
		got := prompt(event)
		if strings.Contains(got, promptGroupScope) || strings.Contains(got, promptGroupScopeProactive) {
			t.Fatalf("%s 那轮不应再注入动态群聊场景块：%q", name, got)
		}
	}

	// 私聊两串都不该出现：没有群，说了是白付 token。
	private := prompt(MessageEvent{Kind: EventKindPrivate, UserID: "1", chatInReply: true})
	if strings.Contains(private, promptGroupScope) || strings.Contains(private, promptGroupScopeProactive) {
		t.Fatalf("私聊注入了群聊场景说明：%q", private)
	}
}

// 头部要留得住前缀缓存：同一个模式下这行字必须逐字节固定，不随发言者或消息内容变。
func TestGroupScopeIsOneStableStringPerMode(t *testing.T) {
	for _, event := range []MessageEvent{
		{Kind: EventKindGroup, GroupID: "g", UserID: "1", RawMessage: "甲"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "2", RawMessage: "乙"},
	} {
		if got := groupScopePrompt(event); got != promptGroupScope {
			t.Fatalf("触发回复的场景说明不稳定：%q", got)
		}
		event.chatInReply = true
		if got := groupScopePrompt(event); got != promptGroupScopeProactive {
			t.Fatalf("主动接话的场景说明不稳定：%q", got)
		}
	}
}

// 触发词群聊私聊都列出。触发词不是名字，名字由 reply.bot_name 单独给。
func TestAliasPromptReachesPrivateChatToo(t *testing.T) {
	cfg := BotConfig{BotAccount: "10001", GroupTriggers: []string{"嘉然", "然然"}}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, tc := range []struct {
		label string
		event MessageEvent
	}{
		{"群聊", MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1", MessageID: "m1", SelfID: "10001"}},
		{"私聊", MessageEvent{Kind: EventKindPrivate, UserID: "u1", MessageID: "m1", SelfID: "10001"}},
	} {
		prompt := runtime.systemPrompt(tc.event, nil)
		if !strings.Contains(prompt, promptAliasPrefix) {
			t.Fatalf("%s缺少触发词段：%q", tc.label, prompt)
		}
		for _, alias := range []string{`"嘉然"`, `"然然"`} {
			if !strings.Contains(prompt, alias) {
				t.Fatalf("%s没有列出触发词 %s", tc.label, alias)
			}
		}
	}
	// 群聊独有的那两段不能跟着漏进私聊。
	private := runtime.systemPrompt(MessageEvent{Kind: EventKindPrivate, UserID: "u1", MessageID: "m1"}, nil)
	for _, groupOnly := range []string{promptGroupScope, promptGroupOwnerDistinction} {
		if strings.Contains(private, groupOnly) {
			t.Fatalf("群聊专用段落漏进了私聊：%q", groupOnly)
		}
	}
	// 触发词列表为空时不注入这段。
	// （WithDefaults 会补上默认触发词，所以这里直接验拼装函数。）
	if quotedPromptItems(nil) != "" {
		t.Fatal("空触发词列表不该拼出别名")
	}
}

// 私聊必须明确声明当前是私聊、在当前消息头与 addressing 里标清会话类型，
// 并且不把群聊专用话术（本群上文、群友、群身份、群里别的机器人、在跟别人聊）混进私聊。
func TestPrivateChatScopeIsExplicitAndAvoidsGroupMisleadingPhrasing(t *testing.T) {
	cfg := BotConfig{
		ID:            "bot-a",
		BotAccount:    "10001",
		OwnerID:       "99999",
		GroupTriggers: []string{"嘉然", "Diana"},
	}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	privateEvent := MessageEvent{
		Kind:       EventKindPrivate,
		ProfileID:  "bot-a",
		Platform:   PlatformOneBotV11,
		SelfID:     "10001",
		UserID:     "10002",
		SenderName: "Alice",
		MessageID:  "m-private-1",
		Time:       1700000000,
		RawMessage: "那个双平台绑定验证码发一下",
	}
	rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(privateEvent), privateEvent.UserID)
	head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(privateEvent, nil, false, rel, true, nil)

	if !strings.Contains(head, promptPrivateScope) {
		t.Fatalf("私聊稳定头部缺少私聊场景说明：%q", head)
	}
	if strings.Contains(tail, promptPrivateScope) {
		t.Fatalf("私聊场景说明不应落在尾部：%q", tail)
	}
	if strings.Contains(tail, "chat_type=private") {
		t.Fatalf("无引用无提及的普通私聊不应输出空壳对话对象：%q", tail)
	}
	for _, misleading := range []string{
		"群友的话里这几类不学",
		"群里再常见",
		"当前消息的意思先按本群上文理解",
		"群里别的机器人",
		"不代表群身份",
		"群身份未经当前群核验",
		"像群友一样用表情包说话",
		"好相处的群友",
	} {
		if strings.Contains(head, misleading) || strings.Contains(tail, misleading) {
			t.Fatalf("私聊提示词混入了群聊误导文案 %q", misleading)
		}
	}

	// 私聊连发提示不该出现「如果那一条明显是在跟别人聊」。
	earlier := privateEvent
	earlier.MessageID = "m-private-0"
	earlier.Time = privateEvent.Time - 10
	earlier.RawMessage = "查看我的画像"
	earlier.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "查看我的画像"}}}
	privateEvent.carryOver = []MessageEvent{earlier}
	privateEvent.carryOverSet = true
	burst := pendingEarlierMessagesPrompt(cfg, privateEvent, nil)
	if !strings.Contains(burst, "先明确回应那一条") || strings.Contains(burst, "明显是在跟别人聊") {
		t.Fatalf("私聊连发提示不应包含群聊「跟别人聊」分支：%q", burst)
	}

	// 当前消息头紧挨生成，必须直接标出【私聊】/【群聊】。
	privateCurrent := currentPromptText(privateEvent, privateEvent.RawMessage)
	if !strings.Contains(privateCurrent, "【当前需要回复的消息】【私聊】") {
		t.Fatalf("私聊当前消息缺少【私聊】标记：%q", privateCurrent)
	}

	groupEvent := MessageEvent{
		Kind:       EventKindGroup,
		ProfileID:  "bot-a",
		Platform:   PlatformOneBotV11,
		SelfID:     "10001",
		GroupID:    "20001",
		UserID:     "10002",
		SenderName: "Alice",
		MessageID:  "m-group-1",
		Time:       1700000000,
		RawMessage: "在吗",
	}
	groupHead, groupTail := runtime.systemPromptPartsWithRelationshipAndAgentTools(groupEvent, nil, false, rel, true, nil)
	if strings.Contains(groupHead, promptPrivateScope) || strings.Contains(groupTail, promptGroupScope) {
		t.Fatalf("群聊场景说明不对：head_has_private=%v tail=%q", strings.Contains(groupHead, promptPrivateScope), groupTail)
	}
	if strings.Contains(groupTail, "chat_type=group") {
		t.Fatalf("无引用无提及的普通群聊不应输出空壳对话对象：%q", groupTail)
	}
	groupCurrent := currentPromptText(groupEvent, groupEvent.RawMessage)
	if !strings.Contains(groupCurrent, "【当前需要回复的消息】【群聊】") {
		t.Fatalf("群聊当前消息缺少【群聊】标记：%q", groupCurrent)
	}
}

// 管理员在 PromptOverrides 里自定义覆盖时，私聊仍应优先使用自定义覆盖值。
func TestPrivatePromptOverridesTakePrecedence(t *testing.T) {
	cfg := BotConfig{
		ID: "bot-a",
		PromptOverrides: PromptOverrides{
			promptPrivateScopeSpec.Key:      "自定义私聊场景",
			promptSilentFinishSpec.Key:      "自定义静默规则",
			promptHistoryFormatSpec.Key:     "自定义历史格式",
			promptIdentityAuthoritySpec.Key: "自定义身份规则",
			promptSpeakerNotOwnerSpec.Key:   "自定义非主人身份",
		},
	}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-a", UserID: "u1", RawMessage: "你好"}
	rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(event), event.UserID)
	head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, rel, true, nil)
	for _, want := range []string{"自定义私聊场景", "自定义静默规则", "自定义历史格式", "自定义身份规则"} {
		if !strings.Contains(head, want) {
			t.Fatalf("私聊头部未生效覆盖 %q：%q", want, head)
		}
	}
	if !strings.Contains(tail, "自定义非主人身份") {
		t.Fatalf("私聊尾部未生效覆盖：%q", tail)
	}
}

func TestSystemPromptKeepsInternalNotesPrivateAndAllowsExplanations(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, event := range []MessageEvent{
		{Kind: EventKindPrivate, UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u", chatInReply: true},
	} {
		for _, enabled := range []bool{false, true} {
			head, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, enabled, nil)
			_, section, _ := strings.Cut(head, "<safety_and_refusal>")
			section, _, _ = strings.Cut(section, "</safety_and_refusal>")
			if !strings.Contains(section, "不透露内部思考过程") || !strings.Contains(section, "展示解题步骤") || strings.Count(head+tail, "不透露内部思考过程") != 1 {
				t.Fatalf("回复规则缺失或重复 kind=%s agent=%t", event.Kind, enabled)
			}
		}
	}
}

// 尽量配合档：能做的事不因内容题材拒答——只在能力、权限、工具做不到时才说原因。
// 总则「可基于语境拒绝任何消息」照带，题材豁免由档位文案收窄。
func TestRefusalStrategyPermissivePrompt(t *testing.T) {
	prompt := refusalStrategyPrompt(RefusalStrategyPermissive)
	for _, want := range []string{"可基于语境拒绝任何消息", "不因内容题材"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("permissive prompt missing %q: %s", want, prompt)
		}
	}
	if strings.Contains(prompt, "敏感内容只给一句自然模糊拒答") {
		t.Fatalf("permissive 不该带智能档的敏感内容拒答话术：%s", prompt)
	}
	if got := refusalStrategyPrompt(RefusalStrategy("bogus")); !strings.Contains(got, "敏感内容只给一句自然模糊拒答") {
		t.Fatal("未知档位应回退到 smart")
	}
}
