package assistant

// 插话和被点名的回复用同一套分条规则；本轮「一条发送 / 按内容分条」另行覆盖。
func splitEventChatReply(reply string, cfg BotConfig, event MessageEvent) []string {
	return splitChatReply(reply, chatSplitLimitsForEvent(cfg, event))
}

// Prompt construction and delivery must agree on whether a newline splits.
func chatSplitLimitsForEvent(cfg BotConfig, event MessageEvent) chatSplitLimits {
	limits := chatSplitLimitsFrom(cfg)
	limits.KeepPeriods = event.voiceCall
	if event.replyLineBreakMode != "" {
		limits.LineBreakMode = event.replyLineBreakMode
	}
	if event.replyDeliveryMode != "" {
		return replyDeliveryLimits(limits, event.replyDeliveryMode)
	}
	return limits
}

func supportsOneBotGroupTool(cfg BotConfig, event MessageEvent) bool {
	platform := NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform))
	return event.Kind == EventKindGroup && (platform == PlatformOneBotV11 || platform == PlatformTelegram || platform == PlatformQQOfficial)
}
