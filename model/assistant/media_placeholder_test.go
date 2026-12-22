package assistant

import (
	"encoding/base64"
	"testing"
)

func TestMediaFaceTagStripsOuterBrackets(t *testing.T) {
	cases := []struct{ id, faceType, name, want string }{
		{"317", "1", "[乐]", `<face id="317" type="1" name="乐"/>`},
		{"14", "", "微笑", `<face id="14" name="微笑"/>`},
		{"", "", "菜汪", `<face name="菜汪"/>`},
		{"", "", "", `<face/>`},
		{"", "", `a"b`, `<face name="a&#34;b"/>`},
	}
	for _, c := range cases {
		if got := mediaFaceTag(c.id, c.faceType, c.name); got != c.want {
			t.Errorf("mediaFaceTag(%q,%q,%q) = %q, want %q", c.id, c.faceType, c.name, got, c.want)
		}
	}
}

func TestQQOfficialFaceTextWritesFaceTag(t *testing.T) {
	ext := base64.StdEncoding.EncodeToString([]byte(`{"text":"[乐]"}`))
	content := `好<faceType=1,faceId="317",ext="` + ext + `">`
	if got := qqOfficialFaceText(content); got != `好<face id="317" type="1" name="乐"/>` {
		t.Fatalf("got %q", got)
	}
	if got := qqOfficialFaceText(`<faceType=1,faceId="5">`); got != `<face id="5" type="1"/>` {
		t.Fatalf("nameless face got %q", got)
	}
	if got := qqOfficialFaceText(`<faceType=6,faceId="0",ext="">`); got != `<face/>` {
		t.Fatalf("sticker face got %q", got)
	}
}

func TestOneBotFaceSegmentCarriesID(t *testing.T) {
	if got := PlainText([]MessageSegment{{Type: "face", Data: map[string]string{"id": "178"}}}); got != `<face id="178"/>` {
		t.Fatalf("got %q", got)
	}
}

func TestTelegramRichMediaLabelUsesTags(t *testing.T) {
	if got := telegramRichMediaLabel("photo", nil); got != "<image/>" {
		t.Fatalf("photo got %q", got)
	}
	doc := map[string]any{"document": map[string]any{"file_name": "a.pdf"}}
	if got := telegramRichMediaLabel("document", doc); got != `<file name="a.pdf"/>` {
		t.Fatalf("document got %q", got)
	}
	audio := map[string]any{"audio": map[string]any{"title": "歌"}}
	if got := telegramRichMediaLabel("audio", audio); got != `<audio title="歌"/>` {
		t.Fatalf("audio got %q", got)
	}
}

func TestOneBotPlainTextMediaTags(t *testing.T) {
	got := PlainText([]MessageSegment{
		{Type: "video"},
		{Type: "record"},
		{Type: "file", Data: map[string]string{"name": "x.txt"}},
	})
	if got != `<video/><voice/><file name="x.txt"/>` {
		t.Fatalf("got %q", got)
	}
}

func TestMediaPlaceholderOnlyAcceptsLegacyAndTags(t *testing.T) {
	for _, text := range []string{"[图片]", "<image/>", " <image/> [图片] "} {
		if !mediaPlaceholderOnly(text, mediaTagImage) {
			t.Errorf("%q should be placeholder-only", text)
		}
	}
	if mediaPlaceholderOnly("看[图片]", mediaTagImage) {
		t.Error("text with words is not placeholder-only")
	}
	if !memoryTextOnlyBracketPlaceholders(`<face name="乐"/>[微笑]`) {
		t.Error("memory gate should treat face tag as placeholder")
	}
}

func TestSanitizeOutgoingPlaceholders(t *testing.T) {
	cases := map[string]string{
		`顺手好多<face name="干饭"/>`:                          "顺手好多",
		"<sticker></sticker>":                            "",
		"改好了 <image operation=edit prompt=加帽子>x</image>": "改好了",
		"<video/> 看这个 <file name=\"a\"/>":                "看这个",
		"B 站简介 [视频] [doge]":                              "B 站简介 [视频] [doge]",
		"<sticker>猫猫</sticker>":                          "<sticker>猫猫</sticker>",
	}
	for in, want := range cases {
		if got := sanitizeOutgoingPlaceholders(in, PlatformTelegram); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

// 历史里媒体描述的整行标注被模型照抄时整行删掉；正文里提到「图片1」的句子不动。
func TestSanitizeOutgoingDropsMediaNoteLines(t *testing.T) {
	for in, want := range map[string]string{
		"表情包1=你自己发的表情包（画面：猫耳少女憋笑），发出去就算说完了\n我这叫出道即表情": "我这叫出道即表情",
		"图片1摘要=尚无缓存描述":            "",
		"好的\n视频关键帧2摘要=一只猫跳上桌\n就这": "好的\n就这",
		"语音1转写=晚安\n晚安":            "晚安",
		"文件1摘要=格式：pdf\n收到":        "收到",
		"你看图片1那张，摘要=重点在右下角":       "你看图片1那张，摘要=重点在右下角",
		"x=1 的时候图片2=空":            "x=1 的时候图片2=空",
	} {
		if got := sanitizeOutgoingPlaceholders(in, PlatformOneBotV11); got != want {
			t.Errorf("sanitizeOutgoingPlaceholders(%q) = %q, want %q", in, got, want)
		}
	}
	if _, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: "图片1摘要=尚无缓存描述"}, PlatformOneBotV11); !dropped {
		t.Fatal("a message that is only a media note line should not be sent")
	}
}

