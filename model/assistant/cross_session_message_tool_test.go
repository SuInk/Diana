// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// friendRosterChannel 让测试决定 get_friend_list 回答什么：名册里有谁，或者根本
// 答不上来（不支持这个接口的 OneBot 实现）。
type friendRosterChannel struct {
	*recordingChannel
	friends     []string
	unsupported bool
	// groups 非空时连接被当成在线，get_group_list 按它作答——群成员核验只认
	// 在线账号给出的完整列表。
	groups []string
	// sendFailure 非空时每次发送都失败。recordingChannel 自带的 sendErr 是
	// 「失败一次就自愈」的，测不了「这条通道一直发不出去」。
	sendFailure error
	// forwardErr 非空时原生单条转发失败，用来测退回照原文重发。
	forwardErr error
}

func newFriendRosterChannel(friends ...string) *friendRosterChannel {
	return &friendRosterChannel{recordingChannel: &recordingChannel{}, friends: friends}
}

func (c *friendRosterChannel) Send(ctx context.Context, msg OutgoingMessage) error {
	if c.sendFailure != nil {
		return c.sendFailure
	}
	return c.recordingChannel.Send(ctx, msg)
}

func (c *friendRosterChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	if c.sendFailure != nil {
		return nil, c.sendFailure
	}
	return c.recordingChannel.SendWithResult(ctx, msg)
}

func (c *friendRosterChannel) Status() ChannelStatus {
	return ChannelStatus{Connected: len(c.groups) > 0}
}

func (c *friendRosterChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	response, err := c.recordingChannel.CallAPI(ctx, action, params)
	switch action {
	case "get_friend_list":
		if c.unsupported {
			return nil, errors.New("unsupported action")
		}
		return oneBotDataMap(oneBotIDListItems("user_id", c.friends)), nil
	case "get_group_list":
		return oneBotDataMap(oneBotIDListItems("group_id", c.groups)), nil
	case "forward_group_single_msg", "forward_friend_single_msg":
		if c.forwardErr != nil {
			return nil, c.forwardErr
		}
	}
	return response, err
}

func oneBotIDListItems(field string, ids []string) []any {
	items := make([]any, 0, len(ids))
	for _, id := range ids {
		items = append(items, map[string]any{field: id})
	}
	return items
}

func crossSessionTestRuntime(channel Channel, cfg BotConfig) *Runtime {
	// 投递测试显式启用私聊；准入限制用例可传入其他模式覆盖。
	if cfg.PrivateAdmission.Mode == "" {
		cfg.PrivateAdmission.Mode = PrivateAdmissionAll
	}
	if strings.TrimSpace(cfg.Platform) == "" {
		cfg.Platform = PlatformOneBotV11
	}
	if strings.TrimSpace(cfg.BotAccount) == "" {
		cfg.BotAccount = "10000"
	}
	return NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
}

func crossSessionGroupSource(userID string) MessageEvent {
	return MessageEvent{
		Kind: EventKindGroup, UserID: userID, GroupID: "123",
		SelfID: "10000", Platform: PlatformOneBotV11, MessageID: "9001",
	}
}

