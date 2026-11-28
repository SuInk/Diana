// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"sync"
	"time"
)

// 入站消息、历史回补、平台自回显都带平台服务端时间戳（秒），出站消息和本地合成事件
// 以前直接用宿主机 time.Now().Unix()。宿主机时钟只要比平台慢几秒（例如未同步 NTP），
// 出站回复和链接解析就会按 event_time 倒排到它正在回复的那条消息前面，连带让接话路由
// 因果倒置、runtimeClockPrompt 晚于当前消息时间、GroupSeqGap 漏数机器人自发消息而
// 误报缺口；宿主机偏快时则反向把后续群友消息排到机器人回复前面。
//
// 这里把同一平台的出站消息、本地合成事件和运行时钟统一对齐到平台时钟：
//  1. 平台在发送回执（Telegram date、QQ 官方 timestamp）或自回显（OneBot message_sent）
//     里给了服务端时间戳时，直接用它；
//  2. 其余情况按该平台最近一批实时消息观测到的「平台时间 − 本地时间」偏移校准本地时钟。
//     网络传输延迟 L ≥ 0 只会把样本往下拉，所以滑动窗口里取最大值并补半秒取整偏置，
//     可以紧贴真实时钟差而不被偶发慢包拖偏。
//  3. 偏移落在死区内（±2 秒）归零，正常同步 NTP 的宿主机零扰动；利用 Go time.Time 自带
//     单调时钟检测系统校时跳变，宿主机事后同步 NTP 时立刻清空旧样本。

const (
	platformClockMaxSkew            = 15 * time.Minute
	platformClockSampleTTL          = 5 * time.Minute
	platformClockMaxSamples         = 8
	platformClockQuantizationBias   = 500 * time.Millisecond
	platformClockDeadband           = 2 * time.Second
	platformClockStepThreshold      = 2 * time.Second
	platformClockMinNegativeSamples = 2
)

type platformClockSample struct {
	observedAt time.Time
	offset     time.Duration
}

type platformClockTracker struct {
	mu      sync.Mutex
	buckets map[string][]platformClockSample
}

