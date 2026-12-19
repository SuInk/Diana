package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/applog"
)

const botConfigToolName = "bot_config"

type BotSettingsConfigSaver interface {
	SaveBotSettings(BotConfig, BotSettingsUpdate) (BotConfig, error)
}

type dianaBotConfigTool struct {
	runtime *Runtime
	event   MessageEvent
	admin   bool // Set only by the authenticated WebUI control-plane entry point.
}

func newDianaBotConfigTool(r *Runtime, event MessageEvent) *dianaBotConfigTool {
	return &dianaBotConfigTool{runtime: r, event: event}
}
func (*dianaBotConfigTool) Name() string { return botConfigToolName }
func (*dianaBotConfigTool) Description() string {
	return "读取和修改 Diana 配置。update 改日常设置：群启停、触发词、插件开关（group_settings），接话（rules 模式省 Token）、入群欢迎（welcome_enabled）、回复行为（behavior）、插件设置（plugin_settings）、其余字段（fields）；群级需主人或核验过的群管理员，机器人级仅主人。模型路由、提供商、凭据、安全、全局开关等用 catalog→get→apply，仅主人。改动直接生效，别先问；增删机器人、连接与凭据、身份与 Agent 权限、全局开关等会暂存，用户后续同意后 confirm。保存成功才报生效，不回显密钥和 URL。"
}
func (*dianaBotConfigTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, ownerTargetParams(map[string]any{
		"operation":                    toolEnumParam("get 查看；update 局部修改日常设置；catalog/apply 查询和修改控制台资源；暂存的改动等主人下条消息同意后 confirm，discard 放弃。", "get", "update", "catalog", "apply", "confirm", "discard"),
		"resource":                     toolStringParam("控制台资源名（catalog 返回）；get 带上它就按控制台资源查询。"),
		"resource_action":              toolStringParam("apply 的操作名（catalog 返回的 actions 之一，如 update、delete）。"),
		"target":                       toolStringParam("控制台资源标识；机器人默认当前机器人；插件用插件 ID，也可写插件名称或它提供的工具名。"),
		"payload":                      map[string]any{"type": "object", "additionalProperties": map[string]any{}, "description": "apply 改动的字段；更新为补丁，数组按完整列表替换；不可把脱敏占位符作为新值。"},
		"scope":                        toolEnumParam("settings 默认群聊 group、私聊 bot；诊断省略或传 bot。主人可带 group_id（另一台机器人再带 profile_id）改别的群。", "group", "bot"),
		"section":                      toolEnumParam("默认 settings：接话和欢迎设置，可局部 update；其他部分仅主人 get 脱敏诊断。", "settings", "all", "bot", "llm", "skills", "runtime", "paths"),
		"desire_level":                 toolEnumParam("回复欲望；off 关主动插话，只回 @、引用和称呼。", "off", "low", "medium", "high", "max"),
		"proactive_mode":               toolEnumParam("主动接话触发模式：semantic 调评分模型判断；rules 按本地信号调整 rule_chance 后抽签；random 按 rule_chance 固定概率抽签；mention 只回 @、引用和称呼，不主动接话。后三种不调评分模型。", "semantic", "rules", "random", "mention"),
		"rule_chance":                  toolIntParam("rules、random 模式的接话概率（百分比）：rules 以它为基础按本地信号调整，random 固定用它；100 总是接话，0 只回应明确触发。", 0, 100),
		"chat_level":                   toolEnumParam("闲聊档位，按本群近一小时的插话需求动态控制频率；always 不限频率。", "off", "minimal", "low", "medium", "high", "always"),
		"cooldown_seconds":             toolIntParam("rules、random 模式的随机接话冷却秒数，0 关闭；semantic 模式没有冷却。", 0, 3600),
		"minimum_reply_member_level":   toolIntParam("最低回复成员等级，仅 OneBot 群。", 0, maximumReplyMemberLevel),
		"welcome_enabled":              toolBoolParam("内置入群欢迎开关；重复开启仅更新配置，不创建事件任务。"),
		"welcome_message":              toolStringParam("固定欢迎词，也作为 LLM 或模板模式的回落文本。"),
		"welcome_mode":                 toolEnumParam("固定文本、随机模板或 LLM 按人设生成。", "fixed", "template", "llm"),
		"welcome_templates":            toolStringArrayParam("欢迎模板池，最多 50 条，每条最多 200 字。"),
		"welcome_llm_cooldown_seconds": toolIntParam("每群 LLM 欢迎冷却秒数；0 使用机器人或系统默认值，冷却期间回落文本。", 0, 86400),
		"behavior":                     behaviorSettingsSchema(),
		"clear_group_overrides":        toolBoolParam("仅 scope=bot 且带 behavior 时可用：同时清掉各群对这些项的单独设置，让机器人级的值在所有群生效。单独设置过的群列在返回的 behavior.group_overrides 里。"),
		"group_settings":               groupSettingsSchema(),
		"plugin":                       toolStringParam("get 时查看该插件 ID 的详细设置：可改的键、类型、选项和当前生效值。"),
		"plugin_settings":              pluginSettingsSchema(),
		"fields":                       fieldsSchema(),
		"list_fields":                  toolBoolParam("get 时列出本层可在聊天里改的配置键和当前值。"),
	}))
}