// 群里说「私聊发给我」，内容必须当场落进私聊窗口，而不是发回群里。
func TestCrossSessionToolSendsToSpeakerPrivateChat(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	out, err := tool.Run(context.Background(), map[string]any{"message": "你的口癖整理如下"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"ok":true`) {
		t.Fatalf("tool result = %s", out)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("sent = %#v", sent)
	}
	if sent[0].UserID != "555" || sent[0].GroupID != "" || sent[0].Text != "你的口癖整理如下" {
		t.Fatalf("消息没发进私聊：%#v", sent[0])
	}
	// 是好友，就不该借临时会话；引用的是群里那条消息，挂到私聊上只会指错地方。
	if sent[0].TempSessionGroupID != "" {
		t.Fatalf("好友不该走临时会话：%q", sent[0].TempSessionGroupID)
	}
	if sent[0].ReplyMessageID != "" {
		t.Fatalf("私聊不该带群消息引用：%q", sent[0].ReplyMessageID)
	}
}

// 不是好友时借发起那条群走临时会话，send_private_msg 必须带上 group_id。
func TestCrossSessionToolUsesTempSessionForNonFriend(t *testing.T) {
	channel := newFriendRosterChannel("888")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": "整理好了"}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].UserID != "555" || sent[0].TempSessionGroupID != "123" {
		t.Fatalf("非好友没有走临时会话：%#v", sent)
	}
}

// 临时会话最终要变成 send_private_msg 的 group_id 参数，正反向连接都得带上——
// 两条连接各写一份组包逻辑时，这类新参数很容易只加到其中一份上。
func TestOneBotSendPrivateMessageCarriesTempSessionGroup(t *testing.T) {
	var calls []recordingAPICall
	call := func(_ context.Context, action string, params map[string]any) (map[string]any, error) {
		calls = append(calls, recordingAPICall{action: action, params: params})
		return nil, nil
	}
	msg := OutgoingMessage{UserID: "555", Text: "整理好了", TempSessionGroupID: "123"}
	if _, err := sendOneBotMessage(context.Background(), msg, call); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].action != "send_private_msg" {
		t.Fatalf("calls = %#v", calls)
	}
	if got := stringFromAny(calls[0].params["group_id"]); got != "123" {
		t.Fatalf("临时会话没带上共同群：group_id = %q", got)
	}
	if got := stringFromAny(calls[0].params["user_id"]); got != "555" {
		t.Fatalf("user_id = %q", got)
	}

	calls = nil
	msg.TempSessionGroupID = ""
	if _, err := sendOneBotMessage(context.Background(), msg, call); err != nil {
		t.Fatal(err)
	}
	if _, exists := calls[0].params["group_id"]; exists {
		t.Fatalf("普通私聊不该带 group_id：%#v", calls[0].params)
	}
}

// 非好友又没有共同群时不白发一次：临时会话根本开不了。内容的去向由托管决定，
// 见 pending_direct_message_test.go。
func TestCrossSessionToolDoesNotBlindSendWithoutTempSession(t *testing.T) {
	channel := newFriendRosterChannel("888")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "999"})
	owner := MessageEvent{Kind: EventKindPrivate, UserID: "999", SelfID: "10000", Platform: PlatformOneBotV11}
	tool := newDianaCrossSessionTool(runtime, owner, true)
	if _, err := tool.Run(context.Background(), map[string]any{"message": "喂", "user_id": "555"}); err == nil {
		t.Fatal("没有托管存储时应当报错，而不是假装发出去了")
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("临时会话开不了时不该白发一次：发出了 %d 条", got)
	}
}

// 名册问不出来时按普通私聊发，让平台自己给拒绝原因，不要替它猜一个。
func TestCrossSessionToolFallsBackWhenFriendListUnsupported(t *testing.T) {
	channel := newFriendRosterChannel()
	channel.unsupported = true
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": "整理好了"}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].TempSessionGroupID != "" {
		t.Fatalf("问不出好友关系时不该自作主张走临时会话：%#v", sent)
	}
}

// 群里的第三个人没有开口，谁都不能借机器人的手给他发私信——主人除外。
func TestCrossSessionToolOnlyOwnerCanTargetSomeoneElse(t *testing.T) {
	channel := newFriendRosterChannel("777")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	member := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := member.Run(context.Background(), map[string]any{"message": "喂", "user_id": "777"}); err == nil {
		t.Fatal("普通成员指定别人应当被拒绝")
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}

	ownerChannel := newFriendRosterChannel("777")
	ownerRuntime := crossSessionTestRuntime(ownerChannel, BotConfig{OwnerID: "555"})
	owner := newDianaCrossSessionTool(ownerRuntime, crossSessionGroupSource("555"), true)
	if _, err := owner.Run(context.Background(), map[string]any{"message": "喂", "user_id": "777"}); err != nil {
		t.Fatal(err)
	}
	sent := ownerChannel.sentSnapshot()
	if len(sent) != 1 || sent[0].UserID != "777" || sent[0].GroupID != "" {
		t.Fatalf("主人指定的目标没收到私聊：%#v", sent)
	}
}

// 主人可以让机器人在别的群发言，普通成员不行。
func TestCrossSessionToolGroupTargetIsOwnerOnly(t *testing.T) {
	memberChannel := newFriendRosterChannel("555")
	memberRuntime := crossSessionTestRuntime(memberChannel, BotConfig{})
	member := newDianaCrossSessionTool(memberRuntime, crossSessionGroupSource("555"), false)
	if _, err := member.Run(context.Background(), map[string]any{"message": "喂", "group_id": "456"}); err == nil {
		t.Fatal("普通成员往群里发应当被拒绝")
	}
	if got := len(memberChannel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}

	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	owner := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true)
	if _, err := owner.Run(context.Background(), map[string]any{"message": "大家好", "group_id": "456"}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].GroupID != "456" || sent[0].UserID != "" {
		t.Fatalf("消息没发进目标群：%#v", sent)
	}
	// 主动在别的群说话不点名任何人。
	if sent[0].MentionUserID != "" {
		t.Fatalf("跨群发言不该 @ 人：%q", sent[0].MentionUserID)
	}
}

// 机器人根本不在那个群里时直接说，而不是发一条注定失败的消息。
func TestCrossSessionToolRefusesGroupTheBotIsNotIn(t *testing.T) {
	channel := newFriendRosterChannel("555")
	channel.groups = []string{"123", "789"}
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	owner := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true)
	if _, err := owner.Run(context.Background(), map[string]any{"message": "大家好", "group_id": "456"}); err == nil {
		t.Fatal("不在的群应当被拒绝")
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}
	if _, err := owner.Run(context.Background(), map[string]any{"message": "大家好", "group_id": "789"}); err != nil {
		t.Fatalf("在的群应当发得出去：%v", err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].GroupID != "789" {
		t.Fatalf("消息没发进目标群：%#v", sent)
	}
}

// 关掉或不准入的群不发：换条通道绕过开关不算遵守开关。
func TestCrossSessionToolRefusesGroupOutsideAdmission(t *testing.T) {
	channel := newFriendRosterChannel("555")
	cfg := BotConfig{OwnerID: "555", GroupAdmission: GroupAdmission{Mode: GroupAdmissionWhitelist, AllowedGroups: []string{"123"}}}
	runtime := crossSessionTestRuntime(channel, cfg)
	owner := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true)
	if _, err := owner.Run(context.Background(), map[string]any{"message": "大家好", "group_id": "456"}); err == nil {
		t.Fatal("不准入的群应当被拒绝")
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}
}

// 目的地是当前这条会话时一律拒绝：这一条让工具没法被拿来代替正常回复。
func TestCrossSessionToolRejectsCurrentSession(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	group := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true)
	if _, err := group.Run(context.Background(), map[string]any{"message": "喂", "group_id": "123"}); err == nil {
		t.Fatal("发回当前这个群应当被拒绝")
	}
	private := MessageEvent{Kind: EventKindPrivate, UserID: "555", SelfID: "10000", Platform: PlatformOneBotV11}
	if _, err := newDianaCrossSessionTool(runtime, private, true).Run(context.Background(), map[string]any{"message": "喂"}); err == nil {
		t.Fatal("私聊里对着同一个人调用应当被拒绝")
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}
}

// 私聊准入和屏蔽名单都是「不要找他」的意思，换条通道绕过去不算遵守。
func TestCrossSessionToolRespectsPrivateAdmissionAndBlocklist(t *testing.T) {
	for _, item := range []struct {
		name string
		cfg  BotConfig
	}{
		{"屏蔽名单", BotConfig{ReplyGate: &ReplyGate{BlockedUsers: []string{"555"}}}},
		{"私聊准入", BotConfig{OwnerID: "999", PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionOwnerOnly}}},
		{"私聊关闭", BotConfig{OwnerID: "555", PrivateAdmission: PrivateAdmission{Mode: PrivateAdmissionDisabled}}},
	} {
		channel := newFriendRosterChannel("555")
		runtime := crossSessionTestRuntime(channel, item.cfg)
		tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
		if _, err := tool.Run(context.Background(), map[string]any{"message": "喂"}); err == nil {
			t.Fatalf("%s：应当被拒绝", item.name)
		}
		if got := len(channel.sentSnapshot()); got != 0 {
			t.Fatalf("%s：被拒绝后仍然发出了 %d 条消息", item.name, got)
		}
	}
}

func TestCrossSessionToolRejectsBadInput(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true)
	cases := []struct {
		name  string
		input map[string]any
	}{
		{"空正文", map[string]any{"message": "   "}},
		{"超长正文", map[string]any{"message": strings.Repeat("字", crossSessionMaxRunes+1)}},
		{"发给机器人自己", map[string]any{"message": "喂", "user_id": "10000"}},
		{"昵称当账号", map[string]any{"message": "喂", "user_id": "糖宝"}},
		{"群名当群号", map[string]any{"message": "喂", "group_id": "摸鱼群"}},
		{"人和群同时填", map[string]any{"message": "喂", "user_id": "777", "group_id": "456"}},
	}
	for _, item := range cases {
		if _, err := tool.Run(context.Background(), item.input); err == nil {
			t.Fatalf("%s 应当被拒绝", item.name)
		}
	}
	if got := len(channel.sentSnapshot()); got != 0 {
		t.Fatalf("被拒绝后仍然发出了 %d 条消息", got)
	}
}

// 限流挡的是工具循环里的连发：同一个目标不连着收，同一个来源会话有总量上限。
func TestCrossSessionSendRespectsCooldownAndSessionLimit(t *testing.T) {
	channel := newFriendRosterChannel("1", "2", "3", "4", "5", "6")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	source := crossSessionGroupSource("555")
	ctx := context.Background()
	target := func(id string) crossSessionTarget {
		return crossSessionTarget{
			event: crossSessionPrivateEvent(source, id, time.Now()),
			key:   "private|" + id,
			label: "账号 " + id + " 的私聊",
		}
	}
	if _, err := runtime.sendCrossSessionMessage(ctx, source, target("1"), crossSessionPayload{message: "第一条"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.sendCrossSessionMessage(ctx, source, target("1"), crossSessionPayload{message: "再来一条"}); !errors.Is(err, errCrossSessionRateLimited) {
		t.Fatalf("同一个目标的冷却没生效：%v", err)
	}
	for _, id := range []string{"2", "3", "4", "5"} {
		if _, err := runtime.sendCrossSessionMessage(ctx, source, target(id), crossSessionPayload{message: "第一条"}); err != nil {
			t.Fatalf("发给 %s：%v", id, err)
		}
	}
	if _, err := runtime.sendCrossSessionMessage(ctx, source, target("6"), crossSessionPayload{message: "第一条"}); !errors.Is(err, errCrossSessionRateLimited) {
		t.Fatalf("会话总量上限没生效：%v", err)
	}
	if got := len(channel.sentSnapshot()); got != crossSessionLimit {
		t.Fatalf("实际发出 %d 条，上限是 %d", got, crossSessionLimit)
	}
}

// 工具只在「确实存在另一条会话可发」时才挂：私聊里给普通成员挂上它，模型看得到
// 就会去调，然后只能被拒绝。
func TestCrossSessionToolRegistrationScope(t *testing.T) {
	runtime := crossSessionTestRuntime(newFriendRosterChannel(), BotConfig{OwnerID: "999"})
	cfg := runtime.effectiveConfigForEvent(crossSessionGroupSource("555"))
	for _, item := range []struct {
		name  string
		event MessageEvent
		want  bool
	}{
		{"群里的普通成员", crossSessionGroupSource("555"), true},
		{"私聊里的普通成员", MessageEvent{Kind: EventKindPrivate, UserID: "555", Platform: PlatformOneBotV11}, false},
		{"私聊里的主人", MessageEvent{Kind: EventKindPrivate, UserID: "999", Platform: PlatformOneBotV11}, true},
	} {
		relationship := RelationshipPolicyForConfig(cfg, item.event.UserID)
		got := item.event.Kind == EventKindGroup || relationship.Owner
		if got != item.want {
			t.Fatalf("%s：挂载与否 = %v，期望 %v", item.name, got, item.want)
		}
	}
}

// 「私聊发给我」是群里任何人都会提的要求。
// 指定群的 group_id 只对主人暴露；user_id 对非主人也暴露（但执行时只允许填当前说话人或留空），
// 这样模型想联系跨群上下文里的另一个人时会把对方账号填进 user_id 并被明确拦下，而不是留空误发给当前说话人。
func TestCrossSessionToolAvailableToNonOwnersWithNarrowerSchema(t *testing.T) {
	policy := RelationshipPolicyFor("999", "555")
	if policy.Owner {
		t.Fatal("测试前提不成立：555 不该是主人")
	}
	if !policy.allowedAgentToolNames()[dianaCrossSessionToolName] {
		t.Fatal("非主人应当也能用跨会话发送")
	}
	runtime := crossSessionTestRuntime(newFriendRosterChannel(), BotConfig{OwnerID: "999"})
	memberSchema := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false).InputSchema()
	properties, _ := memberSchema["properties"].(map[string]any)
	if _, exists := properties["group_id"]; exists {
		t.Fatal("非主人的 schema 里不该出现 group_id")
	}
	if _, exists := properties["user_id"]; !exists {
		t.Fatal("非主人的 schema 里应当暴露 user_id 以拦截发错人")
	}
	ownerSchema := newDianaCrossSessionTool(runtime, crossSessionGroupSource("999"), true).InputSchema()
	ownerProperties, _ := ownerSchema["properties"].(map[string]any)
	if _, exists := ownerProperties["group_id"]; !exists {
		t.Fatal("主人的 schema 里应当有 group_id")
	}
}

// 主人在私聊里发图、引用一个文件、再带一段语音，说「转到群里」：附件要一个不落地
// 发进目标群，只转附件时正文可以留空。
func TestCrossSessionToolForwardsMediaFromPrivateToGroup(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	source := MessageEvent{
		Kind: EventKindPrivate, UserID: "555", SelfID: "10000", Platform: PlatformOneBotV11, MessageID: "9002",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "转到群里"}},
			{Type: "image", Data: map[string]string{"url": "https://example.test/a.png"}},
			{Type: "video", Data: map[string]string{"url": "https://example.test/b.mp4"}},
		},
		Quoted: &QuotedMessage{MessageID: "9001", Segments: []MessageSegment{
			{Type: "file", Data: map[string]string{"file": "/tmp/report.pdf", "name": "report.pdf"}},
		}},
	}
	tool := newDianaCrossSessionTool(runtime, source, true)
	out, err := tool.Run(context.Background(), map[string]any{"group_id": "456", "forward_media": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"media":3`) {
		t.Fatalf("tool result = %s", out)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 3 {
		t.Fatalf("sent = %#v", sent)
	}
	for _, msg := range sent {
		if msg.GroupID != "456" || msg.UserID != "" {
			t.Fatalf("附件没发进目标群：%#v", msg)
		}
	}
	if len(sent[0].ImageURLs) != 1 || len(sent[1].VideoURLs) != 1 {
		t.Fatalf("图片、视频没发出：%#v", sent)
	}
	if len(sent[2].Segments) != 1 || sent[2].Segments[0].Type != "file" || sent[2].Segments[0].Data["name"] != "report.pdf" {
		t.Fatalf("引用里的文件没发出：%#v", sent[2])
	}
}

// 不要求转附件时，消息里带的图不会被顺手发出去。
func TestCrossSessionToolDoesNotForwardMediaUnlessAsked(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	source := crossSessionGroupSource("555")
	source.Segments = []MessageSegment{{Type: "image", Data: map[string]string{"url": "https://example.test/a.png"}}}
	tool := newDianaCrossSessionTool(runtime, source, false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": "整理好了"}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || len(sent[0].ImageURLs) != 0 {
		t.Fatalf("sent = %#v", sent)
	}
	empty := newDianaCrossSessionTool(runtime, crossSessionGroupSource("556"), false)
	if _, err := empty.Run(context.Background(), map[string]any{"forward_media": true}); err == nil || !strings.Contains(err.Error(), "没有能转发") {
		t.Fatalf("没有附件也没有正文应当被拒绝：%v", err)
	}
}

// 换平台转发时只留链接和本机文件，Telegram file_id 这种平台内引用要丢掉。
func TestCrossSessionMediaPortableDropsPlatformRefs(t *testing.T) {
	event := MessageEvent{Segments: []MessageSegment{
		{Type: "image", Data: map[string]string{"file_id": "AgACAgUAAx"}},
		{Type: "image", Data: map[string]string{"cached_file": "/data/media/a.png", "file_id": "AgACAgUAAy"}},
		{Type: "record", Data: map[string]string{"url": "https://example.test/v.ogg"}},
		{Type: "file", Data: map[string]string{"file_id": "BQACAgUAAz", "name": "a.zip"}},
	}}
	same := crossSessionMediaFromEvent(event, false)
	if same.count() != 4 {
		t.Fatalf("同平台应当全部保留：%#v", same)
	}
	portable := crossSessionMediaFromEvent(event, true)
	if len(portable.images) != 1 || portable.images[0] != "/data/media/a.png" || len(portable.audios) != 1 || len(portable.files) != 0 {
		t.Fatalf("portable = %#v", portable)
	}
}

func TestCrossSessionMediaFileUploadClearsSourceIDs(t *testing.T) {
	for _, portable := range []bool{false, true} {
		for _, source := range []string{"https://example.test/report.md", "/tmp/report.md", "file:///tmp/report.md", "base64://IyBSZXBvcnQ="} {
			original := map[string]string{
				"file": "report.md", "url": source, "name": "report.md", "size": "8",
				"file_id": "/source-group-file", "fileId": "/source-group-file", "id": "/source-group-file",
			}
			media := crossSessionMediaFromSegments([]MessageSegment{{Type: "file", Data: original}}, portable)
			if len(media.files) != 1 {
				t.Fatalf("portable=%v source=%q files=%#v", portable, source, media.files)
			}
			data := media.files[0].Data
			if data["file"] != source || data["name"] != "report.md" || data["size"] != "8" {
				t.Fatalf("file content metadata changed: %#v", data)
			}
			for _, key := range []string{"file_id", "fileId", "id"} {
				if _, exists := data[key]; exists {
					t.Fatalf("portable=%v source=%q retained %s: %#v", portable, source, key, data)
				}
				if original[key] != "/source-group-file" {
					t.Fatalf("source message was mutated: %#v", original)
				}
			}
		}
	}
	for _, id := range []string{"BQACAgUAAz", "/source-group-file"} {
		media := crossSessionMediaFromSegments([]MessageSegment{{Type: "file", Data: map[string]string{
			"file_id": id, "name": "report.md",
		}}}, false)
		if len(media.files) != 1 || media.files[0].Data["file_id"] != id {
			t.Fatalf("same-platform file reference should remain usable: %#v", media.files)
		}
	}
}

func TestCrossSessionToolReuploadsFileWhenNativeForwardFails(t *testing.T) {
	for _, forwardMedia := range []bool{false, true} {
		channel := newFriendRosterChannel("555")
		channel.forwardErr = errors.New("forward of file segment is not supported")
		runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
		source := crossSessionForwardSource()
		source.Quoted.Segments = []MessageSegment{{Type: "file", Data: map[string]string{
			"file": "report.md", "name": "report.md", "url": "https://example.test/report.md",
			"file_id": "/source-group-file", "id": "/source-group-file",
		}}}
		input := map[string]any{"group_id": "456"}
		if forwardMedia {
			input["forward_media"] = true
		} else {
			input["message_ids"] = []any{source.Quoted.MessageID}
		}
		out, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), input)
		if err != nil || !strings.Contains(out, `"delivered":true`) {
			t.Fatalf("forward_media=%v result=%s err=%v", forwardMedia, out, err)
		}
		sent := channel.sentSnapshot()
		if len(sent) != 1 || sent[0].GroupID != "456" || len(sent[0].Segments) != 1 {
			t.Fatalf("forward_media=%v sent=%#v", forwardMedia, sent)
		}
		file := sent[0].Segments[0]
		if file.Type != "file" || file.Data["file"] != "https://example.test/report.md" || file.Data["file_id"] != "" || file.Data["id"] != "" {
			t.Fatalf("file must be uploaded instead of publishing the source ID: %#v", file)
		}
	}
}

