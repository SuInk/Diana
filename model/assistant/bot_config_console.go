package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

// ConsoleConfigManager exposes named, validated settings operations, never an
// arbitrary URL, method, SQL statement or filesystem path supplied by a model.
type ConsoleConfigManager interface {
	Catalog() any
	Read(context.Context, string, string, string) (any, error)
	Apply(context.Context, string, string, string, string, map[string]any) (any, error)
}

func (r *Runtime) SetConsoleConfigManager(manager ConsoleConfigManager) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.consoleConfig = manager
}
func (r *Runtime) consoleConfigManager() ConsoleConfigManager {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.consoleConfig
}

// consoleProviderConfirmFields 是提供商的连接与凭据字段，改错了机器人就调不通模型，
// 聊天里也就改不回来。
var consoleProviderConfirmFields = map[string]bool{"api_key": true, "base_url": true, "image_base_url": true, "headers": true}

// consoleConfigNeedsConfirmation 判断一次改动是否要等用户在后续消息里同意。
//
// 主人在聊天里说改，普通设置当场生效。仍要确认的只有两类：改错了机器人当场掉线或调
// 不通模型、聊天里改不回来的连接与凭据（含提供商地址密钥、插件凭据）；以及提示注入最想
// 诱导的身份、权限、控制台登录、全局开关和机器人增删。没认出来的资源按要确认处理。
func (r *Runtime) consoleConfigNeedsConfirmation(resource, action, target string, payload map[string]any) bool {
	switch resource {
	case "security", "sessions", "trusted_apps":
		return true
	case "bot":
		if action != "update" {
			return true
		}
		for key := range payload {
			if botFieldNeedsConfirmation(key) || key == "owner_id" || key == "owner_login_enabled" || key == "owner_llm_config_enabled" {
				return true
			}
			if strings.HasPrefix(key, "agent_") && !botFieldAllowed[key] || strings.HasPrefix(key, "reply_account_safety_audit_") {
				return true
			}
		}
		return false
	case "group":
		for key := range payload {
			if strings.HasPrefix(key, "reply_account_safety_audit_") {
				return true
			}
		}
		return false
	case "provider":
		if action == "delete" {
			return true
		}
		for key := range payload {
			if consoleProviderConfirmFields[key] {
				return true
			}
		}
		return false
	case "plugin":
		if _, ok := payload["clear_secrets"]; ok {
			return true
		}
		settings, _ := payload["settings"].(map[string]any)
		if len(settings) == 0 {
			return false
		}
		if r.plugins == nil {
			return true
		}
		state, ok := r.plugins.Get(target)
		if !ok {
			return true
		}
		secrets := secretSettingKeys(state.Manifest.Settings)
		for key := range settings {
			if secrets[key] {
				return true
			}
		}
		return false
	case "media_cache", "history_media":
		return false
	default:
		return true
	}
}

