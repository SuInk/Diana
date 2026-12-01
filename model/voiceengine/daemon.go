// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package voiceengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/internal/safego"
)

const (
	defaultDaemonStartupTimeout = 3 * time.Minute
	daemonHealthPollInterval    = 250 * time.Millisecond
	maxDaemonLogTailBytes       = 8 << 10
)

type daemonLaunchSpec struct {
	Command string
	Args    []string
	Dir     string
	Env     []string
	Port    int
}

type daemonLaunchFunc func(port int) (daemonLaunchSpec, error)

type daemonStatusSnapshot struct {
	Running        bool
	Starting       bool
	Endpoint       string
	Device         string
	PID            int
	ActiveRequests int
	LastUsedAt     *time.Time
	IdleSleepAt    *time.Time
	LastError      string
}

// daemonSupervisor 按需拉起一个本地推理 HTTP 子进程，请求期间持有引用计数防止误杀，
// 所有请求结束后按 idleTimeout 自动整组终止子进程以释放 GPU/统一内存。
type daemonSupervisor struct {
	name           string
	launch         daemonLaunchFunc
	startupTimeout time.Duration
	healthClient   *http.Client
	now            func() time.Time

	mu          sync.Mutex
	cmd         *exec.Cmd
	endpoint    string
	device      string
	pid         int
	starting    bool
	startWait   chan struct{}
	startErr    error
	inFlight    int
	lastUsed    time.Time
	idleTimeout time.Duration
	idleSleepAt time.Time
	idleTimer   *time.Timer
	lastErr     string
	closed      bool
}

func newDaemonSupervisor(name string, idleTimeout time.Duration, launch daemonLaunchFunc) *daemonSupervisor {
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeoutMinutes * time.Minute
	}
	return &daemonSupervisor{
		name:           name,
		launch:         launch,
		startupTimeout: defaultDaemonStartupTimeout,
		healthClient:   &http.Client{Timeout: 2 * time.Second},
		now:            time.Now,
		idleTimeout:    idleTimeout,
	}
}

func recoverDaemonPanic(component string) { safego.Report(component, recover()) }

func (d *daemonSupervisor) SetIdleTimeout(timeout time.Duration) {
	if timeout <= 0 {
		timeout = DefaultIdleTimeoutMinutes * time.Minute
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.idleTimeout = timeout
	if d.cmd != nil && d.inFlight == 0 && !d.starting {
		d.scheduleIdleLocked()
	}
}

func (d *daemonSupervisor) Snapshot() daemonStatusSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	snap := daemonStatusSnapshot{
		Running:        d.cmd != nil && !d.starting,
		Starting:       d.starting,
		Endpoint:       d.endpoint,
		Device:         d.device,
		PID:            d.pid,
		ActiveRequests: d.inFlight,
		LastError:      d.lastErr,
	}
	if !d.lastUsed.IsZero() {
		used := d.lastUsed
		snap.LastUsedAt = &used
	}
	if snap.Running && d.inFlight == 0 && !d.idleSleepAt.IsZero() {
		sleepAt := d.idleSleepAt
		snap.IdleSleepAt = &sleepAt
	}
	return snap
}

// Acquire 确保守护进程已就绪并返回推理端点与释放函数。调用方必须在请求完成后调用 release。
func (d *daemonSupervisor) Acquire(ctx context.Context) (string, func(), error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return "", nil, fmt.Errorf("%s 守护管理器已关闭", d.name)
		}
		if d.starting {
			wait := d.startWait
			d.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", nil, ctx.Err()
			}
		}
		if d.cmd != nil && d.endpoint != "" {
			ep := d.endpoint
			d.inFlight++
			d.cancelIdleTimerLocked()
			d.mu.Unlock()
			if ok, _ := d.probeHealth(ctx, ep); ok {
				return ep, d.makeRelease(), nil
			}
			// 进程虽在但健康检查失败：回收旧进程并重新拉起。
			d.mu.Lock()
			d.inFlight--
			d.stopProcessLocked()
			d.mu.Unlock()
		}

		// 由当前协程负责冷启动唤醒。
		d.starting = true
		d.lastErr = ""
		wait := make(chan struct{})
		d.startWait = wait
		d.mu.Unlock()

		ep, err := d.startOnce(ctx)

		d.mu.Lock()
		d.starting = false
		d.startErr = err
		close(wait)
		if err != nil {
			d.lastErr = err.Error()
			d.mu.Unlock()
			return "", nil, err
		}
		d.inFlight++
		d.lastUsed = d.now()
		d.cancelIdleTimerLocked()
		d.mu.Unlock()
		return ep, d.makeRelease(), nil
	}
}

func (d *daemonSupervisor) Warmup(ctx context.Context) error {
	_, release, err := d.Acquire(ctx)
	if err != nil {
		return err
	}
	release()
	return nil
}

// Sleep 立即终止守护进程组释放显存；若有请求正在执行则返回忙碌提示。
func (d *daemonSupervisor) Sleep() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inFlight > 0 {
		return fmt.Errorf("%s 当前有 %d 个推理请求正在运行，请稍后再休眠", d.name, d.inFlight)
	}
	d.stopProcessLocked()
	return nil
}

// ForceStop 无条件终止守护进程组（用于卸载引擎或服务退出）。
func (d *daemonSupervisor) ForceStop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopProcessLocked()
}

