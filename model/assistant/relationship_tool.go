// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type dianaRelationshipTool struct {
	runtime *Runtime
	event   MessageEvent
}

type dianaRelationshipResult struct {
	OK            bool                       `json:"ok"`
	Action        string                     `json:"action"`
	Message       string                     `json:"message,omitempty"`
	Target        *dianaRelationshipSnapshot `json:"target,omitempty"`
	ReplyGuidance string                     `json:"reply_guidance,omitempty"`
}

// 画像只在问起或与话题相关时提及，避免直接照抄整份档案。
const relationshipReplyGuidance = "只回答用户问到的内容。要 @ 目标时原样使用 mention。只在问起画像或和当前话题相关时提到对应条目，不主动念整份画像，也不要主动报提醒额度。"

type dianaRelationshipSnapshot struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	// Mention 是可以直接抄进回复的提及标记，出站时按平台翻译。
	Mention       string `json:"mention"`
	MessageCount  int    `json:"message_count"`
	ScheduleLimit int    `json:"reminder_schedule_limit"`
	// Owner 说的是机器人的主人，不是群主，所以键名写成 bot_owner——群成员角色
	// 里的 owner 是群主，同名会让模型把两者混成一个人。
	Owner      bool                `json:"bot_owner"`
	HasHistory bool                `json:"has_history"`
	Portrait   []UserPortraitTrait `json:"portrait,omitempty"`
}

func newDianaRelationshipTool(runtime *Runtime, event MessageEvent) *dianaRelationshipTool {
	return &dianaRelationshipTool{runtime: runtime, event: event}
}

func (t *dianaRelationshipTool) Name() string {
	return "relationship"
}

func (t *dianaRelationshipTool) Description() string {
	return "查成员的人员画像和个人累计消息数。画像对群成员公开。用户要记住、修改或忘掉自己的住处、职业等情况时用 portrait_set 或 portrait_forget。"
}

func (t *dianaRelationshipTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, ownerTargetParams(map[string]any{
		"operation":      toolEnumParam("get 查看，portrait_set 记入，portrait_forget 忘掉", "get", "portrait_set", "portrait_forget"),
		"target_user_id": toolStringParam("查询默认被 @ 者或发言者。修改默认本人，只有主人能改别人的画像"),
		"portrait_field": toolEnumParam("画像栏目；residence 只记城市，timezone 填 IANA 名，城市能定时区就一并记", PortraitFieldIDs()...),
		"portrait_value": toolStringParam("portrait_set：≤30 字第三人称短语；portrait_forget：要删的那一条，省略则清空整栏"),
	}))
}

func (t *dianaRelationshipTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana relationship: runtime is not configured")
	}
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return "", err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	if operation == "" {
		operation = "get"
	}
	switch operation {
	case "get", "show":
		targetID := normalizeRelationshipUserID(configToolString(input, "target_user_id"))
		if targetID == "" {
			targetID = t.defaultTargetUserID()
		}
		if targetID == "" {
			return "", fmt.Errorf("没有找到要查询的用户")
		}
		member, err := t.resolveTargetMember(ctx, targetID)
		if err != nil {
			return "", err
		}
		snapshot, err := t.relationshipSnapshot(ctx, targetID, member.DisplayName())
		if err != nil {
			return "", err
		}
		return marshalDianaRelationshipResult(dianaRelationshipResult{
			OK:      true,
			Action:  "retrieved",
			Message: "已读取目标用户的人员画像和个人累计消息数，不包含长期记忆正文。",
			Target:  &snapshot,
		})
	case "portrait_set", "portrait_forget":
		return t.runPortraitOperation(ctx, operation, input)
	default:
		return "", fmt.Errorf("operation 必须是 get、portrait_set 或 portrait_forget")
	}
}

