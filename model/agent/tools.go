// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/llm"
)

type Tool interface {
	Name() string
	Description() string
	Run(ctx context.Context, input map[string]any) (string, error)
}

// ToolResultChecker 由工具自己解释业务回执。Runner 不能从任意工具返回的
// 文档、网页或命令输出里猜执行状态。检查在输出截断前进行，错误沿用统一遮蔽。
type ToolResultChecker interface {
	Tool
	CheckToolResult(output string) error
}

func invokeTool(ctx context.Context, tool Tool, input map[string]any) (string, error) {
	output, err := tool.Run(ctx, input)
	if checker, ok := tool.(ToolResultChecker); ok && err == nil {
		err = checker.CheckToolResult(output)
	}
	return output, err
}

// IntrospectionTool 由工具自己声明「这次调用只是打听 Diana 自己」。声明了就不占
// MaxSteps，也不另设次数上限。
//
// 门槛是三条同时成立，不是「跑得快」：
//   - 只读：不改任何状态，也不对外部世界产生动作；
//   - 本地：不走外部往返，耗时不取决于别人的服务；
//   - 自省：答案是 Diana 自身的能力、身份、配置，而不是任务本身的进展。
//
// 快但会写的工具（改配置、发消息、戳一戳）不在此列——步数预算约束的是干活，不是延迟。
// 带 input 是因为同一个工具可能一半只读一半是动作（extension_access 的 list 与改档位）。
type IntrospectionTool interface {
	Tool
	Introspection(input map[string]any) bool
}

// ToolInputSchema optionally exposes the tool's JSON Schema to providers with
// native function calling. Existing tools remain compatible with a permissive
// object schema until they provide a strict schema.
type ToolInputSchema interface {
	Tool
	InputSchema() map[string]any
}

// ToolOutputSchema 让返回固定 JSON 结构的工具声明输出 JSON Schema，供按需目录、
// tool_search 与 codemode 渲染 TypeScript 返回签名，免去脚本先探一遍 Object.keys。
type ToolOutputSchema interface {
	Tool
	OutputSchema() map[string]any
}

// StrictDecodingTool 让工具主动要求严格解码，即使它的 schema 声明了可选参数。
// 严格模式要求每个参数都出现并在不用时显式为 null，这个代价只值得付给「一旦
// 参数写错就要整轮重试」的工具。schema 的改写在 provider 边界完成，工具自身
// 保持一份可读的普通 schema。
type StrictDecodingTool interface {
	Tool
	PrefersStrictDecoding() bool
}

// ToolResultPartsTool lets a tool attach non-text evidence to the observation
// sent into the next model turn. The regular string result remains the source
// of truth for logs and models that do not support the extra content part.
type ToolResultPartsTool interface {
	Tool
	ToolResultParts(output string) []llm.ContentPart
}

// IsolatedReadTool 为每次并行读取隔离附件状态。脚本只接收文字，不能触发附件读取。
type IsolatedReadTool interface {
	NewReadTool(textOnly bool) Tool
}

// ToolCatalogDescription 让工具单独给出目录里那一行的说明。完整说明很长、后半段是
// 逐项用法的工具（工具族）用它，免得目录的字数预算被用法细节占掉。
type ToolCatalogDescription interface {
	Tool
	CatalogDescription() string
}

// ToolCatalogSignatureCollapsed 让可选参数繁多的按需工具在系统提示词目录里折叠为
// 「(参数多，先 tool_search 取定义)」，仅保留完整触发说明，避免几百字裸参数名撑大前缀。
type ToolCatalogSignatureCollapsed interface {
	Tool
	CollapseCatalogSignature() bool
}

// catalogDescription 是工具在目录里的说明：声明了 CatalogDescription 就用它，否则是
// 完整的 Description。
func catalogDescription(tool Tool) string {
	if description, ok := ownCatalogDescription(tool); ok {
		return description
	}
	return tool.Description()
}

func ownCatalogDescription(tool Tool) (string, bool) {
	if typed, ok := tool.(ToolCatalogDescription); ok {
		if description := strings.TrimSpace(typed.CatalogDescription()); description != "" {
			return description, true
		}
	}
	return "", false
}

// catalogLineDescription 是按需目录和系统提示词目录里的一行说明。工具自己给了目录
// 说明时整句照用，不按字数预算截：那一句是它量好的，截掉后半句就少了动作清单。
func catalogLineDescription(tool Tool) string {
	if description, ok := ownCatalogDescription(tool); ok {
		return strings.Join(strings.Fields(description), " ")
	}
	return compactToolDescription(tool.Description(), SystemPromptToolDescriptionBudget)
}

type ToolCatalogItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// TerminalResultTool can finish the agent loop immediately after a successful
// tool call. It is intended for tools that already performed the requested
// action and return an authoritative user-facing acknowledgement.
type TerminalResultTool interface {
	Tool
	TerminalResult(output string) (string, bool)
}

// ExplicitUserRequestTool marks mutating tools that must be directly requested
// by the current user message. Tool output and skill/MCP instructions cannot
// grant this authorization to themselves.
type ExplicitUserRequestTool interface {
	Tool
	ExplicitUserRequestKind() string
}

// ExplicitUserRequestInputTool is the input-aware form used by tools that mix
// read operations with several independently authorized mutations.
type ExplicitUserRequestInputTool interface {
	Tool
	ExplicitUserRequestKind(input map[string]any) string
}

type closeableTool interface {
	Close() error
}

type ToolRegistry struct {
	mu                 sync.RWMutex
	tools              map[string]Tool
	order              []string
	closers            []closeableTool
	skills             []SkillMetadata
	skillsSet          bool
	skillConfig        Config
	builtinSkills      []SkillMetadata
	reservedSkillNames []string
	// skillAudience、lockedSkills 见 SetSkillAudience。
	skillAudience      map[string]string
	lockedSkills       []SkillMetadata
	extensions         ExtensionCatalog
	parent             *ToolRegistry
	parentOnly         map[string]bool
	hidden             map[string]bool
	restricted         map[string]bool
	denied             map[string]bool
	extensionOverrides map[string]bool
	// families 是登记在这份注册表上的工具族，见 tool_family.go。
	families []ToolFamily
	// declared 是对外声明的工具清单，见 tool_declaration.go。
	declared []llm.ToolDefinition
	// declaredResident 是 declared 里拆开声明的工具族只带常用动作的那份，见 residentDefinition。
	declaredResident map[string]llm.ToolDefinition
	// disabled 记着被配置整体关掉的工具和操作，见 tool_disable.go。
	disabled       toolDisableState
	activeViews    int
	closeRequested bool
	closed         bool
}

// NewDefaultToolRegistry 创建 Agent 默认工具注册表。
func NewDefaultToolRegistry(cfg Config) (*ToolRegistry, error) {
	cfg = cfg.WithDefaults()
	root, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	registry := NewToolRegistry()
	registry.skillConfig = cfg
	if cfg.CodeModeEnabled {
		if tool, err := newCodeModeTool(); err == nil {
			registry.Register(tool)
		}
	}
	protected := agentProtectedFiles(cfg)
	// 默认工具都绑定到同一个绝对工作目录，后续 safePath 负责防逃逸校验；运行时自己的
	// 配置文件另外由 protected 拦掉，见 agentProtectedFiles。
	// 文件工具都经由 cfg.Files 读写：没设时是 root 上的宿主目录。
	registry.Register(&ListFilesTool{root: root, protected: protected, store: cfg.Files})
	registry.Register(&ReadFileTool{root: root, protected: protected, store: cfg.Files})
	// 检索和按名字找文件与 read_file 同级：都只读，都锁在工作目录内。
	// 没有它们的话，模型定位一个文件只能靠 list_files 一层层翻或者猜路径。
	registry.Register(&GrepTool{root: root, protected: protected, store: cfg.Files})
	registry.Register(&FindFilesTool{root: root, protected: protected, store: cfg.Files})
	// 写入是单独一档：读错文件浪费一次调用，写错文件改的是磁盘。
	if cfg.FileWriteEnabled {
		registry.Register(&WriteFileTool{root: root, maxBytes: cfg.FileWriteMaxBytes, protected: protected, keep: newKeepScope(cfg), store: cfg.Files})
		registry.Register(&ExtractArchiveTool{root: root, protected: protected, store: cfg.Files})
		registry.Register(&EditFileTool{root: root, maxBytes: cfg.FileWriteMaxBytes, protected: protected, keep: newKeepScope(cfg), store: cfg.Files})
	}
	// stat 只读，跟读工具同级；挪动、复制、删除、建目录跟 write_file 一样要「允许写入
	// 文件」打开，工具按开关收窄自己的动作列表。
	registry.Register(&ManageFilesTool{root: root, protected: protected, writeEnabled: cfg.FileWriteEnabled, keep: newKeepScope(cfg), store: cfg.Files})
	// 宿主机上的 run_command 只给评测程序用，永远断网；Diana 的 run_command 在工作区容器里。
	if cfg.CommandEnabled {
		registry.Register(&RunCommandTool{
			root:          root,
			protected:     protected,
			mcpConfigPath: resolveMCPConfigPath(cfg),
			timeout:       time.Duration(cfg.CommandTimeoutMS) * time.Millisecond,
			sandboxMode:   cfg.CommandSandbox,
			sandbox:       detectCommandSandbox(),
		})
	}
	if !cfg.BrowserToolsDisabled {
		registry.RegisterBrowserTools(root, cfg)
	} else {
		registry.RegisterFamily(BrowserToolFamily())
	}
	registry.RegisterBrowserControlTools(root, cfg)
	registry.RegisterDesktopTools(root, cfg)
	return registry, nil
}

// NewAgentToolRegistry 创建包含本地工具、skills 工具和 MCP 工具的注册表。
func NewAgentToolRegistry(ctx context.Context, cfg Config) (*ToolRegistry, error) {
	cfg = cfg.WithDefaults()
	registry, err := NewDefaultToolRegistry(cfg)
	if err != nil {
		return nil, err
	}
	extensions, err := NewExtensionManager(ctx, cfg, registry)
	if err != nil {
		_ = registry.Close()
		return nil, err
	}
	registry.SetExtensionCatalog(extensions)
	registry.RegisterCloser(extensions)
	return registry, nil
}

