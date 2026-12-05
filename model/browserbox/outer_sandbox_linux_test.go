// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build linux

package browserbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SuInk/diana/internal/browseruser"
	"golang.org/x/sys/unix"
)

// fakeChromeArg 让测试程序自己扮成 Chrome：在调试端口上答 /json/version，并像 Chrome
// 一样在 stderr 报出 DevTools 地址。用来走一遍完整的 Manager.launch。
const fakeChromeArg = "--diana-fake-chrome"

func init() {
	if slices.Contains(os.Args, fakeChromeArg) {
		os.Exit(runFakeChrome())
	}
}

func runFakeChrome() int {
	port := "0"
	for _, arg := range os.Args {
		if value, ok := strings.CutPrefix(arg, "--remote-debugging-port="); ok {
			port = value
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "DevTools listening on ws://%s/devtools/browser/fake\n", listener.Addr())
	// LC_ 开头的变量会带进外层（见 outerEnvironment），借它把要试读的路径传进来。
	_, readErr := os.ReadFile(os.Getenv("LC_DIANA_PROBE"))
	_, ownErr := os.ReadFile(os.Args[0])
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"webSocketDebuggerUrl":"ws://%s/devtools/browser/fake","home":%q,"secret":%q,"uid":%d,"probe_readable":%t,"own_readable":%t}`,
			r.Host, os.Getenv("HOME"), os.Getenv("DIANA_TEST_SECRET"), os.Getuid(), readErr == nil, ownErr == nil)
	})
	_ = http.Serve(listener, mux)
	return 0
}

// requireTier 在这台机器用不了 tier 这一层时跳过；CI 里设 DIANA_REQUIRE_OUTER_SANDBOX=1
// 要求 bubblewrap，DIANA_REQUIRE_LANDLOCK=1 要求 Landlock，这时跳过就是失败。
func requireTier(t *testing.T, tier string) {
	t.Helper()
	required := os.Getenv("DIANA_REQUIRE_OUTER_SANDBOX") == "1"
	if tier != OuterSandboxBubblewrap {
		required = os.Getenv("DIANA_REQUIRE_LANDLOCK") == "1"
	}
	skip := func(format string, args ...any) {
		t.Helper()
		if required {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	if tier != OuterSandboxBubblewrap {
		if !landlockAvailable() {
			skip("内核没有 Landlock")
		}
		return
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		skip("没有 bwrap")
	}
	if out, err := exec.Command(bwrap, "--unshare-user", "--unshare-net", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		skip("bwrap 开不了命名空间：%v %s", err, out)
	}
}

func requireBubblewrap(t *testing.T) { requireTier(t, OuterSandboxBubblewrap) }

func landlockAvailable() bool {
	_, _, errno := rawLandlockVersion()
	return errno == 0
}

func landlockABI() int {
	version, _, errno := rawLandlockVersion()
	if errno != 0 {
		return 0
	}
	return int(version)
}

// landlockTier 是这台机器上 Landlock 那一层的实际档位。
func landlockTier() string {
	if landlockABI() >= 4 {
		return OuterSandboxLandlock
	}
	return OuterSandboxLandlockFS
}

// copyProgram 把系统程序复制进 dir，扮演 Chrome 程序目录里的文件。
func copyProgram(t *testing.T, dir, name string) string {
	t.Helper()
	source, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("没有 %s", name)
	}
	target := filepath.Join(dir, name)
	copyFile(t, source, target)
	return target
}

func copyFile(t *testing.T, source, target string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

// 用系统自带的小程序代替 Chrome 跑同一套外层：程序目录换成一个只放了 bash 和 cat 的
// 临时目录，逐项检查文件、网络、执行和环境变量限制，每项都配一个放行的对照。和 macOS 的
// TestOuterSandboxProfileConfinesProcess 一一对应。
func TestOuterSandboxBubblewrapConfinesProcess(t *testing.T) {
	requireBubblewrap(t)
	runConfinementSuite(t, OuterSandboxBubblewrap)
}

// Landlock 这一层（Docker、限制了用户命名空间的宿主机）跑同一套检查。内核的 Landlock
// 低于第 4 版时不管网络，连本机别的端口那一项跳过。
func TestOuterSandboxLandlockConfinesProcess(t *testing.T) {
	requireTier(t, OuterSandboxLandlock)
	runConfinementSuite(t, landlockTier())
}

func runConfinementSuite(t *testing.T, tier string) {
	runAs := testAccount(t)
	setOuterLevelForTest(t, tier)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	homeDir, err := os.MkdirTemp(home, ".diana-outer-sandbox-test-")
	if err != nil {
		t.Skipf("家目录不可写：%v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(homeDir) })
	homeSecret := filepath.Join(homeDir, "secret")
	writeFile(t, homeSecret, "home-secret")

	// Docker 任务把数据目录指到容器的 /app/data，验证读不到里面的 diana.db。
	dataRoot := os.Getenv("DIANA_TEST_DATA_DIR")
	if dataRoot == "" {
		dataRoot = t.TempDir()
	}
	dataSecret := filepath.Join(dataRoot, "diana.db")
	writeFile(t, dataSecret, "data-secret")
	t.Cleanup(func() { _ = os.Remove(dataSecret) })
	profileRoot := filepath.Join(dataRoot, "sandbox-browsers", "alice-"+strconv.Itoa(os.Getpid())+"-"+tier)
	if err := os.MkdirAll(profileRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profileRoot) })
	ownFile := filepath.Join(profileRoot, "own")
	writeFile(t, ownFile, "own")
	tmpDir, err := os.MkdirTemp("/tmp", "dbx-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	programDir := t.TempDir()
	bash := copyProgram(t, programDir, "bash")
	cat := copyProgram(t, programDir, "cat")
	unshare := copyProgram(t, programDir, "unshare")
	// 自己目录里放一个能执行的程序：Chrome 被攻破后最直接的做法就是把工具写进 profile 再跑。
	ownProgram := filepath.Join(profileRoot, "cat")
	copyFile(t, cat, ownProgram)

	proxy := listenReply(t)
	other := listenReply(t)
	box, err := newOuterSandbox(dataRoot, profileRoot, "http://"+proxy)
	if err != nil || box == nil {
		t.Fatalf("newOuterSandbox = %v, %v", box, err)
	}
	if runAs != nil {
		// 和 Manager.launch 一样：自己的目录交给降权账号，程序目录要让它走得进去。
		if err := runAs.Own(profileRoot, tmpDir); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{programDir, filepath.Dir(programDir), dataRoot, filepath.Dir(dataRoot), filepath.Dir(profileRoot)} {
			_ = os.Chmod(dir, 0o755)
		}
	}
	run := func(script string, env ...string) error {
		t.Helper()
		boxed, err := box.wrap(bash, []string{"-c", script}, tmpDir, runAs)
		if err != nil {
			t.Fatal(err)
		}
		defer boxed.release()
		args := boxed.args
		// 关掉 Chrome 沙箱的几层会补 --no-sandbox；bash 不认，去掉。
		if args[len(args)-1] == "--no-sandbox" {
			args = args[:len(args)-1]
		}
		cmd := exec.Command(boxed.program, args...)
		if runAs != nil {
			runAs.Apply(cmd)
		}
		cmd.Env = boxed.environment(append(os.Environ(), env...))
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	hostFile := "/tmp/diana-outer-sandbox-" + strconv.Itoa(os.Getpid())
	t.Cleanup(func() { _ = os.Remove(hostFile) })
	connect := func(addr string) string {
		_, p, _ := net.SplitHostPort(addr)
		return `exec 3<>/dev/tcp/127.0.0.1/` + p + ` && read -r line <&3 && [ "$line" = ok ]`
	}

	type check struct {
		name  string
		allow bool
		err   error
		// after 是在外面再核对一遍的结果：bubblewrap 里有的写入「成功」了，其实只落在
		// 盒子自己的 tmpfs 上。
		after func() bool
	}
	cases := []check{
		{name: "读自己的目录", allow: true, err: run(cat + " " + ownFile)},
		{name: "写自己的目录", allow: true, err: run("echo x > " + filepath.Join(profileRoot, "new")), after: func() bool { return exists(filepath.Join(profileRoot, "new")) }},
		{name: "写自己的临时目录", allow: true, err: run("echo x > " + filepath.Join(tmpDir, "new")), after: func() bool { return exists(filepath.Join(tmpDir, "new")) }},
		{name: "读家目录", allow: false, err: run(cat + " " + homeSecret)},
		{name: "列家目录", allow: false, err: run(`[ -n "$(echo ` + homeDir + `/*)" ] && [ "$(echo ` + homeDir + `/*)" != "` + homeDir + `/*" ]`)},
		{name: "读 Diana 数据目录里的 diana.db", allow: false, err: run(cat + " " + dataSecret)},
		{name: "写到外面的系统位置", allow: false, err: run("echo x > " + hostFile + " && false"), after: func() bool { return !exists(hostFile) }},
		{name: "写系统目录", allow: false, err: run("echo x > /etc/diana-outer-sandbox")},
		{name: "连代理", allow: true, err: run(connect(proxy))},
		{name: "执行程序目录里的程序", allow: true, err: run(cat + " " + ownFile + " >/dev/null")},
		{name: "执行系统程序", allow: false, err: run("/usr/bin/true || /bin/true")},
		{name: "执行 /bin/sh", allow: false, err: run("/bin/sh -c true")},
		{name: "带进 HOME", allow: true, err: run(`[ -n "$HOME" ]`, "HOME="+profileRoot)},
		{name: "带进令牌环境变量", allow: false, err: run(`[ -n "$DIANA_TEST_SECRET" ]`, "DIANA_TEST_SECRET=leak")},
	}
	if tier != OuterSandboxLandlockFS {
		cases = append(cases, check{name: "连本机别的端口", allow: false, err: run(connect(other))})
	} else {
		t.Logf("Landlock 第 %d 版管不了网络，跳过「连本机别的端口」", landlockABI())
	}
	if tier == OuterSandboxBubblewrap {
		cases = append(cases, check{name: "连外网", allow: false, err: run(`exec 3<>/dev/tcp/1.1.1.1/53`)})
		if bwrap, _ := exec.LookPath("bwrap"); bubblewrapCanDisableUserns(bwrap) {
			// 对照：盒子外的 unshare 能建用户命名空间（requireBubblewrap 已经证明过）。
			cases = append(cases, check{name: "盒子里再建用户命名空间", allow: false, err: run(unshare + " --user true")})
		} else {
			t.Log("bwrap 不支持 --disable-userns，跳过「盒子里再建用户命名空间」")
		}
	}
	if landlockAvailable() {
		cases = append(cases, check{name: "执行写进自己目录的程序", allow: false, err: run(ownProgram + " " + ownFile)})
	} else {
		t.Log("内核没有 Landlock，跳过「执行写进自己目录的程序」")
	}
	for _, c := range cases {
		if c.allow && c.err != nil {
			t.Errorf("%s：应当放行，却失败了：%v", c.name, c.err)
		}
		if !c.allow && c.err == nil {
			t.Errorf("%s：应当拦住，却成功了", c.name)
		}
		if c.after != nil && !c.after() {
			t.Errorf("%s：外面核对不符", c.name)
		}
	}
}

// 走一遍完整的 Manager.launch：扮成 Chrome 的测试程序在外层里起调试端口，Diana 连得上；
// 令牌环境变量带不进去，读不到数据目录。root 跑测试时（CI 用 sudo 跑一遍）再验证换成
// diana 用户启动、各人目录交给它、小助手复制到它够得着的地方。
func TestOuterSandboxManagerLaunchLinux(t *testing.T) {
	for _, tier := range []string{OuterSandboxBubblewrap, OuterSandboxLandlock} {
		t.Run(tier, func(t *testing.T) {
			requireTier(t, tier)
			if tier != OuterSandboxBubblewrap {
				tier = landlockTier()
			}
			runManagerLaunch(t, tier)
		})
	}
}

func runManagerLaunch(t *testing.T, tier string) {
	account := testAccount(t)
	setOuterLevelForTest(t, tier)
	t.Setenv("DIANA_TEST_SECRET", "leak")
	programDir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	chrome := filepath.Join(programDir, "chrome")
	copyFile(t, self, chrome)
	dataDir := t.TempDir()
	dataSecret := filepath.Join(dataDir, "diana.db")
	writeFile(t, dataSecret, "data-secret")
	if account != nil {
		// root 的数据目录 diana 进不去：浏览器目录应当挪到它自己的目录下。
		if err := os.Chmod(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{programDir, filepath.Dir(programDir)} {
			_ = os.Chmod(dir, 0o755)
		}
	}
	pool := NewSandboxSessionPool(dataDir, func() string { return chrome })
	if account != nil && strings.HasPrefix(pool.root, dataDir) {
		t.Fatalf("root 运行时浏览器目录还在 diana 进不去的数据目录里：%s", pool.root)
	}
	session := pool.NewSandboxRequest("bot", "qq", "alice")
	profileDir := session.dataDir

	proxy := listenReply(t)
	box, err := newOuterSandbox(dataDir, profileDir, "http://"+proxy)
	if err != nil || box == nil {
		t.Fatalf("newOuterSandbox = %v, %v", box, err)
	}
	m := New(context.Background(), nil, profileDir)
	m.outer = box
	m.settings.Enabled = true
	m.settings.Executable = chrome
	m.extraArgs = []string{fakeChromeArg}
	// 外层里的「Chrome」试读数据目录里的 diana.db，结果在 /json/version 里交回来。
	t.Setenv("LC_DIANA_PROBE", dataSecret)
	bot := m.Bot("personal")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := bot.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bot.Stop()
	endpoint := bot.CDPURL()
	if tier == OuterSandboxBubblewrap && strings.HasSuffix(endpoint, ":"+strconv.Itoa(outerInnerDebugPort)) {
		t.Fatalf("调试地址没换成盒子外的转发：%s", endpoint)
	}
	response, err := http.Get(endpoint + "/json/version")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	text := string(body)
	if !strings.Contains(text, `"webSocketDebuggerUrl":"ws://`+strings.TrimPrefix(endpoint, "http://")) {
		t.Fatalf("经转发拿到的 /json/version 不对：%s", text)
	}
	if strings.Contains(text, "leak") {
		t.Fatalf("令牌环境变量带进了外层：%s", text)
	}
	if !strings.Contains(text, `"home":"`+filepath.Join(profileDir, "browser-box", "profiles", "personal")) {
		t.Fatalf("外层里的 HOME 不是浏览器自己的目录：%s", text)
	}
	// 对照：自己的程序文件读得到。
	if !strings.Contains(text, `"probe_readable":false`) || !strings.Contains(text, `"own_readable":true`) {
		t.Fatalf("外层里的 Chrome 读得到数据目录，或者读不到自己的程序：%s", text)
	}
	if account != nil {
		if !strings.Contains(text, `"uid":`+strconv.Itoa(account.UID)) {
			t.Fatalf("root 运行时外层里不是 diana 用户：%s", text)
		}
		if !ownedBy(profileDir, account.UID, account.GID) {
			t.Fatalf("各人的目录没交给 diana 用户：%s", profileDir)
		}
		if !account.CanReach(self) && !exists(filepath.Join(account.Home, "outer-box-helper")) {
			t.Fatal("diana 用户够不着 Diana 程序，小助手却没复制到它的目录")
		}
	}
	bot.Stop()
	if tier != OuterSandboxBubblewrap {
		return
	}
	// bubblewrap 的转发跟着进程走：进程退出后关掉。
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := http.Get(endpoint + "/json/version"); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("浏览器停了，调试端口转发还开着")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 试跑能用的那一层这次起不来（bwrap 不见了）时照旧报错，不悄悄降级。
func TestOuterSandboxFailsClosedWithoutBubblewrap(t *testing.T) {
	setOuterLevelForTest(t, OuterSandboxBubblewrap)
	t.Setenv("PATH", t.TempDir())
	box, err := newOuterSandbox(t.TempDir(), t.TempDir(), "http://127.0.0.1:1")
	if err != nil || box == nil {
		t.Fatalf("newOuterSandbox = %v, %v", box, err)
	}
	if _, err := box.wrap("/bin/sh", nil, t.TempDir(), nil); !errors.Is(err, errOuterSandboxUnavailable) {
		t.Fatalf("没有 bwrap 时 wrap 应当失败，得到 %v", err)
	}
}

