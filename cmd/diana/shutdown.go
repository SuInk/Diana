// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"context"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// botRuntimeStopper 是关机时需要的那一个方法，方便测试替换。
type botRuntimeStopper interface {
	Stop() error
}

// stopBotRuntime 停掉机器人运行时，并等入站队列、记忆任务的 worker 释放租约、
// 存好恢复检查点再返回（Stop 对两组 worker 各等最多 5 秒）。必须在关闭数据库之前
// 调用：worker 收尾时写的就是这个库。
func stopBotRuntime(runtime botRuntimeStopper) {
	if runtime == nil {
		return
	}
	started := time.Now()
	if err := runtime.Stop(); err != nil {
		log.Printf("assistant runtime stop: %v", err)
	}
	log.Printf("assistant runtime stopped in %s", time.Since(started).Round(time.Millisecond))
}

// botRuntimeDrainer 是关停前排空在途轮次要的方法，见 assistant/runtime_drain.go。
type botRuntimeDrainer interface {
	Drain(ctx context.Context) int64
}

// gracefulShutdown 把所有「该退出了」的入口（SIGTERM/Ctrl+C、WebUI 重启、完整包更新）
// 收到一处：先让机器人运行时排空在途轮次，再取消根 context 走原来的关停链路。排空期间
// WebUI 和 OneBot 连接都还开着，在途轮次照常收发。再收到一次信号就不等了。
type gracefulShutdown struct {
	cancel  func()
	grace   time.Duration
	drainer atomic.Pointer[botRuntimeDrainer]

	once      sync.Once
	abortOnce sync.Once
	abort     chan struct{}
}

func newGracefulShutdown(cancel func(), grace time.Duration) *gracefulShutdown {
	return &gracefulShutdown{cancel: cancel, grace: grace, abort: make(chan struct{})}
}

// SetDrainer 登记要排空的运行时；登记之前收到的关停请求直接取消。
func (s *gracefulShutdown) SetDrainer(d botRuntimeDrainer) {
	if d != nil {
		s.drainer.Store(&d)
	}
}

// Request 发起关停，立即返回；重复调用只算一次。
func (s *gracefulShutdown) Request() {
	s.once.Do(func() {
		go func() {
			defer recoverGoroutinePanic("shutdown.drain")
			s.drain()
			s.cancel()
		}()
	})
}

// Abort 放弃还没等完的排空，马上关停。
func (s *gracefulShutdown) Abort() {
	s.abortOnce.Do(func() { close(s.abort) })
	s.Request()
}

func (s *gracefulShutdown) drain() {
	holder := s.drainer.Load()
	if holder == nil || s.grace <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.grace)
	defer cancel()
	go func() {
		defer recoverGoroutinePanic("shutdown.abort")
		select {
		case <-s.abort:
			cancel()
		case <-ctx.Done():
		}
	}()
	(*holder).Drain(ctx)
}

// watchSignals 第一次收到 Ctrl+C 或 SIGTERM 时排空后关停，第二次不再等。
func (s *gracefulShutdown) watchSignals(signals <-chan os.Signal) {
	first := true
	for range signals {
		if first {
			first = false
			log.Printf("diana received stop signal; draining in-flight turns for up to %s (send again to stop now)", s.grace)
			s.Request()
			continue
		}
		s.Abort()
	}
}

// shutdownGrace 把配置换成时长：0 用默认值，负数表示不等。
func shutdownGrace(seconds int) time.Duration {
	switch {
	case seconds < 0:
		return 0
	case seconds == 0:
		return assistant.DefaultShutdownGrace
	}
	return time.Duration(seconds) * time.Second
}
