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
	// 没开关时普通话之间的换行也会拆（见 splitPlainProseLines），这里用「一句 + 链接」：
	// 换行分条会把链接单独拆出去，按块切则让它跟着上一句。
	reply := "说明一句" + notificationLineMarker + "https://example.com/a"
	for _, cfg := range []BotConfig{
		BotConfig{}.WithDefaults(),
		// 关掉多条发送时换行分条不生效。
		BotConfig{ReplyLineSplitEnabled: boolPointer(true), NaturalReplySplitEnabled: boolPointer(false)}.WithDefaults(),
	} {
		got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindGroup})
		if len(got) != 1 || got[0] != "说明一句\nhttps://example.com/a" {
			t.Fatalf("lines were split without the toggle: %q", got)
		}
	}
	// 闲聊插话只认显式标记。
	cfg := BotConfig{ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	got := splitEventChatReply(reply, cfg, MessageEvent{Kind: EventKindGroup, proactiveReply: true, chatInReply: true})
	if len(got) != 1 {
		t.Fatalf("casual interjection was split by lines: %q", got)
	}
	// 本轮要求一条发送优先。
	got = splitEventChatReply(replySingleMarker+reply, cfg, MessageEvent{Kind: EventKindGroup})
	if len(got) != 1 {
		t.Fatalf("single-message request was split by lines: %q", got)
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
			want := enabled && !event.chatInReply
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

// 默认不自动按换行猜分条；仅在显式开启「换行分条」开关时才输出对应提示词。
func TestReplyLineSplitPromptMatchesDelivery(t *testing.T) {
	cfg := BotConfig{Platform: PlatformOneBotV11}.WithDefaults()
	lineSplitCfg := BotConfig{Platform: PlatformOneBotV11, ReplyLineSplitEnabled: boolPointer(true)}.WithDefaults()
	for name, tc := range map[string]struct {
		limits chatSplitLimits
		want   bool
	}{
		"default":        {chatSplitLimitsForEvent(cfg, MessageEvent{Kind: EventKindGroup}), false},
		"line split on":  {chatSplitLimitsForEvent(lineSplitCfg, MessageEvent{Kind: EventKindGroup}), true},
		"chat in":        {chatSplitLimitsForEvent(lineSplitCfg, MessageEvent{Kind: EventKindGroup, chatInReply: true}), false},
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
		"",
		"自己填可参考 [DIY 指南](https://example.com/diy)。",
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
		"自己填可参考 [DIY 指南](https://example.com/diy)。",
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