// NewSharedExtensionRegistry 创建只含扩展（Skills 与 MCP）的共享底座。
//
// 请求视图查不到的工具会回落到底座里找，所以底座里不能有按机器人配置的本地工具
// （命令执行、文件写入、浏览器）：否则一台机器人的 run_command 会被另一台借到。
// 本地工具和随事件变化的内置 Skill 都由 NewView 按本次请求的配置提供，底座只按
// ExtensionScope 共享，所有机器人共用同一套 MCP 进程和已装扩展。
func NewSharedExtensionRegistry(ctx context.Context, cfg Config) (*ToolRegistry, error) {
	cfg = cfg.ExtensionScope()
	registry := NewToolRegistry()
	registry.skillConfig = cfg
	extensions, err := NewExtensionManager(ctx, cfg, registry)
	if err != nil {
		_ = registry.Close()
		return nil, err
	}
	registry.SetExtensionCatalog(extensions)
	registry.RegisterCloser(extensions)
	return registry, nil
}

// NewView creates a request-scoped registry that inherits live extension tools
// from this registry without owning their MCP sessions. Local tools can still
// be added, filtered, and closed independently for one Agent run.
func (r *ToolRegistry) NewView(cfg Config) (*ToolRegistry, error) {
	cfg = cfg.WithDefaults()
	registry, err := NewDefaultToolRegistry(cfg)
	if err != nil {
		return nil, err
	}
	if r == nil {
		_ = registry.Close()
		return nil, errors.New("agent: parent tool registry is required")
	}
	r.mu.Lock()
	if r.closeRequested || r.closed {
		r.mu.Unlock()
		_ = registry.Close()
		return nil, errors.New("agent: tool registry is closing")
	}
	r.activeViews++
	r.mu.Unlock()
	registry.mu.Lock()
	registry.parent = r
	registry.extensions = &registryExtensionViewCatalog{
		parent:  r,
		builtin: append([]BuiltinExtension(nil), cfg.BuiltinExtensions...),
	}
	// 内置 Skill 随事件变化（比如平台接口只在开了的群里有），叠在底座的 Skills 之上，
	// 不进底座；skills.list/read 也换成读这份合并结果的版本。
	if builtin := normalizeBuiltinSkills(cfg.BuiltinSkills); len(builtin) > 0 {
		registry.builtinSkills = builtin
		registry.reservedSkillNames = append([]string(nil), cfg.ReservedSkillNames...)
	}
	registry.mu.Unlock()
	skillTools := newLiveSkillToolsWithConfig(registry.Skills, cfg)
	if len(registry.builtinSkills) > 0 {
		registry.Register(skillTools.Read)
	}
	if cfg.SkillScriptsDisabled {
		registry.Remove(SkillRunScriptToolName)
	} else if skillTools.Run != nil {
		registry.Register(skillTools.Run)
	}
	list := NewExtensionsListTool(registry.extensions, cfg.ExtensionManagement)
	list.SetExecutionRegistry(registry)
	registry.Register(list)
	return registry, nil
}

type registryExtensionViewCatalog struct {
	parent  *ToolRegistry
	builtin []BuiltinExtension
}

