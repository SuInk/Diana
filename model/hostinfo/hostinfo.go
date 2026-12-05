// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package hostinfo 采集这台机器的运行状态：CPU、内存、磁盘、温度、功率。
//
// 这套采集原来长在 webui 里，只服务控制台的总览页。但 webui 单向依赖 model，
// 反过来不行，于是机器人自己反而拿不到这些数字——「看一下内存占用」这种问题
// 它答不上来。移到这里之后两边共用一份，不必各写一遍再各错一遍。
package hostinfo

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

var processStartedAt = time.Now()

// Snapshot 是一次采样。取不到的项留零值，并在对应的 *Unavailable 里写明原因——
// 「读不到」和「是 0」必须分得开：把读不到的温度报成 0℃ 比不报更糟。
type Snapshot struct {
	CollectedAt time.Time `json:"collected_at"`

	Hostname             string `json:"hostname,omitempty"`
	OS                   string `json:"os"`
	Arch                 string `json:"arch"`
	ProcessID            int    `json:"process_id"`
	ProcessUptimeSeconds int64  `json:"process_uptime_seconds"`

	CPUModel        string    `json:"cpu_model,omitempty"`
	CPUCores        int       `json:"cpu_cores"`
	CPUUsagePercent float64   `json:"cpu_usage_percent"`
	LoadAverage     []float64 `json:"load_average,omitempty"`

	MemoryTotalBytes   uint64  `json:"memory_total_bytes"`
	MemoryUsedBytes    uint64  `json:"memory_used_bytes"`
	MemoryUsagePercent float64 `json:"memory_usage_percent"`

	ProcessCPUPercent  float64 `json:"process_cpu_percent"`
	ProcessMemoryBytes uint64  `json:"process_memory_bytes"`

	StoragePath           string  `json:"storage_path,omitempty"`
	StorageTotalBytes     uint64  `json:"storage_total_bytes"`
	StorageUsedBytes      uint64  `json:"storage_used_bytes"`
	StorageAvailableBytes uint64  `json:"storage_available_bytes"`
	StorageUsagePercent   float64 `json:"storage_usage_percent"`

	Temperatures []Reading `json:"temperatures,omitempty"`
	Power        []Reading `json:"power,omitempty"`
	Battery      *Battery  `json:"battery,omitempty"`

	GoHeapAllocBytes  uint64 `json:"go_heap_alloc_bytes"`
	GoHeapSystemBytes uint64 `json:"go_heap_system_bytes"`
	GoRoutines        int    `json:"go_routines"`
	RuntimeVersion    string `json:"runtime_version"`

	MetricsUnavailable        string `json:"metrics_unavailable,omitempty"`
	ProcessMetricsUnavailable string `json:"process_metrics_unavailable,omitempty"`
	StorageMetricsUnavailable string `json:"storage_metrics_unavailable,omitempty"`
	ThermalUnavailable        string `json:"thermal_unavailable,omitempty"`
	PowerUnavailable          string `json:"power_unavailable,omitempty"`
}

// Reading 是一路带标签的读数，比如某个传感器的温度或某个功率域的瓦数。
type Reading struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// Battery 是电池状态，台式机和大多数服务器上没有。
type Battery struct {
	Percent float64 `json:"percent"`
	Status  string  `json:"status,omitempty"`
}