// 带 id 的 <face> 来回一圈：QQ 官方入站的标签经模型照抄后，发出时还原成真表情。
func TestSanitizeOutgoingFaceRoundTrip(t *testing.T) {
	ext := base64.StdEncoding.EncodeToString([]byte(`{"text":"[乐]"}`))
	inbound := qqOfficialFaceText(`<faceType=1,faceId="317",ext="` + ext + `">`)
	reply := "好" + inbound
	if got := sanitizeOutgoingPlaceholders(reply, PlatformQQOfficial); got != `好<faceType=1,faceId="317",ext="`+ext+`">` {
		t.Fatalf("qq official got %q", got)
	}
	if got := sanitizeOutgoingPlaceholders(reply, PlatformOneBotV11); got != "好[CQ:face,id=317]" {
		t.Fatalf("onebot got %q", got)
	}
	if segments := TextToOneBotSegments(sanitizeOutgoingPlaceholders(`好<face id="178"/>`, PlatformOneBotV11)); len(segments) != 2 || segments[1].Type != "face" || segments[1].Data["id"] != "178" {
		t.Fatalf("onebot segments = %+v", segments)
	}
	if got := sanitizeOutgoingPlaceholders(`<face name="乐">317</face>好`, PlatformOneBotV11); got != "[CQ:face,id=317]好" {
		t.Fatalf("id in body got %q", got)
	}
	for _, platform := range []string{PlatformTelegram, PlatformWeixin} {
		if got := sanitizeOutgoingPlaceholders(reply, platform); got != "好" {
			t.Fatalf("%s got %q", platform, got)
		}
	}
	for _, tag := range []string{`<face name="乐"/>`, `<face/>`, `<face id="abc"/>`} {
		if got := sanitizeOutgoingPlaceholders("好"+tag, PlatformOneBotV11); got != "好" {
			t.Fatalf("face without usable id %q got %q", tag, got)
		}
	}
}

func TestSanitizeOutgoingMessageDropsEmpty(t *testing.T) {
	if _, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: "<face/> <sticker></sticker>"}, PlatformTelegram); !dropped {
		t.Fatal("placeholder-only message should be dropped")
	}
	msg, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: "<video/>", ImageURLs: []string{"https://example.com/a.png"}}, PlatformTelegram)
	if dropped || msg.Text != "" {
		t.Fatalf("message with image must still send, dropped=%v text=%q", dropped, msg.Text)
	}
	if _, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: "[图片]"}, PlatformTelegram); dropped {
		t.Fatal("plain bracket text must not be dropped")
	}
}

func TestMediaBodyTagsAndOutgoingFilter(t *testing.T) {
	if got := mediaVoiceTag(`他说 "a<b"`); got != `<voice>他说 "a&lt;b"</voice>` {
		t.Fatalf("voice got %q", got)
	}
	if got := mediaCountTag("image", 3); got != `<image count="3"/>` {
		t.Fatalf("count got %q", got)
	}
	in := `好 <voice>转写</voice> <card source="哔哩哔哩">标题</card> <call note="x">y</call> <video transcript_note="n">t</video>`
	if got := sanitizeOutgoingPlaceholders(in, PlatformTelegram); got != "好" {
		t.Fatalf("sanitize got %q", got)
	}
	if !mediaPlaceholderOnly(`<video transcript_note="n">t</video>`, mediaTagVideo) {
		t.Fatal("video with transcript body is still video-only")
	}
}

func TestCardLabelDisplayVersusPrompt(t *testing.T) {
	summary := cardSummary{Tag: "哔哩哔哩", Title: "标题"}
	if got := cardDisplayLabel(summary); got != "[卡片·哔哩哔哩] 标题 " {
		t.Fatalf("display got %q", got)
	}
	if got := cardPromptLabel(summary); got != `<card source="哔哩哔哩">标题</card> ` {
		t.Fatalf("prompt got %q", got)
	}
}

// 生产 2026-12-21：模型把独白包成 <meta name="think">…</meta> 当第一条发了出去。
func TestSanitizeOutgoingDropsThinkBlocks(t *testing.T) {
	if _, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: `<meta name="think">Banter back, short.</meta>`}, PlatformOneBotV11); !dropped {
		t.Fatal("think-only message should be dropped")
	}
	if got := sanitizeOutgoingPlaceholders("<thinking>x</thinking>发什么财", PlatformOneBotV11); got != "发什么财" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeOutgoingPlaceholders(`<meta charset="utf-8">`, PlatformOneBotV11); got != `<meta charset="utf-8">` {
		t.Fatalf("unrelated meta must stay, got %q", got)
	}
}

func TestUnknownMarkupOnly(t *testing.T) {
	drop := []string{`<meta name="think">独白</meta>`, "<note>想一下</note>", "<inner_monologue>x</inner_monologue>"}
	keep := []string{
		"<b>重点</b>", "<div>正文</div>", "<at>100200</at>", "<sticker>猫猫</sticker>",
		`<!doctype html><meta charset="utf-8"><title>x</title>`, "<div><p>嵌套</p></div>",
		"```html\n<note>x</note>\n```", "正常说话 <note>x</note>", "<note></note>",
	}
	for _, text := range drop {
		if !unknownMarkupOnly(text) {
			t.Errorf("%q should be dropped", text)
		}
	}
	for _, text := range keep {
		if unknownMarkupOnly(text) {
			t.Errorf("%q should be kept", text)
		}
	}
	if _, dropped := sanitizeOutgoingMessagePlaceholders(OutgoingMessage{Text: "<note>Banter back</note>"}, PlatformTelegram); !dropped {
		t.Fatal("unknown-tag-only message should not be sent")
	}
}
