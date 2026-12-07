package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

const consoleConfigToolName = "console_config"

// ConsoleConfigManager exposes named, validated settings operations, never an
// arbitrary URL, method, SQL statement or filesystem path supplied by a model.
type ConsoleConfigManager interface {
	Catalog() any
	Read(context.Context, string, string, string) (any, error)
	Apply(context.Context, string, string, string, string, map[string]any) (any, error)
}

type pendingConsoleConfig struct {
	resource, action, target, messageID string
	payload                             map[string]any
	expires                             time.Time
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

type dianaConsoleConfigTool struct {
	runtime *Runtime
	event   MessageEvent
}

func (t *dianaConsoleConfigTool) Name() string { return consoleConfigToolName }
func (t *dianaConsoleConfigTool) Description() string {
	return "管理控制台配置：机器人全部可编辑字段（含各用途模型完整路由、思考强度、权重、后备、排序、分组和参数）、提供商、插件凭据、缓存、媒体保留、访问安全、登录会话、受信应用，以及浏览器来源、浏览器控制、桌面控制、内置浏览器、自动更新和群风格学习等全局开关（config.yaml 启动项用 runtime_config）。先 catalog/get 查询。apply 提交改动：主人要改的普通设置当场生效；连接参数、凭据、身份与权限、全局开关和机器人增删只返回脱敏预览（pending=true），等用户在同一会话后续消息同意（怎么说都行）后再 confirm，无需确认码。每次只确认最后一份预览；密钥和 URL 不得回显。"
}
func (t *dianaConsoleConfigTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("查询、提交、确认或放弃修改", "catalog", "get", "apply", "confirm", "discard"),
		"resource":  toolStringParam("catalog 返回的资源名"),
		"action":    toolStringParam("catalog 返回的操作名"),
		"target":    toolStringParam("资源标识；机器人默认当前机器人；插件用插件 ID，也可写插件名称或它提供的工具名"),
		"payload":   map[string]any{"type": "object", "additionalProperties": map[string]any{}, "description": "改动的字段；更新为补丁，数组按完整列表替换；不可把脱敏占位符作为新值"},
	})
}
func (t *dianaConsoleConfigTool) CanonicalOperation(input map[string]any) string {
	return configToolString(input, "operation")
}
func (t *dianaConsoleConfigTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	defer func() {
		out = secretmask.ChatConfigJSON(out)
		if err != nil {
			err = secretmask.ChatConfigError(err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r := t.runtime
	cfg := r.effectiveConfigForEvent(t.event)
	admin := isAdminChatRun(ctx)
	if !admin && !cfg.IsOwnerEvent(t.event) {
		return "", fmt.Errorf("仅机器人主人或控制台管理对话可以管理这些设置")
	}
	manager := r.consoleConfigManager()
	if manager == nil {
		return "", fmt.Errorf("当前部署未接入控制台配置管理")
	}
	op := t.CanonicalOperation(input)
	if cfg.agentSafeMode() && op != "catalog" && op != "get" && op != "discard" {
		return "", fmt.Errorf("%s", agentSafeModeDisabledMessage)
	}
	session := configPendingKey(t.event)
	if admin && t.event.ContextNamespace == "" {
		return "", fmt.Errorf("管理对话缺少会话标识，请刷新页面")
	}
	reply := func(v any) (string, error) { b, e := json.Marshal(secretmask.ChatConfigValue(v)); return string(b), e }
	resource, target := configToolString(input, "resource"), configToolString(input, "target")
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
		value, e := manager.Read(ctx, cfg.ID, resource, target)
		if e != nil {
			return "", e
		}
		return reply(value)
	case "apply":
		catalog, ok := manager.Catalog().(map[string]any)
		resourceInfo, exists := catalog[resource].(map[string]any)
		if !ok || !exists {
			return "", fmt.Errorf("未知资源，请先 catalog")
		}
		actions, _ := resourceInfo["actions"].([]string)
		valid := false
		for _, action := range actions {
			if action == configToolString(input, "action") {
				valid = true
			}
		}
		if !valid {
			return "", fmt.Errorf("不支持的操作，请先 catalog")
		}
		payload, ok := input["payload"].(map[string]any)
		if !ok {
			return "", fmt.Errorf("payload 必须是对象")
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
		var copy map[string]any
		if e = json.Unmarshal(b, &copy); e != nil {
			return "", e
		}
		if !r.consoleChangeNeedsConfirmation(resource, configToolString(input, "action"), target, copy) {
			if e := consoleModelManagementAllowed(admin, cfg, resource, copy); e != nil {
				return "", e
			}
			value, e := manager.Apply(ctx, cfg.ID, resource, configToolString(input, "action"), target, copy)
			if e != nil {
				return "", e
			}
			return reply(map[string]any{"applied": true, "resource": resource, "action": configToolString(input, "action"), "target": target, "result": value})
		}
		r.mu.Lock()
		if r.pendingConsoleConfig == nil {
			r.pendingConsoleConfig = map[string]pendingConsoleConfig{}
		}
		for k, p := range r.pendingConsoleConfig {
			if time.Now().After(p.expires) {
				delete(r.pendingConsoleConfig, k)
			}
		}
		delete(r.pendingBotFields, session)
		// 模型常在主人回「确认」的那一轮先把同一份改动再暂存一遍才 confirm。照旧换成本条
		// 消息号，紧跟着的 confirm 就成了同一条消息自确认，主人回多少次都卡住。改动原样
		// 不变时沿用最早那条消息号，本条「确认」仍算在预览之后。
		messageID := t.event.MessageID
		if current, ok := r.pendingConsoleConfig[session]; ok && current.resource == resource && current.action == configToolString(input, "action") && current.target == target && reflect.DeepEqual(current.payload, copy) {
			messageID = current.messageID
		}
		r.pendingConsoleConfig[session] = pendingConsoleConfig{resource: resource, action: configToolString(input, "action"), target: target, payload: copy, messageID: messageID, expires: time.Now().Add(pendingBotFieldsTTL)}
		r.mu.Unlock()
		preview := payload
		if resource == "plugin" {
			preview = map[string]any{}
			for key, value := range payload {
				preview[key] = value
			}
			if settings, ok := payload["settings"].(map[string]any); ok {
				hidden := map[string]any{}
				var secrets map[string]bool
				known := false
				if r.plugins != nil {
					if state, ok := r.plugins.Get(target); ok {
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
			}
		}
		return reply(map[string]any{"pending": true, "resource": resource, "action": configToolString(input, "action"), "target": target, "changes": preview, "message": "以上改动尚未生效。等发起人在后续消息里同意（怎么说都行）再 confirm；10 分钟内有效，新的暂存替换旧的。"})
	case "discard":
		r.mu.Lock()
		delete(r.pendingConsoleConfig, session)
		r.mu.Unlock()
		return reply(map[string]any{"discarded": true})
	case "confirm":
		r.mu.Lock()
		pending, ok := r.pendingConsoleConfig[session]
		if !ok || time.Now().After(pending.expires) {
			delete(r.pendingConsoleConfig, session)
			r.mu.Unlock()
			return "", fmt.Errorf("没有待确认的改动或已过期")
		}
		if t.event.MessageID == "" || t.event.MessageID == pending.messageID {
			r.mu.Unlock()
			return "", fmt.Errorf("请在下一条用户消息中确认")
		}
		delete(r.pendingConsoleConfig, session)
		r.mu.Unlock()
		if e := consoleModelManagementAllowed(admin, cfg, pending.resource, pending.payload); e != nil {
			return "", e
		}
		value, e := manager.Apply(ctx, cfg.ID, pending.resource, pending.action, pending.target, pending.payload)
		if e != nil {
			return "", e
		}
		return reply(value)
	default:
		return "", fmt.Errorf("未知操作，请先 catalog")
	}
}

// consoleModelManagementAllowed 在主人关掉「聊天内模型管理」时拦下提供商和模型分配的改动。
func consoleModelManagementAllowed(admin bool, cfg BotConfig, resource string, payload map[string]any) error {
	_, hasModelRoles := payload["model_roles"]
	_, hasGroupModel := payload["chat_model"]
	if !admin && !boolValue(cfg.OwnerLLMConfigEnabled, true) && (resource == "provider" || resource == "bot" && hasModelRoles || resource == "group" && hasGroupModel) {
		return fmt.Errorf("聊天内模型管理已关闭；请先明确启用该权限，再修改模型")
	}
	return nil
}

// consoleProviderConfirmFields 是提供商的连接与凭据字段，改错了机器人就调不通模型，
// 聊天里也就改不回来。
var consoleProviderConfirmFields = map[string]bool{"api_key": true, "base_url": true, "image_base_url": true, "headers": true}

// consoleChangeNeedsConfirmation 判断一次改动要不要等主人在后续消息里确认。
//
// 主人在聊天里说改，普通设置就当场生效：以前一律先暂存、下一条消息再确认，暂存只在
// 内存里，赶上重启就丢，主人回了「确认」也生效不了。仍然要确认的只有两类：改错了机器人
// 当场掉线或调不通模型、聊天里改不回来的连接与凭据；以及提示注入最想诱导的身份、权限、
// 控制台登录和全局开关。没认出来的资源按要确认处理。
func (r *Runtime) consoleChangeNeedsConfirmation(resource, action, target string, payload map[string]any) bool {
	switch resource {
	case "bot":
		if action != "update" {
			return true
		}
		for key := range payload {
			if botFieldNeedsConfirmation(key) {
				return true
			}
			// model_roles 在 bot_config 里只是改走 llm_config，那边本来就直接生效。
			if _, rejected := botFieldRejection(key); rejected && key != "model_roles" {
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
