// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/applog"
)

// forwardTimeoutChannel 让打包发送在真实投递结果未知的情况下超时。
type forwardTimeoutChannel struct {
	*recordingChannel
}

func (c *forwardTimeoutChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	if action == "send_group_forward_msg" {
		return nil, context.DeadlineExceeded
	}
	return c.recordingChannel.CallAPI(ctx, action, params)
}

func resolverForwardTestResponse() PluginResponse {
	return PluginResponse{
		Handled: true,
		Reply:   "某站图集 · 标题",
		Forward: true,
		ForwardMessages: []OutgoingMessage{
			{Text: "某站图集 · 标题"},
			{ImageURLs: []string{"https://example.com/1.jpg"}},
			{ImageURLs: []string{"https://example.com/2.jpg"}},
		},
		ImageURLs: []string{"https://example.com/1.jpg", "https://example.com/2.jpg"},
	}
}

func resolverForwardChannel() *recordingChannel {
	return &recordingChannel{apiResponses: map[string]map[string]any{
		"send_private_msg":       {"message_id": 90001},
		"send_group_forward_msg": {"message_id": 90100},
		"send_group_msg":         {"message_id": 90200},
	}}
}

// 入站事件因为后续步骤失败整条重跑时，已经送达的合并转发不能再发第二遍——
// 线上表现就是同一个图集被连发两份。
func TestResolverForwardIsNotResentOnInboundReplay(t *testing.T) {
	channel := resolverForwardChannel()
	store := &memoryInboundEventStore{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetInboundEventStore(store)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()
	cfg := runtime.effectiveConfigForEvent(event)
	ctx := withOutboundTurn(context.Background(), "turn-1")

	if err := runtime.sendForwardPluginResponse(ctx, event, resp, cfg); err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	if countRecordingCalls(channel, "send_group_forward_msg") == 0 {
		t.Fatal("merged forward was never sent")
	}
	// 断言与投递机制无关：重跑不该产生任何新的「发送」调用，无论合并转发内部
	// 走的是自定义节点还是暂存 message_id。只数发送类动作，把写回历史时的
	// get_msg 这类读调用排除在外。
	firstSends := countRecordingSends(channel)

	// 模拟整条事件重跑：同一个 turn 重新建立处理上下文（步骤序号从头计数）、
	// 相同内容再走一遍。
	ctx = withOutboundTurn(context.Background(), "turn-1")
	if err := runtime.sendForwardPluginResponse(ctx, event, resp, cfg); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if got := countRecordingSends(channel); got != firstSends {
		t.Fatalf("replay produced %d extra outbound sends (%d -> %d)", got-firstSends, firstSends, got)
	}
	if len(channel.sentSnapshot()) != 0 {
		t.Fatalf("replay fell back to direct sends: %#v", channel.sentSnapshot())
	}
}

// 进程在跟评阶段重启重跑时，推文重新抓取后实时互动数上涨、媒体重新下载到新的随机
// 临时目录，同一轮合并转发和关闭合并转发后的直发都不能发第二遍。
func TestResolverReplaySkipsWhenStatsAndTempMediaPathsChange(t *testing.T) {
	t.Run("merged_forward_with_resource_keys", func(t *testing.T) {
		channel := resolverForwardChannel()
		store := &memoryInboundEventStore{}
		runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetInboundEventStore(store)
		event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m-x-1", SelfID: "42"}
		attempt1Image, attempt2Image := resolverTempImage(t, "attempt1"), resolverTempImage(t, "attempt2")

		first := PluginResponse{
			Handled: true,
			Reply:   "识别：小蓝鸟学习版\n作者：Author (@author)\n文案：第一版翻译\n浏览 1.7万 · 点赞 84 · 转推 8 · 收藏 123 · 回复 8",
			Forward: true,
			ForwardMessages: []OutgoingMessage{
				{Text: "识别：小蓝鸟学习版\n作者：Author (@author)\n文案：第一版翻译\n浏览 1.7万 · 点赞 84 · 转推 8 · 收藏 123 · 回复 8"},
				{ImageURLs: []string{attempt1Image}},
			},
			ImageURLs:            []string{attempt1Image},
			ResolverResourceKeys: []string{"x:100001"},
		}
		ctx1 := withOutboundTurn(context.Background(), "turn-x-1")
		if _, err := runtime.deliverResolverResponse(ctx1, event, first); err != nil {
			t.Fatalf("first delivery failed: %v", err)
		}
		firstSends := countRecordingSends(channel)
		if firstSends == 0 {
			t.Fatal("first delivery did not send")
		}

		replayed := PluginResponse{
			Handled: true,
			Reply:   "识别：小蓝鸟学习版\n作者：Author (@author)\n文案：第二版重译\n浏览 1.8万 · 点赞 87 · 转推 8 · 收藏 128 · 回复 9",
			Forward: true,
			ForwardMessages: []OutgoingMessage{
				{Text: "识别：小蓝鸟学习版\n作者：Author (@author)\n文案：第二版重译\n浏览 1.8万 · 点赞 87 · 转推 8 · 收藏 128 · 回复 9"},
				{ImageURLs: []string{attempt2Image}},
			},
			ImageURLs:            []string{attempt2Image},
			ResolverResourceKeys: []string{"x:100001"},
		}
		ctx2 := withOutboundTurn(context.Background(), "turn-x-1")
		if _, err := runtime.deliverResolverResponse(ctx2, event, replayed); err != nil {
			t.Fatalf("replay delivery failed: %v", err)
		}
		if got := countRecordingSends(channel); got != firstSends {
			t.Fatalf("replay produced %d extra outbound sends (%d -> %d)", got-firstSends, firstSends, got)
		}
		if delivery := outboundTurnFromContext(ctx2).delivery(); delivery.ForwardCards != 1 || delivery.ForwardNodes != 2 {
			t.Fatalf("replayed turn delivery stats = %#v, want 1 card / 2 nodes", delivery)
		}
	})

	t.Run("merged_forward_without_resource_keys", func(t *testing.T) {
		channel := resolverForwardChannel()
		store := &memoryInboundEventStore{}
		runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetInboundEventStore(store)
		event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m2", SelfID: "42"}

		makeResp := func(stats, imagePath string) PluginResponse {
			text := "识别：图集标题\n" + stats
			return PluginResponse{
				Handled: true,
				Reply:   text,
				Forward: true,
				ForwardMessages: []OutgoingMessage{
					{Text: text},
					{ImageURLs: []string{imagePath}},
				},
				ImageURLs: []string{imagePath},
			}
		}
		if _, err := runtime.deliverResolverResponse(withOutboundTurn(context.Background(), "turn-no-key"), event, makeResp("播放 1.2万 · 点赞 300", resolverTempImage(t, "a"))); err != nil {
			t.Fatalf("first delivery failed: %v", err)
		}
		firstSends := countRecordingSends(channel)
		if _, err := runtime.deliverResolverResponse(withOutboundTurn(context.Background(), "turn-no-key"), event, makeResp("播放 1.3万 · 点赞 315", resolverTempImage(t, "b"))); err != nil {
			t.Fatalf("replay delivery failed: %v", err)
		}
		if got := countRecordingSends(channel); got != firstSends {
			t.Fatalf("replay without resource keys produced %d extra sends", got-firstSends)
		}
	})

	t.Run("direct_delivery_and_follow_up_step_order", func(t *testing.T) {
		channel := resolverForwardChannel()
		store := &memoryInboundEventStore{}
		runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
		runtime.SetInboundEventStore(store)
		event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m3", SelfID: "42"}

		makeDirect := func(stats, imagePath string) PluginResponse {
			return PluginResponse{
				Handled:              true,
				Reply:                "识别：小蓝鸟学习版\n作者：A (@a)\n" + stats,
				Forward:              false,
				ImageURLs:            []string{imagePath},
				ResolverResourceKeys: []string{"x:999"},
			}
		}
		ctx1 := withOutboundTurn(context.Background(), "turn-direct")
		if _, err := runtime.deliverResolverResponse(ctx1, event, makeDirect("浏览 500 · 点赞 10", resolverTempImage(t, "1"))); err != nil {
			t.Fatalf("first direct delivery failed: %v", err)
		}
		firstSends := countRecordingSends(channel)

		ctx2 := withOutboundTurn(context.Background(), "turn-direct")
		if _, err := runtime.deliverResolverResponse(ctx2, event, makeDirect("浏览 600 · 点赞 12", resolverTempImage(t, "2"))); err != nil {
			t.Fatalf("replay direct delivery failed: %v", err)
		}
		if got := countRecordingSends(channel); got != firstSends {
			t.Fatalf("direct replay produced %d extra sends", got-firstSends)
		}
		if err := runtime.sendOutgoing(ctx2, event, OutgoingMessage{GroupID: "20001", Text: "后续跟评"}); err != nil {
			t.Fatalf("follow-up send after replay failed: %v", err)
		}
		if got := countRecordingSends(channel); got != firstSends+1 {
			t.Fatalf("follow-up send was not delivered, total sends = %d, want %d", got, firstSends+1)
		}
	})
}

// 打包请求超时时消息可能已被平台投递，此时兜底直发就是「图集来两份」。
// 超时错误必须原样上抛，交给入站队列按账本重跑。
func TestResolverForwardDoesNotFallBackToDirectSendOnTimeout(t *testing.T) {
	channel := resolverForwardChannel()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()
	cfg := runtime.effectiveConfigForEvent(event)

	timeoutChannel := &forwardTimeoutChannel{recordingChannel: channel}
	runtime.channel = timeoutChannel

	err := runtime.sendForwardPluginResponse(context.Background(), event, resp, cfg)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the timeout to surface as an error, got %v", err)
	}
	for _, msg := range channel.sentSnapshot() {
		if len(msg.ImageURLs) > 0 || strings.Contains(msg.Text, "图集") {
			t.Fatalf("timeout fell back to a direct send: %#v", msg)
		}
	}
}

