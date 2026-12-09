// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRelationshipListLimit    = 20
	defaultRelationshipHistoryLimit = 5
)

type dianaRelationshipTool struct {
	runtime *Runtime
	event   MessageEvent
}

type dianaRelationshipResult struct {
	// Limited 只说平台：非 OneBot 平台的榜单只覆盖已知且能实时核验的成员。
	// 条数是否给全看分页字段。
	Limited bool                        `json:"limited,omitempty"`
	OK      bool                        `json:"ok"`
	Action  string                      `json:"action"`
	Message string                      `json:"message,omitempty"`
	Target  *dianaRelationshipSnapshot  `json:"target,omitempty"`
	Items   []dianaRelationshipSnapshot `json:"items,omitempty"`
	// Page 是 list 的分页字段，写明总数、还剩多少和续读方式。
	Page *toolResultPage `json:"page,omitempty"`
	// ReplyGuidance 是「拿到数据之后怎么说」的约束。它不是工具文档，放在
	// Description 里等于每轮 planning 都为它付 token，而且送达时机也不对——
	// 模型在挑工具时读到「别抄成清单」，等真要写回复时早被上下文冲淡了。
	// 放在返回值里只在真调用了才付钱，且正好在要用它的那一刻送到。
	ReplyGuidance string `json:"reply_guidance,omitempty"`
}

// relationshipReplyGuidance 约束模型怎么把这份数据说出来。
const relationshipReplyGuidance = "围绕用户实际问的那件事回答，用自然的中文，不要把结果按字段抄成清单。" +
	"reminder_schedule_limit 只在用户明确问“能建几个”时才说，平时不要主动报出来——真建满时创建工具会当场说明。" +
	"recent_changes 是最近几次增减分，回答好感度时默认顺带说一下：用一两句自然的话交代最近是涨是跌、大概什么时候、因为什么，不要逐条列成清单；没有记录就一个字都不提。用户追问细节时再把每一条的时间和原因说清楚。" +
	"回复里需要真正 @ 目标时，原样使用结果中的 mention_cq，不要写成普通文本的 @账号。" +
	"portrait 是这个人的长期画像，群里谁都查得到，被问到就照实说；但只在用户问起、或它和当前话题自然相关时才提，不要主动把整份画像念出来。"

type dianaRelationshipSnapshot struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	// Mention 是可以直接抄进回复的提及标记，出站时按平台翻译。
	Mention          string `json:"mention"`
	Favorability     int    `json:"favorability"`
	MessageCount     int    `json:"message_count"`
	ScheduleLimit    int    `json:"reminder_schedule_limit"`
	CanGenerateImage bool   `json:"can_generate_image"`
	CanEditImage     bool   `json:"can_edit_image"`
	CanDocumentOCR   bool   `json:"can_document_ocr"`
	// Owner 说的是机器人的主人，不是群主，所以键名写成 bot_owner——群成员角色
	// 里的 owner 是群主，同名会让模型把两者混成一个人。
	Owner         bool                     `json:"bot_owner"`
	HasHistory    bool                     `json:"has_history"`
	RecentChanges []UserFavorabilityChange `json:"recent_changes,omitempty"`
	// RecentChangesTotal 是这个人一共有多少次好感度变化记录；RecentChangesPage 写明本页之后
	// 还剩多少、怎么用 cursor 往更早翻。
	RecentChangesTotal int             `json:"recent_changes_total,omitempty"`
	RecentChangesPage  *toolCursorPage `json:"recent_changes_page,omitempty"`
	// Portrait 和好感度一样是群里公开的：谁都查得到别人的。写画像仍然要权限，
	// 见 runPortraitOperation。榜单不带它，那是体积考虑，不是可见性。
	Portrait []UserPortraitTrait `json:"portrait,omitempty"`
}

func newDianaRelationshipTool(runtime *Runtime, event MessageEvent) *dianaRelationshipTool {
	return &dianaRelationshipTool{runtime: runtime, event: event}
}

func (t *dianaRelationshipTool) Name() string {
	return "relationship"
}

func (t *dianaRelationshipTool) CollapseCatalogSignature() bool { return true }

func (t *dianaRelationshipTool) CatalogDescription() string {
	return "查好感度、关系等级、互动与人员画像（榜单和画像对群成员公开，不以隐私拒绝；问及好感/关系变化必须先查目标本人，不编“隐藏数据”）；记改住处职业等用 portrait_set/forget；主人可设改好感"
}

