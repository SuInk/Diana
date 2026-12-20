// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "fmt"

// bot_config 以前把接话、入群欢迎、回复行为和本群开关逐项摊在参数里，主聊天每轮都要
// 带上这 4000 多字，而它四天才调二十来次（生产 12-17～12-20）。现在这些项和其余 WebUI
// 配置键一样写进 fields，参数说明改成 get 带 list_fields 时才给（setting_keys）。
//
// fields 里遇到下面这些键，原样挪回顶层，走原来的逐项校验和换算（desire_level 的档位、
// 群级 behavior 的 null 继承等），不当作 WebUI 配置键直接写字段。直接调 Run 时写在顶层的也照样认；
// 经 admin 族调用时顶层的老参数不在参数表里，会被族丢掉，update 什么都没改到时报错指向 fields。

// botConfigSettingParams 是挪进 fields 的设置项及其说明，list_fields 时原样给模型看。
func botConfigSettingParams() map[string]any {
	return map[string]any{
		"desire_level":                 toolEnumParam("回复欲望；off 关主动插话，只回 @、引用和称呼。", "off", "low", "medium", "high", "max"),
		"proactive_mode":               toolEnumParam("主动接话触发模式：semantic 调评分模型判断；rules 按本地信号调整 rule_chance 后抽签；random 按 rule_chance 固定概率抽签；mention 只回 @、引用和称呼，不主动接话。后三种不调评分模型。", "semantic", "rules", "random", "mention"),
		"rule_chance":                  toolIntParam("rules、random 模式的接话概率（百分比）：rules 以它为基础按本地信号调整，random 固定用它；100 总是接话，0 只回应明确触发。", 0, 100),
		"chat_level":                   toolEnumParam("闲聊档位，按本群近一小时的插话需求动态控制频率；always 不限频率。", "off", "minimal", "low", "medium", "high", "always"),
		"cooldown_seconds":             toolIntParam("rules、random 模式的随机接话冷却秒数，0 关闭；semantic 模式没有冷却。", 0, 3600),
		"minimum_reply_member_level":   toolIntParam("最低回复成员等级，仅 OneBot 群。", 0, maximumReplyMemberLevel),
		"welcome_enabled":              toolBoolParam("内置入群欢迎开关；重复开启仅更新配置，不创建事件任务。"),
		"welcome_message":              toolStringParam("固定欢迎词，也作为 LLM 或模板模式的回落文本。"),
		"welcome_mode":                 toolEnumParam("固定文本、随机模板或 LLM 按人设生成。", "fixed", "template", "llm"),
		"welcome_templates":            toolStringArrayParam("欢迎模板池，最多 50 条，每条最多 200 字。"),
		"welcome_llm_cooldown_seconds": toolIntParam("每群 LLM 欢迎冷却秒数；0 使用机器人或系统默认值，冷却期间回落文本。", 0, 86400),
		"behavior":                     behaviorSettingsSchema(),
		"group_settings":               groupSettingsSchema(),
	}
}

// liftBotConfigSettingKeys 把 fields 里的设置项挪回顶层，返回新的 input，不改调用方的 map。
// 回复行为的各项也可以直接平铺在 fields 里，会收进 behavior。
func liftBotConfigSettingKeys(input map[string]any) (map[string]any, error) {
	fields, ok := input["fields"].(map[string]any)
	if !ok || len(fields) == 0 {
		return input, nil
	}
	params := botConfigSettingParams()
	behaviorKeys := make(map[string]bool, len(behaviorSettings))
	for _, key := range behaviorSettingKeys() {
		behaviorKeys[key] = true
	}
	out := make(map[string]any, len(input)+len(fields))
	for key, value := range input {
		out[key] = value
	}
	rest := make(map[string]any, len(fields))
	var behavior map[string]any
	for key, value := range fields {
		switch {
		case params[key] != nil:
			if _, dup := input[key]; dup {
				return nil, fmt.Errorf("%s 同时写在了 fields 和顶层，只写在 fields 里", key)
			}
			out[key] = value
		case behaviorKeys[key]:
			if behavior == nil {
				behavior = map[string]any{}
			}
			behavior[key] = value
		default:
			rest[key] = value
		}
	}
	if behavior != nil {
		merged := map[string]any{}
		if existing, ok := out["behavior"].(map[string]any); ok {
			for key, value := range existing {
				merged[key] = value
			}
		}
		for key, value := range behavior {
			if _, dup := merged[key]; dup {
				return nil, fmt.Errorf("behavior.%s 写了两遍，只写一处", key)
			}
			merged[key] = value
		}
		out["behavior"] = merged
	}
	if len(rest) == 0 {
		delete(out, "fields")
	} else {
		out["fields"] = rest
	}
	return out, nil
}

// behaviorSettingKeys 按 behaviorSettings 的顺序列出回复行为各项的键名，写进 fields 的说明：
// 只列名字不带说明。12-20 用 devin/swe-2 回放「长回复别再拆成好几条发了」，fields 说明只写
// 「回复行为各项」时 3 次里 2 次直接答应、不调工具；键名在眼前它才知道这能改。
func behaviorSettingKeys() []string {
	keys := make([]string, 0, len(behaviorSettings))
	for _, setting := range behaviorSettings {
		keys = append(keys, setting.key)
	}
	return keys
}
