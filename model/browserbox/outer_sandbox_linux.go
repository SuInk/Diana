// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build linux

package browserbox

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/browseruser"
	"github.com/SuInk/diana/model/agent"
)

const outerSandboxUnavailableMessage = "系统沙箱不可用（找不到 bubblewrap，也就是 bwrap 命令），不启动群友浏览器；装上 bubblewrap 后重试"

const (
	// outerHelperArg 让 Diana 自己的程序在盒子里当转发小助手（见 outer_helper_linux.go）。
	outerHelperArg = "__diana-outer-box"
	// outerProbeArg 是试跑用的：小助手进得来就直接退出 0。
	outerProbeArg = "__diana-outer-box-probe"
	// outerHelperInBox 是小助手在盒子里的路径：单独挂这一个文件，不暴露它在外面的位置。
	outerHelperInBox = "/run/diana-box/helper"
	// outerInnerDebugPort 是 Chrome 在盒子里的调试端口。盒子有自己的网络命名空间，
	// 固定端口不会和外面撞。
	outerInnerDebugPort = 9222
)

// outerHelperSpec 是交给盒子里小助手的转发和执行规则。
type outerHelperSpec struct {
	// ProxyListen 是盒子里 Chrome 连的代理地址，和盒子外真代理同一个地址，这样
	// --proxy-server 参数不用改。
	ProxyListen string `json:"proxy_listen"`
	// ProxySocket 是 Diana 在盒子外开的 unix socket，接到真代理上。
	ProxySocket string `json:"proxy_socket"`
	// CDPSocket 由小助手在盒子里开，转到盒子里 Chrome 的调试端口。
	CDPSocket string `json:"cdp_socket"`
	CDPTarget string `json:"cdp_target"`
	// ExecPaths 是唯一允许执行的路径（Chrome 程序目录和它的 ELF 解释器），用 Landlock 落实。
	ExecPaths []string `json:"exec_paths"`
}

// wrapBubblewrap 用 bubblewrap 把 Chrome 关进盒子：
//
//   - 文件：盒子的根是空的 tmpfs，只挂进系统运行库（/usr、/etc、/lib*，只读）、Chrome
//     程序目录（只读），以及这个浏览器自己的 profile 和临时目录（可写）。家目录和 Diana
//     数据目录根本不在盒子里。
//   - 网络：单独的网络命名空间，里面只有 lo。代理和调试端口都经 unix socket 由盒子里的
//     小助手转发，盒子里连本机别的端口只会被拒绝。
//   - 执行：/usr/bin 这类目录用空 tmpfs 盖住；内核支持 Landlock 时再把执行权限收到
//     Chrome 程序目录。
func (o *outerSandbox) wrapBubblewrap(executable string, args []string, tmpDir string, runAs *browseruser.Account) (boxedLaunch, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return boxedLaunch{}, errOuterSandboxUnavailable
	}
	if err := refuseRootWithoutAccount(runAs); err != nil {
		return boxedLaunch{}, err
	}
	chrome, err := realChromeBinary(executable)
	if err != nil {
		return boxedLaunch{}, err
	}
	helper, err := outerHelperBinary(runAs)
	if err != nil {
		return boxedLaunch{}, err
	}
	programDir := filepath.Dir(chrome)
	execPaths := []string{programDir}
	if interp := elfInterpreter(chrome); interp != "" {
		execPaths = append(execPaths, interp)
	}
	relays, err := startOuterRelays(tmpDir, o.proxy, runAs)
	if err != nil {
		return boxedLaunch{}, err
	}
	spec, err := json.Marshal(outerHelperSpec{
		ProxyListen: o.proxy,
		ProxySocket: relays.proxySocket,
		CDPSocket:   relays.cdpSocket,
		CDPTarget:   net.JoinHostPort("127.0.0.1", strconv.Itoa(outerInnerDebugPort)),
		ExecPaths:   execPaths,
	})
	if err != nil {
		relays.close()
		return boxedLaunch{}, err
	}
	boxArgs := bubblewrapArgs(programDir, helper, []string{o.profileRoot, tmpDir})
	if bubblewrapCanDisableUserns(bwrap) {
		// 盒子里不许再建用户命名空间：Chrome 带 --no-sandbox 用不着，被攻破后却能借它
		// 摸到一大片本来够不着的内核接口。
		boxArgs = append([]string{"--disable-userns"}, boxArgs...)
	}
	boxArgs = append(boxArgs, "--", outerHelperInBox, outerHelperArg, string(spec), chrome)
	boxArgs = append(boxArgs, innerChromeArgs(args)...)
	return boxedLaunch{program: bwrap, args: boxArgs, endpoint: relays.endpoint, env: outerEnvironment, close: relays.close}, nil
}

