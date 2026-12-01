// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build !windows

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"github.com/SuInk/diana/internal/safego"
)

func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if !cmd.SysProcAttr.Setsid {
		cmd.SysProcAttr.Setpgid = true
		cmd.SysProcAttr.Pgid = 0
	}
}

func killProcessGroup(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	if pid <= 0 {
		return os.ErrProcessDone
	}
	// 组号就是子进程自己的 PID（Setpgid 且 Pgid=0，或 Setsid）。负 PID 把信号发给整组。
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	// 组发不出去（EPERM 等）时至少把直接子进程杀掉，不能比 exec 的默认行为更差。
	return cmd.Process.Kill()
}

// parentWatchScript 阻塞在 stdin 上；读到 EOF（Diana 那头的写端被内核关掉）就把
// $1 这一组整组杀掉，自己也在组里一起走。只用 POSIX sh 的 read 和 kill，dash、
// busybox、Android 的 mksh 都能跑。
const parentWatchScript = `read -r _; kill -9 -"$1" 2>/dev/null`

func bindToParent(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	if pid <= 0 {
		return os.ErrProcessDone
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	watch := exec.Command(sh, "-c", parentWatchScript, "diana-parent-watch", strconv.Itoa(pid))
	watch.Stdin = reader
	// 加入子进程的那一组：Kill(cmd) 收组时看门狗一起收，不用另记它的 PID。
	watch.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pid}
	err = watch.Start()
	_ = reader.Close()
	if err != nil {
		_ = writer.Close()
		return err
	}
	// 写端必须一直被引用着：被 GC 回收时 finalizer 会关掉它，看门狗就会提前动手。
	// 由这条 goroutine 握到看门狗退出为止，顺带回收它。
	go func() {
		defer recoverWatchPanic()
		_ = watch.Wait()
		_ = writer.Close()
	}()
	return nil
}

// recoverWatchPanic 是看门狗回收协程的 panic 边界，崩了只丢掉这一条，不带走 Diana。
// recover() 必须由这个被 defer 的函数直接调用。
func recoverWatchPanic() { safego.Report("procgroup.parentWatch", recover()) }
