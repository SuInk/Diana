// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package hostinfo

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/safego"
)

// 「越用越卡」靠一次快照看不出来：要知道这段时间内存最高涨到多少、平时在多少。
// 后台每分钟记一次本进程的常驻内存，只放在内存里、留最近 24 小时，最多 1440
// 个点，重启就清空。
const (
	memoryHistoryInterval = time.Minute
	memoryHistoryWindow   = 24 * time.Hour
)

type memorySample struct {
	at  time.Time
	rss uint64
}

// MemoryHistorySummary 是最近一段时间本进程常驻内存的峰值和均值。
type MemoryHistorySummary struct {
	PeakBytes uint64
	PeakAt    time.Time
	AvgBytes  uint64
	// Since 是窗口里最早那个样本的时间；没有样本时是零值。
	Since   time.Time
	Samples int
}

type memoryHistory struct {
	mu      sync.Mutex
	samples []memorySample
}

var processMemoryHistory memoryHistory

func (h *memoryHistory) add(at time.Time, rss uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := at.Add(-memoryHistoryWindow)
	drop := 0
	for drop < len(h.samples) && !h.samples[drop].at.After(cutoff) {
		drop++
	}
	h.samples = append(h.samples[drop:], memorySample{at: at, rss: rss})
}

func (h *memoryHistory) summary(now time.Time) MemoryHistorySummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := now.Add(-memoryHistoryWindow)
	var out MemoryHistorySummary
	var total uint64
	for _, sample := range h.samples {
		if !sample.at.After(cutoff) {
			continue
		}
		if out.Samples == 0 {
			out.Since = sample.at
		}
		out.Samples++
		total += sample.rss
		if sample.rss >= out.PeakBytes {
			out.PeakBytes = sample.rss
			out.PeakAt = sample.at
		}
	}
	if out.Samples > 0 {
		out.AvgBytes = total / uint64(out.Samples)
	}
	return out
}

// StartMemoryHistory 起后台采样，ctx 结束时停。启动时先采一次，控制台不用等满一分钟。
func StartMemoryHistory(ctx context.Context) {
	go func() {
		defer recoverMemoryHistoryPanic()
		sample := func() {
			if _, rss, err := ProcessUsage(os.Getpid()); err == nil && rss > 0 {
				processMemoryHistory.add(time.Now(), rss)
			}
		}
		sample()
		ticker := time.NewTicker(memoryHistoryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sample()
			}
		}
	}()
}

// ProcessMemoryHistory 返回最近 24 小时本进程常驻内存的峰值和均值。
func ProcessMemoryHistory(now time.Time) MemoryHistorySummary {
	return processMemoryHistory.summary(now)
}

// recoverMemoryHistoryPanic 是采样协程的 panic 边界：采样出错只停掉历史记录，
// 不能带走整个 Diana。recover() 必须由这个被 defer 的函数直接调用。
func recoverMemoryHistoryPanic() { safego.Report("hostinfo.memoryHistory", recover()) }