// runConsole 处理 catalog、带 resource 的 get 和 apply：走控制台的校验和保存链路，
// 能改的比 update 多（提供商、凭据、安全、全局开关……），所以只给主人本人和已认证的
// 控制台管理对话。
func (t *dianaBotConfigTool) runConsole(ctx context.Context, op string, input map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r := t.runtime
	cfg := r.effectiveConfigForEvent(t.event)
	admin := t.admin || isAdminChatRun(ctx)
	if !admin && !cfg.IsOwnerEvent(t.event) {
		return "", fmt.Errorf("catalog、apply 和按 resource 查询仅机器人主人或控制台管理对话可用")
	}
	manager := r.consoleConfigManager()
	if manager == nil {
		return "", fmt.Errorf("当前部署未接入控制台配置管理")
	}
	if cfg.agentSafeMode() && op == "apply" {
		return "", fmt.Errorf("%s", agentSafeModeDisabledMessage)
	}
	if admin && t.event.ContextNamespace == "" {
		return "", fmt.Errorf("管理对话缺少会话标识，请刷新页面")
	}
	reply := func(v any) (string, error) { b, e := json.Marshal(secretmask.ChatConfigValue(v)); return string(b), e }
	resource, action, target := configToolString(input, "resource"), configToolString(input, "resource_action"), configToolString(input, "target")
	// 插件按 ID 存，模型常拿工具名或插件名称来问，解析不了就原样交给管理器报错。
	if resource == "plugin" && target != "" && r.plugins != nil {
		if state, e := r.resolveInstalledPlugin(t.event, target); e == nil {
			target = state.Manifest.ID
		}
	}
	switch op {
	case "catalog":
		return reply(manager.Catalog())
	case "get":
		if resource == "provider" && !admin && modelHiddenFromAll(cfg) {
			return "", fmt.Errorf("模型信息设为谁都不公开，供应商配置请到管理界面查看")
		}
		value, e := manager.Read(ctx, cfg.ID, resource, target)
		if e != nil {
			return "", e
		}
		return reply(value)
	}
	catalog, ok := manager.Catalog().(map[string]any)
	resourceInfo, exists := catalog[resource].(map[string]any)
	if !ok || !exists {
		return "", fmt.Errorf("未知资源，请先 catalog")
	}
	actions, _ := resourceInfo["actions"].([]string)
	if !slices.Contains(actions, action) {
		return "", fmt.Errorf("不支持的操作，请先 catalog")
	}
	payload, ok := input["payload"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("payload 必须是对象")
	}
	if !r.consoleConfigNeedsConfirmation(resource, action, target, payload) {
		value, e := consoleConfigApply(ctx, manager, cfg, admin, resource, action, target, payload)
		if e != nil {
			return "", e
		}
		return reply(value)
	}
	if t.event.MessageID == "" {
		return "", fmt.Errorf("缺少消息标识，不能暂存改动")
	}
	// Detach from mutable model arguments. Validation and ownership are rechecked
	// by the manager on commit against current persisted settings.
	secretmask.RegisterChatConfigSecrets(payload)
	b, e := json.Marshal(payload)
	if e != nil {
		return "", e
	}
	var detached map[string]any
	if e = json.Unmarshal(b, &detached); e != nil {
		return "", e
	}
	r.stageConsoleConfig(t.event, resource, action, target, detached)
	return reply(map[string]any{"pending": true, "resource": resource, "resource_action": action, "target": target, "changes": t.consolePreview(resource, target, payload), "message": fmt.Sprintf("这项改动改错了可能让机器人掉线或把人锁在外面，尚未生效。把预览告诉用户，等用户在后续消息里同意（怎么说都行）再 operation=confirm；%d 分钟内有效，新的暂存替换旧的。", int(pendingConfigTTL/time.Minute))})
}

// consolePreview 回显暂存的控制台改动；插件设置里的凭据和不认识的插件的值一律遮住。
func (t *dianaBotConfigTool) consolePreview(resource, target string, payload map[string]any) map[string]any {
	if resource != "plugin" {
		return payload
	}
	preview := map[string]any{}
	for key, value := range payload {
		preview[key] = value
	}
	settings, ok := payload["settings"].(map[string]any)
	if !ok {
		return preview
	}
	hidden := map[string]any{}
	var secrets map[string]bool
	known := false
	if t.runtime.plugins != nil {
		if state, ok := t.runtime.plugins.Get(target); ok {
			known = true
			secrets = secretSettingKeys(state.Manifest.Settings)
		}
	}
	for key, value := range settings {
		if !known || secrets[key] {
			hidden[key] = "[REDACTED]"
			if text, ok := value.(string); ok {
				secretmask.Register(text)
			}
		} else {
			hidden[key] = value
		}
	}
	preview["settings"] = hidden
	return preview
}

func consoleConfigApply(ctx context.Context, manager ConsoleConfigManager, cfg BotConfig, admin bool, resource, action, target string, payload map[string]any) (any, error) {
	_, hasModelRoles := payload["model_roles"]
	_, hasGroupModel := payload["chat_model"]
	if !admin && !boolValue(cfg.OwnerLLMConfigEnabled, true) && (resource == "provider" || resource == "bot" && hasModelRoles || resource == "group" && hasGroupModel) {
		return nil, fmt.Errorf("聊天内模型管理已关闭；请先明确启用该权限，再修改模型")
	}
	value, err := manager.Apply(ctx, cfg.ID, resource, action, target, payload)
	if err == nil && resource == "provider" && !admin && modelHiddenFromAll(cfg) {
		return map[string]any{"ok": true}, nil
	}
	return value, err
}
