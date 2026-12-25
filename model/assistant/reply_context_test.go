// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestBuildReplyContextOrder(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.SystemPrompt = "测试人设"
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", MessageID: "m2", SenderName: "甲", RawMessage: "本轮问题"}
	event.imageContextNotice = "来源图已失效"
	history := []MessageEvent{{Kind: EventKindGroup, GroupID: event.GroupID, UserID: "2002", MessageID: "m1", SenderName: "乙", RawMessage: "先前发言"}}
	registry := agent.NewToolRegistry()
	defer registry.Close()
	in := replyContextInput{
		cfg: cfg, text: event.RawMessage, registry: registry, history: history, chatHistory: history,
		plugins: []PluginResponse{{Context: "测试插件内容"}},
		preload: &promptContextPreload{
			memoryEntityIndex: "测试实体索引",
			worldBookContext:  "测试世界书",
			memoryCueContext:  "临时记忆线索",
			forwardedOpinion:  "临时核对结果",
			sessionThread:     "测试会话便签",
		},
	}
	out, err := r.buildReplyContext(context.Background(), event, &in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"测试人设", "先前发言", "测试实体索引", "测试插件内容", "测试世界书", "临时记忆线索", "临时核对结果", "测试会话便签", "<calendar>", event.RawMessage}
	var got []string
	breakpoints := 0
	for _, m := range out.messages {
		if strings.Contains(m.Content, event.RawMessage) && strings.Count(m.Content, event.imageContextNotice) != 1 {
			t.Errorf("media notice missing or duplicated: %q", m.Content)
		}
		if m.CacheBreakpoint {
			breakpoints++
			// 索引块排在历史之后、断点之前：断点标在稳定区最后一条上。
			if !strings.Contains(m.Content, "测试实体索引") {
				t.Errorf("cache breakpoint outside stable region: %q", m.Content)
			}
		}
		for _, part := range want {
			if !strings.Contains(m.Content, part) {
				continue
			}
			got = append(got, part)
			if m.Transient != (part == "临时记忆线索" || part == "临时核对结果" || part == "测试会话便签" || part == "<calendar>") {
				t.Errorf("wrong transient flag for %q", part)
			}
		}
	}
	if breakpoints != 1 || !slices.Equal(got, want) {
		t.Fatalf("breakpoints = %d, got %q, want %q", breakpoints, got, want)
	}
}

func TestBuildReplyContextAuthoritativePlugin(t *testing.T) {
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001", MessageID: "m2", RawMessage: "本轮问题"}
	event.imageContextNotice = "来源图已失效"
	history := []MessageEvent{{Kind: EventKindGroup, GroupID: event.GroupID, UserID: "2002", MessageID: "m1", RawMessage: "不应进入的普通历史"}}
	in := replyContextInput{
		cfg: cfg, text: event.RawMessage, history: history, chatHistory: history,
		plugins: []PluginResponse{{RecallDisclosure: true, Context: "插件提供的原文"}},
	}
	out, err := r.buildReplyContext(context.Background(), event, &in)
	if err != nil {
		t.Fatal(err)
	}
	facts, current := 0, 0
	for _, m := range out.messages {
		if strings.Contains(m.Content, event.RawMessage) && strings.Count(m.Content, event.imageContextNotice) != 1 {
			t.Errorf("media notice missing or duplicated: %q", m.Content)
		}
		if m.CacheBreakpoint || strings.Contains(m.Content, history[0].RawMessage) || strings.Contains(m.Content, "<calendar>") {
			t.Fatalf("unexpected chat history or gateway context: %q", m.Content)
		}
		if strings.Contains(m.Content, in.plugins[0].Context) {
			facts++
		}
		if strings.Contains(m.Content, event.RawMessage) {
			current++
		}
	}
	if facts != 1 || current != 1 || out.dependencyIndex != -1 {
		t.Fatalf("facts=%d, current=%d, dependency=%d", facts, current, out.dependencyIndex)
	}
}