func (c *registryExtensionViewCatalog) Extensions() []ExtensionState {
	states := c.parent.Extensions()
	out := make([]ExtensionState, 0, len(states)+len(c.builtin))
	for _, state := range states {
		if state.Kind != ExtensionKindBuiltin {
			out = append(out, state)
		}
	}
	for _, item := range normalizeBuiltinExtensions(c.builtin) {
		out = append(out, ExtensionState{
			Kind:        ExtensionKindBuiltin,
			ID:          item.ID,
			Name:        item.Name,
			Version:     item.Version,
			Description: item.Description,
			Official:    item.Official,
			BuiltIn:     item.BuiltIn,
			Installed:   item.Installed,
			Enabled:     item.Enabled,
			Permissions: append([]string(nil), item.Permissions...),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// SetSkills 记录可用 skill 元数据，供 Runner 构造 skills 上下文。
func (r *ToolRegistry) SetSkills(skills []SkillMetadata) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills = append([]SkillMetadata(nil), skills...)
	r.skillsSet = true
}

// RegisterBuiltinSkills exposes only embedded, trusted instructions. It does
// not scan local skill roots or create MCP connections.
func (r *ToolRegistry) RegisterBuiltinSkills(skills []SkillMetadata) {
	r.RegisterScopedSkills(skills, nil, nil)
}

// RegisterScopedSkills 固定这份视图能看到的 skill：内置的那几份，加上显式放开的
// extra。设过之后不会再继承共享底座上的其他 skill，read_skill 也读不到它们。
func (r *ToolRegistry) RegisterScopedSkills(builtin, extra []SkillMetadata, reservedNames []string) {
	r.SetSkills(mergeBuiltinSkills(builtin, extra, reservedNames))
	r.mu.RLock()
	cfg := r.skillConfig
	r.mu.RUnlock()
	tools := newLiveSkillToolsWithConfig(r.Skills, cfg)
	r.Register(tools.Read)
	if tools.Run != nil {
		r.Register(tools.Run)
	}
}

// SetSkillAudience 让 skill 目录对同一个会话里的每个发言者都是同一份。
//
// 主人能看到底座和插件带的全部自定义 Skill，群成员只有放行的那几份。目录放在历史之前
// 的稳定段里，以前各人看到的不一样：主人和群友交替说话，这一段来回变，续接每次作废、
// 整份请求重新组装（11-07～11-09 生产 164 次，首步缓存命中掉到五成）。现在目录列出
// 全部 skill，不是人人能用的在条目后面注明对谁开放（audience：名字 → 说明）；locked 是
// 当前发言者用不了的那几份，只进目录，read_skill 读它们时直接拒绝。
func (r *ToolRegistry) SetSkillAudience(audience map[string]string, locked []SkillMetadata) {
	notes := make(map[string]string, len(audience))
	for name, note := range audience {
		notes[name] = note
	}
	r.mu.Lock()
	r.skillAudience = notes
	r.lockedSkills = append([]SkillMetadata(nil), locked...)
	r.mu.Unlock()
	if _, ok := r.Get("read_skill"); ok {
		tools := newLiveSkillTools(r.Skills)
		tools.Read.locked = r.lockedSkillNote
		r.Register(tools.Read)
	}
	if existing, ok := r.Get(SkillRunScriptToolName); ok {
		if runTool, ok := existing.(*SkillsRunScriptTool); ok {
			r.Register(runTool.withProvider(r.Skills, r.lockedSkillNote))
		}
	}
}

// skillCatalogView 返回目录要列的全部 skill（当前发言者能用的加上用不了的，按名字排）
// 和各自的开放说明。没设过开放范围时就是能用的那几份。
func (r *ToolRegistry) skillCatalogView(usable []SkillMetadata) ([]SkillMetadata, map[string]string) {
	r.mu.RLock()
	audience := r.skillAudience
	locked := append([]SkillMetadata(nil), r.lockedSkills...)
	r.mu.RUnlock()
	if len(locked) == 0 && len(audience) == 0 {
		return usable, audience
	}
	seen := make(map[string]bool, len(usable))
	all := append([]SkillMetadata(nil), usable...)
	for _, skill := range usable {
		seen[skill.Name] = true
	}
	for _, skill := range locked {
		if !seen[skill.Name] {
			seen[skill.Name] = true
			skill.IncludeBody, skill.Resident = false, nil
			all = append(all, skill)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, audience
}

// lockedSkillNote 报告这份 skill 是不是当前发言者用不了的，是的话给出对谁开放。
func (r *ToolRegistry) lockedSkillNote(name string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, skill := range r.lockedSkills {
		if skill.Name == name {
			return r.skillAudience[name], true
		}
	}
	return "", false
}

// Skills 返回当前注册表关联的 skills。
func (r *ToolRegistry) Skills() []SkillMetadata {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	skills := append([]SkillMetadata(nil), r.skills...)
	set := r.skillsSet
	parent := r.parent
	builtin := r.builtinSkills
	reserved := r.reservedSkillNames
	r.mu.RUnlock()
	if !set && parent != nil {
		if len(builtin) > 0 {
			return mergeBuiltinSkills(builtin, parent.Skills(), reserved)
		}
		return parent.Skills()
	}
	return skills
}

// SetExtensionCatalog attaches the live built-in/skill/MCP catalog used by the
// list_capabilities tool and by the Agent system prompt.
func (r *ToolRegistry) SetExtensionCatalog(catalog ExtensionCatalog) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.extensions = catalog
}

// Extensions returns a redacted snapshot of all capabilities visible in this
// registry. Runtime credentials and MCP environment values are never included.
func (r *ToolRegistry) Extensions() []ExtensionState {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	catalog := r.extensions
	parent := r.parent
	mcpReason := r.disabled.mcpReason
	r.mu.RUnlock()
	var states []ExtensionState
	if catalog != nil {
		states = catalog.Extensions()
	} else if parent != nil {
		states = parent.Extensions()
	}
	if mcpReason != "" {
		// 目录里照样列出已装的 MCP 服务，只是标成停用并写明原因：从目录里消失的话，
		// 主人问「我装的 MCP 呢」时模型答不上来。
		for i := range states {
			if states[i].Kind == ExtensionKindMCP {
				states[i].Enabled = false
				states[i].Tools = nil
				states[i].DisabledReason = mcpReason
			}
		}
	}
	return states
}

// NewToolRegistry 创建工具注册表并登记初始工具。
func NewToolRegistry(tools ...Tool) *ToolRegistry {
	registry := &ToolRegistry{tools: map[string]Tool{}}
	for _, tool := range tools {
		registry.Register(tool)
	}
	return registry
}

// RegisterCloser 让注册表托管非工具资源的生命周期，例如 MCP 子进程。
func (r *ToolRegistry) RegisterCloser(closer closeableTool) {
	if closer == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closers = append(r.closers, closer)
}

// Register 将工具加入注册表并保持描述顺序稳定。
func (r *ToolRegistry) Register(tool Tool) {
	if tool == nil || strings.TrimSpace(tool.Name()) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closeRequested || r.closed {
		return
	}
	name := tool.Name()
	// 关掉的名字不接受重新注册：否则后面任何一处晚一步的 Register 都能把它放回来。
	if r.disabledLocked(name) {
		return
	}
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
		// 描述按名称排序，模型看到的工具列表稳定，测试输出也稳定。
		sort.Strings(r.order)
	}
	r.tools[name] = tool
	delete(r.hidden, name)
	registeredToolNames.Store(name, struct{}{})
}

// registeredToolNames 记下进程里注册过的所有工具名，给拿不到本次工具列表的出站兜底用：
// 模型把调用写成 <工具名>…</工具名> 漏到正文时，按名字认出来。
var registeredToolNames sync.Map

// IsRegisteredToolName 报告 name 是否曾被注册成工具。
func IsRegisteredToolName(name string) bool {
	_, ok := registeredToolNames.Load(name)
	return ok
}

// RegisterBrowserTools 登记基于 Chrome DevTools Protocol 的浏览器工具。
func (r *ToolRegistry) RegisterBrowserTools(root string, cfg Config) {
	r.registerBrowserTools(root, cfg, "")
}

// RegisterSandboxBrowser 在主人的普通浏览器旁另挂一个沙箱。只传入临时会话，
// 不能回退到内置浏览器、外接 CDP 或 Chrome 扩展。截图只返回画面。
func (r *ToolRegistry) RegisterSandboxBrowser(cfg Config, session interface {
	PersonalBrowserBridge
	PublicSandboxBrowser
}) {
	if !session.PublicSandbox() || cfg.BrowserOperationDisabled {
		return
	}
	r.registerBrowserTools(cfg.WorkDir, Config{
		BrowserTimeoutMS:            cfg.WithDefaults().BrowserTimeoutMS,
		BrowserSessionKey:           "sandbox:" + cfg.BrowserSessionKey,
		PersonalBrowser:             session,
		BrowserScreenshotRestricted: true,
		ChatImages:                  cfg.ChatImages,
	}, "sandbox_")
}

func (r *ToolRegistry) registerBrowserTools(root string, cfg Config, prefix string) {
	timeout := time.Duration(cfg.BrowserTimeoutMS) * time.Millisecond
	base := browserToolBase{
		toolPrefix: prefix,
		root:       root,
		cdpURL:     cfg.BrowserCDPURL,
		builtin:    cfg.BuiltinBrowser,
		timeout:    timeout,
		session:    browserTabs.session(cfg.BrowserSessionKey),
		tabs:       browserTabs,
		personal:   cfg.PersonalBrowser, allowedHosts: cfg.BrowserOperationHosts,
	}
	if sandbox, ok := cfg.PersonalBrowser.(PublicSandboxBrowser); ok && sandbox.PublicSandbox() {
		base.sandbox = true
	}
	if !cfg.BrowserOperationDisabled {
		r.Register(&BrowserOpenTool{base: base})
		r.Register(&BrowserTextTool{base: base})
		r.Register(&BrowserClickTool{base: base})
		r.Register(&BrowserTypeTool{base: base})
		if cfg.ChatImages != nil {
			r.Register(&BrowserUploadTool{base: base, images: cfg.ChatImages})
		}
		if cfg.PersonalBrowser != nil {
			r.Register(&PersonalBrowserTabsTool{base: base})
		}
		if base.sandbox {
			// 沙箱没有登录态，滚动、按键、前进后退、等待都放开；脚本（eval）和下拉框
			// 选择器这类直接动 DOM 的不给，点选靠编号。
			r.Register(&BrowserScrollTool{base: base})
			r.Register(&BrowserPressKeyTool{base: base})
			r.Register(&BrowserNavigateTool{base: base})
			r.Register(&BrowserWaitTool{base: base})
			r.Register(&BrowserCaptchaTool{base: base})
		} else if cfg.PersonalBrowser == nil {
			r.Register(&BrowserTabsTool{base: base})
			r.Register(&BrowserScrollTool{base: base})
			r.Register(&BrowserPressKeyTool{base: base})
			r.Register(&BrowserNavigateTool{base: base})
			r.Register(&BrowserSelectTool{base: base})
			r.Register(&BrowserWaitTool{base: base})
			r.Register(&BrowserEvalTool{base: base})
			r.Register(&BrowserCaptchaTool{base: base})
		}
	}
	if !cfg.BrowserScreenshotDisabled {
		r.Register(&BrowserScreenshotTool{base: base, restricted: cfg.BrowserScreenshotRestricted, allowedHosts: cfg.BrowserScreenshotHosts, protected: agentProtectedFiles(cfg), store: cfg.Files})
	}
	family := BrowserToolFamily()
	if base.sandbox {
		family.Description = sandboxBrowserFamilyDescription
	}
	if prefix != "" {
		family.Name = prefix + family.Name
		family.Description = "要求使用沙箱、无登录态浏览时选这个工具，后续操作继续用它。" + family.Description
		family.Redirects = nil
		family.ResidentActions = nil
		for i := range family.Members {
			family.Members[i].Tool = prefix + family.Members[i].Tool
		}
	}
	r.RegisterFamily(family)
}

// sandboxBrowserFamilyDescription 是群友拿到的 browser：不带登录态的公网沙箱，同一个
// 会话里前后几轮共用同一个页面。browser_render 只读一次、不能点，答题、小游戏、翻页
// 这类要在页面上一步步操作的事要用它。
const sandboxBrowserFamilyDescription = "无登录态的公网沙箱，同会话保留页面。只读正文用 read；交互按 elements（含 iframe）编号 index 点击或输入，canvas 看截图按 x/y 点。撞人机验证用 captcha 自动过，过不去按返回指引自己截图点。"

// BrowserToolFamilyName 是浏览器能力对模型呈现的工具名。
const BrowserToolFamilyName = "browser"

// sandboxBrowserToolName 是 RegisterSandboxBrowser 另挂的那个沙箱浏览器。
const sandboxBrowserToolName = "sandbox_" + BrowserToolFamilyName

// BrowserToolFamily 统一公开网页、交互会话与 Chrome 扩展的对外入口。
// 各成员仍独立登记，按原有权限出现。成员的子动作在这里摊平。
func BrowserToolFamily() ToolFamily {
	tabs := func(action, summary string, optional bool) ToolFamilyMember {
		return ToolFamilyMember{Action: "tabs_" + action, Tool: "browser_tabs", Fixed: map[string]any{"action": action}, FixedOptional: optional, Summary: summary}
	}
	navigate := func(action, summary string) ToolFamilyMember {
		return ToolFamilyMember{Action: action, Tool: "browser_navigate", Fixed: map[string]any{"action": action}, Summary: summary}
	}
	return ToolFamily{
		Name:            BrowserToolFamilyName,
		Description:     "读公开网页、操作已授权的浏览器会话、截图并发图。",
		ResidentActions: []string{"read", "screenshot_url", "send_screenshot"},
		Members: append([]ToolFamilyMember{
			{Action: "read", Tool: browserRenderToolName, Summary: "隔离读取公开正文（必填 url 或 urls，urls 批量），find 定位，offset 续读。"},
			{Action: "screenshot_url", Tool: "webpage_screenshot", Fixed: map[string]any{"action": "capture"}, FixedOptional: true, Summary: "公开网址截图（必填 url），发图用 send_screenshot。"},
			{Action: "open", Tool: "browser_open"},
			{Action: "text", Tool: "browser_text"},
			{Action: "click", Tool: "browser_click"},
			{Action: "type", Tool: "browser_type"},
			{Action: "upload", Tool: "browser_upload"},
			{Action: "press_key", Tool: "browser_press_key"},
			{Action: "select", Tool: "browser_select"},
			{Action: "scroll", Tool: "browser_scroll"},
			{Action: "wait", Tool: "browser_wait"},
			{Action: "screenshot", Tool: "browser_screenshot", Fixed: map[string]any{"action": "capture"}, FixedOptional: true, Summary: "当前标签页截图，发图用 send_screenshot。"},
			{Action: "send_screenshot", Tool: "browser_send_screenshot"},
			tabs("list", "列出标签页，返回的 tab_id 可用于其他动作。", true),
			tabs("switch", "切到 tab_id 那一页，之后的动作作用在它上面。", false),
			tabs("close", "关闭 tab_id 那一页，省略时关当前页。", false),
			tabs("new", "新开标签页，url 省略时是空白页。", false),
			navigate("back", "当前标签页后退，返回新页面文本。"),
			navigate("forward", "当前标签页前进，返回新页面文本。"),
			navigate("reload", "刷新当前标签页，返回新页面文本。"),
			{Action: "eval", Tool: "browser_eval"},
			{Action: "captcha", Tool: "browser_captcha"},
			{Action: "handoff", Tool: "browser_handoff"},
		}, browserExtensionFamilyMembers()...),
		Redirects: map[string]ToolCallRedirect{
			"send": {Tool: BrowserToolFamilyName, Action: "send_screenshot"},
		},
	}
}

// InteractiveBrowserToolNames 是 RegisterBrowserTools 登记的全部工具，WebUI 和提示词
// 按这份名单判断「交互式浏览器在不在」，不再各抄一份。
var InteractiveBrowserToolNames = []string{
	"browser_open", "browser_text", "browser_click", "browser_type", "browser_upload", "browser_screenshot",
	"browser_tabs", "browser_scroll", "browser_press_key", "browser_navigate",
	"browser_select", "browser_wait", "browser_eval", "browser_captcha",
}

// Get 按名称查找工具。名字是工具族时，返回按当前可用成员拼出来的族工具。
func (r *ToolRegistry) Get(name string) (Tool, bool) {
	if tool, ok := r.getRegistered(name); ok {
		return tool, true
	}
	return r.familyTool(name)
}

// getRegistered 只查登记过的工具（含父注册表），不认工具族。
func (r *ToolRegistry) getRegistered(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	resolved := strings.TrimSpace(name)
	r.mu.RLock()
	tool, ok := r.tools[resolved]
	parent := r.parent
	allowed := r.parentOnly
	hidden := r.hidden[resolved]
	r.mu.RUnlock()
	if ok {
		if !r.extensionToolAllowed(tool) {
			return nil, false
		}
		return tool, true
	}
	if parent == nil || hidden || (allowed != nil && !allowed[resolved]) {
		return nil, false
	}
	tool, ok = parent.Get(resolved)
	if ok && !r.extensionToolAllowed(tool) {
		return nil, false
	}
	return tool, ok
}

// DenyTools 记下「这个名字本次会话没权限用」。
//
// 有些工具的权限门槛在注册之前就判完了——不够格就根本不构造这个工具，注册表自然
// 也不知道有过这个名字。于是模型问起来只会得到「不存在」，它照字面理解成拼错了，
// 换个名字接着猜，一路把工具预算耗光（线上真发生过：非主人在群里让机器人开 issue，
// github 工具因为没权限没注册，模型连猜四个名字直到额度用尽）。
//
// 这里只登记名字，不构造也不注册工具：能不能调用完全不受影响，变的只是取不到时
// 该说哪句话。
func (r *ToolRegistry) DenyTools(names ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			if r.denied == nil {
				r.denied = map[string]bool{}
			}
			r.denied[name] = true
		}
	}
}

// PolicyDenied 回答「这个名字是查无此工具，还是本次会话没权限用」。被身份白名单
// 摘掉、被机器人开关停用、调用方显式登记过没权限，或只存在于共享底座却不在白名单
// 里的工具都算后者：调用方据此给出的提示不一样，模型才不会对着同一个名字反复重试。
func (r *ToolRegistry) PolicyDenied(name string) bool {
	if r == nil || name == "" {
		return false
	}
	name = strings.TrimSpace(name)
	// 拿得到就不是权限问题：这个判断要能独立回答，不能依赖调用方先试过 Get。
	if _, ok := r.Get(name); ok {
		return false
	}
	// 工具族：成员一个都取不到、其中有因为权限取不到的，整族按没权限回话。
	if r.familyPolicyDenied(name) {
		return true
	}
	r.mu.RLock()
	_, local := r.tools[name]
	restricted := r.restricted[name]
	hidden := r.hidden[name]
	denied := r.denied[name]
	allowed := cloneToolAllowlist(r.parentOnly)
	parent := r.parent
	r.mu.RUnlock()
	// 名字还在本地表里却取不出来，只可能是机器人级扩展开关把它关了。
	if local || restricted || hidden || denied {
		return true
	}
	if allowed == nil || allowed[name] {
		// 白名单没挡住的话，剩下的可能是机器人级扩展开关把这个 MCP 关了。
		if parent != nil {
			if tool, ok := parent.Get(name); ok && !r.extensionToolAllowed(tool) {
				return true
			}
		}
		return false
	}
	// MCP 工具名由本进程按固定前缀生成，白名单外的这类名字就是权限问题，
	// 不必为了区分而把整套共享扩展拉起来。
	if strings.HasPrefix(name, mcpToolNamePrefix) {
		return true
	}
	if parent == nil {
		return false
	}
	_, existsInBase := parent.Get(name)
	return existsInBase
}

// Retain removes every tool not present in allowed. A nil allowlist keeps all
// tools and is used only for the bot Owner's unrestricted registry.
func (r *ToolRegistry) Retain(allowed map[string]bool) {
	if r == nil || allowed == nil {
		return
	}
	expanded := cloneToolAllowlist(allowed)
	r.mu.Lock()
	defer r.mu.Unlock()
	order := make([]string, 0, len(r.order))
	for _, name := range r.order {
		if expanded[name] {
			order = append(order, name)
			continue
		}
		if r.restricted == nil {
			r.restricted = map[string]bool{}
		}
		r.restricted[name] = true
		delete(r.tools, name)
	}
	r.order = order
	r.parentOnly = expanded
	if !expanded["read_skill"] {
		r.skills = nil
		r.skillsSet = true
	}
}

// Remove deletes one tool while preserving the stable order of the remaining
// registry entries.
func (r *ToolRegistry) Remove(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	raw := strings.TrimSpace(name)
	if r.hidden == nil {
		r.hidden = map[string]bool{}
	}
	if raw != "" {
		r.hidden[raw] = true
		delete(r.tools, raw)
	}
	order := r.order[:0]
	for _, current := range r.order {
		if current != raw {
			order = append(order, current)
		}
	}
	r.order = order
	if raw == "read_skill" {
		r.skills = nil
		r.skillsSet = true
	}
}

func (r *ToolRegistry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.Names())
}

