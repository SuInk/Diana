// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build !windows

package procgroup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 父进程派生一个握着输出管道的孙进程后一直等它。只杀父进程时孙进程继续握着管道，
// CombinedOutput 要等它睡满 30 秒才返回；整组杀掉之后应当在超时附近就返回，孙进程
// 也不能留下。
func TestCommandContextKillsGrandchildrenOnTimeout(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cmd := CommandContext(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
	start := time.Now()
	output, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected the command to be killed, got success: %q", output)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("CombinedOutput returned after %s; the grandchild kept the pipe open", elapsed)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(output)))
	if convErr != nil || pid <= 0 {
		t.Fatalf("grandchild pid not printed: %q", output)
	}
	waitGone(t, pid)
}

// 没有 ctx 的长驻进程（stdio MCP 服务、常驻浏览器）由调用方显式 Kill。
func TestKillStopsWholeGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	cmd := Isolate(exec.Command("sh", "-c", "sleep 30 & echo $!; wait"))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	n, _ := stdout.Read(buf)
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if convErr != nil || pid <= 0 {
		t.Fatalf("grandchild pid not printed: %q", buf[:n])
	}
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after Kill")
	}
	waitGone(t, pid)
	if err := Kill(cmd); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("second Kill should report the group is gone, got %v", err)
	}
}

func TestConfigureKeepsSetsid(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	Configure(cmd)
	if cmd.SysProcAttr.Setpgid {
		t.Fatal("Setpgid must not be combined with Setsid")
	}
	if cmd.WaitDelay != DefaultWaitDelay || cmd.Cancel == nil {
		t.Fatalf("Configure did not install Cancel/WaitDelay: %v", cmd.WaitDelay)
	}
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("grandchild %d survived the group kill", pid)
}

// 常驻子进程在独立进程组里，Diana 被 SIGKILL 时不会收到任何信号。BindToParent 之后，
// 父进程一没，子进程整组都要跟着没：这里把测试二进制自己当成「Diana」拉起来，让它起一个
// 绑定过的 sleep 后直接被 SIGKILL。
func TestBindToParentKillsGroupWhenParentIsKilled(t *testing.T) {
	if os.Getenv("DIANA_PROCGROUP_BIND_HELPER") == "1" {
		runBindToParentHelper()
		return
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	parent := exec.Command(os.Args[0], "-test.run=^TestBindToParentKillsGroupWhenParentIsKilled$")
	parent.Env = append(os.Environ(), "DIANA_PROCGROUP_BIND_HELPER=1")
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Process.Kill(); _ = parent.Wait() }()
	buf := make([]byte, 32)
	n, _ := stdout.Read(buf)
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if convErr != nil || pid <= 0 {
		t.Fatalf("child pid not printed: %q", buf[:n])
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("bound child is not running before the parent dies: %v", err)
	}
	if err := parent.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	waitGone(t, pid)
}

func runBindToParentHelper() {
	child := Isolate(exec.Command("sleep", "30"))
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	if err := BindToParent(child); err != nil {
		_ = Kill(child)
		os.Exit(3)
	}
	_, _ = os.Stdout.WriteString(strconv.Itoa(child.Process.Pid) + "\n")
	_ = child.Wait()
	os.Exit(0)
}

// 正常收组时看门狗在组里一起走，不留 sh；子进程自己先退出时再 Kill 一次也能收掉它。
func TestBindToParentWatcherLeavesWithGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	child := Isolate(exec.Command("sh", "-c", "exit 0"))
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if err := BindToParent(child); err != nil {
		// 子进程退得比看门狗加组还快时 setpgid 会失败，这一轮测不了，不算错。
		_ = child.Wait()
		t.Skipf("child exited before the watcher joined: %v", err)
	}
	_ = child.Wait()
	// 组长退了，组里只剩看门狗：组还在，Kill 要能收到它。
	if err := Kill(child); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Kill after exit: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-child.Process.Pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("watcher survived the group kill")
}
