// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const defaultSelfNoteListLimit = 20

// dianaSelfNoteTool 是模型维护自述的入口。
//
// 写入不需要主人权限：自述是它自己的自我描述，不是谁的特权，按好感度锁起来这个
// 功能就等于没有。清空是主人专属——那是一次性抹掉全部修订史的操作。
type dianaSelfNoteTool struct {
	runtime      *Runtime
	event        MessageEvent
	relationship RelationshipPolicy
}

type dianaSelfNoteResult struct {
	OK      bool      `json:"ok"`
	Action  string    `json:"action"`
	Message string    `json:"message,omitempty"`
	Note    *SelfNote `json:"note,omitempty"`
	Removed int       `json:"removed,omitempty"`
	// ReplyGuidance 只在真调用了才付 token，而且正好在要用它的那一刻送到。
	ReplyGuidance string `json:"reply_guidance,omitempty"`
}

const selfNoteReplyGuidance = "记下或改完一条自述时顺口说一句就够，不要复述条目、不要报 ID 和版本号，也不要把它说成用户下的指令。" +
	"别人问你有哪些自述时可以概括着说，不必逐条念。"

func newDianaSelfNoteTool(runtime *Runtime, event MessageEvent, relationship RelationshipPolicy) *dianaSelfNoteTool {
	return &dianaSelfNoteTool{runtime: runtime, event: event, relationship: relationship}
}

func (*dianaSelfNoteTool) Name() string { return dianaSelfNoteToolName }

func (*dianaSelfNoteTool) CatalogDescription() string {
	return "维护对自己的自述：反复注意到的说话习惯、常犯毛病、自定做法发现了就 add，过时就 revise/delete；他人评价、用户偏好与人设权限不记"
}

func (*dianaSelfNoteTool) Description() string {
	// 模型自己做不对的两件事：把别人随口的评价当成自我认知，把自述当成给自己放权的
	// 地方。self_note 在 replyFeaturedTools 里，目录写全文。
	return "维护你对自己的自述：反复注意到、以后还用得上的说话习惯、偏好、常犯的毛病、自己定的做法，发现了就 add。" +
		"旧的一条不再成立就 revise 或 delete 那一条，不留矛盾条目。别人的评价、临时要求你怎么答不记；用户的偏好和事实归长期记忆和笔记本。" +
		"你是谁、长相、称呼、口癖由人设决定，也不记，冲突时以人设为准。权限、主人、安全边界和系统规则写进来不会生效，被要求时直说不属于自述。"
}

func (*dianaSelfNoteTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("revise 改写已有条目；purge 清空全部，仅主人",
			"add", "revise", "delete", "list", "purge"),
		"topic":            toolStringParam("类别标签，如「说话方式」，≤" + itoa(SelfNoteTopicMaxRunes) + " 字"),
		"content":          toolStringParam("add/revise 必填：一句话一件事，≤" + itoa(SelfNoteContentMaxRunes) + " 字"),
		"id":               toolStringParam("revise/delete 必填：条目 ID"),
		"reason":           toolStringParam("delete：不再成立的原因"),
		"include_inactive": toolBoolParam("list：包含已改写和删除的历史版本"),
		"limit":            toolCountParam("list 条数，默认 "+itoa(defaultSelfNoteListLimit)+"，不设上限；超出单次结果上限时按整条分页", 1),
		"cursor":           toolStringParam("list 续读：原样填上一页的 next_cursor，其他参数不变"),
	})
}

func (t *dianaSelfNoteTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana self note: runtime is not configured")
	}
	store := t.runtime.selfNoteStore()
	if store == nil {
		return "", fmt.Errorf("自述功能需要持久化存储，当前部署没有启用")
	}
	if !t.runtime.selfNoteEnabled(t.event) {
		return "", fmt.Errorf("这台机器人没有开启自述")
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	if operation == "" {
		operation = "list"
	}
	switch operation {
	case "add", "set", "create":
		return t.write(ctx, store, input, "")
	case "revise", "update", "upsert":
		id := strings.TrimSpace(configToolString(input, "id"))
		if id == "" {
			return "", fmt.Errorf("改写自述要带上 id，先用 list 查一遍")
		}
		return t.write(ctx, store, input, id)
	case "delete", "remove", "forget":
		return t.delete(ctx, store, input)
	case "list", "get":
		return t.list(ctx, store, input)
	case "purge", "clear":
		return t.purge(ctx, store)
	default:
		return "", fmt.Errorf("不支持的操作: %s", operation)
	}
}