func countRecordingCalls(channel *recordingChannel, action string) int {
	count := 0
	for _, call := range channel.callsSnapshot() {
		if call.action == action {
			count++
		}
	}
	return count
}

// WebUI 关闭「合并转发发送」后恢复普通消息投递，不生成转发卡片。
func TestResolverMergedForwardToggleUsesOriginalDirectDelivery(t *testing.T) {
	channel := resolverForwardChannel()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()
	resp.Forward = false

	if _, err := runtime.deliverResolverResponse(context.Background(), event, resp); err != nil {
		t.Fatalf("direct delivery failed: %v", err)
	}
	if got := countRecordingCalls(channel, "send_group_forward_msg"); got != 0 {
		t.Fatalf("toggle off still sent a merged forward: %d calls", got)
	}
	sent := channel.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("sent %d direct messages, want 1", len(sent))
	}
	if sent[0].Text != "某站图集 · 标题" || len(sent[0].ImageURLs) != 2 {
		t.Fatalf("original direct delivery was not restored: %#v", sent)
	}
}

// countRecordingSends 只统计真正会在群里产生消息的动作。
func countRecordingSends(channel *recordingChannel) int {
	count := 0
	for _, call := range channel.callsSnapshot() {
		if strings.HasPrefix(call.action, "send_") {
			count++
		}
	}
	return count + len(channel.sentSnapshot())
}

