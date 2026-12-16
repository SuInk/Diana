// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
)

// 生产 2026-12-16：触发词里配了另一个机器人的名字，群友夸那个机器人，模型按
// 「提到这些都是在说你」认领了夸奖；点那个机器人名字的提问也被当成叫自己。
func TestTriggerMatchingAnotherMembersNameStopsCountingInThatGroup(t *testing.T) {
	runtime := NewRuntime(BotConfig{Name: "Diana", GroupTriggers: []string{"小雪", "嘉然"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)

	peer := groupAliasEvent("其实我也用这个 skill")
	peer.UserID, peer.SenderName = "10002", "小雪"
	runtime.notePeerName(context.Background(), peer)

	toPeer := groupAliasEvent("小雪 fern 的英文翻译是什么")
	if runtime.shouldHandleChatTrigger(toPeer, PlainText(toPeer.Segments)) {
		t.Fatal("群里另有人叫小雪，点小雪不该算叫机器人")
	}
	toBot := groupAliasEvent("嘉然 在吗")
	if !runtime.shouldHandleChatTrigger(toBot, PlainText(toBot.Segments)) {
		t.Fatal("没撞名的触发词应照常生效")
	}
	rule := chatGatewayNameRule(runtime.effectiveConfigForEvent(toPeer))
	if strings.Contains(rule, "小雪") || !strings.Contains(rule, "嘉然") {
		t.Fatalf("撞名的触发词不该写进「提到这些都是在说你」：%s", rule)
	}

	// 别的群没有叫小雪的人，触发词照旧。
	elsewhere := groupAliasEvent("小雪 在吗")
	elsewhere.GroupID = "456"
	if !runtime.shouldHandleChatTrigger(elsewhere, PlainText(elsewhere.Segments)) {
		t.Fatal("撞名只影响那个群")
	}
}

func TestTriggerOnlyDroppedForExactNameClash(t *testing.T) {
	runtime := NewRuntime(BotConfig{Name: "Diana", GroupTriggers: []string{"Diana", "小雪"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, name := range []string{"Diana粉丝", "小雪的猫", ""} {
		peer := groupAliasEvent("路过")
		peer.UserID, peer.SenderName = "10003", name
		runtime.notePeerName(context.Background(), peer)
	}
	call := groupAliasEvent("diana 小雪 在吗")
	got := runtime.effectiveConfigForEvent(call).GroupTriggers
	if len(got) != 2 {
		t.Fatalf("只有昵称整个相同才算撞名，生效触发词变成了 %v", got)
	}

	peer := groupAliasEvent("路过")
	peer.UserID, peer.SenderName = "10004", " DIANA "
	runtime.notePeerName(context.Background(), peer)
	if got := runtime.effectiveConfigForEvent(call).GroupTriggers; len(got) != 1 || got[0] != "小雪" {
		t.Fatalf("忽略大小写和首尾空白后相同应算撞名，生效触发词是 %v", got)
	}
}
