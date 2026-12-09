// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

type PluginManifest struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Official    bool   `json:"official"`
	BuiltIn     bool   `json:"built_in"`
	// CanAskAgent allows plugin-originated events or context to start a formal
	// Agent reply turn. It is opt-in so ordinary plugins cannot make the bot
	// speak merely by returning context.
	CanAskAgent bool `json:"can_ask_agent,omitempty"`
	// Internal 标记已经内化为产品能力的插件：始终启用，且不出现在插件页。
	// 这类能力是其它功能的前提，暴露成一个可关的开关只会制造「别的插件莫名
	// 其妙不工作」的排查成本。
	Internal bool `json:"internal,omitempty"`
	// ReportsErrors 标记这个插件会把失败告诉用户（订阅抓取失败、后台任务跑挂等）。
	// 标了就自动带上「发送错误通知」开关，用户可以单独关掉某个插件的报错，而不必
	// 把整台机器人的错误提示都关掉。插件自己不用声明这个设置项，也不该自己判断它。
	ReportsErrors bool `json:"reports_errors,omitempty"`
	// DefaultDisabled 标记「随包发布但默认不开」的内置插件。内置只说明它跟着
	// 程序一起装好、不能卸载，不代表所有人都想要它——会自己开口说话的功能尤其
	// 如此，装完就生效等于替用户做了决定。用户开过一次之后由存下来的状态说了算。
	DefaultDisabled bool `json:"default_disabled,omitempty"`
	// Platforms 是插件完整支持的聊天平台。空值表示未声明，供旧版和第三方插件
	// 保持兼容；内置插件必须显式列出，WebUI 和能力知识库据此展示当前平台能力。
	Platforms     []string            `json:"platforms,omitempty"`
	PlatformNotes map[string]string   `json:"platform_notes,omitempty"`
	Permissions   []string            `json:"permissions,omitempty"`
	Settings      []PluginSettingSpec `json:"settings,omitempty"`
}

func allPluginPlatforms() []string {
	platforms := SupportedPlatforms()
	ids := make([]string, 0, len(platforms))
	for _, platform := range platforms {
		ids = append(ids, platform.ID)
	}
	return ids
}

func pluginSupportsPlatform(manifest PluginManifest, platform string) bool {
	if len(manifest.Platforms) == 0 {
		return true
	}
	return slices.Contains(manifest.Platforms, NormalizePlatformID(platform))
}

// pluginErrorNoticeSetting 是「会报错的插件」统一带上的开关键名。所有插件共用同一个
// 键，用户在不同插件页看到的是同一个语义，运行时也只有一处判断。
const pluginErrorNoticeSetting = "error_notice"

// withErrorNoticeSetting 给 ReportsErrors 的插件补上「发送错误通知」开关。
// 统一在这里加，插件清单里不用重复写，也不会有插件漏掉。
func withErrorNoticeSetting(manifest PluginManifest) PluginManifest {
	if !manifest.ReportsErrors {
		return manifest
	}
	for _, spec := range manifest.Settings {
		if spec.Key == pluginErrorNoticeSetting {
			return manifest
		}
	}
	// 必须先复制：插件返回的是自己那份清单的切片，直接 append 可能写进它的底层数组，
	// 把同一批里别的插件设置项覆盖掉（第一版就是这样让视频抽帧的开关失了效）。
	settings := make([]PluginSettingSpec, len(manifest.Settings), len(manifest.Settings)+1)
	copy(settings, manifest.Settings)
	manifest.Settings = append(settings, PluginSettingSpec{
		Key:         pluginErrorNoticeSetting,
		Label:       "发送错误通知",
		Description: "这个插件失败时是否在聊天里说明。关掉后失败仍然记入事件和日志，只是不再打扰聊天。机器人的「错误提示」关掉时，这里开着也不会发。",
		Type:        PluginSettingTypeBool,
		Default:     true,
	})
	return manifest
}

func withBuiltinPlatformSupport(manifest PluginManifest) PluginManifest {
	manifest = withErrorNoticeSetting(manifest)
	if !manifest.BuiltIn || len(manifest.Platforms) > 0 {
		return manifest
	}
	manifest.Platforms = allPluginPlatforms()
	switch manifest.ID {
	case musicPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11:  "发送 QQ 语音。",
			PlatformTelegram:   "上传 MP3，使用 Telegram 原生音乐播放器；音频准备失败时明确报错。",
			PlatformQQOfficial: "发送歌曲来源链接。",
			PlatformWeixin:     "发送歌曲来源链接。",
			PlatformIMessage:   "发送歌曲来源链接。",
		}
	case messageHistoryPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11: "支持历史、引用、撤回和原始合并转发恢复。",
			PlatformTelegram:  "支持历史和引用；撤回通知及 OneBot 合并转发恢复不可用。",
		}
	case fileParserPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11: "支持普通附件及仅提供 file_id 的群文件。",
			PlatformTelegram:  "支持带可下载地址的 Telegram 附件。",
		}
	case resolverPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11: "支持媒体直发和合并转发。",
			PlatformTelegram:  "支持图片、视频和文字直发，不使用 OneBot 合并转发。",
		}
	case stickerPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11: "支持历史图片和表情素材。",
			PlatformTelegram:  "支持 Telegram sticker 媒体入库与发送。",
		}
	case fileDeliveryPluginID:
		manifest.PlatformNotes = map[string]string{
			PlatformOneBotV11: "群聊上传群文件，私聊上传私聊文件。",
			PlatformTelegram:  "作为文档附件上传。",
		}
	}
	return manifest
}

type PluginState struct {
	Manifest              PluginManifest            `json:"manifest"`
	Installed             bool                      `json:"installed"`
	Enabled               bool                      `json:"enabled"`
	ProfileEnabled        map[string]bool           `json:"profile_enabled,omitempty"`
	ProfileSettings       map[string]map[string]any `json:"profile_settings,omitempty"`
	ProfileConfigMigrated bool                      `json:"profile_config_migrated,omitempty"`
	SharedConfigMigrated  bool                      `json:"shared_config_migrated,omitempty"`
	SharedConfigSource    string                    `json:"shared_config_source,omitempty"`
	// Settings 只保存用户显式覆盖的值，默认值以 Manifest.Settings 声明为准。
	Settings map[string]any `json:"settings,omitempty"`
	// RepoSource 只对第三方仓库插件出现：安装来源与版本，插件页据此提供更新入口。
	RepoSource *RepoPluginSource `json:"repo_source,omitempty"`
	// RuntimeStatus 只在插件列表接口里出现，见 PluginRuntimeStatus。
	RuntimeStatus *PluginRuntimeStatus `json:"runtime_status,omitempty"`
	// SecretsConfigured 只在脱敏后的响应里出现，标记哪些凭据已经配置过。
	// 明文永远不出现在读接口里。
	SecretsConfigured map[string]bool `json:"secrets_configured,omitempty"`
	// EnabledProfiles/ProfileCount 只在「全部机器人」视图的列表里出现：有几台机器人
	// 开着它、一共几台。界面据此区分全开、部分开和全关。
	EnabledProfiles *int `json:"enabled_profiles,omitempty"`
	ProfileCount    *int `json:"profile_count,omitempty"`
}

// ForProfile selects this robot's enabled state; settings are always shared.
func (s PluginState) ForProfile(profileID string) PluginState {
	if !s.Manifest.Internal && s.Manifest.ID != webSearchPluginID {
		if enabled, ok := s.ProfileEnabled[strings.TrimSpace(profileID)]; ok && strings.TrimSpace(profileID) != "" {
			s.Enabled = enabled
		}
	}
	return s
}

func (m *PluginManager) ProfileOverrides(profileID string) map[string]bool {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]bool{}
	for id, state := range m.states {
		if enabled, ok := state.ProfileEnabled[strings.TrimSpace(profileID)]; ok && strings.TrimSpace(profileID) != "" && !state.Manifest.Internal && id != webSearchPluginID {
			out[id] = enabled
		}
	}
	return out
}

// Redacted 返回可以安全交给 WebUI 的副本：凭据类设置抹掉明文，
// 只保留「是否已配置」的标记。所有对外返回 PluginState 的接口都必须走这里。
func (s PluginState) Redacted() PluginState {
	// Never expose other robots' settings or credentials in API responses.
	s.ProfileSettings = nil
	secrets := secretSettingKeys(s.Manifest.Settings)
	if len(secrets) == 0 {
		return s
	}
	out := s
	out.Settings = make(map[string]any, len(s.Settings))
	out.SecretsConfigured = make(map[string]bool, len(secrets))
	for key := range secrets {
		out.SecretsConfigured[key] = false
	}
	for key, value := range s.Settings {
		if !secrets[key] {
			out.Settings[key] = value
			continue
		}
		text, _ := value.(string)
		out.SecretsConfigured[key] = strings.TrimSpace(text) != ""
	}
	if len(out.Settings) == 0 {
		out.Settings = nil
	}
	return out
}

// RedactStates 批量脱敏。
func RedactStates(states []PluginState) []PluginState {
	out := make([]PluginState, 0, len(states))
	for _, state := range states {
		out = append(out, state.Redacted())
	}
	return out
}

type PluginRequest struct {
	TranslateResolver       func(context.Context, MessageEvent, string) (string, error) `json:"-"`
	Event                   MessageEvent                                                `json:"event"`
	RecentEvents            []MessageEvent                                              `json:"recent_events,omitempty"`
	RecallEvents            []MessageEvent                                              `json:"recall_events,omitempty"`
	Text                    string                                                      `json:"text"`
	OwnerID                 string                                                      `json:"owner_id,omitempty"`
	SandboxedBrowserEnabled bool                                                        `json:"sandboxed_browser_enabled,omitempty"`
	Channel                 Channel                                                     `json:"-"`
	LLMStore                LLMProfileStore                                             `json:"-"`
	LLMModelLister          LLMModelLister                                              `json:"-"`
	AppLogs                 applog.Writer                                               `json:"-"`
	// Settings 由 PluginManager 在调用前注入当前插件的生效设置，直接构造请求时可留空走默认值。
	Settings SettingValues `json:"-"`
	// BuildInfo 是这次运行的版本和启动时刻，由运行时在派发前填好。插件拿不到
	// Runtime，而版本号只活在构建期注入的变量里，不从这里传就只能编一个。
	BuildInfo BuildInfo `json:"-"`
}

type PluginResponse struct {
	Handled              bool              `json:"handled"`
	Context              string            `json:"context,omitempty"`
	Reply                string            `json:"reply,omitempty"`
	ImageURLs            []string          `json:"image_urls,omitempty"`
	ContextImageURLs     []string          `json:"-"`
	VideoURLs            []string          `json:"video_urls,omitempty"`
	Forward              bool              `json:"forward,omitempty"`
	NestedForward        bool              `json:"-"`
	ForwardMessages      []OutgoingMessage `json:"-"`
	ResolverResourceKeys []string          `json:"-"`
	// Files 在解析结果发出后作为文件附件逐个发送（链接解析的长文 .md）。
	Files []resolverFile `json:"-"`
	Tasks []PluginTask   `json:"-"`
	// FollowUp 让插件在内容发出后，请机器人像真人那样再自然接一句。
	// 只是一个开关：刚发出的内容已经写进历史，模型从历史里就能看到自己发了什么。
	FollowUp bool `json:"-"`
	// ContextOnlyInChat 标记 Reply 只供插件专属直发入口（如独立链接解析卡片）使用；
	// 落在普通对话回复链路时只把 Context 与媒体交给模型，不直接短路整轮对话回复。
	ContextOnlyInChat bool `json:"-"`
	RecallDisclosure  bool `json:"-"`
	// ThirdParty 标记内容来自第三方插件作者，不是 Diana 查到的事实：它以「第三方插件
	// 说明」的名义进入对话，不享有插件事实结果的权威地位。
	ThirdParty          bool           `json:"-"`
	RecallEvents        []MessageEvent `json:"-"`
	RecallReferenceTime int64          `json:"-"`
}