// 转发的是一段成品（帖子、整理好的长文），对面收到的必须和原文逐字一致。它曾经走
// 聊天分条：每行拆成一个气泡、句号被删、段落空行被收掉，行数一多又被打包成合并
// 转发卡片，看上去就是「转发多出了一堆分行」。
func TestCrossSessionToolDeliversMessageVerbatim(t *testing.T) {
	message := "识别：示例帖子\n作者：示例作者 (@example)\n文案：今天整理了三步。\n\n" +
		"第一步：拿码\n登录后等邮件，里面有专属链接。\n\n" +
		"第二步：改设置\n先加一个，再减一个。\n动作要快。\n\n" +
		"第三步：付款\n大部分卡过不去。\n链接：https://example.com/post/1"
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": message}); err != nil {
		t.Fatal(err)
	}
	for _, call := range channel.callsSnapshot() {
		if strings.Contains(call.action, "forward") {
			t.Fatalf("一条正文不该被打包成合并转发：%#v", call)
		}
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("正文被拆成了 %d 条：%#v", len(sent), sent)
	}
	if sent[0].Text != message {
		t.Fatalf("转发内容和原文不一致：\n got: %q\nwant: %q", sent[0].Text, message)
	}
}

// 模型显式写的 <diana-message/> 仍是分条信号，分出来的每条同样保留原文排版。
func TestCrossSessionToolSplitsOnlyOnExplicitMarker(t *testing.T) {
	first := "第一篇：标题\n\n正文第一段。\n正文第二段。"
	second := "第二篇：标题\n只有一段。"
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": first + notificationSplitMarker + second}); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 || sent[0].Text != first || sent[1].Text != second {
		t.Fatalf("应当按 <diana-message/> 原样分成两条：%#v", sent)
	}
}