func (t *dianaBotConfigTool) Run(ctx context.Context, input map[string]any) (out string, runErr error) {
	ctx = secretmask.WithChatConfig(ctx)
	defer func() {
		out = secretmask.ChatConfigJSON(out)
		if runErr != nil {
			runErr = secretmask.ChatConfigError(runErr)
		}
	}()

	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("机器人运行时不可用")
	}
	op := t.CanonicalOperation(input)
	// 暂存待确认的改动按会话记，主人的确认从发起的会话来，所以只有 get/update 跟着换到目标群。
	if op == "get" || op == "update" {
		if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
			return "", err
		} else if moved {
			scoped := *t
			scoped.event = scopedEvent
			t = &scoped
		}
	}
	switch op {
	case "get", "update", "confirm", "discard":
	case "catalog", "apply":
		return t.runConsole(ctx, op, input)
	default:
		return "", fmt.Errorf("operation 必须为 get、update、catalog、apply、confirm 或 discard")
	}
	if op == "get" && strings.TrimSpace(configToolString(input, "resource")) != "" {
		return t.runConsole(ctx, op, input)
	}
	base, err := t.runtime.modelConfigForEvent(t.event)
	if err != nil {
		return "", err
	}
	owner := t.admin || base.IsManagerEvent(t.event)
	if op == "confirm" || op == "discard" {
		return t.resolvePendingConfig(ctx, op, owner, base)
	}
	section := strings.TrimSpace(configToolString(input, "section"))
	if section == "" {
		section = "settings"
	}
	if section != "settings" {
		if op != "get" {
			return "", fmt.Errorf("只有 section=settings 支持修改配置")
		}
		if !owner {
			return "", fmt.Errorf("只有机器人主人可以读取完整配置和运行诊断")
		}
		if scope := strings.TrimSpace(configToolString(input, "scope")); scope != "" && scope != "bot" {
			return "", fmt.Errorf("诊断查询只支持 scope=bot")
		}
		for key := range input {
			if key != "operation" && key != "section" && key != "scope" {
				return "", fmt.Errorf("诊断查询不支持参数 %q", key)
			}
		}
		return t.runtime.readConfigDiagnostics(t.event, section)
	}
	scope := strings.TrimSpace(configToolString(input, "scope"))
	if scope == "" {
		if t.event.Kind == EventKindGroup {
			scope = "group"
		} else {
			scope = "bot"
		}
	}
	if scope != "group" && scope != "bot" {
		return "", fmt.Errorf("scope 必须为 group 或 bot")
	}
	role := "bot_owner"
	var group GroupConfig
	effective := base
	if scope == "group" {
		if t.event.Kind != EventKindGroup || t.event.GroupID == "" {
			return "", fmt.Errorf("群级配置只能在当前群操作")
		}
		authEvent := t.event
		if !base.IsManagerEvent(authEvent) {
			authEvent.SenderRole = ""
		}
		role, err = t.runtime.canConfigureGroup(ctx, authEvent)
		if err != nil {
			return "", err
		}
		var ok bool
		group, ok = t.runtime.groupConfigForEvent(t.event)
		if !ok {
			group = DefaultGroupConfig(t.event.GroupID, base)
		}
		group.BotProfileID = base.ID
		effective = t.runtime.effectiveConfigForEvent(t.event)
	} else if !owner {
		return "", fmt.Errorf("只有机器人主人可以读取或修改机器人级设置")
	}
	prefs := effective.participationPreferences()
	minimum := group.MinimumReplyMemberLevel
	var stagedKeys []string
	var clearedGroups []string
	var behavior []behaviorValue
	if op == "update" {
		allowed := map[string]bool{"operation": true, "scope": true, "section": true, "desire_level": true, "chat_level": true, "proactive_mode": true, "rule_chance": true, "cooldown_seconds": true, "minimum_reply_member_level": true,
			"welcome_enabled": true, "welcome_message": true, "welcome_mode": true, "welcome_templates": true, "welcome_llm_cooldown_seconds": true,
			"behavior": true, "clear_group_overrides": true, "group_settings": true, "plugin_settings": true, "plugin": true, "fields": true, "list_fields": true}
		for key := range input {
			if !allowed[key] {
				return "", fmt.Errorf("不支持配置项 %q", key)
			}
		}
		changed := false
		if raw, ok := input["desire_level"]; ok {
			level, ok := raw.(string)
			if !ok {
				return "", fmt.Errorf("desire_level 必须是档位名称")
			}
			desire, valid := map[string]int{"off": 0, "low": 25, "medium": 50, "high": 75, "max": 100}[level]
			if !valid {
				return "", fmt.Errorf("无效回复欲望档位")
			}
			prefs.Desire = desire
			// 语义判断下关话痨就是切到「仅 @ 和提及」，重新打开时切回语义判断。
			switch {
			case level == "off" && (prefs.TriggerMode == "" || prefs.TriggerMode == triggerModeSemantic):
				prefs.TriggerMode = triggerModeMention
			case level != "off" && prefs.TriggerMode == triggerModeMention:
				prefs.TriggerMode = triggerModeSemantic
			}
			if level != "off" {
				prefs.ChatLevel = level
				if level == "max" {
					prefs.ChatLevel = "always"
				}
			}
			changed = true
		}
		if raw, exists := input["chat_level"]; exists {
			level, ok := raw.(string)
			if !ok || !validParticipationLevel(level) {
				return "", fmt.Errorf("无效评分档位 chat_level")
			}
			if level == "extreme" {
				level = "high" // 「频繁参与」已去掉，见 chatLevel
			}
			prefs.ChatLevel = level
			changed = true
		}
		if raw, ok := input["proactive_mode"]; ok {
			mode, _ := raw.(string)
			if mode != triggerModeSemantic && mode != triggerModeRules && mode != triggerModeRandom && mode != triggerModeMention {
				return "", fmt.Errorf("proactive_mode 只能是 semantic、rules、random 或 mention")
			}
			prefs.TriggerMode = mode
			changed = true
		}
		if raw, ok := input["rule_chance"]; ok {
			chance, e := groupToolInteger(raw)
			if e != nil || chance < 0 || chance > 100 {
				return "", fmt.Errorf("rule_chance 必须为 0–100 的整数")
			}
			prefs.RuleChance = chance
			changed = true
		} else if level, ok := input["desire_level"].(string); ok && (prefs.TriggerMode == triggerModeRules || prefs.TriggerMode == triggerModeRandom) {
			// 规则和普通模式不看档位，关话痨只能把概率归零；重新打开时给回默认概率。
			if level == "off" {
				prefs.RuleChance = 0
			} else if prefs.RuleChance == 0 {
				prefs.RuleChance = defaultRuleTriggerChance
			}
		}
		if raw, ok := input["cooldown_seconds"]; ok {
			seconds, e := groupToolInteger(raw)
			if e != nil || seconds < 0 || seconds > 3600 {
				return "", fmt.Errorf("cooldown_seconds 必须为 0–3600 的整数")
			}
			prefs.CooldownSeconds = seconds
			changed = true
		}
		participationChanged := changed
		var botPluginSettings map[string]map[string]any
		var pluginSettingIDs []string
		if raw, exists := input["plugin_settings"]; exists {
			patch, e := parsePluginSettingsPatch(raw)
			if e != nil {
				return "", e
			}
			for id := range patch {
				pluginSettingIDs = append(pluginSettingIDs, id)
			}
			if scope == "group" {
				group, err = t.applyGroupPluginSettings(patch, owner, group)
			} else {
				botPluginSettings, err = t.prepareBotPluginSettings(patch)
			}
			if err != nil {
				return "", err
			}
			changed = true
		}
		if raw, exists := input["group_settings"]; exists {
			group, err = t.parseGroupSettings(raw, scope, group)
			if err != nil {
				return "", err
			}
			changed = true
		}
		var fieldPatch map[string]any
		if raw, exists := input["fields"]; exists {
			fieldPatch, err = parseFieldsPatch(raw)
			if err != nil {
				return "", err
			}
			if scope == "group" {
				group, err = applyGroupFields(group, fieldPatch)
			} else {
				_, err = applyBotFields(base, fieldPatch)
			}
			if err != nil {
				return "", err
			}
			if scope != "group" {
				var staged map[string]any
				fieldPatch, staged = splitStagedBotFields(fieldPatch)
				// 拆开后立即生效的那一半要单独成立，不能依赖还在暂存里的字段。
				if fieldPatch != nil {
					if _, err := applyBotFields(base, fieldPatch); err != nil {
						return "", fmt.Errorf("不含暂存项时无法单独生效：%w", err)
					}
				}
				if staged != nil {
					t.runtime.stageBotFields(t.event, staged)
					stagedKeys = fieldKeys(staged)
				}
			}
			changed = true
		}
		if raw, ok := input["minimum_reply_member_level"]; ok {
			if scope != "group" || !IsOneBotPlatform(base.Platform) {
				return "", fmt.Errorf("最低成员等级仅适用于 OneBot 群")
			}
			minimum, err = groupToolInteger(raw)
			if err != nil || minimum < 0 || minimum > maximumReplyMemberLevel {
				return "", fmt.Errorf("最低成员等级超出范围")
			}
			changed = true
		}
		update, err := parseWelcomeSettingsUpdate(input)
		if err != nil {
			return "", err
		}
		if raw, ok := input["behavior"]; ok {
			behavior, err = parseBehaviorSettings(raw, scope)
			if err != nil {
				return "", err
			}
			update.Behavior = behavior
			changed = true
		}
		clearGroupOverrides, _ := input["clear_group_overrides"].(bool)
		if clearGroupOverrides && (scope != "bot" || len(behavior) == 0) {
			return "", fmt.Errorf("clear_group_overrides 只能在 scope=bot 修改 behavior 时使用")
		}
		if participationChanged {
			update.Participation = copyParticipation(&prefs)
		}
		fieldsSaver := t.runtime.currentConfigFieldsSaver()
		if scope != "group" && fieldsSaver == nil {
			update.Fields = fieldPatch
		}
		if !changed && !update.UpdatesWelcome() {
			return "", fmt.Errorf("至少提供一项要修改的机器人设置")
		}
		// 机器人级只改了插件设置时，不必重写机器人配置。
		botSettingsChanged := participationChanged || len(behavior) > 0 || update.UpdatesWelcome() || len(update.Fields) > 0
		if scope == "group" {
			if participationChanged {
				group.Participation = copyParticipation(&prefs)
				group.ChatInLevel = prefs.replyLevel()
				group.ChatInEnabled = boolPointer(prefs.Desire > 0)
				group.ResponseMode = ResponseModeCustom
				group.NaturalInterjectionEnabled = boolPointer(false)
			}
			group.MinimumReplyMemberLevel = minimum
			group = update.applyToGroup(group)
			group = applyBehaviorToGroup(group, effective, behavior)
			var saved GroupConfig
			var e error
			if fieldPatch != nil && fieldsSaver != nil {
				// 改了任意字段就走 WebUI 群设置的完整校验（扩展权限上限、本群模型等）。
				previous, _ := t.runtime.groupConfigForEvent(t.event)
				saved, e = fieldsSaver.SaveGroupFields(ctx, group, previous, base, owner)
			} else {
				t.runtime.mu.RLock()
				writer, ok := t.runtime.groupConfigs.(GroupConfigWriter)
				t.runtime.mu.RUnlock()
				if !ok {
					return "", fmt.Errorf("当前未接入可写的群配置存储")
				}
				saved, e = writer.SaveGroupConfig(group, base)
			}
			if e != nil {
				return "", e
			}
			if changed {
				t.runtime.recordGroupReplyPolicyChanged(ctx, t.event, role, saved)
			}
		} else {
			if botSettingsChanged {
				if err := t.runtime.saveBotSettings(base, update); err != nil {
					return "", err
				}
			}
			if fieldPatch != nil && fieldsSaver != nil {
				if _, err := fieldsSaver.SaveBotFields(ctx, base.ID, func(cfg BotConfig) (BotConfig, error) {
					return applyBotFields(cfg, fieldPatch)
				}); err != nil {
					return "", err
				}
			}
			if len(botPluginSettings) > 0 {
				if err := t.saveBotPluginSettings(ctx, botPluginSettings); err != nil {
					return "", err
				}
			}
			if clearGroupOverrides {
				clearedGroups, err = t.runtime.clearBehaviorGroupOverrides(base.ID, behaviorKeys(behavior))
				if err != nil {
					return "", err
				}
			}
		}
		if scope == "group" {
			effective = t.runtime.effectiveConfigForEvent(t.event)
		} else {
			effective, err = t.runtime.modelConfigForEvent(t.event)
			if err != nil {
				return "", err
			}
		}
		prefs = effective.participationPreferences()
		if writer := t.runtime.appLogWriter(); writer != nil {
			_ = writer.AppendLog(ctx, applog.Entry{Kind: applog.KindOperation, Level: applog.LevelInfo, Action: "bot_config_update", Message: "机器人设置已保存并生效", Actor: oneBotEventActor(t.event), Target: base.ID, Metadata: map[string]any{"scope": scope, "group_id": t.event.GroupID, "bot_profile_id": base.ID, "participation": prefs, "welcome": secretmask.ChatConfigValue(welcomeSettingsFromConfig(effective)), "behavior_keys": behaviorKeys(behavior), "plugin_ids": pluginSettingIDs, "field_keys": fieldKeys(fieldPatch)}})
		}
	}
	groupID, message := "", "已读取实际生效机器人设置"
	var behaviorView map[string]any
	if scope == "group" {
		groupID = t.event.GroupID
		if saved, ok := t.runtime.groupConfigForEvent(t.event); ok {
			group = saved
		}
		behaviorView = behaviorSettingsView(effective, &group)
	} else {
		behaviorView = behaviorSettingsView(effective, nil)
		behaviorView["group_overrides"] = t.runtime.behaviorGroupOverrides(base.ID, nil)
	}
	if op == "update" {
		message = "已保存并应用机器人设置"
		if len(clearedGroups) > 0 {
			message += fmt.Sprintf("；已清掉 %d 个群（%s）对这些项的单独设置，现在都跟随机器人", len(clearedGroups), strings.Join(clearedGroups, "、"))
		}
		if keys := behaviorKeys(behavior); scope == "bot" && len(keys) > 0 {
			if remaining := behaviorGroupIDs(t.runtime.behaviorGroupOverrides(base.ID, keys)); len(remaining) > 0 {
				message += fmt.Sprintf("；但 %d 个群（%s）单独设置了这些项，仍按群里的值，机器人级的改动在这些群不生效。要所有群都生效，带 clear_group_overrides=true 再改一次", len(remaining), strings.Join(remaining, "、"))
			}
		}
		if len(stagedKeys) > 0 {
			message = fmt.Sprintf("连接类改动 %s 已暂存，未生效；请主人在下一条消息里确认，确认后用 operation=confirm 应用（%d 分钟内有效）", strings.Join(stagedKeys, "、"), int(pendingConfigTTL/time.Minute))
		}
	}
	var pendingView any
	if scope != "group" && owner {
		if view := t.runtime.pendingConfigView(t.event); view != nil {
			pendingView = view
		}
	}
	var pluginView any
	if id := strings.TrimSpace(configToolString(input, "plugin")); id != "" {
		pluginView, err = t.pluginSettingsView(id, scope, owner, group)
		if err != nil {
			return "", err
		}
	}
	var fieldsView any
	if listFields, _ := input["list_fields"].(bool); listFields {
		if scope == "group" {
			fieldsView = editableFieldsView(group, groupFieldRejection)
		} else {
			fieldsView = editableFieldsView(PayloadFromConfig(effective), botFieldRejection)
		}
	}
	data, err := json.Marshal(map[string]any{"ok": true, "pending": pendingView, "plugin_settings": pluginView, "fields": fieldsView, "action": op, "section": section, "scope": scope, "bot_profile_id": base.ID, "group_id": groupID, "operator_role": role, "proactive": proactiveModeView(prefs), "welcome": secretmask.ChatConfigValue(welcomeSettingsFromConfig(effective)), "behavior": behaviorView, "group_settings": t.groupSettingsView(scope, group, effective), "minimum_reply_member_level": minimum, "message": message})
	return string(data), err
}