func (d *daemonSupervisor) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	d.stopProcessLocked()
}

func (d *daemonSupervisor) makeRelease() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.inFlight > 0 {
				d.inFlight--
			}
			d.lastUsed = d.now()
			if d.cmd != nil && d.inFlight == 0 && !d.closed {
				d.scheduleIdleLocked()
			}
		})
	}
}

func (d *daemonSupervisor) cancelIdleTimerLocked() {
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	d.idleSleepAt = time.Time{}
}

func (d *daemonSupervisor) scheduleIdleLocked() {
	d.cancelIdleTimerLocked()
	base := d.lastUsed
	if base.IsZero() {
		base = d.now()
	}
	deadline := base.Add(d.idleTimeout)
	delay := deadline.Sub(d.now())
	if delay <= 0 {
		d.stopProcessLocked()
		return
	}
	d.idleSleepAt = deadline
	d.idleTimer = time.AfterFunc(delay, func() {
		defer recoverDaemonPanic("voiceengine.idle_sleep")
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.closed || d.cmd == nil || d.inFlight > 0 || d.starting {
			return
		}
		if d.now().Before(d.lastUsed.Add(d.idleTimeout)) {
			d.scheduleIdleLocked()
			return
		}
		d.stopProcessLocked()
	})
}

func (d *daemonSupervisor) stopProcessLocked() {
	d.cancelIdleTimerLocked()
	cmd := d.cmd
	d.cmd = nil
	d.endpoint = ""
	d.device = ""
	d.pid = 0
	if cmd != nil {
		_ = procgroup.Kill(cmd)
	}
}

func (d *daemonSupervisor) startOnce(parentCtx context.Context) (string, error) {
	port, err := pickFreeLoopbackPort()
	if err != nil {
		return "", fmt.Errorf("分配本地推理端口失败：%w", err)
	}
	spec, err := d.launch(port)
	if err != nil {
		return "", err
	}
	if spec.Port > 0 {
		port = spec.Port
	}
	cmd := procgroup.Isolate(exec.Command(spec.Command, spec.Args...))
	cmd.Dir = spec.Dir
	if len(spec.Env) > 0 {
		cmd.Env = spec.Env
	}
	logBuf := &tailBuffer{limit: maxDaemonLogTailBytes}
	cmd.Stdout = logBuf
	cmd.Stderr = logBuf

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("启动 %s 守护进程失败：%w", d.name, err)
	}

	exited := make(chan error, 1)
	go func() {
		defer recoverDaemonPanic("voiceengine.wait")
		waitErr := cmd.Wait()
		exited <- waitErr
		d.mu.Lock()
		if d.cmd == cmd {
			d.cancelIdleTimerLocked()
			d.cmd = nil
			d.endpoint = ""
			d.device = ""
			d.pid = 0
		}
		d.mu.Unlock()
	}()

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	startCtx, cancel := context.WithTimeout(parentCtx, d.startupTimeout)
	defer cancel()

	ticker := time.NewTicker(daemonHealthPollInterval)
	defer ticker.Stop()

	for {
		if ok, device := d.probeHealth(startCtx, endpoint); ok {
			d.mu.Lock()
			if d.closed {
				d.mu.Unlock()
				_ = procgroup.Kill(cmd)
				return "", errors.New("守护管理器已关闭")
			}
			d.cmd = cmd
			d.endpoint = endpoint
			d.device = device
			if cmd.Process != nil {
				d.pid = cmd.Process.Pid
			}
			d.mu.Unlock()
			return endpoint, nil
		}
		select {
		case waitErr := <-exited:
			tail := strings.TrimSpace(logBuf.String())
			if tail != "" {
				return "", fmt.Errorf("%s 进程提前退出（%v）：%s", d.name, waitErr, tail)
			}
			return "", fmt.Errorf("%s 进程提前退出：%v", d.name, waitErr)
		case <-startCtx.Done():
			_ = procgroup.Kill(cmd)
			tail := strings.TrimSpace(logBuf.String())
			if tail != "" {
				return "", fmt.Errorf("等待 %s 启动超时：%s", d.name, tail)
			}
			return "", fmt.Errorf("等待 %s 启动超时：%w", d.name, startCtx.Err())
		case <-ticker.C:
		}
	}
}

func (d *daemonSupervisor) probeHealth(ctx context.Context, endpoint string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/health", nil)
	if err != nil {
		return false, ""
	}
	resp, err := d.healthClient.Do(req)
	if err != nil {
		return false, ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var payload struct {
		OK     bool   `json:"ok"`
		Device string `json:"device"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload); err != nil {
		return true, ""
	}
	if !payload.OK {
		return false, ""
	}
	return true, strings.TrimSpace(payload.Device)
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("not a TCP address")
	}
	return addr.Port, nil
}

type tailBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := len(p)
	if b.limit <= 0 {
		return total, nil
	}
	if len(p) >= b.limit {
		b.buf.Reset()
		_, _ = b.buf.Write(p[len(p)-b.limit:])
		return total, nil
	}
	if overflow := b.buf.Len() + len(p) - b.limit; overflow > 0 {
		existing := b.buf.Bytes()
		kept := append([]byte(nil), existing[overflow:]...)
		b.buf.Reset()
		_, _ = b.buf.Write(kept)
	}
	_, _ = b.buf.Write(p)
	return total, nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
