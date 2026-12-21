// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// 本地进程形态的 MCP 少一个二进制时，整条链路在保存和启用这两步都是绿的：预设
// 表单只验凭据（问的是 Gitea 的 API，根本不碰 gitea-mcp），启用只是写一条覆盖。
// 真正的 exec: "gitea-mcp": executable file not found in $PATH 要等到某次对话里
// 调用工具才冒出来，而且只写进后台日志——用户看到的是一条装好了、也开着、就是
// 不干活的服务。
//
// 保存这一步手上已经有命令名了，在这里查掉最便宜，也最容易说清怎么修。

// resolveLocalMCPCommand 把裸命令名解析成真正要拉起的可执行文件。PATH 里有就用
// PATH 的；没有再看主程序旁边有没有同名二进制——主人常把 gitea-mcp 直接丢在主程序
// 旁边（旧版本也是随包放在那里），那个目录不在 PATH 里。
//
// 解析放在拉起这一步，而不是只在保存预设时做一次：配置里存的命令名是保存那天写下的，
// 那时没带这份二进制的版本会存成裸名字，升级到带它的版本以后还是拉不起来，而用户
// 从界面上看这条 MCP 什么都没变，只是一直报「PATH 里找不到命令」。
func resolveLocalMCPCommand(command string) string {
	executable, err := os.Executable()
	if err != nil {
		return strings.TrimSpace(command)
	}
	// 一键安装会在 PATH 里放软链，顺着链接找才能落到真正的安装目录。
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return resolveLocalMCPCommandIn(command, filepath.Dir(executable))
}

// resolveLocalMCPCommandIn 是上面那套规则的可测形态：bundledDir 就是主程序所在目录。
// 除了当前进程继承到的 PATH 和主程序所在目录，还会补查常见包管理器与语言工具链目录
// （Homebrew、~/.local/bin、uv、cargo、bun、nvm 等），避免守护进程环境 PATH 过窄导致
// npx / uvx / node / python3 找不到。
func resolveLocalMCPCommandIn(command, bundledDir string) string {
	command = expandMCPHomePath(strings.TrimSpace(command))
	if command == "" || strings.ContainsRune(command, filepath.Separator) || (runtime.GOOS == "windows" && strings.ContainsRune(command, '/')) || filepath.IsAbs(command) {
		return command
	}
	// PATH 优先：用户自己装过一份的话，那份才是他期望被拉起来的。
	if _, err := exec.LookPath(command); err == nil {
		return command
	}
	if path, ok := bundledCommandPath(bundledDir, command); ok {
		return path
	}
	if path, ok := lookExecutableInDirs(command, extraMCPPathDirs()); ok {
		return path
	}
	return command
}

