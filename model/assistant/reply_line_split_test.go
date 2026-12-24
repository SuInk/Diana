package assistant

import (
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestLineSplitSendsEachLineButKeepsListsWhole(t *testing.T) {
	cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	reply := strings.Join([]string{
		"在呢",
		"这事分三步：",
		"1. 检查连接",
		"2. 查看日志",
		"   日志在 data/logs 下",
		"3. 重启服务",
		"弄完跟我说一声",
	}, notificationLineMarker)
	got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindGroup})
	want := []string{
		"在呢",
		"这事分三步：\n1. 检查连接\n2. 查看日志\n   日志在 data/logs 下\n3. 重启服务",
		"弄完跟我说一声",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("line split = %q, want %q", got, want)
	}
}

// 12-15 手柄推荐：编号产品下面用「Pros：」「Cons：」带子项。这些短标签是列表里的
// 小标题，整份清单一条发；以前每个标签都另起一条，再被条数上限两两硬并，切到各款中间。
// 12-15 一份 Issue 草稿按「标题：…⏎正文：⏎正文第一段…」写，「正文：」单独发成了一条。
func TestLineSplitAttachesBareLabelToFollowingText(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	body := []string{
		"对接话决策链路做审阅时，发现两处守卫缺失：",
		"1. 禁言模式下攒批路径会完整生成回复",
		"位置：proactive_route_debounce.go",
		"建议：提前返回",
		"2. 闭嘴窗口对随机复读不生效",
		"位置：random_repeat.go",
		"建议：跳过",
	}
	lines := append([]string{"草稿写好了，先给你们看看完整内容：", "标题：接话决策两处遗漏", "正文："}, body...)
	lines = append(lines, "觉得没问题的话，有权限的小伙伴同意一下我就正式提上去")
	got := splitEventChatReply(strings.Join(lines, "\n"), cfg, MessageEvent{Kind: EventKindGroup})
	for _, part := range got {
		if strings.TrimSpace(part) == "正文：" {
			t.Fatalf("bare label sent alone: %q", got)
		}
	}
	if !strings.Contains(strings.Join(got, "|"), "正文：\n"+body[0]) {
		t.Fatalf("bare label should lead the text after it: %q", got)
	}
	// 冒号收尾的整句不是空标签，后面跟普通的话照旧可以分开发。
	if isBareReplyLabel("它重而且底子不合适，换一个吧：") {
		t.Fatal("a sentence ending with a colon is not a bare label")
	}
}

func TestLineSplitKeepsSubLabelsInsideList(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	list := []string{
		"按这个预算给你挑三款：",
		"1. 风行者2（约229元）",
		"Pros：",
		"1. TMR摇杆不易漂移",
		"2. 1000Hz回报率",
		"Cons：",
		"1. 没有扳机震动",
		"2. 猎户座2代（约269元）",
		"Pros：",
		"1. 246g比较轻巧",
		"Cons：",
		"1. 握把偏紧凑",
		"3. Xbox无线控制器（约398元）",
		"优点：",
		"1. 原生扳机震动",
		"缺点：",
		"1. 价格高",
	}
	reply := strings.Join(append([]string{"PC玩地平线主要看两点"}, list...), notificationLineMarker)
	got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindPrivate})
	want := []string{"PC玩地平线主要看两点", strings.Join(list, "\n")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("line split = %q, want %q", got, want)
	}
	// 冒号收尾的是一句话、或后面不跟子项时，照旧是列表结束。
	if isBareReplyLabel("另外，你要是预算再高点：") {
		t.Fatal("a sentence ending with a colon is not a list sub-label")
	}
	got = splitEventChatReply(strings.Join([]string{"1. 检查连接", "2. 重启服务", "弄完说一声："}, notificationLineMarker), cfg, MessageEvent{Kind: EventKindPrivate})
	if len(got) != 2 {
		t.Fatalf("trailing label without sub-items should still end the list: %q", got)
	}
}

