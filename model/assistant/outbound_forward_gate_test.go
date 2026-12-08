// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"errors"
	"strings"
	"testing"
)

// 截图里那张卡片：正文是站外搬来的，发帖人昵称本身就带着违禁词。
// 抽取要把两样都拿到，否则审核看到的只是半张卡。
func TestForwardNodeAuditTextCoversNameAndBody(t *testing.T) {
	nodes := buildCustomForwardNodes([]OutgoingMessage{
		{
			ForwardName: "8964天安门椒盐菠萝",
			Text:        "测试\n含1050mg普瑞巴林的尿",
		},
		{
			ForwardName: "Diana",
			Text:        "识别：小蓝鸟学习版",
		},
	}, "Diana", "10001")

	text := forwardNodeAuditText(nodes)
	for _, want := range []string{"8964天安门椒盐菠萝", "含1050mg普瑞巴林的尿", "识别：小蓝鸟学习版"} {
		if !strings.Contains(text, want) {
			t.Errorf("审核文本漏了 %q：\n%s", want, text)
		}
	}
}

// 纯图片、纯视频的卡片没有文字可审，不该白跑一次模型。
func TestForwardNodeAuditTextEmptyForMediaOnly(t *testing.T) {
	nodes := buildCustomForwardNodes([]OutgoingMessage{
		{ForwardName: "", ImageURLs: []string{"https://example.com/a.jpg"}},
	}, "", "10001")
	if len(nodes) == 0 {
		t.Skip("没有构造出节点")
	}
	// 昵称退回默认的 Diana，正文为空——只有机器人自己的名字不构成要审的内容。
	text := forwardNodeAuditText(nodes)
	if strings.Contains(text, "http") {
		t.Fatalf("图片地址不该进审核文本：%s", text)
	}
}

// 按 message_id 引用的节点（sendForwardMessageIDNodes 造的）没有 data.content，
// 抽取不能因此崩掉，也不该编出文字来。
func TestForwardNodeAuditTextHandlesMessageIDNodes(t *testing.T) {
	nodes := []map[string]any{
		{"type": "node", "data": map[string]any{"id": "12345678"}},
	}
	if text := forwardNodeAuditText(nodes); text != "" {
		t.Fatalf("引用式节点没有可审文字，实际拿到 %q", text)
	}
}

// content 从 JSON 里回来时是 []any 而不是 []map[string]any，两种都要认。
func TestForwardNodeAuditTextAcceptsGenericContentSlice(t *testing.T) {
	nodes := []map[string]any{
		{"type": "node", "data": map[string]any{
			"name": "路人",
			"content": []any{
				map[string]any{"type": "text", "data": map[string]any{"text": "站外正文"}},
				map[string]any{"type": "image", "data": map[string]any{"file": "a.jpg"}},
			},
		}},
	}
	text := forwardNodeAuditText(nodes)
	if !strings.Contains(text, "路人") || !strings.Contains(text, "站外正文") {
		t.Fatalf("[]any 形式的 content 没抽出来：%q", text)
	}
	if strings.Contains(text, "a.jpg") {
		t.Fatalf("图片文件名不该进审核文本：%q", text)
	}
}

// 没有内容就直接返回，不碰模型——nil runtime 都不该崩。
func TestAuditForwardNodesSafetySkipsEmpty(t *testing.T) {
	runtime := carryoverRuntime()
	if err := runtime.auditForwardNodesSafety(t.Context(), MessageEvent{}, nil); err != nil {
		t.Fatalf("空节点不该报错：%v", err)
	}
	nodes := []map[string]any{{"type": "node", "data": map[string]any{"id": "12345678"}}}
	if err := runtime.auditForwardNodesSafety(t.Context(), MessageEvent{}, nodes); err != nil {
		t.Fatalf("无文字节点不该报错：%v", err)
	}
}