func (t *dianaRelationshipTool) Description() string {
	// 「别猜、别说查不了」防模型凭上下文编好感度，或以隐藏数据为由拒查。
	// 能力问题转 capabilities：本工具早年带过权限清单，模型拿它当能力边界（d9b73dbe）。
	// 「只讲他问的那件事」防模型把结果按字段抄成清单、顺口报提醒额度。
	// relationship 在 replyFeaturedTools 里，目录写全文。
	return `查好感度、关系等级、互动记录和人员画像；主人可设定或增减好感度；可写画像。` +
		`问或说起自己、被 @ 或指定成员的好感度、分数变化、关系或互动时必须先查目标本人，不要猜，不说查不了，也不编“隐藏数据”。` +
		`只讲对方问的那件事：问好感度说分数和关系，问怎么变的才讲增减分和原因，不按字段罗列、不报提醒额度。` +
		`榜单和画像对群成员公开，不以隐私拒绝。用户让记住、改掉或忘掉自己的住处、职业等情况时当场 portrait_set/portrait_forget。` +
		`“你能做什么”用 capabilities。`
}

// InputSchema 声明参数契约。「拿到结果后怎么说话」不在这里，也不在 Description
// 里，而是随结果一起返回（见 relationshipReplyGuidance）。
// list 对群成员开放，说明里点明是防模型以隐私或权限为由拒绝排行榜。
// 画像栏目的完整含义在 portraitFieldSpecs，这里只留会写错的两栏。
func (t *dianaRelationshipTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("list 群内好感排行，成员均可查，勿以隐私拒绝；set 设定、adjust 增减好感度，仅主人",
			"get", "list", "set", "adjust", "portrait_set", "portrait_forget"),
		"target_user_id": toolStringParam("目标账号，默认被 @ 者或发言者；set/adjust 必填且不能是主人；画像只能写自己的，写别人的要主人"),
		"portrait_field": toolEnumParam("画像栏目；residence 只记城市，timezone 填 IANA 名，城市能定时区就一并记", PortraitFieldIDs()...),
		"portrait_value": toolStringParam("portrait_set：≤30 字第三人称短语；portrait_forget：要删的那一条，省略则清空整栏"),
		"history_limit":  toolCountParam("get 返回的最近变化条数，默认 "+itoa(defaultRelationshipHistoryLimit)+"，不设上限；超出单次结果上限时按整条分页", 1),
		"cursor":         toolStringParam("get 往更早翻变化记录：原样填上一页 recent_changes_page.next_cursor，其他参数不变"),
		"limit":          toolCountParam("list 条数，默认 "+itoa(defaultRelationshipListLimit)+"，不设上限；超出单次结果上限时按整条分页", 1),
		"offset":         toolCountParam("list 从第几名起（0 起），续读时填上次的 next_offset", 0),
		"value":          toolIntParam("set：目标好感度", MinimumFavorability, MaximumFavorability),
		"delta":          toolIntParam("adjust：增减量，可为负", MinimumFavorability-MaximumFavorability, MaximumFavorability-MinimumFavorability),
		"reason":         toolStringParam("set/adjust 备注"),
	})
}

