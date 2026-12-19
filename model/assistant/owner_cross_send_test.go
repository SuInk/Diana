// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func qqOwnerGroupEvent() MessageEvent {
	return MessageEvent{Kind: EventKindGroup, MessageType: "group", ProfileID: "qq", ContextNamespace: "qq", Platform: PlatformOneBotV11, GroupID: "100200301", UserID: "owner", SelfID: "10000", MessageID: "m-ask"}
}

// 图在更早那条消息里（主人引用了一条引用图片的话），forward_media 够不着；
// 主人用 message_ids 指那条时，图要跟着发到别的平台。
func TestOwnerCrossBotSendCarriesMediaFromMessageIDs(t *testing.T) {
	r, _, tg := crossPlatformFixture(t)
	cached := filepath.Join(t.TempDir(), "media.png")
	if err := os.WriteFile(cached, []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	image := qqOwnerGroupEvent()
	image.MessageID = "m-img"
	image.UserID = "10086"
	image.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"file": "ABCD.png", "cached_file": cached}}}
	r.remember(image)

	ask := qqOwnerGroupEvent()
	ask.Quoted = &QuotedMessage{MessageID: "m-text", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "发到那个群"}}}}
	tool := newDianaCrossSessionTool(r, ask, true)

	output, err := tool.Run(t.Context(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "看这个", "message_ids": []any{"m-img"}})
	if err != nil || !strings.Contains(output, `"media":1`) {
		t.Fatalf("send output=%s err=%v", output, err)
	}
	var gotImage, gotText bool
	for _, sent := range tg.sentSnapshot() {
		if sent.GroupID != "-1001" || sent.ProfileID != "tg" {
			t.Fatalf("sent to wrong place: %#v", sent)
		}
		for _, url := range sent.ImageURLs {
			gotImage = gotImage || url == cached
		}
		gotText = gotText || strings.Contains(sent.Text, "看这个")
	}
	if !gotImage || !gotText {
		t.Fatalf("telegram got image=%v text=%v: %#v", gotImage, gotText, tg.sentSnapshot())
	}

	// 指的消息里没有附件又没写正文：说清楚，不发空消息。
	text := qqOwnerGroupEvent()
	text.MessageID = "m-plain"
	text.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "纯文字"}}}
	r.remember(text)
	if _, err := tool.Run(t.Context(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message_ids": []any{"m-plain"}}); err == nil || !strings.Contains(err.Error(), "没有能发过去") {
		t.Fatalf("text-only message_ids error = %v", err)
	}
}

// forward_media 一个附件都没找到却照发了正文时，结果要讲明图没带上。
func TestOwnerCrossBotForwardMediaReportsMissingMedia(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	tool := newDianaCrossSessionTool(r, qqOwnerGroupEvent(), true)
	output, err := tool.Run(t.Context(), map[string]any{"profile_id": "tg", "group_id": "-1001", "message": "原图在这", "forward_media": true})
	if err != nil || !strings.Contains(output, "forward_media 没找到附件") {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

// send_file 发工作区或正文里的文件时，主人带的 group_id/profile_id 是发去哪，
// 不能把文件发回当前会话。
func TestFileDeliveryOwnerSendsToOtherBotGroup(t *testing.T) {
	r, qq, tg := crossPlatformFixture(t)
	owner := newDianaFileDeliveryTool(r, qqOwnerGroupEvent(), nil, RelationshipPolicy{Owner: true})
	output, err := owner.Run(t.Context(), map[string]any{"filename": "note.txt", "content": "招聘要求", "profile_id": "tg", "group_id": "-1001", "preview": false})
	if err != nil || !strings.Contains(output, `"ok":true`) {
		t.Fatalf("send_file output=%s err=%v", output, err)
	}
	if sent := qq.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("file went back to current QQ group: %#v", sent)
	}
	sent := tg.sentSnapshot()
	if len(sent) != 1 || sent[0].GroupID != "-1001" || len(sent[0].Segments) != 1 || sent[0].Segments[0].Type != "file" {
		t.Fatalf("telegram sent = %#v", sent)
	}

	member := qqOwnerGroupEvent()
	member.UserID = "55555"
	memberTool := newDianaFileDeliveryTool(r, member, nil, RelationshipPolicy{})
	if output, err := memberTool.Run(t.Context(), map[string]any{"filename": "note.txt", "content": "x", "group_id": "100200999", "preview": false}); err == nil && !strings.Contains(output, "只有机器人主人") {
		t.Fatalf("member cross-group send_file output=%s err=%v", output, err)
	}
	if got := len(tg.sentSnapshot()); got != 1 {
		t.Fatalf("member reached telegram: %d", got)
	}
}
