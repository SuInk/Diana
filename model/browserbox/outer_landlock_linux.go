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
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/SuInk/diana/internal/browseruser"
	"golang.org/x/sys/unix"
)

// Landlock 这一层给 bubblewrap 起不来的地方用（Docker、限制了用户命名空间的宿主机）：
// 不建命名空间，Diana 以 landlockLauncherArg 启动自己，给自己套上 Landlock 规则，再
// exec 成 Chrome。规则随 exec 留在 Chrome 和它所有的子进程上，撤不掉。Chrome 自带的
// 沙箱照开。
const (
	landlockLauncherArg = "__diana-landlock"
	// landlockProbeArg 让试跑的进程套上规则后 exec 自己一次，证明套得上、套完还起得了程序。
	landlockProbeArg = "__diana-landlock-probe"
	// landlockRuleNetPort 是 LANDLOCK_RULE_NET_PORT（x/sys 里没有）。
	landlockRuleNetPort = 2
)

// landlockSpec 是交给启动器的规则。
type landlockSpec struct {
	// Read 只读：系统运行库、配置、字体缓存、/sys。
	Read []string `json:"read"`
	// Devices 可读写但不能建删文件：/dev 和 /proc（Chrome 自己的沙箱要写
	// /proc/self/uid_map，渲染进程要写 oom_score_adj）。
	Devices []string `json:"devices"`
	// Write 完全可写：这个浏览器自己的目录、临时目录、/dev/shm。
	Write []string `json:"write"`
	// Exec 唯一能执行的：Chrome 程序目录和它的 ELF 解释器。
	Exec []string `json:"exec"`
	// ProxyPort 非零时 TCP 只能连 127.0.0.1 的这个端口（ABI 4+）。
	ProxyPort int `json:"proxy_port"`
}

func (o *outerSandbox) wrapLandlock(executable string, args []string, tmpDir string, runAs *browseruser.Account) (boxedLaunch, error) {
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
	port := 0
	if o.tier == OuterSandboxLandlock {
		_, value, _ := net.SplitHostPort(o.proxy)
		port, _ = strconv.Atoi(value)
	}
	spec, err := json.Marshal(landlockSpecFor(chrome, []string{o.profileRoot, tmpDir}, port))
	if err != nil {
		return boxedLaunch{}, err
	}
	launch := append([]string{landlockLauncherArg, string(spec), chrome}, args...)
	return boxedLaunch{program: helper, args: launch, env: outerEnvironment}, nil
}

// landlockSpecFor 按 Chrome 程序和这个浏览器自己的目录生成规则。没列出来的路径（家目录、
// Diana 数据目录、/app、/opt、/srv……）一律读写不了。
func landlockSpecFor(chrome string, own []string, proxyPort int) landlockSpec {
	programDir := filepath.Dir(chrome)
	spec := landlockSpec{
		Read:      []string{"/usr", "/etc", "/lib", "/lib64", "/lib32", "/libx32", "/var/cache/fontconfig", "/sys", "/tmp/.X11-unix", programDir},
		Devices:   []string{"/dev", "/proc"},
		Write:     append(append([]string(nil), own...), "/dev/shm"),
		Exec:      []string{programDir},
		ProxyPort: proxyPort,
	}
	if interp := elfInterpreter(chrome); interp != "" {
		spec.Exec = append(spec.Exec, interp)
	}
	return spec
}

// runLandlockLauncher 套上规则后 exec 成 program；只有出错才返回。
func runLandlockLauncher(rawSpec, program string, args []string) int {
	var spec landlockSpec
	if err := json.Unmarshal([]byte(rawSpec), &spec); err != nil {
		fmt.Fprintf(os.Stderr, "diana landlock: 看不懂启动参数：%v\n", err)
		return 125
	}
	// Landlock 落在调用它的线程上，execve 之后新程序继承的正是这个线程的身份。
	runtime.LockOSThread()
	if _, err := applyLandlock(spec); err != nil {
		fmt.Fprintf(os.Stderr, "diana landlock: 套不上 Landlock 规则：%v\n", err)
		return 125
	}
	err := syscall.Exec(program, append([]string{program}, args...), os.Environ())
	fmt.Fprintf(os.Stderr, "diana landlock: 启动 %s 失败：%v\n", program, err)
	return 126
}