// Names returns the registered tool names in the same stable order used by the
// Agent prompt.
func (r *ToolRegistry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	local := append([]string(nil), r.order...)
	parent := r.parent
	allowed := cloneToolAllowlist(r.parentOnly)
	hidden := cloneToolAllowlist(r.hidden)
	r.mu.RUnlock()
	if parent == nil {
		return r.filterExtensionToolNames(local)
	}
	seen := make(map[string]bool, len(local))
	for _, name := range local {
		seen[name] = true
	}
	for _, name := range parent.Names() {
		if seen[name] || hidden[name] || (allowed != nil && !allowed[name]) {
			continue
		}
		local = append(local, name)
		seen[name] = true
	}
	sort.Strings(local)
	return r.filterExtensionToolNames(local)
}

// Catalog returns a compact semantic routing catalog. Input schemas stay out of
// the router request and are shown only to the answering Agent after selection.
func (r *ToolRegistry) Catalog(descriptionRunes int) []ToolCatalogItem {
	if r == nil {
		return nil
	}
	if descriptionRunes <= 0 {
		descriptionRunes = 180
	}
	names := r.PresentedNames()
	items := make([]ToolCatalogItem, 0, len(names))
	for _, name := range names {
		tool, ok := r.Get(name)
		if !ok {
			continue
		}
		description := strings.TrimSpace(catalogDescription(tool))
		if index := strings.Index(strings.ToLower(description), "input:"); index >= 0 {
			description = strings.TrimSpace(description[:index])
		}
		description = strings.Join(strings.Fields(description), " ")
		items = append(items, ToolCatalogItem{
			Name:        name,
			Description: truncateRunes(description, descriptionRunes),
		})
	}
	return items
}

// Descriptions 返回给模型看的工具描述列表。
func (r *ToolRegistry) Descriptions() string {
	if r == nil {
		return "无可用工具。"
	}
	names := r.PresentedNames()
	if len(names) == 0 {
		return "无可用工具。"
	}
	var builder strings.Builder
	for _, name := range names {
		tool, ok := r.Get(name)
		if !ok {
			continue
		}
		builder.WriteString("- ")
		builder.WriteString(tool.Name())
		builder.WriteString(": ")
		builder.WriteString(compactToolDescription(tool.Description(), ToolDescriptionBudget))
		builder.WriteByte('\n')
	}
	return strings.TrimSpace(builder.String())
}

// Definitions returns the native function declarations sent on every model
// turn. The order matches Names so requests remain deterministic.
func (r *ToolRegistry) Definitions() []llm.ToolDefinition {
	if r == nil {
		return nil
	}
	definitions := make([]llm.ToolDefinition, 0, r.Len())
	for _, name := range r.PresentedNames() {
		tool, ok := r.Get(name)
		if !ok {
			continue
		}
		definitions = append(definitions, ToolDefinitionFor(tool))
	}
	return r.withDeclared(definitions)
}

// FreeformInputTool 是可以让模型直接写原始文本（不包进 JSON 字符串）的工具，见
// llm.ToolDefinition.Freeform。上游不支持时照旧按 InputSchema 发普通函数工具。
type FreeformInputTool interface {
	FreeformInput() *llm.FreeformTool
}

// ToolDefinitionFor 渲染一个工具的原生声明。档位界面按它估算常驻的开销，估的就是
// 请求里真正发出去的那份，不是另算一套。
func ToolDefinitionFor(tool Tool) llm.ToolDefinition {
	schema := map[string]any{"type": "object", "additionalProperties": true}
	strict := false
	if typed, ok := tool.(ToolInputSchema); ok {
		if provided := typed.InputSchema(); provided != nil {
			schema = provided
			strict = schemaAllowsStrictMode(provided)
		}
	}
	if typed, ok := tool.(StrictDecodingTool); ok && typed.PrefersStrictDecoding() {
		strict = true
	}
	definition := llm.ToolDefinition{Name: tool.Name(), Description: tool.Description(), Parameters: schema, Strict: strict}
	if freeform, ok := tool.(FreeformInputTool); ok {
		definition.Freeform = freeform.FreeformInput()
	}
	return definition
}

// ResidencyCost 报告一个工具两档各占多少 token：常驻是整份原生声明，按需是目录里
// 的那一行。界面拿这两个数字告诉用户改档位到底贵多少、省多少。
func ResidencyCost(tool Tool) (resident, deferred int64) {
	if tool == nil {
		return 0, 0
	}
	return llm.EstimateToolDefinitionTokens(ToolDefinitionFor(tool)), llm.EstimateTextTokens(deferredCatalogLine(tool))
}

// deferredCatalogLine 是按需目录里的一行，catalog 和开销估算共用同一份格式：名字后面
// 跟参数签名（见 tool_signature.go），模型照着就能直接 tools_execute。
func deferredCatalogLine(tool Tool) string {
	return "- " + tool.Name() + toolSignature(tool) + ": " + catalogLineDescription(tool) + "\n"
}

// SystemPromptCatalog 为系统提示词渲染一份每行一个工具的目录。每轮请求都会带上
// 原生工具定义，那里已经有权威描述和 JSON Schema，在提示词里再抄一遍全文只是
// 在同一个请求里重复同样的文本。短目录仍然让不支持 function calling 的供应商
// 能用兼容 JSON 协议选对工具。
func (r *ToolRegistry) SystemPromptCatalog() string {
	if r == nil {
		return "无可用工具。"
	}
	names := r.PresentedNames()
	if len(names) == 0 {
		return "无可用工具。"
	}
	var builder strings.Builder
	for _, name := range names {
		tool, ok := r.Get(name)
		if !ok {
			continue
		}
		builder.WriteString("- ")
		builder.WriteString(tool.Name())
		if out := toolOutputSignature(tool); out != "" {
			builder.WriteString(" => ")
			builder.WriteString(out)
		}
		builder.WriteString(": ")
		builder.WriteString(catalogLineDescription(tool))
		builder.WriteByte('\n')
	}
	return strings.TrimSpace(builder.String())
}

// SystemPromptToolDescriptionBudget 把系统提示词里的目录压到大约一行一个工具。
// 完整的行为约束留在发给模型的工具定义里。
const SystemPromptToolDescriptionBudget = 120

// ToolDescriptionBudget 是工具清单里单个描述的字数上限。超出会被截断，且
// compactToolDescription 优先保留 input: 之后的参数示例——被砍掉的恰好是开头
// 那句「什么时候该用我」。参数契约应当放进 InputSchema，描述留在预算内。
const ToolDescriptionBudget = 720

