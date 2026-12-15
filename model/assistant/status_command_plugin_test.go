// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 全匹配就是全匹配：口令前后可以有空白、大小写随意，但夹在一句话里不算。
func TestStatusCommandMatchesOnlyExactCommand(t *testing.T) {
	rt := newTrailingMentionRuntime(t, nil)
	phrase := func(text string) MessageEvent {
		return trailingMentionEvent(trailingMentionMember, textSeg(text))
	}
	for _, text := range []string{"#diana", "  #diana  ", "#Diana", "#DIANA", "\n#diana\n"} {
		if !rt.phraseCommandActive(phrase(text), text) {
			t.Fatalf("%q 应当被认成口令", text)
		}
	}
	for _, text := range []string{
		"#diana 怎么样了",
		"帮我看看 #diana",
		"#diana2",
		"##diana",
		"diana",
		"#dian",
	} {
		if rt.phraseCommandActive(phrase(text), text) {
			t.Fatalf("%q 不该被认成口令", text)
		}
	}
}

// 插件开着的时候，每条消息都会进 Handle 一次。不是口令就必须原样放过，
// 否则一开插件机器人就对所有消息回状态卡片。
func TestStatusCommandIgnoresOtherMessages(t *testing.T) {
	plugin := NewSessionCommandsPlugin()
	resp, err := plugin.Handle(context.Background(), PluginRequest{Text: "今天天气怎么样"})
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil {
		t.Fatalf("普通消息不该被接管：%#v", resp)
	}
}

func TestStatusCommandReply(t *testing.T) {
	plugin := NewSessionCommandsPlugin()
	started := time.Now().Add(-(3*24*time.Hour + 11*time.Hour + 51*time.Minute))
	reply := plugin.RunChatCommand(context.Background(), ChatCommandRequest{
		Command:   PluginCommandSpec{Name: statusCommandTrigger, Kind: PluginCommandPhrase},
		BuildInfo: BuildInfo{Version: "v0.8.68", StartedAt: started},
	})
	lines := strings.Split(reply, "\n")
	if len(lines) != 4 {
		t.Fatalf("卡片行数 = %d：%q", len(lines), reply)
	}
	if lines[0] != "Diana 状态" {
		t.Fatalf("首行 = %q", lines[0])
	}
	if lines[1] != "版本: 0.8.68" {
		t.Fatalf("版本行 = %q", lines[1])
	}
	if want := "平台: " + goruntime.GOOS + "-" + goruntime.GOARCH; lines[2] != want {
		t.Fatalf("平台行 = %q，期望 %q", lines[2], want)
	}
	if lines[3] != "运行时长: 3天 11小时 51分钟" {
		t.Fatalf("运行时长行 = %q", lines[3])
	}
}

