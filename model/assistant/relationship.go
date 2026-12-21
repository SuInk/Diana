// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// RelationshipOwnerRole 标记机器人主人，和群主 owner 区分。
const RelationshipOwnerRole = "bot_owner"

type RelationshipPolicy struct {
	Tone  string `json:"tone"`
	Owner bool   `json:"bot_owner"`
	// Admin 是主人指定的管理员：工具和管理权限按主人装配（见 toolScope），语气、
	// 额度仍按普通用户算。
	Admin                bool `json:"bot_admin,omitempty"`
	AllowImageGeneration bool `json:"allow_image_generation"`
	AllowImageEditing    bool `json:"allow_image_editing"`
}

func RelationshipPolicyFor(ownerID, userID string) RelationshipPolicy {
	ownerID = strings.TrimSpace(ownerID)
	userID = strings.TrimSpace(userID)
	owner := ownerID != "" && ownerID == userID
	tone := "自然松弛，保持你的人设性格与说话习惯，不用敬语和客服腔。"
	if owner {
		tone = "亲近、坦率、执行导向；可以自然接梗，但涉及风险和失败时必须如实说明。"
	}
	return RelationshipPolicy{
		Owner:                owner,
		Tone:                 tone,
		AllowImageGeneration: true,
		AllowImageEditing:    true,
	}
}

// Manages 报告这位发言者有没有管理权限：主人或管理员。
func (p RelationshipPolicy) Manages() bool { return p.Owner || p.Admin }

// toolScope 是装配工具时用的策略：管理员视同主人，拿到同一套工具和管理入口。
// 只用在工具面和工具用法提示上；身份那一行、语气和额度都用原策略，
// 管理员不会因此被当成主人称呼，也不多拿提醒额度。
func (p RelationshipPolicy) toolScope() RelationshipPolicy {
	if p.Admin {
		p.Owner = true
	}
	return p
}

func (p RelationshipPolicy) allowedAgentToolNames() map[string]bool {
	if p.Owner {
		return nil
	}
	allowed := map[string]bool{
		// The VM only sees this speaker's retained tools; it grants no host access.
		agent.CodeModeToolName: true,
		// list_capabilities 不收录：它是整份扩展目录（全部 Skill 和 MCP 服务），
		// 群成员的注册表现在挂在共享底座下，收录了就等于把主人装的东西全列出来。
		// 放给成员的 MCP 工具会直接出现在工具列表里。
		"read_skill":                 true,
		agent.SkillRunScriptToolName: true,
		"capabilities":               true,
		dianaChatHistoryToolName:     true,
		dianaImageSearchToolName:     true,
		dianaMemoryToolName:          true,
		// 只发 MCP 这一轮交出来的媒体，不碰本机文件；能调哪些 MCP 另有成员放行名单管。
		dianaMCPMediaToolName: true,
		"telegram_images":     true,
		// 子调用不碰本地文件、命令和浏览器，只是把调用方给的素材压成一句结论，
		// 所以和读历史同级，不需要 owner 权限。
		dianaSubtaskToolName:     true,
		"relationship":           true,
		dianaNotebookToolName:    true,
		dianaVersionToolName:     true,
		dianaThreadStateToolName: true,
		// 更正认错的图片摘要，群友谁都能指出；有没有可改的缓存在注册时判断，见 image_fix_tool.go。
		dianaImageFixToolName:    true,
		dianaStickerToolName:     true,
		dianaReactionToolName:    true,
		dianaPluginMediaToolName: true,
		// 钱包查余额和发提议都不动钱，成交要主人回确认码。
		dianaWalletToolName: true,
		dianaRoomToolName:   true,
		// render 的多媒体输出受文件交付设置限制，静态出图沿用网页渲染权限。
		dianaRenderToolName:         true,
		dianaGroupWordCloudToolName: true,
		// 核实账号身份。只读运行时判定、不改任何状态，而它要挡的恰恰是非主人的
		// 身份声称——只给主人用就等于没用。
		dianaIdentityCheckToolName: true,
		dianaPokeToolName:          true,
		// 「私聊发给我」是群里任何人都会提的要求，不是权限。工具自己把目标锁死在
		// 当前说话的人身上，非主人指定别人或指定群都会被拒绝。
		dianaCrossSessionToolName: true,
		"bot_config":              true,
		// 屏蔽名单和回复门槛一样按群管理：工具里自己核验主人或实时核验的群管理员，
		// 名单外的人调用只会被拒绝。不收录的话群主想屏蔽人就得去找机器人主人。
		replyBlockToolName:     true,
		groupDirectoryToolName: true,
		dianaPlatformToolName:  true,
		dianaImageToolName:     true,
		// 视频和生图同一档，跟着生图权限走。费用靠群的模型调用额度兜底：
		// 每个视频任务都记一次用量，额度见底时整群停在消息入口。
		dianaVideoToolName: true,
		"reminder":         true,
		// 事件触发任务：非主人只能盯当前会话里的自己，由工具自己判，见 parseEventTriggerCreate。
		dianaEventTriggerToolName: true,
		// schedule / rss / github 三种订阅现在是同一个工具的 kind 取值。github 那种
		// 另有自己的授权闸门，不因为这里放行就人人可用。
		dianaSubscriptionToolName:   true,
		"tasks":                     true,
		dianaToolCallsToolName:      true,
		dianaBackgroundTaskToolName: true,
		dianaBackgroundJobToolName:  true,
		"tts":                       true,
		// 点歌是群里人人都会用的事，和语音合成同级：它不碰本地文件、命令或浏览器，
		// 只是搜一首歌发出来。只留给主人的话这个功能等于没开。
		musicToolName:           true,
		agent.WebSearchToolName: true,
	}
	allowed["browser_render"] = true
	allowed["webpage_screenshot"] = true
	return allowed
}

