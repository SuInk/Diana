// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// lifecycleProbe 记下连接被接上、关掉了几次。
type lifecycleProbe struct {
	multiChannelProbe
	lifeMu    sync.Mutex
	connects  int
	closes    int
	connected chan struct{}
	stopped   chan struct{}
}

func newLifecycleProbe() *lifecycleProbe {
	return &lifecycleProbe{connected: make(chan struct{}, 8), stopped: make(chan struct{}, 8)}
}

func (c *lifecycleProbe) Connect(ctx context.Context, _ EventHandler) error {
	c.lifeMu.Lock()
	c.connects++
	c.lifeMu.Unlock()
	c.connected <- struct{}{}
	<-ctx.Done()
	c.stopped <- struct{}{}
	return ctx.Err()
}

func (c *lifecycleProbe) Close() error {
	c.lifeMu.Lock()
	c.closes++
	c.lifeMu.Unlock()
	return nil
}

func (c *lifecycleProbe) counts() (int, int) {
	c.lifeMu.Lock()
	defer c.lifeMu.Unlock()
	return c.connects, c.closes
}

func lifecycleBinding(id string, probe *lifecycleProbe, fingerprint string) ChannelBinding {
	return ChannelBinding{ConnectionID: id, ProfileID: id, Platform: PlatformTelegram, Name: id, Channel: probe, Fingerprint: fingerprint}
}

func TestMultiChannelReconcileOnlyTouchesChangedConnections(t *testing.T) {
	kept, removed, added := newLifecycleProbe(), newLifecycleProbe(), newLifecycleProbe()
	multi := NewMultiChannel([]ChannelBinding{
		lifecycleBinding("kept", kept, "fp-kept"),
		lifecycleBinding("removed", removed, "fp-removed"),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- multi.Connect(ctx, func(context.Context, MessageEvent) error { return nil }) }()
	waitForSignal(t, kept.connected)
	waitForSignal(t, removed.connected)

	// 停用 removed、启用 added：kept 的连接不能断。
	multi.Reconcile(NewMultiChannel([]ChannelBinding{
		lifecycleBinding("kept", kept, "fp-kept"),
		lifecycleBinding("added", added, "fp-added"),
	}))
	waitForSignal(t, removed.stopped)
	waitForSignal(t, added.connected)
	if connects, closes := kept.counts(); connects != 1 || closes != 0 {
		t.Fatalf("kept connection connects=%d closes=%d, want 1/0", connects, closes)
	}
	if _, closes := removed.counts(); closes != 1 {
		t.Fatalf("removed connection closes=%d, want 1", closes)
	}
	if _, err := multi.SendWithResult(context.Background(), OutgoingMessage{ProfileID: "added", Platform: PlatformTelegram}); err != nil {
		t.Fatalf("send through added connection: %v", err)
	}
	if _, err := multi.SendWithResult(context.Background(), OutgoingMessage{ProfileID: "removed"}); err == nil {
		t.Fatal("removed profile must no longer have a route")
	}

	// 同一个实例换了连接配置（共享监听器的情形）：必须断开重连。
	multi.Reconcile(NewMultiChannel([]ChannelBinding{
		lifecycleBinding("kept", kept, "fp-kept-changed"),
		lifecycleBinding("added", added, "fp-added"),
	}))
	waitForSignal(t, kept.stopped)
	waitForSignal(t, kept.connected)
	if connects, closes := kept.counts(); connects != 2 || closes != 1 {
		t.Fatalf("reconfigured connection connects=%d closes=%d, want 2/1", connects, closes)
	}
	if connects, _ := added.counts(); connects != 1 {
		t.Fatalf("unchanged added connection reconnected: connects=%d", connects)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Connect error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("multi channel did not stop")
	}
	waitForSignal(t, kept.stopped)
	waitForSignal(t, added.stopped)
}

func TestMultiChannelReconcileWhileStoppedOnlySwapsBindings(t *testing.T) {
	first, second := newLifecycleProbe(), newLifecycleProbe()
	multi := NewMultiChannel([]ChannelBinding{lifecycleBinding("first", first, "fp")})
	multi.Reconcile(NewMultiChannel([]ChannelBinding{lifecycleBinding("second", second, "fp")}))
	if connects, _ := second.counts(); connects != 0 {
		t.Fatal("reconcile on a stopped channel must not connect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- multi.Connect(ctx, func(context.Context, MessageEvent) error { return nil }) }()
	waitForSignal(t, second.connected)
	if connects, _ := first.counts(); connects != 0 {
		t.Fatal("replaced binding must not connect")
	}
	cancel()
	<-done
}

func TestRuntimeTogglingOneBotKeepsOtherConnections(t *testing.T) {
	profile := func(id string, enabled bool) BotConfig {
		cfg := DefaultBotConfig()
		cfg.ID, cfg.Name, cfg.Enabled = id, id, enabled
		cfg.Platform = PlatformTelegram
		cfg.TelegramBotToken = "123456:" + id + "-secret-token-value"
		return cfg
	}
	stay, toggled := newLifecycleProbe(), newLifecycleProbe()
	set := ProfileSet{Profiles: []BotConfig{profile("stay", true), profile("toggled", true)}}
	runtime := NewRuntime(set.Profiles[0], NewMultiChannel([]ChannelBinding{
		lifecycleBinding("stay", stay, "fp-stay"),
		lifecycleBinding("toggled", toggled, "fp-toggled"),
	}), NewPluginManager(), nil, nil, nil, nil)
	runtime.SetProfiles(set)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Stop() }()
	waitForSignal(t, stay.connected)
	waitForSignal(t, toggled.connected)

	disabled := ProfileSet{Profiles: []BotConfig{profile("stay", true), profile("toggled", false)}}
	if err := runtime.ApplyProfiles(context.Background(), disabled, NewMultiChannel([]ChannelBinding{
		lifecycleBinding("stay", stay, "fp-stay"),
	})); err != nil {
		t.Fatal(err)
	}
	waitForSignal(t, toggled.stopped)
	if connects, closes := stay.counts(); connects != 1 || closes != 0 {
		t.Fatalf("other bot reconnected when one was disabled: connects=%d closes=%d", connects, closes)
	}
	if !runtime.Status().Running {
		t.Fatal("disabling one bot stopped the runtime")
	}

	if err := runtime.ApplyProfiles(context.Background(), set, NewMultiChannel([]ChannelBinding{
		lifecycleBinding("stay", stay, "fp-stay"),
		lifecycleBinding("toggled", toggled, "fp-toggled"),
	})); err != nil {
		t.Fatal(err)
	}
	waitForSignal(t, toggled.connected)
	if connects, closes := stay.counts(); connects != 1 || closes != 0 {
		t.Fatalf("other bot reconnected when one was enabled: connects=%d closes=%d", connects, closes)
	}
}