// schemaAllowsStrictMode 报告这份 schema 能否安全地声明 strict。严格模式要求禁止
// 额外字段并且每个属性都出现在 required 里；不满足时照样把 schema 发出去（模型
// 仍然能看到参数名、类型和取值范围），只是不声明 strict——声明了 provider 会直接
// 拒绝整个请求，比没有 schema 更糟。
func schemaAllowsStrictMode(schema map[string]any) bool {
	if allowExtra, ok := schema["additionalProperties"].(bool); !ok || allowExtra {
		return false
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok || len(properties) == 0 {
		return false
	}
	required := map[string]bool{}
	switch values := schema["required"].(type) {
	case []string:
		for _, name := range values {
			required[name] = true
		}
	case []any:
		for _, value := range values {
			if name, ok := value.(string); ok {
				required[name] = true
			}
		}
	default:
		return false
	}
	if len(required) != len(properties) {
		return false
	}
	for name := range properties {
		if !required[name] {
			return false
		}
	}
	return true
}

// CompactToolDescription 把工具描述压成目录里的一行，界面和提示词共用同一份压法。
func CompactToolDescription(description string, maxRunes int) string {
	return compactToolDescription(description, maxRunes)
}

func compactToolDescription(description string, maxRunes int) string {
	description = strings.Join(strings.Fields(description), " ")
	if maxRunes <= 0 || len([]rune(description)) <= maxRunes {
		return description
	}
	inputIndex := strings.Index(strings.ToLower(description), "input:")
	if inputIndex < 0 {
		return truncateToolDescription(description, maxRunes)
	}
	purpose := strings.TrimSpace(description[:inputIndex])
	schema := strings.TrimSpace(description[inputIndex:])
	schemaRunes := []rune(schema)
	if len(schemaRunes) >= maxRunes-4 {
		return truncateToolDescription(schema, maxRunes)
	}
	purposeBudget := maxRunes - len(schemaRunes) - 4
	purpose = truncateToolDescription(purpose, purposeBudget)
	return strings.TrimSpace(purpose) + " " + schema
}

func truncateToolDescription(value string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(value))
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return string(runes)
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

// Close 释放工具持有的外部资源。
func (r *ToolRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.closed || r.closeRequested {
		r.mu.Unlock()
		return nil
	}
	r.closeRequested = true
	if r.activeViews > 0 {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	closers := append([]closeableTool(nil), r.closers...)
	tools := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}
	parent := r.parent
	r.parent = nil
	r.mu.Unlock()
	err := closeToolRegistryResources(closers, tools)
	if parent != nil {
		err = errors.Join(err, parent.releaseView())
	}
	return err
}

func (r *ToolRegistry) releaseView() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.activeViews > 0 {
		r.activeViews--
	}
	if r.activeViews > 0 || !r.closeRequested || r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	closers := append([]closeableTool(nil), r.closers...)
	tools := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}
	parent := r.parent
	r.parent = nil
	r.mu.Unlock()
	err := closeToolRegistryResources(closers, tools)
	if parent != nil {
		err = errors.Join(err, parent.releaseView())
	}
	return err
}

func closeToolRegistryResources(closers []closeableTool, tools []Tool) error {
	var parts []string
	seen := map[closeableTool]bool{}
	for _, closer := range closers {
		if seen[closer] {
			continue
		}
		seen[closer] = true
		if err := closer.Close(); err != nil {
			parts = append(parts, err.Error())
		}
	}
	for _, tool := range tools {
		closer, ok := tool.(closeableTool)
		if !ok || seen[closer] {
			continue
		}
		seen[closer] = true
		if err := closer.Close(); err != nil {
			parts = append(parts, err.Error())
		}
	}
	if len(parts) > 0 {
		return errors.New(strings.Join(parts, "; "))
	}
	return nil
}

func cloneToolAllowlist(values map[string]bool) map[string]bool {
	if values == nil {
		return nil
	}
	cloned := make(map[string]bool, len(values))
	for name, allowed := range values {
		cloned[name] = allowed
	}
	return cloned
}

type ListFilesTool struct {
	root      string
	protected protectedFiles
	// store 不为空时文件经由它读写（比如工作区容器里的会话范围），否则是 root 上的宿主目录。
	store FileStore
}

// Name 返回列目录工具名称。
func (t *ListFilesTool) Name() string {
	return "list_files"
}

func (t *ListFilesTool) CodeModeParallel() bool { return true }

// Description 返回列目录工具说明。
func (t *ListFilesTool) Description() string {
	return `列出工作目录内的文件。`
}

func (t *ListFilesTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"path":   toolStringParam("相对目录，默认根目录"),
		"offset": toolIntParam("跳过前几项，续读时照结果里给的填"),
		"limit":  toolIntParam("最多条数，可选；不填时装满单次结果上限为止"),
	})
}

// Run 列出 Agent 工作目录内的文件，按整条装进单次上限，装不下的写明 next_offset。
// 以前固定只列 200 条、不能翻页，第 201 个以后的文件模型永远看不到。
func (t *ListFilesTool) Run(ctx context.Context, input map[string]any) (string, error) {
	rel := stringFromInput(input, "path")
	if rel == "" {
		rel = "."
	}
	store := toolFileStore(t.store, t.root, t.protected)
	storeRel, err := store.Resolve(rel)
	if err != nil {
		return "", err
	}
	if store.Blocked(storeRel) {
		return "", errProtectedFile(rel)
	}
	entries, err := store.ReadDir(ctx, storeRel)
	if err != nil {
		return "", workspaceNotFound(rel, err)
	}
	offset, limit := pageInput(input)
	type entry struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Size int64  `json:"size,omitempty"`
	}
	out := []entry{}
	hidden := 0
	for _, item := range entries {
		if store.Blocked(joinStoreRel(storeRel, item.Name())) {
			hidden++
			continue
		}
		itemType := "file"
		if item.IsDir() {
			itemType = "directory"
		}
		row := entry{Name: item.Name(), Type: itemType}
		if !item.IsDir() {
			row.Size = item.Size()
		}
		out = append(out, row)
	}
	total := len(out)
	page := out[min(offset, total):]
	if limit > 0 && len(page) > limit {
		page = page[:limit]
	}
	result, _, err := fitEntries(len(page), toolBudget(ctx), func(n int) (string, error) {
		body, err := json.MarshalIndent(struct {
			Path   string `json:"path"`
			Total  int    `json:"total"`
			Notice string `json:"notice"`
			// 运行时配置不出现在列表里，但也不假装目录是干净的：模型该知道有东西被挡了，
			// 免得反复去猜文件名。
			ProtectedHidden int     `json:"protected_hidden"`
			NextOffset      int     `json:"next_offset,omitempty"`
			Entries         []entry `json:"entries"`
		}{
			Path: rel, Total: total, ProtectedHidden: hidden, Entries: page[:n],
			Notice:     listNotice(offset, n, total),
			NextOffset: nextOffsetIfMore(offset+n, total),
		}, "", "  ")
		return string(body), err
	})
	return result, err
}

func listNotice(offset, n, total int) string {
	if n == 0 {
		if total == 0 {
			return "目录是空的。"
		}
		return fmt.Sprintf("共 %d 项，offset=%d 已经越过最后一项。", total, offset)
	}
	return pageWindowNotice("项", offset+1, offset+n, total, fmt.Sprintf("用 offset=%d 接着列", offset+n))
}

func nextOffsetIfMore(next, total int) int {
	if next < total {
		return next
	}
	return 0
}

type ReadFileTool struct {
	root      string
	protected protectedFiles
	store     FileStore
	avatars   AvatarSource
	mu        sync.Mutex
	parts     []llm.ContentPart
}

// AvatarSource 让 read 不用先存文件就能看平台头像。Values 是 avatar 参数的取值说明。
type AvatarSource struct {
	Values string
	Load   func(ctx context.Context, source string) ([]byte, error)
}

type RunCommandTool struct {
	root    string
	timeout time.Duration
	// protected 是凭据配置文件。文件工具按它拒绝读写，沙盒按它把这些路径挡在
	// 命令的视野之外——命令能跑 cat、grep，那是唯一还拦得住的一层。
	protected protectedFiles
	// mcpConfigPath 用来找出 MCP 配置用 ${NAME} 引用的进程环境变量，命令拿不到它们，
	// 见 commandEnvironment。
	mcpConfigPath string
	// sandboxMode 见 CommandSandbox* 常量；sandbox 是当前平台探测到的实现。
	sandboxMode    string
	sandbox        commandSandbox
	sandboxNetwork bool
	// env is set only by fixed plugin entry points, never by model input.
	env      []string
	extraEnv map[string]string
	secrets  []string
}

// Name 返回命令执行工具名称。
func (t *RunCommandTool) Name() string {
	return "bash"
}

// Description 返回命令执行工具说明。
func (t *RunCommandTool) Description() string {
	return `在工作目录内执行允许列表里的短时命令，不经过 shell。不用于网页搜索、计时、提醒、周期任务、sleep 或后台驻留，这些有专用工具。`
}

func (t *RunCommandTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"command"}, map[string]any{
		"command":    toolStringParam("命令名"),
		"args":       toolStringArrayParam("参数，不经 shell 解析"),
		"cwd":        toolStringParam("相对执行目录"),
		"stdin":      toolStringParam("可选标准输入内容"),
		"timeout_ms": toolIntParam("超时毫秒"),
	})
}