func TestSplitVerbatimReplyKeepsLayout(t *testing.T) {
	text := "第一行。\r\n\r\n第二行<diana-br/>第三行。"
	got := splitVerbatimReply(text)
	want := "第一行。\n\n第二行\n第三行。"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("splitVerbatimReply = %q, want %q", got, want)
	}
	long := strings.Repeat("长", notificationChunkSize*2)
	if chunks := splitVerbatimReply(long); len(chunks) < 2 || strings.Join(chunks, "") != long {
		t.Fatalf("超长正文应按平台长度兜底切开且不丢字：%d 段", len(chunks))
	}
}

// 正文超过合并转发字数阈值时仍打包成卡片，但卡片里同样是原文：一个节点装完整段，
// 而不是一行一个节点。
func TestCrossSessionToolForwardCardKeepsMessageVerbatim(t *testing.T) {
	message := "标题：示例\n\n第一段，句号要留着。\n第二行。\n\n第三段。"
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{ForwardReplyThreshold: 10})
	tool := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message": message}); err != nil {
		t.Fatal(err)
	}
	var nodes []map[string]any
	for _, call := range channel.callsSnapshot() {
		if strings.Contains(call.action, "forward_msg") {
			nodes, _ = call.params["messages"].([]map[string]any)
		}
	}
	if len(nodes) != 1 {
		t.Fatalf("卡片应当只有一个节点，实际 %d 个；已发 %#v", len(nodes), channel.sentSnapshot())
	}
	data, _ := nodes[0]["data"].(map[string]any)
	if got := forwardNodeContentText(data["content"]); got != message {
		t.Fatalf("卡片节点和原文不一致：\n got: %q\nwant: %q", got, message)
	}
}

