// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// SkillRunScriptToolName 是执行 Skill 目录内脚本的工具名称。
	SkillRunScriptToolName = "run_skill_script"

	skillBoxDirName      = ".skills"
	skillBoxSyncHashName = ".diana-sync-sha256"
	maxSkillBoxSyncBytes = 64 << 20
	maxSkillShebangRead  = 2048
)

var allowedSkillInterpreters = map[string]bool{
	"python3":    true,
	"python":     true,
	"uv":         true,
	"node":       true,
	"tsx":        true,
	"bun":        true,
	"deno":       true,
	"bash":       true,
	"sh":         true,
	"zsh":        true,
	"pwsh":       true,
	"powershell": true,
	"ruby":       true,
	"perl":       true,
	"php":        true,
	"Rscript":    true,
}

type SkillsRunScriptTool struct {
	provider func() []SkillMetadata
	locked   func(name string) (audience string, locked bool)
	cfg      Config
}

func (t *SkillsRunScriptTool) Name() string {
	return SkillRunScriptToolName
}

func (t *SkillsRunScriptTool) Description() string {
	return "执行已启用 Skill 目录内的脚本文件（如 scripts/*.py、*.js、*.ts、*.sh）。" +
		"参数经 args 数组直接传递，不拼 shell 命令；默认以当前会话工作区为工作目录，读写下载附件或生成文件后可直接配合 read / send 使用。"
}

func (t *SkillsRunScriptTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"name", "script"}, map[string]any{
		"name":        toolStringParam("skill 名称"),
		"script":      toolStringParam("skill 目录内的脚本相对路径，例如 scripts/run.py"),
		"args":        toolStringArrayParam("传给脚本的参数数组，可选"),
		"interpreter": toolStringParam("可选运行时（python3、uv、node、tsx、bun、deno、bash、sh、pwsh 等）；不填按 shebang 或扩展名自动识别"),
		"stdin":       toolStringParam("传给脚本的标准输入文本，可选"),
		"cwd":         toolStringParam("工作目录：workspace（默认，当前会话工作区）或 skill（该 skill 目录）"),
		"timeout_ms":  toolIntParam("超时毫秒数，可选"),
	})
}

func (t *SkillsRunScriptTool) skills() []SkillMetadata {
	if t == nil || t.provider == nil {
		return nil
	}
	return t.provider()
}

func (t *SkillsRunScriptTool) withProvider(provider func() []SkillMetadata, locked func(string) (string, bool)) *SkillsRunScriptTool {
	var cfg Config
	if t != nil {
		cfg = t.cfg
		if locked == nil {
			locked = t.locked
		}
	}
	return &SkillsRunScriptTool{
		provider: provider,
		locked:   locked,
		cfg:      cfg,
	}
}

