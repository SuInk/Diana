// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package browserbox

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/browseruser"
	"github.com/SuInk/diana/internal/termux"
)

// outerSandbox 把群友沙箱和个人浏览器的整个 Chrome 进程关进系统沙箱，照 Claude Code
// 的做法：文件只能读写它自己那份目录（读不到家目录和 Diana 的数据），网络只能连我们那个
// 只放行公网的代理，除了 Chrome 自己不许执行别的程序。
//
// 每个平台用它能用的最强一层，用不了就降一级（见 OuterSandboxLevel）：
//
//   - Seatbelt（macOS）和 bubblewrap（Linux）把 Chrome 整个关进盒子，Chrome 自带的网页
//     进程沙箱关掉（--no-sandbox）：macOS 不让已经在沙箱里的进程再开一层沙箱，Claude
//     Code 在自己的沙箱里跑 Chromium 也是这么要求的；bubblewrap 的盒子里不给 Chrome 再开
//     用户命名空间。最后一道墙放在外层。
//   - Landlock（Linux，bubblewrap 起不来时，比如 Docker）：Diana 给自己套上 Landlock
//     规则再 exec Chrome，文件和执行权限照样只放开自己那份；内核 6.7+ 时 TCP 只能连代理。
//     Chrome 自带的沙箱照开。
//   - 都没有（Windows、Termux、太老的内核）：只剩 Chrome 自带的沙箱、公网代理和禁下载。
type outerSandbox struct {
	// tier 是这次用的那一层（OuterSandbox* 常量之一，不会是 none）。
	tier string
	// dataRoot 是 Diana 的数据目录：整个读不到，只放开 profileRoot。
	dataRoot string
	// profileRoot 是这个浏览器自己的目录（profile、缓存、崩溃转储都在里面）。
	profileRoot string
	// proxy 是这个浏览器唯一能连的地址，形如 127.0.0.1:54321。
	proxy string
}

// 外层系统沙箱的几层，从强到弱。值直接给浏览器页显示用。
const (
	OuterSandboxSeatbelt   = "seatbelt"
	OuterSandboxBubblewrap = "bubblewrap"
	// OuterSandboxLandlock 是 Landlock 管住文件、执行和 TCP 连接（ABI 4+，内核 6.7+）。
	OuterSandboxLandlock = "landlock"
	// OuterSandboxLandlockFS 是 Landlock 只管得住文件和执行，网络只靠代理。
	OuterSandboxLandlockFS = "landlock-fs"
	OuterSandboxNone       = "none"
)

// boxedLaunch 是套上外层沙箱之后实际要启动的命令，以及它带出来的几样东西。
type boxedLaunch struct {
	program string
	args    []string
	// endpoint 把 Chrome 自己报出的调试地址换成 Diana 在盒子外连得到的地址。Linux 上
	// Chrome 在单独的网络命名空间里，调试端口要经转发才出得来。
	endpoint func(string) string
	// env 过滤交给盒子里的环境变量。
	env func([]string) []string
	// close 收掉为这次启动开的转发，进程退出或起不来时调用。
	close func()
}

func (l boxedLaunch) cdpEndpoint(httpURL string) string {
	if l.endpoint == nil {
		return httpURL
	}
	return l.endpoint(httpURL)
}

func (l boxedLaunch) environment(env []string) []string {
	if l.env == nil {
		return env
	}
	return l.env(env)
}

func (l boxedLaunch) release() {
	if l.close != nil {
		l.close()
	}
}

// errOuterSandboxUnavailable 表示试跑时能用的那一层这次起不来（sandbox-exec 或 bwrap
// 不见了）。这时照旧报错，不悄悄降到更弱的一层。
var errOuterSandboxUnavailable = errors.New(outerSandboxUnavailableMessage)

var outerLevel struct {
	sync.Once
	tier   string
	reason string
}

// outerLevelOverride 给测试固定层级。
var outerLevelOverride func() string

// WarmOuterSandbox 在 Diana 启动时就在后台试跑一次，决定群友和个人浏览器用哪一层。
func WarmOuterSandbox() {
	go func() {
		defer recoverGoroutinePanic("warmOuterSandbox")
		OuterSandboxLevel()
	}()
}

// OuterSandboxLevel 返回这台机器上群友和个人浏览器实际用的那一层：按平台从强到弱逐层
// 真跑一次，第一层跑得通的就是。结果在进程里缓存：这是宿主的属性，不会中途变化。
func OuterSandboxLevel() string {
	if outerLevelOverride != nil {
		return outerLevelOverride()
	}
	outerLevel.Do(func() {
		outerLevel.tier, outerLevel.reason = probeOuterSandbox()
		if outerLevel.reason != "" {
			log.Printf("INFO 群友和个人浏览器的系统沙箱：%s（%s）", outerLevel.tier, outerLevel.reason)
		} else {
			log.Printf("INFO 群友和个人浏览器的系统沙箱：%s", outerLevel.tier)
		}
	})
	return outerLevel.tier
}

// probeOuterSandbox 按平台从强到弱试跑，返回能用的那一层，以及更强的几层为什么用不了。
func probeOuterSandbox() (string, string) {
	switch {
	case runtime.GOOS == "darwin":
		if err := probeSeatbelt(); err != nil {
			return OuterSandboxNone, "sandbox-exec 跑不起来：" + err.Error()
		}
		return OuterSandboxSeatbelt, ""
	case runtime.GOOS == "linux" && termux.Detected():
		return OuterSandboxNone, "Termux 没有可用的系统沙箱"
	case runtime.GOOS == "linux":
		return probeLinuxOuterSandbox()
	}
	return OuterSandboxNone, runtime.GOOS + " 上没有系统沙箱"
}

func probeSeatbelt() error {
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, sandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true").Run()
}

