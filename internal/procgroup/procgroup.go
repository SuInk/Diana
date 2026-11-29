// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package procgroup 让一次性子进程在超时或取消时连同它派生的孙进程一起结束。
//
// exec.CommandContext 默认只杀直接子进程。yt-dlp 的独立版是 PyInstaller 打包的，
// 真正干活的是它再起的 Python 进程；yt-dlp 合并音视频又会起 ffmpeg；git fetch/clone
// 会起 git-remote-https 或 ssh；run_command 白名单里的 go、npm、make 更是一串子进程。
// 只杀父进程时，这些孙进程继续跑、继续占 CPU 和网络；它们还握着父进程的输出管道，
// 于是 Wait 要等它们全部退出才返回——超时名义上到了，调用方实际还挂着。
//
// 这里做两件事：子进程放进自己的进程组，ctx 结束时整组杀掉（Windows 用 taskkill /T
// 递归杀进程树）；WaitDelay 兜底，杀完以后管道最多再等几秒就强制关掉，Wait 一定返回。
package procgroup

import (
	"context"
	"os/exec"
	"time"
)

// DefaultWaitDelay 是杀掉进程组以后等输出管道收尾的上限。整组都被 SIGKILL 了，
// 正常几毫秒内就能读到 EOF；给几秒只是为了把最后一段诊断输出读完整。
const DefaultWaitDelay = 3 * time.Second

// CommandContext 等同 exec.CommandContext，外加 Configure。
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return Configure(exec.CommandContext(ctx, name, args...))
}

// Configure 用于 exec.CommandContext 建的命令，在 Start 之前调用：子进程独占一个
// 进程组，ctx 结束时的 Cancel 改为杀整组，没设置 WaitDelay 的补上默认值。
// 已经设置过 Setsid 的（要脱离 Diana 存活的任务）保持原样：会话首进程本身就是
// 组长，Kill 同样能收到整组。
func Configure(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	Isolate(cmd)
	cmd.Cancel = func() error { return Kill(cmd) }
	return cmd
}

// Isolate 用于没有 ctx 的长驻进程（stdio MCP 服务、常驻浏览器）：只放进独立进程组、
// 补上 WaitDelay，不装 Cancel（exec 不允许无 ctx 的命令带 Cancel）。调用方在不要它
// 的时候用 Kill 收整组。
func Isolate(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	setProcessGroup(cmd)
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = DefaultWaitDelay
	}
	return cmd
}

// Kill 结束 cmd 所在的整个进程组。进程还没启动时什么也不做；整组都已经退出时
// 返回 os.ErrProcessDone，exec 据此把这次取消当作「进程自己先结束了」。
func Kill(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return killProcessGroup(cmd)
}

// BindToParent 让一个已经 Start、用 Isolate/Configure 放进独立进程组的常驻子进程
// 在 Diana 退出时跟着整组退出，不管 Diana 是正常退出、被 SIGKILL、崩溃，还是 exec
// 原地重启。
//
// 独立进程组是为了能整组收掉孙进程，代价是 Diana 自己的进程组收到的信号（终端 Ctrl-C、
// 服务管理器只杀主进程）不再波及它；Diana 被 SIGKILL 或 exec 换掉时 defer 也不跑，
// Chrome 这类不读 stdin 的进程就被过继给 init 一直活着，一组 headless Chrome 连同
// 渲染进程常驻几百 MB。Linux 的 Pdeathsig 只管 fork 它的那条线程、macOS 没有对应机制，
// 所以这里不依赖内核特性：起一个加入子进程那一组的看门狗 sh，stdin 接一条只有 Diana
// 握着写端的管道。写端带 CLOEXEC，Diana 不论怎么没的（含 exec），内核都会关掉它，
// 看门狗读到 EOF 就整组 SIGKILL。看门狗本身在组里，调用方用 Kill 收组时它一起走；
// 子进程自己先退出时，调用方 Wait 返回后再 Kill 一次把看门狗收掉。
//
// Windows 没有进程组，改为把子进程放进一个设了 KILL_ON_JOB_CLOSE 的 Job Object，
// Diana 退出时系统关掉 Job 句柄、结束里面的进程（见 procgroup_windows.go）。
// 兜底装不上（没有 sh、建不了 Job）时返回错误，子进程照常运行，只是失去这层兜底。
func BindToParent(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return bindToParent(cmd)
}
