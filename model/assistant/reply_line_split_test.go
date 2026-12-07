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

// 按换行拆出来超过 3 条（连同显式分条一起算）时，把相邻的行合并成 3 条，每条保留换行。
func TestLineSplitMergesIntoThreeBubblesWhenMoreLines(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	event := MessageEvent{Kind: EventKindGroup}
	three := strings.Join([]string{"一", "二", "三"}, notificationLineMarker)
	if got := splitEventChatReply(three, cfg, event); len(got) != 3 {
		t.Fatalf("three lines should split into three bubbles: %q", got)
	}
	four := strings.Join([]string{"一", "二", "三", "四"}, notificationLineMarker)
	if got := splitEventChatReply(four, cfg, event); strings.Join(got, "|") != "一\n二|三|四" {
		t.Fatalf("four lines should merge into three bubbles: %q", got)
	}
	// 显式分条的边界保留：两条各两行，第二条更长，多出的一个名额给它。
	marked := "一" + notificationLineMarker + "二" + notificationSplitMarker + "三三三" + notificationLineMarker + "四四四"
	if got := splitEventChatReply(marked, cfg, event); strings.Join(got, "|") != "一\n二|三三三|四四四" {
		t.Fatalf("explicit split with too many lines = %q", got)
	}
	// 显式分条已经有 3 条，就只按显式标记分。
	explicitThree := "一" + notificationLineMarker + "二" + notificationSplitMarker + "三" + notificationSplitMarker + "四"
	if got := splitEventChatReply(explicitThree, cfg, event); strings.Join(got, "|") != "一\n二|三|四" {
		t.Fatalf("three explicit parts = %q", got)
	}
}

// 生产 2026-12-08 私聊：k3 写了五行长句，旧规则整条挤在一个气泡里。现在私聊和群聊、
// OneBot、QQ 官方和 Telegram 都按长度均衡合并成 3 条，不在行中间切。
func TestLineSplitBalancesLongLinesAcrossPlatforms(t *testing.T) {
	lines := []string{
		"给你捋一下岛娘的履历哈：",
		"哈工大计算机出身，ACM-ICPC 亚洲区金牌选手，后来休学去谷歌做工程师，还创过业",
		"回国后加入月之暗面，做高级研发工程师兼开发者关系负责人，Kimi 对外技术活动基本都是他在站台",
		"人又强又会整活，女装出镜是保留节目——上个月云桥大会直接 cos DeepSeek 鲸鱼娘上台讲 Kimi 的技术，一夜之间火出圈，网友全在刷裙子没人听技术（）",
		"11 月 27 号官宣从 Kimi 协商离职，传闻下一站 Anthropic",
	}
	reply := strings.Join(lines, notificationLineMarker)
	// 最长一条尽量短：开场和前两段履历一条（约 100 字），最长的那行单独一条，收尾一条。
	want := []string{
		lines[0] + "\n" + lines[1] + "\n" + lines[2],
		lines[3],
		lines[4],
	}
	for _, platform := range []string{PlatformOneBotV11, PlatformQQOfficial, PlatformTelegram} {
		cfg := BotConfig{Platform: platform}.WithDefaults()
		for _, event := range []MessageEvent{{Kind: EventKindPrivate}, {Kind: EventKindGroup}} {
			got := splitEventChatReply(reply, cfg, event)
			if strings.Join(got, "|") != strings.Join(stripBubblePeriods(want), "|") {
				t.Fatalf("%s %s: got %q, want %q", platform, event.Kind, got, want)
			}
		}
	}
}

func TestMergeLinesBalancedMinimizesLongestBubble(t *testing.T) {
	got := mergeLinesBalanced([]string{"aaaaaaaaaa", "b", "c", "d", "eeeeeeeeee"}, 3)
	if strings.Join(got, "|") != "aaaaaaaaaa|b\nc\nd|eeeeeeeeee" {
		t.Fatalf("merge = %q", got)
	}
}

// 书名号、括号或引号跨行时，两行之间不当分条的地方；只有一边的「:(」不影响后面的行。
func TestLineSplitKeepsPairedSpansAcrossLines(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	event := MessageEvent{Kind: EventKindPrivate}
	reply := strings.Join([]string{"他说「第一句", "第二句」", "我也觉得", "好吧 :(", "睡了"}, notificationLineMarker)
	got := splitEventChatReply(reply, cfg, event)
	for _, bubble := range got {
		if strings.Contains(bubble, "「第一句") && !strings.Contains(bubble, "第二句」") {
			t.Fatalf("quote was split across bubbles: %q", got)
		}
	}
	if len(got) != 3 {
		t.Fatalf("want 3 bubbles, got %q", got)
	}
	if lines := joinLinesAcrossOpenSpans([]string{"好吧 :(", "睡了", "明天见"}); len(lines) != 3 {
		t.Fatalf("unmatched opener joined lines: %q", lines)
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