// newOuterSandbox 按这台机器的层级给一个浏览器配外层沙箱；没有可用的一层时返回 nil，
// 只用 Chrome 自带的沙箱。
func newOuterSandbox(dataRoot, profileRoot, proxyURL string) (*outerSandbox, error) {
	tier := OuterSandboxLevel()
	if tier == OuterSandboxNone || tier == "" {
		return nil, nil
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("代理地址不对：%q", proxyURL)
	}
	if _, port, err := net.SplitHostPort(parsed.Host); err != nil || port == "" {
		return nil, fmt.Errorf("代理地址缺端口：%q", proxyURL)
	}
	return &outerSandbox{tier: tier, dataRoot: dataRoot, profileRoot: profileRoot, proxy: parsed.Host}, nil
}

// disablesChromeSandbox 表示这一层把 Chrome 自带的沙箱关掉了（--no-sandbox）。这时
// Chrome 沙箱起不来的「自动」降级没有意义，也不能因此把主人浏览器的档位一起拉下来。
func (o *outerSandbox) disablesChromeSandbox() bool {
	return o != nil && (o.tier == OuterSandboxSeatbelt || o.tier == OuterSandboxBubblewrap)
}

// wrap 把「executable args...」改成在沙箱里启动。runAs 非空时以这个账号启动（root
// 运行时降到 diana 用户，见 Manager.launch）。
func (o *outerSandbox) wrap(executable string, args []string, tmpDir string, runAs *browseruser.Account) (boxedLaunch, error) {
	if o == nil {
		return boxedLaunch{program: executable, args: args}, nil
	}
	switch o.tier {
	case OuterSandboxBubblewrap:
		return o.wrapBubblewrap(executable, args, tmpDir, runAs)
	case OuterSandboxLandlock, OuterSandboxLandlockFS:
		return o.wrapLandlock(executable, args, tmpDir, runAs)
	}
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		return boxedLaunch{}, errOuterSandboxUnavailable
	}
	profile, err := o.seatbeltProfile(executable, tmpDir)
	if err != nil {
		return boxedLaunch{}, err
	}
	wrapped := append([]string{"-p", profile, executable}, withNoSandbox(args)...)
	return boxedLaunch{program: sandboxExec, args: wrapped}, nil
}

func withNoSandbox(args []string) []string {
	if slices.Contains(args, "--no-sandbox") {
		return args
	}
	return append(args, "--no-sandbox")
}

// seatbeltProfile 生成这个浏览器的 Seatbelt 规则。Seatbelt 里后写的规则优先，所以先整片
// 拒绝，再逐个放开。路径一律先解析符号链接：/tmp 在 macOS 上是 /private/tmp，规则按真实
// 路径匹配。
func (o *outerSandbox) seatbeltProfile(executable, tmpDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("找不到家目录：%w", err)
	}
	real := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	program := real(chromeProgramRoot(executable))
	own := []string{real(o.profileRoot), real(tmpDir)}
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	// 写：只有系统给每个用户的临时目录和几个设备文件，外加下面放开的自己那份目录。
	b.WriteString("(deny file-write*)\n")
	b.WriteString(`(allow file-write* (subpath "/private/var/folders") (literal "/dev/null") (regex #"^/dev/(tty|fd/)"))` + "\n")
	// 家目录和 Diana 数据目录整个读写不了；写在上面那条之后，数据目录碰巧在临时目录
	// 里也照样拦住。
	fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s) (subpath %s))\n", sbString(real(home)), sbString(real(o.dataRoot)))
	// 只放开这个浏览器自己的目录。
	b.WriteString("(allow file-read* file-write*")
	for _, path := range own {
		fmt.Fprintf(&b, " (subpath %s)", sbString(path))
	}
	b.WriteString(")\n")
	// Chrome 打开 profile 前会逐级 lstat 路径；上面几级目录本身被拦了的话它会当这个
	// profile 不可用、退回家目录里的默认 profile。只放开这几级目录本身的元数据（不含
	// 目录内容）。
	b.WriteString("(allow file-read-metadata")
	for _, path := range ancestors(append(own, program)...) {
		fmt.Fprintf(&b, " (literal %s)", sbString(path))
	}
	b.WriteString(")\n")
	// Chrome 自己的程序文件（可能在数据目录或家目录里，比如下载的 Chrome for Testing）要读得到。
	fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", sbString(program))
	// 执行：只许 Chrome 自己和它的辅助进程。
	fmt.Fprintf(&b, "(deny process-exec)\n(allow process-exec (subpath %s))\n", sbString(program))
	// 网络：往外只能连代理。本地监听（调试端口）不受影响，Diana 从外面连进来。
	fmt.Fprintf(&b, "(deny network-outbound)\n(allow network-outbound (remote ip %s))\n", sbString(seatbeltRemote(o.proxy)))
	return b.String(), nil
}

// ancestors 列出这些路径的各级上级目录（去重，不含路径本身）。
func ancestors(paths ...string) []string {
	var out []string
	for _, path := range paths {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if !slices.Contains(out, dir) {
				out = append(out, dir)
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return out
}

// chromeProgramRoot 是 Chrome 程序所在的整块目录：macOS 上是 .app 包（辅助进程都在
// 包里），其余情况是可执行文件所在的目录。
func chromeProgramRoot(executable string) string {
	if index := strings.Index(executable, ".app/"); index >= 0 {
		return executable[:index+len(".app")]
	}
	return filepath.Dir(executable)
}

// seatbeltRemote 把 127.0.0.1:PORT 写成 Seatbelt 认的 localhost:PORT（remote ip 只认
// localhost 或 *）。
func seatbeltRemote(hostport string) string {
	_, port, _ := net.SplitHostPort(hostport)
	return "localhost:" + port
}

func sbString(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}
