// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPlatformClockAlignsSlowHostOutboundAndRuntimeClock(t *testing.T) {
	// 宿主机时钟比平台服务端慢 9.75 秒：入站消息带平台服务端时间，
	// 出站解析与回复必须对齐到同一条时间轴，不再倒排到触发消息前面。
	platformStart := time.Date(2026, 11, 28, 16, 38, 47, 0, time.UTC)
	localNow := platformStart.Add(-9750 * time.Millisecond).Add(350 * time.Millisecond)

	rt := NewRuntime(BotConfig{
		ID:         "p1",
		Platform:   PlatformOneBotV11,
		BotAccount: "10000",
		Name:       "Diana",
		Timezone:   "UTC",
	}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.now = func() time.Time { return localNow }

	winterLink := MessageEvent{
		Platform:  PlatformOneBotV11,
		ProfileID: "p1",
		Kind:      EventKindGroup,
		GroupID:   "20001",
		SelfID:    "10000",
		UserID:    "30001",
		MessageID: "712554072",
		Time:      platformStart.Unix(),
	}
	rt.observePlatformEventTime(winterLink)

	// 6 秒后 Diana 发出小红书解析结果：本地时钟仍在链接时间戳之前，但对齐后必须晚于链接。
	localNow = localNow.Add(6 * time.Second)
	parsed := rt.outgoingHistoryEvent(winterLink, OutgoingMessage{
		GroupID: "20001",
		Text:    "[小红书] 笔记解析",
	})
	wantMin := platformStart.Unix() + 5
	wantMax := platformStart.Unix() + 7
	if parsed.Time < wantMin || parsed.Time > wantMax {
		t.Fatalf("parsed.Time = %d, want in [%d, %d] (source=%d, local=%d)",
			parsed.Time, wantMin, wantMax, winterLink.Time, localNow.Unix())
	}

	// 运行时钟提示也要对齐到平台时间，不再出现「当前运行时钟比当前消息时间更早」。
	clockPrompt := rt.runtimeClockPrompt(winterLink)
	if !strings.Contains(clockPrompt, "2026-11-28 16:38:5") {
		t.Fatalf("runtimeClockPrompt = %q, want aligned ~16:38:53 instead of lagging local clock", clockPrompt)
	}
}