// 卡片审出问题就不发。这条走的是真的发送入口，不是直接调审核函数——
// 原来的缺口正是「审核函数本身没错，只是这条路上没人调它」。
func TestSendForwardNodesBlocksUnsafeCard(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_risk":"politics"}`}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "100200301", UserID: "100200711"}
	nodes := buildCustomForwardNodes([]OutgoingMessage{
		{ForwardName: "8964天安门椒盐菠萝", Text: "站外正文"},
	}, "Diana", "42")

	_, err := runtime.sendForwardNodesWithResult(t.Context(), event, nodes)
	if err == nil {
		t.Fatal("审出涉政内容的卡片不该发出去")
	}
	if len(provider.requests) != 1 {
		t.Fatalf("同一张卡片只该审一次，实际 %d 次", len(provider.requests))
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("被拦下的卡片不该有任何投递：%#v", sent)
	}
}

// 账号安全审核关闭时，转发卡片不再额外调用审核模型；主人、未开私聊审核的私聊同样跳过；
// 群级显式开启覆盖时照旧审。
func TestSendForwardNodesFollowsSafetyAuditSwitch(t *testing.T) {
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_risk":"politics"}`}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", OwnerID: "10001"}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	groupEvent := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "100200301", UserID: "100200711"}
	nodes := buildCustomForwardNodes([]OutgoingMessage{
		{ForwardName: "路人", Text: "站外正文"},
	}, "Diana", "42")

	// 默认关闭账号安全审核时直接放行，不调模型。
	if _, err := runtime.sendForwardNodesWithResult(t.Context(), groupEvent, nodes); err != nil {
		t.Fatalf("默认关闭安全审核时卡片不该被拦：%v", err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("默认关闭安全审核时不该调审核模型：%d 次", len(provider.requests))
	}

	// 群级显式开启覆盖时照审并拦下。
	runtime.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"100200301": {GroupID: "100200301", ReplyAccountSafetyAuditEnabled: boolPointer(true)},
	}})
	if _, err := runtime.sendForwardNodesWithResult(t.Context(), groupEvent, nodes); err == nil {
		t.Fatal("群级显式开启安全审核时应拦截不安全卡片")
	}
	if len(provider.requests) != 1 {
		t.Fatalf("群级开启覆盖时应调用 1 次审核模型，实际 %d 次", len(provider.requests))
	}

	// 即使群级开启，主人触发也不审。
	provider.requests = nil
	ownerEvent := groupEvent
	ownerEvent.UserID = "10001"
	if err := runtime.auditForwardNodesSafety(t.Context(), ownerEvent, nodes); err != nil {
		t.Fatalf("主人触发的转发卡片不该审：%v", err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("主人触发的转发卡片不该调模型：%d 次", len(provider.requests))
	}
}

// 审核挂掉时放行，和 auditReplyAccountSafety 的既有取舍一致。
func TestSendForwardNodesFailsOpenWhenAuditBreaks(t *testing.T) {
	provider := &qualityTestProvider{reply: "not json at all"}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ReplySafetyMasterEnabled: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "100200301", UserID: "100200711"}
	nodes := buildCustomForwardNodes([]OutgoingMessage{{ForwardName: "路人", Text: "站外正文"}}, "Diana", "42")

	if err := runtime.auditForwardNodesSafety(t.Context(), event, nodes); err != nil {
		t.Fatalf("审核读不出结果时该放行：%v", err)
	}
}

// 长回复走合并转发卡片，审核开启且卡片审核拦下后不能退回逐条发送：逐条发的是被拦下的
// 同一段文字，而那条路不再审核。
func TestSendDecoratedDoesNotFallBackToChunksAfterUnsafeCard(t *testing.T) {
	withFastSendTiming(t)
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_risk":"politics"}`}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ForwardReplyThreshold: 10, ReplySafetyMasterEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "100200301", UserID: "100200711"}
	reply := "第一段很长的回复内容" + notificationSplitMarker + "第二段很长的回复内容" + notificationSplitMarker + "第三段很长的回复内容"

	_, err := runtime.sendDecorated(t.Context(), event, reply, outboundDecoration{})
	var safetyErr *replyAccountSafetyRejectedError
	if !errors.As(err, &safetyErr) {
		t.Fatalf("卡片被账号安全拦下时要把拦截原样交回，实际：%v", err)
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("被拦下的回复不该改成逐条发出去：%#v", sent)
	}
}

