// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func countScript(fake *fakeDocker, script string) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	n := 0
	for _, call := range fake.calls {
		if slices.Contains(call, script) {
			n++
		}
	}
	return n
}

func killedRun(fake *fakeDocker) bool {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, call := range fake.calls {
		for _, arg := range call {
			if strings.Contains(arg, "env kill -KILL") && !strings.Contains(arg, "diskfull") {
				return true
			}
		}
	}
	return false
}

// 服务关停时正在跑的命令不杀、不清 pid 文件：交回脱离错误，带着续跑要用的 runID 和日志。
// 普通取消照旧杀掉整组。
func TestBoxExecDetachesOnShutdownButKillsOnCancel(t *testing.T) {
	for _, shutdown := range []bool{true, false} {
		started := make(chan struct{})
		var once atomic.Bool
		fake := &fakeDocker{}
		ctx, cancel := context.WithCancelCause(context.Background())
		fake.reply = func(args []string, _ []byte) dockerResult {
			if args[0] == "inspect" {
				return boxInspectReply("x", "c1", "s")
			}
			if args[0] == "exec" && slices.Contains(args, boxExecScript) {
				if once.CompareAndSwap(false, true) {
					close(started)
				}
				<-ctx.Done()
				return dockerResult{code: -1, timedOut: true}
			}
			return dockerResult{}
		}
		go func() {
			<-started
			if shutdown {
				cancel(ErrShutdown)
			} else {
				cancel(nil)
			}
		}()
		_, err := fakeTestBox(fake).Exec(ctx, "sleep 600", time.Minute)
		var detached *BoxRunDetachedError
		if shutdown {
			if !errors.As(err, &detached) || !validBoxRunID(detached.RunID) || !strings.HasSuffix(detached.OutputPath, "-"+detached.RunID+".log") || !errors.Is(err, ErrShutdown) {
				t.Fatalf("shutdown: err=%v", err)
			}
			if detached.Timeout != time.Minute || detached.StartedAt.IsZero() {
				t.Fatalf("detached = %+v", detached)
			}
			if killedRun(fake) || countScript(fake, boxExecCleanupScript) != 0 {
				t.Fatalf("shutdown must leave the run alone: %v", fake.calls)
			}
		} else {
			if errors.As(err, &detached) || !killedRun(fake) {
				t.Fatalf("cancel: err=%v killed=%v", err, killedRun(fake))
			}
		}
	}
}

// 续跑接上脱离的命令：还在跑就等，跑完读退出码，清掉 pid 文件；没了报 ErrBoxRunLost。
func TestBoxAdoptRun(t *testing.T) {
	old := boxAdoptPollInterval
	boxAdoptPollInterval = time.Millisecond
	defer func() { boxAdoptPollInterval = old }()
	run := BoxRunDetachedError{RunID: "abc123", OutputPath: "/work/s-x/.output/a-abc123.log", StartedAt: time.Now(), Timeout: time.Minute}
	for _, tc := range []struct {
		name     string
		statuses []string
		code     int
		lost     bool
		timedOut bool
	}{
		{name: "done", statuses: []string{"running", "running", "done 0"}, code: 0},
		{name: "failed", statuses: []string{"done 3"}, code: 3},
		{name: "timeout", statuses: []string{"done 124"}, code: 124, timedOut: true},
		{name: "lost", statuses: []string{"running", "gone"}, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statuses := tc.statuses
			fake := &fakeDocker{}
			box := fakeTestBox(fake)
			fake.reply = func(args []string, _ []byte) dockerResult {
				if slices.Contains(args, boxAdoptStatusScript) {
					if n := len(args); args[n-2] != run.RunID || args[n-1] != run.OutputPath {
						t.Errorf("status args = %v", args[n-2:])
					}
					status := statuses[0]
					if len(statuses) > 1 {
						statuses = statuses[1:]
					}
					return dockerResult{stdout: []byte(status)}
				}
				return dockerResult{}
			}
			res, err := box.AdoptRun(context.Background(), run)
			if tc.lost {
				if !errors.Is(err, ErrBoxRunLost) {
					t.Fatalf("err = %v", err)
				}
			} else if err != nil || res.ExitCode != tc.code || res.TimedOut != tc.timedOut || res.OutputPath != run.OutputPath {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if countScript(fake, boxExecCleanupScript) != 1 {
				t.Fatalf("pid file must be cleaned once: %v", fake.calls)
			}
		})
	}
}

// 等的时候又遇到关停：交回同一条脱离命令，不杀它。
func TestBoxAdoptRunShutdownAgain(t *testing.T) {
	old := boxAdoptPollInterval
	boxAdoptPollInterval = time.Millisecond
	defer func() { boxAdoptPollInterval = old }()
	run := BoxRunDetachedError{RunID: "abc123", OutputPath: "/work/s-x/.output/a-abc123.log", StartedAt: time.Now(), Timeout: time.Minute}
	ctx, cancel := context.WithCancelCause(context.Background())
	polls := 0
	fake := &fakeDocker{}
	fake.reply = func(args []string, _ []byte) dockerResult {
		if slices.Contains(args, boxAdoptStatusScript) {
			polls++
			if polls == 2 {
				cancel(ErrShutdown)
			}
			return dockerResult{stdout: []byte("running")}
		}
		return dockerResult{}
	}
	_, err := fakeTestBox(fake).AdoptRun(ctx, run)
	var detached *BoxRunDetachedError
	if !errors.As(err, &detached) || detached.RunID != run.RunID || killedRun(fake) {
		t.Fatalf("err=%v killed=%v", err, killedRun(fake))
	}
	if _, err := fakeTestBox(fake).AdoptRun(context.Background(), BoxRunDetachedError{RunID: "../x", OutputPath: run.OutputPath}); !errors.Is(err, ErrBoxRunLost) {
		t.Fatalf("bad run id: %v", err)
	}
}