func (t *dianaRelationshipTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana relationship: runtime is not configured")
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
		snapshot, err := t.relationshipSnapshot(ctx, targetID, member.DisplayName(), true)
		if err != nil {
			return "", err
		}
		return t.marshalWithRecentChanges(ctx, input, dianaRelationshipResult{
			OK:      true,
			Action:  "retrieved",
			Message: "已读取目标用户的关系数据；包含关系统计和人员画像，不包含长期记忆正文。",
			Target:  &snapshot,
		})
	case "list", "rank":
		// 榜单只是群内公开互动的统计（好感度、互动次数、关系等级），不含长期
		// 记忆正文，对全体成员开放；set/adjust 这类写操作仍然只有主人可用。
		items, unchecked, err := t.listGroupRelationships(ctx)
		if err != nil {
			return "", err
		}
		limited := !IsOneBotPlatform(t.runtime.currentPlatform(t.event))
		message := fmt.Sprintf("当前群内共 %d 位有互动记录的成员；榜单只有统计，要看某个人的画像用 operation=get 单查。", len(items))
		if limited {
			message += " 仅覆盖已知且能实时核验的成员，不是全群榜单。"
		}
		if unchecked > 0 {
			message += fmt.Sprintf(" 核验超时，另有 %d 位成员没来得及读取，不在榜单里；稍后重试可补全。", unchecked)
		}
		limit := chatHistoryCount(input, "limit", defaultRelationshipListLimit)
		return marshalToolResultPage(ctx, len(items), toolPageOffset(input), limit, func(n int, page toolResultPage) any {
			return dianaRelationshipResult{
				OK:            true,
				Action:        "listed",
				Limited:       limited,
				Message:       message,
				Items:         items[page.Offset : page.Offset+n],
				Page:          &page,
				ReplyGuidance: relationshipReplyGuidance,
			}
		})
	case "set", "adjust":
		requester := t.runtime.relationshipPolicy(ctx, t.event)
		if !requester.Owner {
			return "", fmt.Errorf("只有主人可以修改其他用户的好感度")
		}
		targetID := normalizeRelationshipUserID(configToolString(input, "target_user_id"))
		if targetID == "" {
			targetID = t.defaultTargetUserID()
		}
		if targetID == "" {
			return "", fmt.Errorf("修改好感度时必须提供有效的 target_user_id 或 @ 目标用户")
		}
		cfg := t.runtime.effectiveConfigForEvent(t.event)
		if t.runtime.isOwnerUserForEvent(cfg, t.event, targetID) {
			// 主人的好感度现在也照常记录，但只由日常互动攒出来。挡掉自己给自己
			// 设分有两层理由：自己填的数不叫记录；而且主人说「给他加 5 分」时
			// 模型偶尔会把目标认成主人自己，这里正好兜住。
			return "", fmt.Errorf("主人的好感度由日常互动自动记录，不能自己给自己设置")
		}
		value, err := t.updatedFavorability(ctx, operation, targetID, input)
		if err != nil {
			return "", err
		}
		snapshot, err := t.relationshipSnapshot(ctx, targetID, "", true)
		if err != nil {
			return "", err
		}
		return t.marshalWithRecentChanges(ctx, input, dianaRelationshipResult{
			OK:      true,
			Action:  "updated",
			Message: fmt.Sprintf("已由主人将目标用户好感度更新为 %d；未增加互动次数。", value),
			Target:  &snapshot,
		})
	case "portrait_set", "portrait_forget":
		return t.runPortraitOperation(ctx, operation, input)
	default:
		return "", fmt.Errorf("operation 必须是 get、list、set、adjust、portrait_set 或 portrait_forget")
	}
}

