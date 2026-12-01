// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"time"
)

// ChatInLevel 保留旧配置的档位标识，运行时折算成统一的语义发言偏好。
type ChatInLevel string

const (
	// ChatInLevelOff 完全关闭闲聊插话，行为与加入本功能之前一致。
	ChatInLevelOff ChatInLevel = "off"
	// ChatInLevelLow 只在很有把握时偶尔插一句。
	ChatInLevelLow ChatInLevel = "low"
	// ChatInLevelMedium 日常群聊里比较自然的插话频率。
	ChatInLevelMedium ChatInLevel = "medium"
	// ChatInLevelHigh 明显更主动，适合希望机器人多参与的群。
	ChatInLevelHigh ChatInLevel = "high"
	// ChatInLevelMax 几乎只要有话可说就插，容易刷屏，慎用。
	ChatInLevelMax ChatInLevel = "max"
)

// defaultChatInLevel 默认取最保守的开启档位：插话打断的是别人的对话，宁可让用户
// 主动往上调，也不要一上线就抢话。
const defaultChatInLevel = ChatInLevelLow

// chatInSettings 是某个事件最终生效的插话判定参数。
type chatInSettings struct {
	Participation *ParticipationPreferences
	Enabled       bool
	Natural       bool
	SuperActive   bool
	Assistant     bool
	Level         ChatInLevel
	Threshold     float64
	Chance        float64
	Cooldown      time.Duration
}

type chatInLevelPreset struct {
	Threshold float64
	Chance    float64
	Cooldown  time.Duration
}

// chatInLevelPresets 各档位的默认判定参数。阈值越低、采样率越高、冷却越短，机器人
// 越爱说话。
var chatInLevelPresets = map[ChatInLevel]chatInLevelPreset{
	ChatInLevelLow:    {Threshold: 0.95, Chance: 0.35, Cooldown: 10 * time.Minute},
	ChatInLevelMedium: {Threshold: 0.88, Chance: 0.60, Cooldown: 5 * time.Minute},
	ChatInLevelHigh:   {Threshold: 0.80, Chance: 0.85, Cooldown: 2 * time.Minute},
	ChatInLevelMax:    {Threshold: 0.70, Chance: 1.00, Cooldown: 30 * time.Second},
}

// ChatInLevels 返回可选档位，供 WebUI 和聊天内工具展示。
func ChatInLevels() []ChatInLevel {
	return []ChatInLevel{ChatInLevelOff, ChatInLevelLow, ChatInLevelMedium, ChatInLevelHigh, ChatInLevelMax}
}

// Label 返回档位的中文说明。
func (level ChatInLevel) Label() string {
	if level == "custom" {
		return "自定义"
	}
	switch level.Normalized() {
	case ChatInLevelOff:
		return "关闭：从不主动插话"
	case ChatInLevelLow:
		return "保守：很有把握时偶尔插一句"
	case ChatInLevelMedium:
		return "适中：日常群聊里自然参与"
	case ChatInLevelHigh:
		return "活跃：明显更主动"
	case ChatInLevelMax:
		return "话痨：有话可说就插，容易刷屏"
	default:
		return string(level)
	}
}

// Normalized 把任意输入收敛成合法档位，无法识别时返回空值交由调用方补默认档。
func (level ChatInLevel) Normalized() ChatInLevel {
	switch strings.ToLower(strings.TrimSpace(string(level))) {
	case "off", "none", "disabled", "关闭", "关":
		return ChatInLevelOff
	case "low", "conservative", "保守", "低":
		return ChatInLevelLow
	case "medium", "normal", "适中", "中":
		return ChatInLevelMedium
	case "high", "active", "活跃", "高":
		return ChatInLevelHigh
	case "max", "chatty", "话痨", "最高":
		return ChatInLevelMax
	default:
		return ""
	}
}

// Valid 表示该档位可以直接使用。
func (level ChatInLevel) Valid() bool {
	return level.Normalized() != ""
}

// clampChatInRatio 归一化自定义比例。0 表示未设置，交给档位预设决定。
func clampChatInRatio(value float64) float64 {
	switch {
	case value <= 0:
		return 0
	case value > 1:
		return 1
	default:
		return value
	}
}

// chatInSettings 返回本条配置生效的闲聊插话参数。
func (cfg BotConfig) chatInSettings() chatInSettings {
	p := cfg.participationPreferences()
	return chatInSettings{Participation: &p, Enabled: p.Desire > 0, Level: p.replyLevel(), Chance: 1, Cooldown: time.Duration(p.CooldownSeconds) * time.Second}
}