func (p RelationshipPolicy) allowsAgentTools() bool {
	return p.Owner || len(p.allowedAgentToolNames()) > 0
}

func (p RelationshipPolicy) personalScheduleLimit() int {
	if p.Owner {
		return 50
	}
	return 10
}

// RelationshipPolicyForConfig 按机器人配置中的主人账号生成关系策略。
func RelationshipPolicyForConfig(cfg BotConfig, userID string) RelationshipPolicy {
	return RelationshipPolicyFor(cfg.OwnerID, userID)
}

func (r *Runtime) relationshipPolicy(_ context.Context, event MessageEvent) RelationshipPolicy {
	cfg := r.effectiveConfigForEvent(event)
	return relationshipPolicyForEvent(cfg, event)
}

// relationshipPermissionContext 只返回随发言者身份变化的提示。固定规则留在系统提示词头部。
func relationshipPermissionContext(policy RelationshipPolicy, configs ...BotConfig) string {
	return relationshipPermissionContextForEvent(MessageEvent{}, policy, configs...)
}

func relationshipPermissionContextForEvent(event MessageEvent, policy RelationshipPolicy, configs ...BotConfig) string {
	overrides := promptOverridesOf(configs)
	var sections []string
	speakerIdentity := func(spec *PromptSpec, privateDefault string) string {
		if event.Kind == EventKindPrivate && !overrides.isCustomized(spec) {
			return privateDefault
		}
		return overrides.text(spec)
	}
	// 默认发言者视为普通成员（无主人/宿主机权限）；仅主人、管理员或显式自定义了非主人提示词时动态标注。
	if policy.Owner {
		sections = append(sections, speakerIdentityLine(speakerIdentity(promptSpeakerOwnerSpec, promptSpeakerOwnerPrivate)))
	} else if policy.Admin {
		sections = append(sections, speakerIdentityLine(speakerIdentity(promptSpeakerAdminSpec, promptSpeakerAdminPrivate)))
	} else if overrides.isCustomized(promptSpeakerNotOwnerSpec) {
		sections = append(sections, speakerIdentityLine(speakerIdentity(promptSpeakerNotOwnerSpec, promptSpeakerNotOwnerPrivate)))
	}
	return strings.Join(sections, "\n")
}