func TestLineSplitKeepsCodeFenceWithItsLeadIn(t *testing.T) {
	cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	reply := strings.Join([]string{"改成这样：", "```go", "a := 1", "", "b := 2", "```", "再跑一次"}, notificationLineMarker)
	got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindPrivate})
	if len(got) != 2 || got[0] != "改成这样：\n```go\na := 1\n\nb := 2\n```" || got[1] != "再跑一次" {
		t.Fatalf("code fence was split: %q", got)
	}
}

func TestLineSplitOffKeepsLinesInOneMessage(t *testing.T) {
	// 用「一句 + 链接」：换行分条会把链接单独拆出去，按块切则让它跟着上一句。
	reply := "说明一句" + notificationLineMarker + "https://example.com/a"
	for _, cfg := range []BotConfig{
		BotConfig{ReplyLineSplitEnabled: boolPointer(false)}.WithDefaults(),
		// 关掉多条发送时换行分条不生效。
		BotConfig{ReplyLineSplitEnabled: boolPointer(true), NaturalReplySplitEnabled: boolPointer(false)}.WithDefaults(),
	} {
		got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindGroup})
		if len(got) != 1 || got[0] != "说明一句\nhttps://example.com/a" {
			t.Fatalf("lines were split without the toggle: %q", got)
		}
	}
	// 本轮要求一条发送优先。
	cfg := BotConfig{}.WithDefaults()
	got := splitEventChatReply(replySingleMarker+reply, cfg, MessageEvent{Kind: EventKindGroup})
	if len(got) != 1 {
		t.Fatalf("single-message request was split by lines: %q", got)
	}
}

// 默认开启换行分条，闲聊插话和被点名一样按换行拆（生产 2026-12-06：插话里两句话换行
// 却挤在一个气泡里）。
func TestLineSplitDefaultAppliesToInterjections(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	reply := "Codex 干这个还挺合适的" + notificationLineMarker + "是测 r86s 那台吧"
	for _, event := range []MessageEvent{
		{Kind: EventKindGroup},
		{Kind: EventKindGroup, proactiveReply: true, chatInReply: true},
		{Kind: EventKindPrivate},
	} {
		got := splitEventChatReply(reply, cfg, event)
		if len(got) != 2 || got[0] != "Codex 干这个还挺合适的" || got[1] != "是测 r86s 那台吧" {
			t.Fatalf("chatIn=%v: line split = %q", event.chatInReply, got)
		}
	}
}

// 按换行拆出来超过「最多拆几条」（reply_max_bubbles，留空为 5）条（连同显式分条一起算）
// 时，相邻的行合并进同一条，凑回上限那么多条。
func TestLineSplitMergesDownToMaxBubbles(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup}
	five := strings.Join([]string{"一", "二", "三", "四", "五"}, notificationLineMarker)
	if got := splitEventChatReply(five, cfg, event); len(got) != 5 {
		t.Fatalf("five lines should split into five bubbles by default: %q", got)
	}
	six := strings.Join([]string{"一", "二", "三", "四", "五", "六"}, notificationLineMarker)
	if got := splitEventChatReply(six, cfg, event); strings.Join(got, "|") != "一\n二|三|四|五|六" {
		t.Fatalf("six lines should merge into five bubbles by default: %q", got)
	}
	// 上限 3 时两条显式分条各两行，按换行拆是 4 条：合并一对凑成 3 条，不跨显式分条合并。
	cfg.ReplyMaxBubbles = 3
	marked := "一" + notificationLineMarker + "二" + notificationSplitMarker + "三" + notificationLineMarker + "四"
	if got := splitEventChatReply(marked, cfg, event); strings.Join(got, "|") != "一\n二|三|四" {
		t.Fatalf("explicit split with too many lines = %q", got)
	}
	// 显式分条本身就超过上限时没得合，照显式分条发。
	cfg.ReplyMaxBubbles = 2
	explicit := strings.Join([]string{"一", "二", "三", "四"}, notificationSplitMarker)
	if got := splitEventChatReply(explicit, cfg, event); len(got) != 4 {
		t.Fatalf("explicit splits beyond the max should stay as written: %q", got)
	}
}

