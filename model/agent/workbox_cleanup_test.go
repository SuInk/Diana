// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// boxScriptEnv 在本机直接跑容器里的脚本。ps 换成读固定内容（本机 uid 下总有别的进程），
// flock 和 timeout 在 macOS 上没有，用等价的小脚本顶上。
type boxScriptEnv struct {
	t         *testing.T
	root, bin string
}

func newBoxScriptEnv(t *testing.T) *boxScriptEnv {
	t.Helper()
	for _, name := range []string{"sh", "bash", "perl", "du", "find"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip("需要 " + name)
		}
	}
	env := &boxScriptEnv{t: t, root: t.TempDir(), bin: t.TempDir()}
	// 清理脚本用 sid 认自己：自己是 1，procs 里的都算别的 session。
	env.tool("ps", `case "$*" in
*"sid= -p"*) echo 1;;
*sid=*) echo 1; [ ! -s "`+env.bin+`/procs" ] || echo 2;;
*) echo sh; cat "`+env.bin+`/procs" 2>/dev/null;;
esac; true`)
	env.tool("flock", `exec perl -e 'open(F, ">&=9") or exit 1; flock(F, 2) or exit 1'`)
	env.tool("timeout", `shift 2; exec "$@"`)
	for _, dir := range []string{boxHomeDir, boxOutputDir, boxTmpDir} {
		if err := os.MkdirAll(filepath.Join(env.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func (e *boxScriptEnv) tool(name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *boxScriptEnv) file(rel string, kib int) {
	e.t.Helper()
	target := filepath.Join(e.root, rel)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(strings.Repeat("x", kib<<10)), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *boxScriptEnv) has(rel string) bool {
	_, err := os.Lstat(filepath.Join(e.root, rel))
	return err == nil
}

func (e *boxScriptEnv) run(script string, args ...string) (int, string) {
	e.t.Helper()
	shell := "/bin/sh"
	if _, err := os.Stat("/bin/dash"); err == nil {
		// 容器里的 /bin/sh 是 dash。
		shell = "/bin/dash"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, append([]string{"-c", script, "sh"}, args...)...)
	cmd.Dir = e.root
	cmd.Env = append(os.Environ(), "PATH="+e.bin+":"+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader("data")
	out, err := cmd.Output()
	if cmd.ProcessState == nil {
		e.t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func (e *boxScriptEnv) exec(command string, limitKiB int) (int, string) {
	e.t.Helper()
	id := randomBoxRunID()
	e.t.Cleanup(func() {
		_ = os.Remove("/tmp/.run-" + id)
		_ = os.Remove("/tmp/.diskfull-" + id)
	})
	out := filepath.Join(e.root, boxOutputDir, "x-"+id+".log")
	code, _ := e.run(boxExecScript, id, "20", command, out, "20", strconv.Itoa(limitKiB), "1", e.root, "2000")
	body, _ := os.ReadFile(out)
	return code, string(body)
}

var boxTestCaches = []string{".home/.cache/uv/a", ".home/.cache/pip/a", ".home/.cache/rattler/a", ".home/.npm/_cacache/a"}

// 工作区被包缓存顶满时，下一条命令先清缓存再照常执行；装好的包和项目不动。
func TestBoxExecReclaimsCachesBeforeRefusing(t *testing.T) {
	env := newBoxScriptEnv(t)
	for _, cache := range boxTestCaches {
		env.file(cache, 500)
	}
	env.file(".home/.local/lib/pkg", 100)
	env.file("project/main.py", 100)
	if code, out := env.exec("echo ran", 1000); code != 0 || out != "ran\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	for _, cache := range boxTestCaches {
		if env.has(cache) {
			t.Errorf("%s should be reclaimed", cache)
		}
	}
	if !env.has(".home/.local/lib/pkg") || !env.has("project/main.py") {
		t.Fatal("installed packages and projects must stay")
	}

	// 没超限不清；清完仍超限照旧拒绝。
	env.file(boxTestCaches[0], 100)
	if code, _ := env.exec("true", 1000); code != 0 || !env.has(boxTestCaches[0]) {
		t.Fatalf("under the limit caches must stay: code=%d", code)
	}
	env.file("project/big", 2000)
	if code, out := env.exec("echo ran", 1000); code != boxDiskRefusedExit || out != "" || !env.has("project/big") {
		t.Fatalf("still over limit: code=%d out=%q", code, out)
	}
}

// 本会话还有命令或后台进程在跑时，缓存可能正在用，不清。
func TestBoxReclaimSkipsWhileBusy(t *testing.T) {
	env := newBoxScriptEnv(t)
	env.file(boxTestCaches[0], 2000)
	if err := os.WriteFile(filepath.Join(env.bin, "procs"), []byte("python3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := env.exec("true", 1000); code != boxDiskRefusedExit || !env.has(boxTestCaches[0]) {
		t.Fatalf("background process: code=%d", code)
	}
	if err := os.Remove(filepath.Join(env.bin, "procs")); err != nil {
		t.Fatal(err)
	}
	marker := "/tmp/.run-" + randomBoxRunID()
	if err := os.WriteFile(marker, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(marker)
	if code, _ := env.exec("true", 1000); code != boxDiskRefusedExit || !env.has(boxTestCaches[0]) {
		t.Fatalf("running command: code=%d", code)
	}
	// 进程已经没了的旧标记不算。
	if err := os.WriteFile(marker, []byte("99999999"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := env.exec("true", 1000); code != 0 || env.has(boxTestCaches[0]) {
		t.Fatalf("stale marker: code=%d", code)
	}
}

func TestBoxWriteReclaimsCaches(t *testing.T) {
	env := newBoxScriptEnv(t)
	script := "R=$1 L=$2 N=$3\n" + boxQuotaScript + `cat > "$R/out"`
	env.file(boxTestCaches[0], 900)
	// 现在没超限，加上要写的就超了。
	if code, _ := env.run(script, env.root, "1000", strconv.Itoa(300<<10)); code != 0 || env.has(boxTestCaches[0]) || !env.has("out") {
		t.Fatalf("write: code=%d", code)
	}
	env.file("project/big", 2000)
	if code, out := env.run(script, env.root, "1000", "1"); code != boxDiskRefusedExit || strings.TrimSpace(out) == "" {
		t.Fatalf("still over limit: code=%d out=%q", code, out)
	}
}

func TestBoxCleanScripts(t *testing.T) {
	env := newBoxScriptEnv(t)
	env.file(boxTestCaches[0], 500)
	env.file(".trash/20261201-000000/old", 500)
	env.file("keep/bot/a", 10)
	code, out := env.run(boxCleanCacheScript, env.root)
	if freed, err := parseBoxFreed(dockerResult{code: code, stdout: []byte(out)}); err != nil || freed < 500<<10 || env.has(boxTestCaches[0]) || !env.has(".trash") {
		t.Fatalf("cache: freed=%d err=%v", freed, err)
	}
	code, out = env.run(boxCleanTrashScript, env.root)
	if freed, err := parseBoxFreed(dockerResult{code: code, stdout: []byte(out)}); err != nil || freed < 500<<10 || env.has(".trash") || !env.has("keep/bot/a") {
		t.Fatalf("trash: freed=%d err=%v", freed, err)
	}
}

func TestBoxAgedCleanupScript(t *testing.T) {
	env := newBoxScriptEnv(t)
	files := []string{"tmp/a", "downloads/sub/a", "outputs/a", ".trash/20261201-000000/a"}
	for _, file := range files {
		env.file(file, 100)
		// 解压会保留旧的 mtime，不能因此当成过期。
		old := time.Now().AddDate(-1, 0, 0)
		if err := os.Chtimes(filepath.Join(env.root, file), old, old); err != nil {
			t.Fatal(err)
		}
	}
	env.file("keep/a", 1)
	env.file("project/a", 1)
	if code, _ := env.run(boxAgedCleanupScript, env.root, "+1440", "+10080", "+43200", "+10080"); code != 0 {
		t.Fatalf("code=%d", code)
	}
	for _, file := range files {
		if !env.has(file) {
			t.Fatalf("%s just landed and must stay", file)
		}
	}
	// ctime 改不了，用「5 分钟以内」反过来命中刚写的文件。软链接分区不跟进去。
	if err := os.Rename(filepath.Join(env.root, "outputs"), filepath.Join(env.root, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(env.root, "outputs")); err != nil {
		t.Fatal(err)
	}
	code, out := env.run(boxAgedCleanupScript, env.root, "-5", "-5", "-5", "-5")
	if freed, err := parseBoxFreed(dockerResult{code: code, stdout: []byte(out)}); err != nil || freed < 300<<10 {
		t.Fatalf("freed=%d err=%v", freed, err)
	}
	for _, gone := range []string{"tmp/a", "downloads/sub", ".trash/20261201-000000"} {
		if env.has(gone) {
			t.Errorf("%s should be deleted", gone)
		}
	}
	for _, kept := range []string{"tmp", "keep/a", "project/a", "real/a"} {
		if !env.has(kept) {
			t.Errorf("%s must stay", kept)
		}
	}
	if code, out := env.run(boxAgedCleanupScript, filepath.Join(env.root, "missing"), "-5", "-5", "-5", "-5"); code != 0 || out != "" {
		t.Fatalf("missing scope: code=%d out=%q", code, out)
	}
}

// 项目目录整项跳过；有别的进程在跑时整个会话跳过。
func TestBoxAgedCleanupKeepsProjectsAndBusyScopes(t *testing.T) {
	env := newBoxScriptEnv(t)
	kept := []string{"downloads/repo/.git/HEAD", "downloads/repo/src/main.c", "outputs/site/app/package.json", "outputs/site/index.html", "tmp/py job/pyproject.toml", "tmp/py job/a.py"}
	for _, file := range kept {
		env.file(file, 1)
	}
	env.file("downloads/photo.jpg", 100)
	clean := func() int {
		code, _ := env.run(boxAgedCleanupScript, env.root, "-5", "-5", "-5", "-5")
		return code
	}
	// 只有 sh 这类名字的后台进程也算在跑。
	procs := filepath.Join(env.bin, "procs")
	if err := os.WriteFile(procs, []byte("sleep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := clean(); code != 0 || !env.has("downloads/photo.jpg") {
		t.Fatalf("busy scope must be skipped: code=%d", code)
	}
	if err := os.Remove(procs); err != nil {
		t.Fatal(err)
	}
	if code := clean(); code != 0 || env.has("downloads/photo.jpg") {
		t.Fatalf("idle scope: code=%d", code)
	}
	for _, file := range kept {
		if !env.has(file) {
			t.Errorf("%s belongs to a project and must stay", file)
		}
	}
	// 标志直接在分区根上：整个分区都当成项目。
	env.file("downloads/go.mod", 1)
	env.file("downloads/main.go", 1)
	if code := clean(); code != 0 || !env.has("downloads/main.go") {
		t.Fatalf("project at partition root: code=%d", code)
	}
}

// 缓存的上级目录被换成指向项目的软链接时，清缓存不能删进项目。
func TestBoxDropCachesIgnoresSymlinkedParents(t *testing.T) {
	env := newBoxScriptEnv(t)
	env.file("project/uv/main.py", 500)
	if err := os.Symlink("../project", filepath.Join(env.root, boxHomeDir, ".cache")); err != nil {
		t.Fatal(err)
	}
	if code, _ := env.run(boxCleanCacheScript, env.root); code != 0 || !env.has("project/uv/main.py") {
		t.Fatalf("code=%d", code)
	}
}

func TestBoxLargest(t *testing.T) {
	env := newBoxScriptEnv(t)
	env.file("a b", 3000)
	env.file(".home/.local/x", 2000)
	env.file("tiny", 1)
	_, out := env.run(boxLargestScript, env.root)
	got := parseBoxLargest(out)
	if len(got) != 2 || !strings.HasPrefix(got[0], "a b ") || !strings.HasPrefix(got[1], ".home（") {
		t.Fatalf("largest = %q from %q", got, out)
	}
	message := BoxDiskUsage{UsedBytes: 6 << 30, LimitBytes: 5 << 30, Refused: true, Largest: got}.Message()
	for _, want := range []string{"占用最大的是：a b ", "/box clean cache", "/box reset"} {
		if !strings.Contains(message, want) {
			t.Errorf("message lacks %q: %s", want, message)
		}
	}
}

func TestCleanupBoxScopes(t *testing.T) {
	running, image := true, true
	fake := &fakeDocker{reply: func(args []string, _ []byte) dockerResult {
		switch {
		case args[0] == "inspect" && !running:
			return dockerResult{code: 1}
		case args[0] == "inspect":
			return boxInspectReply("old-image", "c1", "s")
		case args[0] == "image" && !image:
			return dockerResult{code: 1}
		case args[0] == "exec" && slices.Contains(args, BoxWorkDir+"/s-a"):
			return dockerResult{stdout: []byte("3000 1000")}
		case args[0] == "exec" && slices.Contains(args, BoxWorkDir+"/s-b"):
			return dockerResult{code: 1, stderr: "boom"}
		}
		return dockerResult{}
	}}
	host := newBoxContainer(testBoxConfig(), fake.run)
	scopes := []BoxScope{{Scope: "s-a", UID: 10001}, {Scope: "s-b", UID: 10002}, {Scope: "s-c", UID: 10003}}
	report, err := host.cleanupScopes(context.Background(), scopes, DefaultWorkspaceCleanupPolicy)
	if err == nil || !strings.Contains(err.Error(), "s-b") || report.Scopes != 1 || report.FreedBytes != 2000<<10 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	// 在跑的容器即使配置对不上也不重建：里面可能有等着续跑接上的命令。
	if got := fake.verbs(); !slices.Equal(got, []string{"inspect", "exec", "exec", "exec"}) {
		t.Fatalf("verbs: %v", got)
	}
	call := fake.calls[1]
	if !slices.Contains(call, "10001:10001") || !slices.Equal(call[len(call)-4:], []string{"+1440", "+10080", "+43200", "+10080"}) {
		t.Fatalf("call: %v", call)
	}
	// 镜像不在时不为了清理去构建。
	running, image, fake.calls = false, false, nil
	if _, err := host.cleanupScopes(context.Background(), scopes, DefaultWorkspaceCleanupPolicy); err != nil {
		t.Fatal(err)
	}
	if got := fake.verbs(); !slices.Equal(got, []string{"inspect", "volume inspect", "image inspect"}) {
		t.Fatalf("no image: %v", got)
	}
}

func TestBoxCleanStopsCommandsOnlyForCache(t *testing.T) {
	fake := &fakeDocker{reply: func(args []string, _ []byte) dockerResult {
		if args[0] == "inspect" {
			return boxInspectReply("x", "c1", "s")
		}
		if slices.Contains(args, boxCleanCacheScript) || slices.Contains(args, boxCleanTrashScript) {
			return dockerResult{stdout: []byte("2048 1024")}
		}
		return dockerResult{}
	}}
	b := fakeTestBox(fake)
	for target, kills := range map[BoxCleanTarget]bool{BoxCleanCache: true, BoxCleanTrash: false} {
		fake.calls = nil
		freed, err := b.Clean(context.Background(), target)
		if err != nil || freed != 1<<20 {
			t.Fatalf("%s: freed=%d err=%v", target, freed, err)
		}
		killed := slices.ContainsFunc(fake.calls, func(call []string) bool { return slices.Contains(call, "pkill") })
		if killed != kills {
			t.Errorf("%s: killed=%v", target, killed)
		}
	}
	if _, err := b.Clean(context.Background(), "everything"); err == nil {
		t.Fatal("unknown target must be rejected")
	}
}