var disableUserns struct {
	sync.Once
	ok bool
}

// bubblewrapCanDisableUserns 看 bwrap 认不认 --disable-userns（0.8.0 起有）。
func bubblewrapCanDisableUserns(bwrap string) bool {
	disableUserns.Do(func() {
		out, _ := exec.Command(bwrap, "--help").CombinedOutput()
		disableUserns.ok = bytes.Contains(out, []byte("--disable-userns"))
	})
	return disableUserns.ok
}

// refuseRootWithoutAccount：root 降不到 diana 用户时，外层里的 Chrome 还是 uid 0，/etc 里
// 只给 root 读的文件（/etc/shadow 之类）照样读得到。不交出这个浏览器。
func refuseRootWithoutAccount(runAs *browseruser.Account) error {
	if runAs != nil || os.Geteuid() != 0 {
		return nil
	}
	reason := browseruser.Reason()
	if reason == "" {
		reason = "Chrome 程序在 " + browseruser.Name + " 用户进不去的目录里"
	}
	return fmt.Errorf("以 root 运行，没法降到 %s 用户启动群友浏览器（%s），不启动", browseruser.Name, reason)
}

// probeLinuxOuterSandbox 先试 bubblewrap，再试 Landlock，都按真实启动的形状跑一次：
// 用同一套挂载参数和同一个小助手（root 时同样降到 diana 用户）。
func probeLinuxOuterSandbox() (string, string) {
	var runAs *browseruser.Account
	if account, ok := agent.BrowserRootAccount(); ok {
		runAs = &account
	} else if os.Geteuid() == 0 {
		return OuterSandboxNone, "以 root 运行又没法降到 " + browseruser.Name + " 用户"
	}
	helper, err := outerHelperBinary(runAs)
	if err != nil {
		return OuterSandboxNone, err.Error()
	}
	tmpDir, err := shortTempDir()
	if err != nil {
		return OuterSandboxNone, err.Error()
	}
	defer os.RemoveAll(tmpDir)
	if runAs != nil {
		if err := runAs.Own(tmpDir); err != nil {
			return OuterSandboxNone, err.Error()
		}
	}
	run := func(name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = tmpDir
		if runAs != nil {
			runAs.Apply(cmd)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return out, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
	var reasons []string
	if bwrap, err := exec.LookPath("bwrap"); err != nil {
		reasons = append(reasons, "没有 bubblewrap")
	} else {
		args := bubblewrapArgs(filepath.Dir(helper), helper, []string{tmpDir})
		if bubblewrapCanDisableUserns(bwrap) {
			args = append([]string{"--disable-userns"}, args...)
		}
		args = append(args, "--", outerHelperInBox, outerProbeArg)
		if _, err := run(bwrap, args...); err == nil {
			return OuterSandboxBubblewrap, ""
		} else {
			reasons = append(reasons, "bubblewrap 起不来："+err.Error())
		}
	}
	out, err := run(helper, landlockProbeArg, tmpDir)
	if err != nil {
		reasons = append(reasons, "Landlock 套不上："+err.Error())
		return OuterSandboxNone, strings.Join(reasons, "；")
	}
	abi := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(string(out)), "abi=%d", &abi)
	if abi >= 4 {
		return OuterSandboxLandlock, strings.Join(reasons, "；")
	}
	reasons = append(reasons, fmt.Sprintf("内核的 Landlock 是第 %d 版，管不了网络（要第 4 版、内核 6.7+）", abi))
	return OuterSandboxLandlockFS, strings.Join(reasons, "；")
}

// outerMaskedExecDirs 是盖成空目录的程序目录：Landlock 不可用时，靠它让盒子里找不到
// shell 和常用工具。
var outerMaskedExecDirs = []string{"/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin", "/usr/games", "/usr/local/games", "/usr/libexec"}

// bubblewrapArgs 生成 bwrap 的命名空间和挂载参数（不含最后要执行的命令）。
func bubblewrapArgs(programDir, helper string, writable []string) []string {
	args := []string{
		"--unshare-user",
		"--unshare-ipc",
		"--unshare-pid",
		"--unshare-net",
		"--unshare-uts",
		"--unshare-cgroup-try",
		"--die-with-parent",
		"--new-session",
		"--cap-drop", "ALL",
	}
	// 系统运行库只读挂进来。合并了 /usr 的发行版上 /bin、/lib 是指向 usr 的符号链接，
	// 照样建成链接；/bin、/sbin 是真目录时（老发行版）不挂，里面只有 shell 和工具。
	for _, path := range []string{"/usr", "/etc", "/lib", "/lib64", "/lib32", "/libx32", "/bin", "/sbin"} {
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(path); err == nil {
				args = append(args, "--symlink", target, path)
			}
			continue
		}
		if path == "/bin" || path == "/sbin" {
			continue
		}
		args = append(args, "--ro-bind", path, path)
	}
	for _, dir := range outerMaskedExecDirs {
		if _, err := os.Stat(dir); err != nil || pathWithin(dir, programDir) {
			continue
		}
		args = append(args, "--tmpfs", dir)
	}
	args = append(args,
		"--ro-bind-try", "/var/cache/fontconfig", "/var/cache/fontconfig",
		"--ro-bind-try", "/sys/devices/system/cpu", "/sys/devices/system/cpu",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/dev/shm",
		"--tmpfs", "/tmp",
		"--ro-bind", programDir, programDir,
		"--ro-bind", helper, outerHelperInBox,
	)
	for _, path := range writable {
		args = append(args, "--bind", path, path)
	}
	return args
}

