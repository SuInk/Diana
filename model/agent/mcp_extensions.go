// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

var (
	mcpServerNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	environmentKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type MCPInstallTool struct {
	manager *ExtensionManager
}

func (t *MCPInstallTool) Name() string { return "mcp_install" }

func (t *MCPInstallTool) Description() string {
	return `安装并连接 MCP 服务，持久化后立即注册其工具。首次调用被拒，讲清要装什么，用户在后续消息同意后原样重发。`
}

func (t *MCPInstallTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name"}, map[string]any{
		"name":                toolStringParam("MCP 服务名"),
		"transport":           toolStringParam("连接方式：stdio、streamable_http、sse，留空按 command/url 自动识别"),
		"command":             toolStringParam("stdio 服务的启动命令，与 url 二选一"),
		"args":                toolStringArrayParam("stdio 服务的启动参数"),
		"env":                 toolStringMapParam("stdio 服务的环境变量，值可引用 ${ENV_VAR}"),
		"cwd":                 toolStringParam("stdio 服务的工作目录"),
		"url":                 toolStringParam("远程 MCP 服务地址，与 command 二选一"),
		"headers":             toolStringMapParam("远程服务请求头，值可引用 ${ENV_VAR}"),
		"enabled":             toolBoolParam("安装后是否立即启用，默认启用"),
		"startup_timeout_sec": toolIntParam("启动握手超时秒数，可选"),
		"tool_timeout_sec":    toolIntParam("单次工具调用超时秒数，可选"),
		"enabled_tools":       toolStringArrayParam("只暴露这些工具，留空表示全部"),
		"disabled_tools":      toolStringArrayParam("屏蔽这些工具"),
		"replace":             toolBoolParam("同名服务已存在时是否覆盖"),
	})
}

func (t *MCPInstallTool) ExplicitUserRequestKind() string { return "mcp" }

