// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"time"
)

// 上游不可用（限流、并发超限、502/503）时，记忆队列按机器人整队暂停，间隔逐次翻倍：
// 1、2、4、8、10、10… 分钟。只延后失败的那一批不够：群里还在说话，新消息凑成的下一批
// 会接着去撞同一个上游。生产 2026-12-24 一次约 20 分钟的 503 里，记忆提取跑了 115 轮。
//
// 暂停到点只放一批去试探，成了就恢复正常，没成就停得更久。记忆晚几分钟提取没有影响，
// 对话回复和接话评分走同一个上游，故障时该把请求让给它们。
const (
	memoryOutagePauseBase = time.Minute
	memoryOutagePauseMax  = memoryOutageRetryDelay
	// memoryOutageHeldNote 写进被暂停任务的 last_error：存储据此认出它在等重试，
	// 不会被新消息提前拉走。
	memoryOutageHeldNote = "模型上游暂不可用，等恢复后再提取"
)

// memoryOutageState 是一个机器人的记忆队列因上游不可用而暂停的状态。
type memoryOutageState struct {
	failures int
	until    time.Time
	// probing 表示暂停已到点、正有一批在试探；此时 until 是试探占用的期限。
	probing bool
}

// memoryJobProfile 是任务所属的机器人。不同机器人可以绑不同的模型，暂停分开算。
func memoryJobProfile(job MemoryJob) string {
	profile := firstNonEmpty(strings.TrimSpace(job.Payload.ProfileID), strings.TrimSpace(job.Payload.Event.ProfileID))
	if profile == "" && len(job.Payload.Events) > 0 {
		profile = strings.TrimSpace(job.Payload.Events[len(job.Payload.Events)-1].ProfileID)
	}
	return profile
}

// memoryOutageHold 返回这个机器人的记忆任务要等到什么时候；零值表示现在就能跑。
// 暂停刚到点时放行一批试探，其余的继续等它的结果。
func (r *Runtime) memoryOutageHold(profile string, now time.Time) time.Time {
	r.memoryOutageMu.Lock()
	defer r.memoryOutageMu.Unlock()
	state := r.memoryOutages[profile]
	if state == nil {
		return time.Time{}
	}
	if now.Before(state.until) {
		return state.until
	}
	state.probing = true
	state.until = now.Add(memoryLeaseDuration)
	return time.Time{}
}

// noteMemoryOutage 记一次上游不可用，返回要暂停多久。
func (r *Runtime) noteMemoryOutage(profile string, now time.Time) time.Duration {
	r.memoryOutageMu.Lock()
	defer r.memoryOutageMu.Unlock()
	state := r.memoryOutages[profile]
	if state == nil {
		state = &memoryOutageState{}
		if r.memoryOutages == nil {
			r.memoryOutages = map[string]*memoryOutageState{}
		}
		r.memoryOutages[profile] = state
	}
	// 暂停之前就发出去的另一批这时才失败，是同一次故障，不能让间隔多翻一倍。
	if !state.probing && now.Before(state.until) {
		return state.until.Sub(now)
	}
	pause := memoryOutagePauseBase
	for n := 0; n < state.failures && pause < memoryOutagePauseMax; n++ {
		pause *= 2
	}
	pause = min(pause, memoryOutagePauseMax)
	state.failures++
	state.probing = false
	state.until = now.Add(pause)
	return pause
}

// clearMemoryOutage 在一批任务跑通、或失败原因不再是上游不可用时解除暂停。
func (r *Runtime) clearMemoryOutage(profile string) {
	r.memoryOutageMu.Lock()
	defer r.memoryOutageMu.Unlock()
	delete(r.memoryOutages, profile)
}

// holdMemoryJobs 在暂停期间把领到的任务原样放回队列，不调用模型、也不计次。
// 返回 false 表示没在暂停，照常处理。
func (r *Runtime) holdMemoryJobs(store StructuredMemoryStore, jobs []MemoryJob, leaseOwner string) bool {
	deferrer, ok := store.(MemoryJobDeferrer)
	if !ok || deferrer == nil || len(jobs) == 0 {
		return false
	}
	until := r.memoryOutageHold(memoryJobProfile(jobs[0]), time.Now())
	if until.IsZero() {
		return false
	}
	for _, job := range jobs {
		note := firstNonEmpty(strings.TrimSpace(job.LastError), memoryOutageHeldNote)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		// 任务根本没跑，入队多久都要退还这次领取计入的次数。
		err := deferrer.DeferMemoryJob(ctx, job.ID, leaseOwner, until, note, time.Unix(0, 0))
		cancel()
		if err != nil {
			log.Printf("diana memory job state update failed: %v", err)
		}
	}
	return true
}