// 回复链路已经审过账号安全的这段话，改成合并转发时卡片不再审第二遍。
func TestSendDecoratedForwardReplyAuditedOnce(t *testing.T) {
	withFastSendTiming(t)
	provider := &qualityTestProvider{reply: `{"send_confidence":0.99,"reason":"ok","account_safe":false,"account_risk":"politics"}`}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42", ForwardReplyThreshold: 10, ReplySafetyMasterEnabled: boolPointer(true)}, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "30003", UserID: "10001"}
	reply := "第一段很长的回复内容" + notificationSplitMarker + "第二段很长的回复内容" + notificationSplitMarker + "第三段很长的回复内容"

	ctx := withReplyAccountSafetyAudited(t.Context(), reply)
	if _, err := runtime.sendDecorated(ctx, event, reply, outboundDecoration{}); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 0 {
		t.Fatalf("审过的回复发卡片时不该再审，实际审了 %d 次", len(provider.requests))
	}
	channel.mu.Lock()
	cards := recordedCallsByAction(channel.calls, "send_group_forward_msg")
	channel.mu.Unlock()
	if len(cards) != 1 {
		t.Fatalf("回复应以一张转发卡片发出，实际 %d 张", len(cards))
	}

	// 审过的是另一段话时照审：标记只认原文。
	provider.requests = nil
	if _, err := runtime.sendDecorated(ctx, event, reply+notificationSplitMarker+"又补了一段", outboundDecoration{}); err == nil {
		t.Fatal("没审过的文字应在卡片这道被拦下")
	}
	if len(provider.requests) != 1 {
		t.Fatalf("没审过的文字卡片该审一次，实际 %d 次", len(provider.requests))
	}
}

// 聊天回复改发合并转发卡片时，卡片里的节点和不走卡片时逐条发出的气泡一一对应。
// 之前卡片另用一套分法（关掉换行分条）：按聊天分条切出好几条触发了转发，卡片里
// 却只剩一个节点。
func TestSendDecoratedForwardNodesMatchChatBubbles(t *testing.T) {
	withFastSendTiming(t)
	channel := &recordingChannel{}
	cfg := BotConfig{BotAccount: "42", ForwardReplyEnabled: boolPointer(true), ForwardReplyThreshold: 0, ForwardReplyChunkThreshold: 2}
	runtime := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, GroupID: "30003", UserID: "10001"}
	reply := "第一句话\n第二句话\n第三句话\n第四句话"

	bubbles := splitEventChatReply(reply, runtime.effectiveConfigForEvent(event), event)
	if len(bubbles) != 4 {
		t.Fatalf("前提：聊天分条应切成 4 条，实际 %q", bubbles)
	}
	ctx := withReplyAccountSafetyAudited(t.Context(), reply)
	if _, err := runtime.sendDecorated(ctx, event, reply, outboundDecoration{}); err != nil {
		t.Fatal(err)
	}
	channel.mu.Lock()
	cards := recordedCallsByAction(channel.calls, "send_group_forward_msg")
	channel.mu.Unlock()
	if len(cards) != 1 {
		t.Fatalf("回复应以一张转发卡片发出，实际 %d 张", len(cards))
	}
	nodes, _ := cards[0].params["messages"].([]map[string]any)
	if len(nodes) != len(bubbles) {
		t.Fatalf("卡片节点数 %d 应等于聊天分条数 %d", len(nodes), len(bubbles))
	}
	for i, node := range nodes {
		data, _ := node["data"].(map[string]any)
		if got := forwardNodeContentText(data["content"]); strings.TrimSpace(got) != bubbles[i] {
			t.Fatalf("第 %d 个节点 %q，应为 %q", i, got, bubbles[i])
		}
	}
}