// root 降不到 diana 用户时不启动：外层里的 uid 0 读得到只给 root 的文件。
func TestOuterSandboxRefusesRootWithoutAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("要 root 跑")
	}
	t.Cleanup(browseruser.SetLookupForTest(browseruser.Account{}, false, "没有 useradd"))
	for _, tier := range []string{OuterSandboxBubblewrap, OuterSandboxLandlock} {
		setOuterLevelForTest(t, tier)
		box, err := newOuterSandbox(t.TempDir(), t.TempDir(), "http://127.0.0.1:1")
		if err != nil || box == nil {
			t.Fatalf("newOuterSandbox = %v, %v", box, err)
		}
		if _, err := box.wrap("/bin/sh", nil, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "没有 useradd") {
			t.Fatalf("%s：root 没有降权账号时 wrap 应当失败，得到 %v", tier, err)
		}
	}
}

// Landlock 的规则只放开这个浏览器自己的目录、Chrome 程序和系统运行库，数据目录和家目录
// 都不在里面；不管网络时不带代理端口。
func TestLandlockSpecLayout(t *testing.T) {
	spec := landlockSpecFor("/usr/lib/chromium/chromium", []string{"/app/data/sandbox-browsers/alice", "/tmp/dbx-1"}, 4242)
	all := strings.Join(append(append(append(append([]string(nil), spec.Read...), spec.Devices...), spec.Write...), spec.Exec...), " ")
	for _, banned := range []string{"/app/data ", "/home", "/root", "/app "} {
		if strings.Contains(all+" ", banned) {
			t.Errorf("规则里不该有 %q：%s", banned, all)
		}
	}
	if !slices.Contains(spec.Write, "/app/data/sandbox-browsers/alice") || !slices.Contains(spec.Write, "/tmp/dbx-1") || slices.Contains(spec.Write, "/tmp") {
		t.Errorf("可写目录不对：%q", spec.Write)
	}
	if spec.Exec[0] != "/usr/lib/chromium" || spec.ProxyPort != 4242 {
		t.Errorf("执行目录或代理端口不对：%+v", spec)
	}
	if landlockFSRights(1) != 0x1fff || landlockFSRights(5)&unix.LANDLOCK_ACCESS_FS_IOCTL_DEV == 0 {
		t.Errorf("各版本的文件权限不对：%#x %#x", landlockFSRights(1), landlockFSRights(5))
	}
}