// 合并时先挑两条都是单行普通话、合起来最短的一对；列表这类多行整块尽量不沾，
// 实在要合也整块并进去，不从中间拆。
func TestLineSplitMergePrefersShortProseAndKeepsBlocksWhole(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyMaxBubbles: 3}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup}
	reply := "这是挺长的第一句话呀\n这是挺长的第二句话呀\n清单：\n- 甲\n- 乙\n好"
	got := splitEventChatReply(reply, cfg, event)
	want := []string{"这是挺长的第一句话呀\n这是挺长的第二句话呀", "清单：\n- 甲\n- 乙", "好"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("merge should pick the prose pair = %q, want %q", got, want)
	}
	cfg.ReplyMaxBubbles = 2
	got = splitEventChatReply("先说结论\n步骤如下：\n1. 检查连接\n2. 重启服务\n有问题再说", cfg, event)
	want = []string{"先说结论\n步骤如下：\n1. 检查连接\n2. 重启服务", "有问题再说"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("merge around a list = %q, want %q", got, want)
	}
}

// 生产 2026-12-08：配置「最多拆几条」为 10，模型写了四行普通话、或「引导语 + 空行 + 三行」，
// 却撞上写死的 3 条整条没拆。上限改读配置后都按行拆开。
func TestLineSplitHonorsConfiguredMaxBubbles(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyMaxBubbles: 10}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup}
	four := "第一句说结论\n第二句补个理由\n第三句再举个例子\n第四句收个尾"
	if got := splitEventChatReply(four, cfg, event); len(got) != 4 || got[3] != "第四句收个尾" {
		t.Fatalf("four prose lines under max 10 = %q", got)
	}
	// 主聊天先把空行分段变成显式分条，再按换行拆：1 + 3 = 4 条。
	paragraphs := chatGatewayNormalizeReply("查好了，大概是这样：\n\n甲在研究怎么付费\n乙那边两个工具抢账号\n顺带丙吐槽了一句")
	got := splitEventChatReply(paragraphs, cfg, event)
	want := []string{"查好了，大概是这样：", "甲在研究怎么付费", "乙那边两个工具抢账号", "顺带丙吐槽了一句"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lead-in + blank line + three lines = %q, want %q", got, want)
	}
	// 配置的上限同样会压低：上限 2 时四行两两合并成两条。
	cfg.ReplyMaxBubbles = 2
	if got := splitEventChatReply(four, cfg, event); strings.Join(got, "|") != "第一句说结论\n第二句补个理由|第三句再举个例子\n第四句收个尾" {
		t.Fatalf("four prose lines under max 2 = %q", got)
	}
}

// 群里单独设的「最多拆几条」优先于机器人设置。
func TestLineSplitMaxBubblesGroupOverride(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyMaxBubbles: 10}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"100": {GroupID: "100", Enabled: true, ReplyMaxBubbles: 2},
	}})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "100"}
	effective := r.effectiveConfigForEvent(event)
	if got := splitEventChatReply("一\n二\n三", effective, event); strings.Join(got, "|") != "一\n二|三" {
		t.Fatalf("group max 2 should merge three lines into two: %q", got)
	}
	other := MessageEvent{Kind: EventKindGroup, GroupID: "200"}
	if got := splitEventChatReply("一\n二\n三", r.effectiveConfigForEvent(other), other); len(got) != 3 {
		t.Fatalf("bot max 10 should split three lines: %q", got)
	}
}

// 上限放宽后，列表、表格和连续的「短标签：内容」行照旧整块一条，只有普通的话按行拆。
func TestLineSplitKeepsBlocksWholeUnderConfiguredMax(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyMaxBubbles: 10}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup}
	reply := strings.Join([]string{
		"先说结论",
		"步骤如下：",
		"1. 检查连接",
		"2. 重启服务",
		"| 项目 | 数字 |",
		"|---|---|",
		"| 甲 | 1 |",
		"甲方案：便宜但慢",
		"乙方案：贵但快",
		"有问题再说",
	}, "\n")
	got := splitEventChatReply(reply, cfg, event)
	want := []string{
		"先说结论",
		"步骤如下：\n1. 检查连接\n2. 重启服务\n| 项目 | 数字 |\n|---|---|\n| 甲 | 1 |\n甲方案：便宜但慢\n乙方案：贵但快",
		"有问题再说",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("blocks under configured max = %q, want %q", got, want)
	}
}

