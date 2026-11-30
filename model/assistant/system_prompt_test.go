// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

func TestSystemPromptConstrainsParentheticalAsides(t *testing.T) {
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, event := range []MessageEvent{
		{Kind: EventKindPrivate, UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u"},
		{Kind: EventKindGroup, GroupID: "g", UserID: "u", chatInReply: true},
	} {
		prompt := runtime.systemPromptWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, true, nil)
		if strings.Count(prompt, replyUnclosedBracketRule) != 1 {
			t.Fatalf("bracket rule missing or duplicated for kind=%s chatIn=%v", event.Kind, event.chatInReply)
		}
	}
	for _, boundary := range []string{"吐槽、内心独白或俏皮话", "不要只把括号去掉", "信息注释", "代码", "数学表达式", "引用原文", "人设明确要求的动作描写", "行尾单独一个「（」作为语气符号可以保留"} {
		if !strings.Contains(replyUnclosedBracketRule, boundary) {
			t.Errorf("bracket rule lost boundary %q", boundary)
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
		for _, rule := range []string{"先利用上下文已有的主页", "不把提问者画像里的账号套给他正在问的人", "继续读取主页近期活动", "比较范围跟随问题", "不能先断言全局最新", "他人的答复可作查询线索"} {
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
	if !strings.Contains(replySegmentationRule, notificationSplitMarker) {
		t.Fatalf("built-in segmentation rule should teach the split marker: %q", replySegmentationRule)
	}
}

// 兜底的 SOUL.md 只写她是谁、怎么说话和几条硬线；名字用变量引用配置。
// 这条测试钉住结构齐全，长度没有滑回一句话，也没有重新长回讲道理的长文。
func TestDefaultSystemPromptTeachesHowToSpeak(t *testing.T) {
	for _, section := range []string{"# 内置默认", "## 基本设定", "## 详细设定", "## 应对指南", "## 消息格式与习惯", "## 最高指令"} {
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

// 用户发图（尤其是表情包）时，模型很容易把画面解说当成回复发出去。带图这轮
// 必须注入自然回应的规则，纯文字那轮不注入，免得白占提示词。
func TestSystemPromptTeachesNaturalImageReply(t *testing.T) {
	base := BotConfig{}.WithDefaults()
	runtime := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	relationship := RelationshipPolicyFor(UserMemoryProfile{}, base.OwnerID, "1")

	withImage := MessageEvent{Kind: EventKindPrivate, UserID: "1", Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.com/a.png"}}}}
	prompt := runtime.systemPromptWithRelationshipAndAgentTools(withImage, nil, false, relationship, true, nil)
	if !strings.Contains(prompt, promptImageReply) {
		t.Fatalf("image turn is missing the natural-reply rule: %q", prompt)
	}

	textOnly := MessageEvent{Kind: EventKindPrivate, UserID: "1", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "在吗"}}}}
	if prompt := runtime.systemPromptWithRelationshipAndAgentTools(textOnly, nil, false, relationship, true, nil); strings.Contains(prompt, promptImageReply) {
		t.Fatalf("text-only turn should not carry the image rule: %q", prompt)
	}

	// 引用里的图片同样要触发：用户回一张图时也不该收到图解。
	quoted := MessageEvent{Kind: EventKindPrivate, UserID: "1", Quoted: &QuotedMessage{Segments: []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.com/b.png"}}}}}
	if prompt := runtime.systemPromptWithRelationshipAndAgentTools(quoted, nil, false, relationship, true, nil); !strings.Contains(prompt, promptImageReply) {
		t.Fatalf("quoted-image turn is missing the natural-reply rule: %q", prompt)
	}
}

// 主动接话那一轮不能再说「只有被提到才回复」：同一段提示词后面就写着「本次回复
// 是主动插话」，两句话正面打架，线上抓到的表现是模型一边接话一边解释自己不该说话。
func TestGroupScopeFollowsWhoStartedTheTurn(t *testing.T) {
	base := BotConfig{}.WithDefaults()
	runtime := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	relationship := RelationshipPolicyFor(UserMemoryProfile{}, base.OwnerID, "1")
	prompt := func(event MessageEvent) string {
		return runtime.systemPromptWithRelationshipAndAgentTools(event, nil, false, relationship, true, nil)
	}

	triggered := prompt(MessageEvent{Kind: EventKindGroup, GroupID: "g", UserID: "1", RawMessage: "Diana 在吗"})
	if !strings.Contains(triggered, promptGroupScope) || strings.Contains(triggered, promptGroupScopeProactive) {
		t.Fatalf("被点名那轮的场景说明不对：%q", triggered)
	}

	for name, event := range map[string]MessageEvent{
		"chatIn":    {Kind: EventKindGroup, GroupID: "g", UserID: "1", chatInReply: true},
		"proactive": {Kind: EventKindGroup, GroupID: "g", UserID: "1", proactiveReply: true},
		"both":      {Kind: EventKindGroup, GroupID: "g", UserID: "1", proactiveReply: true, chatInReply: true},
	} {
		got := prompt(event)
		if !strings.Contains(got, promptGroupScopeProactive) || strings.Contains(got, promptGroupScope) {
			t.Fatalf("%s 那轮仍在说「只有被提到才回复」：%q", name, got)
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

// 称呼不分群聊私聊：机器人配置上的「名称」字段从不进提示词，人设也不一定写了名字，
// 触发别名要是再只在群聊注入，私聊里它就完全不知道自己叫什么。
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
			t.Fatalf("%s缺少称呼段：%q", tc.label, prompt)
		}
		for _, alias := range []string{`"嘉然"`, `"然然"`} {
			if !strings.Contains(prompt, alias) {
				t.Fatalf("%s没有列出别名 %s", tc.label, alias)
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
	// 触发词列表为空时不注入这段，不要凭空编一个称呼出来。
	// （WithDefaults 会补上默认触发词，所以这里直接验拼装函数。）
	if quotedPromptItems(nil) != "" {
		t.Fatal("空触发词列表不该拼出别名")
	}
}

// QQ 官方的商城表情只给名字：这一轮要教模型按名字当语气接，不去解释看不到画面。
// 带图的表情包、其他平台的同样文字都不注入。
func TestSystemPromptTeachesNameOnlyFaceReply(t *testing.T) {
	base := BotConfig{}.WithDefaults()
	runtime := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	relationship := RelationshipPolicyFor(UserMemoryProfile{}, base.OwnerID, "1")
	faceText := []MessageSegment{{Type: "text", Data: map[string]string{"text": "[表情:[m4]]"}}}

	nameOnly := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "1", RawMessage: "[表情:[m4]]", Segments: faceText}
	if prompt := runtime.systemPromptWithRelationshipAndAgentTools(nameOnly, nil, false, relationship, true, nil); !strings.Contains(prompt, promptFaceNameOnly) {
		t.Fatalf("name-only face turn is missing the face rule: %q", prompt)
	}

	withImage := nameOnly
	withImage.Segments = append(append([]MessageSegment(nil), faceText...), MessageSegment{Type: "image", Data: map[string]string{"url": "https://example.com/a.png"}})
	if prompt := runtime.systemPromptWithRelationshipAndAgentTools(withImage, nil, false, relationship, true, nil); strings.Contains(prompt, promptFaceNameOnly) {
		t.Fatalf("sticker with image should use the image rule only: %q", prompt)
	}

	otherPlatform := nameOnly
	otherPlatform.Platform = ""
	if prompt := runtime.systemPromptWithRelationshipAndAgentTools(otherPlatform, nil, false, relationship, true, nil); strings.Contains(prompt, promptFaceNameOnly) {
		t.Fatalf("non-QQ-official turn should not carry the face rule: %q", prompt)
	}
}

// 私聊必须明确声明当前是私聊、在当前消息头与 addressing 里标清会话类型，
// 并且不把群聊专用话术（本群上文、群友、群身份、群里别的机器人、在跟别人聊）混进私聊。
func TestPrivateChatScopeIsExplicitAndAvoidsGroupMisleadingPhrasing(t *testing.T) {
	exprOn := true
	cfg := BotConfig{
		ID:                        "bot-a",
		BotAccount:                "10001",
		OwnerID:                   "99999",
		ExpressionLearningEnabled: &exprOn,
		GroupTriggers:             []string{"嘉然", "Diana"},
	}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	// 模拟已有整体风格笔记：私聊会兜底注入它，风格过滤应改用无「群友/群里」的中性文案。
	runtime.SetGroupStyleStore(&memoryGroupStyleStore{styles: map[string]GroupStyle{
		groupStyleScopeKey("bot-a", GlobalStyleGroupID): {ProfileID: "bot-a", GroupID: GlobalStyleGroupID, Text: "短句为主"},
	}})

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
	rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(privateEvent), UserMemoryProfile{Favorability: 0}, privateEvent.UserID)
	head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(privateEvent, nil, false, rel, true, nil)

	if !strings.Contains(head, promptPrivateScope) {
		t.Fatalf("私聊稳定头部缺少私聊场景说明：%q", head)
	}
	if strings.Contains(tail, promptPrivateScope) {
		t.Fatalf("私聊场景说明不应落在尾部：%q", tail)
	}
	if !strings.Contains(tail, `"chat_type":"private"`) {
		t.Fatalf("私聊对话对象缺少 chat_type=private：%q", tail)
	}
	if !strings.Contains(tail, promptStyleFilterPrivate) {
		t.Fatalf("私聊带整体风格时应使用私聊版风格过滤：%q", tail)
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
	earlier.RawMessage = "查询好感度"
	earlier.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "查询好感度"}}}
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
	if strings.Contains(groupHead, promptPrivateScope) || !strings.Contains(groupTail, promptGroupScope) {
		t.Fatalf("群聊场景说明不对：head_has_private=%v tail=%q", strings.Contains(groupHead, promptPrivateScope), groupTail)
	}
	if !strings.Contains(groupTail, `"chat_type":"group"`) {
		t.Fatalf("群聊对话对象缺少 chat_type=group：%q", groupTail)
	}
	if !strings.Contains(groupTail, promptStyleFilter) {
		t.Fatalf("群聊带风格时应保留群聊版风格过滤：%q", groupTail)
	}
	groupCurrent := currentPromptText(groupEvent, groupEvent.RawMessage)
	if !strings.Contains(groupCurrent, "【当前需要回复的消息】【群聊】") {
		t.Fatalf("群聊当前消息缺少【群聊】标记：%q", groupCurrent)
	}
}

// 管理员在 PromptOverrides 里自定义覆盖时，私聊仍应优先使用自定义覆盖值。
func TestPrivatePromptOverridesTakePrecedence(t *testing.T) {
	exprOn := true
	cfg := BotConfig{
		ID:                        "bot-a",
		ExpressionLearningEnabled: &exprOn,
		PromptOverrides: PromptOverrides{
			promptPrivateScopeSpec.Key:      "自定义私聊场景",
			promptStyleFilterSpec.Key:       "自定义过滤规则",
			promptSilentFinishSpec.Key:      "自定义静默规则",
			promptHistoryFormatSpec.Key:     "自定义历史格式",
			promptIdentityAuthoritySpec.Key: "自定义身份规则",
			promptSpeakerNotOwnerSpec.Key:   "自定义非主人身份",
		},
	}.WithDefaults()
	runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetGroupStyleStore(&memoryGroupStyleStore{styles: map[string]GroupStyle{
		groupStyleScopeKey("bot-a", GlobalStyleGroupID): {ProfileID: "bot-a", GroupID: GlobalStyleGroupID, Text: "短句"},
	}})
	event := MessageEvent{Kind: EventKindPrivate, ProfileID: "bot-a", UserID: "u1", RawMessage: "你好"}
	rel := RelationshipPolicyForConfig(runtime.effectiveConfigForEvent(event), UserMemoryProfile{}, event.UserID)
	head, tail := runtime.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, rel, true, nil)
	for _, want := range []string{"自定义私聊场景", "自定义静默规则", "自定义历史格式", "自定义身份规则"} {
		if !strings.Contains(head, want) {
			t.Fatalf("私聊头部未生效覆盖 %q：%q", want, head)
		}
	}
	for _, want := range []string{"自定义过滤规则", "自定义非主人身份"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("私聊尾部未生效覆盖 %q：%q", want, tail)
		}
	}
}