func (t *MCPInstallTool) Run(ctx context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	server, err := mcpServerConfigFromInput(input)
	if err != nil {
		return "", err
	}
	state, err := t.manager.installMCP(ctx, name, server, boolFromInput(input, "replace", false))
	if err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(map[string]any{
		"installed": state,
		"message":   "MCP 服务已持久化并在当前 Agent 会话中生效；可直接调用 tools 中列出的工具。",
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type MCPSetEnabledTool struct {
	manager *ExtensionManager
}

func (t *MCPSetEnabledTool) Name() string { return "mcp_set_enabled" }

func (t *MCPSetEnabledTool) Description() string {
	return `启用或停用已配置的 MCP 服务并刷新工具，无需重复审批；安装或更换服务配置仍需确认。`
}

func (t *MCPSetEnabledTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name", "enabled"}, map[string]any{
		"name":    toolStringParam("已配置的 MCP 服务名"),
		"enabled": toolBoolParam("true 启用，false 停用"),
	})
}

func (t *MCPSetEnabledTool) Run(ctx context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	state, err := t.manager.setMCPEnabled(ctx, name, boolFromInput(input, "enabled", true))
	if err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(map[string]any{"updated": state}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type MCPUninstallTool struct {
	manager *ExtensionManager
}

func (t *MCPUninstallTool) Name() string { return "mcp_uninstall" }

func (t *MCPUninstallTool) Description() string {
	return `卸载 MCP 服务：断开连接、移除工具并删除配置。首次调用被拒，讲清要卸什么，用户在后续消息同意后原样重发。`
}

func (t *MCPUninstallTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name"}, map[string]any{
		"name": toolStringParam("MCP 服务名"),
	})
}

func (t *MCPUninstallTool) ExplicitUserRequestKind() string { return "mcp" }

func (t *MCPUninstallTool) Run(_ context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	if err := t.manager.uninstallMCP(name); err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(map[string]any{
		"uninstalled": name,
		"message":     "MCP 服务已停止，工具已移除，配置项已删除。",
	}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (m *ExtensionManager) loadMCP(ctx context.Context) error {
	path := resolveMCPConfigPath(m.cfg)
	servers, err := loadMCPServers(path)
	if err != nil {
		return fmt.Errorf("load MCP config: %w", err)
	}
	m.mu.Lock()
	m.mcpConfigs = cloneMCPConfigs(servers)
	m.mu.Unlock()
	if err := migrateLegacyMCPDisable(m.cfg.WorkDir, servers); err != nil {
		return fmt.Errorf("migrate MCP bot overrides: %w", err)
	}
	optIns, err := mcpBotOptIns(m.cfg.WorkDir)
	if err != nil {
		return fmt.Errorf("load MCP bot overrides: %w", err)
	}
	usedNames := m.usedToolNames(nil)
	started := make([]*mcpServerRuntime, 0, len(servers))
	for _, name := range sortedMCPServerNames(servers) {
		server := servers[name]
		if validateErr := server.validate(); validateErr != nil {
			message := validateErr.Error()
			m.mu.Lock()
			m.mcpErrors[name] = message
			m.mu.Unlock()
			if server.Required {
				closeMCPRuntimes(started)
				return fmt.Errorf("mcp server %q: %w", name, validateErr)
			}
			continue
		}
		// 全局关着但有机器人单独打开，照样要起：每台机器人用不用由请求视图过滤。
		if !server.enabled() && !optIns["mcp:"+name] {
			continue
		}
		runtime, startErr := m.startManagedMCPRuntime(ctx, name, server, usedNames)
		if startErr != nil {
			m.mu.Lock()
			m.mcpErrors[name] = startErr.Error()
			if m.mcpRetryAt != nil {
				m.mcpRetryAt[name] = time.Now().Add(mcpReconnectBackoff)
			}
			m.mu.Unlock()
			if server.Required {
				closeMCPRuntimes(started)
				return startErr
			}
			continue
		}
		started = append(started, runtime)
		m.attachMCPRuntime(name, runtime)
	}
	return nil
}

func (m *ExtensionManager) startManagedMCPRuntime(ctx context.Context, name string, server mcpServerConfig, usedNames map[string]bool) (*mcpServerRuntime, error) {
	return startMCPServerRuntimeWithHook(ctx, name, server, m.cfg, usedNames, func() {
		m.scheduleMCPRefresh(name)
	})
}

func (m *ExtensionManager) scheduleMCPRefresh(name string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.bgCtx == nil {
		m.mu.Unlock()
		return
	}
	if m.mcpRefreshing == nil {
		m.mcpRefreshing = map[string]bool{}
	}
	if m.mcpRefreshing[name] {
		m.mu.Unlock()
		return
	}
	m.mcpRefreshing[name] = true
	bgCtx := m.bgCtx
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer recoverGoroutinePanic("mcp_tools_refresh")
		defer m.bgWG.Done()
		defer func() {
			m.mu.Lock()
			delete(m.mcpRefreshing, name)
			m.mu.Unlock()
		}()
		m.refreshMCPServerTools(bgCtx, name)
	}()
}

func (m *ExtensionManager) refreshMCPServerTools(ctx context.Context, name string) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return
	}
	runtime := m.mcpRuntimes[name]
	oldNames := append([]string(nil), m.mcpToolNames[name]...)
	m.mu.RUnlock()
	if runtime == nil || runtime.client == nil {
		return
	}
	startupTimeout := time.Duration(firstPositive(runtime.config.StartupTimeoutSec*1000, m.cfg.MCPStartupTimeoutMS)) * time.Millisecond
	refreshCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()

	usedNames := m.usedToolNames(oldNames)
	tools, err := discoverMCPRuntimeTools(refreshCtx, name, runtime.config, runtime.client, usedNames)
	if err != nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.mcpRuntimes[name] != runtime {
		m.mu.Unlock()
		return
	}
	currentOld := append([]string(nil), m.mcpToolNames[name]...)
	newNames := make([]string, 0, len(tools))
	newSet := make(map[string]bool, len(tools))
	for _, tool := range tools {
		newNames = append(newNames, tool.Name())
		newSet[tool.Name()] = true
	}
	runtime.tools = tools
	m.mcpToolNames[name] = newNames
	delete(m.mcpErrors, name)
	m.mu.Unlock()

	for _, oldName := range currentOld {
		if !newSet[oldName] {
			m.registry.Remove(oldName)
		}
	}
	for _, tool := range tools {
		m.registry.Register(tool)
	}
}