// Collect 采一次样。storagePath 是要统计容量的目录，留空表示不看磁盘。
func Collect(now time.Time, storagePath string) Snapshot {
	if now.IsZero() {
		now = time.Now()
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	hostname, _ := os.Hostname()
	snapshot := Snapshot{
		CollectedAt:          now,
		Hostname:             strings.TrimSpace(hostname),
		OS:                   runtime.GOOS,
		Arch:                 runtime.GOARCH,
		ProcessID:            os.Getpid(),
		ProcessUptimeSeconds: int64(now.Sub(processStartedAt).Seconds()),
		CPUModel:             CPUModel(),
		CPUCores:             runtime.NumCPU(),
		LoadAverage:          loadAverage(),
		GoHeapAllocBytes:     mem.HeapAlloc,
		GoHeapSystemBytes:    mem.HeapSys,
		GoRoutines:           runtime.NumGoroutine(),
		RuntimeVersion:       runtime.Version(),
	}
	if usage, err := totalCPUUsagePercent(); err == nil {
		snapshot.CPUUsagePercent = usage
	} else {
		snapshot.MetricsUnavailable = err.Error()
	}
	if total, used, err := MemoryUsage(); err == nil {
		snapshot.MemoryTotalBytes = total
		snapshot.MemoryUsedBytes = used
		if total > 0 {
			snapshot.MemoryUsagePercent = RoundPercent((float64(used) / float64(total)) * 100)
		}
	} else if snapshot.MetricsUnavailable == "" {
		snapshot.MetricsUnavailable = err.Error()
	}
	if procCPU, procMem, err := processUsage(); err == nil {
		snapshot.ProcessCPUPercent = procCPU
		snapshot.ProcessMemoryBytes = procMem
	} else {
		snapshot.ProcessMetricsUnavailable = err.Error()
	}
	if storagePath = strings.TrimSpace(storagePath); storagePath != "" {
		if total, used, available, err := StorageUsage(storagePath); err == nil {
			snapshot.StoragePath = storagePath
			snapshot.StorageTotalBytes = total
			snapshot.StorageUsedBytes = used
			snapshot.StorageAvailableBytes = available
			if total > 0 {
				snapshot.StorageUsagePercent = RoundPercent((float64(used) / float64(total)) * 100)
			}
		} else {
			snapshot.StorageMetricsUnavailable = err.Error()
		}
	}
	if readings, err := temperatures(); err == nil {
		snapshot.Temperatures = readings
	} else {
		snapshot.ThermalUnavailable = err.Error()
	}
	if readings, battery, err := powerDraw(); err == nil {
		snapshot.Power = readings
		snapshot.Battery = battery
	} else {
		snapshot.PowerUnavailable = err.Error()
	}
	return snapshot
}

// CPUModel 返回处理器型号，取不到时返回空串。
func CPUModel() string {
	infos, err := cpu.Info()
	if err != nil {
		return ""
	}
	for _, info := range infos {
		if model := strings.TrimSpace(info.ModelName); model != "" {
			return model
		}
	}
	return ""
}

// totalCPUUsagePercent 返回整机 CPU 占用（0~100，已按核数归一）。不阻塞采样：
// 取的是距上一次调用（首次为进程启动时 gopsutil 记下的基线）这段时间的平均值。
func totalCPUUsagePercent() (float64, error) {
	percents, err := cpu.Percent(0, false)
	if err != nil {
		return 0, fmt.Errorf("read cpu usage: %w", err)
	}
	if len(percents) == 0 {
		return 0, fmt.Errorf("cpu usage unavailable")
	}
	return ClampPercent(RoundPercent(percents[0])), nil
}

// loadAverage 读 1/5/15 分钟平均负载。Windows 没有这个概念，gopsutil 在那边是
// 后台线程模拟出来的，不报。
func loadAverage() []float64 {
	if runtime.GOOS == "windows" {
		return nil
	}
	avg, err := load.Avg()
	if err != nil || avg == nil {
		return nil
	}
	return []float64{avg.Load1, avg.Load5, avg.Load15}
}

// MemoryUsage 返回整机内存总量与已用量。已用量统一按「总量 - 可用」算：Linux 的
// 可用是 MemAvailable，macOS 是空闲加非活跃页，Windows 是可用物理内存。
func MemoryUsage() (uint64, uint64, error) {
	stat, err := mem.VirtualMemory()
	if err != nil {
		return 0, 0, fmt.Errorf("read memory usage: %w", err)
	}
	if stat.Total == 0 {
		return 0, 0, fmt.Errorf("memory total unavailable")
	}
	return stat.Total, stat.Total - min(stat.Available, stat.Total), nil
}

// selfProcess 留着同一个 gopsutil 进程对象，CPU 占用才能按两次采样的差值算。
// cpuBaselined 表示已经记过一次 CPU 基线。
var selfProcess struct {
	sync.Mutex
	proc         *process.Process
	cpuBaselined bool
}

// selfProcessLocked 取本进程的 gopsutil 句柄，调用方须持有 selfProcess 的锁。
func selfProcessLocked() (*process.Process, error) {
	if selfProcess.proc == nil {
		proc, err := process.NewProcess(int32(os.Getpid()))
		if err != nil {
			return nil, fmt.Errorf("open process: %w", err)
		}
		selfProcess.proc = proc
	}
	return selfProcess.proc, nil
}

// processUsage 返回本进程的 CPU 占用（单核为 100%，多核可以超过）和常驻内存。
// 首次调用还没有上一次的采样，CPU 取进程启动以来的平均值。
func processUsage() (float64, uint64, error) {
	selfProcess.Lock()
	defer selfProcess.Unlock()
	proc, err := selfProcessLocked()
	if err != nil {
		return 0, 0, err
	}
	var cpuPercent float64
	if !selfProcess.cpuBaselined {
		if cpuPercent, err = proc.CPUPercent(); err != nil {
			return 0, 0, fmt.Errorf("read process cpu: %w", err)
		}
		_, _ = proc.Percent(0) // 记下基线，下一次起取区间平均
		selfProcess.cpuBaselined = true
	} else if cpuPercent, err = proc.Percent(0); err != nil {
		return 0, 0, fmt.Errorf("read process cpu: %w", err)
	}
	memory, err := proc.MemoryInfo()
	if err != nil {
		return 0, 0, fmt.Errorf("read process memory: %w", err)
	}
	return RoundPercent(cpuPercent), memory.RSS, nil
}

// processRSS 只读本进程常驻内存，不动 CPU 采样的基线。
func processRSS() (uint64, error) {
	selfProcess.Lock()
	defer selfProcess.Unlock()
	proc, err := selfProcessLocked()
	if err != nil {
		return 0, err
	}
	memory, err := proc.MemoryInfo()
	if err != nil {
		return 0, fmt.Errorf("read process memory: %w", err)
	}
	return memory.RSS, nil
}

// RoundPercent 保留两位小数，并把 NaN/Inf 归零。
func RoundPercent(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*100) / 100
}

// ClampPercent 把百分比夹在 0~100。
func ClampPercent(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

const snapshotCacheTTL = 5 * time.Second

type cachedSnapshot struct {
	collectedAt time.Time
	snapshot    Snapshot
}

var snapshotCache = struct {
	sync.Mutex
	byPath map[string]cachedSnapshot
}{byPath: map[string]cachedSnapshot{}}

// Cached 是 Collect 的带缓存版本。采样要读 /proc、sysfs，几秒内重复问是常态
// （总览页在推送，机器人也可能连问两句），没必要每次都真采。
func Cached(now time.Time, storagePath string) Snapshot {
	if now.IsZero() {
		now = time.Now()
	}
	snapshotCache.Lock()
	defer snapshotCache.Unlock()
	if cached, ok := snapshotCache.byPath[storagePath]; ok && now.Sub(cached.collectedAt) < snapshotCacheTTL {
		return cached.snapshot
	}
	snapshot := Collect(now, storagePath)
	snapshotCache.byPath[storagePath] = cachedSnapshot{collectedAt: now, snapshot: snapshot}
	return snapshot
}