// runPortraitOperation 默认只改发言者自己的画像。
func (t *dianaRelationshipTool) runPortraitOperation(ctx context.Context, operation string, input map[string]any) (string, error) {
	targetID := normalizeRelationshipUserID(configToolString(input, "target_user_id"))
	if targetID == "" {
		targetID = strings.TrimSpace(t.event.UserID)
	}
	if targetID == "" {
		return "", fmt.Errorf("没有找到要修改画像的用户")
	}
	if targetID != strings.TrimSpace(t.event.UserID) && !t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return "", fmt.Errorf("只能修改自己的画像")
	}
	field, ok := NormalizePortraitField(configToolString(input, "portrait_field"))
	if !ok {
		return "", fmt.Errorf("portrait_field 必须是画像栏目之一：%s", strings.Join(PortraitFieldIDs(), "、"))
	}

	update := UserMemoryUpdate{Administrative: true}
	message := ""
	var writeEvents []MessageEvent
	if operation == "portrait_set" {
		value := strings.TrimSpace(configToolString(input, "portrait_value"))
		trait, valid := NormalizePortraitTrait(UserPortraitTrait{
			Field:  field,
			Value:  value,
			Source: PortraitSourceManual,
		}, time.Now())
		if !valid {
			return "", fmt.Errorf("portrait_value 不能为空")
		}
		update.PortraitTraits = []UserPortraitTrait{trait}
		message = fmt.Sprintf("已把“%s”记进画像的%s栏。", trait.Value, trait.Label)
		writeEvents = []MessageEvent{t.targetMemoryEvent(targetID)}
	} else {
		t.runtime.mu.RLock()
		store := t.runtime.userMemory
		t.runtime.mu.RUnlock()
		if store == nil {
			return "", fmt.Errorf("当前未启用人员画像存储")
		}
		state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, targetID)
		if err != nil {
			return "", fmt.Errorf("读取人员画像失败: %w", err)
		}
		if value := strings.TrimSpace(configToolString(input, "portrait_value")); value != "" {
			// 一栏能存好几条（爱好、其他等），用户说「别记牙不好」时只该删那一条；
			// 早先这里不看 portrait_value 直接清栏，同栏其他条目跟着丢了。
			matches := MatchPortraitValues(state.merged.Portrait, field, value)
			if len(matches) != 1 {
				existing := make([]string, 0)
				for _, trait := range state.merged.Portrait {
					if trait.Field == field {
						existing = append(existing, "“"+trait.Value+"”")
					}
				}
				if len(existing) == 0 {
					return "", fmt.Errorf("画像的%s栏是空的，没有可删的内容", PortraitFieldLabel(field))
				}
				return "", fmt.Errorf("%s栏里没有唯一匹配“%s”的条目，现有：%s；portrait_value 请照抄要删的那条", PortraitFieldLabel(field), value, strings.Join(existing, "、"))
			}
			matchedValue := matches[0]
			update.PortraitValueRemovals = []UserPortraitTrait{{Field: field, Value: matchedValue}}
			message = fmt.Sprintf("已从画像的%s栏删掉“%s”，同栏其他条目保留。", PortraitFieldLabel(field), matchedValue)
			if portraitHasValue(state.current.Portrait, field, matchedValue) {
				writeEvents = append(writeEvents, t.targetMemoryEvent(targetID))
			}
			for _, account := range state.linkedAccounts {
				linkedProfile, ok, loadErr := store.GetUserMemory(ctx, account.ProfileID, account.UserID)
				if loadErr == nil && ok && portraitHasValue(linkedProfile.Portrait, field, matchedValue) {
					writeEvents = append(writeEvents, t.linkedMemoryEvent(account))
				}
			}
			if len(writeEvents) == 0 {
				writeEvents = []MessageEvent{t.targetMemoryEvent(targetID)}
			}
		} else {
			update.PortraitRemovals = []UserPortraitField{field}
			message = fmt.Sprintf("已清空画像的%s栏。", PortraitFieldLabel(field))
			writeEvents = append(writeEvents, t.targetMemoryEvent(targetID))
			for _, account := range state.linkedAccounts {
				linkedProfile, ok, loadErr := store.GetUserMemory(ctx, account.ProfileID, account.UserID)
				if loadErr == nil && ok && portraitHasField(linkedProfile.Portrait, field) {
					writeEvents = append(writeEvents, t.linkedMemoryEvent(account))
				}
			}
		}
	}

	writtenAny := false
	for _, targetEvent := range writeEvents {
		if _, written := t.runtime.writeUserMemory(targetEvent, update); written {
			writtenAny = true
		}
	}
	if !writtenAny {
		return "", fmt.Errorf("保存人员画像失败")
	}
	snapshot, err := t.relationshipSnapshot(ctx, targetID, "")
	if err != nil {
		return "", err
	}
	return marshalDianaRelationshipResult(dianaRelationshipResult{
		OK:      true,
		Action:  operation,
		Message: message,
		Target:  &snapshot,
	})
}

