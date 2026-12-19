// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
)

// ownerScopedGroupEvent 是主人跨群、跨平台操作的统一放行点：把主人这条消息落成
// 「主人在目标群里说的」一条事件。profileID 为空或就是当前机器人时换成本机器人的
// 另一个群；否则换成主人名下另一台机器人上的群，发起人换成那台机器人记录的主人
// 账号（同一个人，requesterOwnsProfile 已核过），后面各工具的主人判定照常成立。
//
// 当前消息自带的引用、@、消息 ID、话题和群名 只属于发起的会话，带到目标群里会指错人、
// 回错消息，一律清掉。
func (r *Runtime) ownerScopedGroupEvent(source MessageEvent, profileID, groupID string) (MessageEvent, BotConfig, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return MessageEvent{}, BotConfig{}, fmt.Errorf("需要 group_id")
	}
	profileID = strings.TrimSpace(profileID)
	var event MessageEvent
	var cfg BotConfig
	if profileID == "" || profileID == strings.TrimSpace(source.ProfileID) {
		event = source
		event.Kind, event.GroupID = EventKindGroup, groupID
		cfg = r.effectiveConfigForEvent(event)
	} else {
		target, err := r.ownedCrossBotTarget(source, profileID, EventKindGroup, groupID)
		if err != nil {
			return MessageEvent{}, BotConfig{}, err
		}
		event = target.event
		cfg = r.effectiveConfigForEvent(event)
		owner := strings.TrimSpace(cfg.OwnerIDForEvent(event))
		if owner == "" {
			return MessageEvent{}, BotConfig{}, fmt.Errorf("机器人 %s 没有设置主人账号，不能代主人在它那边操作", profileID)
		}
		event.UserID = owner
		event.SenderName = source.SenderName
	}
	event.MessageID = ""
	event.Quoted = nil
	event.Segments = nil
	event.MessageSeq = ""
	event.MentionTargets = nil
	event.MessageThreadID = ""
	event.GroupName = ""
	event.SenderRole = ""
	return event, cfg, nil
}

// ownerTargetEvent 给各工具共用：主人本人带 group_id（另一台机器人再带 profile_id）
// 指向别的群时，返回落在那个群里的事件，工具照常按「在那个群里」执行；不是主人、
// 没带 group_id 或就是当前群时原样返回，非主人的权限一点不放宽。
func (r *Runtime) ownerTargetEvent(event MessageEvent, input map[string]any) (MessageEvent, bool, error) {
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	profileID := strings.TrimSpace(configToolString(input, "profile_id"))
	if groupID == "" {
		if profileID != "" && profileID != strings.TrimSpace(event.ProfileID) {
			return event, false, fmt.Errorf("带 profile_id 时还要给 group_id，指明那台机器人上的哪个群")
		}
		return event, false, nil
	}
	sameProfile := profileID == "" || profileID == strings.TrimSpace(event.ProfileID)
	if sameProfile && event.Kind == EventKindGroup && groupID == strings.TrimSpace(event.GroupID) {
		return event, false, nil
	}
	if !r.effectiveConfigForEvent(event).IsOwnerEvent(event) {
		return event, false, fmt.Errorf("指定别的群或别的机器人只有机器人主人能用")
	}
	target, _, err := r.ownerScopedGroupEvent(event, profileID, groupID)
	if err != nil {
		return event, false, err
	}
	return target, true, nil
}

// ownerTargetParams 是接入 ownerTargetEvent 的工具在 schema 里加的两个参数。
func ownerTargetParams(properties map[string]any) map[string]any {
	properties["group_id"] = toolStringParam("仅主人：在另一个群里执行时填目标群 ID，留空为当前会话")
	properties["profile_id"] = toolStringParam("仅主人：目标群在另一台机器人（另一个平台）上时填它的 profile_id")
	return properties
}

// withOwnerTargetParams 给已经拼好的 schema 补上 ownerTargetParams 两个参数，
// 用在 schema 不是一个字面量 map 拼出来的工具上。
func withOwnerTargetParams(schema map[string]any) map[string]any {
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		properties = map[string]any{}
		schema["properties"] = properties
	}
	ownerTargetParams(properties)
	return schema
}

type ownerDeliveryKey struct{}

// ownerDeliveryContext 给带本轮状态（搜过的候选、解析结果、截图）的发送类工具用：这类
// 工具不能整个换成目标群的实例，否则本轮状态丢了，所以只把「发到哪」挂在 ctx 上，
// 真正发出去那一步用 ownerDeliveryEvent 取。放行规则和 ownerTargetEvent 一样。
func (r *Runtime) ownerDeliveryContext(ctx context.Context, event MessageEvent, input map[string]any) (context.Context, error) {
	target, moved, err := r.ownerTargetEvent(event, input)
	if err != nil || !moved {
		return ctx, err
	}
	return context.WithValue(ctx, ownerDeliveryKey{}, target), nil
}

// ownerDeliveryEvent 返回这次发送该落到的会话：主人指定了别的群就是那个群，否则是 fallback。
func ownerDeliveryEvent(ctx context.Context, fallback MessageEvent) MessageEvent {
	if target, ok := ctx.Value(ownerDeliveryKey{}).(MessageEvent); ok {
		return target
	}
	return fallback
}