func (r *Runtime) saveBotSettings(expected BotConfig, update BotSettingsUpdate) error {
	r.modelConfigMu.Lock()
	defer r.modelConfigMu.Unlock()
	r.mu.RLock()
	saver, ok := r.configSaver.(BotSettingsConfigSaver)
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("配置存储不支持机器人设置更新")
	}
	saved, err := saver.SaveBotSettings(expected, update)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.profileConfigs == nil {
		r.profileConfigs = map[string]BotConfig{}
	}
	r.profileConfigs[saved.ID] = saved
	r.updatedAt = time.Now()
	return nil
}

// CanonicalOperation 是 Run 实际执行的操作，按操作拦截时用同一套换算。
func (*dianaBotConfigTool) CanonicalOperation(input map[string]any) string {
	return strings.TrimSpace(configToolString(input, "operation"))
}

// proactiveModeView 是给模型看的接话设置：只列当前模式下真正参与判定的值。
//
// 不能把 ParticipationPreferences 原样交出去：里面还留着旧版的 desire/social/followup
// 和 0–100 的 relevance/substance 门槛，现行判定不读它们，模型却会当成生效参数念给
// 群友听。旧配置的 participation.trigger_mode 是空的，单独摆出模式也免得模型只看到
// 群设置里的触发词档位，把它当成全部的「触发模式」。
func proactiveModeView(p ParticipationPreferences) map[string]any {
	if p.TriggerMode == triggerModeMention {
		if window, messages, ok := p.mentionFollowupWindow(); ok {
			return map[string]any{"mode": triggerModeMention, "label": "仅 @ 和提及", "followup_minutes": int(window / time.Minute), "followup_messages": messages,
				"note": "只回应 @、引用回复和命中的称呼，不主动闲聊；机器人说话后 followup_minutes 分钟内或之后头 followup_messages 条消息里（0 表示该项不算），没点名的消息调用接话评分模型判断是不是在跟它说话；chat_level、rule_chance 不生效"}
		}
		return map[string]any{"mode": triggerModeMention, "label": "仅 @ 和提及", "note": "只回应 @、引用回复和命中的称呼，从不主动接话，不调用接话评分模型；chat_level、rule_chance 不生效"}
	}
	if p.TriggerMode == triggerModeRandom {
		return map[string]any{"mode": triggerModeRandom, "label": "普通（固定概率，省 Token）", "rule_chance": p.RuleChance, "cooldown_seconds": p.CooldownSeconds,
			"note": "未被点名的消息不调用接话评分模型，每条都按 rule_chance 固定概率抽签，不看上下文；chat_level 不生效"}
	}
	if p.TriggerMode == triggerModeRules {
		return map[string]any{"mode": triggerModeRules, "label": "规则触发（省 Token）", "rule_chance": p.RuleChance, "cooldown_seconds": p.CooldownSeconds,
			"note": "未被点名的消息不调用接话评分模型，以 rule_chance 为基础概率、按本地信号调整后抽签；chat_level 不生效"}
	}
	chat := p.chatLevel()
	view := map[string]any{"mode": triggerModeSemantic, "label": "语义判断", "chat_level": chat,
		"note": "未被点名的消息调用一次接话评分模型，模型只给两项：是否在跟机器人说话（是/否）和闲聊分（0–1）。判为在跟机器人说话就接；否则闲聊分达到 chat_level 的门槛才接。没有其他门槛或欲望参数；改成 proactive_mode=rules 可省掉这次评分调用"}
	if threshold, ok := chatLevelThresholds[chat]; ok {
		view["chat_threshold"] = threshold
	}
	return view
}

