// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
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

func TestStripBareStickerShortIDs(t *testing.T) {
	shown := map[string]bool{"s_k3f9a": true}
	cases := map[string]string{
		"葡萄酒基本算主食s_k3f9a":          "葡萄酒基本算主食",
		"a s_k3f9a b":              "a b",
		"```\ns_k3f9a\n```s_k3f9a": "```\ns_k3f9a\n```",
		"https://x.cn/s_k3f9a":     "https://x.cn/s_k3f9a",
		"别的 s_zzzzz":               "别的 s_zzzzz",
	}
	for in, want := range cases {
		if got := stripBareStickerShortIDs(in, shown); got != want {
			t.Fatalf("stripBareStickerShortIDs(%q) = %q, want %q", in, got, want)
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
	for _, want := range []string{"<sticker>", `<react emoji="ID"/>`, "10068"} {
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

// 极简主聊天要带上贴纸目录，模型才有短 ID 可挑：目录放 tail（6 小时刷新不动 head），
// 用法写成正文里的 <sticker>短ID</sticker>，不是 send.sticker。
func TestChatGatewayTailCarriesStickerCatalog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "smug.webp")
	if err := os.WriteFile(path, []byte("smug-webp"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash := imageBytesSHA256([]byte("smug-webp"))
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
	head, _ := rt.chatGatewaySystemPromptParts(group, nil, cfg, RelationshipPolicy{})
	tail := rt.chatGatewayStableTail(group, cfg, nil)
	if strings.Contains(head, stickerShortID(hash)) || strings.Contains(head, "<sticker_catalog>\n") {
		t.Fatalf("贴纸目录不该进 head：%q", head)
	}
	if !strings.Contains(tail, "<sticker_catalog>\n") || !strings.Contains(tail, "\n</sticker_catalog>") || !strings.Contains(tail, stickerShortID(hash)) || !strings.Contains(tail, "<sticker>短ID</sticker>") {
		t.Fatalf("tail 缺少按内联标签写法的贴纸目录：%q", tail)
	}
	if strings.Contains(tail, "send.sticker") {
		t.Fatalf("极简主聊天的目录不该教 send.sticker：%q", tail)
	}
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