func TestPlatformClockFastHostRequiresTwoSamplesAndIgnoresSingleDelayedMessage(t *testing.T) {
	base := time.Date(2026, 11, 28, 16, 40, 0, 0, time.UTC)
	localNow := base

	rt := NewRuntime(BotConfig{Platform: PlatformOneBotV11}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.now = func() time.Time { return localNow }

	// 正常宿主机偶发一条迟到 6 秒的入站消息，单条负偏移样本不能把出站时钟往回拉。
	delayed := MessageEvent{
		Platform:  PlatformOneBotV11,
		ProfileID: "p1",
		Kind:      EventKindGroup,
		Time:      base.Add(-6 * time.Second).Unix(),
	}
	rt.observePlatformEventTime(delayed)
	if got := rt.platformClock.offset(PlatformOneBotV11, "p1", localNow); got != 0 {
		t.Fatalf("single delayed message offset = %v, want 0", got)
	}

	// 宿主机确实比平台快 10 秒：连续两条实时消息都偏负，立刻按平台时钟回调。
	localNow = base.Add(1 * time.Second)
	rt.observePlatformEventTime(MessageEvent{
		Platform:  PlatformOneBotV11,
		ProfileID: "p2",
		Kind:      EventKindGroup,
		Time:      localNow.Add(-10 * time.Second).Unix(),
	})
	localNow = localNow.Add(1 * time.Second)
	second := MessageEvent{
		Platform:  PlatformOneBotV11,
		ProfileID: "p2",
		Kind:      EventKindGroup,
		GroupID:   "g1",
		Time:      localNow.Add(-10 * time.Second).Unix(),
	}
	rt.observePlatformEventTime(second)

	out := rt.outgoingHistoryEvent(second, OutgoingMessage{GroupID: "g1", Text: "收到"})
	if out.Time < second.Time || out.Time > second.Time+2 {
		t.Fatalf("fast-host outbound Time = %d, want close to platform time %d (local=%d)",
			out.Time, second.Time, localNow.Unix())
	}
}

func TestPlatformClockDeadbandAndFiltering(t *testing.T) {
	now := time.Date(2026, 11, 28, 16, 40, 0, 500_000_000, time.UTC)
	rt := NewRuntime(BotConfig{Platform: PlatformTelegram}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.now = func() time.Time { return now }

	// 正常 NTP 同步机器存在 0.5s 传输延迟，应落在死区内保持 0 偏移。
	for i := 0; i < 4; i++ {
		rt.observePlatformEventTime(MessageEvent{
			Platform:  PlatformTelegram,
			ProfileID: "tg1",
			Kind:      EventKindGroup,
			Time:      now.Unix(),
		})
	}
	if got := rt.platformClock.offset(PlatformTelegram, "tg1", now); got != 0 {
		t.Fatalf("healthy host offset = %v, want 0", got)
	}

	// 超出最大偏差上限的历史/固定测试时间戳、网页聊天、编辑刷新与出站事件都不得污染偏移。
	for _, ignored := range []MessageEvent{
		{Platform: PlatformTelegram, ProfileID: "tg1", Kind: EventKindGroup, Time: 1700000000},
		{Platform: PlatformTelegram, ProfileID: "tg1", Kind: EventKindPrivate, webChat: true, Time: now.Add(30 * time.Second).Unix()},
		{Platform: PlatformTelegram, ProfileID: "tg1", Kind: EventKindGroup, Edited: true, Time: now.Add(30 * time.Second).Unix()},
		{Platform: PlatformTelegram, ProfileID: "tg1", Kind: EventKindGroup, Outbound: true, Time: now.Add(30 * time.Second).Unix()},
	} {
		rt.observePlatformEventTime(ignored)
	}
	if got := rt.platformClock.offset(PlatformTelegram, "tg1", now); got != 0 {
		t.Fatalf("ignored events polluted offset = %v, want 0", got)
	}
}

func TestPlatformClockCausalityFloorWithoutPriorObservation(t *testing.T) {
	// 重启后尚未收到新的实时消息、先回复队列里恢复的入站消息时，出站时间至少不早于源消息。
	localNow := time.Date(2026, 11, 28, 16, 40, 0, 0, time.UTC)
	rt := NewRuntime(BotConfig{Platform: PlatformOneBotV11, Timezone: "UTC"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.now = func() time.Time { return localNow }

	source := MessageEvent{
		Platform: PlatformOneBotV11,
		Kind:     EventKindGroup,
		GroupID:  "g1",
		Time:     localNow.Add(8 * time.Second).Unix(),
	}
	out := rt.outgoingHistoryEvent(source, OutgoingMessage{GroupID: "g1", Text: "来了"})
	if out.Time < source.Time {
		t.Fatalf("out.Time = %d < source.Time = %d", out.Time, source.Time)
	}
	clockPrompt := rt.runtimeClockPrompt(source)
	if !strings.Contains(clockPrompt, "2026-11-28 16:40:08") {
		t.Fatalf("runtimeClockPrompt = %q, want clamped to >= source time 16:40:08", clockPrompt)
	}
}

func TestPlatformClockResetsOnBackwardStepAndExpiry(t *testing.T) {
	var tracker platformClockTracker
	t0 := time.Date(2026, 11, 28, 16, 40, 0, 0, time.UTC)
	tracker.observe(PlatformOneBotV11, "p1", t0.Add(10*time.Second).Unix(), t0)
	if got := tracker.offset(PlatformOneBotV11, "p1", t0); got < 9*time.Second {
		t.Fatalf("initial offset = %v, want ~10s", got)
	}
	// 超过样本 TTL 后自动失效。
	if got := tracker.offset(PlatformOneBotV11, "p1", t0.Add(platformClockSampleTTL+time.Second)); got != 0 {
		t.Fatalf("expired offset = %v, want 0", got)
	}
	// 宿主机墙钟回拨时立刻清掉旧样本。
	tracker.observe(PlatformOneBotV11, "p1", t0.Add(10*time.Second).Unix(), t0)
	if got := tracker.offset(PlatformOneBotV11, "p1", t0.Add(-5*time.Second)); got != 0 {
		t.Fatalf("backward wall-clock step offset = %v, want 0", got)
	}
}

type resultTimestampChannel struct {
	nilChannel
	result map[string]any
}

func (c *resultTimestampChannel) SendWithResult(context.Context, OutgoingMessage) (map[string]any, error) {
	return c.result, nil
}

func TestSendOutgoingPrefersPlatformResultAndSelfEchoTimestamps(t *testing.T) {
	localNow := time.Date(2026, 11, 28, 16, 40, 0, 0, time.UTC)

	t.Run("telegram_result_date", func(t *testing.T) {
		serverTime := localNow.Add(12 * time.Second).Unix()
		ch := &resultTimestampChannel{result: map[string]any{"message_id": float64(42), "date": float64(serverTime)}}
		rt := NewRuntime(BotConfig{Platform: PlatformTelegram, BotAccount: "99"}, ch, NewPluginManager(), nil, nil, nil, nil)
		rt.now = func() time.Time { return localNow }

		source := MessageEvent{Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-1001", SelfID: "99", UserID: "7", Time: serverTime - 2}
		if _, err := rt.sendOutgoingWithResult(context.Background(), source, OutgoingMessage{GroupID: "-1001", Text: "ok"}); err != nil {
			t.Fatal(err)
		}
		history := rt.sessionHistory(source)
		if len(history) != 1 || history[0].Time != serverTime {
			t.Fatalf("history = %+v, want Time=%d", history, serverTime)
		}
	})

	t.Run("onebot_prearrived_self_echo_time", func(t *testing.T) {
		echoTime := localNow.Add(11 * time.Second).Unix()
		ch := &resultTimestampChannel{result: map[string]any{"message_id": "8801"}}
		rt := NewRuntime(BotConfig{Platform: PlatformOneBotV11, BotAccount: "10000"}, ch, NewPluginManager(), nil, nil, nil, nil)
		rt.now = func() time.Time { return localNow }

		// 模拟接入端的 message_sent 比 send_group_msg 回执更早到达。
		rt.observeOutboundEcho(MessageEvent{
			Platform:  PlatformOneBotV11,
			Kind:      EventKindGroup,
			GroupID:   "20001",
			SelfID:    "10000",
			UserID:    "10000",
			MessageID: "8801",
			Time:      echoTime,
			selfSent:  true,
		})
		source := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "20001", SelfID: "10000", UserID: "30002", Time: echoTime - 3}
		if _, err := rt.sendOutgoingWithResult(context.Background(), source, OutgoingMessage{GroupID: "20001", Text: "hi"}); err != nil {
			t.Fatal(err)
		}
		history := rt.sessionHistory(source)
		if len(history) != 1 || history[0].Time != echoTime {
			t.Fatalf("history = %+v, want Time=%d from self-echo", history, echoTime)
		}
	})
}

func TestQQOfficialSendWithResultReturnsServerTimestamp(t *testing.T) {
	wantTime := time.Date(2026, 11, 28, 16, 40, 26, 0, time.UTC).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": "7200"})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "qq-msg-1", "timestamp": wantTime})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ch := NewQQOfficialChannel(QQOfficialConfig{AppID: "app", AppSecret: "sec"})
	ch.apiBaseOverride = srv.URL
	ch.tokens = &platformTokenCache{fetch: func(context.Context) (string, time.Duration, error) {
		return "tok", time.Hour, nil
	}}

	res, err := ch.SendWithResult(context.Background(), OutgoingMessage{GroupID: "G1", Text: "hello", PassiveReplyMessageID: "in1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := apiMessageTime(res); got != wantTime {
		t.Fatalf("apiMessageTime(%#v) = %d, want %d", res, got, wantTime)
	}
}

func TestReplyTimelineReportsAlignedPlatformLagAndOffset(t *testing.T) {
	logs := &captureAppLogs{}
	localNow := time.Date(2026, 11, 28, 16, 40, 0, 0, time.UTC)
	rt := NewRuntime(BotConfig{Platform: PlatformOneBotV11}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetAppLogWriter(logs)
	rt.now = func() time.Time { return localNow }

	// 平台时间比本地快 10 秒，消息实际路上耗时约 1 秒。
	msgTime := localNow.Add(9 * time.Second).Unix()
	event := MessageEvent{Platform: PlatformOneBotV11, ProfileID: "p1", Kind: EventKindGroup, GroupID: "12345", UserID: "23456", MessageID: "m1", Time: msgTime}
	rt.observePlatformEventTime(event)

	ctx := rt.withDebugTraceContext(context.Background(), event)
	state := debugTraceFromContext(ctx)
	state.timeline.received = localNow.Add(1 * time.Second)
	markReplyStage(ctx, replyStageFirstSent, state.timeline.received.Add(500*time.Millisecond))
	rt.recordReplyTimeline(ctx, "replied")

	for _, entry := range logs.entriesSnapshot() {
		if entry.Metadata["phase"] != "reply_timeline" {
			continue
		}
		lag, _ := entry.Metadata["platform_lag_ms"].(int64)
		offset, _ := entry.Metadata["platform_clock_offset_ms"].(int64)
		if lag < 0 {
			t.Fatalf("aligned platform_lag_ms = %d, want >= 0", lag)
		}
		if offset <= 0 {
			t.Fatalf("platform_clock_offset_ms = %d, want > 0", offset)
		}
		return
	}
	t.Fatal("missing reply_timeline log entry")
}
