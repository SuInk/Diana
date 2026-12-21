package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func sortedKeys(values map[string]string) []string {
	keys := []string{}
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type ExtensionAdminRequest struct {
	Operation string `json:"operation"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	ProfileID string `json:"profile_id,omitempty"`
	// ProfileIDs 是调用方（WebUI）补上的现有机器人列表，只在不带 ProfileID 时用：
	// list 据此给 skill 算「几台开着」，enabled 据此给每台统一写开关。不从请求体读。
	ProfileIDs    []string          `json:"-"`
	Enabled       bool              `json:"enabled"`
	Content       string            `json:"content,omitempty"`
	SourceURL     string            `json:"source_url,omitempty"`
	ArchiveBase64 string            `json:"archive_base64,omitempty"`
	Subdir        string            `json:"subdir,omitempty"`
	Path          string            `json:"path,omitempty"`
	Files         map[string]string `json:"files,omitempty"`
	DeleteFiles   []string          `json:"delete_files,omitempty"`
	Replace       bool              `json:"replace,omitempty"`
	Config        map[string]any    `json:"config,omitempty"`
	// Preset/Transport/Values 让 save 和 verify 按内置模板拼出 Config，拼完之后和
	// 手填的配置走同一条路。Action 目前只有 presets 用：list（默认）/ hide / show。
	Action    string            `json:"action,omitempty"`
	Preset    string            `json:"preset,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Values    map[string]string `json:"values,omitempty"`
	// Audience 只用于 audience 操作：限定这个扩展开放给哪些人、哪些群。
	Audience ExtensionAudience `json:"audience,omitempty"`
	// Resident 只用于 residency 操作：true 加进常驻名单，false 拿出去。Skill 例外，
	// 它不在名单里，不带 Resident 表示退回「看触发词」。
	Resident     *bool    `json:"resident,omitempty"`
	ClearHeaders []string `json:"clear_headers,omitempty"`
	ClearEnv     []string `json:"clear_env,omitempty"`
}

// extensionID 把「类型 + 名称」解析成目录里的扩展 ID，顺带确认它确实存在。
func (m *ExtensionManager) extensionID(kind, name string) (string, error) {
	for _, state := range m.Extensions() {
		if state.Kind == ExtensionKind(kind) && state.Name == name {
			return state.ID, nil
		}
	}
	return "", fmt.Errorf("扩展不存在")
}

// existingMCPServer 查这个名字当前有没有装过。预设那段要先知道这一点，才能决定
// 机密字段能不能留空。
func existingMCPServer(m *ExtensionManager, name string) (mcpServerConfig, bool) {
	server, ok := m.mcpConfigs[name]
	return server, ok
}

func extensionAdminManager(cfg Config) (*ExtensionManager, error) {
	cfg = cfg.WithDefaults()
	m := &ExtensionManager{cfg: cfg, registry: NewToolRegistry(), mcpConfigs: map[string]mcpServerConfig{}, mcpRuntimes: map[string]*mcpServerRuntime{}, mcpErrors: map[string]string{}, mcpToolNames: map[string][]string{}}
	if err := m.reloadSkills(); err != nil {
		return nil, err
	}
	servers, err := loadMCPServers(resolveMCPConfigPath(cfg))
	if err != nil {
		return nil, err
	}
	m.mcpConfigs = servers
	if err := migrateLegacyMCPDisable(cfg.WorkDir, servers); err != nil {
		return nil, err
	}
	return m, nil
}

// AdministerExtensions never starts MCP processes on a catalog read or save.
// A connection is opened only for the explicit test operation.
func AdministerExtensions(ctx context.Context, cfg Config, req ExtensionAdminRequest) (any, error) {
	m, err := extensionAdminManager(cfg)
	if err != nil {
		return nil, err
	}
	defer m.Close()
	switch req.Operation {
	case "list":
		states := m.Extensions()
		overrides, err := LoadExtensionOverrides(m.cfg.WorkDir, req.ProfileID)
		if err != nil {
			return nil, err
		}
		audiences, err := LoadExtensionAudiences(m.cfg.WorkDir, req.ProfileID)
		if err != nil {
			return nil, err
		}
		all, err := loadExtensionOverrides(m.cfg.WorkDir)
		if err != nil {
			return nil, err
		}
		for i := range states {
			available := states[i].Enabled
			if states[i].Kind == ExtensionKindMCP {
				// MCP 的全局开关只是默认，机器人可以单独打开，没有「全局停用、这里打不开」。
				available = true
				if enabled, ok := overrides[states[i].ID]; ok {
					states[i].Enabled = enabled
				}
			} else if enabled, ok := overrides[states[i].ID]; ok {
				states[i].Enabled = states[i].Enabled && enabled
			}
			states[i].Available = &available
			if req.ProfileID == "" && states[i].Kind == ExtensionKindSkill && len(req.ProfileIDs) > 0 {
				on, total := 0, len(req.ProfileIDs)
				for _, profile := range req.ProfileIDs {
					if enabled, ok := all[profile][states[i].ID]; available && (!ok || enabled) {
						on++
					}
				}
				states[i].EnabledProfiles, states[i].ProfileCount = &on, &total
			}
			if req.ProfileID != "" {
				states[i].Resident = ResidentOverride(overrides, states[i].ID)
			}
			if states[i].Kind != ExtensionKindBuiltin && req.ProfileID != "" {
				members := overrides[MemberOverrideKey(states[i].ID)]
				states[i].MembersEnabled = &members
				if audience, ok := audiences[states[i].ID]; ok && !audience.Empty() {
					value := audience
					states[i].MemberAudience = &value
				}
			}
		}
		return map[string]any{"items": states}, nil
	case "presets":
		if req.Kind != "" && req.Kind != "mcp" {
			return nil, fmt.Errorf("不支持的扩展类型")
		}
		// 藏起来和放回来是同一件事的两个方向，跟着 presets 走：它们改的是这份清单的
		// 显隐，不是某条服务。已经装上的那条 MCP 要卸还是走 delete。
		if action := strings.TrimSpace(req.Action); action != "" && action != "list" {
			if action != "hide" && action != "show" {
				return nil, fmt.Errorf("presets 只认 list、hide、show")
			}
			if _, ok := presetByID(req.Preset); !ok {
				return nil, fmt.Errorf("预设不存在")
			}
			return nil, saveHiddenPreset(m.cfg.WorkDir, req.Preset, action == "hide")
		}
		installed := map[string]bool{}
		for name := range m.mcpConfigs {
			installed[name] = true
		}
		hidden, err := loadHiddenPresets(m.cfg.WorkDir)
		if err != nil {
			return nil, err
		}
		items := []map[string]any{}
		for _, preset := range MCPPresetList() {
			items = append(items, map[string]any{"preset": preset, "installed": installed[preset.Name], "hidden": hidden[preset.ID]})
		}
		return map[string]any{"items": items}, nil

	case "enabled":
		if req.ProfileID == "" && ExtensionKind(req.Kind) == ExtensionKindMCP {
			return nil, setMCPBotDefault(m.cfg, req.Name, req.Enabled)
		}
		if req.ProfileID == "" && ExtensionKind(req.Kind) != ExtensionKindSkill {
			return nil, fmt.Errorf("请选择机器人后调整启用状态")
		}
		found := false
		for _, s := range m.Extensions() {
			if s.Kind == ExtensionKind(req.Kind) && s.Name == req.Name {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("扩展不存在")
		}
		if req.ProfileID == "" {
			// Skill 没有全局默认开关可写：所有机器人统一就是给现有每台写一条显式开关，
			// 覆盖各自的设置；之后单台再改，照样按那台自己的来。
			if len(req.ProfileIDs) == 0 {
				return nil, fmt.Errorf("还没有机器人，先添加一台再调整启用状态")
			}
			return nil, saveExtensionOverrideForProfiles(m.cfg.WorkDir, req.ProfileIDs, req.Kind+":"+req.Name, req.Enabled)
		}
		if err := saveExtensionOverride(m.cfg.WorkDir, req.ProfileID, req.Kind+":"+req.Name, req.Enabled); err != nil {
			return nil, err
		}
		// 启用一条 MCP 时真连一次。以前这一步只写一条覆盖就返回，连不上的服务
		// 照样显示为「已启用」，失败只在后台日志里——用户要到某次对话里工具没
		// 反应才知道。开关仍然照常保存：连不上常常只是对面还没起来。
		if req.Enabled && ExtensionKind(req.Kind) == ExtensionKindMCP {
			if server, ok := m.mcpConfigs[req.Name]; ok {
				names, err := probeMCPServer(ctx, req.Name, server, m.cfg)
				if err != nil {
					return map[string]any{"ok": true, "warning": fmt.Sprintf("已启用，但连接测试没通过：%v。这条服务现在还不能用。", err)}, nil
				}
				return map[string]any{"ok": true, "connected": true, "tools": names}, nil
			}
		}
		return nil, nil
	case "residency":
		// 三档只有一个可选的 bool：Resident 不带就是「跟随默认」，把键删掉。
		if req.ProfileID == "" {
			return nil, fmt.Errorf("请选择机器人后调整常驻档位")
		}
		// 档位只有插件、MCP 服务和 Skill 三种单位。别的 kind 写进去也没人读，
		// 留下的是一条永远不生效的死配置，不如当场说不行。
		switch ExtensionKind(req.Kind) {
		case ExtensionKindBuiltin, ExtensionKindMCP, ExtensionKindSkill:
		default:
			return nil, fmt.Errorf("只有插件、MCP 服务和 Skill 支持常驻档位")
		}
		id, err := m.extensionID(req.Kind, req.Name)
		if err != nil {
			return nil, err
		}
		return nil, SaveExtensionResidency(m.cfg.WorkDir, req.ProfileID, id, req.Resident, RecommendedResidencyIDs(m.cfg.CoreTools))
	case "members":
		if req.ProfileID == "" {
			return nil, fmt.Errorf("请选择机器人后调整权限")
		}
		kind := ExtensionKind(req.Kind)
		if kind != ExtensionKindMCP && kind != ExtensionKindSkill {
			return nil, fmt.Errorf("只有 MCP 服务和 Skill 支持群成员权限")
		}
		found := false
		for _, s := range m.Extensions() {
			if s.Kind == kind && s.Name == req.Name {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("扩展不存在")
		}
		return nil, saveExtensionOverride(m.cfg.WorkDir, req.ProfileID, MemberOverrideKey(req.Kind+":"+req.Name), req.Enabled)
	case "audience":
		if req.ProfileID == "" {
			return nil, fmt.Errorf("请选择机器人后调整权限")
		}
		kind := ExtensionKind(req.Kind)
		if kind != ExtensionKindMCP && kind != ExtensionKindSkill {
			return nil, fmt.Errorf("只有 MCP 服务和 Skill 支持群成员权限")
		}
		found := false
		for _, s := range m.Extensions() {
			if s.Kind == kind && s.Name == req.Name {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("扩展不存在")
		}
		return nil, saveExtensionAudience(m.cfg.WorkDir, req.ProfileID, req.Kind+":"+req.Name, req.Audience)
	}
	if req.Kind == "skill" {
		switch req.Operation {
		case "read":
			for _, skill := range m.Skills() {
				if skill.Name == req.Name {
					if strings.TrimSpace(req.Path) != "" {
						if skill.Content != "" && !filepath.IsAbs(skill.Path) {
							return nil, fmt.Errorf("内置 Skill 不包含附带文件")
						}
						return readSkillBundledFileForAdmin(filepath.Dir(skill.Path), req.Path)
					}
					content := skill.Content
					if content == "" {
						data, err := os.ReadFile(skill.Path)
						if err != nil {
							return nil, err
						}
						if len(data) > maxSkillFileBytes {
							return nil, fmt.Errorf("Skill 文件过大")
						}
						content = string(data)
					}
					var fileEntries []SkillBundledFileEntry
					if (skill.Content == "" || filepath.IsAbs(skill.Path)) && skill.Path != "" {
						fileEntries = inspectSkillBundledFiles(filepath.Dir(skill.Path))
					}
					files := make([]string, 0, len(fileEntries))
					for _, item := range fileEntries {
						files = append(files, item.Path)
					}
					return map[string]any{
						"content":      content,
						"managed":      skill.Managed,
						"bundled":      skill.Bundled,
						"source":       skill.Source,
						"files":        files,
						"file_entries": fileEntries,
					}, nil
				}
			}
			return nil, fmt.Errorf("Skill 不存在")
		case "save":
			return m.installSkill(ctx, skillInstallRequest{
				Name:          req.Name,
				Content:       req.Content,
				SourceURL:     req.SourceURL,
				ArchiveBase64: req.ArchiveBase64,
				Subdir:        req.Subdir,
				Replace:       req.Replace,
				Files:         req.Files,
				DeleteFiles:   req.DeleteFiles,
			})
		case "delete":
			_, err := m.uninstallSkill(req.Name)
			return nil, err
		}
	}
	if req.Kind != "mcp" {
		return nil, fmt.Errorf("不支持的扩展类型")
	}
	// 带了 preset 就先按预设把字段拼成配置，之后和手填的配置走同一条路：save 落盘、
	// verify 只验凭据不落盘。预设不再有自己的一套操作名——多一套名字就多一处要记得
	// 同步的地方，preset_save 当初正是这样漏在「要不要重建底座」的名单外。
	presetID, presetTransport := "", ""
	if strings.TrimSpace(req.Preset) != "" && (req.Operation == "save" || req.Operation == "verify") {
		// 编辑已经装好的那条时，令牌留空表示沿用旧的。
		_, installed := existingMCPServer(m, req.Name)
		config, err := mcpPresetConfig(req.Preset, req.Transport, req.Values, installed)
		if err != nil {
			return nil, err
		}
		presetID, presetTransport = req.Preset, req.Transport
		// 「服务可用」不在预设的字段表里，但那张表上有这个开关，原样带过去。
		if enabled, ok := req.Config["enabled"]; ok {
			config["enabled"] = enabled
		}
		req.Config = config
	}
	if !mcpServerNamePattern.MatchString(req.Name) {
		return nil, fmt.Errorf("无效 MCP 名称")
	}
	path := resolveMCPConfigPath(m.cfg)
	lock := extensionPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	servers, err := loadMCPServers(path)
	if err != nil {
		return nil, err
	}
	previous, exists := servers[req.Name]
	if req.Operation == "read" {
		if !exists {
			return nil, fmt.Errorf("MCP 不存在")
		}
		data, _ := json.Marshal(previous)
		var public map[string]any
		_ = json.Unmarshal(data, &public)
		// 凭据只给掩码：键还是那些键，值从以前的空串换成掩码，人能认出配的是哪一个。
		// 掩码原样交回来等于「保持原值」，和留空一样，见 keepsStoredSecret。
		public["headers"], public["env"] = maskedStringMap(previous.Headers), maskedStringMap(previous.Env)
		// 按查询参数认证的服务令牌就在地址里，地址也只给掩码，交回时同样还原。
		if previous.URL != "" {
			public["url"] = maskURLCredentials(previous.URL)
		}
		result := map[string]any{"config": public, "configured_headers": sortedKeys(previous.Headers), "configured_env": sortedKeys(previous.Env)}
		// 从预设装出来的，界面还用那张表来改：把出身和非机密字段一起给回去，
		// 机密字段只报掩码，原文要主人点「显示」走 reveal。
		if previous.Preset != "" {
			result["preset"], result["preset_transport"] = previous.Preset, previous.PresetTransport
			result["preset_values"] = presetValuesFromConfig(previous)
			masks := map[string]string{}
			for key, value := range presetSecretValuesFromConfig(previous) {
				masks[key] = maskSecret(value)
			}
			result["preset_secret_masks"] = masks
		}
		return result, nil
	}
	if req.Operation == "reveal" {
		// 明文只从这里出去，也只有 WebUI 调它：Agent 那边的扩展工具不转发任意操作，
		// extension_access 只用 list、members、audience 这几个。
		if !exists {
			return nil, fmt.Errorf("MCP 不存在")
		}
		return map[string]any{
			"url":            previous.URL,
			"preset_values":  presetFieldValues(previous, false),
			"headers":        cloneStringMap(previous.Headers),
			"env":            cloneStringMap(previous.Env),
			"preset_secrets": presetSecretValuesFromConfig(previous),
		}, nil
	}
	if req.Operation == "delete" {
		if !exists {
			return nil, fmt.Errorf("MCP 不存在")
		}
		delete(servers, req.Name)
		return nil, saveMCPServers(path, servers)
	}
	if req.Operation != "save" && req.Operation != "test" && req.Operation != "verify" {
		return nil, fmt.Errorf("不支持的操作")
	}
	if req.Operation == "save" && exists && !req.Replace {
		return nil, fmt.Errorf("同名 MCP 已存在")
	}
	server, err := mcpServerConfigFromInput(req.Config)
	if err != nil {
		return nil, err
	}
	if exists {
		server.InheritEnv = previous.InheritEnv
		server.Required = previous.Required
	}
	if _, hasInherit := req.Config["inherit_env"]; hasInherit && presetID == "" {
		inheritVal := boolFromInput(req.Config, "inherit_env", false)
		server.InheritEnv = &inheritVal
	}
	if presetID != "" {
		server.Preset, server.PresetTransport = presetID, presetTransport
		// 预设那张表只问地址和令牌，超时和工具名单它根本没有输入框——不原样
		// 保留的话，从这张表改一次地址就会把这些设置悄悄清回默认。
		if exists {
			server.StartupTimeoutSec, server.ToolTimeoutSec = previous.StartupTimeoutSec, previous.ToolTimeoutSec
			server.EnabledTools, server.DisabledTools = previous.EnabledTools, previous.DisabledTools
			server.ExposeCallerIdentity = previous.ExposeCallerIdentity
		}
	} else if exists {
		// 有人绕过表单直接改了配置，出身仍然保留：界面下次打开还是那张表，
		// 填的也还是配置里当前的值。
		server.Preset, server.PresetTransport = previous.Preset, previous.PresetTransport
	}
	// 凭据读出来只有掩码，所以「值留空」或「原样交回掩码」都只能理解成「保持原值」。
	// 但键整个不在提交里，那是人把那一行删掉了，就该真的删掉——通用表单里这些键本来
	// 就是自己填进去的。
	//
	// 预设表单是例外：它只提交自己那几个键，看不见也管不着别人额外注入的变量，
	// 按「不在提交里就删」处理会把它们连坐清掉，所以那条路径一律保留。
	keepAll := presetID != ""
	for key, value := range previous.Headers {
		if _, submitted := server.Headers[key]; !submitted && !keepAll {
			continue
		}
		if restored, ok := restoreStoredSecret(server.Headers[key], value, true); ok {
			if server.Headers == nil {
				server.Headers = map[string]string{}
			}
			server.Headers[key] = restored
		}
	}
	for key, value := range previous.Env {
		if _, submitted := server.Env[key]; !submitted && !keepAll {
			continue
		}
		if restored, ok := restoreStoredSecret(server.Env[key], value, true); ok {
			if server.Env == nil {
				server.Env = map[string]string{}
			}
			server.Env[key] = restored
		}
	}
	for _, key := range req.ClearHeaders {
		delete(server.Headers, key)
	}
	for _, key := range req.ClearEnv {
		delete(server.Env, key)
	}
	// 地址是读配置时给的掩码版本，原样交回就换回原文。WebUI 是主人自己操作，和请求头
	// 一样不要求同源；Agent 那条路要求同源，见 restoreMaskedMCPSecrets。
	if restored, ok := restoreMaskedURLCredentials(previous.URL, server.URL); ok {
		server.URL = restored
	}
	if err := rejectUnmatchedMasks(server, previous); err != nil {
		return nil, err
	}
	if err := server.validate(); err != nil {
		return nil, err
	}
	if err := validateMCPConfigValues(server); err != nil {
		return nil, err
	}
	if req.Operation == "verify" {
		account, supported, err := presetVerifyConfig(ctx, server)
		if !supported {
			return map[string]any{"verified": false, "supported": false, "message": "这种接法的凭据不经 Diana 的手，没法提前验，请用测试连接"}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"verified": true, "supported": true, "account": account}, nil
	}
	if req.Operation == "test" {
		details, err := probeMCPServerDetails(ctx, req.Name, server, m.cfg)
		if err != nil {
			// 原文照带：以前这里统一成一句「请检查地址、命令及凭据」，用户看不到
			// 到底是二进制没有、地址不对还是令牌过期，只能去翻后台日志。
			return nil, fmt.Errorf("MCP 连接或工具发现失败：%w", err)
		}
		out := map[string]any{
			"connected": true,
			"tools":     details.Tools,
			"transport": details.Transport,
		}
		if details.ServerInfo != "" {
			out["server_info"] = details.ServerInfo
		}
		if details.Resources > 0 {
			out["resources"] = details.Resources
		}
		if details.ResourceTemplates > 0 {
			out["resource_templates"] = details.ResourceTemplates
		}
		if details.Prompts > 0 {
			out["prompts"] = details.Prompts
		}
		return out, nil
	}
	// 本地进程形态的 MCP 缺二进制时，这台机器上它永远起不来。仍然保存：二进制可能
	// 是等会儿才挂上去的，为此拦住保存等于让人连配置都改不了。但必须当场说清楚，
	// 不能像以前那样只在后台日志里留一行 executable file not found。
	var warnings []string
	commandMissing := checkLocalMCPCommand(server)
	// 预设装出来的服务在落盘前验一次凭据：令牌被明确拒绝就不保存，省得装上一条
	// 表面正常、一调用就 401 的服务。连不上只当警告——内网实例、先配置后联网都是
	// 常事，为此拦住保存反而更难用。
	result := map[string]any{"ok": true}
	if server.Preset != "" {
		account, supported, err := presetVerifyConfig(ctx, server)
		switch {
		case !supported:
		case errors.Is(err, ErrPresetCredentialRejected):
			return nil, err
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("没能验证凭据：%v", err))
		default:
			// 验过了才说验过：有的接法根本没法验，不能让界面替它吹。
			result["verified"] = true
			if account != "" {
				result["account"] = account
			}
		}
		// 凭据对不代表这条服务跑得起来：gitea-mcp 的握手和工具发现根本不碰令牌，
		// 反过来令牌验得过也不代表进程在。所以保存时强制真连一次。命令都不在时
		// 不必再花一次启动超时去确认这件事。
		switch {
		case commandMissing != nil:
			warnings = append(warnings, localMCPCommandError(server, commandMissing).Error())
		default:
			if names, err := probeMCPServer(ctx, req.Name, server, m.cfg); err != nil {
				warnings = append(warnings, fmt.Sprintf("连接测试没通过：%v", err))
			} else {
				result["connected"] = true
				result["tools"] = names
			}
		}
	} else if commandMissing != nil {
		warnings = append(warnings, localMCPCommandError(server, commandMissing).Error())
	}
	if len(warnings) > 0 {
		result["warning"] = "已保存，但" + strings.Join(warnings, "；") + "。这条服务现在还不能用，修好后可以在它的卡片里重新测试连接。"
	}
	servers[req.Name] = server
	if err := saveMCPServers(path, servers); err != nil {
		return nil, err
	}
	return result, nil
}

// setMCPBotDefault 改 MCP 的全局开关，并清掉各台机器人的单独设置，让它们统一跟随。
// 和 setMCPEnabled 是同一件事，只是这里在管理页上：只写配置，不起也不停进程，进程
// 由调用方重建底座时按新配置决定。
func setMCPBotDefault(cfg Config, name string, enabled bool) error {
	name = strings.TrimSpace(name)
	path := resolveMCPConfigPath(cfg)
	lock := extensionPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	servers, err := loadMCPServers(path)
	if err != nil {
		return err
	}
	server, ok := servers[name]
	if !ok {
		return fmt.Errorf("扩展不存在")
	}
	value := enabled
	server.Enabled = &value
	servers[name] = server
	if err := saveMCPServers(path, servers); err != nil {
		return err
	}
	return clearBotEnabledOverrides(cfg.WorkDir, "mcp:"+name)
}