func (t *SkillsRunScriptTool) Run(ctx context.Context, input map[string]any) (string, error) {
	name := stringFromInput(input, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	var selected *SkillMetadata
	for _, item := range t.skills() {
		if item.Name == name {
			copyItem := item
			selected = &copyItem
			break
		}
	}
	if selected == nil {
		if t.locked != nil {
			if audience, locked := t.locked(name); locked {
				if audience == "" {
					audience = "没有对当前发言者开放"
				}
				return "", fmt.Errorf("skill %q %s，当前发言者不能用；不要重试，也不要凭目录里的一句简介去执行它", name, audience)
			}
		}
		return "", fmt.Errorf("skill %q not found", name)
	}
	if selected.Content != "" && !filepath.IsAbs(selected.Path) {
		return "", fmt.Errorf("skill %q 是内置说明，不包含可执行脚本", selected.Name)
	}

	rawScript := strings.TrimSpace(stringFromInput(input, "script"))
	if rawScript == "" {
		return "", errors.New("script is required")
	}
	cleanRel := path.Clean(strings.TrimPrefix(filepath.ToSlash(rawScript), "./"))
	if cleanRel == "." || cleanRel == "" || strings.HasPrefix(cleanRel, "../") || cleanRel == ".." {
		return "", fmt.Errorf("invalid skill script path %q", rawScript)
	}
	baseName := path.Base(cleanRel)
	if cleanRel == skillFileName || cleanRel == skillInstallMetadataName || strings.HasPrefix(baseName, ".diana-") {
		return "", fmt.Errorf("%q 不是可执行的 skill 脚本文件", rawScript)
	}

	skillRoot := filepath.Dir(selected.Path)
	entry, err := safePath(skillRoot, cleanRel)
	if err != nil {
		return "", err
	}
	info, statErr := os.Stat(entry)
	if statErr != nil || !info.Mode().IsRegular() {
		note := skillFilesNote(skillRoot)
		if note != "" {
			return "", fmt.Errorf("skill %s 里没有脚本 %s。%s", selected.Name, rawScript, note)
		}
		return "", fmt.Errorf("skill %s 里没有脚本 %s", selected.Name, rawScript)
	}

	cwdMode := strings.ToLower(strings.TrimSpace(stringFromInput(input, "cwd")))
	if cwdMode == "" {
		cwdMode = "workspace"
	}
	if cwdMode != "workspace" && cwdMode != "skill" {
		return "", fmt.Errorf("cwd must be \"workspace\" or \"skill\", got %q", cwdMode)
	}

	explicitInterp := strings.TrimSpace(stringFromInput(input, "interpreter"))
	if explicitInterp != "" && !allowedSkillInterpreters[explicitInterp] {
		return "", fmt.Errorf("unsupported interpreter %q", explicitInterp)
	}

	userArgs := stringSliceFromInput(input, "args")
	stdinText := rawStringFromInput(input, "stdin")

	if boxStore, ok := t.cfg.Files.(*boxFileStore); ok && boxStore != nil && boxStore.box != nil {
		return t.runInWorkBox(ctx, boxStore, *selected, skillRoot, entry, cleanRel, info, explicitInterp, userArgs, stdinText, cwdMode, input)
	}
	return t.runOnHost(ctx, *selected, skillRoot, entry, info, explicitInterp, userArgs, stdinText, cwdMode, input)
}

func (t *SkillsRunScriptTool) runOnHost(
	ctx context.Context,
	skill SkillMetadata,
	skillRoot, entry string,
	info fs.FileInfo,
	explicitInterp string,
	userArgs []string,
	stdinText string,
	cwdMode string,
	input map[string]any,
) (string, error) {
	cfg := t.cfg.WithDefaults()
	workRoot, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(workRoot, 0o700); err != nil {
		return "", err
	}

	command, prefixArgs, err := resolveSkillScriptLauncher(entry, entry, info, explicitInterp, false)
	if err != nil {
		return "", err
	}
	cmdArgs := append(append([]string(nil), prefixArgs...), userArgs...)

	runner := &RunCommandTool{
		root:           workRoot,
		mcpConfigPath:  resolveMCPConfigPath(cfg),
		timeout:        time.Duration(cfg.CommandTimeoutMS) * time.Millisecond,
		protected:      agentProtectedFiles(cfg),
		sandboxMode:    cfg.CommandSandbox,
		sandbox:        detectCommandSandbox(),
		sandboxNetwork: cfg.CommandSandboxAllowNetwork,
		extraEnv: map[string]string{
			"DIANA_SKILL_NAME": skill.Name,
			"DIANA_SKILL_DIR":  skillRoot,
			"DIANA_WORKSPACE":  workRoot,
			"PYTHONUNBUFFERED": "1",
		},
	}

	runCWD := workRoot
	if cwdMode == "skill" {
		runCWD = skillRoot
	}
	runInput := map[string]any{}
	if timeoutMS := intFromInput(input, "timeout_ms", 0); timeoutMS > 0 {
		runInput["timeout_ms"] = timeoutMS
	}
	if stdinText != "" {
		runInput["stdin"] = stdinText
	}

	started := time.Now()
	out, runErr := runner.run(ctx, runInput, command, cmdArgs, runCWD)
	if runErr == nil {
		var parsed struct {
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(out), &parsed) == nil {
			observeWorkspaceImages(ctx, cfg, workRoot, parsed.Output, input, started)
		}
	}
	return out, runErr
}

func (t *SkillsRunScriptTool) runInWorkBox(
	ctx context.Context,
	boxStore *boxFileStore,
	skill SkillMetadata,
	skillRoot, hostEntry, cleanRel string,
	info fs.FileInfo,
	explicitInterp string,
	userArgs []string,
	stdinText string,
	cwdMode string,
	input map[string]any,
) (string, error) {
	boxSkillRel := path.Join(skillBoxDirName, skill.Name)
	if err := syncSkillDirectoryToBox(ctx, boxStore, skillRoot, boxSkillRel); err != nil {
		return "", err
	}
	boxSkillDir := boxStore.abs(boxSkillRel)
	boxScriptPath := boxSkillDir + "/" + cleanRel

	command, prefixArgs, err := resolveSkillScriptLauncher(hostEntry, boxScriptPath, info, explicitInterp, true)
	if err != nil {
		return "", err
	}
	argv := make([]string, 0, 1+len(prefixArgs)+len(userArgs))
	argv = append(argv, command)
	argv = append(argv, prefixArgs...)
	argv = append(argv, userArgs...)

	quotedArgs := make([]string, len(argv))
	for i, arg := range argv {
		quotedArgs[i] = posixShellQuote(arg)
	}

	var script strings.Builder
	script.WriteString("export DIANA_SKILL_NAME=" + posixShellQuote(skill.Name) + "\n")
	script.WriteString("export DIANA_SKILL_DIR=" + posixShellQuote(boxSkillDir) + "\n")
	script.WriteString("export DIANA_WORKSPACE=\"$DIANA_ROOT\"\n")
	script.WriteString("export PYTHONUNBUFFERED=1\n")
	if cwdMode == "skill" {
		script.WriteString("cd -- " + posixShellQuote(boxSkillDir) + "\n")
	}
	if stdinText != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(stdinText))
		script.WriteString("printf '%s' " + posixShellQuote(encoded) + " | base64 -d | " + strings.Join(quotedArgs, " ") + "\n")
	} else {
		script.WriteString(strings.Join(quotedArgs, " ") + "\n")
	}

	cfg := t.cfg.WithDefaults()
	timeout := time.Duration(cfg.CommandTimeoutMS) * time.Millisecond
	if timeoutMS := intFromInput(input, "timeout_ms", 0); timeoutMS > 0 {
		timeout = time.Duration(timeoutMS) * time.Millisecond
	}
	return RunBoxCommandForBot(ctx, boxStore.box, script.String(), timeout, cfg.WorkspaceBotID)
}

