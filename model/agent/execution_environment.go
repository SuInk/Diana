package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// withExecutionSearchPath 在继承的 PATH 后补上 Homebrew 和用户级安装目录：
// 服务进程（launchd、systemd）的 PATH 往往很短，node 装了也找不到。
func withExecutionSearchPath(env []string) []string {
	path := executionSearchPath()
	out := append([]string(nil), env...)
	for i, value := range out {
		if strings.HasPrefix(value, "PATH=") {
			out[i] = "PATH=" + path
			return out
		}
	}
	return append(out, "PATH="+path)
}

func executionSearchPath() string {
	return augmentedMCPPath(os.Getenv("PATH"))
}

func (t *RunCommandTool) resolveCommand(name string) (string, error) {
	if strings.ContainsAny(name, `/\\`) {
		return "", errors.New("command must be a binary name, not a path")
	}
	if t.env != nil {
		return exec.LookPath(name)
	}
	// Check ordinary PATH first, including exec.ErrDot protection.
	if path, err := exec.LookPath(name); err == nil {
		return filepath.Abs(path)
	} else if errors.Is(err, exec.ErrDot) {
		return "", err
	}
	for _, dir := range filepath.SplitList(executionSearchPath()) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if runtime.GOOS == "windows" && filepath.Ext(candidate) == "" {
			for _, ext := range []string{".exe", ".cmd", ".bat"} {
				if info, err := os.Stat(candidate + ext); err == nil && !info.IsDir() && info.Mode().IsRegular() {
					return candidate + ext, nil
				}
			}
		}
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0) {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func executionEnvironment(ctx context.Context, registry *ToolRegistry) map[string]any {
	result := map[string]any{}
	for _, name := range []string{"bash", "write", "extract_archive"} {
		_, ok := registry.Get(name)
		result[name] = ok
	}
	tool, ok := registry.Get("bash")
	runner, concrete := tool.(*RunCommandTool)
	if ok && !concrete {
		// 工作区容器里的 bash：程序由 deploy/box/Dockerfile 装好，跟宿主机无关。
		programs := make([]map[string]any, 0, 4)
		for _, name := range []string{"node", "npm", "tar", "unzip"} {
			programs = append(programs, map[string]any{"name": name, "authorized": true, "installed": true})
		}
		result["programs"] = programs
		result["sandbox"] = map[string]any{"effective": "container", "kind": "work box", "network": BoxConfigFromEnv().Network, "network_scope": "public internet only"}
		result["work_dir"] = BoxWorkDir + "/<本会话范围>（bash 结果里的 cwd）"
		return result
	}
	programs := make([]map[string]any, 0, 4)
	for _, name := range []string{"node", "npm", "tar", "unzip"} {
		entry := map[string]any{"name": name, "authorized": false, "installed": false}
		probe := runner
		if !ok || !concrete {
			probe = &RunCommandTool{}
		}
		path, err := probe.resolveCommand(name)
		entry["installed"] = err == nil
		if ok && concrete {
			entry["authorized"] = true
			if err == nil {
				entry["path"] = path
			}
		}
		programs = append(programs, entry)
	}
	result["programs"] = programs
	if !ok || !concrete {
		result["sandbox"] = map[string]any{"effective": "blocked", "network": false, "reason": "bash is not authorized"}
		return result
	}
	mode := normalizeCommandSandboxMode(runner.sandboxMode)
	sandbox := map[string]any{"mode": mode, "effective": "unsandboxed", "network": true}
	// commandFor constructs the actual wrapper but does not start a process.
	_, kind, err := runner.commandFor(ctx, "", nil)
	if err != nil {
		sandbox["effective"] = "blocked"
		sandbox["network"] = false
		sandbox["reason"] = err.Error()
	} else if kind != "" {
		sandbox["effective"] = "sandboxed"
		sandbox["network"] = runner.sandboxNetwork
		sandbox["kind"] = kind
	} else if mode == CommandSandboxOff {
		sandbox["reason"] = "sandbox is configured off"
	} else {
		sandbox["reason"] = "configured sandbox is unavailable"
	}
	result["sandbox"] = sandbox
	result["work_dir"] = runner.root
	return result
}