func TestReplyContextPendingHistoryPhoto(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		always, text, cached, hidden bool
	}{
		{name: "vision on demand"},
		{name: "vision always", always: true},
		{name: "text on demand", text: true},
		{name: "text always", text: true, always: true},
		{name: "existing description", cached: true},
		{name: "outside active history", hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultBotConfig()
			cfg.AutoImageDescription = boolPointer(tc.always)
			provider := &scriptedReplyProvider{description: "绿色界面上写着示例标题"}
			r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			// 缺描述的用例不接缓存库，避免后台识图抢在渲染历史前写入描述。
			// 文字模式仍要在本轮拿到描述，视觉模式仍要把原图交给主模型。
			path, hash := writeRecallImageFixture(t)
			photo := photoEvent("m_photo", "1001", 1000)
			photo.Segments[0].Data = map[string]string{"cached_file": path, imageContentSHA256Key: hash}
			if tc.cached {
				store := newRecallImageTestStore()
				if err := store.SaveImageDescription(context.Background(), ImageDescriptionRecord{ContentSHA256: hash, Description: "已有描述", Version: recallImageDescriptionVersion}); err != nil {
					t.Fatal(err)
				}
				r.SetMessageHistoryStore(store)
			}
			event := textEvent("m_current", "1002", "那个是什么", 1216)
			h := []MessageEvent{photo, textEvent("m_other", "1001", "这个功能好用", 1100)}
			ctx := context.Background()
			if tc.text {
				ctx = withImageTextMode(ctx, r, event)
			}
			registry := agent.NewToolRegistry()
			defer registry.Close()
			in := replyContextInput{cfg: cfg, text: event.RawMessage, registry: registry, history: h, chatHistory: h, preload: &promptContextPreload{}}
			if tc.hidden {
				in.chatHistory = h[1:]
			}
			out, err := r.buildReplyContext(ctx, event, &in)
			if err != nil {
				t.Fatal(err)
			}
			if tc.cached && !requestMessagesContain(out.messages, "已有描述") {
				t.Fatal("未复用已有的图片描述")
			}
			if tc.hidden || tc.cached {
				if out.dependency != nil {
					t.Fatal("重复加载已描述或不在本轮历史里的图片")
				}
				return
			}
			if out.dependency == nil || dependencyIDs(out.dependency.images) != "m_photo#0" {
				t.Fatal("没有补上跨发言者的历史图片")
			}
			turn := r.transcriptContext("test", out.event, cfg, out.messages)
			body := requestText(llm.GenerateRequest{Messages: turn.messages})
			// 图紧跟自己那条消息，占位换成「原图附在这条后面」或当场写好的描述，
			// 否则模型同时看到图和占位会自相矛盾。
			assertOrder(t, flattenTurn(turn.messages), "message_id=m_photo", "这个功能好用", "那个是什么")
			if strings.Contains(body, historyImageDescriptionPending) {
				t.Fatal("图已经给了，历史行还挂着占位")
			}
			if slices.ContainsFunc(turn.messages, llmMessageHasImagePart) == tc.text || strings.Contains(body, provider.description) != tc.text {
				t.Fatalf("图片交付方式错误 text=%t", tc.text)
			}
		})
	}
}

// 不给旧图写描述时占位一直在。原图只补机器人上次发言之后的，否则同一个人的旧图每次回复
// 都会重发；短窗口内刚发的图不受影响，附了原图也不再另外排识图。
func TestReplyContextUndescribedPhotoIsAttachedOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		at        int64
		botSpoke  bool
		always    bool
		attached  bool
		described bool
	}{
		{name: "older photo nobody answered", at: 1000, attached: true},
		{name: "older photo before the last bot reply", at: 1000, botSpoke: true},
		{name: "recent photo before the last bot reply", at: 1150, botSpoke: true, attached: true},
		{name: "always describe keeps filling placeholders", at: 1000, botSpoke: true, always: true, attached: true, described: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultBotConfig()
			cfg.BotAccount = "bot"
			cfg.AutoImageDescription = boolPointer(tc.always)
			r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), imageInputModeTestStoreWith("text", "image"), nil, nil, nil)
			r.SetMessageHistoryStore(newRecallImageTestStore())
			// 只看有没有入队，不启动识图协程。
			r.historyImageDescWorker = true
			path, hash := writeRecallImageFixture(t)
			photo := photoEvent("m_photo", "1001", tc.at)
			photo.Segments[0].Data = map[string]string{"cached_file": path, imageContentSHA256Key: hash}
			h := []MessageEvent{photo}
			if tc.botSpoke {
				h = append(h, botTextEvent("m_bot", tc.at+5))
			}
			h = append(h, textEvent("m_other", "1002", "这个功能好用", tc.at+10))
			event := textEvent("m_current", "1001", "那个是什么", 1216)
			registry := agent.NewToolRegistry()
			defer registry.Close()
			in := replyContextInput{cfg: cfg, text: event.RawMessage, registry: registry, history: h, chatHistory: h, preload: &promptContextPreload{}}
			out, err := r.buildReplyContext(context.Background(), event, &in)
			if err != nil {
				t.Fatal(err)
			}
			if got := out.dependency != nil; got != tc.attached {
				t.Fatalf("attached=%t, want %t", got, tc.attached)
			}
			if tc.attached && !out.dependency.pendingSources {
				t.Fatal("附了原图却没说明历史行里的占位以这里为准")
			}
			if got := queuedImageHashes(r) != ""; got != tc.described {
				t.Fatalf("queued for description=%t, want %t", got, tc.described)
			}
		})
	}
}