// crossSessionForwardSource 是主人引用自己发的一条链接说「转到 456 群」的那一轮。
func crossSessionForwardSource() MessageEvent {
	source := crossSessionGroupSource("555")
	source.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "转到 456 群里"}}}
	source.Quoted = &QuotedMessage{MessageID: "70001", UserID: "555", Segments: []MessageSegment{
		{Type: "reply", Data: map[string]string{"id": "69999"}},
		{Type: "text", Data: map[string]string{"text": "http://x.com/example/status/1 看这个。"}},
		{Type: "image", Data: map[string]string{"url": "https://example.test/c.png"}},
	}}
	return source
}

func crossSessionNativeForwardCalls(channel *friendRosterChannel) []recordingAPICall {
	var calls []recordingAPICall
	for _, call := range channel.callsSnapshot() {
		if strings.HasPrefix(call.action, "forward_") && strings.HasSuffix(call.action, "_single_msg") {
			calls = append(calls, call)
		}
	}
	return calls
}

// 按 ID 转发时同一台 OneBot 机器人走接入端原生转发：发出去的就是原消息，模型一个
// 字都不经手。
func TestCrossSessionToolForwardsExistingMessageNatively(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), true)
	out, err := tool.Run(context.Background(), map[string]any{"group_id": "456", "message_ids": []any{"70001"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"forwarded":1`) || strings.Contains(out, `"replayed"`) {
		t.Fatalf("tool result = %s", out)
	}
	calls := crossSessionNativeForwardCalls(channel)
	if len(calls) != 1 || calls[0].action != "forward_group_single_msg" {
		t.Fatalf("没有走原生转发：%#v", channel.callsSnapshot())
	}
	if calls[0].params["message_id"] != int64(70001) || calls[0].params["group_id"] != int64(456) {
		t.Fatalf("原生转发参数不对：%#v", calls[0].params)
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("原生转发之外不该再自己发一遍：%#v", sent)
	}
}

// 原生转发不经过普通发送出口，也要写进目标会话的历史；接入端随后推回来的
// message_sent 不再记第二遍。
func TestCrossSessionToolRemembersNativeForwardInTargetHistory(t *testing.T) {
	for name, tc := range map[string]struct {
		input  map[string]any
		target MessageEvent
	}{
		"group":   {map[string]any{"group_id": "456"}, MessageEvent{Kind: EventKindGroup, GroupID: "456", UserID: "10000"}},
		"private": {map[string]any{}, MessageEvent{Kind: EventKindPrivate, UserID: "555"}},
	} {
		t.Run(name, func(t *testing.T) {
			channel := newFriendRosterChannel("555")
			runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
			source := crossSessionForwardSource()
			source.Quoted.Segments = source.Quoted.Segments[:2]
			tc.input["message_ids"] = []any{"70001"}
			if _, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), tc.input); err != nil {
				t.Fatal(err)
			}
			if calls := crossSessionNativeForwardCalls(channel); len(calls) != 1 {
				t.Fatalf("没有走原生转发：%#v", calls)
			}
			history := runtime.history[sessionKey(tc.target)]
			if len(history) != 1 {
				t.Fatalf("目标会话历史 = %#v", history)
			}
			got := history[0]
			if !got.Outbound || !strings.Contains(got.RawMessage, "http://x.com/example/status/1 看这个。") {
				t.Fatalf("历史里不是转过去的原文：%#v", got)
			}
			for _, segment := range got.Segments {
				if segment.Type == "reply" {
					t.Fatalf("原会话的回复引用不该带过去：%#v", got.Segments)
				}
			}
			if len(runtime.history[sessionKey(source)]) != 0 {
				t.Fatal("不该记到来源会话")
			}
			echo := tc.target
			echo.Platform, echo.SelfID, echo.MessageID = PlatformOneBotV11, "10000", got.MessageID
			echo.Segments, echo.selfSent = got.Segments, true
			if err := runtime.HandleEvent(context.Background(), echo); err != nil {
				t.Fatal(err)
			}
			if n := len(runtime.history[sessionKey(tc.target)]); n != 1 {
				t.Fatalf("回推后历史有 %d 条", n)
			}
		})
	}
}

// 私聊目的地用好友转发接口。
func TestCrossSessionToolForwardsExistingMessageToFriend(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), false)
	if _, err := tool.Run(context.Background(), map[string]any{"message_ids": []any{"70001"}}); err != nil {
		t.Fatal(err)
	}
	calls := crossSessionNativeForwardCalls(channel)
	if len(calls) != 1 || calls[0].action != "forward_friend_single_msg" || calls[0].params["user_id"] != int64(555) {
		t.Fatalf("私聊没有走好友转发：%#v", calls)
	}
}

// 接入端转不了时退回照原文重发：链接一字不差、配图跟着同一条发，回复引用丢掉，
// 并且在工具结果里说清楚退回了。
func TestCrossSessionToolReplaysExistingMessageWhenNativeForwardFails(t *testing.T) {
	channel := newFriendRosterChannel("555")
	channel.forwardErr = errors.New("message not found: 70001")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), true)
	out, err := tool.Run(context.Background(), map[string]any{
		"group_id": "456", "message_ids": []any{"70001"}, "message": "主人让我转过来的",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"replayed":1`) || !strings.Contains(out, "照原文重发") {
		t.Fatalf("工具结果没说退回了：%s", out)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 2 {
		t.Fatalf("sent = %#v", sent)
	}
	original := sent[0]
	if original.GroupID != "456" || original.Text != "http://x.com/example/status/1 看这个。" || !original.LiteralText {
		t.Fatalf("原消息没有照原文发出：%#v", original)
	}
	if len(original.ImageURLs) != 1 || original.ImageURLs[0] != "https://example.test/c.png" {
		t.Fatalf("原消息的图片没跟着发：%#v", original)
	}
	if original.ReplyMessageID != "" {
		t.Fatalf("原会话里的回复引用不该带过去：%q", original.ReplyMessageID)
	}
	if sent[1].Text != "主人让我转过来的" {
		t.Fatalf("附言应当在原消息之后：%#v", sent[1])
	}
}

// 原生转发结果不明时可能已经发出去了，再照原文发一遍就是重复。
func TestCrossSessionToolDoesNotReplayWhenForwardOutcomeUnknown(t *testing.T) {
	channel := newFriendRosterChannel("555")
	channel.forwardErr = &outboundOutcomeUnknownError{action: "forward_group_single_msg", cause: context.DeadlineExceeded}
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), true)
	if _, err := tool.Run(context.Background(), map[string]any{"group_id": "456", "message_ids": []any{"70001"}}); err == nil {
		t.Fatal("结果不明应当报错")
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("结果不明时不该照原文重发：%#v", sent)
	}
}