func (m *ExtensionManager) scheduleFailedMCPRetry(name string, server mcpServerConfig) {
	if m == nil || server.validate() != nil || checkLocalMCPCommand(server) != nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	if m.closed || m.bgCtx == nil || m.mcpRuntimes[name] != nil {
		m.mu.Unlock()
		return
	}
	if m.mcpRefreshing == nil {
		m.mcpRefreshing = map[string]bool{}
	}
	if m.mcpRetryAt == nil {
		m.mcpRetryAt = map[string]time.Time{}
	}
	if m.mcpRefreshing[name] || now.Before(m.mcpRetryAt[name]) {
		m.mu.Unlock()
		return
	}
	m.mcpRefreshing[name] = true
	m.mcpRetryAt[name] = now.Add(mcpReconnectBackoff)
	bgCtx := m.bgCtx
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer recoverGoroutinePanic("mcp_failed_retry")
		defer m.bgWG.Done()
		defer func() {
			m.mu.Lock()
			delete(m.mcpRefreshing, name)
			m.mu.Unlock()
		}()
		usedNames := m.usedToolNames(m.currentMCPToolNames(name))
		runtime, err := m.startManagedMCPRuntime(bgCtx, name, server, usedNames)
		if err != nil {
			m.mu.Lock()
			if !m.closed && m.mcpRuntimes[name] == nil {
				if _, stillConfigured := m.mcpConfigs[name]; stillConfigured {
					m.mcpErrors[name] = err.Error()
				}
			}
			m.mu.Unlock()
			return
		}
		m.mu.Lock()
		_, stillConfigured := m.mcpConfigs[name]
		if m.closed || !stillConfigured || m.mcpRuntimes[name] != nil {
			m.mu.Unlock()
			_ = runtime.Close()
			return
		}
		m.mu.Unlock()
		m.attachMCPRuntime(name, runtime)
	}()
}

func (m *ExtensionManager) installMCP(ctx context.Context, name string, server mcpServerConfig, replace bool) (ExtensionState, error) {
	name = strings.TrimSpace(name)
	if !mcpServerNamePattern.MatchString(name) {
		return ExtensionState{}, errors.New("MCP server name must use only letters, numbers, dot, underscore, or hyphen")
	}
	server = normalizeMCPServerConfig(server)
	if err := server.validate(); err != nil {
		return ExtensionState{}, err
	}
	if err := validateMCPConfigValues(server); err != nil {
		return ExtensionState{}, err
	}

	path := resolveMCPConfigPath(m.cfg)
	lock := extensionPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	servers, err := loadMCPServers(path)
	if err != nil {
		return ExtensionState{}, err
	}
	previous, exists := servers[name]
	if exists && !replace {
		return ExtensionState{}, fmt.Errorf("MCP server %q already exists; set replace=true only when the user requested replacement", name)
	}
	// 模型只见过掩码。改一条已有服务时想留着令牌，交回来的就是掩码，这里换回原文；
	// 去处变了就不换，见 restoreMaskedMCPSecrets。
	if exists {
		if server, err = restoreMaskedMCPSecrets(previous, server); err != nil {
			return ExtensionState{}, err
		}
	}
	if err := rejectUnmatchedMasks(server, previous); err != nil {
		return ExtensionState{}, err
	}
	// 身份透传和宿主环境继承只能主人在界面上开。这里是模型调的安装工具：它交来的值一律不认，
	// 覆盖同一个去处时沿用原来的身份透传设置；换了地址或命令就关掉，身份不能跟着去新地方。
	inheritFalse := false
	server.InheritEnv = &inheritFalse
	server.ExposeCallerIdentity = exists && previous.ExposeCallerIdentity &&
		server.URL == previous.URL && server.Command == previous.Command

	var runtime *mcpServerRuntime
	if server.enabled() {
		usedNames := m.usedToolNames(m.currentMCPToolNames(name))
		runtime, err = m.startManagedMCPRuntime(ctx, name, server, usedNames)
		if err != nil {
			return ExtensionState{}, err
		}
	}
	servers[name] = cloneMCPServerConfig(server)
	if err := saveMCPServers(path, servers); err != nil {
		if runtime != nil {
			_ = runtime.Close()
		}
		return ExtensionState{}, err
	}
	m.replaceMCPRuntime(name, runtime, servers)
	state, _ := m.mcpState(name)
	return state, nil
}