// PluginTask describes work that should outlive the incoming message request.
type PluginTask struct {
	// PluginID 是提交这个任务的插件，由运行时在收响应时盖戳，插件自己不用填。
	// 任务失败的提示要按这个插件的「发送错误通知」开关决定发不发。
	PluginID string
	Kind     string
	Name     string
	// Request 是这次任务要做什么（生图的操作和提示词、调研目标），落库给 tasks 查。
	Request string
	Key     string
	// SupersedeKey groups tasks where only the newest result remains useful.
	// Reserving a newer task cancels queued/running older tasks in the group.
	SupersedeKey string
	// ReuseFor keeps a completed task key reusable for a short time, preventing
	// repeated messages for the same canonical state from launching it again.
	ReuseFor time.Duration
	// Validate is checked before work starts and again before any result is sent.
	// It lets state-backed tasks discard results that became stale while running.
	Validate       func(context.Context) error
	StartedMessage string
	Timeout        time.Duration
	// Unthrottled 的任务不占子任务并发槽：后台长任务一跑几十分钟，占着槽生图、
	// OCR 就全得排队。它每一轮自己去抢主回复的并发槽，不会无上限地并发。
	Unthrottled bool
	Run         func(context.Context, PluginTaskServices) (PluginTaskResult, error)
	// Finish 在任务离开运行时时调用一次，不论跑完、失败、被顶替，还是预约后根本
	// 没跑起来（取消预约、关停时还在排队）。任务占着的外部资源（如每日生图次数的
	// 预占）靠它归还，不能只指望 Run 走到结尾。
	Finish func()
}

type PluginTaskResult struct {
	Reply    string
	Messages []OutgoingMessage
	// Delivered 表示任务在执行过程中已经把结果直接发给了用户(逐张流式发送
	// 这类),运行时不要再补一句「已完成但没有结果」。
	Delivered bool
}

type PluginTaskProgress struct {
	Phase     string
	Message   string
	Completed int
	Total     int
}

type PluginTaskServices struct {
	Generate      func(context.Context, llm.GenerateRequest) (string, error)
	GenerateReply func(context.Context, llm.GenerateRequest) (string, error)
	Report        func(PluginTaskProgress)
	// Send 让任务在执行中途就把一条结果发出去(比如逐张编辑完成一张发一张),
	// 不必攒到任务结束一次性投递。可能为 nil,用前判空。
	Send func(context.Context, OutgoingMessage) error
}

type Plugin interface {
	Manifest() PluginManifest
	Handle(ctx context.Context, req PluginRequest) (*PluginResponse, error)
}

// PluginRuntimeStatus 是插件此刻跑得怎么样：连没连上、缺什么、最近一次干了什么。
// 插件页显示它，bot_config 查插件设置时也带上它，机器人被问起时能自己说清原因。
type PluginRuntimeStatus struct {
	// Summary 是一句话结论。
	Summary string `json:"summary"`
	// Problems 是要处理的问题，每条一句，带怎么修。为空表示一切正常。
	Problems []string `json:"problems,omitempty"`
	// Recent 是最近一次活动的结果，RecentAt 是它的 Unix 秒。
	Recent   string `json:"recent,omitempty"`
	RecentAt int64  `json:"recent_at,omitempty"`
}

// RuntimeStatusPlugin 是能报运行状态的插件。返回 false 表示这时没什么可报的（比如插件关着）。
type RuntimeStatusPlugin interface {
	RuntimeStatus(ctx context.Context) (PluginRuntimeStatus, bool)
}

// PluginRuntimeStatus 取一个插件的运行状态，插件不报状态时返回 nil。
func (m *PluginManager) PluginRuntimeStatus(ctx context.Context, id string) *PluginRuntimeStatus {
	plugin, _, ok := m.PluginForConfiguration(id)
	if !ok {
		return nil
	}
	reporter, ok := plugin.(RuntimeStatusPlugin)
	if !ok {
		return nil
	}
	status, ok := reporter.RuntimeStatus(ctx)
	if !ok {
		return nil
	}
	return &status
}

type DirectTriggerPlugin interface {
	ShouldHandle(event MessageEvent, text string) bool
}

type EventObserverPlugin interface {
	Observe(ctx context.Context, event MessageEvent) MessageEvent
}

// AgentToolPlugin is implemented by plugins that add tools to the model's
// tool-calling loop. It is intentionally optional so ordinary context/reply
// plugins keep the smaller Plugin contract.
type AgentToolPlugin interface {
	AgentTools(settings SettingValues) ([]agent.Tool, error)
}

type PlatformAgentToolPlugin interface {
	AgentToolsForPlatform(platform string, settings SettingValues) ([]agent.Tool, error)
}

type AgentToolProviderPlugin interface {
	AgentTools() []agent.Tool
}

type LocalMediaSharerAwarePlugin interface {
	SetLocalMediaSharer(LocalMediaSharer)
}

// PluginStateObserver 让持有常驻资源（监听端口、后台连接）的插件跟着开关和
// 设置启停。插件的开关按机器人分，但这类资源是进程级的：只要有一台机器人开着
// 就该在跑。启动恢复、迁移、安装卸载、改开关、改设置之后都会调用，插件要自己
// 保证重复调用是幂等的。
type PluginStateObserver interface {
	PluginStateChanged(change PluginStateChange)
}

// PluginStateChange 是交给 PluginStateObserver 的一次状态快照。
type PluginStateChange struct {
	// Enabled 表示至少有一台机器人（或未单独设置的默认开关）启用了插件。
	Enabled bool
	// EnabledProfiles 是显式打开了插件的机器人，按 ID 排序。
	EnabledProfiles []string
	// Settings 是全局设置，按群覆盖不参与：进程级资源只有一份。
	Settings SettingValues
}

// SecretSettingMerger lets a plugin update one entry inside a structured
// secret without requiring the WebUI to read the other secret values back.
type SecretSettingMerger interface {
	MergeSecretSetting(key, previous, submitted string) (string, error)
}

type PluginManager struct {
	mu             sync.RWMutex
	catalog        map[string]Plugin
	states         map[string]PluginState
	builtInBrowser bool
}

var (
	ErrPluginNotFound        = errors.New("diana: plugin not found")
	ErrBuiltInPluginAction   = errors.New("diana: built-in plugins do not support install or uninstall")
	ErrInternalPluginDisable = errors.New("diana: 该能力已内置，无法停用")
)

const (
	resolverPluginID         = "official.nonebot-plugin-resolver-go"
	messageHistoryPluginID   = "official.message-history"
	sandboxedBrowserToolName = "browser_render"
	pluginSettingAskAgent    = "ask_agent"
)

// NewPluginManager 创建插件管理器并登记插件目录。
func NewPluginManager(plugins ...Plugin) *PluginManager {
	manager := &PluginManager{
		catalog: map[string]Plugin{},
		states:  map[string]PluginState{},
	}
	for _, plugin := range plugins {
		manifest := withBuiltinPlatformSupport(plugin.Manifest())
		manager.catalog[manifest.ID] = plugin
		// 内置插件默认安装并启用，普通插件后续可以通过安装接口改变状态。
		// 声明了 DefaultDisabled 的内置插件照样装好，但初始是关的。
		manager.states[manifest.ID] = PluginState{
			Manifest:  manifest,
			Installed: manifest.BuiltIn,
			Enabled:   manifest.BuiltIn && !manifest.DefaultDisabled,
		}
	}
	return manager
}

// NewDefaultPluginManager 创建包含官方内置插件的默认插件管理器。
func NewDefaultPluginManager() *PluginManager {
	capabilities := NewCapabilityKnowledgePlugin()
	manager := NewPluginManager(
		NewMessageHistoryPlugin(),
		NewResolverPlugin(nil),
		NewFileParserPlugin(nil),
		NewLLMConfigPlugin(),
		NewPlatformInterfacePlugin(),
		NewMusicPlugin(nil),
		NewWebSearchPlugin(nil),
		NewRepositoryWatchPlugin(nil),
		NewRepositoryPublishPlugin(nil),
		NewRSSWatchPlugin(nil),
		NewGroupRelationsPlugin(),
		NewStickerPlugin(),
		NewCallPlugin(),
		NewQQJoinApprovalPlugin(),
		NewFileDeliveryPlugin(),
		NewCodingAgentPlugin(),
		NewStatusCommandPlugin(),
		capabilities,
	)
	manager.builtInBrowser = true
	capabilities.setPluginStateProvider(manager.List)
	return manager
}

func (m *PluginManager) ShouldHandleWithOverrides(event MessageEvent, text string, overrides map[string]bool) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	plugins := make([]DirectTriggerPlugin, 0)
	for id, plugin := range m.catalog {
		state := m.states[id]
		enabled := state.Enabled
		if override, ok := overrides[id]; ok {
			enabled = override
		}
		trigger, ok := plugin.(DirectTriggerPlugin)
		if state.Installed && enabled && ok {
			plugins = append(plugins, trigger)
		}
	}
	m.mu.RUnlock()
	for _, plugin := range plugins {
		if plugin.ShouldHandle(event, text) {
			return true
		}
	}
	return false
}

// List 返回所有插件状态。
func (m *PluginManager) List() []PluginState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]PluginState, 0, len(m.states))
	for _, state := range m.states {
		out = append(out, state)
	}
	slices.SortFunc(out, func(a, b PluginState) int {
		if a.Manifest.BuiltIn != b.Manifest.BuiltIn {
			if a.Manifest.BuiltIn {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Manifest.ID, b.Manifest.ID)
	})
	return out
}

// ListVisible 返回面向用户的插件列表，跳过已内化为产品能力的插件。
// 它们始终启用、没有可调的开关，摆在插件页上只会让人以为可以关掉。
// 内部消费方（能力索引、Agent 能力清单）仍然用 List 看到全部。
func (m *PluginManager) ListVisible() []PluginState {
	states := m.List()
	out := make([]PluginState, 0, len(states))
	for _, state := range states {
		if state.Manifest.Internal {
			continue
		}
		out = append(out, state)
	}
	return out
}

// ListBuiltInSettings 返回已内化、但仍有可调参数的能力（文件解析、文件交付）。它们不在
// 插件页，设置摆在机器人页；插件设置所有机器人共用一份，这里也不分机器人。
func (m *PluginManager) ListBuiltInSettings() []PluginState {
	states := m.List()
	out := make([]PluginState, 0, 2)
	for _, state := range states {
		if state.Manifest.Internal && state.Installed && len(state.Manifest.Settings) > 0 {
			out = append(out, state)
		}
	}
	return out
}

func (m *PluginManager) ListVisibleForProfile(profileID string) []PluginState {
	states := m.ListVisible()
	for i := range states {
		states[i] = states[i].ForProfile(profileID)
	}
	return states
}

// Get 按 ID 返回单个插件状态。
func (m *PluginManager) Get(id string) (PluginState, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state, ok := m.states[id]
	return state, ok
}

// EnabledWithOverrides reports the effective plugin switch for one event.
func (m *PluginManager) EnabledWithOverrides(id string, overrides map[string]bool) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	state, ok := m.states[id]
	if !ok || !state.Installed {
		return false
	}
	// 已内化的能力不接受任何层级的关闭，群级覆盖也一样。
	if state.Manifest.Internal {
		return true
	}
	if enabled, overridden := overrides[id]; overridden {
		return enabled
	}
	return state.Enabled
}

func (m *PluginManager) Enabled(id string) bool {
	return m.EnabledWithOverrides(id, nil)
}