func resolveSkillScriptLauncher(hostEntry, targetScriptPath string, info fs.FileInfo, explicitInterp string, inWorkBox bool) (string, []string, error) {
	hasBin := func(bin string) bool {
		if inWorkBox {
			switch bin {
			case "python3", "uv", "node", "bash", "sh":
				return true
			case "python":
				return false
			default:
				return false
			}
		}
		return skillBinaryAvailable(bin)
	}

	head := readSkillScriptHead(hostEntry)
	isPEP723 := strings.HasSuffix(strings.ToLower(hostEntry), ".py") && strings.Contains(head, "# /// script")

	buildFor := func(interp string) (string, []string, error) {
		switch interp {
		case "uv":
			if isPEP723 {
				return "uv", []string{"run", "--script", targetScriptPath}, nil
			}
			return "uv", []string{"run", targetScriptPath}, nil
		case "deno":
			return "deno", []string{"run", targetScriptPath}, nil
		case "pwsh", "powershell":
			return interp, []string{"-NoProfile", "-File", targetScriptPath}, nil
		default:
			return interp, []string{targetScriptPath}, nil
		}
	}

	if explicitInterp != "" {
		if explicitInterp == "python" && !hasBin("python") && hasBin("python3") {
			return buildFor("python3")
		}
		if explicitInterp == "python3" && !hasBin("python3") && hasBin("python") {
			return buildFor("python")
		}
		return buildFor(explicitInterp)
	}

	if shebangInterp := parseSkillShebangInterpreter(head); shebangInterp != "" {
		switch shebangInterp {
		case "uv":
			if hasBin("uv") {
				return buildFor("uv")
			}
		case "python3", "python":
			if isPEP723 && hasBin("uv") {
				return buildFor("uv")
			}
			if hasBin("python3") {
				return buildFor("python3")
			}
			if hasBin("python") {
				return buildFor("python")
			}
			return buildFor("python3")
		case "tsx":
			if hasBin("tsx") {
				return buildFor("tsx")
			}
			if hasBin("bun") {
				return buildFor("bun")
			}
			if hasBin("node") {
				return buildFor("node")
			}
		default:
			if hasBin(shebangInterp) || !inWorkBox {
				return buildFor(shebangInterp)
			}
		}
	}

	switch strings.ToLower(filepath.Ext(hostEntry)) {
	case ".py":
		if isPEP723 && hasBin("uv") {
			return buildFor("uv")
		}
		if hasBin("python3") || inWorkBox {
			return buildFor("python3")
		}
		if hasBin("python") {
			return buildFor("python")
		}
		return buildFor("python3")
	case ".js", ".mjs", ".cjs":
		return buildFor("node")
	case ".ts", ".mts":
		if hasBin("tsx") {
			return buildFor("tsx")
		}
		if hasBin("bun") {
			return buildFor("bun")
		}
		if hasBin("deno") {
			return buildFor("deno")
		}
		return buildFor("node")
	case ".sh":
		if hasBin("bash") || inWorkBox {
			return buildFor("bash")
		}
		return buildFor("sh")
	case ".bash":
		return buildFor("bash")
	case ".zsh":
		return buildFor("zsh")
	case ".ps1":
		if hasBin("pwsh") || runtime.GOOS != "windows" {
			return buildFor("pwsh")
		}
		return buildFor("powershell")
	case ".rb":
		return buildFor("ruby")
	case ".pl":
		return buildFor("perl")
	case ".php":
		return buildFor("php")
	case ".r":
		return buildFor("Rscript")
	}

	if (inWorkBox || runtime.GOOS != "windows") && info != nil && info.Mode()&0o111 != 0 {
		return targetScriptPath, nil, nil
	}
	return "", nil, fmt.Errorf("无法根据扩展名或 shebang 识别 %s 的运行时，请通过 interpreter 参数指定（如 python3、node、bash）", filepath.Base(hostEntry))
}