func platformClockKeys(platform, profileID string) (profileKey, platformKey string) {
	p := NormalizePlatformID(platform)
	if p == "" {
		return "", ""
	}
	platformKey = p
	if id := strings.TrimSpace(profileID); id != "" {
		profileKey = p + "|" + id
	}
	return profileKey, platformKey
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// wallClockStepped 判断两次本地采样之间宿主机墙钟是否被外部跳变（如手动或 NTP 校时）。
// 仅当两个时间都带单调时钟时，wallDelta 与 monoDelta 才会有差；测试里的固定时钟没有
// 单调读数，两者始终相等，不会误判。
func wallClockStepped(prev, now time.Time) bool {
	wallDelta := now.Round(0).Sub(prev.Round(0))
	if wallDelta < 0 {
		return true
	}
	monoDelta := now.Sub(prev)
	return absDuration(wallDelta-monoDelta) >= platformClockStepThreshold
}

func (t *platformClockTracker) observe(platform, profileID string, platformSec int64, now time.Time) {
	if t == nil || platformSec <= 0 || now.IsZero() {
		return
	}
	profileKey, platformKey := platformClockKeys(platform, profileID)
	if platformKey == "" {
		return
	}
	sample := time.Unix(platformSec, 0).Sub(now.Round(0))
	if absDuration(sample) > platformClockMaxSkew {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.buckets == nil {
		t.buckets = make(map[string][]platformClockSample)
	}
	t.recordLocked(platformKey, now, sample)
	if profileKey != "" {
		t.recordLocked(profileKey, now, sample)
	}
}

func (t *platformClockTracker) recordLocked(key string, now time.Time, sample time.Duration) {
	bucket := t.buckets[key]
	if len(bucket) > 0 && wallClockStepped(bucket[len(bucket)-1].observedAt, now) {
		bucket = bucket[:0]
	}
	kept := bucket[:0]
	for _, item := range bucket {
		if now.Round(0).Sub(item.observedAt.Round(0)) <= platformClockSampleTTL {
			kept = append(kept, item)
		}
	}
	kept = append(kept, platformClockSample{observedAt: now, offset: sample})
	if len(kept) > platformClockMaxSamples {
		kept = append([]platformClockSample(nil), kept[len(kept)-platformClockMaxSamples:]...)
	}
	t.buckets[key] = kept
}

func (t *platformClockTracker) offset(platform, profileID string, now time.Time) time.Duration {
	if t == nil || now.IsZero() {
		return 0
	}
	profileKey, platformKey := platformClockKeys(platform, profileID)
	if platformKey == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if profileKey != "" {
		if est, ok := t.estimateLocked(profileKey, now); ok {
			return est
		}
	}
	est, _ := t.estimateLocked(platformKey, now)
	return est
}

func (t *platformClockTracker) estimateLocked(key string, now time.Time) (time.Duration, bool) {
	bucket := t.buckets[key]
	if len(bucket) == 0 {
		return 0, false
	}
	if wallClockStepped(bucket[len(bucket)-1].observedAt, now) {
		delete(t.buckets, key)
		return 0, false
	}
	kept := bucket[:0]
	for _, item := range bucket {
		if now.Round(0).Sub(item.observedAt.Round(0)) <= platformClockSampleTTL {
			kept = append(kept, item)
		}
	}
	if len(kept) == 0 {
		delete(t.buckets, key)
		return 0, false
	}
	t.buckets[key] = kept
	best := kept[0].offset
	for _, item := range kept[1:] {
		if item.offset > best {
			best = item.offset
		}
	}
	est := best + platformClockQuantizationBias
	if absDuration(est) < platformClockDeadband {
		return 0, true
	}
	// 正偏移（平台比本机快）不可能由网络延迟造成，单条即可生效；
	// 负偏移（平台比本机慢）可能是单条迟到消息，至少看到两条实时样本再采信。
	if est < 0 && len(kept) < platformClockMinNegativeSamples {
		return 0, true
	}
	return est, true
}

// observePlatformEventTime 从实时入站事件和自回显里采集平台时钟偏移。
// 跳过网页聊天、编辑刷新、合成通知以及超出合理偏差上限的历史时间戳。
func (r *Runtime) observePlatformEventTime(event MessageEvent) {
	if r == nil || event.Time <= 0 || event.webChat || event.Edited || event.Outbound {
		return
	}
	if !event.selfSent && event.Kind != EventKindGroup && event.Kind != EventKindPrivate {
		return
	}
	r.platformClock.observe(event.Platform, event.ProfileID, event.Time, r.clock())
}

// observePlatformTimestamp 从平台发送回执等直接返回的权威服务端时间戳采集偏移。
func (r *Runtime) observePlatformTimestamp(event MessageEvent, platformSec int64) {
	if r == nil || platformSec <= 0 || event.webChat {
		return
	}
	r.platformClock.observe(event.Platform, event.ProfileID, platformSec, r.clock())
}

// platformNow 返回与 event 所在平台对齐后的当前时间。网页聊天没有远端平台时钟，直接用本地时钟。
func (r *Runtime) platformNow(event MessageEvent) time.Time {
	return r.platformTimeAt(event, r.clock())
}

func (r *Runtime) platformTimeAt(event MessageEvent, at time.Time) time.Time {
	if r == nil || event.webChat {
		return at
	}
	return at.Add(r.platformClock.offset(event.Platform, event.ProfileID, at))
}

// outboundEventTime 为出站消息或本地派生的会话事件确定与入站统一的时间戳（秒）。
// 优先采用平台回执或自回显直接给出的服务端时间；否则使用对齐后的平台时钟，并在回复
// 真实入站消息时兜底不早于该入站消息时间（避免跨秒取整或重启首条消息时因果倒置）。
func (r *Runtime) outboundEventTime(source MessageEvent, explicitTime int64) int64 {
	if explicitTime > 0 {
		return explicitTime
	}
	ts := r.platformNow(source).Unix()
	if !source.Outbound && !source.webChat && source.Time > 0 && ts < source.Time {
		if source.Time-ts <= int64(platformClockMaxSkew/time.Second) {
			ts = source.Time
		}
	}
	return ts
}

// apiMessageTime 从平台发送接口的返回体里提取服务端消息时间戳（秒）。
// Telegram 返回 date，QQ 官方返回 timestamp，兼容嵌套在 data 下的结构。
func apiMessageTime(result map[string]any) int64 {
	if len(result) == 0 {
		return 0
	}
	for _, key := range []string{"date", "time", "timestamp"} {
		if ts := platformEventTime(result[key]); ts > 0 {
			return ts
		}
	}
	if data, ok := result["data"].(map[string]any); ok {
		for _, key := range []string{"date", "time", "timestamp"} {
			if ts := platformEventTime(data[key]); ts > 0 {
				return ts
			}
		}
	}
	return 0
}