// runLandlockProbe 是试跑：按自己所在目录当「Chrome 程序目录」套上同样形状的规则，
// 打出 ABI 版本，再 exec 自己一次（outerProbeArg 直接退出 0）。
func runLandlockProbe(tmpDir string) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	spec := landlockSpecFor(self, []string{tmpDir}, 1)
	runtime.LockOSThread()
	abi, err := applyLandlock(spec)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("abi=%d\n", abi)
	err = syscall.Exec(self, []string{self, outerProbeArg}, nil)
	fmt.Fprintln(os.Stderr, err)
	return 1
}

// landlockRulesetAttrV6 依次是 handled_access_fs、handled_access_net、scoped；按 ABI
// 只把内核认的前几个字段的长度传进去。
type landlockRulesetAttrV6 struct {
	handledAccessFS  uint64
	handledAccessNet uint64
	scoped           uint64
}

// landlockNetPortAttr 对应内核的 landlock_net_port_attr（packed，16 字节）。
type landlockNetPortAttr struct {
	allowedAccess uint64
	port          uint64
}

// landlockFSRights 是这个 ABI 版本认的全部文件权限。
func landlockFSRights(abi int) uint64 {
	rights := uint64(unix.LANDLOCK_ACCESS_FS_REFER - 1) // ABI 1 的 13 项
	if abi >= 2 {
		rights |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		rights |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		rights |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return rights
}

const landlockFileRights = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

// applyLandlock 把 spec 套到当前线程上（之后 exec 或 fork 出去的进程都带着），返回 ABI 版本。
func applyLandlock(spec landlockSpec) (int, error) {
	version, _, errno := rawLandlockVersion()
	abi := int(version)
	if errno != 0 || abi < 1 {
		return 0, errLandlockUnsupported
	}
	handled := landlockFSRights(abi)
	attr := landlockRulesetAttrV6{handledAccessFS: handled}
	size := unsafe.Sizeof(attr.handledAccessFS)
	restrictNet := spec.ProxyPort > 0 && abi >= 4
	if restrictNet {
		attr.handledAccessNet = unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		size = 2 * size
	}
	if abi >= 6 {
		// 连不上盒子外的抽象 unix socket，也发不了信号给盒子外的进程。
		attr.scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
		size = unsafe.Sizeof(attr)
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if errno != 0 {
		return 0, fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	ruleset := int(fd)
	defer unix.Close(ruleset)
	read := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	groups := []struct {
		paths  []string
		rights uint64
	}{
		{spec.Read, read},
		{spec.Devices, read | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV},
		{spec.Write, handled &^ unix.LANDLOCK_ACCESS_FS_EXECUTE},
		{spec.Exec, read | unix.LANDLOCK_ACCESS_FS_EXECUTE},
	}
	for _, group := range groups {
		for _, path := range group.paths {
			if err := addLandlockPathRule(ruleset, path, group.rights&handled); err != nil {
				return 0, err
			}
		}
	}
	if restrictNet {
		rule := landlockNetPortAttr{allowedAccess: unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, port: uint64(spec.ProxyPort)}
		if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), landlockRuleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
			return 0, fmt.Errorf("landlock_add_rule 代理端口: %w", errno)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return 0, fmt.Errorf("no_new_privs: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return 0, fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return abi, nil
}

// addLandlockPathRule 放开 path 下的 rights；路径不存在就跳过。对文件只能给文件类权限。
func addLandlockPathRule(ruleset int, path string, rights uint64) error {
	parent, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("打开 %s：%w", path, err)
	}
	defer unix.Close(parent)
	var stat unix.Stat_t
	if err := unix.Fstat(parent, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		rights &= landlockFileRights
	}
	rule := landlockPathBeneathAttr{allowedAccess: rights, parentFD: int32(parent)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, errno)
	}
	return nil
}