func (m *ExtensionManager) setMCPEnabled(ctx context.Context, name string, enabled bool) (ExtensionState, error) {
	name = strings.TrimSpace(name)
	path := resolveMCPConfigPath(m.cfg)
	lock := extensionPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	servers, err := loadMCPServers(path)
	if err != nil {
		return ExtensionState{}, err
	}
	server, exists := servers[name]
	if !exists {
		return ExtensionState{}, fmt.Errorf("MCP server %q not found", name)
	}
	value := enabled
	server.Enabled = &value
	server = normalizeMCPServerConfig(server)
	var runtime *mcpServerRuntime
	if enabled {
		usedNames := m.usedToolNames(m.currentMCPToolNames(name))
		runtime, err = m.startManagedMCPRuntime(ctx, name, server, usedNames)
		if err != nil {
			return ExtensionState{}, err
		}
	}
	servers[name] = server
	if err := saveMCPServers(path, servers); err != nil {
		if runtime != nil {
			_ = runtime.Close()
		}
		return ExtensionState{}, err
	}
	// 全局开关覆盖各台机器人：拨一下，所有机器人都回到跟随全局。
	if err := clearBotEnabledOverrides(m.cfg.WorkDir, "mcp:"+name); err != nil {
		if runtime != nil {
			_ = runtime.Close()
		}
		return ExtensionState{}, err
	}
	m.replaceMCPRuntime(name, runtime, servers)
	state, _ := m.mcpState(name)
	return state, nil
}

func (m *ExtensionManager) uninstallMCP(name string) error {
	name = strings.TrimSpace(name)
	path := resolveMCPConfigPath(m.cfg)
	lock := extensionPathLock(path)
	lock.Lock()
	defer lock.Unlock()
	servers, err := loadMCPServers(path)
	if err != nil {
		return err
	}
	if _, exists := servers[name]; !exists {
		return fmt.Errorf("MCP server %q not found", name)
	}
	delete(servers, name)
	if err := saveMCPServers(path, servers); err != nil {
		return err
	}
	m.replaceMCPRuntime(name, nil, servers)
	return nil
}

func (m *ExtensionManager) attachMCPRuntime(name string, runtime *mcpServerRuntime) {
	if runtime == nil {
		return
	}
	toolNames := make([]string, 0, len(runtime.tools))
	for _, tool := range runtime.tools {
		m.registry.Register(tool)
		toolNames = append(toolNames, tool.Name())
	}
	m.mu.Lock()
	m.mcpRuntimes[name] = runtime
	m.mcpToolNames[name] = toolNames
	delete(m.mcpErrors, name)
	m.mu.Unlock()
}

func (m *ExtensionManager) replaceMCPRuntime(name string, runtime *mcpServerRuntime, configs map[string]mcpServerConfig) {
	m.mu.Lock()
	oldRuntime := m.mcpRuntimes[name]
	oldNames := append([]string(nil), m.mcpToolNames[name]...)
	delete(m.mcpRuntimes, name)
	delete(m.mcpToolNames, name)
	delete(m.mcpErrors, name)
	m.mcpConfigs = cloneMCPConfigs(configs)
	m.mu.Unlock()
	for _, toolName := range oldNames {
		m.registry.Remove(toolName)
	}
	if oldRuntime != nil {
		_ = oldRuntime.Close()
	}
	if runtime != nil {
		m.attachMCPRuntime(name, runtime)
	}
}

func (m *ExtensionManager) currentMCPToolNames(name string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.mcpToolNames[name]...)
}

func (m *ExtensionManager) usedToolNames(exclude []string) map[string]bool {
	used := map[string]bool{}
	for _, name := range m.registry.Names() {
		used[name] = true
	}
	for _, name := range exclude {
		delete(used, name)
	}
	return used
}