// 历史里的消息也能按 ID 转；模型把 ID 写成数字时照样认。
func TestCrossSessionToolForwardsMessageFromHistory(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	source := crossSessionGroupSource("555")
	runtime.history[sessionKey(source)] = []MessageEvent{{
		Kind: EventKindGroup, GroupID: "123", UserID: "10000", MessageID: "70002",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "机器人之前发的"}}},
	}}
	tool := newDianaCrossSessionTool(runtime, source, true)
	if _, err := tool.Run(context.Background(), map[string]any{"group_id": "456", "message_ids": []any{float64(70002)}}); err != nil {
		t.Fatal(err)
	}
	calls := crossSessionNativeForwardCalls(channel)
	if len(calls) != 1 || calls[0].params["message_id"] != int64(70002) {
		t.Fatalf("历史消息没有被转发：%#v", calls)
	}
}

func TestCrossSessionForwardRecoversHistoricalQuote(t *testing.T) {
	for _, persisted := range []bool{false, true} {
		mode := "memory"
		if persisted {
			mode = "persisted"
		}
		for _, location := range []string{"current", "other-session", "other-group"} {
			t.Run(mode+"/"+location, func(t *testing.T) {
				channel := newFriendRosterChannel("555")
				channel.forwardErr = errors.New("forward of file segment is not supported")
				runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
				source := crossSessionGroupSource("555")
				quote := &QuotedMessage{MessageID: "70001", GroupID: source.GroupID, Segments: []MessageSegment{{Type: "file", Data: map[string]string{
					"url": "https://example.test/report.md", "file_id": "/source-file", "name": "report.md",
				}}}}
				session := sessionKey(source)
				if location == "other-session" {
					session += "-other"
				}
				if location == "other-group" {
					quote.GroupID = "987654"
				}
				items := []MessageEvent{{MessageID: "70002", Quoted: quote}}
				if persisted {
					runtime.messageStore = &memoryMessageHistoryStore{events: map[string][]MessageEvent{session: items}}
				} else {
					runtime.history[session] = items
				}
				out, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), map[string]any{
					"group_id": "456", "message_ids": []any{"70001"},
				})
				if location != "current" {
					if err == nil || len(channel.sentSnapshot()) != 0 || len(crossSessionNativeForwardCalls(channel)) != 0 {
						t.Fatalf("foreign quote leaked: %s %v", out, err)
					}
					return
				}
				if err != nil || !strings.Contains(out, `"replayed":1`) {
					t.Fatalf("historical quote not recovered: %s %v", out, err)
				}
				if !strings.Contains(out, "继续处理尚未发送的目标") {
					t.Fatalf("replay result stops the broadcast: %s", out)
				}
				sent := channel.sentSnapshot()
				if len(sent) != 1 || len(sent[0].Segments) != 1 || sent[0].Segments[0].Data["file"] != "https://example.test/report.md" || sent[0].Segments[0].Data["file_id"] != "" {
					t.Fatalf("wrong file replay: %#v", sent)
				}
			})
		}
	}
}

