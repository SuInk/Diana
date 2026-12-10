package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/llm"
)

func TestBatchedCandidatesKeepTheirOwnReplyTargets(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"relevance":{"directed":false,"reason":"test"},"chat_in":{"score":0,"reason":"test"},"burst_1":{"directed":false,"reason":"test"}}`}
	r := NewRuntime(BotConfig{BotAccount: "bot", OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	first := MessageEvent{Kind: EventKindGroup, SelfID: "bot", GroupID: "g", UserID: "owner", MessageID: "first", Quoted: &QuotedMessage{MessageID: "self-message", UserID: "bot"}}
	second := first
	second.MessageID = "second"
	second.Quoted = &QuotedMessage{MessageID: "other-message", UserID: "another"}
	r.routeProactiveReplyBatch(context.Background(), []proactiveReplyCandidate{{Event: first, Text: "first"}, {Event: second, Text: "second"}})
	if len(provider.requests) != 1 {
		t.Fatalf("requests=%d", len(provider.requests))
	}
	// 接话评分喂的是按时间排的对话稿：同一批里前一条回复了机器人、后一条（当前消息）
	// 回复了别人，两条的指向都得在稿子里各自保留。
	text := provider.requests[0].Messages[len(provider.requests[0].Messages)-1].Content
	if !strings.Contains(text, `from="owner" reply_self="true" burst="1">first</msg>`) || !strings.Contains(text, `<msg age="刚刚" from="owner" reply_to="别人" current="true">second</msg>`) {
		t.Fatalf("batch relationships lost:\n%s", text)
	}
}

func TestMessageAddressingDistinguishesReplyTargets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event MessageEvent
		want  string
	}{
		{"none", MessageEvent{}, "none"},
		{"unresolved", MessageEvent{Segments: []MessageSegment{{Type: "reply", Data: map[string]string{"id": "m"}}}}, "unknown"},
		{"unknown_author", MessageEvent{Quoted: &QuotedMessage{MessageID: "m"}}, "unknown"},
		{"other", MessageEvent{Quoted: &QuotedMessage{MessageID: "m", UserID: "other"}}, "other"},
		{"self", MessageEvent{Quoted: &QuotedMessage{MessageID: "m", UserID: "bot"}}, "self"},
		{"self_id_authoritative", MessageEvent{SelfID: "actual", Quoted: &QuotedMessage{MessageID: "m", UserID: "actual"}}, "self"},
		{"semantic_not_reply", MessageEvent{Quoted: &QuotedMessage{MessageID: "m", UserID: "bot", Semantic: true}}, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := addressingForEvent(tc.event, BotConfig{BotAccount: "bot"}); got.ReplyTarget != tc.want {
				t.Fatalf("got=%+v want=%s", got, tc.want)
			}
		})
	}
}

func TestTelegramOtherBotMentionAndReplyRemainExplicit(t *testing.T) {
	text := "😀 @otherrobot 你说呢"
	event := telegramMessageToEvent(&telegramMessage{MessageID: 108162, Chat: &telegramChat{ID: -100, Type: "supergroup"}, From: &telegramUser{ID: 10001}, Text: text,
		Entities: []telegramEntity{{Type: "mention", Offset: 3, Length: 11}},
		ReplyTo:  &telegramMessage{MessageID: 108158, From: &telegramUser{ID: 10002, FirstName: "other"}, Text: "hello"},
	}, "99999", "dianabot")
	if event.ToMe {
		t.Fatal("mentioning another username marked ToMe")
	}
	// The relationship survives the same JSON persistence as message history.
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var restored MessageEvent
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	got := addressingForEvent(restored, BotConfig{})
	if got.ReplyTarget != "other" || !got.MentionsOther || got.MentionsSelf || len(got.Mentions) != 1 || got.Mentions[0].Username != "otherrobot" {
		t.Fatalf("addressing=%+v", got)
	}
	unknown := telegramMentionTargets(text, []telegramEntity{{Type: "mention", Offset: 3, Length: 11}}, "99999", "")
	if unknown[0].Target != "unknown" {
		t.Fatal("missing bot username was guessed")
	}
	self := telegramMentionTargets("@DIANABOT", []telegramEntity{{Type: "mention", Offset: 0, Length: 9}}, "99999", "dianabot")
	if self[0].Target != "self" {
		t.Fatal("case-insensitive self mention not recognized")
	}
}

// /cmd@username 只有 bot_command entity，漏掉它的话发给自己的命令在
// addressing 里一个提及都没有，路由只能靠猜。
func TestTelegramBotCommandBecomesMentionTarget(t *testing.T) {
	mine := telegramMentionTargets("/status@dianabot", []telegramEntity{{Type: "bot_command", Offset: 0, Length: 16}}, "99999", "dianabot")
	if len(mine) != 1 || mine[0].Target != "self" || mine[0].Username != "dianabot" || mine[0].UserID != "99999" {
		t.Fatalf("命令点名本机器人应记成 self：%+v", mine)
	}
	theirs := telegramMentionTargets("/status@otherbot", []telegramEntity{{Type: "bot_command", Offset: 0, Length: 16}}, "99999", "dianabot")
	if len(theirs) != 1 || theirs[0].Target != "other" {
		t.Fatalf("命令点名别的机器人应记成 other：%+v", theirs)
	}
	if bare := telegramMentionTargets("/status", []telegramEntity{{Type: "bot_command", Offset: 0, Length: 7}}, "99999", "dianabot"); len(bare) != 0 {
		t.Fatalf("没点名的命令不该产生提及：%+v", bare)
	}
	if bad := telegramMentionTargets("/status@dianabot", []telegramEntity{{Type: "bot_command", Offset: 0, Length: 99}}, "99999", "dianabot"); len(bad) != 0 {
		t.Fatalf("越界实体不该产生提及：%+v", bad)
	}
}

// 「扔过来@dianabot」的 @ 紧贴中文，Telegram 只给前面的 @别人 生成 entity，
// 漏掉本机的话 addressing 里只剩 mentions_other，路由会当成在叫别人。
func TestTelegramTextMentionWithoutEntityBecomesSelfTarget(t *testing.T) {
	text := "@otherrobot 把这个项目链接扔过来@dianabot"
	got := telegramMentionTargets(text, []telegramEntity{{Type: "mention", Offset: 0, Length: 11}}, "99999", "dianabot")
	if len(got) != 2 || got[0].Target != "other" || got[1].Target != "self" || got[1].Username != "dianabot" || got[1].UserID != "99999" {
		t.Fatalf("正文里紧贴中文的 @本机 应补成 self：%+v", got)
	}
	once := telegramMentionTargets("@dianabot 在吗", []telegramEntity{{Type: "mention", Offset: 0, Length: 9}}, "99999", "dianabot")
	if len(once) != 1 {
		t.Fatalf("已有 entity 的 @本机 不该重复补：%+v", once)
	}
}

func TestAddressingReachesRoutingAndFinalPromptWithoutLeakingIDs(t *testing.T) {
	cfg := BotConfig{BotAccount: "99999"}
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, SelfID: "99999", UserID: "10001", GroupID: "20000", MessageID: "30000", Quoted: &QuotedMessage{MessageID: "30001", UserID: "10002", SenderName: "other"}, MentionTargets: []MessageMention{{UserID: "10003", Target: "other"}}}
	payload := r.proactiveReplyPayload(event, "reply")
	raw, _ := json.Marshal(payload)
	if !strings.Contains(string(raw), `"quoted_is_bot":false`) || !strings.Contains(string(raw), `"reply_target":"other"`) {
		t.Fatalf("routing lost explicit false: %s", raw)
	}
	_, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, RelationshipPolicy{}, false, nil)
	if strings.Contains(tail, "reply_target=other") || strings.Contains(tail, "【当前消息的对话对象】") {
		t.Fatalf("main reply should not inject floating addressing block into tail: %q", tail)
	}
	scope := newIdentityPrivacyScope()
	scope.registerEvent(event)
	protected := scope.protectRequest(llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: string(raw)}}})
	for _, id := range []string{"10002", "10003", "30001"} {
		if strings.Contains(protected.Messages[0].Content, id) {
			t.Fatalf("unmasked addressing ID %s", id)
		}
	}
}

// QQ 官方机器人收到的群 @ 消息里没有 at 段（平台已剥掉），被点名只体现在 ToMe 上；
// 2026-10-27 一条「试试发个md表格」因此被模型当成没人叫它，send 空正文。
func TestAddressingMarksQQOfficialGroupAtAsSelf(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformQQOfficial, ToMe: true, SelfID: "10001", GroupID: "G1", UserID: "U1",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "试试发个表格"}}}}
	got := addressingForEvent(event, BotConfig{})
	if !got.MentionsSelf || len(got.Mentions) != 1 || got.Mentions[0].Target != "self" {
		t.Fatalf("addressing=%+v", got)
	}
	// 全量群消息模式下没 @ 机器人的消息 ToMe=false，不能被补成点名。
	event.ToMe = false
	if got := addressingForEvent(event, BotConfig{}); got.MentionsSelf || len(got.Mentions) != 0 {
		t.Fatalf("unaddressed qq-official message marked self: %+v", got)
	}
	// OneBot 的 ToMe 也可能来自叫名字，照旧只认 at 段。
	event.ToMe, event.Platform = true, PlatformOneBotV11
	if got := addressingForEvent(event, BotConfig{}); got.MentionsSelf {
		t.Fatalf("onebot ToMe without at segment marked self: %+v", got)
	}
}

func TestAddressingCarriesChatType(t *testing.T) {
	if got := addressingForEvent(MessageEvent{Kind: EventKindPrivate, UserID: "u1"}, BotConfig{}); got.ChatType != "private" {
		t.Fatalf("private chat_type = %q", got.ChatType)
	}
	if got := addressingForEvent(MessageEvent{Kind: EventKindGroup, GroupID: "g1", UserID: "u1"}, BotConfig{}); got.ChatType != "group" {
		t.Fatalf("group chat_type = %q", got.ChatType)
	}
	if got := addressingForEvent(MessageEvent{UserID: "u1"}, BotConfig{}); got.ChatType != "" {
		t.Fatalf("unknown kind chat_type = %q", got.ChatType)
	}
}
