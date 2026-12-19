// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"time"
)

// 重启、更新以前直接取消根 context：正在跑的轮次整轮作废，下次启动从头重做，已经做过的
// 工具调用全丢，还可能重跑脚本。现在关停分两段：
//
//  1. Drain：不再认领新的入站事件（新消息照常进持久队列，留给下一个进程），连接不断，
//     等在途轮次跑完；宽限用完或调用方提前放弃就返回。
//  2. Stop：取消原因标成 agent.ErrShutdown。还没跑完的轮次每完成一步工具调用都写过
//     检查点（turn_checkpoint.go），租约放回后下次启动带着检查点接着跑。
//
// 宽限只在关停阶段生效，平时的轮次没有时间上限。

// DefaultShutdownGrace 是没配置时关停等在途轮次的时间。
const DefaultShutdownGrace = 30 * time.Second

// drainPollInterval 是排空时检查在途条数的间隔。
const drainPollInterval = 200 * time.Millisecond

// Drain 停止认领新的入站事件，等正在处理的事件收尾，最多等到 ctx 结束。返回时还没
// 收尾的条数；0 表示全部跑完。之后必须调用 Stop。
func (r *Runtime) Drain(ctx context.Context) int64 {
	r.inboundDraining.Store(true)
	started := time.Now()
	remaining := r.inboundInFlight.Load()
	if remaining > 0 {
		log.Printf("diana draining: waiting for %d in-flight inbound turn(s)", remaining)
	}
	ticker := time.NewTicker(drainPollInterval)
	defer ticker.Stop()
	for remaining > 0 {
		select {
		case <-ctx.Done():
			log.Printf("diana drain stopped after %s with %d turn(s) still running; they resume from checkpoints after restart",
				time.Since(started).Round(time.Millisecond), remaining)
			return remaining
		case <-ticker.C:
			remaining = r.inboundInFlight.Load()
		}
	}
	if time.Since(started) > drainPollInterval {
		log.Printf("diana drain finished in %s", time.Since(started).Round(time.Millisecond))
	}
	return 0
}
