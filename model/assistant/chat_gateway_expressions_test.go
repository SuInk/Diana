// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestExtractChatGatewayExpressions(t *testing.T) {
	cases := []struct {
		name string
		in   string
		text string
		want chatGatewayExpressions
	}{
		{name: "plain", in: "就这样吧", text: "就这样吧"},
		{name: "sticker first", in: "<sticker>无语 猫</sticker>你认真的吗", text: "你认真的吗", want: chatGatewayExpressions{sticker: "无语 猫", stickerBefore: true}},
		{name: "sticker after quote marker", in: `<reply id="12"/><sticker>震惊</sticker>啊？`, text: `<reply id="12"/>啊？`, want: chatGatewayExpressions{sticker: "震惊", stickerBefore: true}},
		{name: "sticker last", in: "晚安了\n<sticker>晚安</sticker>", text: "晚安了\n", want: chatGatewayExpressions{sticker: "晚安"}},
		{name: "only sticker", in: " <sticker>笑死</sticker> ", text: "  ", want: chatGatewayExpressions{sticker: "笑死", stickerBefore: true}},
		{name: "leaked social tool", in: `<social action="poke" user_id="u_demo1"/>晚安`, text: "晚安"},
		{name: "only poke markup", in: `<social user_id="1" action='poke'></social><poke/>`, text: ""},
		{name: "poke in code", in: "示例 `<social action='poke'/>`", text: "示例 `<social action='poke'/>`"},
		{name: "react by message_id", in: `<react emoji="㊗️" message_id="8801"/>`, text: "", want: chatGatewayExpressions{reaction: "㊗️", reactionTarget: "8801"}},
		{name: "react current", in: `<react emoji="264"/>`, text: "", want: chatGatewayExpressions{reaction: "264"}},
		{name: "react target", in: `好家伙<react id="m_9" emoji='424' />`, text: "好家伙", want: chatGatewayExpressions{reaction: "424", reactionTarget: "m_9"}},
		{name: "first of each wins", in: "<sticker>a</sticker>x<sticker>b</sticker><react emoji=\"1\"/><react emoji=\"2\"/>", text: "x", want: chatGatewayExpressions{sticker: "a", stickerBefore: true, reaction: "1"}},
		{name: "code fence kept", in: "写法是\n```\n<sticker>关键词</sticker>\n```", text: "写法是\n```\n<sticker>关键词</sticker>\n```"},
		{name: "sticker after fence", in: "```\ncode\n```<sticker>得意</sticker>", text: "```\ncode\n```", want: chatGatewayExpressions{sticker: "得意"}},
		{name: "inline code kept", in: "我回消息时写 `<sticker>s_k3f9a</sticker>`，平台就照着发", text: "我回消息时写 `<sticker>s_k3f9a</sticker>`，平台就照着发"},
		{name: "sticker after inline code", in: "写 `<react emoji=\"76\"/>` 就行<sticker>得意</sticker>", text: "写 `<react emoji=\"76\"/>` 就行", want: chatGatewayExpressions{sticker: "得意"}},
		{name: "unpaired backtick", in: "反引号 ` 不成对<sticker>得意</sticker>", text: "反引号 ` 不成对", want: chatGatewayExpressions{sticker: "得意"}},
		{name: "backticks across lines are not code", in: "第一行 `\n<sticker>得意</sticker>\n第三行 `", text: "第一行 `\n\n第三行 `", want: chatGatewayExpressions{sticker: "得意"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, got := extractChatGatewayExpressions(tc.in)
			if text != tc.text || got != tc.want {
				t.Fatalf("extract(%q) = %q, %+v; want %q, %+v", tc.in, text, got, tc.text, tc.want)
			}
		})
	}
}

