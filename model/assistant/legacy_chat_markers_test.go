// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

// 入库就是 chatluna 写法：引用 <quote id='…'/>，@ 带昵称写成 <at name='…'>ID</at>。
func TestPlainTextWritesChatlunaQuoteAndAt(t *testing.T) {
	got := PlainText([]MessageSegment{
		{Type: "reply", Data: map[string]string{"id": "123456"}},
		{Type: "at", Data: map[string]string{"qq": "10001", "name": "小明"}},
		{Type: "at", Data: map[string]string{"qq": "10002"}},
		{Type: "text", Data: map[string]string{"text": "来了"}},
	})
	want := "<quote id='123456'/><at name='小明'>10001</at> <at>10002</at> 来了"
	if got != want {
		t.Fatalf("PlainText = %q, want %q", got, want)
	}
}

// 2026-12-16 前入库的旧写法读出来要换成新写法，代码段里的照字面保留。
func TestUpgradeLegacyChatMarkers(t *testing.T) {
	in := "<diana-quote id=\"123456\"/>好 <diana-at id=\"10001\"/> 看 `<diana-at id=\"10002\"/>`"
	want := "<quote id='123456'/>好 <at>10001</at> 看 `<diana-at id=\"10002\"/>`"
	if got := upgradeLegacyChatMarkers(in); got != want {
		t.Fatalf("upgradeLegacyChatMarkers = %q, want %q", got, want)
	}
	if got := historyChatlunaTags("<diana-quote id=\"123456\"/>@小明（10001） 在吗"); got != "<quote id='123456'/><at name='小明'>10001</at> 在吗" {
		t.Fatalf("historyChatlunaTags = %q", got)
	}
}

// 新旧两种引用标记都不参与触发称呼匹配，也都能在网页聊天里拆成引用块。
func TestReplyMarkersReadBothForms(t *testing.T) {
	for _, in := range []string{"<quote id='123456'/>你好", "<diana-quote id=\"123456\"/>你好"} {
		if got := stripReplyMarkers(in); got != "你好" {
			t.Fatalf("stripReplyMarkers(%q) = %q", in, got)
		}
		text, quote := splitWebChatQuoteMarker(in)
		if text != "你好" || quote == nil || quote.MessageID != "123456" {
			t.Fatalf("splitWebChatQuoteMarker(%q) = %q, %+v", in, text, quote)
		}
	}
	if got := stripReplyMarkers("<quote id='谁'/>你好"); got != "<quote id='谁'/>你好" {
		t.Fatalf("invalid id must stay literal, got %q", got)
	}
}

// 出站照旧：开头的引用标记取成引用目标，<at>ID</at> 翻成 OneBot 的 at 段。
func TestOutgoingMarkersStillBecomePlatformQuoteAndAt(t *testing.T) {
	id, rest, ok := extractOutgoingReplyMarker(replyMarkerFor("123456") + " 好的")
	if !ok || id != "123456" || rest != "好的" {
		t.Fatalf("extractOutgoingReplyMarker = (%q, %q, %t)", id, rest, ok)
	}
	segments := TextToOneBotSegments(mentionMarkerFor("10001") + " 来了")
	if len(segments) == 0 || segments[0].Type != "at" || segments[0].Data["qq"] != "10001" {
		t.Fatalf("TextToOneBotSegments = %+v", segments)
	}
	if got := normalizeDianaMarkup(`<diana-quote id="123456"/><diana-at id="10001"/>`); got != "<quote id='123456'/><at>10001</at>" {
		t.Fatalf("legacy markers in model output = %q", got)
	}
}