// 提示词里告诉模型的条数和发送层实际用的上限一致。
func TestLineSplitPromptStatesConfiguredMaxBubbles(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11, ReplyMaxBubbles: 7}.WithDefaults()
	if prompt := replyLineSplitPrompt(chatSplitLimitsFrom(cfg)); !strings.Contains(prompt, "超过 7 条时，相邻的几行会合并进同一条，一共发 7 条") {
		t.Fatalf("line split prompt does not state max 7: %q", prompt)
	}
	if prompt := replyLineSplitPrompt(chatSplitLimitsFrom(BotConfig{Platform: PlatformOneBotV11})); !strings.Contains(prompt, "超过 5 条时，相邻的几行会合并进同一条，一共发 5 条") {
		t.Fatalf("line split prompt does not state default 5: %q", prompt)
	}
}

func TestLineSplitGroupOverride(t *testing.T) {
	cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"100": {GroupID: "100", Enabled: true, ReplyLineSplitEnabled: boolPointer(false)},
	}})
	effective := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "100"})
	if boolValue(effective.ReplyLineSplitEnabled, false) {
		t.Fatal("group override did not disable line split")
	}
}

func TestLineSplitPromptMatchesDelivery(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(enabled)}.WithDefaults()
		r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		for _, event := range []MessageEvent{
			{Kind: EventKindPrivate},
			{Kind: EventKindGroup, proactiveReply: true, chatInReply: true},
		} {
			want := enabled
			mainPrompt := r.systemPromptWithMode(event, nil, event.proactiveReply)
			persona := r.withUserFacingPersona(event, []llm.Message{{Role: llm.RoleUser, Content: "test"}})
			for _, prompt := range []string{mainPrompt, persona[0].Content} {
				if strings.Contains(prompt, "当前开启换行分条") != want {
					t.Fatalf("enabled=%v casual=%v prompt disagrees with delivery", enabled, event.chatInReply)
				}
			}
		}
	}
}

// 「换行分条」默认开，插话也一样；关掉或单条发送时不输出对应提示词。
func TestReplyLineSplitPromptMatchesDelivery(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	offCfg := BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(false)}.WithDefaults()
	for name, tc := range map[string]struct {
		limits chatSplitLimits
		want   bool
	}{
		"default":        {chatSplitLimitsForEvent(cfg, MessageEvent{Kind: EventKindGroup}), true},
		"line split off": {chatSplitLimitsForEvent(offCfg, MessageEvent{Kind: EventKindGroup}), false},
		"chat in":        {chatSplitLimitsForEvent(cfg, MessageEvent{Kind: EventKindGroup, chatInReply: true}), true},
		"single message": {chatSplitLimitsFrom(BotConfig{NaturalReplySplitEnabled: boolPointer(false), ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()), false},
	} {
		got := replyLineSplitPrompt(tc.limits) != ""
		if got != tc.want {
			t.Fatalf("%s: has line split prompt = %v, want %v", name, got, tc.want)
		}
		if newlineSplitsProse(tc.limits) != tc.want {
			t.Fatalf("%s: newlineSplitsProse = %v, want %v", name, newlineSplitsProse(tc.limits), tc.want)
		}
	}
}

