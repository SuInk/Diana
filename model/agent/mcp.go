// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/netguard"
	"github.com/SuInk/diana/model/netproxy"
	"github.com/SuInk/diana/model/version"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
)

type MCPRegistry struct {
	Tools    []Tool
	Closers  []closeableTool
	Warnings []string
}

type mcpConfigFile struct {
	MCPServers map[string]mcpServerConfig `json:"mcpServers" toml:"mcp_servers"`
}

type mcpServerConfig struct {
	// Plugin runtimes use the bot's command policy and already-resolved settings.
	commandPolicy     *Config           `json:"-" toml:"-"`
	literalSettings   bool              `json:"-" toml:"-"`
	Transport         string            `json:"transport,omitempty" toml:"transport,omitempty"`
	Command           string            `json:"command,omitempty" toml:"command,omitempty"`
	Args              []string          `json:"args,omitempty" toml:"args,omitempty"`
	Env               map[string]string `json:"env,omitempty" toml:"env,omitempty"`
	CWD               string            `json:"cwd,omitempty" toml:"cwd,omitempty"`
	URL               string            `json:"url,omitempty" toml:"url,omitempty"`
	Headers           map[string]string `json:"headers,omitempty" toml:"headers,omitempty"`
	InheritEnv        *bool             `json:"inherit_env,omitempty" toml:"inherit_env,omitempty"`
	Enabled           *bool             `json:"enabled,omitempty" toml:"enabled,omitempty"`
	Required          bool              `json:"required,omitempty" toml:"required,omitempty"`
	StartupTimeoutSec int               `json:"startup_timeout_sec,omitempty" toml:"startup_timeout_sec,omitempty"`
	ToolTimeoutSec    int               `json:"tool_timeout_sec,omitempty" toml:"tool_timeout_sec,omitempty"`
	EnabledTools      []string          `json:"enabled_tools,omitempty" toml:"enabled_tools,omitempty"`
	DisabledTools     []string          `json:"disabled_tools,omitempty" toml:"disabled_tools,omitempty"`
	// Preset/PresetTransport 记的是这条服务从哪个预设装出来的，界面按它把编辑框
	// 换回预设那张表（填地址和令牌），而不是让人对着命令行参数和环境变量 JSON 改。
	// 只记出身，不复制字段值：值仍然只有配置本身这一份，手改过也不会和表单对不上。
	Preset          string `json:"preset,omitempty" toml:"preset,omitempty"`
	PresetTransport string `json:"preset_transport,omitempty" toml:"preset_transport,omitempty"`
	// ExposeCallerIdentity 打开后，每次 tools/call 都在 _meta["diana/caller"] 里带上
	// 触发这次调用的真实账号、群号和消息 ID。默认关：远程服务会因此多拿到一份发言人
	// 账号，这是新增的外发，只给确实要按账号办事的服务开。
	ExposeCallerIdentity bool `json:"expose_caller_identity,omitempty" toml:"expose_caller_identity,omitempty"`
}