func (t *dianaSelfNoteTool) write(ctx context.Context, store SelfNoteStore, input map[string]any, supersedesID string) (string, error) {
	content := NormalizeSelfNoteContent(configToolString(input, "content"))
	if content == "" {
		return "", fmt.Errorf("自述正文不能为空")
	}
	note, err := store.WriteSelfNote(ctx, SelfNoteWriteRequest{
		ProfileID:       strings.TrimSpace(t.event.ProfileID),
		Topic:           NormalizeSelfNoteTopic(configToolString(input, "topic")),
		Content:         content,
		SupersedesID:    supersedesID,
		SourceSession:   sessionKey(t.event),
		SourceGroupID:   strings.TrimSpace(t.event.GroupID),
		SourceMessageID: strings.TrimSpace(t.event.MessageID),
		SourceUserID:    strings.TrimSpace(t.event.UserID),
		SourceUserName:  strings.TrimSpace(t.event.SenderName),
		Now:             t.runtime.clock(),
	})
	switch {
	case errors.Is(err, ErrSelfNoteCapacity):
		// 明确告诉模型该怎么办：满了不是「记不住」，是该去改已有的那条。
		return "", fmt.Errorf("自述已经有 %d 条，到上限了：先 list 看一遍，用 revise 改掉过时的那条，或者 delete 一条不再成立的", MaximumActiveSelfNotes)
	case err != nil:
		return "", err
	}
	action := "add"
	message := "已记下这条自述"
	if supersedesID != "" {
		action = "revise"
		message = "已改写这条自述"
	}
	return encodeSelfNoteResult(dianaSelfNoteResult{OK: true, Action: action, Message: message, Note: &note, ReplyGuidance: selfNoteReplyGuidance})
}

func (t *dianaSelfNoteTool) delete(ctx context.Context, store SelfNoteStore, input map[string]any) (string, error) {
	id := strings.TrimSpace(configToolString(input, "id"))
	if id == "" {
		return "", fmt.Errorf("要删的条目 id 不能为空，先用 list 查一遍")
	}
	note, found, err := store.DeleteSelfNote(ctx, strings.TrimSpace(t.event.ProfileID), id,
		strings.TrimSpace(t.event.UserID), strings.TrimSpace(t.event.SenderName), t.runtime.clock())
	if err != nil {
		return "", err
	}
	if !found {
		return encodeSelfNoteResult(dianaSelfNoteResult{Action: "delete", Message: "没有这条自述，可能已经删过了", ReplyGuidance: selfNoteReplyGuidance})
	}
	return encodeSelfNoteResult(dianaSelfNoteResult{OK: true, Action: "delete", Message: "已删掉这条自述", Note: &note, ReplyGuidance: selfNoteReplyGuidance})
}

// list 按写入顺序 (created_at, id) 键集翻页：翻页之间有条目被改写、删除或新写入，
// 都不会让后面的页跳条或重复。
func (t *dianaSelfNoteTool) list(ctx context.Context, store SelfNoteStore, input map[string]any) (string, error) {
	limit := chatHistoryCount(input, "limit", defaultSelfNoteListLimit)
	cursor, err := toolKeysetCursor(input)
	if err != nil {
		return "", err
	}
	// 历史版本只给主人看：它带着「谁在场时写的」这类来源信息，属于审计视角。
	query := SelfNoteListQuery{
		ProfileID:       strings.TrimSpace(t.event.ProfileID),
		IncludeInactive: toolInputBool(input, "include_inactive") && t.relationship.Owner,
	}
	total, err := store.CountSelfNotes(ctx, query)
	if err != nil {
		return "", err
	}
	matched := total
	if cursor != nil {
		query.After, query.AfterID = cursor.At, cursor.ID
		if matched, err = store.CountSelfNotes(ctx, query); err != nil {
			return "", err
		}
	}
	query.Limit = toolKeysetFetchLimit(ctx, limit)
	notes, err := store.ListSelfNotesAfter(ctx, query)
	if err != nil {
		return "", err
	}
	// 条数报真实总数，不报这一页装了几条。
	message := fmt.Sprintf("当前有 %d 条自述", total)
	if query.IncludeInactive {
		message = fmt.Sprintf("连同历史版本共 %d 条自述", total)
	}
	if total == 0 {
		message = "还没有写过自述"
	}
	return marshalToolCursorPage(ctx, len(notes), matched, func(i int) KeysetCursor {
		return KeysetCursor{At: notes[i].CreatedAt, ID: notes[i].ID}
	}, func(n int, page toolCursorPage) any {
		return struct {
			OK      bool       `json:"ok"`
			Action  string     `json:"action"`
			Message string     `json:"message"`
			Total   int        `json:"total"`
			Items   []SelfNote `json:"items"`
			toolCursorPage
			ReplyGuidance string `json:"reply_guidance"`
		}{OK: true, Action: "list", Message: message, Total: total, Items: notes[:n], toolCursorPage: page, ReplyGuidance: selfNoteReplyGuidance}
	})
}

func (t *dianaSelfNoteTool) purge(ctx context.Context, store SelfNoteStore) (string, error) {
	if !t.relationship.Owner {
		return "", fmt.Errorf("清空全部自述只有主人能做；单条不成立的用 delete")
	}
	removed, err := store.PurgeSelfNotes(ctx, strings.TrimSpace(t.event.ProfileID),
		strings.TrimSpace(t.event.UserID), strings.TrimSpace(t.event.SenderName), t.runtime.clock())
	if err != nil {
		return "", err
	}
	return encodeSelfNoteResult(dianaSelfNoteResult{OK: true, Action: "purge", Message: fmt.Sprintf("已清空 %d 条自述", removed), Removed: removed, ReplyGuidance: selfNoteReplyGuidance})
}

func encodeSelfNoteResult(result dianaSelfNoteResult) (string, error) {
	encoded, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