// PluginWithSettings returns one installed plugin and an immutable snapshot of
// its effective settings. Event-bound tools use this without exposing secrets
// to the model or requiring the plugin tool interface to know the chat target.
func (m *PluginManager) PluginWithSettings(id string, overrides map[string]bool) (Plugin, SettingValues, bool) {
	return m.PluginWithSettingsForGroup(id, overrides, nil)
}

// PluginForConfiguration returns an installed plugin and its scoped
// settings even when the plugin is disabled. Settings pages use this for
// diagnostics: a user should be able to test credentials before enabling the
// capability.
func (m *PluginManager) PluginForConfiguration(id string, profiles ...string) (Plugin, SettingValues, bool) {
	if m == nil {
		return nil, nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	plugin, ok := m.catalog[id]
	state := m.states[id]
	if !ok || !state.Installed {
		return nil, nil, false
	}
	if len(profiles) > 0 {
		state = state.ForProfile(profiles[0])
	}
	return plugin, effectivePluginSettingsForGroup(state.Manifest.Settings, state.Settings, nil), true
}

// PluginWithSettingsForGroup returns one plugin with settings resolved in the
// order defaults -> global overrides -> group overrides.
func (m *PluginManager) PluginWithSettingsForGroup(id string, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) (Plugin, SettingValues, bool) {
	if m == nil {
		return nil, nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	plugin, ok := m.catalog[id]
	state := m.states[id]
	enabled := state.Enabled
	if override, present := enabledOverrides[id]; present {
		enabled = override
	}
	if !ok || !state.Installed || !enabled {
		return nil, nil, false
	}
	return plugin, scopedPluginSettings(state, settingOverrides), true
}

// ValidateGroupSettingOverrides validates and normalizes explicit per-group
// values. Secret fields are intentionally rejected and continue to inherit
// the global plugin configuration.
func (m *PluginManager) ValidateGroupSettingOverrides(overrides PluginSettingOverrides) (PluginSettingOverrides, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	if m == nil {
		return nil, fmt.Errorf("diana: plugin manager is not configured")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := PluginSettingOverrides{}
	for id, values := range overrides {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("diana: plugin ID cannot be empty")
		}
		plugin, ok := m.catalog[id]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, id)
		}
		// 联网搜索只在全局配置里设，群里不再覆盖；旧存档带过来的直接丢弃。
		if id == webSearchPluginID {
			continue
		}
		normalized, err := normalizeGroupPluginSettings(plugin.Manifest().Settings, values)
		if err != nil {
			return nil, fmt.Errorf("diana: plugin %q group settings: %w", id, err)
		}
		if len(normalized) > 0 {
			out[id] = normalized
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// SanitizeGroupSettingOverrides returns a safe snapshot for runtime use or API
// responses. Unknown plugins, stale keys, invalid values, and secrets vanish.
func (m *PluginManager) SanitizeGroupSettingOverrides(overrides PluginSettingOverrides) PluginSettingOverrides {
	if m == nil || len(overrides) == 0 {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := PluginSettingOverrides{}
	for id, values := range overrides {
		id = strings.TrimSpace(id)
		plugin, ok := m.catalog[id]
		if !ok {
			continue
		}
		if id == webSearchPluginID {
			continue
		}
		sanitized := sanitizeGroupPluginSettings(plugin.Manifest().Settings, values)
		if len(sanitized) > 0 {
			out[id] = sanitized
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PersistedPluginState 是落库的插件状态，只保存用户改得动的部分。
//
// Manifest 由代码声明，启动时按当前版本重建，存一份旧的只会在排查时误导。
// 普通插件按机器人保存开关；联网搜索使用独立的全局开关。
type PersistedPluginState struct {
	Installed bool `json:"installed"`
	// Enabled 保存联网搜索全局开关，也兼容升级前普通插件的迁移数据。
	// 普通插件的新快照不再写，为空表示按插件自己声明的默认值起步。
	Enabled               *bool                     `json:"enabled,omitempty"`
	ProfileEnabled        map[string]bool           `json:"profile_enabled,omitempty"`
	ProfileSettings       map[string]map[string]any `json:"profile_settings,omitempty"`
	ProfileConfigMigrated bool                      `json:"profile_config_migrated,omitempty"`
	SharedConfigMigrated  bool                      `json:"shared_config_migrated,omitempty"`
	SharedConfigSource    string                    `json:"shared_config_source,omitempty"`
	Settings              map[string]any            `json:"settings,omitempty"`
}

// Snapshot 返回插件状态快照用于持久化。
func (m *PluginManager) Snapshot() map[string]PersistedPluginState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked()
}

func (m *PluginManager) snapshotLocked() map[string]PersistedPluginState {
	out := make(map[string]PersistedPluginState, len(m.states))
	for id, state := range m.states {
		var enabled *bool
		if id == webSearchPluginID {
			enabled = boolPointer(state.Enabled)
		}
		out[id] = PersistedPluginState{
			Enabled:               enabled,
			Installed:             state.Installed,
			ProfileEnabled:        maps.Clone(state.ProfileEnabled),
			ProfileSettings:       cloneProfileSettings(state.ProfileSettings),
			ProfileConfigMigrated: state.ProfileConfigMigrated,
			SharedConfigMigrated:  state.SharedConfigMigrated,
			SharedConfigSource:    state.SharedConfigSource,
			Settings:              clonePluginValues(state.Settings),
		}
	}
	return out
}

// Restore 从持久化状态恢复插件开关。
func (m *PluginManager) Restore(states map[string]PersistedPluginState) {
	defer m.notifyAllStateObservers()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, plugin := range m.catalog {
		current := m.states[id]
		current.Manifest = plugin.Manifest()
		// 插件以自己声明的默认值起步，再由每个机器人的开关覆盖。
		current.Enabled = !current.Manifest.DefaultDisabled
		if saved, ok := states[id]; ok {
			current.Installed = saved.Installed
			if saved.Enabled != nil && (!saved.ProfileConfigMigrated || id == webSearchPluginID) {
				// 升级前的数据里，全局开关就是各机器人开关的来源，迁移之前要留着。
				current.Enabled = *saved.Enabled
			}
			current.ProfileEnabled = maps.Clone(saved.ProfileEnabled)
			current.ProfileConfigMigrated = saved.ProfileConfigMigrated
			current.SharedConfigMigrated = saved.SharedConfigMigrated
			current.SharedConfigSource = saved.SharedConfigSource
			// 历史数据可能包含已下线的设置键或非法值，恢复时按当前声明清洗。
			current.Settings = sanitizePluginSettings(current.Manifest.Settings, saved.Settings)
			current.ProfileSettings = make(map[string]map[string]any, len(saved.ProfileSettings))
			for profile, settings := range saved.ProfileSettings {
				current.ProfileSettings[profile] = sanitizePluginSettings(current.Manifest.Settings, settings)
			}
		}
		if current.Manifest.BuiltIn {
			// 内置插件不能被彻底卸载，但允许用户在 WebUI 里关闭启用状态。
			current.Installed = true
			if _, saved := states[id]; current.Manifest.DefaultDisabled && !saved {
				// 默认关闭的内置插件没有存过状态，就保持关闭。这里不能套用
				// 下面那条「没存过 disabled 就打开」——那条的前提是默认开启。
				current.Enabled = false
			} else if !current.Manifest.DefaultDisabled && !savedStateDisabled(states, id) {
				current.Enabled = true
			}
		}
		m.states[id] = current
		registerPluginSecrets(current)
	}
}

// RegisterPlugin 动态登记一个插件实例（用于第三方仓库插件）。同 ID 已存在
// 时替换实现并保留既有状态，更新流程依赖这一点不丢用户的开关与设置。
// official. 前缀保留给内置插件，第三方声明会被拒绝。
func (m *PluginManager) RegisterPlugin(p Plugin) error {
	if m == nil || p == nil {
		return fmt.Errorf("diana: plugin is nil")
	}
	manifest := withBuiltinPlatformSupport(p.Manifest())
	if strings.HasPrefix(manifest.ID, "official.") && !manifest.BuiltIn {
		return fmt.Errorf("diana: plugin id prefix official. is reserved for built-in plugins")
	}
	defer m.notifyStateObserver(manifest.ID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if previous := m.catalog[manifest.ID]; previous != nil {
		closeRepoPluginRuntime(previous, "")
	}
	if state, ok := m.states[manifest.ID]; ok {
		// 已登记的内置插件不能被外来插件顶替。判据是「登记表里这个 ID 已经是
		// 内置的」，不是 ID 前缀——前缀只是命名约定，group_relations 就是个
		// 不带 official. 前缀的内置插件，只看前缀等于给它留了个后门：第三方
		// 清单写成这个 ID 就能换掉插件对象，还继承它已配好的设置。
		if state.Manifest.BuiltIn && !manifest.BuiltIn {
			return fmt.Errorf("%w: %s 是内置插件，不能被第三方插件替换", ErrBuiltInPluginAction, manifest.ID)
		}
		state.Manifest = manifest
		m.states[manifest.ID] = state
	} else {
		m.states[manifest.ID] = PluginState{Manifest: manifest}
	}
	m.catalog[manifest.ID] = p
	return nil
}

// UnregisterPlugin 移除动态登记的插件及其状态。内置插件不能通过这个接口
// 摘掉——它们随程序编译，只能由代码决定存废。
func (m *PluginManager) UnregisterPlugin(id string) error {
	if m == nil {
		return ErrPluginNotFound
	}
	m.mu.Lock()
	state, ok := m.states[id]
	if !ok {
		m.mu.Unlock()
		return ErrPluginNotFound
	}
	if state.Manifest.BuiltIn {
		m.mu.Unlock()
		return ErrBuiltInPluginAction
	}
	plugin := m.catalog[id]
	closeRepoPluginRuntime(m.catalog[id], "")
	delete(m.catalog, id)
	delete(m.states, id)
	m.mu.Unlock()
	// 摘掉之后管理器里已经查不到它，只能在这里直接告诉它停下。
	if observer, ok := plugin.(PluginStateObserver); ok {
		observer.PluginStateChanged(PluginStateChange{})
	}
	return nil
}

// Install 安装并启用指定插件。
func (m *PluginManager) Install(id string) (PluginState, error) {
	defer m.notifyStateObserver(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	plugin, ok := m.catalog[id]
	if !ok {
		return PluginState{}, ErrPluginNotFound
	}
	state := m.states[id]
	state.Manifest = withBuiltinPlatformSupport(plugin.Manifest())
	if state.Manifest.BuiltIn {
		return state, ErrBuiltInPluginAction
	}
	state.Installed = true
	state.Enabled = true
	m.states[id] = state
	return state, nil
}

// Uninstall 卸载并关闭指定插件。
func (m *PluginManager) Uninstall(id string) (PluginState, error) {
	defer m.notifyStateObserver(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	plugin, ok := m.catalog[id]
	if !ok {
		return PluginState{}, ErrPluginNotFound
	}
	state := m.states[id]
	state.Manifest = withBuiltinPlatformSupport(plugin.Manifest())
	if state.Manifest.BuiltIn {
		return state, ErrBuiltInPluginAction
	}
	state.Installed = false
	state.Enabled = false
	closeRepoPluginRuntime(plugin, "")
	m.states[id] = state
	return state, nil
}

// UpdateSettings 校验并整体替换插件的设置覆盖值，传入空 map 表示恢复全部默认。
// 凭据类设置不会被这个接口清空，要清除请用 UpdateSettingsWithClears。
func (m *PluginManager) UpdateSettings(id string, values map[string]any) (PluginState, error) {
	return m.UpdateSettingsWithClears(id, values, nil)
}

// UpdateSettingsWithClears 在保存设置的同时显式清除指定的凭据。
//
// 凭据的保留规则：读接口只回传「是否已配置」，前端既可能提交空串、也可能
// 整个键都不提交（值等于默认值时会被过滤掉）。这两种都必须视为「没改动」，
// 否则用户改一下超时时间就会把 Cookie 弄丢；真要清除只能走 clear 参数。
func (m *PluginManager) UpdateSettingsWithClears(id string, values map[string]any, clear []string) (PluginState, error) {
	return m.UpdateSettingsForProfile(id, "", values, clear)
}

func (m *PluginManager) UpdateSettingsForProfile(id, profileID string, values map[string]any, clear []string) (PluginState, error) {
	defer m.notifyStateObserver(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	plugin, ok := m.catalog[id]
	if !ok {
		return PluginState{}, ErrPluginNotFound
	}
	manifest := withBuiltinPlatformSupport(plugin.Manifest())
	if id == webSearchPluginID {
		for _, key := range []string{searchProvidersSetting, searchProviderKeysSetting, searchProviderOrderSetting} {
			if value, exists := values[key]; exists && strings.TrimSpace(fmt.Sprint(value)) != "" {
				return PluginState{}, fmt.Errorf("搜索提供商和路由请通过统一配置页面修改")
			}
			if slices.Contains(clear, key) {
				return PluginState{}, fmt.Errorf("搜索提供商和路由请通过统一配置页面修改")
			}
		}
	}
	if len(manifest.Settings) == 0 {
		return PluginState{}, fmt.Errorf("diana: plugin %q has no configurable settings", id)
	}
	normalized, err := normalizePluginSettings(manifest.Settings, values)
	if err != nil {
		return PluginState{}, err
	}
	state := m.states[id]
	state.Manifest = manifest
	profileID = strings.TrimSpace(profileID)
	previousSettings := state.Settings
	if id == webSearchPluginID {
		for _, key := range []string{searchProvidersSetting, searchProviderKeysSetting} {
			if previous, exists := previousSettings[key]; exists {
				if normalized == nil {
					normalized = map[string]any{}
				}
				normalized[key] = previous
			}
		}
	}
	cleared := map[string]bool{}
	for _, key := range clear {
		cleared[strings.TrimSpace(key)] = true
	}
	for key := range secretSettingKeys(manifest.Settings) {
		if cleared[key] {
			delete(normalized, key)
			continue
		}
		// 空串和「整个键没提交」都表示没改动，沿用已存的值。
		if text, _ := normalized[key].(string); strings.TrimSpace(text) != "" {
			if merger, ok := plugin.(SecretSettingMerger); ok {
				previous, _ := previousSettings[key].(string)
				merged, err := merger.MergeSecretSetting(key, previous, text)
				if err != nil {
					return PluginState{}, err
				}
				normalized[key] = merged
			}
			continue
		}
		if previous, ok := previousSettings[key]; ok {
			if normalized == nil {
				normalized = map[string]any{}
			}
			normalized[key] = previous
		} else {
			delete(normalized, key)
		}
	}
	state.Settings = normalized
	closeRepoPluginRuntime(plugin, "")
	m.states[id] = state
	registerPluginSecrets(state)
	return state.ForProfile(profileID), nil
}

func (m *PluginManager) SetEnabledForProfile(id, profileID string, enabled bool) (PluginState, error) {
	defer m.notifyStateObserver(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	plugin, ok := m.catalog[id]
	if !ok {
		return PluginState{}, ErrPluginNotFound
	}
	state := m.states[id]
	state.Manifest = withBuiltinPlatformSupport(plugin.Manifest())
	if !state.Installed {
		return state, fmt.Errorf("diana: plugin %q is not installed", id)
	}
	if state.Manifest.Internal && !enabled {
		return state, ErrInternalPluginDisable
	}
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return PluginState{}, fmt.Errorf("插件开关必须指定机器人")
	}
	// Copy on write keeps previously returned snapshots stable during saves.
	state.ProfileEnabled = maps.Clone(state.ProfileEnabled)
	if state.ProfileEnabled == nil {
		state.ProfileEnabled = map[string]bool{}
	}
	state.ProfileEnabled[profileID] = enabled
	if !enabled {
		closeRepoPluginRuntime(plugin, profileID)
	}
	m.states[id] = state
	return state.ForProfile(profileID), nil
}

// notifyStateObserver 在放锁之后通知插件：插件启停资源可能要等协程退出，
// 不能占着管理器的锁。
func (m *PluginManager) notifyStateObserver(id string) {
	if m == nil {
		return
	}
	m.mu.RLock()
	plugin, ok := m.catalog[id]
	state := m.states[id]
	m.mu.RUnlock()
	observer, isObserver := plugin.(PluginStateObserver)
	if !ok || !isObserver {
		return
	}
	observer.PluginStateChanged(pluginStateChange(state))
}

func pluginStateChange(state PluginState) PluginStateChange {
	change := PluginStateChange{Settings: effectivePluginSettingsForGroup(state.Manifest.Settings, state.Settings, nil)}
	if !state.Installed {
		return change
	}
	change.Enabled = state.Enabled
	for profile, enabled := range state.ProfileEnabled {
		if enabled && strings.TrimSpace(profile) != "" {
			change.Enabled = true
			change.EnabledProfiles = append(change.EnabledProfiles, profile)
		}
	}
	slices.Sort(change.EnabledProfiles)
	return change
}

func (m *PluginManager) notifyAllStateObservers() {
	if m == nil {
		return
	}
	m.mu.RLock()
	ids := make([]string, 0, len(m.catalog))
	for id, plugin := range m.catalog {
		if _, ok := plugin.(PluginStateObserver); ok {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()
	for _, id := range ids {
		m.notifyStateObserver(id)
	}
}

// CanAskAgent reports whether an installed, enabled plugin may turn a
// plugin-originated background event into a formal Agent reply turn.
func (m *PluginManager) CanAskAgent(id string, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	plugin, ok := m.catalog[id]
	if !ok {
		return false
	}
	state := m.states[id]
	enabled := state.Enabled
	if override, overridden := enabledOverrides[id]; overridden {
		enabled = override
	}
	manifest := withBuiltinPlatformSupport(plugin.Manifest())
	settings := scopedPluginSettings(state, settingOverrides)
	return state.Installed && enabled && manifest.CanAskAgent && settings.Bool(pluginSettingAskAgent, true)
}

// Run 依次执行已安装且启用的插件。
func (m *PluginManager) Run(ctx context.Context, req PluginRequest) []PluginResponse {
	return m.RunWithOverrides(ctx, req, nil)
}

// RunWithOverrides 依次执行插件，并允许调用方按会话覆盖已安装插件的启用状态。
func (m *PluginManager) RunWithOverrides(ctx context.Context, req PluginRequest, overrides map[string]bool) []PluginResponse {
	return m.RunWithGroupOverrides(ctx, req, overrides, nil)
}

// RunWithGroupOverrides runs plugins with per-conversation enable and setting
// overrides.
func (m *PluginManager) RunWithGroupOverrides(ctx context.Context, req PluginRequest, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) []PluginResponse {
	type runnable struct {
		id       string
		builtIn  bool
		plugin   Plugin
		settings SettingValues
	}
	m.mu.RLock()
	plugins := make([]runnable, 0, len(m.catalog))
	for id, plugin := range m.catalog {
		state := m.states[id]
		enabled := state.Enabled
		if override, ok := enabledOverrides[id]; ok {
			enabled = override
		}
		if state.Installed && enabled && pluginSupportsPlatform(state.Manifest, req.Event.Platform) {
			plugins = append(plugins, runnable{
				id:      id,
				builtIn: state.Manifest.BuiltIn,
				plugin:  plugin,
				// 生效设置在锁内合并成快照，插件执行期间的设置变更不影响本次请求。
				settings: scopedPluginSettings(state, settingOverrides),
			})
		}
	}
	m.mu.RUnlock()

	// 插件之间互不依赖，但其中几个要打网络（链接解析、浏览器渲染、OCR），
	// 串行跑等于把它们的耗时逐个加到回复延迟上。并发执行、按固定顺序收集结果。
	//
	// 顺序取 List() 的同一套规则（内置在前，其次按 ID）。此前是直接遍历 map，
	// 顺序本身就是随机的——两个插件同时给出 Reply 时谁生效全看运气，改成固定
	// 顺序反而消除了这个不确定性。
	slices.SortFunc(plugins, func(a, b runnable) int {
		if a.builtIn != b.builtIn {
			if a.builtIn {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	collected := make([]*PluginResponse, len(plugins))
	var wg sync.WaitGroup
	for index, item := range plugins {
		wg.Add(1)
		go func(index int, item runnable) {
			defer recoverGoroutinePanic("plugins.go:833")
			defer wg.Done()
			pluginReq := req
			pluginReq.Settings = item.settings
			resp, err := safeHandlePlugin(ctx, item.id, item.plugin, pluginReq)
			if err != nil {
				recordPluginFailure(ctx, req, item.id, err)
				return
			}
			if resp == nil || !resp.Handled {
				// 插件失败或未处理不打断主回复链路，运行时会继续用其它插件/LLM。
				return
			}
			collected[index] = resp
		}(index, item)
	}
	wg.Wait()
	responses := make([]PluginResponse, 0, len(plugins))
	for _, resp := range collected {
		if resp != nil {
			responses = append(responses, *resp)
		}
	}
	return responses
}

func (m *PluginManager) RunOneWithOverrides(ctx context.Context, id string, req PluginRequest, overrides map[string]bool) (*PluginResponse, error) {
	return m.RunOneWithGroupOverrides(ctx, id, req, overrides, nil)
}

func (m *PluginManager) RunOneWithGroupOverrides(ctx context.Context, id string, req PluginRequest, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) (*PluginResponse, error) {
	if m == nil {
		return nil, nil
	}
	m.mu.RLock()
	plugin, ok := m.catalog[id]
	state := m.states[id]
	enabled := state.Enabled
	if override, overridden := enabledOverrides[id]; overridden {
		enabled = override
	}
	settings := scopedPluginSettings(state, settingOverrides)
	m.mu.RUnlock()
	if !ok || !state.Installed || !enabled || !pluginSupportsPlatform(state.Manifest, req.Event.Platform) {
		return nil, nil
	}
	req.Settings = settings
	return safeHandlePlugin(ctx, id, plugin, req)
}

// AgentToolsWithOverrides returns a stable snapshot of tools contributed by
// installed and enabled plugins for one conversation.
func (m *PluginManager) AgentToolsWithOverrides(overrides map[string]bool) ([]agent.Tool, error) {
	return m.AgentToolsWithGroupOverrides(overrides, nil)
}

// AgentToolsWithGroupOverrides resolves plugin settings for the current
// conversation before constructing event-bound tools.
func (m *PluginManager) AgentToolsWithGroupOverrides(enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) ([]agent.Tool, error) {
	return m.AgentToolsForPlatformWithGroupOverrides("", enabledOverrides, settingOverrides)
}

// AgentToolsForPlatformWithGroupOverrides 只注册当前聊天平台可用的插件工具。
func (m *PluginManager) AgentToolsForPlatformWithGroupOverrides(platform string, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) ([]agent.Tool, error) {
	if m == nil {
		return nil, nil
	}
	type provider struct {
		id       string
		plugin   AgentToolPlugin
		settings SettingValues
		builtIn  bool
	}

	m.mu.RLock()
	providers := make([]provider, 0, len(m.catalog))
	for id, plugin := range m.catalog {
		toolPlugin, ok := plugin.(AgentToolPlugin)
		if !ok {
			continue
		}
		state := m.states[id]
		enabled := state.Enabled
		if override, ok := enabledOverrides[id]; ok {
			enabled = override
		}
		if !state.Installed || !enabled || !pluginSupportsPlatform(state.Manifest, platform) {
			continue
		}
		providers = append(providers, provider{
			id:       id,
			plugin:   toolPlugin,
			settings: scopedPluginSettings(state, settingOverrides),
			builtIn:  state.Manifest.BuiltIn,
		})
	}
	m.mu.RUnlock()
	// 内置插件排在前面：工具重名时先到的留下，顺带保证第三方抢不到内置工具的
	// 名字。其余按插件 ID 排序，保持每轮工具顺序稳定。
	slices.SortFunc(providers, func(a, b provider) int {
		if a.builtIn != b.builtIn {
			if a.builtIn {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})

	var tools []agent.Tool
	seen := map[string]bool{}
	appendTools := func(id string, provided []agent.Tool) {
		for _, tool := range provided {
			name := tool.Name()
			if seen[name] {
				// 重名工具一起发给模型，调哪个是未定义行为。留下先到的那个。
				log.Printf("diana: plugin %q tool %q duplicates an earlier tool, skipped", id, name)
				continue
			}
			seen[name] = true
			tools = append(tools, tool)
		}
	}
	for _, item := range providers {
		var provided []agent.Tool
		var err error
		if scoped, ok := item.plugin.(PlatformAgentToolPlugin); ok {
			provided, err = scoped.AgentToolsForPlatform(platform, item.settings)
		} else {
			provided, err = item.plugin.AgentTools(item.settings)
		}
		if err != nil {
			// 一个插件出问题不该让这一轮所有工具都消失——包括内置的。
			log.Printf("diana: plugin %q agent tools: %v", item.id, err)
			continue
		}
		appendTools(item.id, provided)
	}

	m.mu.RLock()
	legacyProviders := make([]AgentToolProviderPlugin, 0)
	for id, plugin := range m.catalog {
		provider, ok := plugin.(AgentToolProviderPlugin)
		if !ok {
			continue
		}
		state := m.states[id]
		enabled := state.Enabled
		if override, overridden := enabledOverrides[id]; overridden {
			enabled = override
		}
		if state.Installed && enabled && pluginSupportsPlatform(state.Manifest, platform) {
			legacyProviders = append(legacyProviders, provider)
		}
	}
	m.mu.RUnlock()
	for _, provider := range legacyProviders {
		appendTools("", provider.AgentTools())
	}
	return tools, nil
}

// AgentToolOwners 说出每个插件这一轮贡献了哪些工具名。
//
// 插件供给工具的那条路原来只吐一个扁平的工具数组，谁带来的在函数里就丢了。档位
// 界面因此只能把它们摊成一堆互不相干的内置工具：浏览器插件的三个工具排在三处，
// 想整个停掉得挨个点。常驻是按「一次运行用不用得上」判断的，而这个判断的单位天然
// 是插件，不是它碰巧拆成了几个工具。
func (m *PluginManager) AgentToolOwners(platform string, enabledOverrides map[string]bool, settingOverrides PluginSettingOverrides) map[string][]string {
	if m == nil {
		return nil
	}
	owners := map[string][]string{}
	m.mu.RLock()
	ids := make([]string, 0, len(m.catalog))
	for id := range m.catalog {
		ids = append(ids, id)
	}
	m.mu.RUnlock()
	slices.Sort(ids)
	for _, id := range ids {
		m.mu.RLock()
		plugin := m.catalog[id]
		state := m.states[id]
		m.mu.RUnlock()
		enabled := state.Enabled
		if override, ok := enabledOverrides[id]; ok {
			enabled = override
		}
		if !state.Installed || !enabled || !pluginSupportsPlatform(state.Manifest, platform) {
			continue
		}
		var provided []agent.Tool
		switch typed := plugin.(type) {
		case PlatformAgentToolPlugin:
			// 构造失败的那一个不该连累整份归属表：少一条归属只是界面少一组，
			// 而这里报错会让整个档位列表变空。
			provided, _ = typed.AgentToolsForPlatform(platform, scopedPluginSettings(state, settingOverrides))
		case AgentToolPlugin:
			provided, _ = typed.AgentTools(scopedPluginSettings(state, settingOverrides))
		case AgentToolProviderPlugin:
			provided = typed.AgentTools()
		default:
			continue
		}
		names := make([]string, 0, len(provided))
		for _, tool := range provided {
			if tool == nil {
				continue
			}
			if name := strings.TrimSpace(tool.Name()); name != "" {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			owners[id] = names
		}
	}
	return owners
}

// runtimeBoundPlugin 是要反过来调用运行时的插件：比如电话打进来时自己发起一轮
// 回复。插件比运行时先建好，所以等运行时建好后再交给它。
type runtimeBoundPlugin interface {
	bindRuntime(*Runtime)
}

func (m *PluginManager) bindRuntime(runtime *Runtime) {
	if m == nil {
		return
	}
	m.mu.RLock()
	plugins := make([]runtimeBoundPlugin, 0)
	for _, plugin := range m.catalog {
		if bound, ok := plugin.(runtimeBoundPlugin); ok {
			plugins = append(plugins, bound)
		}
	}
	m.mu.RUnlock()
	for _, plugin := range plugins {
		plugin.bindRuntime(runtime)
	}
}

func (m *PluginManager) SetLocalMediaSharer(sharer LocalMediaSharer) {
	if m == nil {
		return
	}
	m.mu.RLock()
	plugins := make([]LocalMediaSharerAwarePlugin, 0)
	for _, plugin := range m.catalog {
		if aware, ok := plugin.(LocalMediaSharerAwarePlugin); ok {
			plugins = append(plugins, aware)
		}
	}
	m.mu.RUnlock()
	for _, plugin := range plugins {
		plugin.SetLocalMediaSharer(sharer)
	}
}

func (m *PluginManager) ObserveEvent(ctx context.Context, event MessageEvent) MessageEvent {
	return m.ObserveEventWithOverrides(ctx, event, m.ProfileOverrides(event.ProfileID))
}

func (m *PluginManager) ObserveEventWithOverrides(ctx context.Context, event MessageEvent, overrides map[string]bool) MessageEvent {
	if m == nil {
		return event
	}
	m.mu.RLock()
	type observerEntry struct {
		id       string
		observer EventObserverPlugin
	}
	observers := make([]observerEntry, 0)
	for id, plugin := range m.catalog {
		state := m.states[id]
		observer, ok := plugin.(EventObserverPlugin)
		enabled := state.Enabled
		if override, exists := overrides[id]; exists && !state.Manifest.Internal {
			enabled = override
		}
		if state.Installed && (enabled || state.Manifest.Internal) && ok {
			observers = append(observers, observerEntry{id: id, observer: observer})
		}
	}
	m.mu.RUnlock()
	for _, entry := range observers {
		event = safeObservePlugin(ctx, entry.id, entry.observer, event)
	}
	return event
}

func safeObservePlugin(ctx context.Context, id string, observer EventObserverPlugin, event MessageEvent) (result MessageEvent) {
	result = event
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("plugin %s observer failed: %v", id, recovered)
			result = event
		}
	}()
	return observer.Observe(ctx, event)
}

func safeHandlePlugin(ctx context.Context, id string, plugin Plugin, req PluginRequest) (resp *PluginResponse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			resp = nil
			err = fmt.Errorf("diana: plugin %q panicked: %v", id, recovered)
		}
	}()
	resp, err = plugin.Handle(ctx, req)
	if resp != nil {
		// 任务要能追回是谁提交的：后台任务失败时按那个插件的开关决定发不发提示。
		for index := range resp.Tasks {
			if resp.Tasks[index].PluginID == "" {
				resp.Tasks[index].PluginID = id
			}
		}
	}
	return resp, err
}

func recordPluginFailure(ctx context.Context, req PluginRequest, id string, err error) {
	if err == nil {
		return
	}
	log.Printf("plugin %s failed: %v", id, err)
	if req.AppLogs == nil {
		return
	}
	_ = req.AppLogs.AppendLog(ctx, applog.Entry{
		Kind:    applog.KindError,
		Level:   applog.LevelError,
		Action:  "plugin_execute",
		Message: "插件执行失败",
		Detail:  err.Error(),
		Actor:   strings.TrimSpace(req.Event.UserID),
		Target:  id,
		Metadata: map[string]any{
			"group_id": req.Event.GroupID,
		},
	})
}

// savedStateDisabled 判断保存状态里插件是否被显式关闭。
func savedStateDisabled(states map[string]PersistedPluginState, id string) bool {
	state, ok := states[id]
	return ok && state.Enabled != nil && !*state.Enabled
}

const (
	resolverSettingFetchTitle         = "fetch_title"
	resolverSettingMaxLinks           = "max_links"
	resolverSettingTimeoutSeconds     = "timeout_seconds"
	resolverSettingBrowserRender      = "browser_render"
	resolverSettingBrowserCDPURL      = "browser_cdp_url"
	resolverSettingEnabledPlatforms   = "enabled_platforms"
	resolverSettingSummaryMaxRunes    = "summary_max_runes"
	resolverSettingCacheTTLMinutes    = "cache_ttl_minutes"
	resolverSettingUserAgent          = "user_agent"
	resolverSettingDownloadMedia      = "download_media"
	resolverSettingMaxVideoMB         = "max_video_mb"
	resolverSettingMaxDuration        = "max_video_duration_seconds"
	resolverSettingMaxImages          = "max_images"
	resolverSettingTranslate          = "translate"
	resolverSettingFollowUpComment    = "follow_up_comment"
	resolverSettingMergedForward      = "merged_forward"
	resolverSettingMaxVideoHeight     = "max_video_height"
	resolverSettingPlatformLevelRules = "platform_level_rules"
	// 凭据类设置。这些值最容易过期、最需要频繁更换，只靠环境变量意味着
	// Docker 用户改一次 Cookie 就得重启容器。
	resolverSettingBiliSessdata   = "bili_sessdata"
	resolverSettingDouyinCookie   = "douyin_cookie"
	resolverSettingXHSCookie      = "xhs_cookie"
	resolverSettingZhihuCookie    = "zhihu_cookie"
	resolverSettingYTDLPCookies   = "ytdlp_cookies_path"
	resolverSettingCookiesBrowser = "ytdlp_cookies_from_browser"
	resolverSettingProxyURL       = "proxy_url"
	resolverSettingProxyPlatforms = "proxy_platforms"

	defaultResolverMaxLinks        = 5
	defaultResolverTimeoutSeconds  = 20
	maxResolverTimeoutSeconds      = 120
	defaultResolverBrowserCDPURL   = "http://127.0.0.1:9222"
	defaultResolverSummaryMaxRunes = 140
	defaultResolverCacheTTLMinutes = 10

	// 浏览器渲染要等页面 JS 补齐内容，超时独立于普通抓取，宽松一些。
	resolverBrowserTimeout = 45 * time.Second
)

// browserFetchFunc 通过 CDP 渲染页面并提取元数据，测试里可注入桩实现。
type browserFetchFunc func(ctx context.Context, cdpURL string, pageURL string) (agent.RenderedPage, error)

type ResolverPlugin struct {
	client          *http.Client
	sharedSocial    sharedResultCache[resolverSocialResult]
	sharedPages     sharedResultCache[pageMeta]
	browserFetch    browserFetchFunc
	mediaDownloader func(context.Context, string) string
	// videoDownloader is the legacy injection point retained for the complete
	// resolver implementation and its integrations.
	videoDownloader        func(context.Context, string) string
	twitterPostFetcher     func(context.Context, string) (twitterPost, bool)
	twitterProfileFetcher  func(context.Context, string) (twitterProfile, error)
	twitterMediaDownloader func(context.Context, twitterMedia) string
	// douyinDetailFetcher 为空时走真实的抖音接口，测试里注入桩避免打外网。
	douyinDetailFetcher func(context.Context, string) (douyinMediaDetail, bool, string)
	// liveRoomFetcher 为空时走真实的直播间接口；platform 取 bilibili / douyin。
	liveRoomFetcher func(ctx context.Context, platform, roomID, webRID string) (liveRoomInfo, string)
	// credentialClient 为空时凭据测试走 netguard 的公网客户端，测试里注入桩。
	credentialClient *http.Client
	// zhihuHTTPClient 为空时走 netguard 的公网客户端，测试里注入桩。
	zhihuHTTPClient *http.Client
}

// NewResolverPlugin 创建官方内置链接解析插件。
func NewResolverPlugin(client *http.Client) *ResolverPlugin {
	if client == nil {
		// 单个链接的超时由 resolveURL 按设置生成的 context 控制，client 只兜住设置上限。
		client = &http.Client{Timeout: maxResolverTimeoutSeconds * time.Second}
	}
	return &ResolverPlugin{
		client:          client,
		mediaDownloader: downloadPlatformVideoFile,
		browserFetch: func(ctx context.Context, cdpURL string, pageURL string) (agent.RenderedPage, error) {
			return agent.FetchRenderedPage(ctx, cdpURL, pageURL, resolverBrowserTimeout, 4000)
		},
	}
}

// Manifest 返回链接解析插件清单。
func (p *ResolverPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          resolverPluginID,
		Name:        "链接解析",
		Version:     "0.3.18",
		Description: "官方内置 Go 社交媒体解析器，可提取并发送 B 站、YouTube、X、小红书、抖音、微博和小黑盒的图片或视频，展开 X 站内长文正文，并读取 GitHub 仓库、Issue 和 PR 的正文摘要，并解析微博和小黑盒帖子的图文与视频；配置知乎 Cookie 后可读取知乎回答、问题、专栏文章和想法，正文过长时排版成 Markdown 文件发出。",
		Official:    true,
		BuiltIn:     true,
		// 群里贴链接就回一张解析卡片太吵，新装和没开过的机器人默认不解析；
		// 已经为某个机器人打开过的保持原样。
		DefaultDisabled: true,
		CanAskAgent:     true,
		Permissions:     []string{"network:http", "message:read", "message:write", "filesystem:temp", "process:media"},
		Settings: []PluginSettingSpec{
			{
				Key:         pluginSettingAskAgent,
				Label:       "允许 Agent 回复",
				Description: "允许链接解析结果主动进入正式 Agent 回复流程；关闭后仍会解析和发送确定性结果。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{Key: resolverSettingTranslate, Label: "翻译为中文", Description: "使用当前机器人的聊天模型附上中文译文；长文提供中文摘要，原文已是中文时跳过；最多等待 15 秒，失败保留原文。默认关闭。", Type: PluginSettingTypeBool, Default: false},
			{
				Key:         resolverSettingFollowUpComment,
				Label:       "发送后自然点评",
				Description: "解析结果发出后，让机器人按全局回复风格自然回应；关闭后只发解析结果。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			followUpPromptSetting(),
			{
				Key:         resolverSettingDownloadMedia,
				Label:       "下载并发送媒体",
				Description: "识别支持的平台后下载视频或提取图集，并通过当前机器人发送；关闭后只提供网页上下文。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         resolverSettingMergedForward,
				Label:       "合并转发发送",
				Description: "开启后把图集和多段内容打包成合并转发；关闭后按原来的普通消息发送，不生成转发卡片。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         resolverSettingMaxVideoMB,
				Label:       "视频大小上限",
				Description: "下载和发送的单个视频最大体积。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultVideoMaxMB,
				Min:         settingRange(5),
				Max:         settingRange(500),
				Step:        5,
				Unit:        "MB",
			},
			{
				Key:         resolverSettingMaxDuration,
				Label:       "视频时长上限",
				Description: "超过该时长的视频只返回元数据，不执行下载。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultVideoMaxDuration,
				Min:         settingRange(30),
				Max:         settingRange(3600),
				Step:        30,
				Unit:        "秒",
			},
			{
				Key:         resolverSettingMaxImages,
				Label:       "图集发送上限",
				Description: "单条社交链接最多发送的图片数量。",
				Type:        PluginSettingTypeNumber,
				Default:     9,
				Min:         settingRange(1),
				Max:         settingRange(20),
				Step:        1,
				Unit:        "张",
			},
			{
				Key:         resolverSettingPlatformLevelRules,
				Label:       "平台群等级规则",
				Description: "按平台限制 QQ 群成员触发链接解析的最低群等级；规则从上到下匹配。",
				Type:        PluginSettingTypePlatformLevelRules,
				Default: []map[string]any{{
					"platform": "x", "minimum_level": defaultTwitterMinimumGroupLevel,
					"unknown_policy": LevelUnknownDeny, "owner_bypass": true,
					"mention_bypass": false, "enabled": true,
				}},
				Options: resolverPlatformOptions(),
			},
			{
				Key:   resolverSettingMaxVideoHeight,
				Label: "视频清晰度上限",
				// 注意和大小上限的联动：调高清晰度但不放大 max_video_mb，
				// 结果是下完才发现超限被丢弃，白费带宽和时间。
				Description: "下载时选择的最高分辨率。调高后建议同步放宽「视频大小上限」，否则容易下完才因超限被丢弃。",
				Type:        PluginSettingTypeSelect,
				Default:     "720",
				Options: []PluginSettingOption{
					{Value: "480", Label: "480p"},
					{Value: "720", Label: "720p（默认）"},
					{Value: "1080", Label: "1080p"},
					{Value: "0", Label: "不限制（可能很大）"},
				},
			},
			{
				Key:         resolverSettingFetchTitle,
				Label:       "抓取网页标题",
				Description: "关闭后只识别链接平台，不再请求网页获取标题。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         resolverSettingMaxLinks,
				Label:       "单条消息解析上限",
				Description: "一条消息里最多解析多少个链接，超出部分忽略。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultResolverMaxLinks,
				Min:         settingRange(1),
				Max:         settingRange(20),
				Step:        1,
				Unit:        "个",
			},
			{
				Key:         resolverSettingTimeoutSeconds,
				Label:       "单链接抓取超时",
				Description: "抓取单个网页标题的最长等待时间。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultResolverTimeoutSeconds,
				Min:         settingRange(2),
				Max:         settingRange(maxResolverTimeoutSeconds),
				Step:        1,
				Unit:        "秒",
			},
			{
				Key:         resolverSettingBrowserRender,
				Label:       "浏览器渲染兜底",
				Description: "直接抓取拿不到内容时，用本机 Chrome（CDP）渲染页面提取标题和摘要，可利用浏览器里的登录态；需要 Chrome 以 --remote-debugging-port 启动。",
				Type:        PluginSettingTypeBool,
				Default:     false,
			},
			{
				Key:         resolverSettingBrowserCDPURL,
				Label:       "Chrome CDP 地址",
				Description: "浏览器渲染兜底连接的 DevTools 地址。",
				Type:        PluginSettingTypeString,
				Default:     defaultResolverBrowserCDPURL,
			},
			{
				Key:         resolverSettingEnabledPlatforms,
				Label:       "启用平台",
				Description: "勾选的平台会解析链接并进入模型上下文，默认启用除 GitHub 外的全部平台。关闭平台只停止解析，不清除登录凭据；凭据可提前配置并独立检测。",
				Type:        PluginSettingTypeMultiSelect,
				Default:     resolverDefaultPlatformKeys(),
				Options:     resolverPlatformOptions(),
			},
			{
				Key:         resolverSettingSummaryMaxRunes,
				Label:       "摘要长度上限",
				Description: "喂给模型的单条摘要最大字数。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultResolverSummaryMaxRunes,
				Min:         settingRange(60),
				Max:         settingRange(400),
				Step:        10,
				Unit:        "字",
			},
			{
				Key:         resolverSettingCacheTTLMinutes,
				Label:       "解析缓存时长",
				Description: "同一链接在缓存有效期内不重复抓取；0 表示关闭缓存。",
				Type:        PluginSettingTypeNumber,
				Default:     defaultResolverCacheTTLMinutes,
				Min:         settingRange(0),
				Max:         settingRange(120),
				Step:        1,
				Unit:        "分钟",
			},
			{
				Key:         resolverSettingUserAgent,
				Label:       "抓取 User-Agent",
				Description: "直接抓取网页时使用的 UA，留空使用内置 Chrome UA。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         resolverSettingBiliSessdata,
				Label:       "B 站 SESSDATA",
				Description: "所有机器人共用的 B 站 SESSDATA，只填值。已配置时留空沿用，点击清除后保存才删除。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         resolverSettingDouyinCookie,
				Label:       "抖音 Cookie",
				Description: "所有机器人共用的抖音 Cookie。已配置时留空沿用，点击清除后保存才删除；不配置时无法解析需要登录的内容。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         resolverSettingXHSCookie,
				Label:       "小红书 Cookie",
				Description: "所有机器人共用的小红书 Cookie。已配置时留空沿用，点击清除后保存才删除；不配置时无法解析需要登录的内容。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         resolverSettingZhihuCookie,
				Label:       "知乎 Cookie",
				Description: "所有机器人共用的知乎 Cookie，需要包含 z_c0 和 d_c0。已配置时留空沿用，点击清除后保存才删除；知乎不登录读不到正文，不配置时只能按普通网页抓取。",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
			},
			{
				Key:         resolverSettingYTDLPCookies,
				Label:       "yt-dlp Cookie 文件路径",
				Description: "共享的 Netscape 格式 Cookie 文件路径。检测只检查文件可读性与格式，不代表已登录。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         resolverSettingProxyURL,
				Label:       "解析代理",
				Description: "所有机器人解析与 yt-dlp 共用的代理地址，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080。",
				Type:        PluginSettingTypeString,
				Default:     "",
			},
			{
				Key:         resolverSettingProxyPlatforms,
				Label:       "走解析代理的平台",
				Description: "按链接所属平台决定走不走解析代理，接口、短链、媒体下载和 yt-dlp 一致；没勾的直连。海外服务器配国内代理时，只勾 B 站、抖音、小红书、微博、知乎、小黑盒这些国内平台即可。「其他网站」指认不出平台的普通链接。",
				Type:        PluginSettingTypeMultiSelect,
				Default:     resolverProxyPlatformKeys(),
				Options:     resolverProxyPlatformOptions(),
			},
			{Key: resolverSettingCookiesBrowser, Label: "yt-dlp 浏览器凭据来源", Description: "所有机器人共用的 yt-dlp 浏览器名称或配置档；留空不读取浏览器 Cookie。", Type: PluginSettingTypeString, Default: ""},
		},
	}
}

// resolverMaxHeightFromSetting 把清晰度选项解析成像素高度，"0" 表示不限。
func resolverMaxHeightFromSetting(settings SettingValues) int {
	raw := strings.TrimSpace(settings.String(resolverSettingMaxVideoHeight, ""))
	if raw == "" {
		return defaultVideoMaxHeight
	}
	height, err := strconv.Atoi(raw)
	if err != nil || height < 0 {
		return defaultVideoMaxHeight
	}
	return height
}

// resolverCredentials contains this robot's credentials, including explicit empties.
type resolverCredentials struct {
	BiliSessdata   string
	DouyinCookie   string
	XHSCookie      string
	ZhihuCookie    string
	YTDLPCookies   string
	CookiesBrowser string
	ProxyURL       string
	// ProxyPlatforms 是走解析代理的平台；nil 表示没设置过，全部走代理。
	ProxyPlatforms []string
}

// Missing credentials stay empty; process environment is read only during migration.
func resolverCredentialsFromSettings(settings SettingValues) resolverCredentials {
	return resolverCredentials{
		BiliSessdata:   cookieFieldValue(settings.String(resolverSettingBiliSessdata, ""), "SESSDATA"),
		DouyinCookie:   strings.TrimSpace(settings.String(resolverSettingDouyinCookie, "")),
		XHSCookie:      strings.TrimSpace(settings.String(resolverSettingXHSCookie, "")),
		ZhihuCookie:    strings.TrimSpace(settings.String(resolverSettingZhihuCookie, "")),
		YTDLPCookies:   strings.TrimSpace(settings.String(resolverSettingYTDLPCookies, "")),
		CookiesBrowser: strings.TrimSpace(settings.String(resolverSettingCookiesBrowser, "")),
		ProxyURL:       strings.TrimSpace(settings.String(resolverSettingProxyURL, "")),
		ProxyPlatforms: resolverProxyPlatformsFromSettings(settings),
	}
}

// resolverProxyPlatformsFromSettings 读「走解析代理的平台」：没设置过返回 nil（全部走），
// 设置成全不勾返回空切片（全部直连）。
func resolverProxyPlatformsFromSettings(settings SettingValues) []string {
	if _, configured := settings[resolverSettingProxyPlatforms]; !configured {
		return nil
	}
	return append([]string{}, settings.StringSlice(resolverSettingProxyPlatforms)...)
}

// resolveOptions 汇总一次消息解析用到的生效设置。
type resolveOptions struct {
	fetchTitle       bool
	httpTimeout      time.Duration
	browserRender    bool
	browserCDPURL    string
	enabledPlatforms []string
	summaryMaxRunes  int
	cacheTTL         time.Duration
	userAgent        string
}

// Handle 解析消息中的链接并生成上下文。
func (p *ResolverPlugin) Handle(ctx context.Context, req PluginRequest) (*PluginResponse, error) {
	urls := extractResolverRequestURLs(req)
	if len(urls) == 0 {
		return nil, nil
	}
	if maxLinks := req.Settings.Int(resolverSettingMaxLinks, defaultResolverMaxLinks); len(urls) > maxLinks {
		urls = urls[:maxLinks]
	}
	enabledPlatforms := req.Settings.StringSlice(resolverSettingEnabledPlatforms)
	if _, configured := req.Settings[resolverSettingEnabledPlatforms]; !configured {
		enabledPlatforms = resolverDefaultPlatformKeys()
	}
	opts := resolveOptions{
		fetchTitle:       req.Settings.Bool(resolverSettingFetchTitle, true),
		httpTimeout:      time.Duration(req.Settings.Int(resolverSettingTimeoutSeconds, defaultResolverTimeoutSeconds)) * time.Second,
		browserRender:    req.Settings.Bool(resolverSettingBrowserRender, false),
		browserCDPURL:    req.Settings.String(resolverSettingBrowserCDPURL, defaultResolverBrowserCDPURL),
		enabledPlatforms: enabledPlatforms,
		summaryMaxRunes:  req.Settings.Int(resolverSettingSummaryMaxRunes, defaultResolverSummaryMaxRunes),
		cacheTTL:         time.Duration(req.Settings.Int(resolverSettingCacheTTLMinutes, defaultResolverCacheTTLMinutes)) * time.Minute,
		userAgent:        strings.TrimSpace(req.Settings.String(resolverSettingUserAgent, "")),
	}

	parts := make([]string, 0, len(urls))
	directParts := make([]string, 0, len(urls))
	// visibleParts 是通用抓取里能发群的条目；抓取失败的只进 parts（给模型的 Context）。
	visibleParts := make([]string, 0, len(urls))
	imageURLs := make([]string, 0)
	videoURLs := make([]string, 0)
	forwardMessages := make([]OutgoingMessage, 0)
	var files []resolverFile
	resourceKeys := make([]string, 0, len(urls))
	deferredToBrowser := false
	// PluginManager always injects effective settings. Direct unit callers that
	// omit Settings keep the legacy metadata-only behavior and never perform a
	// real media download unexpectedly.
	downloadMedia := len(req.Settings) > 0 && req.Settings.Bool(resolverSettingDownloadMedia, true)
	if p.videoDownloader != nil || p.twitterPostFetcher != nil || p.twitterMediaDownloader != nil {
		downloadMedia = true
	}
	// 凭据挂在 ctx 上一路带到底层下载函数；没在设置里配的项会在取值时
	// 回落到对应环境变量，现有部署不受影响。
	ctx = withResolverCredentials(ctx, resolverCredentialsFromSettings(req.Settings))
	mediaCtx := withResolverMediaLimits(
		ctx,
		req.Settings.Int(resolverSettingMaxVideoMB, defaultVideoMaxMB),
		req.Settings.Int(resolverSettingMaxDuration, defaultVideoMaxDuration),
		resolverMaxHeightFromSetting(req.Settings),
	)
	maxImages := req.Settings.Int(resolverSettingMaxImages, 9)
	legacyResolver := p.videoDownloader != nil || p.twitterPostFetcher != nil || p.twitterMediaDownloader != nil
	for _, raw := range urls {
		platform := ""
		linkCtx := mediaCtx
		if parsed, err := url.Parse(raw); err == nil {
			key, label := platformKeyAndLabel(parsed.Hostname())
			platform = key
			// 解析代理按链接所属平台决定，这条链接引出的接口、短链和 CDN 下载都跟着它走。
			linkCtx = withResolverLinkPlatform(mediaCtx, key)
			if key != "" && !slices.Contains(opts.enabledPlatforms, key) {
				// 未启用的平台整条跳过，不进上下文。跳过必须留痕，否则用户
				// 只看到「链接没反应」，无法区分是开关没勾还是解析失败。
				recordResolverMediaLog(ctx, req, raw, key, false, "platform_disabled: 「"+label+"」未在链接解析的启用平台里勾选")
				continue
			}
		}
		if platform != "" && !resolverPlatformRequestAllowed(mediaCtx, req, platform) {
			continue
		}
		if legacyResolver && isKnownResolverPlatformURL(raw) {
			media := p.resolveKnownPlatform(linkCtx, req, raw)
			// 平台接口读不出来但页面渲染能读到的，交给沙盒浏览器，别把「这条抓取
			// 路径失败」写成「内容不存在」发进群。
			if media.DeferToBrowser && req.SandboxedBrowserEnabled {
				deferredToBrowser = true
				continue
			}
			if strings.TrimSpace(media.Context) != "" {
				parts = append(parts, media.Context)
				if !media.ModelOnly {
					directParts = append(directParts, media.Context)
				}
			}
			imageURLs = append(imageURLs, media.ImageURLs...)
			videoURLs = append(videoURLs, media.VideoURLs...)
			forwardMessages = append(forwardMessages, media.ForwardMessages...)
			if parsed, err := url.Parse(raw); err == nil {
				platform, _ := platformKeyAndLabel(parsed.Hostname())
				if key := resolverResourceKeyFromURL(platform, raw); key != "" {
					resourceKeys = append(resourceKeys, key)
				}
			}
			continue
		}
		// X 主页、X 站内长文、GitHub 和知乎都是纯文字结果，关掉媒体下载也应该照常解析；
		// 长文页对游客返回 404，落到通用抓取只会得到一句「未能获取网页内容」。
		if downloadMedia || (opts.fetchTitle && (twitterProfileHandle(raw) != "" || twitterArticleID(raw) != "" || isGitHubURL(raw) || isZhihuContentURL(raw))) {
			if media := p.resolveSocialMedia(linkCtx, req, raw, maxImages, opts.cacheTTL); media.Suppressed {
				continue
			} else if media.Handled {
				media.ForwardMessages = resolverSocialForwardMessages(media)
				if strings.TrimSpace(media.Context) != "" {
					parts = append(parts, media.Context)
					directParts = append(directParts, media.Context)
				}
				imageURLs = append(imageURLs, media.ImageURLs...)
				videoURLs = append(videoURLs, media.VideoURLs...)
				forwardMessages = append(forwardMessages, media.ForwardMessages...)
				resourceKeys = append(resourceKeys, media.ResourceKeys...)
				files = append(files, media.Files...)
				continue
			}
		}
		if req.SandboxedBrowserEnabled && !isKnownResolverPlatformURL(raw) {
			deferredToBrowser = true
			continue
		}
		text, fetched := p.resolveURL(ctx, raw, opts)
		parts = append(parts, text)
		if fetched {
			visibleParts = append(visibleParts, text)
		}
	}
	if len(parts) == 0 {
		if deferredToBrowser {
			return &PluginResponse{Handled: true}, nil
		}
		return nil, nil
	}
	// 直接单元调用没有注入设置时保持既有的合并转发行为，与 downloadMedia 同理。
	mergedForward := len(req.Settings) == 0 || req.Settings.Bool(resolverSettingMergedForward, true)
	response := &PluginResponse{
		Handled:              true,
		ContextOnlyInChat:    true,
		Context:              "链接解析结果：\n" + strings.Join(parts, "\n"),
		ImageURLs:            dedupeMediaURLs(imageURLs),
		VideoURLs:            dedupeMediaURLs(videoURLs),
		Forward:              len(forwardMessages) > 0 && mergedForward,
		ForwardMessages:      forwardMessages,
		ResolverResourceKeys: dedupeStrings(resourceKeys),
		Files:                files,
	}
	if len(forwardMessages) > 0 && len(parts) == 1 {
		response.Context = strings.TrimSpace(parts[0])
	}
	if len(directParts) > 0 {
		response.Reply = strings.Join(directParts, "\n\n")
	} else {
		// Context 前缀是给模型的来源标签，发到群里不该出现「链接解析结果：」这种机器腔。
		// 抓取失败的条目只有给模型的备注，留在 Context 里；全失败时 Reply 为空，
		// 主流程照常交给模型回答，不把备注发进群。
		response.Reply = strings.Join(visibleParts, "\n")
	}
	if mergedForward && len(response.ForwardMessages) == 0 {
		// 只有文字的结果（GitHub、普通网页标题摘要）同样打包成合并转发，
		// 不在群里直接铺一大段纯文本。
		response.ForwardMessages = resolverTextForwardMessages(directParts, visibleParts, response.ImageURLs, response.VideoURLs)
		response.Forward = len(response.ForwardMessages) > 0
	}
	p.translateResponse(ctx, req, response)
	response.FollowUp = req.Settings.Bool(resolverSettingFollowUpComment, true)
	return response, nil
}

// resolverTextForwardMessages 把没有自带转发节点的解析结果拆成节点：每个链接一段文字，
// 媒体各占一个节点。
func resolverTextForwardMessages(directParts, parts, imageURLs, videoURLs []string) []OutgoingMessage {
	sources := directParts
	if len(sources) == 0 {
		sources = parts
	}
	nodes := make([]OutgoingMessage, 0, len(sources)+len(imageURLs)+len(videoURLs))
	for _, part := range sources {
		if text := strings.TrimSpace(part); text != "" {
			nodes = append(nodes, OutgoingMessage{Text: text})
		}
	}
	for _, imageURL := range imageURLs {
		nodes = append(nodes, OutgoingMessage{ImageURLs: []string{imageURL}})
	}
	for _, videoURL := range videoURLs {
		nodes = append(nodes, OutgoingMessage{VideoURLs: []string{videoURL}})
	}
	return nodes
}

var (
	// 方括号不进 URL：markdown 链接 [https://a](https://a) 里的 "](" 会把两个地址拼成一个坏地址。
	urlPattern                = regexp.MustCompile(`https?://[^\s<>"'，。！？、\[\]]+`)
	bareXiaohongshuURLPattern = regexp.MustCompile(`(?i)(^|[^a-z0-9._@-])((?:www\.)?(?:xhslink\.(?:com|cn)|xiaohongshu\.com)/[^\s<>"'，。！？、]+)`)
	bilibiliVideoIDPattern    = regexp.MustCompile(`(?i)\b(BV[a-z0-9]{10})\b`)
)

// resolverMediaCQPattern 匹配 OneBot 原始串里的图片、语音、视频、文件、表情段。
// 这些段的 url= 参数是 QQ 的一次性下载地址，不是群友发的链接；原始串仍要扫，
// 因为分享卡片（CQ:json / CQ:xml）里的跳转地址只在原始串里。
var resolverMediaCQPattern = regexp.MustCompile(`\[CQ:(?:image|record|video|file|face|mface|marketface|sticker)(?:,[^\]]*)?\]`)

func extractResolverRequestURLs(req PluginRequest) []string {
	urls := dedupeURLs(append(append(
		extractURLs(req.Text),
		extractURLs(resolverMediaCQPattern.ReplaceAllString(req.Event.RawMessage, " "))...,
	), extractURLs(PlainText(req.Event.Segments))...))
	return slices.DeleteFunc(urls, isQQMediaURL)
}

// isQQMediaURL 识别 QQ 图片、语音、文件的下载地址。这类地址带一次性 rkey，
// 不该当网页抓取：抓不到内容，失败备注和带 rkey 的地址还会被发进群。
// 分享卡片的预览图也落在这些域名上，同样跳过。
func isQQMediaURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	for _, suffix := range []string{"multimedia.nt.qq.com.cn", "qpic.cn", "ugcimg.cn"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// extractURLs 从消息文本中提取并去重 URL。
func extractURLs(text string) []string {
	var out []string
	for _, candidate := range resolverURLTextVariants(text) {
		for _, match := range urlPattern.FindAllString(candidate, -1) {
			match = normalizeResolverURL(match)
			if match != "" {
				out = append(out, match)
			}
		}
		withoutURLs := urlPattern.ReplaceAllString(candidate, " ")
		for _, match := range bareXiaohongshuURLPattern.FindAllStringSubmatch(withoutURLs, -1) {
			if len(match) < 3 {
				continue
			}
			if normalized := normalizeResolverURL("https://" + match[2]); normalized != "" {
				out = append(out, normalized)
			}
		}
		for _, match := range bilibiliVideoIDPattern.FindAllStringSubmatch(withoutURLs, -1) {
			if len(match) < 2 {
				continue
			}
			bvid := "BV" + match[1][2:]
			out = append(out, "https://www.bilibili.com/video/"+bvid)
		}
	}
	return dedupeURLs(out)
}

func resolverURLTextVariants(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	variants := []string{text}
	current := text
	for i := 0; i < 3; i++ {
		next := html.UnescapeString(current)
		if next == current {
			break
		}
		variants = append(variants, next)
		current = next
	}
	baseLen := len(variants)
	for i := 0; i < baseLen; i++ {
		decoded := decodeResolverEscapedURLText(variants[i])
		if decoded != variants[i] {
			variants = append(variants, decoded)
		}
	}
	return variants
}

func decodeResolverEscapedURLText(text string) string {
	return strings.NewReplacer(
		`\/`, `/`,
		`\u002f`, `/`,
		`\u002F`, `/`,
		`\\u002f`, `/`,
		`\\u002F`, `/`,
	).Replace(text)
}

func dedupeURLs(urls []string) []string {
	out := make([]string, 0, len(urls))
	seen := map[string]struct{}{}
	for _, raw := range urls {
		raw = normalizeResolverURL(raw)
		if raw == "" {
			continue
		}
		key := resolverURLDedupeKey(raw)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, raw)
	}
	return out
}

func normalizeResolverURL(raw string) string {
	raw = strings.TrimSpace(raw)
	for i := 0; i < 3; i++ {
		next := html.UnescapeString(raw)
		if next == raw {
			break
		}
		raw = next
	}
	raw = decodeResolverEscapedURLText(raw)
	return strings.TrimRight(raw, ".,;:!?)]}\\")
}

func resolverURLDedupeKey(raw string) string {
	parsed, err := url.Parse(normalizeResolverURL(raw))
	if err != nil {
		return raw
	}
	// 同一 B 站视频带不同 ?t= 时间戳的链接是同一个视频，只按 BV 号和分 P 去重，
	// 否则一条视频笔记会把解析条数上限全占满。
	if host := strings.ToLower(parsed.Hostname()); host == "bilibili.com" || strings.HasSuffix(host, ".bilibili.com") {
		if bvid := bilibiliBVID(parsed.String()); bvid != "" {
			return "bilibili:" + bvid + ":p" + strconv.Itoa(bilibiliPageFromURL(parsed.String()))
		}
	}
	if id := heyboxLinkID(parsed.String()); id != "" {
		return "heybox:" + id
	}
	if id := weiboStatusID(parsed.String()); id != "" {
		return "weibo:" + id
	}
	parsed.Fragment = ""
	return parsed.String()
}

func nonEmptyStrings(values []string) []string {
	out := values[:0]
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func firstNonEmptyString(values []string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func knownResolverPlatformURLs(text string) []string {
	urls := extractURLs(text)
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		if isKnownResolverPlatformURL(raw) {
			out = append(out, raw)
		}
	}
	return out
}

func isKnownResolverPlatformURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	return isKnownResolverPlatformHost(parsed.Hostname()) || heyboxLinkID(raw) != "" || weiboStatusID(raw) != ""
}

func isKnownResolverPlatformHost(host string) bool {
	return hostMatchesDomain(host, "bilibili.com", "b23.tv", "bili2233.cn") ||
		hostMatchesDomain(host, "youtube.com", "youtu.be") ||
		hostMatchesDomain(host, "x.com", "twitter.com") ||
		hostMatchesDomain(host, xiaohongshuHosts...) ||
		hostMatchesDomain(host, "douyin.com")
}

// resolveURL 获取链接平台、标题和摘要。fetched 为 false 表示抓取失败，
// 返回的文字只是给模型的备注，不能发群。
func (p *ResolverPlugin) resolveURL(ctx context.Context, raw string, opts resolveOptions) (text string, fetched bool) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "- " + raw, true
	}
	platform := platformName(parsed.Hostname())
	if !opts.fetchTitle {
		return fmt.Sprintf("- [%s] %s", platform, raw), true
	}

	meta, ok := p.fetchPageMeta(ctx, raw, opts)
	// 短链跳转后按最终地址重新识别平台，b23.tv/xhslink 才能显示成 B 站/小红书。
	if meta.FinalURL != "" && meta.FinalURL != raw {
		if finalParsed, err := url.Parse(meta.FinalURL); err == nil {
			platform = platformName(finalParsed.Hostname())
		}
	}

	var builder strings.Builder
	fmt.Fprintf(&builder, "- [%s] %s", platform, raw)
	if meta.Title != "" {
		fmt.Fprintf(&builder, "\n  标题：%s", meta.Title)
	}
	if meta.Description != "" {
		description := meta.Description
		// 输出时按设置截断；缓存里始终存硬上限内的近全量摘要。
		if limit := opts.summaryMaxRunes; limit > 0 {
			if runes := []rune(description); len(runes) > limit {
				description = string(runes[:limit]) + "…"
			}
		}
		fmt.Fprintf(&builder, "\n  摘要：%s", description)
	}
	if !ok {
		// 明确告诉模型抓取失败，回复时不至于凭空编造网页内容。
		builder.WriteString("\n  备注：未能获取网页内容（可能需要登录或被站点风控），不要编造页面内容。")
	}
	return builder.String(), ok
}

// platformName 根据域名识别常见平台名称。
// resolverPlatforms 是链接解析认识的平台清单；启用平台勾选项与平台识别共用同一张表。
//
// media 表示这个平台有真正的图片/视频提取分支（见 resolveSocialMedia 的分发）。
// 为 false 的平台只能抓标题和描述——界面上必须区分标注，否则用户看到「微博」
// 会以为支持解析视频。
var resolverPlatforms = []struct {
	key   string
	label string
	hosts []string
	media bool
	// text 表示平台有只产出文字的原生解析（GitHub 走公开 API 取仓库/Issue/PR 正文），
	// 不下载媒体，但比只抓标题多得多。
	text bool
}{
	{"bilibili", "Bilibili", []string{"bilibili.com", "b23.tv"}, true, false},
	{"youtube", "YouTube", []string{"youtube.com", "youtu.be"}, true, false},
	{"x", "X / Twitter", []string{"x.com", "twitter.com"}, true, false},
	{"xiaohongshu", "小红书", xiaohongshuHosts, true, false},
	// 知乎匿名读不到正文，配了登录 Cookie 才走签名接口（见 resolver_zhihu.go）。
	{"zhihu", "知乎", []string{"zhihu.com"}, false, true},
	{"weibo", "微博", []string{"weibo.com", "weibo.cn"}, true, false},
	{"douyin", "抖音", []string{"douyin.com"}, true, false},
	// 小黑盒公开页是 SPA 空壳，帖子走带签名的 link/tree 接口（见 resolver_heybox.go）。
	{"heybox", "小黑盒", []string{"xiaoheihe.cn"}, true, false},
	{"github", "GitHub", []string{"github.com"}, false, true},
}

// platformSupportsMedia 判断平台是否有真正的媒体提取分支。
// resolveSocialMedia 的分发和启用平台的标注都以这里为准，避免三处清单各自漂移。
func platformSupportsMedia(key string) bool {
	for _, platform := range resolverPlatforms {
		if platform.key == key {
			return platform.media
		}
	}
	return false
}

// platformParsesNatively 判断平台是否有原生解析分支（媒体或纯文字），
// resolveSocialMedia 的分发以此为准。
func platformParsesNatively(key string) bool {
	for _, platform := range resolverPlatforms {
		if platform.key == key {
			return platform.media || platform.text
		}
	}
	return false
}

// platformKeyAndLabel 识别域名对应的平台键与展示名；未知平台键为空、展示名回退域名。
func platformKeyAndLabel(host string) (string, string) {
	host = strings.ToLower(strings.TrimPrefix(host, "www."))
	for _, platform := range resolverPlatforms {
		for _, candidate := range platform.hosts {
			if host == candidate || strings.HasSuffix(host, "."+candidate) {
				return platform.key, platform.label
			}
		}
	}
	return "", host
}

// platformName 根据域名识别常见平台名称。
func platformName(host string) string {
	_, label := platformKeyAndLabel(host)
	return label
}

func resolverPlatformKeys() []string {
	keys := make([]string, 0, len(resolverPlatforms))
	for _, platform := range resolverPlatforms {
		keys = append(keys, platform.key)
	}
	return keys
}

// resolverPlatformsOffByDefault 是默认不勾选的平台。GitHub 链接在群里多是
// 顺手贴的仓库地址，自动回一大段仓库简介反而打扰。
var resolverPlatformsOffByDefault = []string{"github"}

// resolverDefaultPlatformKeys 是「启用平台」没设置过时的取值。
func resolverDefaultPlatformKeys() []string {
	return slices.DeleteFunc(resolverPlatformKeys(), func(key string) bool {
		return slices.Contains(resolverPlatformsOffByDefault, key)
	})
}

// resolverPlatformOptions 生成启用平台设置的勾选项。
func resolverPlatformOptions() []PluginSettingOption {
	options := make([]PluginSettingOption, 0, len(resolverPlatforms))
	for _, platform := range resolverPlatforms {
		label := platform.label
		if platform.media {
			label += "（可下载媒体）"
		} else if platform.text {
			label += "（解析正文）"
		} else {
			label += "（仅标题）"
		}
		options = append(options, PluginSettingOption{Value: platform.key, Label: label})
	}
	return options
}

// resolverProxyPlatformKeys 是「走解析代理的平台」的默认值：全部平台加其他网站。
func resolverProxyPlatformKeys() []string {
	return append(resolverPlatformKeys(), resolverProxyOtherSites)
}

// resolverProxyPlatformOptions 生成「走解析代理的平台」的勾选项。
func resolverProxyPlatformOptions() []PluginSettingOption {
	options := make([]PluginSettingOption, 0, len(resolverPlatforms)+1)
	for _, platform := range resolverPlatforms {
		options = append(options, PluginSettingOption{Value: platform.key, Label: platform.label})
	}
	return append(options, PluginSettingOption{Value: resolverProxyOtherSites, Label: "其他网站"})
}

// compactWhitespace 压缩文本中的连续空白。
func compactWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