// bwrap 自己起不来（用户命名空间被禁）时报一句看得懂的话，不触发 Chrome 沙箱的降级重试。
func TestOuterLaunchErrorExplainsBubblewrapFailure(t *testing.T) {
	reason := outerLaunchError("bwrap: setting up uid map: Permission denied\n")
	if !strings.Contains(reason, "用户命名空间") || !strings.Contains(reason, "Permission denied") {
		t.Fatalf("reason = %q", reason)
	}
	if outerLaunchError("[123:FATAL] something else") != "" {
		t.Fatal("不是 bwrap 的报错不该改写")
	}
}

func TestBubblewrapArgsLayout(t *testing.T) {
	args := strings.Join(bubblewrapArgs("/opt/google/chrome", "/srv/diana", []string{"/data/sandbox-browsers/alice", "/tmp/dbx-1"}), " ")
	for _, want := range []string{"--unshare-user", "--unshare-net", "--unshare-pid", "--die-with-parent", "--new-session", "--cap-drop ALL",
		"--tmpfs /tmp", "--ro-bind /opt/google/chrome /opt/google/chrome", "--ro-bind /srv/diana " + outerHelperInBox,
		"--bind /data/sandbox-browsers/alice /data/sandbox-browsers/alice", "--bind /tmp/dbx-1 /tmp/dbx-1"} {
		if !strings.Contains(args, want) {
			t.Errorf("bwrap 参数缺 %q：%s", want, args)
		}
	}
	// 自己的目录挂在 /tmp 的 tmpfs 之后，否则会被盖住。
	if strings.Index(args, "--tmpfs /tmp ") > strings.Index(args, "--bind /tmp/dbx-1") {
		t.Errorf("临时目录挂在 tmpfs 之前，会被盖住：%s", args)
	}
	if _, err := os.Stat("/usr/bin"); err == nil && !strings.Contains(args, "--tmpfs /usr/bin") {
		t.Errorf("/usr/bin 没盖住：%s", args)
	}
	// Chrome 程序目录在被盖住的目录里时不能盖。
	if inside := strings.Join(bubblewrapArgs("/usr/bin", "/srv/diana", nil), " "); strings.Contains(inside, "--tmpfs /usr/bin") {
		t.Errorf("Chrome 程序目录被盖住了：%s", inside)
	}
	if strings.Contains(args, "--ro-bind / /") || strings.Contains(args, " /home") {
		t.Errorf("盒子里不该挂根目录或家目录：%s", args)
	}
}

