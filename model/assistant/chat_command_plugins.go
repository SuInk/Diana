// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sort"
	"strings"
	"time"
)

// 聊天指令由插件提供：插件在清单里声明 Commands，再实现 ChatCommandPlugin 执行。
// 核心只管一套通用规则——怎么认出指令、群里要不要点名本机、普通成员能不能用、
// 禁言时理不理、不进上下文也不经过模型——不知道具体有哪些指令。插件关着时它的
// 指令就不存在，消息照常当普通聊天走。
//
// 两种写法：
//   - slash：「/名字 参数」，群聊必须点名本机（见 inspectSlashControlCommand）。
//   - phrase：整条消息就是这个口令（大小写、前后空白和指向本机的 @ 不算），不用点名
//     也能叫醒机器人，比如 #diana。
const (
	PluginCommandSlash  = "slash"
	PluginCommandPhrase = "phrase"
)

// PluginCommandSpec 是插件清单里的一条聊天指令。
type PluginCommandSpec struct {
	// Name 对 slash 是不带斜杠的小写指令名（status），对 phrase 是整条口令（#diana）。
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Usage 是完整写法，/help 和插件页原样展示。
	Usage       string `json:"usage"`
	Description string `json:"description"`
	// MemberAllowed 为 false 时只有主人和管理员能用，普通成员发了回权限不足。
	// 关掉「响应普通成员的指令」时，普通成员发的任何指令都当没看见。
	MemberAllowed bool `json:"member_allowed,omitempty"`
	// AudienceSetting 指向插件的一个 select 设置，让主人在插件页决定谁能用：值为
	// CommandAudienceAll 时群成员可用，其余值只有主人和管理员能用。设了它就不看 MemberAllowed。
	AudienceSetting string `json:"audience_setting,omitempty"`
	// PhraseSetting 只对 phrase 指令有意义：指向插件的一个字符串设置，填了就用它代替 Name
	// 当口令，留空仍认 Name。
	PhraseSetting string `json:"phrase_setting,omitempty"`
	// RunsWhileMuted 让指令在机器人被禁言时照样执行（回复照旧发不出去）。
	// 撤回这种结果本身就是效果、不靠回话的指令才该开。
	RunsWhileMuted bool `json:"-"`
	// Timeout 是执行这条指令最多等多久，零值用默认的 defaultChatCommandTimeout。要等外部
	// 服务的指令（/model 换模型前要实测目标模型）才需要放宽。
	Timeout time.Duration `json:"-"`
}

// 指令可用范围设置的两个取值。
const (
	CommandAudienceManagers = "managers"
	CommandAudienceAll      = "all"
)

// commandAudienceSettingKey 是提供指令的插件里「可用范围」下拉框的设置键，各插件共用。
const commandAudienceSettingKey = "audience"

// commandAudienceSetting 生成插件的「可用范围」下拉框：管这个插件提供的全部指令。
// defaultValue 取插件升级前的行为，升级上来的机器人不会因此变化。
func commandAudienceSetting(defaultValue, description string) PluginSettingSpec {
	label := func(value, text string) string {
		if value == defaultValue {
			return text + "（默认）"
		}
		return text
	}
	return PluginSettingSpec{
		Key:         commandAudienceSettingKey,
		Label:       "可用范围",
		Description: description + "仍受机器人设置里「响应普通成员的指令」开关约束。",
		Type:        PluginSettingTypeSelect,
		Default:     defaultValue,
		Options: []PluginSettingOption{
			{Value: CommandAudienceManagers, Label: label(CommandAudienceManagers, "仅主人和管理员")},
			{Value: CommandAudienceAll, Label: label(CommandAudienceAll, "所有人")},
		},
	}
}

const defaultChatCommandTimeout = 20 * time.Second

func (spec PluginCommandSpec) timeout() time.Duration {
	if spec.Timeout > 0 {
		return spec.Timeout
	}
	return defaultChatCommandTimeout
}

// ChatCommandRequest 是交给插件执行的一条指令。
type ChatCommandRequest struct {
	Command PluginCommandSpec
	// Args 是指令名后面的参数，已去掉指向本机的 @。phrase 指令恒为空。
	Args  string
	Event MessageEvent
	// Manager 表示发指令的是主人或管理员。
	Manager   bool
	Settings  SettingValues
	BuildInfo BuildInfo
	// runtime 只给随包发布的官方插件用：会话重置、撤回这些指令要动运行时状态。
	runtime *Runtime
}