func TestCrossSessionOwnerBroadcastRetainsTargetCooldown(t *testing.T) {
	channel := newFriendRosterChannel()
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	source := crossSessionGroupSource("555")
	for i := 1; i <= 12; i++ {
		out, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), map[string]any{
			"group_id": itoa(1000 + i), "message": "owner broadcast",
		})
		if err != nil || !strings.Contains(out, `"delivered":true`) {
			t.Fatalf("target %d: %s %v", i, out, err)
		}
		if !strings.Contains(out, "继续处理尚未发送的目标") {
			t.Fatalf("send result stops the broadcast: %s", out)
		}
	}
	if _, err := newDianaCrossSessionTool(runtime, source, true).Run(context.Background(), map[string]any{
		"group_id": "1001", "message": "duplicate",
	}); !errors.Is(err, errCrossSessionRateLimited) {
		t.Fatalf("owner bypassed target cooldown: %v", err)
	}
	if len(channel.sentSnapshot()) != 12 {
		t.Fatalf("sent=%d", len(channel.sentSnapshot()))
	}
	member := source
	member.UserID = "556"
	for i := 0; i < crossSessionLimit; i++ {
		if !runtime.claimCrossSessionSend(member, "private|"+itoa(i), time.Now(), false) {
			t.Fatal("owner broadcast consumed member quota")
		}
	}
	if runtime.claimCrossSessionSend(member, "private|extra", time.Now(), false) {
		t.Fatal("member session limit was removed")
	}
}

// 只能转当前会话里的消息：找不到的 ID、还原不出来的别名都不交给接入端去别处翻。
func TestCrossSessionToolRejectsForwardOutsideSession(t *testing.T) {
	for _, id := range []string{"70009", "im_msg_deadbeef"} {
		channel := newFriendRosterChannel("555")
		runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
		tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), true)
		if _, err := tool.Run(context.Background(), map[string]any{"group_id": "456", "message_ids": []any{id}}); err == nil {
			t.Fatalf("%s 应当被拒绝", id)
		}
		if calls := crossSessionNativeForwardCalls(channel); len(calls) != 0 {
			t.Fatalf("%s 被拒绝后仍调用了转发：%#v", id, calls)
		}
		if sent := channel.sentSnapshot(); len(sent) != 0 {
			t.Fatalf("%s 被拒绝后仍发出了消息：%#v", id, sent)
		}
	}
}