// runPortraitOperation 记下或清空画像里的一栏。
//
// 画像归本人所有：默认改的就是当前发言者自己，只有主人能改别人的。这和好感度
// 相反——好感度是机器人对人的评价，只有主人能改；画像是人自己的情况，本人说了算。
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
		writeEvents = []MessageEvent{t.targetMemoryEvent(targetID, "")}
	} else {
		t.runtime.mu.RLock()
		store := t.runtime.userMemory
		t.runtime.mu.RUnlock()
		if store == nil {
			return "", fmt.Errorf("当前未启用用户关系存储")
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
				writeEvents = append(writeEvents, t.targetMemoryEvent(targetID, ""))
			}
			for _, account := range state.linkedAccounts {
				linkedProfile, ok, loadErr := store.GetUserMemory(ctx, account.ProfileID, account.UserID)
				if loadErr == nil && ok && portraitHasValue(linkedProfile.Portrait, field, matchedValue) {
					writeEvents = append(writeEvents, t.linkedMemoryEvent(account))
				}
			}
			if len(writeEvents) == 0 {
				writeEvents = []MessageEvent{t.targetMemoryEvent(targetID, "")}
			}
		} else {
			update.PortraitRemovals = []UserPortraitField{field}
			message = fmt.Sprintf("已清空画像的%s栏。", PortraitFieldLabel(field))
			writeEvents = append(writeEvents, t.targetMemoryEvent(targetID, ""))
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
	snapshot, err := t.relationshipSnapshot(ctx, targetID, "", true)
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

func (t *dianaRelationshipTool) updatedFavorability(ctx context.Context, operation string, targetID string, input map[string]any) (int, error) {
	t.runtime.mu.RLock()
	store := t.runtime.userMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return 0, fmt.Errorf("当前未启用用户关系存储")
	}
	state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, targetID)
	if err != nil {
		return 0, fmt.Errorf("读取用户关系失败: %w", err)
	}
	valueKey := "value"
	if operation == "adjust" {
		valueKey = "delta"
	}
	change, err := strconv.Atoi(strings.TrimSpace(configToolString(input, valueKey)))
	if err != nil {
		return 0, fmt.Errorf("%s 必须是整数", valueKey)
	}
	linkedOffset := 0
	for _, linked := range state.linkedProfiles {
		linkedOffset += linked.Favorability - DefaultUserFavorability
	}
	var rawTarget int
	if operation == "adjust" {
		baseCurrent := state.current.Favorability
		if !state.currentFound && len(state.linkedProfiles) > 0 {
			baseCurrent = DefaultUserFavorability
		}
		desiredTotal := state.merged.Favorability + change
		if desiredTotal < MinimumFavorability || desiredTotal > MaximumFavorability {
			return 0, fmt.Errorf("好感度必须在 %d 到 %d 之间", MinimumFavorability, MaximumFavorability)
		}
		rawTarget = baseCurrent + change
		if rawTarget < MinimumFavorability || rawTarget > MaximumFavorability {
			return 0, fmt.Errorf("调整后的当前账号好感度超出可写范围（%d 到 %d）", MinimumFavorability, MaximumFavorability)
		}
	} else {
		if change < MinimumFavorability || change > MaximumFavorability {
			return 0, fmt.Errorf("好感度必须在 %d 到 %d 之间", MinimumFavorability, MaximumFavorability)
		}
		rawTarget = change - linkedOffset
		if rawTarget < MinimumFavorability || rawTarget > MaximumFavorability {
			return 0, fmt.Errorf("目标好感度 %d 扣除关联账号偏移 %+d 后超出当前账号可写范围（%d 到 %d）", change, linkedOffset, MinimumFavorability, MaximumFavorability)
		}
	}
	updated, err := t.runtime.saveUserMemory(ctx, store, t.targetMemoryEvent(targetID, state.current.DisplayName), UserMemoryUpdate{
		OwnerID:                    t.runtime.effectiveConfigForEvent(t.event).OwnerID,
		SetFavorability:            &rawTarget,
		FavorabilityChangeSource:   "owner_" + operation,
		FavorabilityChangeReason:   relationshipChangeReason(operation, input),
		FavorabilityChangeOperator: strings.TrimSpace(t.event.UserID),
		Administrative:             true,
	})
	if err != nil {
		return 0, fmt.Errorf("保存用户好感度失败: %w", err)
	}
	return MergeLinkedUserProfiles(updated, true, state.linkedProfiles).Favorability, nil
}

// targetMemoryEvent 是主人改别人档案（好感度、画像、恋爱状态）时写库用的事件。
// 人员档案按机器人分行存，归属只认事件上的 ProfileID；这里统一从当前消息带过来，
// 别再各处手拼 MessageEvent——漏一个字段，写就落到空归属那一行，读的却还是本机
// 那一行，工具报「已更新」、实际什么都没变。
func (t *dianaRelationshipTool) targetMemoryEvent(targetID, displayName string) MessageEvent {
	return MessageEvent{
		Platform:         t.event.Platform,
		ProfileID:        t.event.ProfileID,
		ContextNamespace: t.event.ContextNamespace,
		Kind:             t.event.Kind,
		GroupID:          t.event.GroupID,
		UserID:           targetID,
		SenderName:       displayName,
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
			return OneBotGroupMemberInfo{}, fmt.Errorf("私聊中只能查询自己的关系数据")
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

// includePortrait 只管这次要不要把画像塞进结果，与权限无关——画像谁都能看。
func (t *dianaRelationshipTool) relationshipSnapshot(ctx context.Context, userID string, fallbackName string, includePortrait bool) (dianaRelationshipSnapshot, error) {
	t.runtime.mu.RLock()
	store := t.runtime.userMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return dianaRelationshipSnapshot{}, fmt.Errorf("当前未启用用户关系存储")
	}
	state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, userID)
	if err != nil {
		return dianaRelationshipSnapshot{}, fmt.Errorf("读取用户关系失败: %w", err)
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
	policy := RelationshipPolicyForConfig(policyConfig, profile, userID)
	var portrait []UserPortraitTrait
	if includePortrait {
		portrait = profile.Portrait
	}
	return dianaRelationshipSnapshot{
		UserID:           userID,
		DisplayName:      profile.DisplayName,
		Mention:          chatMentionTag(userID),
		Favorability:     profile.Favorability,
		MessageCount:     profile.MessageCount,
		ScheduleLimit:    policy.personalScheduleLimit(),
		CanGenerateImage: policy.AllowImageGeneration,
		CanEditImage:     policy.AllowImageEditing,
		CanDocumentOCR:   policy.AllowDocumentOCR,
		Owner:            policy.Owner,
		HasHistory:       state.found,
		Portrait:         portrait,
	}, nil
}

// listGroupRelationships 返回按好感度排好的全部有记录成员；unchecked 是非 OneBot
// 平台核验超时、没来得及读取的成员数，调用方要写进结果，不能静默漏掉。
func (t *dianaRelationshipTool) listGroupRelationships(ctx context.Context) (items []dianaRelationshipSnapshot, unchecked int, err error) {
	if t.event.Kind != EventKindGroup || strings.TrimSpace(t.event.GroupID) == "" {
		return nil, 0, fmt.Errorf("关系榜单只能在群聊中查询")
	}
	members, err := t.runtime.getGroupMemberListForEvent(ctx, t.event, t.event.GroupID)
	if err != nil {
		return nil, 0, fmt.Errorf("读取群成员列表失败: %w", err)
	}
	items = make([]dianaRelationshipSnapshot, 0, len(members))
	if !IsOneBotPlatform(t.runtime.currentPlatform(t.event)) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
	}
	for i, member := range members {
		if ctx.Err() != nil {
			unchecked = len(members) - i
			break
		}
		// 榜单不带画像，理由是体积不是权限：每人七栏画像会把结果撑到十几 KB，
		// 而「谁好感度最高」根本用不到。要看某个人的画像，用 operation=get 单查，
		// 那条路谁都走得通。
		item, err := t.relationshipSnapshot(ctx, member.UserID, member.DisplayName(), false)
		if err != nil {
			return nil, 0, err
		}
		if !item.HasHistory {
			continue
		}
		if !IsOneBotPlatform(t.runtime.currentPlatform(t.event)) {
			if _, err := t.runtime.getGroupMemberInfoForEvent(ctx, t.event, t.event.GroupID, member.UserID); err != nil {
				continue
			}
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Favorability != items[j].Favorability {
			return items[i].Favorability > items[j].Favorability
		}
		if items[i].MessageCount != items[j].MessageCount {
			return items[i].MessageCount > items[j].MessageCount
		}
		return items[i].UserID < items[j].UserID
	})
	return items, unchecked, nil
}