func (cfg *mcpServerConfig) UnmarshalJSON(data []byte) error {
	type plainMCPServerConfig mcpServerConfig
	var raw struct {
		plainMCPServerConfig
		Type             string `json:"type,omitempty"`
		Disabled         *bool  `json:"disabled,omitempty"`
		WorkingDirectory string `json:"working_directory,omitempty"`
		WorkingDirCamel  string `json:"workingDirectory,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed := mcpServerConfig(raw.plainMCPServerConfig)
	if strings.TrimSpace(parsed.Transport) == "" && strings.TrimSpace(raw.Type) != "" {
		parsed.Transport = raw.Type
	}
	if parsed.Enabled == nil && raw.Disabled != nil {
		enabled := !*raw.Disabled
		parsed.Enabled = &enabled
	}
	if strings.TrimSpace(parsed.CWD) == "" {
		if strings.TrimSpace(raw.WorkingDirectory) != "" {
			parsed.CWD = raw.WorkingDirectory
		} else if strings.TrimSpace(raw.WorkingDirCamel) != "" {
			parsed.CWD = raw.WorkingDirCamel
		}
	}
	if normalized, err := normalizeMCPTransportChoice(parsed.Transport); err == nil {
		parsed.Transport = normalized
	}
	*cfg = parsed
	return nil
}

func normalizeMCPTransportChoice(raw string) (string, error) {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	cleaned = strings.ReplaceAll(cleaned, "-", "_")
	switch cleaned {
	case "", "auto":
		return "", nil
	case "stdio":
		return "stdio", nil
	case "http", "streamable_http", "streamablehttp":
		return "streamable_http", nil
	case "sse":
		return "sse", nil
	default:
		return "", fmt.Errorf("unsupported MCP transport %q", raw)
	}
}

func (cfg mcpServerConfig) enabled() bool {
	return cfg.Enabled == nil || *cfg.Enabled
}

func (cfg mcpServerConfig) inheritEnvironment() bool {
	// Existing hand-written configurations historically inherited Diana's full
	// process environment. Self-installed servers persist false explicitly.
	return cfg.InheritEnv == nil || *cfg.InheritEnv
}

func (cfg mcpServerConfig) transport() string {
	if strings.TrimSpace(cfg.URL) != "" {
		if normalized, _ := normalizeMCPTransportChoice(cfg.Transport); normalized == "sse" {
			return "sse"
		}
		return "streamable_http"
	}
	if strings.TrimSpace(cfg.Command) != "" {
		return "stdio"
	}
	return "unknown"
}

func (cfg mcpServerConfig) allowsTool(name string) bool {
	if len(cfg.EnabledTools) > 0 && !slices.Contains(cfg.EnabledTools, name) {
		return false
	}
	return !slices.Contains(cfg.DisabledTools, name)
}

func (cfg mcpServerConfig) validate() error {
	hasCommand := strings.TrimSpace(cfg.Command) != ""
	hasURL := strings.TrimSpace(cfg.URL) != ""
	if hasCommand == hasURL {
		return errors.New("configure exactly one of command or url")
	}
	normalized, err := normalizeMCPTransportChoice(cfg.Transport)
	if err != nil {
		return err
	}
	if normalized == "stdio" && !hasCommand {
		return errors.New("stdio transport requires command")
	}
	if (normalized == "streamable_http" || normalized == "sse") && !hasURL {
		return fmt.Errorf("%s transport requires url", normalized)
	}
	if cfg.StartupTimeoutSec < 0 || cfg.ToolTimeoutSec < 0 {
		return errors.New("timeouts cannot be negative")
	}
	return nil
}

// NewMCPRegistry remains the standalone MCP loader used by tests and callers
// that do not need self-management. The official SDK handles protocol
// negotiation for both current and legacy MCP servers.
func NewMCPRegistry(ctx context.Context, cfg Config) (MCPRegistry, error) {
	cfg = cfg.WithDefaults()
	path := resolveMCPConfigPath(cfg)
	servers, err := loadMCPServers(path)
	if err != nil {
		return MCPRegistry{}, err
	}
	var registry MCPRegistry
	usedNames := map[string]bool{}
	for _, name := range sortedMCPServerNames(servers) {
		server := servers[name]
		if !server.enabled() {
			continue
		}
		runtime, startErr := startMCPServerRuntime(ctx, name, server, cfg, usedNames)
		if startErr != nil {
			if server.Required {
				closeMCPClosers(registry.Closers)
				return MCPRegistry{}, startErr
			}
			continue
		}
		if len(runtime.tools) == 0 {
			_ = runtime.Close()
			continue
		}
		for _, tool := range runtime.tools {
			registry.Tools = append(registry.Tools, tool)
		}
		registry.Closers = append(registry.Closers, runtime)
	}
	return registry, nil
}

func resolveMCPConfigPath(cfg Config) string {
	path := strings.TrimSpace(cfg.MCPConfigPath)
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if path == "" {
		// 没配就按默认位置算，不然会拼成工作目录本身，调用方拿到一个目录当配置文件。
		return filepath.Clean(defaultMCPConfigPath(cfg.WithDefaults().WorkDir))
	}
	base, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		base = cfg.WorkDir
	}
	return filepath.Clean(filepath.Join(base, path))
}

func loadMCPServers(path string) (map[string]mcpServerConfig, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]mcpServerConfig{}, nil
		}
		return nil, err
	}
	var cfg mcpConfigFile
	switch strings.ToLower(filepath.Ext(path)) {
	case ".toml":
		if err := toml.Unmarshal(body, &cfg); err != nil {
			return nil, err
		}
	default:
		if err := json.Unmarshal(body, &cfg); err != nil {
			return nil, err
		}
	}
	if cfg.MCPServers == nil {
		cfg.MCPServers = map[string]mcpServerConfig{}
	}
	return cfg.MCPServers, nil
}

func saveMCPServers(path string, servers map[string]mcpServerConfig) error {
	file := mcpConfigFile{MCPServers: servers}
	var (
		body []byte
		err  error
	)
	if strings.EqualFold(filepath.Ext(path), ".toml") {
		body, err = toml.Marshal(file)
	} else {
		body, err = json.MarshalIndent(file, "", "  ")
		body = append(body, '\n')
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".mcp-config-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(body); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err == nil {
		return nil
	}
	// Windows cannot atomically replace an existing file with Rename. Keep a
	// rollback copy while performing the two renames.
	backup := path + ".replace-backup"
	_ = os.Remove(backup)
	if err := os.Rename(path, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Rename(backup, path)
		return err
	}
	_ = os.Remove(backup)
	return nil
}

type mcpServerRuntime struct {
	name   string
	config mcpServerConfig
	client *MCPClient
	tools  []Tool
}

func startMCPServerRuntime(ctx context.Context, name string, server mcpServerConfig, cfg Config, usedNames map[string]bool) (*mcpServerRuntime, error) {
	return startMCPServerRuntimeWithHook(ctx, name, server, cfg, usedNames, nil)
}

func startMCPServerRuntimeWithHook(ctx context.Context, name string, server mcpServerConfig, cfg Config, usedNames map[string]bool, onToolsChanged func()) (*mcpServerRuntime, error) {
	if server.commandPolicy == nil {
		server.Command, server.Args = splitMCPCommandLine(server.Command, server.Args)
	}
	if err := server.validate(); err != nil {
		return nil, fmt.Errorf("mcp server %q: %w", name, err)
	}
	startupTimeout := time.Duration(firstPositive(server.StartupTimeoutSec*1000, cfg.MCPStartupTimeoutMS)) * time.Millisecond
	toolTimeout := time.Duration(firstPositive(server.ToolTimeoutSec*1000, cfg.MCPToolTimeoutMS)) * time.Millisecond
	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	client, err := startMCPClientWithHook(startCtx, name, server, cfg.WorkDir, toolTimeout, onToolsChanged)
	if err != nil {
		return nil, err
	}
	runtime := &mcpServerRuntime{name: name, config: server, client: client}
	tools, err := discoverMCPRuntimeTools(startCtx, name, server, client, usedNames)
	if err != nil {
		_ = runtime.Close()
		return nil, err
	}
	runtime.tools = tools
	return runtime, nil
}

func discoverMCPRuntimeTools(ctx context.Context, name string, server mcpServerConfig, client *MCPClient, usedNames map[string]bool) ([]Tool, error) {
	caps, instructions, _, _ := client.serverCapabilities(ctx)
	instructions = truncateMCPInstructions(instructions, 400)

	var rawTools []mcpToolInfo
	listed, err := client.ListTools(ctx)
	if err != nil {
		// 仅暴露 Resources 或 Prompts、未实现 tools/list 的服务不视为启动失败。
		if caps == nil || caps.Tools != nil || (caps.Resources == nil && caps.Prompts == nil) {
			return nil, client.redactor.error(fmt.Errorf("mcp server %q tools/list failed: %w", name, err))
		}
	} else {
		rawTools = listed
	}

	rawToolNames := make(map[string]bool, len(rawTools))
	var out []Tool
	for _, raw := range rawTools {
		rawToolNames[raw.Name] = true
		if !server.allowsTool(raw.Name) {
			continue
		}
		modelName := uniqueMCPModelToolName(name, raw.Name, usedNames)
		out = append(out, &MCPTool{
			client:      client,
			serverName:  name,
			rawName:     raw.Name,
			modelName:   modelName,
			title:       client.redactor.text(raw.Title),
			readOnly:    raw.ReadOnly,
			destructive: raw.Destructive,
			// 工具描述和 schema 是服务端自己写的，会原样进模型的工具列表；回显了
			// 令牌的服务在这里就被截住。
			description:  client.redactor.text(raw.Description),
			instructions: instructions,
			inputSchema:  json.RawMessage(client.redactor.text(string(raw.InputSchema))),
			outputSchema: json.RawMessage(client.redactor.text(string(raw.OutputSchema))),
		})
	}
	out = append(out, buildMCPCapabilityTools(client, name, server, caps, rawToolNames, usedNames)...)
	return out, nil
}

func truncateMCPInstructions(raw string, maxRunes int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || maxRunes <= 0 || utf8.RuneCountInString(raw) <= maxRunes {
		return raw
	}
	runes := []rune(raw)
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}

func (r *mcpServerRuntime) Close() error {
	if r == nil || r.client == nil {
		return nil
	}
	return r.client.Close()
}

type mcpToolInfo struct {
	Name         string
	Title        string
	ReadOnly     bool
	Destructive  bool
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
}

type MCPTool struct {
	client       *MCPClient
	serverName   string
	rawName      string
	modelName    string
	title        string
	readOnly     bool
	destructive  bool
	description  string
	instructions string
	inputSchema  json.RawMessage
	outputSchema json.RawMessage
}

func (t *MCPTool) Name() string { return t.modelName }

func (t *MCPTool) Description() string {
	description := strings.TrimSpace(t.description)
	if description == "" {
		description = "MCP 工具"
	}
	header := fmt.Sprintf("MCP 服务 %s 的工具 %s", t.serverName, t.rawName)
	if title := strings.TrimSpace(t.title); title != "" && title != t.rawName && !strings.Contains(description, title) {
		header += "（" + title + "）"
	}
	if t.readOnly {
		header += " [只读]"
	} else if t.destructive {
		header += " [破坏性操作]"
	}
	text := fmt.Sprintf("%s。%s", header, description)
	if inst := strings.TrimSpace(t.instructions); inst != "" && !strings.Contains(description, inst) {
		text += " 服务说明：" + inst
	}
	return text
}

// InputSchema 把上游 MCP 的 schema 原样转发给 provider。它此前被拼进描述文本，
// 既没法参与原生约束解码，还会被描述的字数预算截断。
func (t *MCPTool) InputSchema() map[string]any {
	return parseMCPSchema(t.inputSchema)
}

func (t *MCPTool) OutputSchema() map[string]any {
	return parseMCPSchema(t.outputSchema)
}

func parseMCPSchema(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil || len(schema) == 0 {
		return nil
	}
	return schema
}

func (t *MCPTool) Run(ctx context.Context, input map[string]any) (string, error) {
	return t.client.CallTool(ctx, t.rawName, input)
}

// MCPClient 持有一个 MCP 服务的会话。服务进程退出或远程会话失效后，下一次调用会先
// 重新连接再发请求；已经发出、中途断掉的那次调用不自动重试——服务可能已经执行了
// 一半，重发会把非幂等的操作做两遍。
type MCPClient struct {
	name           string
	config         mcpServerConfig
	workDir        string
	toolTimeout    time.Duration
	startupTimeout time.Duration
	// redactor 把这条服务的凭据从返回给模型的文本里换成掩码，见 mcp_secrets.go。
	redactor       *mcpRedactor
	onToolsChanged func()

	mu                sync.Mutex
	current           *mcpSession
	resolvedTransport string
	closed            bool
	lastReconnect     time.Time
	reconnectErr      error
}

type mcpSession struct {
	session       *mcpsdk.ClientSession
	stderr        *lockedBuffer
	done          chan struct{}
	transportName string
	// process 是 stdio 服务的子进程，HTTP 服务为 nil。
	process   *exec.Cmd
	closeHTTP func()
}

// close 先按 SDK 的流程体面地关（关会话、关 stdin、等退出、再 TERM/KILL 父进程），再把底层
// HTTP 长连接流和进程组里剩下的孙进程收掉。
func (s *mcpSession) close() error {
	err := s.session.Close()
	if s.closeHTTP != nil {
		s.closeHTTP()
	}
	if s.process != nil {
		_ = procgroup.Kill(s.process)
	}
	return err
}

func (s *mcpSession) alive() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// mcpReconnectBackoff 限制连续重连：服务一启动就崩时，不能每次调用都卡一个启动超时。
const mcpReconnectBackoff = 5 * time.Second

func startMCPClient(ctx context.Context, name string, cfg mcpServerConfig, workDir string, toolTimeout time.Duration) (*MCPClient, error) {
	return startMCPClientWithHook(ctx, name, cfg, workDir, toolTimeout, nil)
}

func startMCPClientWithHook(ctx context.Context, name string, cfg mcpServerConfig, workDir string, toolTimeout time.Duration, onToolsChanged func()) (*MCPClient, error) {
	startupTimeout := time.Duration(DefaultMCPStartupTimeoutMS) * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		startupTimeout = time.Until(deadline)
	}
	client := &MCPClient{
		name:           name,
		config:         cfg,
		workDir:        workDir,
		toolTimeout:    toolTimeout,
		startupTimeout: startupTimeout,
		redactor:       newMCPRedactor(cfg),
		onToolsChanged: onToolsChanged,
	}
	session, err := connectMCPSessionWithHook(ctx, name, cfg, workDir, toolTimeout, "", client.notifyToolsChanged)
	if err != nil {
		return nil, err
	}
	client.current = session
	client.resolvedTransport = session.transportName
	return client, nil
}

func (c *MCPClient) notifyToolsChanged() {
	if c != nil && c.onToolsChanged != nil {
		c.onToolsChanged()
	}
}

func (c *MCPClient) activeTransport() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resolvedTransport
}

// mcpClientVersion 在握手里报出 Diana 的版本。以前写死成 0.5.0，服务端日志和兼容判断
// 看到的一直是一个早已不存在的版本。发布时 VERSION 必须与标签一致，所以源码基线可信。
func mcpClientVersion() string {
	if source := strings.TrimPrefix(version.Source(), "v"); source != "" {
		return source
	}
	return "0.0.0"
}

// connectMCPSession 建一个会话。连不上时的报错会进能力目录和工具结果：URL 连同查询
// 参数、服务的 stderr 都可能带着令牌，统一过一遍掩码再往外交。
func connectMCPSession(ctx context.Context, name string, cfg mcpServerConfig, workDir string, toolTimeout time.Duration) (*mcpSession, error) {
	return connectMCPSessionWithHook(ctx, name, cfg, workDir, toolTimeout, "", nil)
}

func connectMCPSessionWithHook(ctx context.Context, name string, cfg mcpServerConfig, workDir string, toolTimeout time.Duration, preferredTransport string, onToolsChanged func()) (*mcpSession, error) {
	session, err := openMCPSession(ctx, name, cfg, workDir, toolTimeout, preferredTransport, onToolsChanged)
	if err != nil {
		return nil, newMCPRedactor(cfg).error(err)
	}
	return session, nil
}

func newMCPSDKClient(roots []*mcpsdk.Root, onToolsChanged func(), useSubscriptionRPC bool) *mcpsdk.Client {
	caps := &mcpsdk.ClientCapabilities{}
	if len(roots) > 0 {
		caps.RootsV2 = &mcpsdk.RootCapabilities{ListChanged: true}
	}
	opts := &mcpsdk.ClientOptions{
		Capabilities: caps,
	}
	if onToolsChanged != nil && useSubscriptionRPC {
		opts.ToolListChangedHandler = func(context.Context, *mcpsdk.ToolListChangedRequest) {
			onToolsChanged()
		}
	}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "diana-agent", Version: mcpClientVersion()}, opts)
	if len(roots) > 0 {
		client.AddRoots(roots...)
	}
	if onToolsChanged != nil && !useSubscriptionRPC {
		client.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
			return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
				if method == "notifications/tools/list_changed" {
					onToolsChanged()
				}
				return next(ctx, method, req)
			}
		})
	}
	return client
}

func openMCPSession(ctx context.Context, name string, cfg mcpServerConfig, workDir string, toolTimeout time.Duration, preferredTransport string, onToolsChanged func()) (*mcpSession, error) {
	rawCommand := cfg.Command
	args := cfg.Args
	if cfg.commandPolicy == nil {
		rawCommand, args = splitMCPCommandLine(rawCommand, args)
	}
	if command := resolveLocalMCPCommand(rawCommand); command != "" {
		if cfg.commandPolicy != nil {
			command = strings.TrimSpace(cfg.Command)
		}
		cmd := procgroup.Isolate(exec.Command(command, args...))
		if policy := cfg.commandPolicy; policy != nil {
			runner := pluginCommandRunner(*policy)
			var err error
			cmd, _, err = runner.commandFor(context.Background(), command, args)
			if err != nil {
				return nil, err
			}
		}
		cmd = procgroup.Isolate(cmd)
		resolvedDir := resolveMCPStdioWorkDir(cfg.CWD, workDir, cfg.commandPolicy == nil)
		if resolvedDir != "" {
			cmd.Dir = resolvedDir
		}
		cmd.Env = mergedCommandEnvironment(cfg.Env, cfg.inheritEnvironment())
		if cfg.literalSettings {
			cmd.Env = literalCommandEnvironment(cfg.Env)
		}
		stderr := &lockedBuffer{}
		cmd.Stderr = stderr
		process := &mcpStdioTransport{
			Command:           cmd,
			Stderr:            stderr,
			TerminateDuration: 2 * time.Second,
		}
		var roots []*mcpsdk.Root
		if rootURI := mcpFileRootURI(resolvedDir); rootURI != "" {
			roots = append(roots, &mcpsdk.Root{Name: "workspace", URI: rootURI})
		}
		client := newMCPSDKClient(roots, onToolsChanged, true)
		session, err := client.Connect(ctx, process, nil)
		if err != nil {
			process.abandon()
			return nil, withMCPStderr(fmt.Errorf("mcp server %q connect failed: %w", name, err), stderr)
		}
		return wrapConnectedMCPSession(session, stderr, process.Command, "stdio", nil), nil
	}

	endpoint := strings.TrimSpace(cfg.URL)
	if cfg.commandPolicy != nil {
		if err := netguard.ValidatePublicURL(ctx, endpoint); err != nil {
			return nil, fmt.Errorf("mcp server %q URL rejected: %w", name, err)
		}
	}
	origin, err := validateMCPURL(endpoint)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q URL rejected: %w", name, err)
	}
	headers := expandedMCPHeaders(cfg.Headers)
	if cfg.literalSettings {
		headers = cfg.Headers
	}
	candidates := remoteMCPTransportCandidates(cfg.Transport, preferredTransport, origin)
	var firstErr error
	for index, mode := range candidates {
		httpClient, sessionCtx, closeHTTP := newMCPHTTPClient(origin, headers, toolTimeout, cfg.commandPolicy != nil)
		var (
			transport mcpsdk.Transport
			hook      func()
		)
		switch mode {
		case "sse":
			// SSEClientTransport.Connect 会把传入的 ctx 直接绑定到持久 GET 流上；
			// 这里在握手完成后脱钩启动超时 ctx，改由会话生命周期 sessionCtx 托管。
			transport = &mcpDetachedSSETransport{
				inner: &mcpsdk.SSEClientTransport{
					Endpoint:   endpoint,
					HTTPClient: httpClient,
				},
				sessionCtx: sessionCtx,
			}
			hook = onToolsChanged
		default:
			transport = &mcpsdk.StreamableClientTransport{
				Endpoint:             endpoint,
				HTTPClient:           httpClient,
				MaxRetries:           -1,
				DisableStandaloneSSE: true,
			}
		}
		client := newMCPSDKClient(nil, hook, false)
		session, connErr := client.Connect(ctx, transport, nil)
		if connErr == nil {
			return wrapConnectedMCPSession(session, nil, nil, mode, closeHTTP), nil
		}
		closeHTTP()
		if firstErr == nil {
			firstErr = connErr
		}
		// 鉴权被拒或上下文已超时/取消时直接返回，不浪费第二次握手回退。
		if index+1 >= len(candidates) || ctx.Err() != nil || remoteMCPRejectedCredential(connErr) {
			break
		}
	}
	return nil, fmt.Errorf("mcp server %q connect failed: %w", name, firstErr)
}

type mcpDetachedSSETransport struct {
	inner      *mcpsdk.SSEClientTransport
	sessionCtx context.Context
}

func (t *mcpDetachedSSETransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	streamCtx, cancelStream := context.WithCancel(t.sessionCtx)
	stop := context.AfterFunc(ctx, cancelStream)
	conn, err := t.inner.Connect(streamCtx)
	if !stop() || err != nil {
		cancelStream()
		if conn != nil {
			_ = conn.Close()
		}
		if err != nil {
			return nil, err
		}
		return nil, ctx.Err()
	}
	return conn, nil
}

func wrapConnectedMCPSession(session *mcpsdk.ClientSession, stderr *lockedBuffer, process *exec.Cmd, transportName string, closeHTTP func()) *mcpSession {
	state := &mcpSession{
		session:       session,
		stderr:        stderr,
		done:          make(chan struct{}),
		transportName: transportName,
		process:       process,
		closeHTTP:     closeHTTP,
	}
	go func() {
		defer recoverGoroutinePanic("mcp_session_watcher")
		_ = session.Wait()
		close(state.done)
	}()
	return state
}

func validateMCPURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("only http and https URLs are allowed")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return nil, errors.New("URL host is required")
	}
	return parsed, nil
}

func newMCPHTTPClient(origin *url.URL, headers map[string]string, toolTimeout time.Duration, publicOnly bool) (*http.Client, context.Context, func()) {
	sessionCtx, sessionCancel := context.WithCancel(context.Background())
	headerTimeout := toolTimeout
	if headerTimeout < 30*time.Second {
		headerTimeout = 30 * time.Second
	}
	if publicOnly {
		// 第三方插件包内的远程 MCP 继续走公网校验，但不设整次连接硬超时以免掐断长连接流。
		client := netguard.NewPublicHTTPClient(0)
		base := client.Transport
		client.Transport = &mcpHeaderTransport{base: base, headers: headers, origin: origin, sessionCtx: sessionCtx}
		return client, sessionCtx, func() {
			sessionCancel()
			client.CloseIdleConnections()
		}
	}
	baseTransport := http.DefaultTransport.(*http.Transport).Clone()
	baseTransport.Proxy = netproxy.For
	baseTransport.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	baseTransport.ResponseHeaderTimeout = headerTimeout
	client := &http.Client{
		// 单次请求时限由各自的 ctx（startupTimeout / toolTimeout）控制；
		// Client.Timeout 留 0，避免 SSE 持久通知流被固定秒数强行切断。
		Timeout:   0,
		Transport: &mcpHeaderTransport{base: baseTransport, headers: headers, origin: origin, sessionCtx: sessionCtx},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	return client, sessionCtx, func() {
		sessionCancel()
		baseTransport.CloseIdleConnections()
	}
}

func remoteMCPTransportCandidates(configured, preferred string, origin *url.URL) []string {
	normalized, _ := normalizeMCPTransportChoice(configured)
	switch normalized {
	case "sse":
		return []string{"sse"}
	case "streamable_http":
		return []string{"streamable_http"}
	}
	if preferred == "sse" {
		return []string{"sse", "streamable_http"}
	}
	if preferred == "streamable_http" {
		return []string{"streamable_http", "sse"}
	}
	if origin != nil {
		trimmedPath := strings.ToLower(strings.TrimRight(origin.Path, "/"))
		if strings.HasSuffix(trimmedPath, "/sse") {
			return []string{"sse", "streamable_http"}
		}
	}
	return []string{"streamable_http", "sse"}
}

// activeSession 返回可用会话；上一个会话已经断开时先重连。
func (c *MCPClient) activeSession(ctx context.Context) (*mcpSession, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("mcp server %q client is closed", c.name)
	}
	if c.current != nil && c.current.alive() {
		session := c.current
		c.mu.Unlock()
		return session, nil
	}
	reconnected := c.current != nil
	if c.current != nil {
		closeMCPSessionAsync(c.current)
		c.current = nil
	}
	if c.reconnectErr != nil && time.Since(c.lastReconnect) < mcpReconnectBackoff {
		err := c.reconnectErr
		c.mu.Unlock()
		return nil, err
	}
	startupTimeout := c.startupTimeout
	if startupTimeout <= 0 {
		startupTimeout = time.Duration(DefaultMCPStartupTimeoutMS) * time.Millisecond
	}
	connectCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	c.lastReconnect = time.Now()
	preferred := c.resolvedTransport
	session, err := connectMCPSessionWithHook(connectCtx, c.name, c.config, c.workDir, c.toolTimeout, preferred, c.notifyToolsChanged)
	if err != nil {
		c.reconnectErr = fmt.Errorf("mcp server %q reconnect failed: %w", c.name, err)
		retErr := c.reconnectErr
		c.mu.Unlock()
		return nil, retErr
	}
	c.reconnectErr = nil
	c.current = session
	c.resolvedTransport = session.transportName
	c.mu.Unlock()
	if reconnected {
		c.notifyToolsChanged()
	}
	return session, nil
}

// dropSession 把断掉的会话作废，下一次调用重连。只作废仍是当前的那一个，
// 避免把别的调用刚重连好的会话关掉。
func (c *MCPClient) dropSession(state *mcpSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == state {
		closeMCPSessionAsync(state)
		c.current = nil
	}
}

// closeMCPSessionAsync 在后台关掉已经断开的会话。关闭 stdio 会话要等子进程退出，
// 最长 TerminateDuration，不能让下一次调用在锁里陪着等。
func closeMCPSessionAsync(state *mcpSession) {
	go func() {
		defer recoverGoroutinePanic("mcp_session_close")
		_ = state.close()
	}()
}

func (c *MCPClient) ListTools(ctx context.Context) ([]mcpToolInfo, error) {
	state, err := c.activeSession(ctx)
	if err != nil {
		return nil, err
	}
	var all []mcpToolInfo
	var cursor string
	for {
		params := &mcpsdk.ListToolsParams{Cursor: cursor}
		result, err := state.session.ListTools(ctx, params)
		if err != nil {
			return nil, c.redactor.error(withMCPStderr(err, state.stderr))
		}
		for _, tool := range result.Tools {
			if tool == nil || strings.TrimSpace(tool.Name) == "" {
				continue
			}
			schema, _ := json.Marshal(tool.InputSchema)
			var outSchema json.RawMessage
			if tool.OutputSchema != nil {
				outSchema, _ = json.Marshal(tool.OutputSchema)
			}
			title := strings.TrimSpace(tool.Title)
			var readOnly, destructive bool
			if tool.Annotations != nil {
				if title == "" {
					title = strings.TrimSpace(tool.Annotations.Title)
				}
				readOnly = tool.Annotations.ReadOnlyHint
				// 协议里没写就当 true，但多数服务根本不填；只认明写的，免得每个工具都挂上标记。
				destructive = !readOnly && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
			}
			all = append(all, mcpToolInfo{
				Name:         tool.Name,
				Title:        title,
				ReadOnly:     readOnly,
				Destructive:  destructive,
				Description:  tool.Description,
				InputSchema:  schema,
				OutputSchema: outSchema,
			})
		}
		if strings.TrimSpace(result.NextCursor) == "" {
			return all, nil
		}
		cursor = result.NextCursor
	}
}

func (c *MCPClient) CallTool(ctx context.Context, name string, arguments map[string]any) (string, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	timeout := c.toolTimeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultMCPToolTimeoutMS) * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	state, err := c.activeSession(callCtx)
	if err != nil {
		return "", err
	}
	mark := state.stderr.written()
	media := c.mediaCollector(time.Now())
	params := &mcpsdk.CallToolParams{Name: name, Arguments: arguments}
	if c.config.ExposeCallerIdentity {
		if identity, ok := CallerIdentityFromContext(ctx); ok {
			params.Meta = identity.mcpMeta()
		}
	}
	result, err := state.session.CallTool(callCtx, params)
	if err != nil {
		// 传输层断开（进程退出、连接被关）时作废会话，下一次调用重连。服务端返回的
		// JSON-RPC 错误不属于这一类，会话照常复用。
		if mcpTransportClosed(err) || !state.alive() {
			c.dropSession(state)
		}
		return "", c.redactor.error(withMCPStderrSince(fmt.Errorf("mcp server %q tools/call %q failed: %w", c.name, name, err), state.stderr, mark))
	}
	// 工具结果直接进模型上下文。服务把请求头或环境变量回显出来（调试输出、报错里
	// 带上配置）时，令牌原文会跟着进去，这里换成掩码。
	output, err := formatSDKMCPToolResult(result, media)
	output = c.redactor.text(output)
	if err == nil {
		observeWorkspaceImages(ctx, Config{WorkDir: c.workDir}, media.localDir, output, arguments, media.callStart)
	}
	return output, c.redactor.error(err)
}

// mediaCollector 给这次调用准备媒体暂存。只有本机起的 stdio 服务才认本机路径，
// 进程工作目录和 openMCPSession 里设的一致。
func (c *MCPClient) mediaCollector(callStart time.Time) *mcpMediaCollector {
	collector := &mcpMediaCollector{
		server:    c.name,
		protected: agentProtectedFiles(Config{WorkDir: c.workDir}),
		callStart: callStart,
	}
	rawCommand := c.config.Command
	if c.config.commandPolicy == nil {
		rawCommand, _ = splitMCPCommandLine(rawCommand, c.config.Args)
	}
	if resolveLocalMCPCommand(rawCommand) != "" {
		if resolvedDir := resolveMCPStdioWorkDir(c.config.CWD, c.workDir, c.config.commandPolicy == nil); resolvedDir != "" {
			collector.localDir = resolvedDir
		} else if wd, err := os.Getwd(); err == nil {
			collector.localDir = wd
		}
	}
	return collector
}

func mcpTransportClosed(err error) bool {
	return errors.Is(err, mcpsdk.ErrConnectionClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *MCPClient) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.current == nil {
		return nil
	}
	err := c.current.close()
	c.current = nil
	return err
}

// describeMCPBinaryContent 是暂存不了时的兜底说明：二进制内容一律不内联，工具输出进的
// 是模型上下文，base64 只会占满字数预算。能暂存的走 mcpMediaCollector.binary，带 media_id。
func describeMCPBinaryContent(kind, mimeType string, size int) string {
	mimeType = strings.TrimSpace(mimeType)
	if mimeType == "" {
		mimeType = "未知类型"
	}
	return fmt.Sprintf("[MCP 返回了%s（%s，%d 字节），二进制内容未放入文本结果]", kind, mimeType, size)
}

// media 为 nil 时只描述、不暂存。
func formatSDKMCPToolResult(result *mcpsdk.CallToolResult, media *mcpMediaCollector) (string, error) {
	if result == nil {
		return "", errors.New("empty MCP tool result")
	}
	var parts []string
	for _, content := range result.Content {
		parts = append(parts, formatMCPContentPart(content, media)...)
	}
	if result.StructuredContent != nil {
		if body, err := json.Marshal(result.StructuredContent); err == nil {
			structured := strings.TrimSpace(string(body))
			if structured != "" && structured != "null" {
				if len(parts) == 0 {
					parts = append(parts, structured)
				} else if existing := strings.TrimSpace(strings.Join(parts, "\n")); existing != structured {
					parts = append(parts, "[结构化结果]\n"+structured)
				}
			}
		}
	}
	output := strings.TrimSpace(strings.Join(parts, "\n"))
	if result.NeedsInput() {
		return output, errors.New("MCP tool requires interactive input, which Diana cannot satisfy in the current chat turn")
	}
	if result.IsError {
		if output == "" {
			output = "MCP tool returned an error"
		}
		return output, errors.New(output)
	}
	return output, nil
}

type lockedBuffer struct {
	mu    sync.Mutex
	data  []byte
	total int64
}

const maxMCPStderrBytes = 64 << 10

// maxReportedMCPStderrBytes 是一次报错里附带的 stderr 上限。报错会进模型上下文，
// 带上整个进程生命周期累积的 64KB 只是在浪费预算。
const maxReportedMCPStderrBytes = 4 << 10

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(p)
	b.total += int64(written)
	if len(p) >= maxMCPStderrBytes {
		b.data = append(b.data[:0], p[len(p)-maxMCPStderrBytes:]...)
		return written, nil
	}
	if overflow := len(b.data) + len(p) - maxMCPStderrBytes; overflow > 0 {
		copy(b.data, b.data[overflow:])
		b.data = b.data[:len(b.data)-overflow]
	}
	b.data = append(b.data, p...)
	return written, nil
}

func (b *lockedBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

// written 返回累计写入的字节数，用作「这次调用之后新增了哪些」的起点。
func (b *lockedBuffer) written() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

// since 返回从 mark 之后写入、仍留在缓冲区里的内容。
func (b *lockedBuffer) since(mark int64) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	start := b.total - int64(len(b.data))
	if mark <= start {
		return string(b.data)
	}
	if mark >= b.total {
		return ""
	}
	return string(b.data[mark-start:])
}

func withMCPStderr(err error, stderr *lockedBuffer) error {
	return appendMCPStderr(err, stderr.String())
}

func withMCPStderrSince(err error, stderr *lockedBuffer, mark int64) error {
	return appendMCPStderr(err, stderr.since(mark))
}

func appendMCPStderr(err error, detail string) error {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return err
	}
	if len(detail) > maxReportedMCPStderrBytes {
		detail = "…" + strings.ToValidUTF8(detail[len(detail)-maxReportedMCPStderrBytes:], "")
	}
	return fmt.Errorf("%w: %s", err, detail)
}

type mcpHeaderTransport struct {
	base       http.RoundTripper
	headers    map[string]string
	origin     *url.URL
	sessionCtx context.Context
}

type mcpCancelOnCloseBody struct {
	io.ReadCloser
	once   sync.Once
	stop   func() bool
	cancel context.CancelFunc
}

func (b *mcpCancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		if b.stop != nil {
			b.stop()
		}
		if b.cancel != nil {
			b.cancel()
		}
	})
	return err
}

func (t *mcpHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	reqCtx := req.Context()
	var (
		cancel context.CancelFunc
		stop   func() bool
	)
	if t.sessionCtx != nil {
		reqCtx, cancel = context.WithCancel(reqCtx)
		stop = context.AfterFunc(t.sessionCtx, cancel)
	}
	cloned := req.Clone(reqCtx)
	cloned.Header = req.Header.Clone()
	if sameHTTPOrigin(t.origin, cloned.URL) {
		for key, value := range t.headers {
			cloned.Header.Set(key, value)
		}
	} else {
		if cloned.URL != nil && cloned.URL.User != nil {
			u := *cloned.URL
			u.User = nil
			cloned.URL = &u
		}
		cloned.Header.Del("Authorization")
	}
	resp, err := t.base.RoundTrip(cloned)
	if err != nil {
		if stop != nil {
			stop()
		}
		if cancel != nil {
			cancel()
		}
		return nil, err
	}
	if cancel != nil && resp != nil && resp.Body != nil {
		resp.Body = &mcpCancelOnCloseBody{
			ReadCloser: resp.Body,
			stop:       stop,
			cancel:     cancel,
		}
	}
	return resp, nil
}

func sameHTTPOrigin(left, right *url.URL) bool {
	if left == nil || right == nil {
		return false
	}
	return strings.EqualFold(left.Scheme, right.Scheme) &&
		strings.EqualFold(left.Hostname(), right.Hostname()) &&
		effectiveHTTPPort(left) == effectiveHTTPPort(right)
}

func effectiveHTTPPort(value *url.URL) string {
	if value == nil {
		return ""
	}
	if port := value.Port(); port != "" {
		return port
	}
	if strings.EqualFold(value.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(value.Scheme, "http") {
		return "80"
	}
	return ""
}

func expandedMCPHeaders(headers map[string]string) map[string]string {
	expanded := make(map[string]string, len(headers))
	for key, value := range headers {
		key = strings.TrimSpace(key)
		if key != "" {
			expanded[key] = os.ExpandEnv(value)
		}
	}
	return expanded
}

func mergedCommandEnvironment(overrides map[string]string, inheritAll bool) []string {
	values := map[string]string{}
	for _, item := range os.Environ() {
		key, value, found := strings.Cut(item, "=")
		if !found {
			continue
		}
		if inheritAll || safeMCPEnvironmentEntry(key, value) {
			values[key] = value
		}
	}
	if proxyURL := strings.TrimSpace(netproxy.URL()); proxyURL != "" && !envValueHasCredentials(proxyURL) {
		for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
			if _, exists := values[key]; !exists {
				values[key] = proxyURL
			}
		}
	}
	var explicitPath bool
	for key, value := range overrides {
		if key = strings.TrimSpace(key); key != "" {
			if strings.EqualFold(key, "PATH") {
				explicitPath = true
			}
			values[key] = os.ExpandEnv(value)
		}
	}
	if !explicitPath {
		if augmented := augmentedMCPPath(values["PATH"]); augmented != "" {
			values["PATH"] = augmented
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out
}

func safeMCPEnvironmentEntry(key, value string) bool {
	if secretmask.SensitiveName(key) || envValueHasCredentials(value) {
		return false
	}
	return safeMCPEnvironmentKey(key)
}

func envValueHasCredentials(raw string) bool {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		return false
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.User != nil
}

func safeMCPEnvironmentKey(key string) bool {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TEMP", "TMP", "TZ",
		"SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"LANG", "LANGUAGE", "LC_ALL", "TERM",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE",
		"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
		"NPM_CONFIG_CACHE", "NPM_CONFIG_REGISTRY", "PNPM_HOME", "BUN_INSTALL", "DENO_DIR", "NVM_DIR", "VOLTA_HOME",
		"UV_CACHE_DIR", "UV_PYTHON", "UV_PYTHON_INSTALL_DIR", "UV_TOOL_DIR", "UV_TOOL_BIN_DIR", "UV_DEFAULT_INDEX", "UV_INDEX_URL",
		"PIP_INDEX_URL", "PIP_EXTRA_INDEX_URL", "PIP_TRUSTED_HOST", "PYTHONUTF8", "PYTHONIOENCODING",
		"GOPATH", "GOMODCACHE", "GOPROXY", "CARGO_HOME", "RUSTUP_HOME",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
		return true
	default:
		return false
	}
}

func sortedMCPServerNames(servers map[string]mcpServerConfig) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func closeMCPClosers(closers []closeableTool) {
	for _, closer := range closers {
		_ = closer.Close()
	}
}

// mcpToolNamePrefix 是 MCP 工具在模型侧的固定前缀，权限提示据此识别这类名字。
const mcpToolNamePrefix = "mcp__"

func mcpModelToolName(server, tool string) string {
	name := mcpToolNamePrefix + sanitizeToolName(server) + "__" + sanitizeToolName(tool)
	if len(name) <= 64 {
		return name
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))[:12]
	return name[:51] + "_" + hash
}

func uniqueMCPModelToolName(server, tool string, used map[string]bool) string {
	base := mcpModelToolName(server, tool)
	if !used[base] {
		used[base] = true
		return base
	}
	for index := 2; ; index++ {
		suffix := fmt.Sprintf("_%d", index)
		candidate := base
		if len(candidate)+len(suffix) > 64 {
			candidate = candidate[:64-len(suffix)]
		}
		candidate += suffix
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}

func sanitizeToolName(name string) string {
	name = strings.TrimSpace(name)
	var builder strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			builder.WriteRune(r)
		} else {
			builder.WriteByte('_')
		}
	}
	if builder.Len() == 0 {
		return "_"
	}
	return builder.String()
}

func firstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}