func TestTelegramLineSplitPreservesSectionSpacingAndIndentedContinuations(t *testing.T) {
	cfg := BotConfig{Platform: PlatformTelegram, ReplyLineSplitEnabled: boolPointer(true), MaxReplyChars: 8000}.WithDefaults()
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001"}
	raw := strings.Join([]string{
		"先说结论：**自己 DIY 最靠谱**，找代办只认持牌旅行社或大 OTA。",
		"",
		"### 渠道怎么选",
		"",
		"- **老牌旅行社**：资质透明、签正规合同。",
		"  背景复杂选含材料审核的档位更稳。",
		"",
		"- **大 OTA 平台**：线上流程省事，适合背景简单的情况。",
		"",
		"### 常见避坑",
		"",
		"- **自己终审**：提交前逐项核对。",
	}, "\n")
	prepared, err := (&Runtime{}).prepareGeneratedReply(t.Context(), cfg, raw, event)
	if err != nil {
		t.Fatalf("prepareGeneratedReply() error = %v", err)
	}
	got := splitEventChatReply(prepared, cfg, event)
	want := []string{
		"先说结论：**自己 DIY 最靠谱**，找代办只认持牌旅行社或大 OTA",
		"### 渠道怎么选\n\n- **老牌旅行社**：资质透明、签正规合同\n  背景复杂选含材料审核的档位更稳\n\n- **大 OTA 平台**：线上流程省事，适合背景简单的情况",
		"### 常见避坑\n\n- **自己终审**：提交前逐项核对",
	}
	if len(got) != len(want) || strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestLineSplitNeverEmitsOrphanHeadingBeforeLeadInAndList(t *testing.T) {
	raw := strings.Join([]string{
		"### 接口与扩展",
		"两者的官方文档列出了：",
		"",
		"- HDMI、千兆网口",
		"- 40-pin GPIO",
	}, "\n")
	got := splitReplyLinesKeepingListsWithBlankLines(raw, true)
	want := []string{
		"### 接口与扩展\n两者的官方文档列出了：\n\n- HDMI、千兆网口\n- 40-pin GPIO",
	}
	if len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestQQOfficialLineSplitKeepsMarkdownDocumentUnifiedButSplitsCasualChat(t *testing.T) {
	cfg := BotConfig{Platform: PlatformQQOfficial, ReplyLineSplitEnabled: boolPointer(true), MaxReplyChars: 8000}.WithDefaults()
	event := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "U1"}

	report := strings.Join([]string{
		"收紧后这样比：",
		"### 核心规格",
		"",
		"| 项目 | VIM3 | VIM3L |",
		"|---|---|---|",
		"| SoC | Amlogic A311D | Amlogic S905D3 |",
		"### 接口与扩展",
		"两者的官方文档列出了：",
		"",
		"- HDMI、千兆网口",
		"- 40-pin GPIO",
		"M.2 与 USB 3.0 是可切换的 combo interface",
		"### 怎么选",
		"",
		"- **AI/机器人：选 VIM3**",
		"- **HTPC/影音：选 VIM3L**",
	}, "\n")
	prepared, err := (&Runtime{}).prepareGeneratedReply(t.Context(), cfg, report, event)
	if err != nil {
		t.Fatalf("prepareGeneratedReply() error = %v", err)
	}
	got := splitEventChatReply(prepared, cfg, event)
	if len(got) != 1 {
		t.Fatalf("QQ 官方结构化 Markdown 文档被拆成了 %d 条：%#v", len(got), got)
	}
	if !strings.Contains(got[0], "### 接口与扩展") || !strings.Contains(got[0], "### 怎么选") {
		t.Fatalf("文档内容缺失：%q", got[0])
	}

	// 普通两句闲聊依然按换行拆成两条。
	casual, err := (&Runtime{}).prepareGeneratedReply(t.Context(), cfg, "今天见到你很开心～\n希望你今天也有好心情", event)
	if err != nil {
		t.Fatalf("prepareGeneratedReply() casual error = %v", err)
	}
	casualParts := splitEventChatReply(casual, cfg, event)
	if len(casualParts) != 2 {
		t.Fatalf("QQ 官方普通闲聊换行分条 = %#v, want 2 parts", casualParts)
	}

	// 模型显式分条时依然尊重 <diana-message/>。
	explicit := "先给结论" + notificationSplitMarker + "### 详细对比\n\n- **VIM3**：6 核"
	explicitParts := splitEventChatReply(explicit, cfg, event)
	if len(explicitParts) != 2 {
		t.Fatalf("显式分条被吞了：%#v", explicitParts)
	}
}

// 生产 2026-12-09 Telegram：编号步骤中间插了代码块和一句说明，按行拆成八段后被
// 「挑最短的相邻两条」并成五条——步骤 1 和开场白挤一条、说明和步骤 2、3 挤一条
// （2 紧贴在说明下面，渲染成正文里的一行字），最后两段不相干的话又并在一起。
// 接着编号的步骤把中间的代码和说明收回来，整组步骤一条发。
func TestTelegramLineSplitKeepsInterruptedNumberedStepsTogether(t *testing.T) {
	cfg := BotConfig{Platform: PlatformTelegram, ReplyLineSplitEnabled: boolPointer(true), MaxReplyChars: 8000}.WithDefaults()
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001"}
	raw := strings.Join([]string{
		"这个其实不用伪装设备，Google 给自定义 ROM 留了官方通道：把 GSF ID 注册进白名单就行",
		"",
		"1. 先拿 ID（模拟器里装了 gapps 的前提下）：",
		"",
		"```bash",
		"adb shell \"sqlite3 gservices.db\"",
		"```",
		"",
		"需要 root，拿不到的话装个 Device ID 类的 app 也能读到 GSF 那一项",
		"",
		"2. 打开 google.com/android/uncertified/ ，把这串十六进制 ID 填进去提交",
		"",
		"3. 等几分钟到几小时生效，重启模拟器再开 Play Store，认证警告就消了",
		"",
		"原理上认证认的是这个 ID 的注册记录，跟你 QEMU 里是什么机型关系不大",
		"",
		"要是不想碰 Google 账号风控，另一条路是直接不装 GApps 改用 MicroG",
		"",
		"对了你这台是 arm64 的 LineageOS 吧，gapps 包记得选 arm64 对应的版本",
	}, "\n")
	prepared, err := (&Runtime{}).prepareGeneratedReply(t.Context(), cfg, raw, event)
	if err != nil {
		t.Fatalf("prepareGeneratedReply() error = %v", err)
	}
	got := splitEventChatReply(prepared, cfg, event)
	want := []string{
		"这个其实不用伪装设备，Google 给自定义 ROM 留了官方通道：把 GSF ID 注册进白名单就行",
		"1. 先拿 ID（模拟器里装了 gapps 的前提下）：\n\n```bash\nadb shell \"sqlite3 gservices.db\"\n```\n\n需要 root，拿不到的话装个 Device ID 类的 app 也能读到 GSF 那一项\n\n2. 打开 google.com/android/uncertified/ ，把这串十六进制 ID 填进去提交\n\n3. 等几分钟到几小时生效，重启模拟器再开 Play Store，认证警告就消了",
		"原理上认证认的是这个 ID 的注册记录，跟你 QEMU 里是什么机型关系不大",
		"要是不想碰 Google 账号风控，另一条路是直接不装 GApps 改用 MicroG",
		"对了你这台是 arm64 的 LineageOS 吧，gapps 包记得选 arm64 对应的版本",
	}
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

// 列表项以冒号收尾时，下面的代码块是这一项的内容，不单独成条。
func TestLineSplitKeepsCodeFenceWithListItemLeadIn(t *testing.T) {
	got := splitReplyLinesKeepingLists("1. 先拿 ID：\n```bash\nadb shell id\n```\n弄完说一声")
	want := []string{"1. 先拿 ID：\n```bash\nadb shell id\n```", "弄完说一声"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 不接着编号的（新起一个 1.，或隔了小节标题）不往回收。
func TestLineSplitDoesNotReclaimAcrossRestartedNumbering(t *testing.T) {
	got := splitReplyLinesKeepingLists("1. 甲\n中间一句\n1. 乙")
	if len(got) != 3 {
		t.Fatalf("restarted numbering should stay apart: %q", got)
	}
	got = splitReplyLinesKeepingLists("### 一\n1. 甲\n### 二\n2. 乙")
	if len(got) != 2 {
		t.Fatalf("numbering across sections should stay apart: %q", got)
	}
}

// 富文本平台上合并时，并进来的是列表就隔一个空行，Markdown 才认得出列表。
func TestLineSplitMergeSeparatesProseFromListOnRichText(t *testing.T) {
	split := [][]string{{"一句说明", "- 甲\n- 乙", "这是一句比较长的收尾话"}}
	got := mergeLineSplitPieces(split, 2, true)
	if got[0][0] != "一句说明\n\n- 甲\n- 乙" {
		t.Fatalf("rich text merge = %q", got[0])
	}
	split = [][]string{{"一句说明", "- 甲\n- 乙", "这是一句比较长的收尾话"}}
	if got := mergeLineSplitPieces(split, 2, false); got[0][0] != "一句说明\n- 甲\n- 乙" {
		t.Fatalf("plain text merge = %q", got[0])
	}
}

// 12-10 Telegram 上一条回复写成「开场白⏎⏎关键内容：⏎⏎1. **标题**⏎正文⏎⏎2. …」，
// 空行分段变成显式分条，「关键内容：」自成一条，每个编号小节又各占一条。真人会发成
// 结论 / 引导语连同整份清单 / 评论 三块。
func TestTelegramBlankLineLeadInStaysWithList(t *testing.T) {
	cfg := BotConfig{Platform: PlatformTelegram, ReplyLineSplitEnabled: boolPointer(true), ReplyMaxBubbles: 5, MaxReplyChars: 3500}.WithDefaults()
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001"}
	raw := strings.Join([]string{
		"读完了，核心结论：**GLM-5.3 已经能端到端自动挖洞**",
		"",
		"关键内容：",
		"",
		"1. **能力确实跨过了门槛**",
		"ExploitBench 上端到端成功 50/410，和前沿闭源模型相当",
		"",
		"2. **实测案例挺吓人**",
		"有研究员用它一天之内找到好几个 0day",
		"",
		"3. **护栏形同虚设**",
		"消融后拒答率从 90% 打到 2%",
		"",
		"不过读的时候要留个心眼",
	}, "\n")
	got := splitEventChatReply(chatGatewayNormalizeReply(raw), cfg, event)
	want := []string{
		"读完了，核心结论：**GLM-5.3已经能端到端自动挖洞**",
		"关键内容：\n\n1. **能力确实跨过了门槛**\nExploitBench上端到端成功50/410，和前沿闭源模型相当\n\n2. **实测案例挺吓人**\n有研究员用它一天之内找到好几个0day\n\n3. **护栏形同虚设**\n消融后拒答率从90% 打到2%",
		"不过读的时候要留个心眼",
	}
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestLineSplitJoinsDanglingReplyParts(t *testing.T) {
	cases := []struct {
		name  string
		parts []string
		want  []string
	}{
		{
			name:  "colon sentence keeps the list the model split off",
			parts: []string{"但雨夹雪说得对，它重而且底子不合适：", "1. x86 优先\n2. 内核差得远\n3. 做不到秒克隆", "<quote id='m_1'/>不过两条路得先选一条"},
			want:  []string{"但雨夹雪说得对，它重而且底子不合适：\n1. x86 优先\n2. 内核差得远\n3. 做不到秒克隆", "<quote id='m_1'/>不过两条路得先选一条"},
		},
		{
			name:  "colon sentence followed by prose stays apart",
			parts: []string{"但它重而且底子不合适：", "我还是推荐容器方案"},
			want:  []string{"但它重而且底子不合适：", "我还是推荐容器方案"},
		},
		{
			name:  "section heading joins whatever follows",
			parts: []string{"**结论**", "能用"},
			want:  []string{"**结论**\n能用"},
		},
		{
			name:  "whole numbered list joins, not only the first item",
			parts: []string{"关键内容：", "1. **甲**\n正文一", "2. **乙**\n正文二", "3. **丙**", "不过要留个心眼"},
			want:  []string{"关键内容：\n1. **甲**\n正文一\n2. **乙**\n正文二\n3. **丙**", "不过要留个心眼"},
		},
		{
			name:  "bullet list split by blank lines joins",
			parts: []string{"要带的：", "- 护照", "- 充电器"},
			want:  []string{"要带的：\n- 护照\n- 充电器"},
		},
		{
			name:  "restarted or skipped numbering stays apart",
			parts: []string{"1. 先这样", "1. 换个思路", "3. 跳号了"},
			want:  []string{"1. 先这样", "1. 换个思路", "3. 跳号了"},
		},
		{
			name:  "quoted reply never joins the lead-in",
			parts: []string{"**结论**", "<quote id='m_2'/>- 你说的对"},
			want:  []string{"**结论**", "<quote id='m_2'/>- 你说的对"},
		},
	}
	for _, tc := range cases {
		got := joinDanglingReplyParts(tc.parts, false)
		if strings.Join(got, "\n---\n") != strings.Join(tc.want, "\n---\n") {
			t.Fatalf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

// 12-10 Telegram：模型在「它重而且底子不合适：」后面写了分条标记，1～3 点被拆到下一条。
func TestTelegramExplicitSplitAfterColonKeepsList(t *testing.T) {
	cfg := BotConfig{Platform: PlatformTelegram, ReplyLineSplitEnabled: boolPointer(true), ReplyMaxBubbles: 5, MaxReplyChars: 3500}.WithDefaults()
	event := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001"}
	raw := "能改，emulator 源码是开放的\n但雨夹雪说得对，它重而且底子不合适：" + notificationSplitMarker +
		"1. x86 优先的设计\n2. 内核和真机差得远\n3. 做不到秒克隆十台\n\nLinux 上拿容器方案当底子改，省太多"
	got := splitEventChatReply(raw, cfg, event)
	want := []string{
		"能改，emulator 源码是开放的",
		"但雨夹雪说得对，它重而且底子不合适：\n\n1. x86 优先的设计\n2. 内核和真机差得远\n3. 做不到秒克隆十台",
		"Linux 上拿容器方案当底子改，省太多",
	}
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestOneBotNumberedHeadingKeepsLastBodyAfterMarkdownRemoval(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	ev := MessageEvent{Platform: cfg.Platform, Kind: EventKindGroup}
	raw := "**1. 甲**\n第一项解释\n\n**2. 乙**\n第二项解释\n\n**3. 丙**\n第三项解释\n\n**4. AI 洗白（AI Washing）**\n企业夸大人工智能的作用。这是一段解释。\n\n最后再聊两句"
	body, err := (&Runtime{}).prepareGeneratedReply(t.Context(), cfg, chatGatewayNormalizeReply(raw), ev)
	if err != nil {
		t.Fatal(err)
	}
	got := splitEventChatReply(body, cfg, ev)
	if len(got) != 2 || !strings.Contains(got[0], "4. AI洗白（AI Washing）\n企业夸大") || got[1] != "最后再聊两句" {
		t.Fatalf("numbered sections: %q", got)
	}
}

func TestLineSplitComparisonKeepsPriceGroups(t *testing.T) {
	lines := []string{"推荐如下：", "1. 入门", "甲款（约八十元）：轻便", "乙款：小巧", "2. 中档", "丙款 标准版（含底座 约两百元）：无线", "丁款：静音", "3. 高端", "戊款：背键", "4. 旗舰", "己款 Pro Max 无线版（五百元以上）：多平台", "庚款：体感", "按平台选就好"}
	parts := splitReplyLinesKeepingLists(strings.Join(lines, "\n"))
	if len(parts) != 5 || !strings.Contains(parts[3], "4. 旗舰\n己款") || !strings.HasSuffix(parts[3], "庚款：体感") || strings.Join(parts, "\n") != strings.Join(lines, "\n") {
		t.Fatalf("parts=%q", parts)
	}
	cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	got := splitEventChatReply(strings.Join(lines, notificationLineMarker), cfg, MessageEvent{Kind: EventKindGroup})
	for _, i := range []int{1, 4, 7, 9} {
		if !strings.Contains(strings.Join(got, "|"), lines[i]+"\n"+lines[i+1]) {
			t.Fatalf("group separated: %q", got)
		}
	}
}