// ChatCommandPlugin 执行插件在清单里声明的指令，返回要发出的回复；空串表示不回话
// （冷却中、撤回成功这种结果本身就是效果的）。走到这里时权限已经由核心检查过。
type ChatCommandPlugin interface {
	RunChatCommand(ctx context.Context, req ChatCommandRequest) string
}

// chatCommandBinding 是一条已启用的指令和提供它的插件。
type chatCommandBinding struct {
	pluginID string
	plugin   ChatCommandPlugin
	spec     PluginCommandSpec
}

// coreSlashCommands 是留在核心的斜杠指令：/help 按已启用插件生成指令列表，/bind 是
// 账号关联的身份流程（见 identity_bind.go），都不随插件开关。
var coreSlashCommands = map[string]bool{"help": true, "bind": true}

// enabledChatCommands 返回这组开关下所有已启用插件的指令，按插件 ID 和清单顺序排好，
// /help 的列表因此稳定。
func (m *PluginManager) enabledChatCommands(overrides map[string]bool) []chatCommandBinding {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	ids := make([]string, 0, len(m.catalog))
	for id, plugin := range m.catalog {
		if _, ok := plugin.(ChatCommandPlugin); ok && len(m.states[id].Manifest.Commands) > 0 {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()
	sort.Strings(ids)
	var out []chatCommandBinding
	for _, id := range ids {
		if !m.EnabledWithOverrides(id, overrides) {
			continue
		}
		m.mu.RLock()
		plugin, _ := m.catalog[id].(ChatCommandPlugin)
		specs := m.states[id].Manifest.Commands
		m.mu.RUnlock()
		for _, spec := range specs {
			out = append(out, chatCommandBinding{pluginID: id, plugin: plugin, spec: spec})
		}
	}
	return out
}

// slashCommandNames 返回所有插件（不论开关）和核心的斜杠指令名，只给不看开关的粗筛用。
func (m *PluginManager) slashCommandNames() []string {
	names := make([]string, 0, len(coreSlashCommands))
	for name := range coreSlashCommands {
		names = append(names, name)
	}
	if m == nil {
		return names
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, state := range m.states {
		for _, spec := range state.Manifest.Commands {
			if spec.Kind == PluginCommandSlash {
				names = append(names, spec.Name)
			}
		}
	}
	return names
}

func (r *Runtime) enabledChatCommands(event MessageEvent) []chatCommandBinding {
	if r == nil || r.plugins == nil {
		return nil
	}
	return r.plugins.enabledChatCommands(r.pluginOverridesForEvent(event))
}

// slashCommand 找出这条事件下已启用的斜杠指令。
func (r *Runtime) slashCommand(event MessageEvent, name string) (chatCommandBinding, bool) {
	for _, binding := range r.enabledChatCommands(event) {
		if binding.spec.Kind == PluginCommandSlash && binding.spec.Name == name {
			return binding, true
		}
	}
	return chatCommandBinding{}, false
}

func (r *Runtime) slashCommandRegistered(event MessageEvent, name string) bool {
	if coreSlashCommands[name] {
		return true
	}
	_, ok := r.slashCommand(event, name)
	return ok
}

// runChatCommand 把指令交给插件执行，设置按这个会话生效的那份取。
func (r *Runtime) runChatCommand(ctx context.Context, event MessageEvent, binding chatCommandBinding, args string) string {
	_, settings, _ := r.pluginWithSettingsForEvent(binding.pluginID, event)
	return binding.plugin.RunChatCommand(ctx, ChatCommandRequest{
		Command:   binding.spec,
		Args:      args,
		Event:     event,
		Manager:   r.effectiveConfigForEvent(event).IsManagerEvent(event),
		Settings:  settings,
		BuildInfo: r.currentBuildInfo(),
		runtime:   r,
	})
}

// commandMemberAllowed 报告普通成员能不能用这条指令：清单写了 AudienceSetting 的按这个
// 会话生效的插件设置算，没写的看清单里的 MemberAllowed。
func (r *Runtime) commandMemberAllowed(event MessageEvent, binding chatCommandBinding) bool {
	if binding.spec.AudienceSetting == "" {
		return binding.spec.MemberAllowed
	}
	_, settings, _ := r.pluginWithSettingsForEvent(binding.pluginID, event)
	return settings.String(binding.spec.AudienceSetting, CommandAudienceManagers) == CommandAudienceAll
}

// commandPhrase 返回口令指令在这个会话里实际要认的那句话。
func (r *Runtime) commandPhrase(event MessageEvent, binding chatCommandBinding) string {
	if binding.spec.PhraseSetting == "" {
		return binding.spec.Name
	}
	_, settings, _ := r.pluginWithSettingsForEvent(binding.pluginID, event)
	if phrase := strings.TrimSpace(settings.String(binding.spec.PhraseSetting, "")); phrase != "" {
		return phrase
	}
	return binding.spec.Name
}

// enabledCommandPhrases 返回这个会话里已启用的口令，指令回复在 Telegram 上把它们标成等宽。
func (r *Runtime) enabledCommandPhrases(event MessageEvent) []string {
	var phrases []string
	for _, binding := range r.enabledChatCommands(event) {
		if binding.spec.Kind == PluginCommandPhrase {
			phrases = append(phrases, r.commandPhrase(event, binding))
		}
	}
	return phrases
}

// phraseCommand 判断整条消息是不是一条已启用的口令指令（如 #diana）。
//
// 回复链路上有不少环节会顺手花模型 token：长期记忆入队、跨群语义检索、语义索引、
// 话题承接解析、发送前审核。这些对一张本地拼出来的固定回复都没有意义，入口处用它
// 把这些环节短路掉。插件关着时口令只是一条普通消息，照常走原来的路径。
//
// 关掉「响应普通成员的指令」时，口令对普通成员按不存在算：不叫醒、不回复，照常当普通
// 聊天走——回一句权限不足就等于承认自己是机器人。
func (r *Runtime) phraseCommand(event MessageEvent, text string) (chatCommandBinding, bool) {
	var phrases []chatCommandBinding
	for _, binding := range r.enabledChatCommands(event) {
		if binding.spec.Kind == PluginCommandPhrase {
			phrases = append(phrases, binding)
		}
	}
	if len(phrases) == 0 {
		return chatCommandBinding{}, false
	}
	body := strings.TrimSpace(r.commandBodyText(event, text))
	for _, binding := range phrases {
		if !strings.EqualFold(body, r.commandPhrase(event, binding)) {
			continue
		}
		if strings.TrimSpace(event.UserID) != "" && r.ignoresMemberCommand(event) {
			return chatCommandBinding{}, false
		}
		if !r.commandMemberAllowed(event, binding) && !r.effectiveConfigForEvent(event).IsManagerEvent(event) {
			return chatCommandBinding{}, false
		}
		return binding, true
	}
	return chatCommandBinding{}, false
}

func (r *Runtime) phraseCommandActive(event MessageEvent, text string) bool {
	_, ok := r.phraseCommand(event, text)
	return ok
}

// replyPhraseCommand 在进入任何模型环节之前执行口令指令。handled 为 true 而回复为空
// 表示插件静默消费了这条（比如冷却中）。
func (r *Runtime) replyPhraseCommand(ctx context.Context, event MessageEvent, text string) (string, bool) {
	binding, ok := r.phraseCommand(event, text)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(r.runChatCommand(ctx, event, binding, "")), true
}

// commandBodyText 摘掉指向本机的 @ 再交给口令判断：「#diana @机器人」「@机器人 #diana」
// 都是在点名本机。只摘本机：「#diana @别的机器人」仍不算，多机器人群里不抢答。
func (r *Runtime) commandBodyText(event MessageEvent, text string) string {
	cfg := r.effectiveConfigForEvent(event)
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	body := botMentionStrippedText(event, text, botID)
	if rest, matchedSelf, _ := stripLeadingUsernameMention(body, event); matchedSelf {
		body = rest
	}
	if rest, matchedSelf := stripTrailingSelfUsernameMention(body, event); matchedSelf {
		body = rest
	}
	return body
}