func expandMCPHomePath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return raw
	}
	if strings.HasPrefix(raw, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(raw, `~\`)) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

// splitMCPCommandLine 在 args 为空时兼容用户把整条启动命令（如 "npx -y @foo/bar"）
// 直接填进 command 的写法；带空格的真实文件路径（包括尚未安装的目标路径）不拆。
func splitMCPCommandLine(command string, args []string) (string, []string) {
	command = strings.TrimSpace(command)
	if command == "" || len(args) > 0 || !strings.ContainsAny(command, " \t") {
		return command, args
	}
	expanded := expandMCPHomePath(command)
	if info, err := os.Stat(expanded); err == nil && !info.IsDir() {
		return command, args
	}
	tokens, ok := parseMCPCommandTokens(command)
	if !ok || len(tokens) <= 1 {
		return command, args
	}
	head := expandMCPHomePath(tokens[0])
	if strings.ContainsAny(head, `/\`) {
		info, err := os.Stat(head)
		if err != nil || info.IsDir() {
			return command, args
		}
	}
	return tokens[0], tokens[1:]
}

func parseMCPCommandTokens(raw string) ([]string, bool) {
	var (
		tokens  []string
		current strings.Builder
		inToken bool
		quote   rune
	)
	runes := []rune(raw)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote != 0 {
			if r == '\\' && quote == '"' && i+1 < len(runes) && (runes[i+1] == '"' || runes[i+1] == '\\') {
				i++
				current.WriteRune(runes[i])
				continue
			}
			if r == quote {
				quote = 0
				continue
			}
			current.WriteRune(r)
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inToken = true
		case ' ', '\t', '\r', '\n':
			if inToken {
				tokens = append(tokens, current.String())
				current.Reset()
				inToken = false
			}
		case '\\':
			if runtime.GOOS != "windows" && i+1 < len(runes) {
				i++
				current.WriteRune(runes[i])
				inToken = true
				continue
			}
			current.WriteRune(r)
			inToken = true
		default:
			current.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		tokens = append(tokens, current.String())
	}
	return tokens, true
}

func extraMCPPathDirs() []string {
	var candidates []string
	home, _ := os.UserHomeDir()
	if home != "" {
		if nvmDir := strings.TrimSpace(os.Getenv("NVM_DIR")); nvmDir != "" {
			candidates = append(candidates, nvmNodeBinDirs(nvmDir)...)
		}
		candidates = append(candidates, nvmNodeBinDirs(filepath.Join(home, ".nvm"))...)
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".local", "share", "pnpm"),
			filepath.Join(home, "Library", "pnpm"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".asdf", "shims"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".deno", "bin"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, "go", "bin"),
		)
	}
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			candidates = append(candidates, filepath.Join(appData, "npm"))
		}
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			candidates = append(candidates, filepath.Join(localAppData, "pnpm"), filepath.Join(localAppData, "Programs", "Python", "Launcher"))
		}
	} else {
		candidates = append(candidates,
			"/opt/homebrew/bin",
			"/opt/homebrew/sbin",
			"/usr/local/bin",
			"/usr/local/sbin",
			"/home/linuxbrew/.linuxbrew/bin",
			"/snap/bin",
		)
	}
	seen := make(map[string]bool, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, dir := range candidates {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." || seen[dir] {
			continue
		}
		seen[dir] = true
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	return out
}

func nvmNodeBinDirs(nvmRoot string) []string {
	pattern := filepath.Join(nvmRoot, "versions", "node", "*", "bin")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return nil
	}
	// 按目录名倒序取较新的版本在前。
	for left, right := 0, len(matches)-1; left < right; left, right = left+1, right-1 {
		matches[left], matches[right] = matches[right], matches[left]
	}
	return matches
}

func augmentedMCPPath(currentPath string) string {
	extra := extraMCPPathDirs()
	if len(extra) == 0 {
		return currentPath
	}
	existing := filepath.SplitList(currentPath)
	seen := make(map[string]bool, len(existing)+len(extra))
	out := make([]string, 0, len(existing)+len(extra))
	for _, dir := range existing {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		cleaned := filepath.Clean(trimmed)
		if !seen[cleaned] {
			seen[cleaned] = true
			out = append(out, trimmed)
		}
	}
	for _, dir := range extra {
		if !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
}

func lookExecutableInDirs(command string, dirs []string) (string, bool) {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		rawExts := os.Getenv("PATHEXT")
		if rawExts == "" {
			rawExts = ".COM;.EXE;.BAT;.CMD"
		}
		if filepath.Ext(command) == "" {
			exts = exts[:0]
			for _, ext := range strings.Split(strings.ToLower(rawExts), ";") {
				if ext = strings.TrimSpace(ext); ext != "" {
					exts = append(exts, ext)
				}
			}
		}
	}
	for _, dir := range dirs {
		for _, ext := range exts {
			candidate := filepath.Join(dir, command+ext)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
				continue
			}
			return candidate, true
		}
	}
	return "", false
}

// checkLocalMCPCommand 确认本地进程形态的 MCP 当真有一个可执行文件可以拉起。
// 远程接法（只有 url）返回 nil：它没有本地命令可查。
func checkLocalMCPCommand(server mcpServerConfig) error {
	rawCommand := server.Command
	if server.commandPolicy == nil {
		rawCommand, _ = splitMCPCommandLine(rawCommand, server.Args)
	}
	command := resolveLocalMCPCommand(rawCommand)
	if command == "" {
		return nil
	}
	if strings.ContainsRune(command, filepath.Separator) || (runtime.GOOS == "windows" && strings.ContainsRune(command, '/')) || filepath.IsAbs(command) {
		info, err := os.Stat(command)
		if err != nil {
			return fmt.Errorf("找不到可执行文件 %s", command)
		}
		if info.IsDir() {
			return fmt.Errorf("%s 是一个目录，不是可执行文件", command)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("%s 没有可执行权限", command)
		}
		return nil
	}
	if _, err := exec.LookPath(command); err != nil {
		return fmt.Errorf("PATH 里找不到命令 %s", command)
	}
	return nil
}

// localMCPCommandError 把「命令不在」翻译成用户能照着做的一段话。三条出路都给全：
// 换一个带着这个依赖的镜像／安装包、填自己装好的路径、改接一个已经跑起来的远程实例。
func localMCPCommandError(server mcpServerConfig, err error) error {
	hint := "请确认运行 Diana 的镜像或安装包里带着这个依赖，或在表单的可执行文件里填已经装好的绝对路径"
	if presetHasRemoteTransport(server.Preset) {
		hint += "，也可以改用远程地址那一项，接一个已经跑起来的服务"
	}
	return fmt.Errorf("这条 MCP 要拉起本地进程，但%s。%s。", err, hint)
}

// presetHasRemoteTransport 判断这个预设有没有「连远程」那一项，决定要不要把它
// 写进修复建议里——没有的预设提这一句只会让人去找一个不存在的选项。
func presetHasRemoteTransport(presetID string) bool {
	preset, ok := presetByID(strings.TrimSpace(presetID))
	if !ok {
		return false
	}
	for _, transport := range preset.Transports {
		if transport.ID != "stdio" {
			return true
		}
	}
	return false
}

type mcpProbeDetails struct {
	Tools             []string
	Transport         string
	Resources         int
	ResourceTemplates int
	Prompts           int
	ServerInfo        string
}

// probeMCPServer 真正把这条 MCP 拉起来一次，确认能连上、能发现工具，然后关掉。
// 这是「保存时强制跑一次连接测试」的那一次：凭据对不代表进程起得来。
func probeMCPServer(ctx context.Context, name string, server mcpServerConfig, cfg Config) ([]string, error) {
	details, err := probeMCPServerDetails(ctx, name, server, cfg)
	if err != nil {
		return nil, err
	}
	return details.Tools, nil
}

func probeMCPServerDetails(ctx context.Context, name string, server mcpServerConfig, cfg Config) (mcpProbeDetails, error) {
	instance, err := startMCPServerRuntime(ctx, name, server, cfg, map[string]bool{})
	if err != nil {
		if cmdErr := checkLocalMCPCommand(server); cmdErr != nil {
			return mcpProbeDetails{}, localMCPCommandError(server, cmdErr)
		}
		return mcpProbeDetails{}, err
	}
	defer instance.Close()
	names := make([]string, 0, len(instance.tools))
	for _, tool := range instance.tools {
		names = append(names, tool.Name())
	}
	details := mcpProbeDetails{
		Tools:     names,
		Transport: server.transport(),
	}
	if instance.client != nil {
		if active := instance.client.activeTransport(); active != "" {
			details.Transport = active
		}
		caps, _, info, _ := instance.client.serverCapabilities(ctx)
		if info != nil && strings.TrimSpace(info.Name) != "" {
			label := strings.TrimSpace(info.Name)
			if ver := strings.TrimSpace(info.Version); ver != "" {
				label += " " + ver
			}
			details.ServerInfo = instance.client.redactor.text(label)
		}
		if caps != nil && caps.Resources != nil {
			resources, templates, _ := instance.client.ListResources(ctx)
			details.Resources = len(resources)
			details.ResourceTemplates = len(templates)
		}
		if caps != nil && caps.Prompts != nil {
			prompts, _ := instance.client.ListPrompts(ctx)
			details.Prompts = len(prompts)
		}
	}
	return details, nil
}