func readSkillScriptHead(filePath string) string {
	f, err := os.Open(filePath)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, maxSkillShebangRead)
	n, _ := f.Read(buf)
	return string(buf[:n])
}

func parseSkillShebangInterpreter(head string) string {
	head = strings.TrimPrefix(head, "\ufeff")
	if !strings.HasPrefix(head, "#!") {
		return ""
	}
	line := head[2:]
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	cmd := path.Base(filepath.ToSlash(fields[0]))
	if cmd == "env" {
		for _, token := range fields[1:] {
			if strings.HasPrefix(token, "-") || strings.Contains(token, "=") {
				continue
			}
			cmd = path.Base(filepath.ToSlash(token))
			break
		}
	}
	switch {
	case cmd == "uv":
		return "uv"
	case strings.HasPrefix(cmd, "python3"):
		return "python3"
	case strings.HasPrefix(cmd, "python"):
		return "python"
	case cmd == "node" || cmd == "nodejs":
		return "node"
	case cmd == "tsx":
		return "tsx"
	case cmd == "bun":
		return "bun"
	case cmd == "deno":
		return "deno"
	case cmd == "bash":
		return "bash"
	case cmd == "sh" || cmd == "dash":
		return "sh"
	case cmd == "zsh":
		return "zsh"
	case cmd == "pwsh" || cmd == "powershell":
		return "pwsh"
	case cmd == "ruby":
		return "ruby"
	case cmd == "perl":
		return "perl"
	case cmd == "php":
		return "php"
	}
	return ""
}

func skillBinaryAvailable(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, dir := range filepath.SplitList(executionSearchPath()) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if runtime.GOOS == "windows" && filepath.Ext(candidate) == "" {
			for _, ext := range []string{".exe", ".cmd", ".bat"} {
				if info, err := os.Stat(candidate + ext); err == nil && !info.IsDir() {
					return true
				}
			}
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0) {
			return true
		}
	}
	return false
}