func TestInnerChromeArgsPinDebugPortAndDisableChromeSandbox(t *testing.T) {
	args := innerChromeArgs([]string{"--remote-debugging-port=0", "--headless=new"})
	if args[0] != "--remote-debugging-port="+strconv.Itoa(outerInnerDebugPort) || args[len(args)-1] != "--no-sandbox" {
		t.Fatalf("args = %q", args)
	}
	if got := innerChromeArgs([]string{"--no-sandbox"}); len(got) != 1 {
		t.Fatalf("重复补了 --no-sandbox：%q", got)
	}
}

func TestOuterEnvironmentDropsSecrets(t *testing.T) {
	env := outerEnvironment([]string{"HOME=/p", "TMPDIR=/t", "LANG=zh_CN.UTF-8", "LC_ALL=C", "OPENAI_API_KEY=sk", "DIANA_TOKEN=x", "PATH=/usr/bin"})
	if got := strings.Join(env, " "); got != "HOME=/p TMPDIR=/t LANG=zh_CN.UTF-8 LC_ALL=C" {
		t.Fatalf("env = %s", got)
	}
}

func TestRealChromeBinaryLooksThroughLauncherScripts(t *testing.T) {
	dir := t.TempDir()
	elfProgram, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyFile(t, elfProgram, filepath.Join(dir, "chrome"))
	script := filepath.Join(dir, "google-chrome")
	if err := os.WriteFile(script, []byte("#!/bin/bash\nexec -a \"$0\" \"$(dirname \"$0\")/chrome\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "google-chrome")
	if err := os.Symlink(script, link); err != nil {
		t.Fatal(err)
	}
	got, err := realChromeBinary(link)
	if err != nil || got != filepath.Join(dir, "chrome") {
		t.Fatalf("realChromeBinary = %q, %v", got, err)
	}
	lonely := filepath.Join(t.TempDir(), "chromium")
	if err := os.WriteFile(lonely, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := realChromeBinary(lonely); err == nil && !exists("/usr/lib/chromium/chromium") && !exists("/opt/google/chrome/chrome") {
		t.Fatal("找不到真正程序的启动脚本应当报错")
	}
}

func listenReply(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("ok\n"))
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// testAccount 在 root 跑测试时返回降权用的账号（DIANA_TEST_BROWSER_ACCOUNT 指定），
// 并让 browseruser.Lookup 返回它；普通用户跑时返回 nil。
func testAccount(t *testing.T) *browseruser.Account {
	t.Helper()
	if os.Geteuid() != 0 {
		return nil
	}
	name := os.Getenv("DIANA_TEST_BROWSER_ACCOUNT")
	if name == "" {
		t.Skip("root 跑这个测试要用 DIANA_TEST_BROWSER_ACCOUNT 指定降权用的账号")
	}
	found := lookupTestAccount(t, name)
	t.Cleanup(browseruser.SetLookupForTest(found, true, ""))
	return &found
}

func lookupTestAccount(t *testing.T, name string) browseruser.Account {
	t.Helper()
	out, err := exec.Command("id", "-u", name).Output()
	if err != nil {
		t.Fatalf("没有账号 %s：%v", name, err)
	}
	uid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	out, err = exec.Command("id", "-g", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	gid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	home, err := os.MkdirTemp("/tmp", "diana-browser-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return browseruser.Account{UID: uid, GID: gid, Home: home}
}

func ownedBy(path string, uid, gid int) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid && int(stat.Gid) == gid
}