func behaviorGroupIDs(overrides []behaviorGroupOverride) []string {
	ids := make([]string, 0, len(overrides))
	for _, override := range overrides {
		ids = append(ids, override.GroupID)
	}
	return ids
}

// behaviorGroupOverrides 列出这台机器人单独设置了 keys 的群；存储列不出群时为空。
func (r *Runtime) behaviorGroupOverrides(profileID string, keys []string) []behaviorGroupOverride {
	r.mu.RLock()
	lister, _ := r.groupConfigs.(groupConfigLister)
	r.mu.RUnlock()
	if lister == nil {
		return []behaviorGroupOverride{}
	}
	return behaviorGroupOverrides(profileID, lister.Groups().Groups, keys)
}

// clearBehaviorGroupOverrides 清掉各群对 keys 的单独设置，返回改动过的群号。
func (r *Runtime) clearBehaviorGroupOverrides(profileID string, keys []string) ([]string, error) {
	overrides := r.behaviorGroupOverrides(profileID, keys)
	if len(overrides) == 0 {
		return nil, nil
	}
	r.mu.RLock()
	writer, ok := r.groupConfigs.(GroupConfigWriter)
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("当前未接入可写的群配置存储，无法清掉群级设置")
	}
	base := r.ProfileConfig(profileID)
	values := clearBehaviorValues(keys)
	cleared := make([]string, 0, len(overrides))
	for _, override := range overrides {
		group, found := writer.ConfigForGroup(profileID, override.GroupID)
		if !found {
			continue
		}
		group = applyBehaviorToGroup(group, base, values)
		if _, err := writer.SaveGroupConfig(group, base); err != nil {
			return cleared, fmt.Errorf("清掉群 %s 的单独设置失败：%w", override.GroupID, err)
		}
		cleared = append(cleared, override.GroupID)
	}
	return cleared, nil
}

