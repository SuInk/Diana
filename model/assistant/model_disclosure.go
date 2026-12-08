// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// ModelDisclosure 决定谁能问出机器人背后挂的是哪个模型。群里随便一个人一问就
// 报出模型 ID 和供应商，对不少部署来说是不想公开的运维信息。
type ModelDisclosure string

const (
	// ModelDisclosureOwner 只对主人如实报模型，其他人一律不透露。主人总得能看、
	// 能改，所以没有「连主人也不告诉」这一档。
	ModelDisclosureOwner ModelDisclosure = "owner"
	// ModelDisclosureEveryone 谁问都如实报。
	ModelDisclosureEveryone ModelDisclosure = "everyone"
)

// normalizeModelDisclosure 未设置时默认对所有人公开；显式 owner 和无效值仍按仅主人处理。
func normalizeModelDisclosure(mode ModelDisclosure) ModelDisclosure {
	normalized := ModelDisclosure(strings.ToLower(strings.TrimSpace(string(mode))))
	if normalized == "" || normalized == ModelDisclosureEveryone {
		return ModelDisclosureEveryone
	}
	return ModelDisclosureOwner
}

// modelDisclosedTo 判断本轮发言者能不能拿到模型信息。
func modelDisclosedTo(cfg BotConfig, owner bool) bool {
	return owner || modelPublicToMembers(cfg)
}

// modelPublicToMembers 报告模型身份是不是对所有人公开：是的话 runtime_model 对谁都一样，
// 进公共目录（info 族、SharedTools）；不是的话只有主人拿得到，留在 admin 族。
func modelPublicToMembers(cfg BotConfig) bool {
	return normalizeModelDisclosure(cfg.ModelDisclosure) == ModelDisclosureEveryone
}
