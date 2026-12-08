// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"testing"

	"github.com/SuInk/diana/model/assistant"
)

// 启停一台机器人时，工厂必须把其余机器人原样的连接实例交回去，运行时才能不断它们的线。
func TestChannelSetFactoryReusesUnchangedConnections(t *testing.T) {
	factory := newBotChannelSetFactory(assistant.NewOneBotReverseServer(assistant.OneBotConfig{}), &forwardWSOriginTracker{})
	telegram := func(id string, enabled bool, token string) assistant.BotConfig {
		cfg := assistant.DefaultBotConfig()
		cfg.ID, cfg.Name, cfg.Enabled = id, id, enabled
		cfg.Platform = assistant.PlatformTelegram
		cfg.TelegramBotToken = token
		return cfg
	}
	forward := assistant.DefaultBotConfig()
	forward.ID, forward.Name, forward.Enabled = "forward", "forward", true
	forward.OneBotTransport = assistant.OneBotTransportForwardWS
	forward.OneBotWSEndpoint = "ws://127.0.0.1:3001"
	forward.OneBotAccessToken = "forward-access-token"

	bindingOf := func(channel assistant.Channel, id string) assistant.ChannelBinding {
		t.Helper()
		for _, binding := range channel.(*assistant.MultiChannel).Bindings() {
			if binding.ProfileID == id {
				return binding
			}
		}
		t.Fatalf("no binding for %q", id)
		return assistant.ChannelBinding{}
	}

	first := factory(assistant.ProfileSet{Profiles: []assistant.BotConfig{
		telegram("tg", true, "123:tg-token"), forward, telegram("toggled", true, "456:toggled-token"),
	}})
	second := factory(assistant.ProfileSet{Profiles: []assistant.BotConfig{
		telegram("tg", true, "123:tg-token"), forward, telegram("toggled", false, "456:toggled-token"),
	}})
	for _, id := range []string{"tg", "forward"} {
		before, after := bindingOf(first, id), bindingOf(second, id)
		if before.Channel != after.Channel || before.Fingerprint == "" || before.Fingerprint != after.Fingerprint {
			t.Fatalf("%s connection was rebuilt although its config did not change", id)
		}
	}

	third := factory(assistant.ProfileSet{Profiles: []assistant.BotConfig{
		telegram("tg", true, "123:changed-token"), forward,
	}})
	if bindingOf(second, "tg").Channel == bindingOf(third, "tg").Channel {
		t.Fatal("changed token must build a new connection")
	}
	if bindingOf(second, "forward").Channel != bindingOf(third, "forward").Channel {
		t.Fatal("unchanged forward connection was rebuilt")
	}
}
