// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build windows

package procgroup

import (
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 没有进程组信号。taskkill /T 按父子关系递归杀进程树，所以不需要改创建
// 标志；只要求父进程在杀的那一刻还活着，这正是 Cancel 被调用时的情形。
func setProcessGroup(cmd *exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) error {
	taskkill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	taskkill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := taskkill.Run(); err == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// parentJob 是 Diana 进程独占的一个 Job Object，设了 KILL_ON_JOB_CLOSE。句柄不可继承，
// 只有 Diana 握着，也从不主动关：Diana 不论怎么退出（正常退出、被任务管理器结束、崩溃、
// 自更新后由新进程接班），系统关掉最后一个句柄时会结束 Job 里的所有进程，以及它们在
// 加入之后派生的子进程。
var parentJob struct {
	once   sync.Once
	handle windows.Handle
	err    error
}

func bindToParent(cmd *exec.Cmd) error {
	parentJob.once.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			parentJob.err = err
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			_ = windows.CloseHandle(job)
			parentJob.err = err
			return
		}
		parentJob.handle = job
	})
	if parentJob.err != nil {
		return parentJob.err
	}
	// Start 到这里之间子进程已经在跑，这一小段里它派生的进程不在 Job 里。Chrome 的
	// 渲染、GPU 进程和主进程之间有 IPC 管道，主进程一没它们自己退出，所以只要主进程
	// 在 Job 里就够了。
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return windows.AssignProcessToJobObject(parentJob.handle, process)
}