// 2026-12-08 线上：模型把短 ID 裸写在正文里，没套 <sticker>，ID 原样发进了群。
func TestApplyChatGatewayExpressionsBareStickerShortID(t *testing.T) {
	offered := stickerFinalizeFields(StickerReplyOrderAuto)
	shown := map[string]bool{"s_k3f9a": true, "s_0abcz": true}
	cases := []struct {
		name, in, text, sticker, order string
	}{
		{name: "at end", in: "场面一度失控哈哈s_k3f9a", text: "场面一度失控哈哈", sticker: "s_k3f9a", order: stickerOrderAfter},
		{name: "only id", in: "s_k3f9a", text: "", sticker: "s_k3f9a", order: stickerOrderBefore},
		{name: "first uppercase", in: "S_K3F9A 你认真的吗", text: "你认真的吗", sticker: "s_k3f9a", order: stickerOrderBefore},
		{name: "space before", in: "你给点提示呗 s_0abcz", text: "你给点提示呗", sticker: "s_0abcz", order: stickerOrderAfter},
		{name: "tag wins", in: "<sticker>s_0abcz</sticker>好 s_k3f9a", text: "好", sticker: "s_0abcz", order: stickerOrderBefore},
		{name: "first bare wins", in: "嗯s_0abcz 哈s_k3f9a", text: "嗯哈", sticker: "s_0abcz", order: stickerOrderAfter},
		{name: "not shown kept", in: "变量叫 s_zzzzz 就行", text: "变量叫 s_zzzzz 就行"},
		{name: "fence kept", in: "```\ns_k3f9a\n```", text: "```\ns_k3f9a\n```"},
		{name: "inline code kept", in: "写成 `s_k3f9a` 就行", text: "写成 `s_k3f9a` 就行"},
		{name: "word boundary kept", in: "is_k3f9a 和 s_k3f9ab", text: "is_k3f9a 和 s_k3f9ab"},
		{name: "url kept", in: "见 https://x.cn/s_k3f9a 和 www.x.cn?id=s_k3f9a", text: "见 https://x.cn/s_k3f9a 和 www.x.cn?id=s_k3f9a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := applyChatGatewayExpressions(&agent.Response{Text: tc.in}, offered, shown)
			if resp.Text != tc.text || resp.FinalizeFields[stickerFinalizeFieldName] != tc.sticker || resp.FinalizeFields[stickerOrderFieldName] != tc.order {
				t.Fatalf("apply(%q) = %q %v; want %q sticker=%q order=%q", tc.in, resp.Text, resp.FinalizeFields, tc.text, tc.sticker, tc.order)
			}
		})
	}
	// 本轮没给模型看过任何贴纸时，不动正文。
	if resp := applyChatGatewayExpressions(&agent.Response{Text: "哈哈s_k3f9a"}, offered, nil); resp.Text != "哈哈s_k3f9a" || len(resp.FinalizeFields) != 0 {
		t.Fatalf("没有目录时不该动正文：%q %v", resp.Text, resp.FinalizeFields)
	}
}