func portraitHasField(traits []UserPortraitTrait, field UserPortraitField) bool {
	for _, trait := range traits {
		if trait.Field == field {
			return true
		}
	}
	return false
}

func portraitHasValue(traits []UserPortraitTrait, field UserPortraitField, value string) bool {
	for _, trait := range traits {
		if trait.Field == field && trait.Value == value {
			return true
		}
	}
	return false
}

func (t *dianaRelationshipTool) linkedMemoryEvent(account IdentityAccount) MessageEvent {
	return MessageEvent{
		Platform:  account.Platform,
		ProfileID: account.ProfileID,
		Kind:      t.event.Kind,
		UserID:    account.UserID,
		MessageID: t.event.MessageID,
	}
}

// targetMemoryEvent 写入画像时沿用本轮的机器人归属，避免写到其他配置档。
func (t *dianaRelationshipTool) targetMemoryEvent(targetID string) MessageEvent {
	return MessageEvent{
		Platform:         t.event.Platform,
		ProfileID:        t.event.ProfileID,
		ContextNamespace: t.event.ContextNamespace,
		Kind:             t.event.Kind,
		GroupID:          t.event.GroupID,
		UserID:           targetID,
		MessageID:        t.event.MessageID,
	}
}

func (t *dianaRelationshipTool) defaultTargetUserID() string {
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	botIDs := map[string]bool{}
	for _, id := range []string{t.event.SelfID, cfg.BotAccount} {
		if id = strings.TrimSpace(id); id != "" {
			botIDs[id] = true
		}
	}
	for _, id := range mentionedUserIDs(t.event.Segments) {
		if !botIDs[id] {
			return id
		}
	}
	return strings.TrimSpace(t.event.UserID)
}

func (t *dianaRelationshipTool) resolveTargetMember(ctx context.Context, targetID string) (OneBotGroupMemberInfo, error) {
	if t.event.Kind != EventKindGroup || strings.TrimSpace(t.event.GroupID) == "" {
		if targetID != strings.TrimSpace(t.event.UserID) && !t.runtime.relationshipPolicy(ctx, t.event).Owner {
			return OneBotGroupMemberInfo{}, fmt.Errorf("私聊中只能查询自己的画像")
		}
		return OneBotGroupMemberInfo{UserID: targetID}, nil
	}

	directlyMentioned := false
	for _, id := range mentionedUserIDs(t.event.Segments) {
		if id == targetID {
			directlyMentioned = true
			break
		}
	}
	member, err := t.runtime.getGroupMemberInfoForEvent(ctx, t.event, t.event.GroupID, targetID)
	if err == nil && member.UserID != "" {
		return member, nil
	}
	if directlyMentioned || targetID == strings.TrimSpace(t.event.UserID) {
		return OneBotGroupMemberInfo{GroupID: t.event.GroupID, UserID: targetID}, nil
	}
	if err != nil {
		return OneBotGroupMemberInfo{}, fmt.Errorf("无法确认 QQ %s 是当前群成员: %w", targetID, err)
	}
	return OneBotGroupMemberInfo{}, fmt.Errorf("QQ %s 不是当前群成员", targetID)
}

