// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunSkillScriptExecutesBundledScriptsAndStripsSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell and python3 fixture test runs on Unix hosts")
	}
	t.Setenv("TEST_SUPER_SECRET_API_KEY", "synthetic-secret-token-value")

	workDir := t.TempDir()
	skillRoot := filepath.Join(t.TempDir(), "skills")
	skillDir := filepath.Join(skillRoot, "data-helper")
	if err := os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: data-helper\ndescription: 处理工作区数据并生成结果\n---\n调用 scripts/process.sh 处理输入。"
	if err := os.WriteFile(filepath.Join(skillDir, skillFileName), []byte(skillMD), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "guide.md"), []byte("# Guide\nUse run_skill_script."), 0o600); err != nil {
		t.Fatal(err)
	}
	scriptBody := `#!/bin/sh
set -eu
stdin_val="$(cat)"
printf 'skill=%s\nskill_dir_has_guide=%s\ncwd=%s\narg1=%s\narg2=%s\nstdin=%s\nsecret=%s\n' \
  "${DIANA_SKILL_NAME:-}" \
  "$( [ -f "${DIANA_SKILL_DIR}/references/guide.md" ] && echo yes || echo no )" \
  "$(pwd)" \
  "${1:-}" \
  "${2:-}" \
  "$stdin_val" \
  "${TEST_SUPER_SECRET_API_KEY:-redacted}"
printf 'processed:%s' "${1:-}" > result.txt
`
	if err := os.WriteFile(filepath.Join(skillDir, "scripts", "process.sh"), []byte(scriptBody), 0o700); err != nil {
		t.Fatal(err)
	}

	registry, err := NewAgentToolRegistry(context.Background(), Config{
		WorkDir:        workDir,
		SkillRoots:     []string{skillRoot},
		CommandSandbox: CommandSandboxOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()

	// read_skill 应提示可用 run_skill_script 执行附带脚本。
	readTool, ok := registry.Get("read_skill")
	if !ok {
		t.Fatal("missing read_skill")
	}
	readOut, err := readTool.Run(context.Background(), map[string]any{"name": "data-helper"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readOut, "run_skill_script") || !strings.Contains(readOut, "scripts/process.sh") {
		t.Fatalf("read_skill output missing bundled script note: %s", readOut)
	}

	runTool, ok := registry.Get(SkillRunScriptToolName)
	if !ok {
		t.Fatalf("missing %s", SkillRunScriptToolName)
	}
	rawResult, err := runTool.Run(context.Background(), map[string]any{
		"name":   "data-helper",
		"script": "scripts/process.sh",
		"args":   []any{"alpha", "space & 'quote'"},
		"stdin":  "hello-stdin",
	})
	if err != nil {
		t.Fatalf("run_skill_script failed: %v", err)
	}
	var parsed struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}
	if err := json.Unmarshal([]byte(rawResult), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v (%s)", err, rawResult)
	}
	if parsed.ExitCode != 0 {
		t.Fatalf("exit_code = %d, output = %s", parsed.ExitCode, parsed.Output)
	}
	for _, want := range []string{
		"skill=data-helper",
		"skill_dir_has_guide=yes",
		"arg1=alpha",
		"arg2=space & 'quote'",
		"stdin=hello-stdin",
		"secret=redacted",
	} {
		if !strings.Contains(parsed.Output, want) {
			t.Fatalf("output missing %q:\n%s", want, parsed.Output)
		}
	}
	if strings.Contains(parsed.Output, "synthetic-secret-token-value") {
		t.Fatalf("secret leaked into skill script environment:\n%s", parsed.Output)
	}
	written, err := os.ReadFile(filepath.Join(workDir, "result.txt"))
	if err != nil || string(written) != "processed:alpha" {
		t.Fatalf("workspace file = %q, err = %v", string(written), err)
	}

	// cwd="skill" 应切换到该 skill 目录执行。
	rawSkillCWD, err := runTool.Run(context.Background(), map[string]any{
		"name":   "data-helper",
		"script": "scripts/process.sh",
		"cwd":    "skill",
		"args":   []any{"from-skill"},
	})
	if err != nil {
		t.Fatalf("run_skill_script cwd=skill failed: %v", err)
	}
	if !strings.Contains(rawSkillCWD, filepath.Base(skillDir)) {
		t.Fatalf("expected skill cwd in output: %s", rawSkillCWD)
	}
}

func TestRunSkillScriptSecurityBoundariesAndAudienceLock(t *testing.T) {
	workDir := t.TempDir()
	parentDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(parentDir, "outside.sh"), []byte("#!/bin/sh\necho pwned\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	skillRoot := filepath.Join(parentDir, "skills")
	for _, name := range []string{"public-skill", "owner-only-skill"} {
		dir := filepath.Join(skillRoot, name, "scripts")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " desc\n---\nbody"
		if err := os.WriteFile(filepath.Join(skillRoot, name, skillFileName), []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ok.sh"), []byte("#!/bin/sh\necho ok\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	builtin := SkillMetadata{
		Name:        "builtin-doc",
		Description: "Built-in protocol doc",
		Path:        "builtin://builtin-doc/SKILL.md",
		Content:     "---\nname: builtin-doc\ndescription: Built-in protocol doc\n---\nDoc only.",
	}
	base, err := NewSharedExtensionRegistry(context.Background(), Config{
		WorkDir:    workDir,
		SkillRoots: []string{skillRoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()

	// SkillScriptsDisabled 视图（模拟安全模式借用共享底座）不应暴露 run_skill_script。
	safeView, err := base.NewView(Config{
		WorkDir:              workDir,
		SkillScriptsDisabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer safeView.Close()
	if _, ok := safeView.Get(SkillRunScriptToolName); ok {
		t.Fatalf("%s should be hidden when SkillScriptsDisabled is true", SkillRunScriptToolName)
	}

	// 受限视图：只放行 public-skill，owner-only-skill 标记为 locked。
	allSkills, err := LoadSkills([]string{skillRoot})
	if err != nil {
		t.Fatal(err)
	}
	var publicOnly, lockedOnly []SkillMetadata
	for _, s := range allSkills {
		if s.Name == "public-skill" {
			publicOnly = append(publicOnly, s)
		} else {
			lockedOnly = append(lockedOnly, s)
		}
	}
	memberView, err := base.NewView(Config{
		WorkDir:        workDir,
		BuiltinSkills:  []SkillMetadata{builtin},
		CommandSandbox: CommandSandboxOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer memberView.Close()
	memberView.RegisterScopedSkills([]SkillMetadata{builtin}, publicOnly, nil)
	memberView.SetSkillAudience(map[string]string{"owner-only-skill": "只对主人开放"}, lockedOnly)

	runTool, ok := memberView.Get(SkillRunScriptToolName)
	if !ok {
		t.Fatalf("missing %s on memberView", SkillRunScriptToolName)
	}

	// 1. 被锁定的 skill 应返回权限拒绝说明。
	if _, err := runTool.Run(context.Background(), map[string]any{"name": "owner-only-skill", "script": "scripts/ok.sh"}); err == nil || !strings.Contains(err.Error(), "只对主人开放") {
		t.Fatalf("expected locked skill error, got %v", err)
	}
	// 2. 内置说明型 skill 不允许执行脚本。
	if _, err := runTool.Run(context.Background(), map[string]any{"name": "builtin-doc", "script": "scripts/ok.sh"}); err == nil || !strings.Contains(err.Error(), "内置说明") {
		t.Fatalf("expected builtin rejection, got %v", err)
	}
	// 3. 路径穿越和保留文件名必须拒绝。
	for _, badPath := range []string{"../../outside.sh", "../owner-only-skill/scripts/ok.sh", "SKILL.md", ".diana-skill.json"} {
		if _, err := runTool.Run(context.Background(), map[string]any{"name": "public-skill", "script": badPath}); err == nil {
			t.Fatalf("expected error for unsafe script path %q", badPath)
		}
	}
	// 4. 非白名单解释器必须拒绝。
	if _, err := runTool.Run(context.Background(), map[string]any{"name": "public-skill", "script": "scripts/ok.sh", "interpreter": "/bin/sh"}); err == nil {
		t.Fatal("expected unsupported interpreter error")
	}
}

func TestSkillMultiFileInstallPreservationAndZipUpload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script execution check runs on Unix hosts")
	}
	workDir := t.TempDir()
	cfg := Config{
		WorkDir:             workDir,
		ManagedSkillRoot:    filepath.Join(workDir, "managed-skills"),
		SkillRoots:          []string{filepath.Join(workDir, "managed-skills")},
		ExtensionManagement: true,
		CommandSandbox:      CommandSandboxOff,
	}

	// 1. 通过 AdministerExtensions 创建带附带脚本与参考文档的多文件 Skill。
	_, err := AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation: "save",
		Kind:      "skill",
		Name:      "multi-file-skill",
		Content:   "---\nname: multi-file-skill\ndescription: 初始多文件技能\n---\n第一步说明。",
		Files: map[string]string{
			"scripts/greet.sh":     "#!/bin/sh\nprintf 'hi-%s' \"${1:-world}\"\n",
			"references/notes.md":  "# Notes\nKeep me safe.\n",
			"references/remove.md": "to be removed",
		},
	})
	if err != nil {
		t.Fatalf("save multi-file skill: %v", err)
	}

	// 2. 读取 Skill 应返回 bundled=true 与完整附带文件清单，并能单独读取指定脚本文件。
	readAllRaw, err := AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation: "read",
		Kind:      "skill",
		Name:      "multi-file-skill",
	})
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	readAll := readAllRaw.(map[string]any)
	if bundled, _ := readAll["bundled"].(bool); !bundled {
		t.Fatalf("expected bundled=true, got %#v", readAll)
	}
	filesList, _ := readAll["files"].([]string)
	if len(filesList) != 3 {
		t.Fatalf("expected 3 bundled files, got %#v", filesList)
	}
	scriptReadRaw, err := AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation: "read",
		Kind:      "skill",
		Name:      "multi-file-skill",
		Path:      "scripts/greet.sh",
	})
	if err != nil {
		t.Fatalf("read bundled script: %v", err)
	}
	scriptRead := scriptReadRaw.(map[string]any)
	if !strings.Contains(scriptRead["content"].(string), "hi-%s") {
		t.Fatalf("unexpected script content: %#v", scriptRead)
	}

	// 3. 仅修改 SKILL.md 并删除 references/remove.md，验证原有的 scripts/greet.sh 和 references/notes.md 自动保留！
	_, err = AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation:   "save",
		Kind:        "skill",
		Name:        "multi-file-skill",
		Replace:     true,
		Content:     "---\nname: multi-file-skill\ndescription: 更新后的多文件技能\n---\n第二步说明。",
		DeleteFiles: []string{"references/remove.md"},
	})
	if err != nil {
		t.Fatalf("replace skill markdown preserving scripts: %v", err)
	}
	afterEditRaw, err := AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation: "read",
		Kind:      "skill",
		Name:      "multi-file-skill",
	})
	if err != nil {
		t.Fatal(err)
	}
	afterFiles := afterEditRaw.(map[string]any)["files"].([]string)
	if strings.Join(afterFiles, ",") != "references/notes.md,scripts/greet.sh" {
		t.Fatalf("preserved files mismatch: %#v", afterFiles)
	}

	// 4. 通过本地 base64 ZIP 上传一个完整技能包，并直接用 run_skill_script 执行其中的脚本。
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	writeZipEntry := func(entryName, body string) {
		w, createErr := zw.Create(entryName)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, writeErr := w.Write([]byte(body)); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	writeZipEntry("zip-skill/SKILL.md", "---\nname: zip-calc\ndescription: 本地 ZIP 上传技能\n---\n运行 scripts/calc.sh。")
	writeZipEntry("zip-skill/scripts/calc.sh", "#!/bin/sh\nprintf 'zip-sum=%s' \"$(( ${1:-0} + ${2:-0} ))\"\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = AdministerExtensions(context.Background(), cfg, ExtensionAdminRequest{
		Operation:     "save",
		Kind:          "skill",
		Name:          "zip-calc",
		ArchiveBase64: base64.StdEncoding.EncodeToString(zipBuf.Bytes()),
	})
	if err != nil {
		t.Fatalf("upload zip skill: %v", err)
	}

	registry, err := NewAgentToolRegistry(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()

	runTool, ok := registry.Get(SkillRunScriptToolName)
	if !ok {
		t.Fatalf("missing %s", SkillRunScriptToolName)
	}
	out1, err := runTool.Run(context.Background(), map[string]any{
		"name":   "multi-file-skill",
		"script": "scripts/greet.sh",
		"args":   []any{"diana"},
	})
	if err != nil || !strings.Contains(out1, "hi-diana") {
		t.Fatalf("preserved script run output=%s err=%v", out1, err)
	}
	out2, err := runTool.Run(context.Background(), map[string]any{
		"name":   "zip-calc",
		"script": "scripts/calc.sh",
		"args":   []any{"19", "23"},
	})
	if err != nil || !strings.Contains(out2, "zip-sum=42") {
		t.Fatalf("zip script run output=%s err=%v", out2, err)
	}
}
