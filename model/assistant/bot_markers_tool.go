package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type botMarkersSaver interface {
	SaveMarkedBotIDs(profileID string, ids []string) error
}

type dianaBotMarkersTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *dianaBotMarkersTool) Name() string { return "bot_markers" }
func (t *dianaBotMarkersTool) Description() string {
	return "主人管理手动机器人名单（QQ/Telegram），仅在主人明确要求标记、取消或查询时调用，不要自行给人贴机器人标签。标记后默认抑制其群消息，向本机接话时仍可回应。"
}
func (t *dianaBotMarkersTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation", "scope"}, ownerTargetParams(map[string]any{
		"operation": toolEnumParam("", "mark", "unmark", "list"),
		"scope":     toolEnumParam("bot 本机所有群，group 仅当前群。", "bot", "group"),
		"user_id":   toolStringParam("目标账号 ID，默认被引用消息的发送者；不按昵称猜。"),
	}))
}
func (t *dianaBotMarkersTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("机器人运行时不可用")
	}
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return "", err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	r := t.runtime
	baseEvent := t.event
	baseEvent.Kind = EventKindPrivate
	baseEvent.GroupID = ""
	base := r.effectiveConfigForEvent(baseEvent)
	if !base.IsManagerEvent(t.event) {
		return "", fmt.Errorf("只有本机主人或管理员可以管理机器人标记，群管理员无此权限")
	}
	scope := configToolString(input, "scope")
	if scope != "bot" && scope != "group" {
		return "", fmt.Errorf("scope 必须为 bot 或 group")
	}
	if scope == "group" && (t.event.Kind != EventKindGroup || t.event.GroupID == "") {
		return "", fmt.Errorf("群级标记只能在目标群内操作")
	}
	op := t.CanonicalOperation(input)
	if op != "list" && op != "mark" && op != "unmark" {
		return "", fmt.Errorf("operation 必须为 mark、unmark 或 list")
	}
	group, _ := r.groupConfigForEvent(t.event)
	if group.GroupID == "" {
		group = DefaultGroupConfig(t.event.GroupID, base)
	}
	group.BotProfileID = base.ID
	ids := base.MarkedBotIDs
	if scope == "group" {
		ids = group.MarkedBotIDs
	}
	id := strings.TrimSpace(configToolString(input, "user_id"))
	if op != "list" {
		if id == "" && t.event.Quoted != nil {
			id = strings.TrimSpace(t.event.Quoted.UserID)
		}
		if id == "" {
			return "", fmt.Errorf("请指定目标账号 ID 或引用目标消息")
		}
		for _, c := range id {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-') {
				return "", fmt.Errorf("目标必须是账号 ID，不能使用昵称")
			}
		}
		if op == "mark" && (id == base.OwnerID || id == base.BotAccount || id == t.event.SelfID) {
			return "", fmt.Errorf("不能将主人或本机标记为其他机器人")
		}
		ids = append([]string(nil), ids...)
		if op == "mark" {
			ids = cleanStrings(append(ids, id))
		} else {
			ids = slices.DeleteFunc(ids, func(v string) bool { return v == id })
		}
		if scope == "group" {
			group.MarkedBotIDs = ids
			r.mu.RLock()
			writer, ok := r.groupConfigs.(GroupConfigWriter)
			r.mu.RUnlock()
			if !ok {
				return "", fmt.Errorf("当前未接入可写群配置存储")
			}
			if _, err := writer.SaveGroupConfig(group, base); err != nil {
				return "", err
			}
		} else {
			var err error
			ids, err = r.updateMarkedBotID(base.ID, t.event, id, op == "mark")
			if err != nil {
				return "", err
			}
			base.MarkedBotIDs = ids
		}
	}
	result := map[string]any{"scope": scope, "operation": op, "user_id": id, "marked_bot_ids": ids, "effective_marked_bot_ids": cleanStrings(append(append([]string(nil), base.MarkedBotIDs...), group.MarkedBotIDs...))}
	encoded, err := json.Marshal(result)
	return string(encoded), err
}

func (r *Runtime) updateMarkedBotID(profileID string, actor MessageEvent, userID string, marked bool) ([]string, error) {
	saver, ok := r.configSaver.(botMarkersSaver)
	if !ok {
		return nil, fmt.Errorf("当前未接入可确认持久化结果的机器人配置存储")
	}
	var ids []string
	_, err := r.commitProfileChange(profileID, func(profile *BotConfig) error {
		if !profile.managesEvent(actor) {
			return fmt.Errorf("只有本机主人或管理员可以修改机器人标记")
		}
		if ids == nil {
			ids = append([]string(nil), profile.MarkedBotIDs...)
			if marked {
				ids = cleanStrings(append(ids, userID))
			} else {
				ids = slices.DeleteFunc(ids, func(id string) bool { return id == userID })
			}
		}
		profile.MarkedBotIDs = append([]string(nil), ids...)
		return nil
	}, func(BotConfig) error {
		return saver.SaveMarkedBotIDs(profileID, ids)
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// CanonicalOperation 是 Run 实际执行的操作，按操作拦截时用同一套换算。
func (*dianaBotMarkersTool) CanonicalOperation(input map[string]any) string {
	return configToolString(input, "operation")
}