// pathWithin 判断 path 是不是 dir 本身或在它下面。
func pathWithin(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// innerChromeArgs 把调试端口固定成盒子里的端口，再补上 --no-sandbox（放在最后）。
func innerChromeArgs(args []string) []string {
	out := make([]string, 0, len(args)+1)
	for _, arg := range args {
		if strings.HasPrefix(arg, "--remote-debugging-port=") {
			arg = "--remote-debugging-port=" + strconv.Itoa(outerInnerDebugPort)
		}
		out = append(out, arg)
	}
	return withNoSandbox(out)
}

// outerEnvironment 只把 Chrome 用得上的几项环境变量带进盒子：Diana 自己的环境里常有
// API Key 和令牌，Chrome 被攻破时读得到自己的环境。
func outerEnvironment(env []string) []string {
	keep := map[string]bool{"HOME": true, "TMPDIR": true, "XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "LANG": true, "LANGUAGE": true, "TZ": true, "DISPLAY": true, "FONTCONFIG_FILE": true, "FONTCONFIG_PATH": true}
	out := make([]string, 0, len(keep))
	for _, value := range env {
		key, _, _ := strings.Cut(value, "=")
		if keep[key] || strings.HasPrefix(key, "LC_") {
			out = append(out, value)
		}
	}
	return out
}

// realChromeBinary 找到真正的 Chrome 程序。发行版的 /usr/bin/chromium、google-chrome
// 常是 shell 启动脚本，盒子里没有 shell，也不该放开整个 /usr/bin 的执行权限，所以
// 直接启动脚本最后会 exec 的那个程序。
func realChromeBinary(executable string) (string, error) {
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("找不到 Chrome 程序 %s：%w", executable, err)
	}
	if isELF(resolved) {
		return resolved, nil
	}
	dir := filepath.Dir(resolved)
	for _, candidate := range []string{
		filepath.Join(dir, "chrome"),
		filepath.Join(dir, "chromium"),
		"/usr/lib/chromium/chromium",
		"/usr/lib/chromium/chrome",
		"/usr/lib/chromium-browser/chromium-browser",
		"/usr/lib/chromium-browser/chrome",
		"/usr/lib64/chromium-browser/chromium-browser",
		"/usr/lib64/chromium/chromium",
		"/opt/google/chrome/chrome",
	} {
		if real, err := filepath.EvalSymlinks(candidate); err == nil && isELF(real) {
			return real, nil
		}
	}
	return "", fmt.Errorf("%s 是启动脚本，没找到它背后的 Chrome 程序，没法关进系统沙箱；请在浏览器设置里直接填 Chrome 程序的路径", executable)
}

func isELF(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	magic := make([]byte, 4)
	if _, err := io.ReadFull(file, magic); err != nil {
		return false
	}
	return bytes.Equal(magic, []byte(elf.ELFMAG))
}

// elfInterpreter 返回程序的动态链接器（PT_INTERP）。内核 exec 时要以执行方式打开它，
// Landlock 得放行它。
func elfInterpreter(path string) string {
	file, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(prog.Open())
		if err != nil {
			return ""
		}
		interp := strings.TrimRight(string(data), "\x00")
		if real, err := filepath.EvalSymlinks(interp); err == nil {
			return real
		}
		return interp
	}
	return ""
}

var outerHelperCopy sync.Mutex

