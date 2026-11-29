// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
)

func segmentsHaveUnnamedAt(segments []MessageSegment) bool {
	for _, segment := range segments {
		if segment.Type != "at" {
			continue
		}
		qq := strings.TrimSpace(firstNonEmpty(segment.Data["qq"], segment.Data["user_id"]))
		if qq != "" && qq != "all" && AtMentionName(segment) == "" {
			return true
		}
	}
	return false
}

func eventHasUnnamedAt(event MessageEvent) bool {
	if segmentsHaveUnnamedAt(event.Segments) {
		return true
	}
	return event.Quoted != nil && segmentsHaveUnnamedAt(event.Quoted.Segments)
}

// cloneSegmentsWithAtNames 给没带昵称的 at 段补上 name，只在实际补到名字时拷贝切片与 map，
// 避免修改共享的入站事件。
func cloneSegmentsWithAtNames(segments []MessageSegment, resolve AtMentionNameResolver) ([]MessageSegment, bool) {
	if resolve == nil || len(segments) == 0 {
		return segments, false
	}
	var cloned []MessageSegment
	for i, segment := range segments {
		if segment.Type != "at" {
			continue
		}
		qq := strings.TrimSpace(firstNonEmpty(segment.Data["qq"], segment.Data["user_id"]))
		if qq == "" || qq == "all" || AtMentionName(segment) != "" {
			continue
		}
		name := strings.TrimSpace(resolve(qq))
		if name == "" || name == qq {
			continue
		}
		if cloned == nil {
			cloned = append([]MessageSegment(nil), segments...)
		}
		data := make(map[string]string, len(segment.Data)+1)
		for k, v := range segment.Data {
			data[k] = v
		}
		data["name"] = name
		cloned[i].Data = data
	}
	if cloned == nil {
		return segments, false
	}
	return cloned, true
}

func applyAtMentionNames(event MessageEvent, resolve AtMentionNameResolver) MessageEvent {
	if resolve == nil || !eventHasUnnamedAt(event) {
		return event
	}
	if updated, changed := cloneSegmentsWithAtNames(event.Segments, resolve); changed {
		event.Segments = updated
	}
	if event.Quoted != nil {
		if updated, changed := cloneSegmentsWithAtNames(event.Quoted.Segments, resolve); changed {
			quoted := *event.Quoted
			quoted.Segments = updated
			event.Quoted = &quoted
		}
	}
	return event
}

// enrichAtMentionNames 给入站事件（及引用消息）里没带昵称的 at 段补上显示名。
// OneBot v11 上报的 at 段只有 qq 号，不补名字时 PlainText 只渲染出「@账号」，
// 经隐私代理脱敏后变成裸的「@im_user_…」，主回复模型和聊天记录工具都看不出 @ 了谁。
func (r *Runtime) enrichAtMentionNames(ctx context.Context, event MessageEvent, extraHistory ...MessageEvent) MessageEvent {
	if r == nil || !eventHasUnnamedAt(event) {
		return event
	}
	return applyAtMentionNames(event, r.atMentionNameResolver(ctx, event, extraHistory...))
}

// atMentionNameResolver 按「本条与引用 → 传入历史 → 内存会话历史 → 群成员缓存 → 机器人自身 →
// 会话发言人名录」的顺序解析被 @ 账号的显示名。没有未命名 at 段时不会触发名录查询。
func (r *Runtime) atMentionNameResolver(ctx context.Context, event MessageEvent, extraHistory ...MessageEvent) AtMentionNameResolver {
	if r == nil {
		return nil
	}
	names := make(map[string]string)
	add := func(userID, displayName string) {
		userID = strings.TrimSpace(userID)
		displayName = strings.TrimSpace(displayName)
		if userID == "" || displayName == "" || displayName == userID || names[userID] != "" {
			return
		}
		names[userID] = displayName
	}
	collectSegments := func(segments []MessageSegment) {
		for _, segment := range segments {
			if segment.Type != "at" {
				continue
			}
			add(firstNonEmpty(segment.Data["qq"], segment.Data["user_id"]), AtMentionName(segment))
		}
	}
	collectEvent := func(item MessageEvent) {
		add(item.UserID, item.SenderName)
		collectSegments(item.Segments)
		if item.Quoted != nil {
			add(item.Quoted.UserID, item.Quoted.SenderName)
			collectSegments(item.Quoted.Segments)
		}
	}

	collectEvent(event)
	for i := len(extraHistory) - 1; i >= 0; i-- {
		collectEvent(extraHistory[i])
	}
	session := sessionKey(event)
	r.mu.RLock()
	history := r.history[session]
	for i := len(history) - 1; i >= 0; i-- {
		collectEvent(history[i])
	}
	r.mu.RUnlock()

	cfg := r.effectiveConfigForEvent(event)
	// DefaultProfileName（「默认机器人」）是未命名的占位名，不要拿它盖掉原始 @ 账号。
	if botName := strings.TrimSpace(cfg.Name); botName != "" && botName != DefaultProfileName {
		for _, botID := range []string{event.SelfID, cfg.BotAccount} {
			add(botID, botName)
		}
	}

	groupID := strings.TrimSpace(event.GroupID)
	speakersLoaded := false
	lookedUp := map[string]bool{}
	return func(userID string) string {
		userID = strings.TrimSpace(userID)
		if userID == "" {
			return ""
		}
		if name := names[userID]; name != "" {
			return name
		}
		if groupID != "" && r.members != nil {
			if name := r.members.NameFor(groupID, userID); name != "" && name != userID {
				names[userID] = name
				return name
			}
		}
		store := r.speakerStore()
		if store == nil {
			return ""
		}
		lookupCtx := ctx
		if lookupCtx == nil {
			lookupCtx = context.Background()
		}
		if !speakersLoaded {
			speakersLoaded = true
			for _, speaker := range r.sessionSpeakers(lookupCtx, event, speakerDirectoryRecallLimit) {
				if len(speaker.Names) > 0 {
					add(speaker.UserID, speaker.Names[0])
				}
			}
			if name := names[userID]; name != "" {
				return name
			}
		}
		if lookedUp[userID] {
			return ""
		}
		lookedUp[userID] = true
		queryCtx, cancel := context.WithTimeout(lookupCtx, speakerLookupTimeout)
		speakers, err := store.ListMessageSpeakers(queryCtx, MessageSpeakerQuery{
			Session: session,
			Name:    userID,
			Limit:   5,
		})
		cancel()
		if err != nil {
			return ""
		}
		for _, speaker := range speakers {
			if strings.TrimSpace(speaker.UserID) == userID && len(speaker.Names) > 0 {
				add(speaker.UserID, speaker.Names[0])
				return names[userID]
			}
		}
		return ""
	}
}