// 被引用的那条已经整条转发时，forward_media 不该把它的图再单独发一遍。
func TestCrossSessionToolForwardMediaSkipsForwardedMessage(t *testing.T) {
	channel := newFriendRosterChannel("555")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	tool := newDianaCrossSessionTool(runtime, crossSessionForwardSource(), true)
	out, err := tool.Run(context.Background(), map[string]any{
		"group_id": "456", "message_ids": []any{"70001"}, "forward_media": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"media"`) {
		t.Fatalf("附件被重复计入：%s", out)
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("原生转发之外又单独发了附件：%#v", sent)
	}
}

// 机器人自己发的图在历史里是发送接口回的 ID，别人引用时带的是接入端回推的另一个
// ID。按历史 ID 转发、再让 forward_media 带上引用里的图，同一张图不能发两遍；
// 引用里别的图照常带上。
func TestCrossSessionForwardMediaSkipsSameImageUnderOtherID(t *testing.T) {
	const shareID = "d6a035d1-94ea-44bc-927e-aa34d6345e1d"
	forwards := []crossSessionForward{{messageID: "-18089", segments: []MessageSegment{{Type: "image", Data: map[string]string{
		"file":           "http://host.docker.internal:18080/media/resolver/" + shareID,
		"content_sha256": strings.Repeat("ab", 32),
	}}}}}
	event := crossSessionGroupSource("555")
	event.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": "发到群里"}}}
	event.Quoted = &QuotedMessage{MessageID: "17130", UserID: "10000", Segments: []MessageSegment{
		{Type: "image", Data: map[string]string{"file": shareID, "url": "https://multimedia.nt.qq.com.cn/download?appid=1406&fileid=Eh1&spec=0"}},
		{Type: "image", Data: map[string]string{"file": "other.png", "url": "https://multimedia.nt.qq.com.cn/download?appid=1406&fileid=Eh2&spec=0"}},
	}}
	original := event.Quoted.Segments

	media := crossSessionMediaFromEvent(crossSessionEventWithoutForwarded(event, forwards), false)
	if len(media.images) != 1 || !strings.Contains(media.images[0], "fileid=Eh2") {
		t.Fatalf("引用里的同一张图没去掉，或误删了别的图：%#v", media.images)
	}
	if len(event.Quoted.Segments) != 2 || &event.Quoted.Segments[0] != &original[0] {
		t.Fatal("去重改到了原事件的引用")
	}
}

// 隐私代理给消息 ID 起的别名放在数组里也要还原成真实 ID。
func TestIdentityPrivacyRestoresMessageIDArray(t *testing.T) {
	scope := newIdentityPrivacyScopeWithSalt("test")
	alias := scope.registerMessageID("70001")
	if alias == "70001" {
		t.Fatal("消息 ID 没有起别名")
	}
	calls := scope.restoreToolCalls([]llm.ToolCall{{Name: dianaCrossSessionToolName, Arguments: map[string]any{
		"message_ids": []any{alias},
	}}})
	ids, _ := calls[0].Arguments["message_ids"].([]any)
	if len(ids) != 1 || ids[0] != "70001" {
		t.Fatalf("别名没有还原：%#v", calls[0].Arguments)
	}
}

// 非主人的 InputSchema 也必须显式暴露 user_id：这样模型想给跨群上下文里的另一个人发私信时，
// 会把那个人的账号填进 user_id 并被明确拦下，而不会因为没有参数可填而静默发给当前说话人。
func TestCrossSessionToolExposesUserIDToNonOwnerAndAllowsSelfOnly(t *testing.T) {
	channel := newFriendRosterChannel("555", "777")
	runtime := crossSessionTestRuntime(channel, BotConfig{})
	member := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), false)
	props, _ := member.InputSchema()["properties"].(map[string]any)
	if _, ok := props["user_id"]; !ok {
		t.Fatalf("non-owner schema missing user_id: %#v", props)
	}
	if _, ok := props["group_id"]; ok {
		t.Fatalf("non-owner schema should not expose group_id: %#v", props)
	}
	if _, err := member.Run(context.Background(), map[string]any{"message": "发给我自己", "user_id": "555"}); err != nil {
		t.Fatalf("explicit self user_id should succeed: %v", err)
	}
	if _, err := member.Run(context.Background(), map[string]any{"message": "记得充电", "user_id": "777"}); err == nil {
		t.Fatal("targeting another user as non-owner must fail")
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || sent[0].UserID != "555" {
		t.Fatalf("unexpected sent messages: %#v", sent)
	}
}

// 机器人换号后，新号和同一个人私聊的消息号会跟旧号存下的老消息撞上。主人让机器人
// 去私聊这个人，发出去的那条消息号正好等于旧号时期某条老消息：合并历史时老消息
// 先占住去重键，刚发的这条就从对方会话的上下文里消失，对方一回复机器人就接不上。
func TestCrossSessionSentMessageVisibleAfterAccountSwitchReusesMessageID(t *testing.T) {
	channel := newFriendRosterChannel("777")
	runtime := crossSessionTestRuntime(channel, BotConfig{OwnerID: "555"})
	target := MessageEvent{Kind: EventKindPrivate, Platform: PlatformOneBotV11, SelfID: "10000", UserID: "777"}
	session := sessionKey(target)
	// recordingChannel 回执的消息号固定是 42；旧号 10001 时期这条私聊里也有一条 42。
	old := []MessageEvent{
		{Kind: EventKindPrivate, Platform: PlatformOneBotV11, SelfID: "10001", UserID: "777", MessageID: "41",
			Time: 1_000, RawMessage: "旧号时期对方的话", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "旧号时期对方的话"}}}},
		{Kind: EventKindPrivate, Platform: PlatformOneBotV11, SelfID: "10001", UserID: "777", MessageID: "42",
			Time: 1_001, RawMessage: "旧号时期机器人的话", Outbound: true, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "旧号时期机器人的话"}}}},
	}
	runtime.messageStore = &memoryMessageHistoryStore{events: map[string][]MessageEvent{session: old}}

	if _, err := newDianaCrossSessionTool(runtime, crossSessionGroupSource("555"), true).Run(context.Background(), map[string]any{
		"user_id": "777", "message": "主人让我来问问，你那边进度到多少了",
	}); err != nil {
		t.Fatal(err)
	}
	// 对方接着回了一句，消息号也撞上旧号时期的 41。
	runtime.remember(MessageEvent{Kind: EventKindPrivate, Platform: PlatformOneBotV11, SelfID: "10000", UserID: "777", MessageID: "41",
		Time: time.Now().Unix() + 1, RawMessage: "八百多", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "八百多"}}}})

	var texts []string
	for _, item := range runtime.sessionHistory(target) {
		texts = append(texts, item.RawMessage)
	}
	joined := strings.Join(texts, " / ")
	for _, want := range []string{"旧号时期对方的话", "旧号时期机器人的话", "主人让我来问问，你那边进度到多少了", "八百多"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("上下文里缺 %q：%s", want, joined)
		}
	}
	if strings.Index(joined, "主人让我来问问") > strings.Index(joined, "八百多") {
		t.Fatalf("换号后的消息顺序错了：%s", joined)
	}
	// 撞号的两条不能顶着同一个消息号进 prompt：别名按号码算，同号同别名，模型按它
	// 引用、撤回、转发时会指到旧号那条。旧号的行照常显示，只是不带可指认的号。
	owners := map[string][]string{}
	for _, item := range runtime.sessionHistory(target) {
		if item.MessageID != "" {
			owners[item.MessageID] = append(owners[item.MessageID], item.SelfID)
		}
		prefix := historyLinePrefix(item)
		switch item.RawMessage {
		case "旧号时期对方的话", "旧号时期机器人的话":
			if item.MessageID != "" || strings.Contains(prefix, "#") {
				t.Fatalf("旧号消息仍带消息号：%q %q", item.MessageID, prefix)
			}
		case "主人让我来问问，你那边进度到多少了":
			if !strings.Contains(prefix, "#42") {
				t.Fatalf("新号消息的消息号丢了：%q", prefix)
			}
		case "八百多":
			if !strings.Contains(prefix, "#41") {
				t.Fatalf("新号消息的消息号丢了：%q", prefix)
			}
		}
	}
	for id, selfIDs := range owners {
		if len(selfIDs) != 1 || selfIDs[0] != "10000" {
			t.Fatalf("消息号 %s 仍归多个账号：%v", id, selfIDs)
		}
	}
}

// 没撞号时，旧号的消息保留消息号：只有跟新号冲突的那几条才去掉。
func TestRetireSupersededAccountMessageIDsOnlyTouchesCollisions(t *testing.T) {
	events := []MessageEvent{
		{Kind: EventKindPrivate, SelfID: "10001", UserID: "777", MessageID: "40", Time: 1},
		{Kind: EventKindPrivate, SelfID: "10001", UserID: "777", MessageID: "42", Time: 2},
		{Kind: EventKindPrivate, SelfID: "10000", UserID: "777", MessageID: "42", Time: 9},
		{Kind: EventKindPrivate, UserID: "777", MessageID: "43", Time: 10},
	}
	got := retireSupersededAccountMessageIDs(events)
	want := []string{"40", "", "42", "43"}
	for index, item := range got {
		if item.MessageID != want[index] {
			t.Fatalf("第 %d 条消息号 = %q，want %q", index, item.MessageID, want[index])
		}
	}
	if events[1].MessageID != "42" {
		t.Fatal("不能改调用方传进来的切片")
	}
}

// 同一个账号的同一条消息，内存和存储里各有一份时仍然只留一条。
func TestMessageHistoryMergeKeepsSameAccountDedupe(t *testing.T) {
	item := MessageEvent{Kind: EventKindPrivate, SelfID: "10000", UserID: "777", MessageID: "42", Time: 5, RawMessage: "同一条"}
	got := mergeMessageHistory([]MessageEvent{item}, []MessageEvent{item}, 10)
	if len(got) != 1 {
		t.Fatalf("同账号同消息号应去重：%#v", got)
	}
	other := item
	other.SelfID = "10001"
	other.Time = 1
	if got := mergeMessageHistory([]MessageEvent{item}, []MessageEvent{other}, 10); len(got) != 2 {
		t.Fatalf("不同账号的同号消息应都保留：%#v", got)
	}
}
