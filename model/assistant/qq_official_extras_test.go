package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseQQExtras(t *testing.T) {
	if got := parseMessageStyle("大字，居中 随便"); got != (QQMarkdownStyle{FontSize: "large", Centered: true}) {
		t.Fatalf("style = %#v", got)
	}
	if got := parseMessageStyle(""); !got.isZero() {
		t.Fatalf("空值应当是默认版式：%#v", got)
	}
	if got := parseSuggestions("展开讲讲 | 那 B 呢|\n再来一个|第四句"); !reflect.DeepEqual(got, []string{"展开讲讲", "那 B 呢", "再来一个"}) {
		t.Fatalf("suggestions = %#v", got)
	}
	card := parseCard("Diana | 一个 QQ 机器人 | https://example.test/diana | https://example.test/cover.png")
	if card == nil || card.Title != "Diana" || card.URL != "https://example.test/diana" || card.PicURL != "https://example.test/cover.png" {
		t.Fatalf("card = %#v", card)
	}
	for _, bad := range []string{"只有标题", "标题|描述|不是网址", "|描述|https://example.test"} {
		if card := parseCard(bad); card != nil {
			t.Fatalf("%q 不该生成卡片：%#v", bad, card)
		}
	}
}

// 单聊里版式、推荐回复、赞踩栏都拼进同一条 Markdown，卡片跟在后面单独一条。
func TestQQOfficialSendsC2CExtras(t *testing.T) {
	api := newQQFakeAPI(t)
	if err := api.channel().Send(context.Background(), OutgoingMessage{
		UserID: "U", Text: "看这里", PassiveReplyMessageID: "in1",
		MarkdownStyle: QQMarkdownStyle{FontSize: "small", Centered: true},
		Suggestions:   []string{"展开讲讲", "再来一个"},
		QQFeedback:    true,
		Card:          &QQCard{Title: "Diana", Description: "介绍", URL: "https://example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.messages) != 2 {
		t.Fatalf("messages = %#v", api.messages)
	}
	text, card := api.messages[0], api.messages[1]
	markdown := text["markdown"].(map[string]any)
	style := markdown["style"].(map[string]any)
	if text["msg_type"] != float64(2) || style["main_font_size"] != "small" || style["layout"] != qqMarkdownLayoutCentered {
		t.Fatalf("text = %#v", text)
	}
	prompt, _ := json.Marshal(text["prompt_keyboard"])
	if string(prompt) != `{"keyboard":{"content":{"rows":[{"buttons":[{"action":{"type":2},"render_data":{"label":"展开讲讲","style":2}},{"action":{"type":2},"render_data":{"label":"再来一个","style":2}}]}]}}}` {
		t.Fatalf("prompt_keyboard = %s", prompt)
	}
	if text["action_button"].(map[string]any)["feedback"] != true {
		t.Fatalf("action_button = %#v", text["action_button"])
	}
	content := card["card"].(map[string]any)
	if card["msg_type"] != float64(qqMsgTypeCard) || content["type"] != qqCardTypeTuwen || card["msg_id"] != "in1" {
		t.Fatalf("card = %#v", card)
	}
}

// 群里只认版式，推荐回复不往群里发。
func TestQQOfficialGroupSkipsC2COnlyExtras(t *testing.T) {
	api := newQQFakeAPI(t)
	if err := api.channel().Send(context.Background(), OutgoingMessage{
		GroupID: "G", Text: "看这里", PassiveReplyMessageID: "in1",
		MarkdownStyle: QQMarkdownStyle{Centered: true},
		Suggestions:   []string{"展开讲讲"},
		QQFeedback:    true,
	}); err != nil {
		t.Fatal(err)
	}
	msg := api.messages[0]
	if _, has := msg["prompt_keyboard"]; has {
		t.Fatalf("群消息不该带推荐回复：%#v", msg)
	}
	if _, has := msg["action_button"]; has {
		t.Fatalf("群消息不该带赞踩栏：%#v", msg)
	}
	if msg["markdown"].(map[string]any)["style"] == nil {
		t.Fatalf("群消息应当带版式：%#v", msg)
	}
}

// 文档外的字段被拒时去掉重发，正文照样到。
func TestQQOfficialRetriesWithoutExtrasWhenRejected(t *testing.T) {
	api := newQQFakeAPI(t)
	api.rejectExtras = true
	if err := api.channel().Send(context.Background(), OutgoingMessage{
		UserID: "U", Text: "看这里", PassiveReplyMessageID: "in1",
		Suggestions: []string{"展开讲讲"}, QQFeedback: true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(api.messagePosts) != 2 || len(api.messages) != 1 || qqFakeHasExtras(api.messages[0]) {
		t.Fatalf("posts = %#v", api.messagePosts)
	}
	if api.messages[0]["msg_type"] != float64(2) {
		t.Fatalf("重发仍应是 Markdown：%#v", api.messages[0])
	}
}

// 单聊主动推送先走普通主动消息（每天 1000 条），避免高频推送耗尽 30 天 4 次的互动召回；
// 普通主动消息被用户关闭或无权限拒收时，再退回 is_wakeup 互动召回；被动回复不带 is_wakeup。
func TestQQOfficialProactiveC2CUsesWakeup(t *testing.T) {
	api := newQQFakeAPI(t)
	if err := api.channel().Send(context.Background(), OutgoingMessage{UserID: "U", Text: "提醒你喝水"}); err != nil {
		t.Fatal(err)
	}
	if len(api.messagePosts) != 1 || len(api.messages) != 1 {
		t.Fatalf("posts = %#v", api.messagePosts)
	}
	if _, has := api.messages[0]["is_wakeup"]; has {
		t.Fatalf("普通主动消息可用时不该消耗 is_wakeup：%#v", api.messages[0])
	}
	api = newQQFakeAPI(t)
	api.rejectProactive = true
	if err := api.channel().Send(context.Background(), OutgoingMessage{UserID: "U", Text: "提醒你喝水"}); err != nil {
		t.Fatal(err)
	}
	if len(api.messagePosts) != 2 || len(api.messages) != 1 {
		t.Fatalf("posts = %#v", api.messagePosts)
	}
	if _, has := api.messagePosts[0]["is_wakeup"]; has {
		t.Fatalf("首次尝试应为普通主动消息：%#v", api.messagePosts[0])
	}
	if api.messages[0]["is_wakeup"] != true {
		t.Fatalf("普通主动消息被拒后应退回 is_wakeup：%#v", api.messages[0])
	}
	api = newQQFakeAPI(t)
	api.rejectProactive = true
	api.rejectWakeup = true
	if err := api.channel().Send(context.Background(), OutgoingMessage{UserID: "U", Text: "**提醒你喝水**"}); err == nil || !strings.Contains(err.Error(), "40034123") {
		t.Fatalf("err = %v, want 40034123", err)
	}
	if len(api.messagePosts) != 2 {
		t.Fatalf("召回也被拒时不该降级格式白发请求：%#v", api.messagePosts)
	}
	api = newQQFakeAPI(t)
	if err := api.channel().Send(context.Background(), OutgoingMessage{UserID: "U", Text: "好", PassiveReplyMessageID: "in1"}); err != nil {
		t.Fatal(err)
	}
	if _, has := api.messages[0]["is_wakeup"]; has {
		t.Fatalf("被动回复不该带 is_wakeup：%#v", api.messages[0])
	}
}

// 「正在输入」每条入站消息只发一次，群聊不发。
func TestQQOfficialInputNotifyOncePerMessage(t *testing.T) {
	api := newQQFakeAPI(t)
	channel := api.channel()
	msg := OutgoingMessage{UserID: "U", PassiveReplyMessageID: "in1"}
	for range 3 {
		if err := channel.SendChatAction(context.Background(), msg, "typing"); err != nil {
			t.Fatal(err)
		}
	}
	if err := channel.SendChatAction(context.Background(), OutgoingMessage{GroupID: "G", PassiveReplyMessageID: "in2"}, "typing"); err != nil {
		t.Fatal(err)
	}
	if len(api.messages) != 1 {
		t.Fatalf("messages = %#v", api.messages)
	}
	notify := api.messages[0]
	if notify["msg_type"] != float64(qqMsgTypeInputNotify) || notify["msg_id"] != "in1" || notify["input_notify"].(map[string]any)["input_second"] != float64(qqInputNotifySeconds) {
		t.Fatalf("notify = %#v", notify)
	}
}

// 「仅他:」只给这轮发起人点，和用途名可以叠着写。
func TestFinalizeButtonsOnlyAsker(t *testing.T) {
	_, holder := withFinalizeButtons(context.Background())
	holder.set("仅他:主要:确认 | 取消", "U1")
	rows, _ := holder.take()
	if len(rows) != 1 || !reflect.DeepEqual(rows[0][0].OnlyUserIDs, []string{"U1"}) || rows[0][0].Style == nil || *rows[0][0].Style != qqButtonStyleBlueFill || rows[0][1].OnlyUserIDs != nil {
		t.Fatalf("rows = %#v", rows)
	}
	keyboard := qqOfficialKeyboard(rows, "")
	button := keyboard["content"].(map[string]any)["rows"].([]any)[0].(map[string]any)["buttons"].([]any)[0].(map[string]any)
	permission := button["action"].(map[string]any)["permission"].(map[string]any)
	if permission["type"] != qqButtonPermissionUser || !reflect.DeepEqual(permission["specify_user_ids"], []string{"U1"}) || button["render_data"].(map[string]any)["label"] != "确认" {
		t.Fatalf("button = %#v", button)
	}
}

// 赞踩栏不默认挂：模型收尾时没要，单聊消息上就没有 action_button。
func TestQQOfficialFeedbackBarOnlyWhenAsked(t *testing.T) {
	api := newQQFakeAPI(t)
	if err := api.channel().Send(context.Background(), OutgoingMessage{UserID: "U", Text: "在呢", PassiveReplyMessageID: "in1"}); err != nil {
		t.Fatal(err)
	}
	if _, has := api.messages[0]["action_button"]; has {
		t.Fatalf("没要赞踩栏不该挂：%#v", api.messages[0])
	}
	for value, want := range map[string]bool{"是": true, "「是」": true, "true": true, " Yes ": true, "": false, "否": false, "不用": false, "false": false} {
		if got := parseFeedback(value); got != want {
			t.Fatalf("parseFeedback(%q) = %v, want %v", value, got, want)
		}
	}
	_, holder := withFinalizeQQExtras(context.Background())
	holder.set(map[string]string{feedbackFinalizeFieldName: "是"})
	if _, _, feedback := holder.takeLast(); !feedback {
		t.Fatal("收尾时要了赞踩栏应当带到发送阶段")
	}
	if _, _, feedback := holder.takeLast(); feedback {
		t.Fatal("赞踩栏只挂一次")
	}
}

// 收尾字段要了赞踩栏：单聊的最后一条挂上，群聊忽略。
func TestQQFeedbackFinalizeFieldPrivateOnly(t *testing.T) {
	for _, tc := range []struct {
		event MessageEvent
		want  bool
	}{
		{MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "U1", MessageID: "in1"}, true},
		{MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindGroup, GroupID: "G1", UserID: "U1", MessageID: "in1"}, false},
	} {
		channel := &recordingChannel{}
		runtime := NewRuntime(BotConfig{Platform: PlatformQQOfficial}, channel, NewPluginManager(), nil, nil, nil, nil)
		ctx, holder := withFinalizeQQExtras(context.Background())
		holder.set(map[string]string{feedbackFinalizeFieldName: "是"})
		if err := runtime.send(ctx, tc.event, "明天有雨，带伞"); err != nil {
			t.Fatal(err)
		}
		sent := channel.sentSnapshot()
		if len(sent) == 0 || sent[len(sent)-1].QQFeedback != tc.want {
			t.Fatalf("kind = %s, sent = %#v", tc.event.Kind, sent)
		}
	}
}