// marshalWithRecentChanges 给目标用户带上好感度变化记录（新到旧），按 id 键集翻页：
// 装不下单次上限的整条留给下一页，cursor 只认本页最后一条，翻页之间新增的变化不会让
// 后面的页重复或跳条。不再靠「加大 history_limit 再查一遍」看更早的。
func (t *dianaRelationshipTool) marshalWithRecentChanges(ctx context.Context, input map[string]any, result dianaRelationshipResult) (string, error) {
	t.runtime.mu.RLock()
	historyStore, ok := t.runtime.userMemory.(UserFavorabilityHistoryStore)
	t.runtime.mu.RUnlock()
	if !ok || result.Target == nil {
		return marshalDianaRelationshipResult(result)
	}
	cursor, err := toolKeysetCursor(input)
	if err != nil {
		return "", err
	}
	var beforeID int64
	if cursor != nil {
		if beforeID, err = strconv.ParseInt(cursor.ID, 10, 64); err != nil || beforeID <= 0 {
			return "", fmt.Errorf("cursor 无效：请原样传回上一页 recent_changes_page.next_cursor，或不传 cursor 从最新的读起")
		}
	}
	profileID, userID := strings.TrimSpace(t.event.ProfileID), result.Target.UserID
	limit := toolKeysetFetchLimit(ctx, chatHistoryCount(input, "history_limit", defaultRelationshipHistoryLimit))
	linkedAccounts := t.runtime.linkedAccountsForTarget(t.event, userID)

	var (
		total   int
		matched int
		changes []UserFavorabilityChange
	)
	if len(linkedAccounts) == 0 {
		total, err = historyStore.CountUserFavorabilityChanges(ctx, profileID, userID, 0)
		if err != nil {
			return "", fmt.Errorf("读取好感度变化记录失败: %w", err)
		}
		matched = total
		if beforeID > 0 {
			if matched, err = historyStore.CountUserFavorabilityChanges(ctx, profileID, userID, beforeID); err != nil {
				return "", fmt.Errorf("读取好感度变化记录失败: %w", err)
			}
		}
		changes, err = historyStore.ListUserFavorabilityChanges(ctx, profileID, userID, beforeID, limit)
		if err != nil {
			return "", fmt.Errorf("读取好感度变化记录失败: %w", err)
		}
	} else {
		type historyAccountQuery struct {
			profileID string
			platform  string
			userID    string
			linked    bool
		}
		selfProfileID := firstNonEmpty(profileID, t.runtime.eventProfileID(t.event))
		queries := make([]historyAccountQuery, 0, 1+len(linkedAccounts))
		queries = append(queries, historyAccountQuery{
			profileID: selfProfileID,
			platform:  firstNonEmpty(t.event.Platform, t.runtime.currentPlatform(t.event)),
			userID:    userID,
		})
		for _, account := range linkedAccounts {
			queries = append(queries, historyAccountQuery{
				profileID: account.ProfileID,
				platform:  account.Platform,
				userID:    account.UserID,
				linked:    true,
			})
		}
		showLinkedPlatform := t.event.Kind == EventKindPrivate && userID == strings.TrimSpace(t.event.UserID)
		seenID := make(map[int64]bool)
		merged := make([]UserFavorabilityChange, 0, limit)
		for _, q := range queries {
			cTotal, countErr := historyStore.CountUserFavorabilityChanges(ctx, q.profileID, q.userID, 0)
			if countErr != nil {
				return "", fmt.Errorf("读取好感度变化记录失败: %w", countErr)
			}
			total += cTotal
			if beforeID > 0 {
				cMatched, matchErr := historyStore.CountUserFavorabilityChanges(ctx, q.profileID, q.userID, beforeID)
				if matchErr != nil {
					return "", fmt.Errorf("读取好感度变化记录失败: %w", matchErr)
				}
				matched += cMatched
			} else {
				matched += cTotal
			}
			items, listErr := historyStore.ListUserFavorabilityChanges(ctx, q.profileID, q.userID, beforeID, limit)
			if listErr != nil {
				return "", fmt.Errorf("读取好感度变化记录失败: %w", listErr)
			}
			for _, item := range items {
				if item.ID > 0 {
					if seenID[item.ID] {
						continue
					}
					seenID[item.ID] = true
				}
				if q.linked {
					// 跨平台关联记录统一按目标账号口径返回，不把另一平台的账号、群号和消息 ID 漏进当前会话。
					item.UserID = userID
					item.GroupID = ""
					item.MessageID = ""
					if showLinkedPlatform {
						item.Platform = IdentityPlatformDisplayName(q.platform)
					}
				}
				merged = append(merged, item)
			}
		}
		sort.SliceStable(merged, func(i, j int) bool {
			if merged[i].ID != merged[j].ID {
				return merged[i].ID > merged[j].ID
			}
			return merged[i].CreatedAt.After(merged[j].CreatedAt)
		})
		if len(merged) > limit {
			merged = merged[:limit]
		}
		changes = merged
	}
	if result.ReplyGuidance == "" {
		result.ReplyGuidance = relationshipReplyGuidance
	}
	if len(linkedAccounts) > 0 {
		if t.event.Kind == EventKindPrivate && userID == strings.TrimSpace(t.event.UserID) {
			result.ReplyGuidance += "目标已关联跨平台账号，好感度、互动次数、画像与 recent_changes 均已合并；recent_changes 中每条记录的 before_score/after_score 为当时单账号分值，增减以 delta 为准。"
		} else {
			result.ReplyGuidance += "目标的关系统计与近期增减已按同一个人合并；recent_changes 中每条记录的 before_score/after_score 为当时单账号分值，增减以 delta 为准；不要主动提及对方关联了哪些其他平台或账号。"
		}
	}
	return marshalToolCursorPage(ctx, len(changes), matched, func(i int) KeysetCursor {
		return KeysetCursor{At: changes[i].CreatedAt, ID: strconv.FormatInt(changes[i].ID, 10)}
	}, func(n int, page toolCursorPage) any {
		target := *result.Target
		target.RecentChanges = changes[:n]
		target.RecentChangesTotal = total
		if page.HasMore {
			target.RecentChangesPage = &page
		}
		out := result
		out.Target = &target
		return out
	})
}

func relationshipChangeReason(operation string, input map[string]any) string {
	if reason := strings.TrimSpace(configToolString(input, "reason")); reason != "" {
		return reason
	}
	if operation == "set" {
		return "主人手动设置好感度"
	}
	return "主人手动调整好感度"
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
// 抄回来；旧续接里的 <diana-at id="ID"/>、群消息原文里的 CQ 码同样可能被抄进参数。都剥掉。
func stripAccountIDMarkup(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if match := dianaMentionMarkerPattern.FindStringSubmatch(raw); match != nil {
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