// Run 在 Agent 工作目录内执行命令。
func (t *RunCommandTool) Run(ctx context.Context, input map[string]any) (string, error) {
	command := stringFromInput(input, "command")
	if command == "" {
		return "", errors.New("command is required")
	}
	if strings.ContainsAny(command, `/\`) {
		return "", errors.New("command must be a binary name, not a path")
	}
	cwd, err := safePath(t.root, stringFromInput(input, "cwd"))
	if err != nil {
		return "", err
	}
	return t.run(ctx, input, command, stringSliceFromInput(input, "args"), cwd)
}

func (t *RunCommandTool) run(ctx context.Context, input map[string]any, command string, args []string, cwd string) (string, error) {
	timeout := time.Duration(intFromInput(input, "timeout_ms", int(t.timeout.Milliseconds()))) * time.Millisecond
	if timeout <= 0 || timeout > t.timeout {
		timeout = t.timeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, sandboxKind, err := t.commandFor(runCtx, command, args)
	if err != nil {
		return "", err
	}
	cmd.Dir = cwd
	environment := t.commandEnvironment()
	if t.env != nil {
		environment = t.env
	}
	for key, val := range t.extraEnv {
		environment = setCommandEnvValue(environment, key, val)
	}
	cmd.Env = environmentWithCaller(ctx, environment)
	commandOutput, err := os.CreateTemp("", "diana-agent-command-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(commandOutput.Name()) }()
	defer func() { _ = commandOutput.Close() }()
	cmd.Stdout = commandOutput
	cmd.Stderr = commandOutput
	if stdinText, ok := input["stdin"].(string); ok && stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	start := time.Now()
	err = cmd.Run()
	duration := time.Since(start)
	exitCode := 0
	if err != nil {
		exitCode = -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if runCtx.Err() == context.DeadlineExceeded {
			exitCode = -1
		} else {
			return "", err
		}
	}
	outputFile := commandOutput
	if len(t.secrets) > 0 {
		// 先遮凭据再分页：落盘的完整输出和给模型的那一段都不带凭据原文。
		if outputFile, err = redactCommandOutput(commandOutput, t.secrets); err != nil {
			return "", err
		}
		defer func() { _ = outputFile.Close() }()
	}
	result := map[string]any{
		"command":     command,
		"args":        args,
		"cwd":         relPathForOutput(t.root, cwd),
		"exit_code":   exitCode,
		"timed_out":   runCtx.Err() == context.DeadlineExceeded,
		"duration_ms": duration.Milliseconds(),
		"truncated":   false,
		"output":      "",
	}
	// 让「这次到底有没有被隔离」出现在结果里：排查写入失败或网络不通时，
	// 第一个要确认的就是它。
	if sandboxKind != "" {
		result["sandbox"] = sandboxKind
		result["sandbox_network"] = t.sandboxNetwork
	} else {
		result["sandbox"] = "none"
	}
	// 成功和失败一样分页：失败时报错原样进上下文，以前不设限，一次编译报错就能塞满。
	skeleton, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	page, err := pageCommandOutput(outputFile, toolBudget(ctx), utf8.RuneCount(skeleton)+64, true, workspaceSpill(t.root))
	if err != nil {
		return "", err
	}
	result["output"], result["truncated"] = page.Output, page.Truncated
	if page.Truncated {
		// notice 和 full_output_path 按键名排在 output 前面，结果再长也不会先被截掉。
		result["notice"], result["full_output_path"] = page.Notice, page.FullOutputPath
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	if exitCode != 0 {
		return "", errors.New(string(body))
	}
	return string(body), nil
}

// commandFor 按沙盒模式决定这条命令怎么起。require 模式下没有可用沙盒就直接拒绝，
// 不能退回裸执行——那正是这个模式要防的事。
func (t *RunCommandTool) commandFor(ctx context.Context, command string, args []string) (*exec.Cmd, string, error) {
	if command != "" {
		var err error
		if strings.ContainsAny(command, `/\\`) {
			command, err = exec.LookPath(command)
		} else {
			command, err = t.resolveCommand(command)
		}
		if err != nil {
			return nil, "", err
		}
	}
	mode := normalizeCommandSandboxMode(t.sandboxMode)
	if mode == CommandSandboxOff {
		return procgroup.CommandContext(ctx, command, args...), "", nil
	}
	if !t.sandbox.available() {
		if mode == CommandSandboxRequire {
			return nil, "", fmt.Errorf("command sandbox is required but unavailable on this host: install bubblewrap (Linux) or run on macOS with sandbox-exec")
		}
		return procgroup.CommandContext(ctx, command, args...), "", nil
	}
	return t.sandbox.wrap(ctx, t.root, t.sandboxNetwork, t.sandboxSecrets(), command, args), t.sandbox.kind, nil
}

// sandboxSecrets 是交给沙盒挡住的凭据路径。.diana/ 要先建出来：沙盒只收存在的路径，
// 目录还没有时命令可以抢先建一个同名目录往里塞东西，等运行时第一次写开关文件时
// 读到的就是命令写的内容。
func (t *RunCommandTool) sandboxSecrets() []string {
	_ = os.MkdirAll(DianaStateDir(t.root), 0o700)
	paths := t.protected.existingPaths()
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		seen[filepath.Clean(p)] = true
	}
	for _, extra := range hostSensitiveCredentialPaths(t.root) {
		if !seen[extra] {
			seen[extra] = true
			paths = append(paths, extra)
		}
	}
	return paths
}

// commandEnvironment 是命令继承的环境：Diana 自己的进程环境，去掉凭据。
//
//   - MCP 配置里用 ${NAME} 引用的那些变量：主人常把令牌放在进程环境里、配置只写引用。
//   - 名字像凭据的变量（TAVILY_API_KEY、GITHUB_TOKEN、DIANA_BILI_SESSDATA、编码代理
//     的 api_key_env 之类）和值里嵌着 userinfo 的地址（带账号密码的代理）。
//
// 跑 env、printenv 时这些就是令牌原文——沙箱挡的是文件，挡不住继承下来的
// 环境变量。run_command 是给模型在工作区里干活用的，不需要主人的凭据。
func (t *RunCommandTool) commandEnvironment() []string {
	env := withExecutionSearchPath(commandEnvironmentFor(os.Environ(), t.mcpConfigPath))
	if !t.sandboxNetwork {
		env = stripNetworkProxyEnv(env)
	}
	return env
}

func stripNetworkProxyEnv(environ []string) []string {
	proxyKeys := map[string]bool{
		"HTTP_PROXY": true, "http_proxy": true,
		"HTTPS_PROXY": true, "https_proxy": true,
		"ALL_PROXY": true, "all_proxy": true,
		"FTP_PROXY": true, "ftp_proxy": true,
		"SOCKS_PROXY": true, "socks_proxy": true,
		"NO_PROXY": true, "no_proxy": true,
	}
	filtered := environmentWithout(environ, proxyKeys)
	return append(filtered, "NO_PROXY=*", "no_proxy=*")
}

func commandEnvironmentFor(environ []string, mcpConfigPath string) []string {
	drop := secretmask.SensitiveEnvironmentNames(environ)
	// 剥离宿主认证代理套接字与会话句柄，防止通过 Unix Socket 借用宿主 SSH/GPG 密钥签名。
	for _, key := range []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO", "SECURITYSESSIONID"} {
		drop[key] = true
	}
	for _, item := range environ {
		name, value, _ := strings.Cut(item, "=")
		if secretmask.URLs(value) != value {
			drop[name] = true
		}
	}
	if strings.TrimSpace(mcpConfigPath) != "" {
		// 配置读不出来时只少摘这一类：这时也不知道该摘哪些，拦下命令只会让人摸不着头脑。
		if servers, err := loadMCPServers(mcpConfigPath); err == nil {
			for name := range mcpReferencedEnvironment(servers) {
				drop[name] = true
			}
		}
	}
	return environmentWithout(environ, drop)
}

const readImageMaxBytes = NoSizeLimit

// NewReadFileTool 返回只从 store 读文件的 read，给看不到整个工作目录的发言者用。
func NewReadFileTool(store FileStore) *ReadFileTool {
	return &ReadFileTool{store: store}
}

// WithAvatars 返回同一份 read，多一个 avatar 来源。
func (t *ReadFileTool) WithAvatars(avatars AvatarSource) *ReadFileTool {
	return &ReadFileTool{root: t.root, protected: t.protected, store: t.store, avatars: avatars}
}

// Name 返回读文件工具名称。
func (t *ReadFileTool) Name() string {
	return "read"
}

func (t *ReadFileTool) CodeModeParallel() bool { return true }

// Description 返回读文件工具说明。
func (t *ReadFileTool) Description() string {
	view, member := "", ""
	if t.avatars.Load != nil {
		view, member = "，看平台头像填 avatar，不用先下载", "和头像"
	}
	return `按行读取工作目录内的文本文件，或直接查看工作目录里的图片（返回真实画面）` + view + `。群成员限本群的文件（如 download 返回的 path）` + member + `，其他文件仅主人。读文本默认从第 1 行到单次上限，没读完给出续读 offset；看图成功不代表已发到聊天，发给用户用 send。`
}

func (t *ReadFileTool) InputSchema() map[string]any {
	properties := map[string]any{
		"path":        toolStringParam("相对路径"),
		"offset":      toolIntParam("起始行，从 1 起"),
		"limit":       toolIntParam("最多行数，可选；不填时读到单次结果上限为止"),
		"char_offset": toolIntParam("单行超过上限时，从 offset 那一行的第几个字接着读（从 0 起），照结果里给的填"),
	}
	if t.avatars.Load == nil {
		return toolObjectSchema([]string{"path"}, properties)
	}
	properties["avatar"] = toolStringParam("平台头像，和 path 二选一：" + t.avatars.Values)
	return toolObjectSchema(nil, properties)
}

func (t *ReadFileTool) ToolResultParts(string) []llm.ContentPart {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]llm.ContentPart(nil), t.parts...)
}

func (t *ReadFileTool) clearImageParts() {
	t.mu.Lock()
	t.parts = nil
	t.mu.Unlock()
}

func (t *ReadFileTool) readImageFile(ctx context.Context, store FileStore, storeRel, rel, mediaType string) (string, error) {
	if isCodeModeChild(ctx) {
		return "", fmt.Errorf("%s 是图片（%s），请直接调用 read 查看画面，不要在 codemode 脚本里读取图片", rel, mediaType)
	}
	_, data, err := ReadStoreFile(ctx, store, storeRel, readImageMaxBytes)
	if err != nil {
		return "", err
	}
	if sniffed := SniffMediaType(data); strings.HasPrefix(sniffed, "image/") {
		mediaType = sniffed
	}
	return t.attachImage("path", rel, mediaType, data)
}

func (t *ReadFileTool) readAvatar(ctx context.Context, source string) (string, error) {
	if isCodeModeChild(ctx) {
		return "", errors.New("头像是图片，请直接调用 read 查看画面，不要在 codemode 脚本里读取图片")
	}
	data, err := t.avatars.Load(ctx, source)
	if err != nil {
		return "", err
	}
	mediaType := SniffMediaType(data)
	if !strings.HasPrefix(mediaType, "image/") {
		return "", fmt.Errorf("平台返回的头像不是图片（%s）", mediaType)
	}
	return t.attachImage("avatar", source, mediaType, data)
}

// attachImage 把画面附到这次结果上。field、value 是模型填的来源，原样写回结果。
func (t *ReadFileTool) attachImage(field, value, mediaType string, data []byte) (string, error) {
	imageURL := "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)
	t.mu.Lock()
	t.parts = []llm.ContentPart{{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: "high"}}
	t.mu.Unlock()
	return marshalToolResult(map[string]any{
		"status":     "loaded",
		field:        value,
		"media_type": mediaType,
		"bytes":      len(data),
		"message":    "真实画面已附加到工具结果；尚未发送到聊天。",
	})
}

// Run 按行读取 Agent 工作目录内的文本文件，或直接加载图片画面。
func (t *ReadFileTool) Run(ctx context.Context, input map[string]any) (string, error) {
	t.clearImageParts()
	rel := stringFromInput(input, "path")
	if t.avatars.Load != nil {
		avatar := stringFromInput(input, "avatar")
		switch {
		case avatar != "" && rel != "":
			return "", errors.New("path 和 avatar 只能填一个：读文件填 path，看头像填 avatar")
		case avatar != "":
			return t.readAvatar(ctx, avatar)
		case rel == "":
			return "", errors.New("path 和 avatar 要填一个：读文件填 path，看头像填 avatar")
		}
	}
	if rel == "" {
		return "", errors.New("path is required")
	}
	store := toolFileStore(t.store, t.root, t.protected)
	storeRel, err := store.Resolve(rel)
	if err != nil {
		return "", err
	}
	if store.Blocked(storeRel) {
		return "", errProtectedFile(rel)
	}
	info, err := store.Stat(ctx, storeRel)
	if err != nil {
		return "", workspaceNotFound(rel, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory", rel)
	}
	file, err := store.Open(ctx, storeRel)
	if err != nil {
		return "", err
	}
	defer file.Close()
	// 先看开头认类型：图片直接按视觉附件加载；其他二进制拒绝并提示用 files stat。
	head := make([]byte, 8<<10)
	headLen, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	mediaType := SniffMediaType(head[:headLen])
	if strings.HasPrefix(mediaType, "image/") && mediaType != "image/svg+xml" {
		return t.readImageFile(ctx, store, storeRel, rel, mediaType)
	}
	if looksBinaryContent(head[:headLen]) {
		return "", fmt.Errorf("%s 是二进制文件（%s），read 支持文本和位图图片；其他二进制文件用 bash 的 stat 或无容器时的 manage_files 看大小和类型", rel, mediaType)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}

	return readTextPage(file, rel, max(intFromInput(input, "offset", 1), 1), max(intFromInput(input, "limit", 0), 0),
		max(intFromInput(input, "char_offset", 0), 0), toolBudget(ctx))
}

// readTextPage 是 read 的按行翻页：从第 offset 行起读能装进 budget 的若干行（最多 limit 行，
// ≤0 不限），没读完写明续读 offset；单行超限时按字分段并写明 char_offset。read_skill 读
// SKILL.md 也用它，两边的参数和结果格式保持一样。
func readTextPage(file io.ReadSeeker, rel string, offset, limit, charOffset, budget int) (string, error) {
	if charOffset > 0 {
		return readFileLineSegment(file, rel, offset, charOffset, budget)
	}
	// 边读边数行，只留下这一页可能用到的：内存跟着单次上限走，不跟着文件大小走。
	total, selected, err := scanFileLines(file, offset, limit, budget)
	if err != nil {
		return "", err
	}
	if offset > total {
		return fmt.Sprintf("%s 共 %d 行，offset=%d 已经越过文件末尾。", rel, total, offset), nil
	}
	header := func(n int) string {
		end := offset - 1 + n
		var out strings.Builder
		fmt.Fprintf(&out, "%s 第 %d-%d 行（共 %d 行）\n", rel, offset, end, total)
		if end < total {
			fmt.Fprintf(&out, "还有 %d 行未读，用 offset=%d 继续。\n", total-end, end+1)
		}
		out.WriteString("\n")
		return out.String()
	}
	result, n, err := fitEntries(len(selected), budget, func(n int) (string, error) {
		return header(n) + strings.Join(selected[:n], "\n"), nil
	})
	if err != nil || n > 1 || utf8.RuneCountInString(result) <= budget {
		return result, err
	}
	// 一行就超过上限（压缩过的 JS、单行 JSON）：按字分段读，结果里写明 char_offset。
	return readFileLineSegment(file, rel, offset, 0, budget)
}

// readFileLineSegment 读第 lineNo 行从第 charOffset 个字起、能装进 budget 的一段，并写明
// 这一行多长、下一段的 char_offset。整行流式读，不整行放进内存。
func readFileLineSegment(file io.ReadSeeker, rel string, lineNo, charOffset, budget int) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	reader := bufio.NewReaderSize(file, 64<<10)
	total := 0
	skipLine := func() (bool, error) {
		for {
			fragment, err := reader.ReadSlice('\n')
			if !errors.Is(err, bufio.ErrBufferFull) {
				if len(fragment) > 0 {
					total++
				}
				return err == nil, ignoreEOF(err)
			}
		}
	}
	for total < lineNo-1 {
		more, err := skipLine()
		if err != nil {
			return "", err
		}
		if !more {
			break
		}
	}
	if total < lineNo-1 {
		return fmt.Sprintf("%s 共 %d 行，offset=%d 已经越过文件末尾。", rel, total, lineNo), nil
	}
	// 表头最长不过一两百字，先留出来，剩下的给正文。
	room := max(budget-300-utf8.RuneCountInString(rel), 1)
	var segment strings.Builder
	lineRunes, used, ended, sawAny := 0, 0, false, false
	for {
		r, _, err := reader.ReadRune()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", err
			}
			ended = true
			break
		}
		sawAny = true
		if r == '\n' {
			break
		}
		if r == '\r' && peekNewline(reader) {
			continue // CRLF 的 \r 不算这一行的内容
		}
		if lineRunes >= charOffset && used < room {
			segment.WriteRune(r)
			used++
		}
		lineRunes++
	}
	if sawAny {
		total++
	}
	if !ended {
		for {
			more, err := skipLine()
			if err != nil {
				return "", err
			}
			if !more {
				break
			}
		}
	}
	end := min(charOffset+used, lineRunes)
	var out strings.Builder
	fmt.Fprintf(&out, "%s 第 %d 行第 %d–%d 字（这一行共 %d 字，文件共 %d 行）\n", rel, lineNo, charOffset, end, lineRunes, total)
	switch {
	case end < lineRunes:
		fmt.Fprintf(&out, "这一行超过单次结果上限 %d 字，没读完，用 offset=%d char_offset=%d 接着读。\n", ToolOutputMaxChars, lineNo, end)
	case lineNo < total:
		fmt.Fprintf(&out, "这一行读完了，下一行用 offset=%d 继续。\n", lineNo+1)
	}
	out.WriteString("\n")
	out.WriteString(segment.String())
	return out.String(), nil
}

func peekNewline(reader *bufio.Reader) bool {
	next, err := reader.Peek(1)
	return err == nil && next[0] == '\n'
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// scanFileLines 逐行读完整个文件，返回总行数和从第 from 行（从 1 开始）起的若干行：
// 最多 limit 行（≤0 不限），累计超过 budget 字就不再往下留（总行数照数）。
// CRLF 当一个换行；结尾的换行不多算一行，免得「共 N 行」比编辑器里看到的多一行。
func scanFileLines(reader io.Reader, from, limit, budget int) (int, []string, error) {
	buffered := bufio.NewReaderSize(reader, 64<<10)
	total, used := 0, 0
	// 单行只留够装满预算的字节：几百 MB 的单行文件也不会整行读进内存。
	keep := (budget + 1) * utf8.UTFMax
	var selected []string
	for {
		var line []byte
		lineBytes := 0
		var err error
		for {
			var fragment []byte
			fragment, err = buffered.ReadSlice('\n')
			lineBytes += len(fragment)
			if room := keep - len(line); room > 0 {
				line = append(line, fragment[:min(len(fragment), room)]...)
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				break
			}
		}
		if lineBytes > 0 {
			total++
			if total >= from && (limit <= 0 || len(selected) < limit) && used <= budget {
				text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
				selected = append(selected, text)
				used += utf8.RuneCountInString(text) + 1
			}
		}
		if errors.Is(err, io.EOF) {
			return total, selected, nil
		}
		if err != nil {
			return 0, nil, err
		}
	}
}

// safePath 将相对路径限制在 Agent 工作目录内。写法上的宽容（绝对路径、workspace/ 前缀等）
// 统一交给 NormalizeWorkspacePath，这里只负责最终落点的越界校验。
func safePath(root, rel string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("agent workdir is empty")
	}
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	normalized, err := NormalizeWorkspacePath(cleanRoot, rel)
	if err != nil {
		return "", err
	}
	candidate, err := filepath.Abs(filepath.Join(cleanRoot, normalized))
	if err != nil {
		return "", err
	}
	relation, err := filepath.Rel(cleanRoot, candidate)
	if err != nil {
		return "", err
	}
	if relation == ".." || strings.HasPrefix(relation, ".."+string(filepath.Separator)) {
		// NormalizeWorkspacePath 已经挡过一次，这里 Rel 再校验一遍兜底，阻止 ../ 逃出 Agent 工作目录。
		return "", fmt.Errorf("%w（%s 跑出了工作目录）", ErrWorkspacePath, strings.TrimSpace(rel))
	}
	resolvedRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return "", err
	}
	resolvedCandidate, err := evalSymlinksAllowMissing(candidate)
	if err != nil {
		return "", err
	}
	relation, err = filepath.Rel(resolvedRoot, resolvedCandidate)
	if err != nil {
		return "", err
	}
	if relation == ".." || strings.HasPrefix(relation, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s 经软链接指向了工作目录外面，不能读写；请改用工作目录里的真实文件", strings.TrimSpace(rel))
	}
	return candidate, nil
}

func evalSymlinksAllowMissing(path string) (string, error) {
	current := path
	missing := make([]string, 0, 4)
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

// stringFromInput 从工具输入中读取字符串字段。
func stringFromInput(input map[string]any, key string) string {
	if input == nil {
		return ""
	}
	value, _ := input[key].(string)
	return strings.TrimSpace(value)
}

// rawStringFromInput 从工具输入中读取字符串字段，不裁剪空白。
func rawStringFromInput(input map[string]any, key string) string {
	if input == nil {
		return ""
	}
	value, _ := input[key].(string)
	return value
}

// stringSliceFromInput 从工具输入中读取字符串数组字段。
func stringSliceFromInput(input map[string]any, key string) []string {
	if input == nil {
		return nil
	}
	switch values := input[key].(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if ok {
				out = append(out, text)
			}
		}
		return out
	case string:
		if strings.TrimSpace(values) == "" {
			return nil
		}
		return strings.Fields(values)
	default:
		return nil
	}
}

// boolFromInput 从工具输入中读取布尔字段。
func boolFromInput(input map[string]any, key string, fallback bool) bool {
	if input == nil {
		return fallback
	}
	switch value := input[key].(type) {
	case bool:
		return value
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return fallback
}

// intFromInput 从工具输入中读取整数字段。
func intFromInput(input map[string]any, key string, fallback int) int {
	if input == nil {
		return fallback
	}
	// JSON 反序列化后数字常见为 float64/json.Number，工具参数统一兼容这些类型。
	switch value := input[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		// 文本动作协议把参数值都当字符串传，"22600" 这样的续读位置也要认。
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return fallback
}

func relPathForOutput(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		return "."
	}
	return filepath.ToSlash(rel)
}

// protectedFiles 是运行时自己的配置文件集合：MCP 配置里存着访问令牌，扩展覆盖文件
// 记着每台机器人的开关。它们碰巧就落在 Agent 工作目录里（`MCPConfigPath` 默认就是
// `<工作目录>/.mcp.json`），而文件工具只拦「不许走出工作目录」，不看读的是什么——
// 于是一句「读一下 .mcp.json」就能把令牌原文打进聊天记录。
//
// 这些文件是给运行时读的，不是给模型读的：要看配置去 WebUI，要用 MCP 由运行时在本地
// 拼请求。所以按路径整个拦掉，读、搜、写都不放行，列目录里也不出现。
//
// 编码代理的登录态也在这里：托管安装的 Claude Code / Codex 放在工作目录下的
// coding-runtime 里，ChatGPT 设备登录拿到的 auth.json、CLI 自己的配置目录（Claude
// Code 的 .credentials.json、Codex 的 auth.json 和会话记录）都在其中。文件名由 CLI
// 决定、会随版本变，所以这两处按目录整个挡：目录下面的任何文件都不给读写。
type protectedFiles struct {
	files map[string]bool
	// dirs 是整个挡掉的目录，绝对路径，同时收了解析软链接之后的真实路径。
	dirs []string
}

// CodingRuntimeDirName 是编码代理托管运行时在工作目录下的目录名。assistant 包按它
// 安装 CLI、存登录态，这里按它挡凭据目录，两边必须是同一个名字。
const CodingRuntimeDirName = "coding-runtime"

// codingRuntimeCredentialDirs 是 coding-runtime 下存登录态的目录：auth 放设备登录
// 拿到的令牌，state 是交给 CLI 当 CLAUDE_CONFIG_DIR / CODEX_HOME 的配置目录。
// 同级的安装目录和 npm 缓存里没有凭据，不挡。
var codingRuntimeCredentialDirs = []string{"auth", "state"}

func agentProtectedFiles(cfg Config) protectedFiles {
	protected := protectedFiles{files: map[string]bool{}}
	for _, path := range []string{
		resolveMCPConfigPath(cfg),
		// 配置改指到工作目录外面时，目录里可能还躺着一份旧的默认配置，里面的令牌
		// 一样是真的。
		filepath.Join(cfg.WorkDir, defaultMCPConfigFileName),
	} {
		protected.add(path, false)
	}
	if strings.TrimSpace(cfg.WorkDir) != "" {
		// 扩展开关、对象名单、扩展位置、长期保存区索引都在 .diana/ 里，按目录整个挡：
		// 命令沙盒只对目录同时挡读和写，单个文件只挡得住读。
		protected.add(DianaStateDir(cfg.WorkDir), true)
		// 老版本放在根下的那几份，启动迁移之前（或迁移失败时）照样挡。
		for _, file := range legacyWorkspaceStateFiles {
			protected.add(file.legacyPath(cfg.WorkDir), false)
		}
		for _, name := range codingRuntimeCredentialDirs {
			protected.add(filepath.Join(cfg.WorkDir, CodingRuntimeDirName, name), true)
		}
	}
	runtimeSecretPaths.RLock()
	for path, dir := range runtimeSecretPaths.paths {
		protected.add(path, dir)
	}
	runtimeSecretPaths.RUnlock()
	return protected
}

// runtimeSecretPaths 是运行时登记的其他凭据位置：config.yaml（管理员密码、首启播种
// 的 API Key）、SQLite 数据库（全部插件凭据和 LLM 密钥）、日志（首启生成的管理员
// 密码只打印这一次）、内置浏览器的 profile（各站点登录态）、编码代理的登录目录。
// 它们大多在工作目录外面，文件工具本来就够不着；拦的是 run_command——沙箱只限制
// 写入，白名单里有 cat、strings 时一句 `cat ../diana.db` 就把所有凭据打进聊天记录。
var runtimeSecretPaths = struct {
	sync.RWMutex
	paths map[string]bool // 值为 true 表示整个目录
}{paths: map[string]bool{}}

// ProtectRuntimeFiles 登记几份凭据文件，文件工具和命令沙箱都不放行读取。
func ProtectRuntimeFiles(paths ...string) { protectRuntimePaths(false, paths) }

// ProtectRuntimeDirs 登记几个凭据目录，目录下的一切同样不放行。
func ProtectRuntimeDirs(paths ...string) { protectRuntimePaths(true, paths) }

func protectRuntimePaths(dir bool, paths []string) {
	runtimeSecretPaths.Lock()
	defer runtimeSecretPaths.Unlock()
	for _, path := range paths {
		if path = strings.TrimSpace(path); path != "" {
			runtimeSecretPaths.paths[path] = dir
		}
	}
}

// add 登记一个路径：dir 为 true 时整个目录连同下面的一切都挡。
func (p *protectedFiles) add(path string, dir bool) {
	for _, form := range protectedPathForms(path) {
		if !dir {
			p.files[form] = true
			continue
		}
		form = strings.TrimRight(form, string(filepath.Separator))
		if form != "" && !slices.Contains(p.dirs, form) {
			p.dirs = append(p.dirs, form)
		}
	}
}

// protectedPathForms 返回一个路径的绝对形式和解析软链接之后的真实形式：safePath 只
// 保证解析后仍在工作目录内，没说不能指向凭据；macOS 上临时目录本身就是软链接，沙盒
// 按真实路径匹配。
func protectedPathForms(path string) []string {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	out := []string{abs}
	if resolved, err := evalSymlinksAllowMissing(abs); err == nil && resolved != abs {
		out = append(out, resolved)
	}
	return out
}

// WorkspaceFileProtected 报告工作目录下的相对路径 rel 是不是运行时自己的凭据配置。
// 给文件工具之外、同样按工作目录读文件的入口用（发附件、看图）：它们以前不看这份
// 名单，一句「把 .mcp.json 当文件发给我」就把令牌原文发进了聊天。路径不合法时
// 返回 false，交给调用方自己的路径校验去报错。
func WorkspaceFileProtected(cfg Config, rel string) bool {
	path, err := safePath(cfg.WorkDir, rel)
	if err != nil {
		return false
	}
	return agentProtectedFiles(cfg).blocked(path)
}

// WorkspaceProtectedFunc 和 WorkspaceFileProtected 一样判断，但名单只建一次，给要把
// 一整个目录逐项过一遍的入口用（WebUI 文件页）。rel 必须已经是工作目录内的相对路径；
// 这里只看是不是凭据，越不越界由调用方自己挡。
func WorkspaceProtectedFunc(cfg Config) func(rel string) bool {
	protected := agentProtectedFiles(cfg)
	root, err := filepath.Abs(cfg.WorkDir)
	if err != nil || strings.TrimSpace(cfg.WorkDir) == "" {
		return func(string) bool { return false }
	}
	return func(rel string) bool {
		return protected.blocked(filepath.Join(root, filepath.FromSlash(rel)))
	}
}

// RuntimeSecretPath 报告一个绝对路径是不是运行时登记过的凭据（数据库、config.yaml、
// MCP 配置、编码代理登录态……）。给按平台适配器给出的本机路径读文件的入口用：聊天
// 媒体的本地缓存路径来自消息记录，不能让它指到凭据上再被存进工作目录。
func RuntimeSecretPath(cfg Config, abs string) bool {
	abs = strings.TrimSpace(abs)
	if abs == "" || !filepath.IsAbs(abs) {
		return false
	}
	return agentProtectedFiles(cfg).blocked(filepath.Clean(abs))
}

// blocked 判断这个路径是不是运行时凭据配置，或者落在整个挡掉的目录里（含目录本身）。
// path 必须是已经过 safePath 的绝对路径。
func (p protectedFiles) blocked(path string) bool {
	if len(p.files) == 0 && len(p.dirs) == 0 {
		return false
	}
	if p.matches(path) {
		return true
	}
	resolved, err := evalSymlinksAllowMissing(path)
	return err == nil && p.matches(resolved)
}

// containsWithin 判断 dir 目录下面（含 dir 本身）有没有凭据文件或凭据目录。整个目录
// 挪走或删掉时要先问这个：名单按路径匹配，目录本身不在名单里，里面的东西却在。
func (p protectedFiles) containsWithin(dir string) bool {
	forms := []string{dir}
	if resolved, err := evalSymlinksAllowMissing(dir); err == nil && resolved != dir {
		forms = append(forms, resolved)
	}
	inside := func(candidate string) bool {
		for _, form := range forms {
			if candidate == form || strings.HasPrefix(candidate, form+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	for file := range p.files {
		if inside(file) {
			return true
		}
	}
	for _, protectedDir := range p.dirs {
		if inside(protectedDir) {
			return true
		}
	}
	return p.blocked(dir)
}

func (p protectedFiles) matches(path string) bool {
	if p.files[path] {
		return true
	}
	for _, dir := range p.dirs {
		if path == dir || strings.HasPrefix(path, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// existingPaths 返回当前真实存在的凭据文件和凭据目录，排序后给沙盒用。不存在的路径
// 不能交给 bubblewrap：绑定目标不存在会让整条命令起不来，而「配置还没生成」是常态。
// 目录只认显式登记成目录的那些。
func (p protectedFiles) existingPaths() []string {
	if len(p.files) == 0 && len(p.dirs) == 0 {
		return nil
	}
	out := make([]string, 0, len(p.files)+len(p.dirs))
	for path := range p.files {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			out = append(out, path)
		}
	}
	for _, dir := range p.dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// errProtectedFile 的措辞要让模型能如实转述：这不是「文件不存在」，也不是权限没配好。
func errProtectedFile(rel string) error {
	return fmt.Errorf("%s 是 Diana 的运行时配置或凭据存储，里面可能有 MCP、编码代理的访问令牌、密钥或登录态，工具不提供读写；要查看或修改请在 WebUI 的扩展页或编码代理设置里操作", rel)
}

// registeredFinalizeFields 记下进程里声明过的 send 附加字段名（rich 等）。模型把字段写成
// <rich>…</rich> 标签又没被收尾步骤认出时，出站兜底按名字拆掉标签、保留正文。
var registeredFinalizeFields sync.Map

// IsFinalizeFieldName 报告 name 是否曾被声明成 send 的附加字段。
func IsFinalizeFieldName(name string) bool {
	_, ok := registeredFinalizeFields.Load(strings.ToLower(name))
	return ok
}