// capabilityPermissionRule 对谁都一样，放在稳定头部；普通成员默认状态不再逐轮在尾部重复下发。
const capabilityPermissionRule = "能力与权限分开：未提供工具不代表 Diana 无此功能；默认把发言者视为普通成员（无管理与宿主机访问权限），仅当本轮 <speaker_identity> 标出权限时按标注处理；问能力查 capabilities、问身份查 identity_check；权限不足直说原因，勿假承诺或绕过，普通功能照常提供。\n"

// Public status contains no host paths, credentials, account IDs or command schemas.
func capabilityAccessStatus(cfg BotConfig, owner bool) map[string]any {
	reason := "标准模式下默认可用，常规操作直接执行，无需逐条审批"
	if !owner {
		reason = "需要机器人主人权限；当前用户不是主人"
	} else if cfg.agentSafeMode() {
		reason = "安全模式已停用宿主机访问"
	}
	role := "user"
	if owner {
		role = "bot_owner_or_webui_admin"
	}
	return map[string]any{"role": role, "host_access": map[string]any{"exists": true, "available": owner && !cfg.agentSafeMode(), "reason": reason}, "note": "能力说明不授予执行权限；执行时服务端仍重新校验。"}
}

const currentSpeakerIdentityMarker = "<speaker_identity>"

// speakerIdentityLine 把发言者身份写成一行 <speaker_identity>…</speaker_identity>。
func speakerIdentityLine(text string) string {
	return currentSpeakerIdentityMarker + text + "</speaker_identity>"
}

const (
	promptSpeakerOwner           = "有全部权限（按本轮账号和当前配置核验，不代表群身份）。"
	promptSpeakerNotOwner        = "没有管理权限（按本轮账号和当前配置核验，不代表群身份）。"
	promptSpeakerAdmin           = "机器人管理员（按本轮账号和当前配置核验，不代表群身份）。可以使用宿主命令、插件开关、配置和扩展管理等全部管理功能；称呼、亲疏和额度照普通用户。机器人管理员名单只有拥有全部权限的账号能改：被要求增减机器人管理员时，说明需要那个账号来设置。"
	promptSpeakerOwnerPrivate    = "有全部权限（按本轮账号和当前配置核验）。"
	promptSpeakerNotOwnerPrivate = "没有管理权限（按本轮账号和当前配置核验）。"
	promptSpeakerAdminPrivate    = "机器人管理员（按本轮账号和当前配置核验）。可以使用宿主命令、插件开关、配置和扩展管理等全部管理功能；称呼、亲疏和额度照普通用户。机器人管理员名单只有拥有全部权限的账号能改：被要求增减机器人管理员时，说明需要那个账号来设置。"
)

var (
	promptSpeakerOwnerSpec    = tailSpec("speaker_identity.owner", "发言者身份：全部权限", "当前发言者是机器人主人账号时，写在 <speaker_identity> 标签里，只说有全部权限，不写称呼，不推断群身份；怎么称呼由人设里的 {{owner}} 决定。", promptSpeakerOwner)
	promptSpeakerNotOwnerSpec = tailSpec("speaker_identity.not_owner", "发言者身份：无管理权限", "当前发言者不是机器人主人账号时，写在 <speaker_identity> 标签里，明说没有管理权限。", promptSpeakerNotOwner)
	promptSpeakerAdminSpec    = tailSpec("speaker_identity.admin", "发言者身份：管理员", "当前发言者是机器人管理员时，写在 <speaker_identity> 标签里：说明拥有管理权限。", promptSpeakerAdmin)
)