func TestParseBareStickerShortIDs(t *testing.T) {
	shown := map[string]bool{"s_k3f9a": true}
	cases := map[string]string{
		"葡萄酒基本算主食s_k3f9a":          "葡萄酒基本算主食",
		"a s_k3f9a b":              "a b",
		"```\ns_k3f9a\n```s_k3f9a": "```\ns_k3f9a\n```",
		"https://x.cn/s_k3f9a":     "https://x.cn/s_k3f9a",
		"别的 s_zzzzz":               "别的 s_zzzzz",
	}
	for in, want := range cases {
		if got, _ := parseStickerMarkup(in, shown); got != want {
			t.Fatalf("parseStickerMarkup(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripChatGatewayExpressionsForPreviewHidesOpenSticker(t *testing.T) {
	if got := stripChatGatewayExpressionsForPreview("哈哈<sticker>笑"); got != "哈哈" {
		t.Fatalf("preview = %q, want 哈哈", got)
	}
}

func TestApplyChatGatewayExpressions(t *testing.T) {
	offered := append(stickerFinalizeFields(StickerReplyOrderAuto), reactionFinalizeFields(PlatformOneBotV11)...)
	resp := applyChatGatewayExpressions(&agent.Response{Text: `<react emoji="264"/>绷不住了<sticker>笑哭</sticker>`}, offered, nil)
	if resp.Text != "绷不住了" {
		t.Fatalf("text = %q", resp.Text)
	}
	want := map[string]string{
		stickerFinalizeFieldName:  "笑哭",
		stickerOrderFieldName:     stickerOrderAfter,
		reactionFinalizeFieldName: "264",
	}
	for k, v := range want {
		if resp.FinalizeFields[k] != v {
			t.Fatalf("field %s = %q, want %q (all %v)", k, resp.FinalizeFields[k], v, resp.FinalizeFields)
		}
	}

	// send 已经填过的不覆盖。
	resp = applyChatGatewayExpressions(&agent.Response{Text: "<sticker>新的</sticker>嗯", FinalizeFields: map[string]string{stickerFinalizeFieldName: "旧的"}}, offered, nil)
	if resp.FinalizeFields[stickerFinalizeFieldName] != "旧的" || resp.Text != "嗯" {
		t.Fatalf("send 填过的表情包被覆盖：%q %v", resp.Text, resp.FinalizeFields)
	}

	// 这一轮没提供的字段只摘标签不投递。
	resp = applyChatGatewayExpressions(&agent.Response{Text: `<react emoji="264"/><sticker>猫</sticker>嗯`}, nil, nil)
	if resp.Text != "嗯" || len(resp.FinalizeFields) != 0 {
		t.Fatalf("未提供的字段不该投递：%q %v", resp.Text, resp.FinalizeFields)
	}
}

func TestChatGatewayHeadAdvertisesInlineExpressions(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Platform = PlatformOneBotV11
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", Platform: PlatformOneBotV11}
	head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
	for _, want := range []string{"<sticker>", `<react emoji="ID 或 emoji"/>`, "任意单个 emoji", "10068"} {
		if !strings.Contains(head, want) {
			t.Fatalf("群聊 head 缺少 %q：%q", want, head)
		}
	}
	// QQ 私聊不能贴表情，不该教 <react>。
	private := MessageEvent{Kind: EventKindPrivate, UserID: "2001", Platform: PlatformOneBotV11}
	head, _ = rt.chatGatewaySystemPromptParts(private, nil, cfg, RelationshipPolicy{})
	if strings.Contains(head, "<react") || !strings.Contains(head, "<sticker>") {
		t.Fatalf("QQ 私聊 head 的内联标记说明不对：%q", head)
	}
}

// 主聊天不列常驻贴纸目录：固定的一批图让模型总挑那几张。图库里有标注好的图，head 和
// tail 也都不出现短 ID，表情包只按关键词写。
func TestChatGatewayListsNoStickerCatalog(t *testing.T) {
	path, hash := writeStickerFixture(t, t.TempDir(), "smug")
	group := MessageEvent{ProfileID: "bot-1", Kind: EventKindGroup, GroupID: "1001", UserID: "2001", Platform: PlatformOneBotV11}
	store := &stickerAssetTestStore{
		stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
		assets: []StickerAsset{{
			Session: sessionKey(group), Kind: EventKindGroup, GroupID: group.GroupID,
			Path: path, ContentSHA256: hash, Tagged: true, Tags: []string{"得意"}, Gist: "叉腰",
		}},
	}
	cfg := BotConfig{ID: "bot-1", Platform: PlatformOneBotV11, AgentEnabled: true}.WithDefaults()
	rt := NewRuntime(cfg, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	rt.SetMessageHistoryStore(store)
	head, tail := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
	for _, part := range []string{head, tail} {
		if strings.Contains(part, stickerShortID(hash)) || strings.Contains(part, "sticker_catalog") {
			t.Fatalf("主聊天不该列贴纸目录：%q", part)
		}
	}
	if !strings.Contains(head, "<sticker>2～6 个空格分隔的关键词</sticker>") {
		t.Fatalf("head 缺少按关键词发表情包的写法：%q", head)
	}
}

// writeStickerFixture 写一张假贴纸图，返回路径和内容哈希。
func writeStickerFixture(t *testing.T, dir, name string) (string, string) {
	t.Helper()
	body := []byte(name + "-bytes")
	path := filepath.Join(dir, name+".webp")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, imageBytesSHA256(body)
}

func TestStripColorEmoji(t *testing.T) {
	cases := map[string]string{
		"谁能想到正主是岛娘😂":        "谁能想到正主是岛娘",
		"发不了😿\n下次吧 🥺":       "发不了\n下次吧",
		"点赞👍🏻 爱心❤️ 家庭👨‍👩‍👧": "点赞 爱心 家庭",
		"对勾✓ 星星★ 音符♪ (╹◡╹)": "对勾✓ 星星★ 音符♪ (╹◡╹)",
		"按 1️⃣ 继续":          "按  继续",
	}
	for in, want := range cases {
		if got := stripColorEmoji(in); got != want {
			t.Errorf("stripColorEmoji(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatGatewayHistoryStripsBotEmojiOnlyWhenAsked(t *testing.T) {
	in := []llm.Message{
		{Role: llm.RoleUser, Content: "群友说的话😂"},
		{Role: llm.RoleAssistant, Content: "机器人以前的回复😏"},
	}
	out := sanitizeChatGatewayHistoryMessages(in, nil, true)
	if out[0].Content != "群友说的话😂" || out[1].Content != "机器人以前的回复" {
		t.Fatalf("只该抹机器人自己的 emoji：%+v", out)
	}
	if kept := sanitizeChatGatewayHistoryMessages(in, nil, false); kept[1].Content != "机器人以前的回复😏" {
		t.Fatalf("没要求时不该改历史：%+v", kept)
	}
}

func TestStickerMalformedMarkup(t *testing.T) {
	shown := map[string]bool{"s_mb36o": true, "s_cycs0": true, "s_k3f9a": true}
	offered := stickerFinalizeFields(StickerReplyOrderAuto)
	for _, tc := range []struct{ in, text, id string }{
		{"<sticker>s_k3f9a</sticker>", "", "s_k3f9a"},
		{"好<span sticker>k3f9a</span>呀", "好呀", "s_k3f9a"},
		{"好<em sticker>zzzzz</em>", "好", ""},
		{`<x-box class="a" sticker="mb36o"></x-box>`, "", "s_mb36o"},
		{"好<span sticker>开心</span>", "好", ""},
		{"今天<badge sticker>MB36O</badge>好", "今天好", "s_mb36o"},
		{"好<span sticker>k3f9a</span><sticker>猫猫</sticker>", "好", "猫猫"},
		{"好<span sticker>mb36o", "好", ""},
		{"好<tool_status><sticker>s_mb36o</sticker></tool_status>", "好", ""},
		{`<s sticker="s_k3f9a"></s>`, "", "s_k3f9a"},
		{"<s_k3f9a></s_k3f9a>", "", "s_k3f9a"},
		{`<s sticker=""></s>`, "", ""},
		{"<></s_mb36o>", "", ""},
		{"List<String>", "List<String>", ""},
		{"<s_k3f9a></s_mb36o>", "", ""},
		{`废稿<s sticker=""></s>`, "废稿", ""},
		{`接<s sticker=""></sticker>`, "接", ""},
		{"绕着走<s sticker=s_cycs0>", "绕着走", "s_cycs0"},
		{"薅羊毛呀<>", "薅羊毛呀", ""},
		{"没谁了<></s_mb36o>", "没谁了", ""},
		{`来了<s sticker="s_mb36o"></s>`, "来了", "s_mb36o"},
		{"来了<s_mb36o></s_mb36o>", "来了", "s_mb36o"},
		{"<s_mb36o>好<sticker>s_cycs0</sticker>", "好", "s_cycs0"},
		{"好<s_zzzzz></s_zzzzz>", "好", ""},
		{"好<s sticker=s_zzzzz>", "好", ""},
		{"好<sticker>s_zzzzz", "好", ""},
		{"好<sticker>开心 猫猫", "好", ""},
		{"好<sticker>开心\n下一句", "好\n下一句", ""},
		{"好<s sticker=\"s_mb", "好", ""},
		{"好</s_mb", "好", ""},
		{"<message>好呀<></message>", "<message>好呀</message>", ""},
		{"好<sticker message_id=42>猫</sticker>", "好", ""},
		{"好<sticker>猫猫</sticker>", "好", "猫猫"},
		{"好<sticker>猫猫</sticker><sticker>s_cycs0</sticker>", "好", "猫猫"},
		{"<s_mb36o>好<sticker>猫猫 疑惑</sticker>", "好", "猫猫 疑惑"},
	} {
		got := applyChatGatewayExpressions(&agent.Response{Text: tc.in}, offered, shown)
		if got.Text != tc.text || got.FinalizeFields[stickerFinalizeFieldName] != tc.id {
			t.Errorf("%q -> %q, %v; want %q, %q", tc.in, got.Text, got.FinalizeFields, tc.text, tc.id)
		}
	}
	for _, in := range []string{
		`<span title="a sticker">hello</span>`, `<div data-sticker="mb36o">hi</div>`, "`<span sticker>mb36o</span>`", "List<String> Foo<>", "a <> b", "<s>删除线</s>", `<img src="s_mb36o">`, "<sticker_catalog>目录</sticker_catalog>",
		"`<s_mb36o></s_mb36o>`", "~~~\n<s sticker=s_mb36o>\n~~~", "```\n<sticker>s_mb36o</sticker>\n```",
	} {
		if got, found := parseStickerMarkup(in, shown); got != in || found != (stickerMarkup{}) {
			t.Errorf("%q changed to %q, %+v", in, got, found)
		}
	}
}

func TestStickerFragmentsInHistoryAndDelivery(t *testing.T) {
	const media = "<sticker message_id=42>小猫歪头</sticker> <sticker ref=smile/> <sticker>白猫打哈欠</sticker>"
	const raw = "好<></s_mb36o>"
	history := sanitizeChatGatewayHistoryMessages([]llm.Message{
		{Role: llm.RoleAssistant, Content: media + raw},
		{Role: llm.RoleUser, Content: raw},
	}, nil, false)
	if len(history) != 2 || history[0].Content != media+"好" || history[1].Content != raw {
		t.Fatalf("history must preserve media and user text: %+v", history)
	}
	event := MessageEvent{Kind: EventKindGroup, UserID: "user", GroupID: "group", MessageID: "42", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": raw}}}}
	if !strings.Contains(historyPromptTextAt(event, 0), raw) || chatHistoryItem(event).Text != raw {
		t.Fatal("user text must survive")
	}
	event.Outbound = true
	if strings.Contains(historyPromptTextAt(event, 0), "</s_") || chatHistoryItem(event).Text != "好" {
		t.Fatal("bot text leaked into history")
	}
	if got := historyReplyMessages(event, raw); len(got) != 2 || got[0].ToolCalls[0].Arguments["messages"].([]string)[0] != "好" {
		t.Fatalf("reply history=%v", got)
	}
	rt := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if got := rt.normalizeOutgoingMentions(event, OutgoingMessage{Text: raw}); got.Text != "好" {
		t.Fatalf("delivery=%q", got.Text)
	}
	for _, tail := range []string{"<s sticker=s_mb", "</s_mb", "<s_mb36o", "<S STICKER=", "</STICKER"} {
		if !pendingDianaMarkupTail("好" + tail) {
			t.Errorf("preview leaked %q", tail)
		}
	}
}

func TestStickerElementDelivery(t *testing.T) {
	withFastSendTiming(t)
	path, hash := writeStickerFixture(t, t.TempDir(), "smile")
	id := stickerShortID(hash)
	for _, tc := range []struct {
		response string
		text     string
		sticker  bool
	}{
		{"<sticker>" + id + "</sticker>", "", true},
		// 畸形标签只恢复模型看过的短 ID；主聊天不列目录，这张图模型没见过，不认。
		{"好呀<span sticker>" + strings.TrimPrefix(id, "s_") + "</span>", "好呀", false},
		{"好呀\n<tool_status>\n{\"total\":1,\"recent\":[{\"tool\":\"web_search\"}]}\n</tool_status>", "好呀", false},
		{`<s sticker="` + id + `"></s>`, "", false},
		{"<" + id + "></" + id + ">", "", false},
		{"好呀<" + id + "></" + id + ">", "好呀", false},
		{"好呀<sticker>开心 笑脸</sticker>", "好呀", true},
		{"好呀<sticker>开心 笑脸", "好呀", false},
		{`<s sticker=""></s>`, "", false},
		{"<></" + id + ">", "", false},
		{"List<String>", "List<String>", false},
	} {
		t.Run(tc.response, func(t *testing.T) {
			channel := &recordingChannel{}
			event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "1", RawMessage: "来个表情包"}
			provider := &chatGatewayScriptProvider{handler: func(_ context.Context, _ int, _ string, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
				return &llm.GenerateResponse{Text: tc.response, Model: "test-chat"}, nil
			}}
			rt := NewRuntime(BotConfig{AgentEnabled: true, StickerReplyOrder: StickerReplyOrderAfter}.WithDefaults(), channel, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			rt.SetMessageHistoryStore(&stickerAssetTestStore{
				stickerHistoryStore: stickerHistoryStore{events: map[string][]MessageEvent{}},
				assets:              []StickerAsset{{Session: sessionKey(event), Kind: event.Kind, UserID: event.UserID, Path: path, ContentSHA256: hash, Tagged: true, CategoryKnown: true, Tags: []string{"开心"}, Gist: "笑脸"}},
			})
			_, err := rt.replyTo(context.Background(), event, event.RawMessage)
			var silent *modelSilentFinishError
			if err != nil && !(tc.text == "" && errors.As(err, &silent)) {
				t.Fatal(err)
			}
			sent := channel.sentSnapshot()
			if tc.text != "" {
				if len(sent) == 0 || sent[0].Text != tc.text {
					t.Fatalf("expected text %q, got %#v", tc.text, sent)
				}
				sent = sent[1:]
			}
			if tc.sticker {
				if len(sent) != 1 || sentStickerPath(sent[0]) != path {
					t.Fatalf("expected one selected sticker, got %#v", sent)
				}
			} else if len(sent) != 0 {
				t.Fatalf("unexpected delivery: %#v", sent)
			}
		})
	}
}

// 参数标签要在分条之前清掉，否则开闭标签落进不同气泡，再也对不上。
func TestChatGatewayParserStripsInternalMarkupBeforeSplit(t *testing.T) {
	raw := &agent.Response{Text: "第一段\n\n<args>{\"a\":\n\n1}</args>\n\n第二段<|close|>"}
	got, err := chatGatewayReplyParser{}.parse(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "第一段" + notificationSplitMarker + "第二段"; got.Text != want {
		t.Fatalf("text = %q, want %q", got.Text, want)
	}
}