// outerHelperBinary 是挂进盒子当小助手的 Diana 程序。root 运行时盒子以 diana 用户启动，
// 它多半进不去 Diana 程序所在的目录（常在 /root 下），就复制一份到它的家目录。
func outerHelperBinary(runAs *browseruser.Account) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("找不到 Diana 自己的程序：%w", err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if runAs == nil || runAs.CanReach(self) {
		return self, nil
	}
	outerHelperCopy.Lock()
	defer outerHelperCopy.Unlock()
	target := filepath.Join(runAs.Home, "outer-box-helper")
	source, err := os.Stat(self)
	if err != nil {
		return "", err
	}
	if current, err := os.Stat(target); err == nil && current.Size() == source.Size() && current.ModTime().Equal(source.ModTime()) {
		return target, nil
	}
	in, err := os.Open(self)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(runAs.Home, ".outer-box-helper-")
	if err != nil {
		return "", fmt.Errorf("复制系统沙箱小助手失败：%w", err)
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if err := errors.Join(copyErr, closeErr, os.Chmod(out.Name(), 0o755), os.Chtimes(out.Name(), source.ModTime(), source.ModTime())); err != nil {
		_ = os.Remove(out.Name())
		return "", fmt.Errorf("复制系统沙箱小助手失败：%w", err)
	}
	if err := os.Rename(out.Name(), target); err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	return target, nil
}

// outerRelays 是盒子外这一头的两条转发：
//   - proxySocket：盒子里的小助手连进来，Diana 接到真代理上。
//   - cdp：Diana 在 127.0.0.1 上开一个端口，连进来就接到盒子里小助手开的 cdpSocket。
type outerRelays struct {
	proxySocket string
	cdpSocket   string
	proxy       net.Listener
	cdp         net.Listener
	once        sync.Once
}

func startOuterRelays(tmpDir, proxyAddr string, runAs *browseruser.Account) (*outerRelays, error) {
	r := &outerRelays{proxySocket: filepath.Join(tmpDir, "proxy.sock"), cdpSocket: filepath.Join(tmpDir, "cdp.sock")}
	proxy, err := net.Listen("unix", r.proxySocket)
	if err != nil {
		return nil, fmt.Errorf("开系统沙箱的代理转发失败：%w", err)
	}
	// 连 unix socket 要对它有写权限：盒子以 diana 用户跑时把它交出去。
	if runAs != nil {
		if err := os.Lchown(r.proxySocket, runAs.UID, runAs.GID); err != nil {
			_ = proxy.Close()
			return nil, err
		}
	}
	cdp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = proxy.Close()
		return nil, fmt.Errorf("开系统沙箱的调试端口转发失败：%w", err)
	}
	r.proxy, r.cdp = proxy, cdp
	go func() {
		defer recoverGoroutinePanic("outerRelay")
		serveRelay(proxy, func() (net.Conn, error) { return net.Dial("tcp", proxyAddr) })
	}()
	go func() {
		defer recoverGoroutinePanic("outerRelay")
		serveRelay(cdp, func() (net.Conn, error) { return net.Dial("unix", r.cdpSocket) })
	}()
	return r, nil
}

func (r *outerRelays) endpoint(string) string { return "http://" + r.cdp.Addr().String() }

func (r *outerRelays) close() {
	r.once.Do(func() {
		_ = r.proxy.Close()
		_ = r.cdp.Close()
	})
}

// serveRelay 把 listener 上进来的每条连接接到 dial 出来的另一头，直到 listener 关掉。
func serveRelay(listener net.Listener, dial func() (net.Conn, error)) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer recoverGoroutinePanic("outerRelayConn")
			upstream, err := dial()
			if err != nil {
				_ = conn.Close()
				return
			}
			pipeConns(conn, upstream)
		}()
	}
}

// pipeConns 双向转发，一边读完就半关另一边的写，两边都完了再关。
func pipeConns(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go func() {
		defer recoverGoroutinePanic("outerRelayCopy")
		copyHalf(a, b)
	}()
	go func() {
		defer recoverGoroutinePanic("outerRelayCopy")
		copyHalf(b, a)
	}()
	<-done
	<-done
	_ = a.Close()
	_ = b.Close()
}

// outerLaunchError 把 bwrap 自己的报错翻成一句能照着查的话；不是 bwrap 的报错返回空串。
func outerLaunchError(diagnostics string) string {
	for _, line := range strings.Split(diagnostics, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "bwrap:") {
			continue
		}
		return "系统沙箱（bubblewrap）起不来，不启动群友浏览器：" + line +
			"。常见原因是内核、AppArmor 或容器的 seccomp 策略禁用了非特权用户命名空间（Ubuntu 23.10+ 要放开 kernel.apparmor_restrict_unprivileged_userns）"
	}
	return ""
}