func behaviorKeys(values []behaviorValue) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		keys = append(keys, value.setting.key)
	}
	return keys
}

// resolvePendingConfig 应用或放弃暂存的改动，仅主人。
func (t *dianaBotConfigTool) resolvePendingConfig(ctx context.Context, op string, owner bool, base BotConfig) (string, error) {
	if !owner {
		return "", fmt.Errorf("只有机器人主人可以确认或放弃暂存的改动")
	}
	if op == "discard" {
		message := "没有待确认的改动"
		if t.runtime.discardPendingConfig(t.event) {
			message = "已放弃暂存的改动"
		}
		data, err := json.Marshal(map[string]any{"ok": true, "action": op, "message": message})
		return string(data), err
	}
	pending, err := t.runtime.takePendingConfig(t.event)
	if err != nil {
		return "", err
	}
	if pending.resource != "" {
		manager := t.runtime.consoleConfigManager()
		if manager == nil {
			return "", fmt.Errorf("当前部署未接入控制台配置管理")
		}
		value, err := consoleConfigApply(ctx, manager, t.runtime.effectiveConfigForEvent(t.event), t.admin || isAdminChatRun(ctx), pending.resource, pending.action, pending.target, pending.payload)
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(secretmask.ChatConfigValue(value))
		return string(data), err
	}
	patch := pending.fields
	if saver := t.runtime.currentConfigFieldsSaver(); saver != nil {
		_, err = saver.SaveBotFields(ctx, base.ID, func(cfg BotConfig) (BotConfig, error) {
			return applyBotFields(cfg, patch)
		})
	} else {
		err = t.runtime.saveBotSettings(base, BotSettingsUpdate{Fields: patch})
	}
	if err != nil {
		return "", fmt.Errorf("应用失败，暂存已清空，请查询当前配置核对：%w", err)
	}
	if writer := t.runtime.appLogWriter(); writer != nil {
		_ = writer.AppendLog(ctx, applog.Entry{Kind: applog.KindOperation, Level: applog.LevelInfo, Action: "bot_config_confirm", Message: "暂存的连接类设置已确认生效", Actor: oneBotEventActor(t.event), Target: base.ID, Metadata: map[string]any{"bot_profile_id": base.ID, "field_keys": fieldKeys(patch)}})
	}
	data, err := json.Marshal(map[string]any{"ok": true, "action": op, "applied": redactedPendingPatch(patch), "message": "已确认，连接类设置已生效，连接可能短暂重连"})
	return string(data), err
}
