// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package browserbox

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// outerSandbox 把群友沙箱和个人浏览器的整个 Chrome 进程关进系统沙箱，照 Claude Code
// 的做法：文件只能读写它自己那份目录（读不到家目录和 Diana 的数据），网络只能连我们那个
// 只放行公网的代理，除了 Chrome 自己不许执行别的程序。
//
// macOS 不让已经在沙箱里的进程再开一层沙箱，所以外层一套上，Chrome 自带的网页进程
// 沙箱只能关掉（--no-sandbox）——Claude Code 在自己的沙箱里跑 Chromium 也是这么要求的。
// 最后一道墙放在外层：Chrome 被整个攻破也出不了这个盒子。
//
// 目前只有 macOS（Seatbelt）。Linux 的 bubblewrap 版本要把网络收进单独的命名空间、
// 再转发到代理，还没做；安卓（Termux）没有可用的系统沙箱。没有外层时照旧用 Chrome
// 自带的沙箱。
type outerSandbox struct {
	// dataRoot 是 Diana 的数据目录：整个读不到，只放开 profileRoot。
	dataRoot string
	// profileRoot 是这个浏览器自己的目录（profile、缓存、崩溃转储都在里面）。
	profileRoot string
	// proxy 是这个浏览器唯一能连的地址，形如 127.0.0.1:54321。
	proxy string
}

// errOuterSandboxUnavailable 表示这个平台本该有外层沙箱，却起不来（找不到 sandbox-exec）。
// 这时不交出浏览器，不悄悄退回没有外层的跑法。
var errOuterSandboxUnavailable = errors.New("系统沙箱不可用（找不到 sandbox-exec），不启动群友浏览器")

// OuterSandboxSupported 回答这个平台上群友浏览器有没有外层系统沙箱，给浏览器页显示用。
func OuterSandboxSupported() bool { return runtime.GOOS == "darwin" }

func newOuterSandbox(dataRoot, profileRoot, proxyURL string) (*outerSandbox, error) {
	if !OuterSandboxSupported() {
		return nil, nil
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("代理地址不对：%q", proxyURL)
	}
	if _, port, err := net.SplitHostPort(parsed.Host); err != nil || port == "" {
		return nil, fmt.Errorf("代理地址缺端口：%q", proxyURL)
	}
	return &outerSandbox{dataRoot: dataRoot, profileRoot: profileRoot, proxy: parsed.Host}, nil
}

// wrap 把「executable args...」改成在沙箱里启动，并给 Chrome 加上 --no-sandbox。
func (o *outerSandbox) wrap(executable string, args []string, tmpDir string) (string, []string, error) {
	if o == nil {
		return executable, args, nil
	}
	sandboxExec, err := exec.LookPath("sandbox-exec")
	if err != nil {
		return "", nil, errOuterSandboxUnavailable
	}
	profile, err := o.seatbeltProfile(executable, tmpDir)
	if err != nil {
		return "", nil, err
	}
	if !slices.Contains(args, "--no-sandbox") {
		args = append(args, "--no-sandbox")
	}
	wrapped := append([]string{"-p", profile, executable}, args...)
	return sandboxExec, wrapped, nil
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