func setCommandEnvValue(environ []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(environ)+1)
	replaced := false
	for _, item := range environ {
		if strings.HasPrefix(item, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, item)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

func posixShellQuote(value string) string {
	if value == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

const boxSkillSyncScript = `R=$2 L=$3 N=$4
p=$(realpath -m -- "$1") || exit 4
case "$p" in "$R"/.skills/*) ;; *) exit 4;; esac
mkdir -p -- "$(dirname -- "$p")" || exit 1
q=$(realpath -e -- "$(dirname -- "$p")") || exit 4
case "$q" in "$R"|"$R"/.skills) ;; *) exit 4;; esac
used=$(du -sxk "$R" 2>/dev/null | cut -f1)
if [ $(( ${used:-0} + $N / 1024 )) -ge "$L" ]; then echo "${used:-0}"; exit 75; fi
ulimit -f $(( ($L - ${used:-0}) * 2 ))
rm -rf -- "$p"
mkdir -p -- "$p" || exit 1
if ! tar -x --no-same-owner -f - -C "$p"; then
  rm -rf -- "$p"
  exit 1
fi`

func syncSkillDirectoryToBox(ctx context.Context, store *boxFileStore, hostSkillRoot, boxSkillRel string) error {
	archive, digest, err := buildSkillTarAndDigest(hostSkillRoot)
	if err != nil {
		return err
	}
	hashRel := path.Join(boxSkillRel, skillBoxSyncHashName)
	if head, headErr := store.Head(ctx, hashRel, 128); headErr == nil && strings.TrimSpace(string(head)) == digest {
		return nil
	}
	_, err = store.runWrite(
		ctx,
		"sync_skill",
		boxSkillRel,
		boxSkillSyncScript,
		bytes.NewReader(archive),
		store.abs(boxSkillRel),
		store.box.Root(),
		store.limitKiB(),
		strconv.Itoa(len(archive)),
	)
	return err
}

func buildSkillTarAndDigest(hostSkillRoot string) ([]byte, string, error) {
	type fileEntry struct {
		rel  string
		full string
		mode int64
		size int64
	}
	var files []fileEntry
	var totalBytes int64
	err := filepath.WalkDir(hostSkillRoot, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == hostSkillRoot {
			return nil
		}
		name := entry.Name()
		if name == skillInstallMetadataName || name == ".git" || name == "node_modules" || name == "__pycache__" || strings.HasPrefix(name, ".diana-") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(hostSkillRoot, full)
		if err != nil {
			return err
		}
		totalBytes += info.Size()
		if totalBytes > maxSkillBoxSyncBytes {
			return fmt.Errorf("skill 目录超过同步上限（%d MB）", maxSkillBoxSyncBytes>>20)
		}
		mode := int64(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		files = append(files, fileEntry{
			rel:  filepath.ToSlash(rel),
			full: full,
			mode: mode,
			size: info.Size(),
		})
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })

	hasher := sha256.New()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now().UTC()

	for _, item := range files {
		data, err := os.ReadFile(item.full)
		if err != nil {
			_ = tw.Close()
			return nil, "", err
		}
		_, _ = hasher.Write([]byte(item.rel))
		_, _ = hasher.Write([]byte{0})
		_, _ = hasher.Write([]byte(strconv.FormatInt(item.mode, 8)))
		_, _ = hasher.Write([]byte{0})
		fileSum := sha256.Sum256(data)
		_, _ = hasher.Write(fileSum[:])

		hdr := &tar.Header{
			Name:    item.rel,
			Mode:    item.mode,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			return nil, "", err
		}
		if _, err := tw.Write(data); err != nil {
			_ = tw.Close()
			return nil, "", err
		}
	}

	digest := hex.EncodeToString(hasher.Sum(nil))
	digestBytes := []byte(digest + "\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:    skillBoxSyncHashName,
		Mode:    0o644,
		Size:    int64(len(digestBytes)),
		ModTime: now,
	}); err != nil {
		_ = tw.Close()
		return nil, "", err
	}
	if _, err := tw.Write(digestBytes); err != nil {
		_ = tw.Close()
		return nil, "", err
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), digest, nil
}
