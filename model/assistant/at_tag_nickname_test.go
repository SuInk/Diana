package assistant

import "testing"

// 2026-12-17 线上模型把昵称写进了 <at> 里（<at>昵称～</at>），只认 ID 的解析匹配不上，
// 整个标签原样发进了群。
func TestNormalizeAtTagsNicknameContent(t *testing.T) {
	known := func(id string) bool { return id == "100200301" || id == "100200302" }
	byName := uniqueParticipantByName(map[string]string{
		"100200301": "小红～",
		"100200302": "同名",
		"100200303": "同名",
	})
	cases := map[string]string{
		"<at>小红～</at> 已被禁言 600 秒":      mentionMarkerFor("100200301") + " 已被禁言 600 秒",
		"<at> @小红～ </at> 好":            mentionMarkerFor("100200301") + " 好",
		"<at>同名</at> 你好":               "同名 你好",
		"<at>不认识的人</at> 你好":            "不认识的人 你好",
		"<at name='小红～'>u_xxx</at> 你好": mentionMarkerFor("100200301") + " 你好",
		"<at>100200301</at> 在吗":        mentionMarkerFor("100200301") + " 在吗",
		"<at>100200999</at> 在吗":        "在吗",
		"`<at>小红～</at>` 是标签写法":         "`<at>小红～</at>` 是标签写法",
	}
	for input, want := range cases {
		if got := normalizeAtTagsWithNames(input, known, byName); got != want {
			t.Errorf("normalizeAtTagsWithNames(%q) = %q, want %q", input, got, want)
		}
	}
	// 没有昵称表时也不让标签漏出去。
	if got := normalizeAtTags("<at>小红～</at> 好", known); got != "小红～ 好" {
		t.Fatalf("normalizeAtTags = %q", got)
	}
}

func TestRuntimeAtTagNicknameUsesSessionParticipants(t *testing.T) {
	r := &Runtime{history: map[string][]MessageEvent{}}
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200900", SelfID: "100200100", UserID: "100200302", SenderName: "主人"}
	r.history[sessionKey(event)] = []MessageEvent{
		{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200900", SelfID: "100200100", UserID: "100200301", SenderName: "小红～", RawMessage: "嗨"},
		{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200900", SelfID: "100200100", UserID: "100200100", SenderName: "小红～", Outbound: true, RawMessage: "我"},
	}
	msg := r.normalizeOutgoingMentions(event, OutgoingMessage{Text: "<at>小红～</at> 已被禁言 600 秒"})
	if want := mentionMarkerFor("100200301") + " 已被禁言 600 秒"; msg.Text != want {
		t.Fatalf("message=%q want %q", msg.Text, want)
	}
}