func TestReplyContextSupplementUsesAvailableImageNotes(t *testing.T) {
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newRecallImageTestStore()
	r.SetMessageHistoryStore(store)
	path, hash := writeRecallImageFixture(t)
	photo := photoEvent("m_photo", "1001", 1000)
	photo.Segments[0].Data = map[string]string{"cached_file": path, imageContentSHA256Key: hash}
	event := textEvent("m_question", "1001", "这是什么", 1003)
	event.backlogTurn = []proactiveReplyCandidate{{Event: photo}}
	ctx := withInboundReplyTurnContext(context.Background(), event)
	notes := r.lookupImageNotes(ctx, event)
	if notes == nil || notes(ctx) != "" {
		t.Fatal("不应凭空补图像描述")
	}
	const desc = "横幅上写着示例二字"
	if err := store.SaveImageDescription(ctx, ImageDescriptionRecord{ContentSHA256: hash, Description: desc, Version: recallImageDescriptionVersion}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(ctx), desc) {
		t.Fatal("未读到迟到的识图结果")
	}
	turn, _ := r.replyTurnMessages(ctx, event, &replyContextInput{cfg: cfg}, event.backlogTurn, false)
	if len(turn) != 1 || !llmMessageHasImagePart(turn[0]) || !strings.Contains(llmMessageText(turn[0]), desc) {
		t.Fatal("同轮补充没有同时保留图片和现成的描述")
	}
	if r.lookupImageNotes(withImageTextMode(ctx, r, event), event) != nil {
		t.Fatal("文字模式不应再重复补描述")
	}
}

func TestReplyTurnImagesFollowMessageTimes(t *testing.T) {
	cfg := DefaultBotConfig()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	photo := func(id string, at int64, width int) MessageEvent {
		e := editSourceImage(id, testImageDataURL(t, width, 32))
		e.Time = at
		return e
	}
	early, current, late := photo("m_1", 1000, 32), photo("m_2", 1009, 40), photo("m_3", 1012, 48)
	same := photo("m_same", current.Time, 52)
	current.backlogTurn = []proactiveReplyCandidate{{Event: late}, {Event: early}, {Event: same}}
	ctx := withInboundReplyTurnContext(t.Context(), current)
	in := &replyContextInput{cfg: cfg, text: "这是什么"}
	turn, rendered := r.replyTurnMessages(ctx, current, in, current.backlogTurn, false)
	trigger, _, err := r.currentReplyMessage(ctx, in, &replyContext{event: current}, true, &semanticReferenceContext{}, rendered, turn)
	if err != nil {
		t.Fatal(err)
	}
	build := buildTranscriptContext(append(turn, trigger), transcriptOwnLine, nil, 1, transcriptBudget(BotConfig{}))
	human := build.messages[len(build.messages)-1]
	if !slices.ContainsFunc(build.turn.pending, func(line transcriptLine) bool { return line.key == "user:"+messageHistoryDedupeKey(current) }) {
		t.Fatalf("lost trigger: %v", build.turn.pending)
	}
	events := []MessageEvent{early, current, same, late}
	if len(human.Parts) != 1+2*len(events) {
		t.Fatalf("got %d parts, expected text and %d labeled images", len(human.Parts), len(events))
	}
	prev := -1
	for i, event := range events {
		label := currentImageTag(event.MessageID, event.Segments[0])
		pos := strings.Index(human.Content, label)
		wantLabel := "按发送顺序，第" + itoa(i+1) + "张图：" + label
		if pos <= prev || strings.Count(human.Content, label) != 1 || human.Parts[1+2*i].Text != wantLabel || human.Parts[2+2*i].ImageURL != event.Segments[0].Data["url"] {
			t.Fatalf("wrong text, label or pixels at %d (%s): %s", i, label, human.Content)
		}
		prev = pos
	}
}