// 没注入版本号时如实说未知，不拿源码基线或者训练记忆糊一个上去。
// v 前缀只在真的是 vX.Y.Z 时去掉。dev 这类版本串砍掉首字母就成了 ev。
func TestTrimVersionPrefix(t *testing.T) {
	cases := map[string]string{
		"v0.8.68":     "0.8.68",
		"V0.8.68":     "0.8.68",
		"v0.8.68-dev": "0.8.68-dev",
		" v1.0.0 ":    "1.0.0",
		"0.8.68":      "0.8.68",
		"dev":         "dev",
		"version":     "version",
		"v":           "v",
		"":            "",
	}
	for in, want := range cases {
		if got := trimVersionPrefix(in); got != want {
			t.Fatalf("trimVersionPrefix(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestStatusCommandReportsUnknownVersion(t *testing.T) {
	card := statusCardText(BuildInfo{}, time.Now())
	if !strings.Contains(card, "版本: 未知") {
		t.Fatalf("卡片 = %q", card)
	}
	// StartedAt 为零值时退回进程启动时刻，运行时长这一行照样有内容。
	if strings.Contains(card, "运行时长: \n") || strings.HasSuffix(card, "运行时长: ") {
		t.Fatalf("运行时长为空：%q", card)
	}
}

func TestFormatStatusUptime(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{3*24*time.Hour + 11*time.Hour + 51*time.Minute, "3天 11小时 51分钟"},
		// 中间的零也照写：格式固定，扫一眼就知道哪个数字变了。
		{2 * 24 * time.Hour, "2天 0小时 0分钟"},
		{5*time.Hour + 7*time.Minute, "5小时 7分钟"},
		{42 * time.Minute, "42分钟"},
		{30 * time.Second, "不到1分钟"},
		{-time.Hour, "不到1分钟"},
	}
	for _, tc := range cases {
		if got := formatStatusUptime(tc.in); got != tc.want {
			t.Fatalf("formatStatusUptime(%v) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// 默认开启；没有历史记录的新安装和旧版本升级都直接可用。
func TestStatusCommandPluginDefaultsToEnabled(t *testing.T) {
	manager := NewDefaultPluginManager()
	state, ok := pluginStateByID(manager.List(), sessionCommandsPluginID)
	if !ok {
		t.Fatal("插件没有注册进默认插件管理器")
	}
	if !state.Installed {
		t.Fatal("内置插件应当是装好的")
	}
	if !state.Enabled || state.Manifest.DefaultDisabled {
		t.Fatal("这个插件默认应当是开启的")
	}
	if got := SettingValues(effectivePluginSettings(state.Manifest.Settings, state.Settings)).Int(statusCommandCooldownSetting, -1); got != 5 {
		t.Fatalf("默认冷却 = %d 秒，期望 5", got)
	}

	// 库里没有它的记录时（老版本升上来就是这样），Restore 使用新的默认值。
	manager.Restore(map[string]PersistedPluginState{})
	if state, _ := pluginStateByID(manager.List(), sessionCommandsPluginID); !state.Enabled {
		t.Fatal("没有存过状态时 Restore 没有启用状态查询")
	}

	// 开关按机器人存：某个机器人明确关掉之后要记住，其他机器人继续用默认值。
	manager.Restore(map[string]PersistedPluginState{
		sessionCommandsPluginID: {Installed: true, ProfileEnabled: map[string]bool{"qq": false}, ProfileConfigMigrated: true},
	})
	if manager.EnabledWithOverrides(sessionCommandsPluginID, manager.ProfileOverrides("qq")) {
		t.Fatal("机器人关掉的状态没有被 Restore 保留")
	}
	if !manager.EnabledWithOverrides(sessionCommandsPluginID, manager.ProfileOverrides("tg")) {
		t.Fatal("一个机器人的开关串到了另一个机器人")
	}
}

// 默认开启的内置插件不受这次改动影响。
func TestBuiltInPluginsStillDefaultToEnabled(t *testing.T) {
	manager := NewDefaultPluginManager()
	manager.Restore(map[string]PersistedPluginState{})
	for _, state := range manager.List() {
		if !state.Manifest.BuiltIn || state.Manifest.DefaultDisabled {
			continue
		}
		if !state.Enabled {
			t.Fatalf("内置插件 %s 本该默认启用", state.Manifest.ID)
		}
	}
}

// 关着的时候不该被口令叫醒。
func TestStatusCommandNotTriggeredWhileDisabled(t *testing.T) {
	rt := newTrailingMentionRuntime(t, nil)
	event := trailingMentionEvent(trailingMentionMember, textSeg(statusCommandTrigger))
	if !rt.shouldHandlePlugin(event, statusCommandTrigger) {
		t.Fatal("插件默认开启，口令应当叫醒机器人")
	}
	if _, err := rt.plugins.SetEnabledForProfile(sessionCommandsPluginID, event.ProfileID, false); err != nil {
		t.Fatal(err)
	}
	if rt.shouldHandlePlugin(event, statusCommandTrigger) {
		t.Fatal("插件关闭后口令不该叫醒机器人")
	}
	if reply, handled := rt.replyPhraseCommand(context.Background(), event, statusCommandTrigger); handled {
		t.Fatalf("插件关闭后口令不该被接管：%q", reply)
	}
	other := trailingMentionEvent(trailingMentionMember, textSeg("今天天气怎么样"))
	if rt.shouldHandlePlugin(other, "今天天气怎么样") {
		t.Fatal("普通消息不该叫醒机器人")
	}
}

func TestStatusCommandCooldownIsPerConversation(t *testing.T) {
	plugin := NewSessionCommandsPlugin()
	now := time.Unix(1_700_000_000, 0)
	plugin.now = func() time.Time { return now }
	request := ChatCommandRequest{
		Command:  PluginCommandSpec{Name: statusCommandTrigger, Kind: PluginCommandPhrase},
		Event:    MessageEvent{Platform: PlatformOneBotV11, ProfileID: "qq", Kind: EventKindGroup, GroupID: "100200401"},
		Settings: SettingValues{statusCommandCooldownSetting: 5},
	}
	run := func() string { return plugin.RunChatCommand(context.Background(), request) }

	if run() == "" {
		t.Fatal("首次查询没有回复")
	}
	if reply := run(); reply != "" {
		t.Fatalf("冷却中的查询没有被静默消费：%q", reply)
	}

	request.Event.GroupID = "100200402"
	if run() == "" {
		t.Fatal("冷却串到了另一个群")
	}

	request.Event.GroupID = "100200401"
	now = now.Add(5 * time.Second)
	if run() == "" {
		t.Fatal("冷却结束后没有回复")
	}

	request.Settings[statusCommandCooldownSetting] = 0
	if run() == "" {
		t.Fatal("关闭冷却后没有立即回复")
	}
}

func pluginStateByID(states []PluginState, id string) (PluginState, bool) {
	for _, state := range states {
		if state.Manifest.ID == id {
			return state, true
		}
	}
	return PluginState{}, false
}

// 端到端：群里发一句 #diana，没有触发词也没有 @，机器人照样回一张卡片，
// 而且完全不喊模型。
func TestRuntimeStatusCommandRepliesWithoutLLM(t *testing.T) {
	manager := NewPluginManager(NewSessionCommandsPlugin())
	openStatusCommandsToAll(t, manager)
	if _, err := manager.SetEnabledForProfile(sessionCommandsPluginID, "qq", true); err != nil {
		t.Fatal(err)
	}
	channel := &recordingChannel{}
	var llmCalls atomic.Int32
	botRuntime := NewRuntime(BotConfig{ID: "qq", GroupTriggers: []string{"Diana"}, BotAccount: "42"}, channel, manager, nil, nil, nil, func() (LLMProvider, error) {
		llmCalls.Add(1)
		return &capturingLLMProvider{reply: "不应该调用"}, nil
	})
	botRuntime.SetBuildInfo(BuildInfo{
		Version:   "v0.8.68",
		BuildType: "release",
		StartedAt: time.Now().Add(-(3*24*time.Hour + 11*time.Hour + 51*time.Minute)),
	})

	event := MessageEvent{
		Kind:        EventKindGroup,
		Platform:    PlatformOneBotV11,
		ProfileID:   "qq",
		SelfID:      "42",
		GroupID:     "123456",
		UserID:      "10001",
		MessageID:   "status-1",
		SenderLevel: 40, SenderLevelLabel: "LV40",
		RawMessage: statusCommandTrigger,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": statusCommandTrigger}}},
	}
	if err := botRuntime.HandleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool {
		return len(channel.sentSnapshot()) > 0
	})
	if got := llmCalls.Load(); got != 0 {
		t.Fatalf("状态卡片不该经过模型，llm calls = %d", got)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("发送次数 = %d：%#v", len(sent), sent)
	}
	if !strings.Contains(sent[0].Text, "版本: 0.8.68") || !strings.Contains(sent[0].Text, "运行时长: 3天 11小时 51分钟") {
		t.Fatalf("回复内容 = %q", sent[0].Text)
	}

	// 同一群立即再查会命中冷却：口令已经被插件处理，但没有空消息，也不转给模型。
	event.MessageID = "status-2"
	if reply, handled := botRuntime.replyPhraseCommand(context.Background(), event, statusCommandTrigger); !handled || reply != "" {
		t.Fatalf("冷却中的口令 reply=%q handled=%t", reply, handled)
	}
	if got := llmCalls.Load(); got != 0 {
		t.Fatalf("冷却中的状态口令不该触发模型，llm calls = %d", got)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 {
		t.Fatalf("冷却中额外发送了消息：%#v", sent)
	}
}

// 开着「换行分条」时卡片也整条发：标题行「Diana 状态」不像列表项，曾被单独拆成一条。
func TestRuntimeStatusCommandSendsCardAsOneMessageWithLineSplit(t *testing.T) {
	manager := NewPluginManager(NewSessionCommandsPlugin())
	openStatusCommandsToAll(t, manager)
	if _, err := manager.SetEnabledForProfile(sessionCommandsPluginID, "qq", true); err != nil {
		t.Fatal(err)
	}
	channel := &recordingChannel{}
	cfg := BotConfig{ID: "qq", GroupTriggers: []string{"Diana"}, BotAccount: "42", ReplyLineSplitEnabled: boolPointer(true)}
	botRuntime := NewRuntime(cfg, channel, manager, nil, nil, nil, func() (LLMProvider, error) {
		return &capturingLLMProvider{reply: "不应该调用"}, nil
	})
	botRuntime.SetBuildInfo(BuildInfo{Version: "v0.9.1", StartedAt: time.Now().Add(-time.Hour)})
	event := MessageEvent{
		Kind: EventKindGroup, Platform: PlatformOneBotV11, ProfileID: "qq", SelfID: "42",
		GroupID: "123456", UserID: "10001", MessageID: "status-split",
		RawMessage: statusCommandTrigger,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": statusCommandTrigger}}},
	}
	if err := botRuntime.HandleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool {
		return len(channel.sentSnapshot()) > 0
	})
	sent := channel.sentSnapshot()
	if len(sent) != 1 || !strings.HasPrefix(sent[0].Text, "Diana 状态\n版本: 0.9.1\n平台: ") {
		t.Fatalf("状态卡片应整条发出：%#v", sent)
	}
}

// 插件关着的时候，#diana 就是一条普通的、没有触发词的群消息：不发任何东西，
// 走的路径也和随便一句闲聊完全一样。
//
// 这里拿一条普通消息当对照，而不是直接断言「模型调用 0 次」——没触发词的群消息
// 本来就会过一次主动回复判断，那是既有行为，跟这个插件无关。断言两者相等才说明
// 插件关着时确实什么都没多做。
func TestRuntimeStatusCommandSilentWhileDisabled(t *testing.T) {
	run := func(text string) (sent int, llmCalls int32) {
		manager := NewPluginManager(NewSessionCommandsPlugin())
		openStatusCommandsToAll(t, manager)
		if _, err := manager.SetEnabledForProfile(sessionCommandsPluginID, "qq", false); err != nil {
			t.Fatal(err)
		}
		channel := &recordingChannel{}
		var calls atomic.Int32
		botRuntime := NewRuntime(BotConfig{ID: "qq", GroupTriggers: []string{"Diana"}, BotAccount: "42"}, channel, manager, nil, nil, nil, func() (LLMProvider, error) {
			calls.Add(1)
			return &capturingLLMProvider{reply: "不应该发出来"}, nil
		})
		event := MessageEvent{
			Kind:        EventKindGroup,
			SelfID:      "42",
			GroupID:     "123456",
			UserID:      "10001",
			MessageID:   "status-2",
			SenderLevel: 40, SenderLevelLabel: "LV40",
			RawMessage: text,
			Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
		}
		if err := botRuntime.HandleEvent(context.Background(), event); err != nil {
			t.Fatal(err)
		}
		return len(channel.sentSnapshot()), calls.Load()
	}

	commandSent, commandCalls := run(statusCommandTrigger)
	if commandSent != 0 {
		t.Fatalf("插件关着还发了 %d 条消息", commandSent)
	}
	controlSent, controlCalls := run("今天天气怎么样")
	if commandSent != controlSent || commandCalls != controlCalls {
		t.Fatalf("关着的口令和普通消息走了不同的路径：口令 sent=%d llm=%d，对照 sent=%d llm=%d",
			commandSent, commandCalls, controlSent, controlCalls)
	}
}

// 发送前审核（账号安全、空转、私聊收尾）默认会给每条要发出去的回复过一次模型。
// #diana 回的是本地拼出来的固定卡片，不该为它付这一次调用。
func TestRuntimeStatusCommandSkipsReplyAuditModelCall(t *testing.T) {
	manager := NewPluginManager(NewSessionCommandsPlugin())
	openStatusCommandsToAll(t, manager)
	if _, err := manager.SetEnabledForProfile(sessionCommandsPluginID, "qq", true); err != nil {
		t.Fatal(err)
	}
	channel := &recordingChannel{}
	var llmCalls atomic.Int32
	cfg := BotConfig{ID: "qq", GroupTriggers: []string{"Diana"}, BotAccount: "42"}
	botRuntime := NewRuntime(cfg, channel, manager, nil, nil, nil, func() (LLMProvider, error) {
		llmCalls.Add(1)
		return &capturingLLMProvider{reply: `{"allow":true}`}, nil
	})

	event := MessageEvent{
		Kind:        EventKindGroup,
		SelfID:      "42",
		GroupID:     "123456",
		UserID:      "10001",
		MessageID:   "status-audit-1",
		SenderLevel: 40, SenderLevelLabel: "LV40",
		RawMessage: statusCommandTrigger,
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": statusCommandTrigger}}},
	}
	if err := botRuntime.HandleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool {
		return len(channel.sentSnapshot()) > 0
	})
	if got := llmCalls.Load(); got != 0 {
		t.Fatalf("#diana 不该触发任何模型调用，llm calls = %d", got)
	}
	if sent := channel.sentSnapshot(); len(sent) != 1 || !strings.Contains(sent[0].Text, "Diana 状态") {
		t.Fatalf("回复 = %#v", sent)
	}
}

// openStatusCommandsToAll 把状态查询的可用范围放开给所有人：默认仅主人和管理员，
// 以群成员身份发 #diana、/status 的用例要先调它。
func openStatusCommandsToAll(t *testing.T, manager *PluginManager) {
	t.Helper()
	if _, err := manager.UpdateSettings(sessionCommandsPluginID, map[string]any{commandAudienceSettingKey: CommandAudienceAll}); err != nil {
		t.Fatal(err)
	}
}

// 默认只有主人和管理员能用：群成员发口令当普通消息，发 /status 回权限不足；/help 也不标「群成员可用」。
func TestStatusCommandsDefaultToManagersOnly(t *testing.T) {
	rt := newChatCommandRuntime(t)
	member := trailingMentionEvent(trailingMentionMember, textSeg(statusCommandTrigger))
	member.ProfileID = "onebot-commands"
	if rt.phraseCommandActive(member, statusCommandTrigger) {
		t.Fatal("默认群成员发口令不该触发")
	}
	owner := trailingMentionEvent(trailingMentionOwnerID, textSeg(statusCommandTrigger))
	owner.ProfileID = "onebot-commands"
	if !rt.phraseCommandActive(owner, statusCommandTrigger) {
		t.Fatal("主人发口令应当触发")
	}
	if help := rt.renderSlashHelp(owner); strings.Contains(help, "/status：查看运行状态、当前模型、缓存命中率与上下文占用（群成员可用）") {
		t.Fatalf("默认 /status 不该标群成员可用：\n%s", help)
	}
	openStatusCommandsToAll(t, rt.plugins)
	if !rt.phraseCommandActive(member, statusCommandTrigger) {
		t.Fatal("放开给所有人后群成员发口令应当触发")
	}
}

// 自定义触发词：换了以后认新词、不再认 #diana，/help 跟着显示；清空恢复 #diana。
func TestStatusCommandCustomTrigger(t *testing.T) {
	rt := newChatCommandRuntime(t)
	event := func(text string) MessageEvent {
		ev := trailingMentionEvent(trailingMentionOwnerID, textSeg(text))
		ev.ProfileID = "onebot-commands"
		return ev
	}
	if _, err := rt.plugins.UpdateSettings(sessionCommandsPluginID, map[string]any{statusCommandPhraseSetting: " #小D "}); err != nil {
		t.Fatal(err)
	}
	if !rt.phraseCommandActive(event("#小d"), "#小d") {
		t.Fatal("自定义触发词应当被认成口令（不区分大小写）")
	}
	if rt.phraseCommandActive(event(statusCommandTrigger), statusCommandTrigger) {
		t.Fatal("换了触发词后 #diana 不该再触发")
	}
	reply, handled := rt.replyPhraseCommand(context.Background(), event("#小D"), "#小D")
	if !handled || !strings.Contains(reply, "Diana 状态") {
		t.Fatalf("自定义触发词 reply=%q handled=%v", reply, handled)
	}
	if help := rt.renderSlashHelp(event("/help")); !strings.Contains(help, "- #小D：") {
		t.Fatalf("/help 应当显示自定义触发词：\n%s", help)
	}

	if _, err := rt.plugins.UpdateSettings(sessionCommandsPluginID, map[string]any{statusCommandPhraseSetting: ""}); err != nil {
		t.Fatal(err)
	}
	if !rt.phraseCommandActive(event(statusCommandTrigger), statusCommandTrigger) {
		t.Fatal("清空触发词后应当恢复 #diana")
	}
}

// 指令回复带上当前口令，Telegram 据此把 #diana 标成等宽，不让客户端识别成话题标签。
func TestSlashReplyMarksCommandPhrasesAsCode(t *testing.T) {
	rt := newChatCommandRuntime(t)
	channel := rt.channel.(*recordingChannel)
	if _, err := rt.plugins.UpdateSettings(sessionCommandsPluginID, map[string]any{statusCommandPhraseSetting: "#小D"}); err != nil {
		t.Fatal(err)
	}
	event := ownerCommandEvent("/help")
	if _, err := rt.replyTo(context.Background(), event, PlainText(event.Segments)); err != nil {
		t.Fatal(err)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 || !sent[0].LiteralText || len(sent[0].LiteralCode) != 1 || sent[0].LiteralCode[0] != "#小D" {
		t.Fatalf("sent = %#v", sent)
	}
	if !strings.Contains(sent[0].Text, "- #小D：") {
		t.Fatalf("/help = %q", sent[0].Text)
	}
}
