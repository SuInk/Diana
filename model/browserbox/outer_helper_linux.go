// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build linux

package browserbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// 盒子里的第一个进程是 Diana 自己的程序，以 outerHelperArg 启动：它在盒子的网络命名
// 空间里开两条转发（代理、调试端口），收紧执行权限，再把 Chrome 作为子进程拉起来，
// Chrome 退出它就带着同样的退出码退出。放在 init 里，Diana 主程序和测试程序都能当
// 小助手用。
func init() {
	if len(os.Args) >= 4 && os.Args[1] == outerHelperArg {
		os.Exit(runOuterHelper(os.Args[2], os.Args[3], os.Args[4:]))
	}
}

func runOuterHelper(rawSpec, program string, args []string) int {
	var spec outerHelperSpec
	if err := json.Unmarshal([]byte(rawSpec), &spec); err != nil {
		fmt.Fprintf(os.Stderr, "diana outer box: 看不懂启动参数：%v\n", err)
		return 125
	}
	proxy, err := net.Listen("tcp", spec.ProxyListen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diana outer box: 开代理转发失败：%v\n", err)
		return 125
	}
	_ = os.Remove(spec.CDPSocket)
	cdp, err := net.Listen("unix", spec.CDPSocket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "diana outer box: 开调试转发失败：%v\n", err)
		return 125
	}
	go func() {
		defer recoverGoroutinePanic("outerRelay")
		serveRelay(proxy, func() (net.Conn, error) { return net.Dial("unix", spec.ProxySocket) })
	}()
	go func() {
		defer recoverGoroutinePanic("outerRelay")
		serveRelay(cdp, func() (net.Conn, error) { return net.Dial("tcp", spec.CDPTarget) })
	}()

	// Landlock 和 no_new_privs 只落在调用它的那个线程上，子进程从 fork 它的线程继承。
	// 锁住线程，收紧之后在同一个线程上把 Chrome 拉起来。
	runtime.LockOSThread()
	if err := restrictExec(spec.ExecPaths); err != nil {
		if !errors.Is(err, errLandlockUnsupported) {
			fmt.Fprintf(os.Stderr, "diana outer box: 收紧执行权限失败：%v\n", err)
			return 125
		}
		fmt.Fprintln(os.Stderr, "diana outer box: 内核没有 Landlock，执行限制只靠盖住系统程序目录")
	}
	cmd := exec.Command(program, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "diana outer box: 启动 Chrome 失败：%v\n", err)
		return 126
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		defer recoverGoroutinePanic("outerHelperSignals")
		for sig := range signals {
			_ = cmd.Process.Signal(sig)
		}
	}()
	err = cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	if err != nil {
		return 125
	}
	return 0
}

var errLandlockUnsupported = errors.New("landlock unsupported")

// landlockRulesetAttr 和 landlockPathBeneathAttr 对应内核 ABI 1 的结构体；后者在内核里
// 是 packed（12 字节），Go 的结构体只在末尾多出填充，内核按长度读前 12 字节。
type landlockRulesetAttr struct{ handledAccessFS uint64 }

type landlockPathBeneathAttr struct {
	allowedAccess uint64
	parentFD      int32
}

// rawLandlockVersion 问内核支持的 Landlock ABI 版本；内核没编进或没启用时返回错误。
func rawLandlockVersion() (uintptr, uintptr, syscall.Errno) {
	return unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
}

// restrictExec 让当前线程（和之后从它 fork 出去的进程）只能执行 paths 下的程序。
func restrictExec(paths []string) error {
	abi, _, errno := rawLandlockVersion()
	if errno != 0 || int(abi) < 1 {
		return errLandlockUnsupported
	}
	attr := landlockRulesetAttr{handledAccessFS: unix.LANDLOCK_ACCESS_FS_EXECUTE}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	ruleset := int(fd)
	defer unix.Close(ruleset)
	for _, path := range paths {
		parent, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("打开 %s：%w", path, err)
		}
		rule := landlockPathBeneathAttr{allowedAccess: unix.LANDLOCK_ACCESS_FS_EXECUTE, parentFD: int32(parent)}
		_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
		_ = unix.Close(parent)
		if errno != 0 {
			return fmt.Errorf("landlock_add_rule %s: %w", path, errno)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}