func (m *ExtensionManager) mcpExtensionStates() []ExtensionState {
	m.mu.RLock()
	configs := cloneMCPConfigs(m.mcpConfigs)
	errorsByName := make(map[string]string, len(m.mcpErrors))
	toolsByName := make(map[string][]string, len(m.mcpToolNames))
	transportsByName := make(map[string]string, len(m.mcpRuntimes))
	hasRuntime := make(map[string]bool, len(m.mcpRuntimes))
	for name, message := range m.mcpErrors {
		errorsByName[name] = message
	}
	for name, tools := range m.mcpToolNames {
		toolsByName[name] = append([]string(nil), tools...)
	}
	for name, runtime := range m.mcpRuntimes {
		if runtime != nil {
			hasRuntime[name] = true
			if runtime.client != nil {
				if active := runtime.client.activeTransport(); active != "" {
					transportsByName[name] = active
				}
			}
		}
	}
	m.mu.RUnlock()
	states := make([]ExtensionState, 0, len(configs))
	for _, name := range sortedMCPServerNames(configs) {
		server := configs[name]
		source := ""
		if command := strings.TrimSpace(server.Command); command != "" {
			rawCmd, _ := splitMCPCommandLine(command, server.Args)
			source = filepath.Base(rawCmd)
		}
		if strings.TrimSpace(server.URL) != "" {
			source = redactedSourceURL(server.URL)
		}
		tools := toolsByName[name]
		sort.Strings(tools)
		// 运行期没有记到错误时，仍然便宜地查一次本地命令在不在。目录页本来就不
		// 启进程（见 AdministerExtensions 的注释），少了这一下，缺二进制的服务在
		// 卡片上和正常的一模一样，要等某次对话调用工具才暴露。
		message := errorsByName[name]
		if message == "" {
			if err := checkLocalMCPCommand(server); err != nil {
				message = localMCPCommandError(server, err).Error()
			}
		} else if !hasRuntime[name] {
			// 启动时偶发连不上的服务（例如旁路容器比 Diana 晚起几秒），在后台按退避间隔尝试自愈。
			m.scheduleFailedMCPRetry(name, server)
		}
		transport := transportsByName[name]
		if transport == "" {
			transport = server.transport()
		}
		states = append(states, ExtensionState{
			Kind:        ExtensionKindMCP,
			ID:          "mcp:" + name,
			Name:        name,
			Managed:     true,
			Installed:   true,
			Enabled:     server.enabled(),
			Source:      source,
			Transport:   transport,
			Tools:       tools,
			Credentials: mcpCredentialStates(server),
			Error:       message,
		})
	}
	return states
}

func (m *ExtensionManager) mcpState(name string) (ExtensionState, bool) {
	for _, state := range m.mcpExtensionStates() {
		if state.ID == "mcp:"+name {
			return state, true
		}
	}
	return ExtensionState{}, false
}

func mcpServerConfigFromInput(input map[string]any) (mcpServerConfig, error) {
	enabled := boolFromInput(input, "enabled", true)
	if _, hasEnabled := input["enabled"]; !hasEnabled {
		if disabled, ok := input["disabled"].(bool); ok {
			enabled = !disabled
		}
	}
	inheritEnv := false
	transport := stringFromInput(input, "transport")
	if transport == "" {
		transport = stringFromInput(input, "type")
	}
	cwd := stringFromInput(input, "cwd")
	if cwd == "" {
		cwd = stringFromInput(input, "working_directory")
	}
	if cwd == "" {
		cwd = stringFromInput(input, "workingDirectory")
	}
	server := mcpServerConfig{
		Transport:         transport,
		Command:           stringFromInput(input, "command"),
		Args:              stringSliceFromInput(input, "args"),
		Env:               stringMapFromInput(input, "env"),
		CWD:               cwd,
		URL:               stringFromInput(input, "url"),
		Headers:           stringMapFromInput(input, "headers"),
		InheritEnv:        &inheritEnv,
		Enabled:           &enabled,
		Required:          false,
		StartupTimeoutSec: intFromInput(input, "startup_timeout_sec", 0),
		ToolTimeoutSec:    intFromInput(input, "tool_timeout_sec", 0),
		EnabledTools:      stringSliceFromInput(input, "enabled_tools"),
		DisabledTools:     stringSliceFromInput(input, "disabled_tools"),
		// 安装工具的参数表里没有它，installMCP 也不认模型交来的值；只有界面会提交。
		ExposeCallerIdentity: boolFromInput(input, "expose_caller_identity", false),
	}
	server = normalizeMCPServerConfig(server)
	return server, validateMCPConfigValues(server)
}

