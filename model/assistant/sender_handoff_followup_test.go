// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// prefixCommandPlugin 只认整句「#cmd」，和 #diana 状态卡片一样是严格格式的指令。
type prefixCommandPlugin struct{}

func (prefixCommandPlugin) Manifest() PluginManifest {
	return PluginManifest{ID: "prefix-command-test", Name: "prefix command", BuiltIn: true}
}

func (prefixCommandPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (prefixCommandPlugin) ShouldHandle(_ MessageEvent, text string) bool {
	return strings.TrimSpace(text) == "#cmd"
}

// 带 @机器人 或称呼前缀的插件指令也是指令：后一条不能把它接走。
func TestSenderBurstNeverAbsorbsPrefixedPluginCommands(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event MessageEvent
	}{
		{name: "at bot", event: directedGroupMessage("20311", "10001", "#cmd")},
		{name: "trigger word", event: textEvent("20311", "10001", "diana #cmd", 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &burstReplyProvider{}
			disabled := false
			runtime := NewRuntime(BotConfig{BotAccount: "42", GroupTriggers: []string{"diana"}, BotReplyLoopDetectionEnabled: &disabled},
				&recordingChannel{}, NewPluginManager(prefixCommandPlugin{}), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
			command := tc.event
			command.Time = 1_800_000_000
			later := directedGroupMessage("20312", "10001", "顺便问下今天吃什么")
			later.Time = 1_800_000_002
			arriveTogether(runtime, command, later)
			if runtime.burstChatMessage(command, directedInboundText(command)) {
				t.Fatalf("%q should be recognised as a plugin command", directedInboundText(command))
			}
			if outcome, err := runtime.replyAndRecord(context.Background(), later, "顺便问下今天吃什么", "replied"); err != nil || outcome != "replied" {
				t.Fatalf("later outcome=%q err=%v", outcome, err)
			}
			if _, taken := runtime.senderTurnSupersededBy(command); taken {
				t.Fatal("a prefixed plugin command was taken over by a later message")
			}
		})
	}
}

// 主人命令只有一张表：执行和纯判断都从它走。表里每一条都得被纯判断认出来，
// 执行那边也确实接得住（这里只跑没有副作用的几条）。
func TestOwnerCommandTableDrivesBothPaths(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42", OwnerID: "10001"}, nilChannel{}, newCommandPluginManager(NewStickerPlugin()), nil, nil, nil, nil)
	for _, text := range []string{"/help", "/status", "/new", "/stop", "/compact", "/box reset", "/task", "/model", "/remove"} {
		event := privateEvent("10001", "20321-"+text, text)
		if !runtime.wouldHandleOwnerCommand(event, text) {
			t.Fatalf("slash command %q is not recognised by the pure check", text)
		}
		if _, handled := runtime.handleSlashControlCommand(context.Background(), privateEvent("10001", "20323-"+text, text), text); !handled {
			t.Fatalf("handleSlashControlCommand did not handle %q", text)
		}
	}
	if runtime.wouldHandleOwnerCommand(privateEvent("10001", "20324", "今天天气怎么样"), "今天天气怎么样") {
		t.Fatal("ordinary chat is not an owner command")
	}
}
