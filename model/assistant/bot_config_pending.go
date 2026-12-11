package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

// 连接参数（平台地址、Token、AppSecret……）、主人身份、Agent 权限、控制台账号这类
// 改动在聊天里改错了，机器人当场掉线或把人锁在外面，聊天里就再也改不回来。所以它们
// 先进暂存区，主人在后续消息里确认才生效：同一条消息里的改动和 confirm 不算数，防止
// 模型一口气自己确认。每个用户和会话只有一份暂存，update 暂存的字段和 apply 暂存的
// 控制台改动共用它，新的控制台改动替换旧暂存。

const pendingConfigTTL = 10 * time.Minute

type pendingConfigChange struct {
	// fields 是 update 暂存的机器人连接字段，同一会话里多次暂存会合并。
	fields map[string]any
	// resource 非空时是 apply 暂存的控制台改动，确认时交给 ConsoleConfigManager。
	resource, action, target string
	payload                  map[string]any
	messageID                string
	expires                  time.Time
}

var stagedBotFieldPrefixes = []string{"onebot_", "telegram_", "qq_app", "qq_sandbox", "weixin_", "imessage_"}

var stagedBotFieldKeys = map[string]bool{"platform": true, "callback_path": true, "bot_account": true, "connection_profile_id": true, "enabled": true}

// unstagedBotFieldKeys 是平台前缀下只影响回复样式或轮询节奏的开关，改错了也不会
// 掉线，直接生效。
var unstagedBotFieldKeys = map[string]bool{"telegram_rich_messages": true, "telegram_suppress_bot_messages": true, "telegram_recall_probe": true, "imessage_poll_seconds": true}

func botFieldNeedsConfirmation(key string) bool {
	if unstagedBotFieldKeys[key] {
		return false
	}
	if stagedBotFieldKeys[key] {
		return true
	}
	for _, prefix := range stagedBotFieldPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// splitStagedBotFields 拆出需要确认的字段，其余立即生效。
func splitStagedBotFields(patch map[string]any) (immediate, staged map[string]any) {
	for key, value := range patch {
		if botFieldNeedsConfirmation(key) {
			if staged == nil {
				staged = map[string]any{}
			}
			staged[key] = value
			continue
		}
		if immediate == nil {
			immediate = map[string]any{}
		}
		immediate[key] = value
	}
	return immediate, staged
}

func (r *Runtime) stageBotFields(event MessageEvent, patch map[string]any) {
	secretmask.RegisterChatConfigSecrets(patch)
	r.mu.Lock()
	defer r.mu.Unlock()
	key := configPendingKey(event)
	merged := map[string]any{}
	if current, ok := r.pendingConfig[key]; ok && current.resource == "" && time.Now().Before(current.expires) {
		maps.Copy(merged, current.fields)
	}
	maps.Copy(merged, patch)
	r.storePendingConfigLocked(key, pendingConfigChange{fields: merged, messageID: event.MessageID})
}

func (r *Runtime) stageConsoleConfig(event MessageEvent, resource, action, target string, payload map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storePendingConfigLocked(configPendingKey(event), pendingConfigChange{resource: resource, action: action, target: target, payload: payload, messageID: event.MessageID})
}

func (p pendingConfigChange) sameChange(other pendingConfigChange) bool {
	return p.resource == other.resource && p.action == other.action && p.target == other.target &&
		reflect.DeepEqual(p.fields, other.fields) && reflect.DeepEqual(p.payload, other.payload)
}

func (r *Runtime) storePendingConfigLocked(key string, change pendingConfigChange) {
	if r.pendingConfig == nil {
		r.pendingConfig = map[string]pendingConfigChange{}
	}
	now := time.Now()
	for k, p := range r.pendingConfig {
		if now.After(p.expires) {
			delete(r.pendingConfig, k)
		}
	}
	// 模型常在主人回「确认」的那一轮先把同一份改动再暂存一遍才 confirm。照旧换成本条
	// 消息号，紧跟着的 confirm 就成了同一条消息自确认，主人回多少次都卡住。改动原样
	// 不变时沿用最早那条消息号，本条「确认」仍算在预览之后。
	if current, ok := r.pendingConfig[key]; ok && current.sameChange(change) {
		change.messageID = current.messageID
	}
	change.expires = now.Add(pendingConfigTTL)
	r.pendingConfig[key] = change
}

// takePendingConfig 取出暂存并清空；确认必须来自同一用户和会话的后续消息。
func (r *Runtime) takePendingConfig(event MessageEvent) (pendingConfigChange, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := configPendingKey(event)
	pending, ok := r.pendingConfig[key]
	if !ok || time.Now().After(pending.expires) {
		delete(r.pendingConfig, key)
		return pendingConfigChange{}, fmt.Errorf("没有待确认的改动（暂存 %d 分钟后失效）", int(pendingConfigTTL/time.Minute))
	}
	if event.MessageID == "" || event.MessageID == pending.messageID {
		return pendingConfigChange{}, fmt.Errorf("暂存的改动要主人在下一条消息里明确确认后才能生效")
	}
	delete(r.pendingConfig, key)
	return pending, nil
}

func (r *Runtime) discardPendingConfig(event MessageEvent) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.pendingConfig[configPendingKey(event)]
	delete(r.pendingConfig, configPendingKey(event))
	return ok
}

