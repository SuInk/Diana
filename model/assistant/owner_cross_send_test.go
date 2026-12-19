// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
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

// send 带 group_id/profile_id 和 content 打包的文件时发到目标群，不能把文件发回当前会话。
func TestOwnerSendComposedFileToOtherBotGroup(t *testing.T) {
	r, qq, tg := crossPlatformFixture(t)
	owner := newDianaCrossSessionTool(r, qqOwnerGroupEvent(), true)
	output, err := owner.Run(t.Context(), map[string]any{"files": []any{map[string]any{"filename": "note.txt", "content": "招聘要求", "preview": false}}, "profile_id": "tg", "group_id": "-1001"})
	if err != nil || !strings.Contains(output, `"ok":true`) {
		t.Fatalf("send output=%s err=%v", output, err)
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
	memberTool := newDianaCrossSessionTool(r, member, false)
	if output, err := memberTool.Run(t.Context(), map[string]any{"files": []any{map[string]any{"filename": "note.txt", "content": "x"}}, "group_id": "100200999"}); err == nil && !strings.Contains(output, "主人") {
		t.Fatalf("member cross-group send output=%s err=%v", output, err)
	}
	if got := len(tg.sentSnapshot()); got != 1 {
		t.Fatalf("member reached telegram: %d", got)
	}
}

// send 带 profile_id/group_id 时走这里：messages 是正文，files 的 message_id 取当前
// 会话那条消息里的原图，一起发到别的平台的群。
func TestOwnerSendStyleInputDeliversFilesToOtherBot(t *testing.T) {
	r, _, tg := crossPlatformFixture(t)
	cached := filepath.Join(t.TempDir(), "media.png")
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 64))
	if err := os.WriteFile(cached, png, 0600); err != nil {
		t.Fatal(err)
	}
	image := qqOwnerGroupEvent()
	image.MessageID = "m-img"
	image.UserID = "10086"
	image.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"file": "ABCD.png", "cached_file": cached}}}
	r.remember(image)

	tool := newDianaCrossSessionTool(r, qqOwnerGroupEvent(), true)
	output, err := tool.Run(t.Context(), map[string]any{
		"messages":   []any{"看这个", "离谱招聘"},
		"files":      []any{map[string]any{"message_id": "m-img"}},
		"profile_id": "tg", "group_id": "-1001",
	})
	if err != nil || !strings.Contains(output, `"media":1`) {
		t.Fatalf("send output=%s err=%v", output, err)
	}
	var gotImage, gotText bool
	for _, sent := range tg.sentSnapshot() {
		gotImage = gotImage || len(sent.ImageURLs) > 0
		gotText = gotText || strings.Contains(sent.Text, "看这个")
	}
	if !gotImage || !gotText {
		t.Fatalf("telegram got image=%v text=%v: %#v", gotImage, gotText, tg.sentSnapshot())
	}
}

// 别名还原不出来时，send 的 user_id / group_id 不能清成空串：那样这次 send 就成了
// 当前会话的回复，原本给别人的话当众发了出去。
func TestSendTargetUnresolvableAliasKeepsPlaceholder(t *testing.T) {
	for _, key := range []string{"user_id", "group_id"} {
		if !toolDefaultsEmptyIdentityToSpeaker("send", key) {
			t.Fatalf("send %s must keep a placeholder", key)
		}
	}
	if toolDefaultsEmptyIdentityToSpeaker("send", "message_id") {
		t.Fatal("only target keys need the placeholder")
	}
}

// files 项带 from_profile_id/from_group_id 时从那个会话按 message_id 取附件；非主人不能跨会话取。
func TestSendFilesFromOtherSessionOwnerOnly(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	cached := filepath.Join(t.TempDir(), "media.png")
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 64))
	if err := os.WriteFile(cached, png, 0600); err != nil {
		t.Fatal(err)
	}
	tg := MessageEvent{ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", UserID: "31415", MessageID: "77", Time: 100,
		Segments: []MessageSegment{{Type: "image", Data: map[string]string{"file": "a.png", "cached_file": cached}}}}
	r.remember(tg)
	item := agent.FinalizeFile{MessageID: "77", FromProfileID: "tg", FromGroupID: "-1001"}
	prepared, err := r.prepareFinalizeFiles(t.Context(), qqOwnerGroupEvent(), true, []agent.FinalizeFile{item})
	if err != nil || len(prepared.photos) != 1 {
		t.Fatalf("owner prepared=%+v err=%v", prepared, err)
	}
	member := qqOwnerGroupEvent()
	member.UserID = "55555"
	if _, err := r.prepareFinalizeFiles(t.Context(), member, false, []agent.FinalizeFile{item}); err == nil {
		t.Fatal("non-owner read another bot's attachment")
	}
}

// 同一项填了两个来源（模型常在 message_id 旁边编一个 path）时直接说只能填一个，不去按 path 取。
func TestSendFilesRejectsItemWithTwoSources(t *testing.T) {
	r, _, _ := crossPlatformFixture(t)
	item := agent.FinalizeFile{MessageID: "77", Path: "image.png"}
	_, err := r.prepareFinalizeFiles(t.Context(), qqOwnerGroupEvent(), true, []agent.FinalizeFile{item})
	if err == nil || !strings.Contains(err.Error(), "同时填了 path、message_id") || strings.Contains(err.Error(), "不存在") {
		t.Fatalf("err = %v", err)
	}
}