// 合并转发优先用自定义节点：一个请求发完，且不给机器人自己发私聊——不少 OneBot 实现
// 协议实现根本不允许自发私聊，暂存方式在那里必然失败并静默退回散装。
func TestResolverForwardPrefersCustomNodesOverSelfStaging(t *testing.T) {
	channel := resolverForwardChannel()
	runtime := NewRuntime(BotConfig{BotAccount: "42", Name: "Diana"}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()

	if err := runtime.sendForwardPluginResponse(context.Background(), event, resp, runtime.effectiveConfigForEvent(event)); err != nil {
		t.Fatalf("merged forward failed: %v", err)
	}
	if got := countRecordingCalls(channel, "send_group_forward_msg"); got != 1 {
		t.Fatalf("expected exactly one merged-forward call, got %d", got)
	}
	if got := countRecordingCalls(channel, "send_private_msg"); got != 0 {
		t.Fatalf("custom nodes must not stage via self private messages, got %d", got)
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("merged forward degraded to direct sends: %#v", sent)
	}
}

// 实现不支持自定义节点里的图片时（SnowLuma 这类），退回暂存 message_id，
// 而不是直接放弃合并转发。
type customNodeRejectingChannel struct {
	*recordingChannel
}

func (c *customNodeRejectingChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	if action == "send_group_forward_msg" {
		if messages, ok := params["messages"].([]map[string]any); ok && len(messages) > 0 {
			if data, ok := messages[0]["data"].(map[string]any); ok {
				if _, custom := data["content"]; custom {
					return nil, fmt.Errorf("unsupported forward node content")
				}
			}
		}
	}
	return c.recordingChannel.CallAPI(ctx, action, params)
}

func TestResolverForwardFallsBackToStagingWhenCustomNodesRejected(t *testing.T) {
	base := resolverForwardChannel()
	channel := &customNodeRejectingChannel{recordingChannel: base}
	runtime := NewRuntime(BotConfig{BotAccount: "42", Name: "Diana"}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()

	if err := runtime.sendForwardPluginResponse(context.Background(), event, resp, runtime.effectiveConfigForEvent(event)); err != nil {
		t.Fatalf("staged fallback failed: %v", err)
	}
	if got := countRecordingCalls(base, "send_private_msg"); got != len(resp.ForwardMessages) {
		t.Fatalf("staged fallback made %d staging calls, want %d", got, len(resp.ForwardMessages))
	}
	if sent := base.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("fallback degraded all the way to direct sends: %#v", sent)
	}
}

// 合并转发整个发不出去时退回逐条发送，群里看到的就是刷屏；这一步以前只打到终端，
// 现在必须在运行日志里留一条。
type forwardRejectingChannel struct {
	*recordingChannel
}

func (c *forwardRejectingChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	if action == "send_group_forward_msg" {
		return nil, fmt.Errorf("forward message is not supported")
	}
	return c.recordingChannel.CallAPI(ctx, action, params)
}

func TestResolverForwardFallbackIsLogged(t *testing.T) {
	base := resolverForwardChannel()
	channel := &forwardRejectingChannel{recordingChannel: base}
	runtime := NewRuntime(BotConfig{BotAccount: "42", Name: "Diana"}, channel, NewPluginManager(), nil, nil, nil, nil)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m1", SelfID: "42"}
	resp := resolverForwardTestResponse()

	if err := runtime.sendForwardPluginResponse(context.Background(), event, resp, runtime.effectiveConfigForEvent(event)); err != nil {
		t.Fatalf("direct fallback failed: %v", err)
	}
	if sent := base.sentSnapshot(); len(sent) == 0 {
		t.Fatal("forward failure did not fall back to direct sends")
	}
	var fallback *applog.Entry
	for _, entry := range logs.entriesSnapshot() {
		if entry.Action == "resolver_forward_fallback" {
			fallback = &entry
		}
	}
	if fallback == nil || fallback.Target != "m1" || fallback.Metadata["count"] != len(resp.ForwardMessages) || !strings.Contains(fallback.Detail, "not supported") {
		t.Fatalf("fallback log = %#v", fallback)
	}
}

// 解析结果带的 .md 文件在卡片之后发出；整条事件重跑时卡片和文件都不重发。
func TestResolverFilesFollowCardAndAreNotResentOnReplay(t *testing.T) {
	channel := resolverForwardChannel()
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetInboundEventStore(&memoryInboundEventStore{})
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001", MessageID: "m-zhihu-1", SelfID: "42"}
	resp := PluginResponse{
		Handled:              true,
		Reply:                "[知乎回答] 标题\n全文见文件 标题.md",
		Forward:              true,
		ForwardMessages:      []OutgoingMessage{{Text: "[知乎回答] 标题\n全文见文件 标题.md"}},
		ResolverResourceKeys: []string{"zhihu:answer:1"},
		Files:                []resolverFile{{Name: "标题.md", Data: []byte("# 标题\n")}},
	}
	if _, err := runtime.deliverResolverResponse(withOutboundTurn(context.Background(), "turn-zhihu"), event, resp); err != nil {
		t.Fatal(err)
	}
	if countRecordingCalls(channel, "send_group_forward_msg") != 1 {
		t.Fatalf("calls = %#v", channel.calls)
	}
	if files := sentFileSegments(channel.sentSnapshot()); len(files) != 1 || files[0].Data["name"] != "标题.md" {
		t.Fatalf("files = %#v", files)
	}
	if _, err := runtime.deliverResolverResponse(withOutboundTurn(context.Background(), "turn-zhihu"), event, resp); err != nil {
		t.Fatal(err)
	}
	if files := sentFileSegments(channel.sentSnapshot()); countRecordingCalls(channel, "send_group_forward_msg") != 1 || len(files) != 1 {
		t.Fatalf("replay resent: forward=%d files=%d", countRecordingCalls(channel, "send_group_forward_msg"), len(files))
	}
}

// resolverTempImage 在临时目录下放一张真实存在的图，模拟解析器每次尝试各自的临时
// 下载目录。路径必须真的存在：出站记历史时会等本地媒体落盘，等不到要白等
// historyMediaReadyTimeout（5 秒）。
func resolverTempImage(t *testing.T, attempt string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "diana-resolver-image-"+attempt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	path := filepath.Join(dir, "image.jpg")
	if err := os.WriteFile(path, []byte("fake image "+attempt), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return path
}