// pendingConfigView 是 get 时附带的暂存预览，凭据已遮住。
func (r *Runtime) pendingConfigView(event MessageEvent) map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pending, ok := r.pendingConfig[configPendingKey(event)]
	if !ok || time.Now().After(pending.expires) {
		return nil
	}
	if pending.resource == "" {
		return map[string]any{"fields": redactedPendingPatch(pending.fields)}
	}
	return map[string]any{"resource": pending.resource, "resource_action": pending.action, "target": pending.target, "keys": fieldKeys(pending.payload)}
}

// pendingConfigStatus exposes the names of staged settings without copying
// credential values, targets, or paths from the pending change.
func (t *dianaBotConfigTool) pendingConfigStatus(ctx context.Context) string {
	if t == nil || t.runtime == nil || backgroundRunContext(ctx) || isBackgroundAgentRun(ctx) ||
		t.event.MessageID == "" || strings.TrimSpace(t.event.UserID) == "" {
		return ""
	}
	t.runtime.mu.RLock()
	pending, ok := t.runtime.pendingConfig[configPendingKey(t.event)]
	t.runtime.mu.RUnlock()
	if !ok || !time.Now().Before(pending.expires) || t.event.MessageID == pending.messageID {
		return ""
	}
	base, err := t.runtime.modelConfigForEvent(t.event)
	if err != nil || !base.IsManagerEvent(t.event) {
		return ""
	}
	view := map[string]any{"fields": fieldKeys(pending.fields)}
	if pending.resource != "" {
		view = map[string]any{"resource": pending.resource, "resource_action": pending.action}
	}
	data, err := json.Marshal(view)
	if err != nil {
		return ""
	}
	return "当前会话有暂存的配置改动。仅在本条消息明确同意这项改动时，调用 bot_config confirm。\n" + string(data)
}

// redactedPendingPatch 回显暂存内容时遮住凭据，只说改了哪些键。
func redactedPendingPatch(patch map[string]any) map[string]any {
	return secretmask.ChatConfigValue(patch).(map[string]any)
}

func configConfirmationSession(event MessageEvent) string {
	return strings.Join([]string{event.ProfileID, event.Platform, event.PlatformScope, event.ContextNamespace, string(event.Kind), event.GroupID, event.MessageThreadID}, "\x00")
}

func configPendingKey(event MessageEvent) string {
	return configConfirmationSession(event) + "\x00" + event.UserID
}
