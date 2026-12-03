package assistant

// Only casual interjections suppress inferred splits. Explicit model markers
// still apply; routed requests use normal settings.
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
	if event.Kind != EventKindGroup || !event.chatInReply {
		return limits
	}
	limits.MarkerOnly = true
	return limits
}

func supportsOneBotGroupTool(cfg BotConfig, event MessageEvent) bool {
	platform := NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform))
	return event.Kind == EventKindGroup && (platform == PlatformOneBotV11 || platform == PlatformTelegram || platform == PlatformQQOfficial)
}