func (t *dianaRelationshipTool) relationshipSnapshot(ctx context.Context, userID string, fallbackName string) (dianaRelationshipSnapshot, error) {
	t.runtime.mu.RLock()
	store := t.runtime.userMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return dianaRelationshipSnapshot{}, fmt.Errorf("当前未启用人员画像存储")
	}
	state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, userID)
	if err != nil {
		return dianaRelationshipSnapshot{}, fmt.Errorf("读取人员画像失败: %w", err)
	}
	profile := state.merged
	if strings.TrimSpace(profile.DisplayName) == "" {
		profile.DisplayName = firstNonEmpty(strings.TrimSpace(fallbackName), relationshipEventDisplayName(t.event, userID), userID)
	}
	policyConfig := t.runtime.effectiveConfigForEvent(t.event)
	policyConfig.OwnerID = policyConfig.OwnerIDForEvent(t.event)
	if t.runtime.isOwnerUserForEvent(policyConfig, t.event, userID) {
		policyConfig.OwnerID = userID
	}
	policy := RelationshipPolicyForConfig(policyConfig, userID)
	return dianaRelationshipSnapshot{
		UserID:        userID,
		DisplayName:   profile.DisplayName,
		Mention:       mentionMarkerFor(userID),
		MessageCount:  profile.MessageCount,
		ScheduleLimit: policy.personalScheduleLimit(),
		Owner:         policy.Owner,
		HasHistory:    state.found,
		Portrait:      profile.Portrait,
	}, nil
}

func normalizeRelationshipUserID(raw string) string {
	raw = stripAccountIDMarkup(raw)
	if raw == "" {
		return ""
	}
	for _, char := range raw {
		if char < '0' || char > '9' {
			return ""
		}
	}
	return raw
}

// stripAccountIDMarkup 去掉账号 ID 外面的空白、@ 和提及标记，不管 ID 本身长什么样。
// 参数里带着提及标记照样认。工具返回和聊天记录里给模型的是 <at>ID</at>，它可能原样
// 抄回来；群消息原文里的 CQ 码同样可能被抄进参数。都剥掉。
func stripAccountIDMarkup(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if match := mentionMarkerPattern.FindStringSubmatch(raw); match != nil {
		raw = match[1]
	}
	if match := atTagPattern.FindStringSubmatch(raw); match != nil && match[3] != "" {
		raw = match[3]
	}
	if strings.HasPrefix(raw, "[CQ:at,qq=") && strings.HasSuffix(raw, "]") {
		raw = strings.TrimSuffix(strings.TrimPrefix(raw, "[CQ:at,qq="), "]")
	}
	return strings.TrimSpace(raw)
}

// sameAccountID 判断两个账号 ID 是不是同一个人。
//
// normalizeRelationshipUserID 只认纯数字账号，QQ 官方 openid 这类
// 非数字账号都会被它变成空串——拿它比身份，两个不同的非数字账号就成了
// 「"" == ""」。所以先比去掉标记后的原文，两边都是数字账号时再按数字比；空 ID 不和
// 任何人相同。
func sameAccountID(a, b string) bool {
	rawA, rawB := stripAccountIDMarkup(a), stripAccountIDMarkup(b)
	if rawA == "" || rawB == "" {
		return false
	}
	if rawA == rawB {
		return true
	}
	numericA, numericB := normalizeRelationshipUserID(a), normalizeRelationshipUserID(b)
	return numericA != "" && numericA == numericB
}

func relationshipEventDisplayName(event MessageEvent, userID string) string {
	if strings.TrimSpace(event.UserID) == userID {
		return event.SenderNameOrID()
	}
	return ""
}

func marshalDianaRelationshipResult(result dianaRelationshipResult) (string, error) {
	if result.OK && result.ReplyGuidance == "" {
		result.ReplyGuidance = relationshipReplyGuidance
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}
