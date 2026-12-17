// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// 子任务不限总时长，但照 Claude Code 的子 agent（CLAUDE_ASYNC_AGENT_STALL_TIMEOUT_MS，默认
// 10 分钟）设一道卡住超时：连续 10 分钟没有任何进展就停下。进展是模型调用开始或结束、流式
// 输出到了新内容、一次工具调用做完；一直在动的子任务做多久都行。
const subtaskStallTimeout = 10 * time.Minute

var errSubtaskStalled = errors.New("连续 10 分钟没有进展，已停下")

type subtaskProgressKey struct{}

type subtaskProgress struct{ last atomic.Int64 }

func (p *subtaskProgress) beat() { p.last.Store(time.Now().UnixNano()) }

// withSubtaskStallWatch 给一个子任务挂上卡住超时；idle 内没有进展就以 errSubtaskStalled
// 取消 ctx。stop 在子任务结束时调用，收掉看门的 goroutine。
func withSubtaskStallWatch(ctx context.Context, idle time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	progress := &subtaskProgress{}
	progress.beat()
	ctx = context.WithValue(ctx, subtaskProgressKey{}, progress)
	tick := max(idle/20, 10*time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer recoverGoroutinePanic("subtask.stall_watch")
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if now.Sub(time.Unix(0, progress.last.Load())) >= idle {
					cancel(errSubtaskStalled)
					return
				}
			}
		}
	}()
	return ctx, func() {
		close(done)
		cancel(nil)
	}
}

// noteSubtaskProgress 记一次进展；不在子任务里时什么也不做。
func noteSubtaskProgress(ctx context.Context) {
	if ctx == nil {
		return
	}
	if progress, ok := ctx.Value(subtaskProgressKey{}).(*subtaskProgress); ok {
		progress.beat()
	}
}

// subtaskStallError 把卡住超时换成说得清的错误；别的错误原样返回。
func subtaskStallError(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errSubtaskStalled) {
		return errSubtaskStalled
	}
	return err
}