func normalizeMCPServerConfig(server mcpServerConfig) mcpServerConfig {
	server.Transport = strings.TrimSpace(server.Transport)
	if normalized, err := normalizeMCPTransportChoice(server.Transport); err == nil {
		server.Transport = normalized
	}
	server.Command = strings.TrimSpace(server.Command)
	server.CWD = strings.TrimSpace(server.CWD)
	server.URL = strings.TrimSpace(server.URL)
	server.Args = cleanStringListPreserveOrder(server.Args)
	if server.commandPolicy == nil {
		server.Command, server.Args = splitMCPCommandLine(server.Command, server.Args)
	}
	server.EnabledTools = cleanStringList(server.EnabledTools)
	server.DisabledTools = cleanStringList(server.DisabledTools)
	server.Env = cleanStringMap(server.Env)
	server.Headers = cleanStringMap(server.Headers)
	return server
}

func validateMCPConfigValues(server mcpServerConfig) error {
	if err := server.validate(); err != nil {
		return err
	}
	// 上限放宽的理由：stdio 服务首次启动要现拉依赖（npx 下载能跑好几分钟），
	// 工具侧也有构建、抓取这类本来就慢的调用。上限只是防手滑写出一个近乎不超时
	// 的值，不该替人决定他的服务该多快。
	if server.StartupTimeoutSec > 300 {
		return errors.New("startup_timeout_sec cannot exceed 300")
	}
	if server.ToolTimeoutSec > 900 {
		return errors.New("tool_timeout_sec cannot exceed 900")
	}
	for key := range server.Env {
		if !environmentKeyPattern.MatchString(key) {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
	}
	for key, value := range server.Headers {
		if !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) {
			return fmt.Errorf("invalid HTTP header %q", key)
		}
		if reservedMCPHeader(key) {
			return fmt.Errorf("HTTP header %q cannot be overridden", key)
		}
	}
	return nil
}

func reservedMCPHeader(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	if strings.HasPrefix(key, "mcp-") {
		return true
	}
	switch key {
	case "host", "content-length", "content-type", "accept", "connection", "transfer-encoding", "origin":
		return true
	default:
		return false
	}
}

func stringMapFromInput(input map[string]any, key string) map[string]string {
	raw, ok := input[key]
	if !ok || raw == nil {
		return nil
	}
	out := map[string]string{}
	switch values := raw.(type) {
	case map[string]string:
		for itemKey, value := range values {
			out[itemKey] = value
		}
	case map[string]any:
		for itemKey, value := range values {
			if text, ok := value.(string); ok {
				out[itemKey] = text
			}
		}
	}
	return out
}

func cleanStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		if key = strings.TrimSpace(key); key != "" {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanStringListPreserveOrder(values []string) []string {
	return append([]string(nil), values...)
}

func cloneMCPConfigs(configs map[string]mcpServerConfig) map[string]mcpServerConfig {
	out := make(map[string]mcpServerConfig, len(configs))
	for name, server := range configs {
		out[name] = cloneMCPServerConfig(server)
	}
	return out
}

func cloneMCPServerConfig(server mcpServerConfig) mcpServerConfig {
	server.Args = append([]string(nil), server.Args...)
	server.EnabledTools = append([]string(nil), server.EnabledTools...)
	server.DisabledTools = append([]string(nil), server.DisabledTools...)
	server.Env = cloneStringMap(server.Env)
	server.Headers = cloneStringMap(server.Headers)
	if server.InheritEnv != nil {
		inheritEnv := *server.InheritEnv
		server.InheritEnv = &inheritEnv
	}
	if server.Enabled != nil {
		enabled := *server.Enabled
		server.Enabled = &enabled
	}
	return server
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

func closeMCPRuntimes(runtimes []*mcpServerRuntime) {
	for _, runtime := range runtimes {
		_ = runtime.Close()
	}
}
