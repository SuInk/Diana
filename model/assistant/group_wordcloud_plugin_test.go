// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"testing"
)

// 词云必须以插件形式出现在插件页，才能按群开关、才有设置可调。
func TestGroupWordCloudPluginIsRegistered(t *testing.T) {
	manager := NewDefaultPluginManager()
	var found *PluginManifest
	for _, state := range manager.List() {
		if state.Manifest.ID == GroupWordCloudPluginID {
			manifest := state.Manifest
			found = &manifest
		}
	}
	if found == nil {
		t.Fatal("群聊词云没有注册成内置插件")
	}
	if !found.BuiltIn || !found.Official {
		t.Fatalf("manifest = %#v", *found)
	}
	if len(found.Settings) != 1 || found.Settings[0].Key != wordCloudSettingDefaultRange || found.Settings[0].Default != "7d" {
		t.Fatalf("词云只保留默认统计区间：%#v", found.Settings)
	}
	if slices.Contains(found.Permissions, "browser:render") {
		t.Fatalf("词云不需要浏览器：%#v", found.Permissions)
	}
}

// 这个插件只提供开关和设置，不拦消息——拦了就会把普通聊天吃掉。
func TestGroupWordCloudPluginDoesNotHandleMessages(t *testing.T) {
	response, err := NewGroupWordCloudPlugin().Handle(context.Background(), PluginRequest{
		Event: MessageEvent{Kind: EventKindGroup, GroupID: "g"},
		Text:  "词云",
	})
	if err != nil || response != nil {
		t.Fatalf("response = %#v, err = %v，应当完全不处理", response, err)
	}
}
