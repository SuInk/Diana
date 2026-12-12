// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "context"

// 保留原插件 ID，让现有群的词云开关和统计区间继续生效。
const (
	GroupWordCloudPluginID       = "group_relations"
	wordCloudSettingDefaultRange = "default_range"
)

type GroupWordCloudPlugin struct{}

func NewGroupWordCloudPlugin() *GroupWordCloudPlugin { return &GroupWordCloudPlugin{} }

func (p *GroupWordCloudPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          GroupWordCloudPluginID,
		Name:        "群聊词云",
		Version:     "0.1.5",
		Description: "根据本群已有的消息记录统计高频词，生成词云并发到群里。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Settings: []PluginSettingSpec{
			{
				Key:         wordCloudSettingDefaultRange,
				Label:       "默认统计区间",
				Description: "用户没说看多久时按这个算。说了就听用户的。",
				Type:        PluginSettingTypeSelect,
				Default:     "7d",
				Options: []PluginSettingOption{
					{Value: "24h", Label: "最近 24 小时"},
					{Value: "7d", Label: "最近 7 天（默认）"},
					{Value: "30d", Label: "最近 30 天"},
					{Value: "all", Label: "全部记录"},
				},
			},
		},
	}
}

// Handle 不处理消息：这个插件只提供开关和设置，画图由工具完成。
func (p *GroupWordCloudPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}
