// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// backgroundTaskRetryStore 是事件页重试后台任务要用的两样东西：任务记录（种类、标题、
// 目标或代码）和触发它的那条消息（会话、发起人）。
type backgroundTaskRetryStore interface {
	LoadInboundEventSubtask(ctx context.Context, eventID, taskID string) (InboundEventSubtask, error)
	LoadInboundEventMessage(ctx context.Context, eventID string) (MessageEvent, error)
}

const (
	backgroundJobNamePrefix   = "后台脚本："
	backgroundAgentNamePrefix = "后台任务："
)

// RetryBackgroundTask 在事件页上把一个已结束的后台任务按原来的目标或代码再跑一遍，
// 新任务挂在同一条消息下，返回新任务号。跑完照常回报到原来的会话。
func (r *Runtime) RetryBackgroundTask(ctx context.Context, eventID, taskID string) (string, error) {
	r.mu.RLock()
	store, _ := r.messageStore.(backgroundTaskRetryStore)
	r.mu.RUnlock()
	if store == nil {
		return "", errors.New("当前存储不支持重试后台任务")
	}
	row, err := store.LoadInboundEventSubtask(ctx, eventID, taskID)
	if err != nil {
		return "", err
	}
	if row.Kind != backgroundJobKind && row.Kind != backgroundAgentKind {
		return "", errors.New("只有后台任务和后台脚本能在这里重试")
	}
	if row.FinishedAt == nil || r.backgroundTaskLive(row.TaskID) {
		return "", errors.New("这个任务还在跑，结束后再重试")
	}
	request := strings.TrimSpace(row.Request)
	if row.Kind == backgroundJobKind {
		// 旧版本的脚本记录只存了标题没存代码，那种没法重跑。
		if request == "" || row.Name == backgroundJobNamePrefix+truncateRunes(request, 24) {
			return "", errors.New("这条记录是旧版本留下的，没存脚本代码，没法重试")
		}
	} else if request == "" {
		return "", errors.New("这条记录没存任务目标，没法重试")
	}
	event, err := store.LoadInboundEventMessage(ctx, eventID)
	if err != nil {
		return "", err
	}
	title := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(row.Name, backgroundJobNamePrefix), backgroundAgentNamePrefix))
	if title == "" {
		title = truncateRunes(request, 28)
	}
	now := time.Now()
	state := &backgroundAgentState{
		Title:     title,
		Session:   sessionKey(event),
		Event:     event,
		EventID:   strings.TrimSpace(eventID),
		Goal:      request,
		Phase:     "queued",
		StartedAt: now,
		UpdatedAt: now,
	}
	if row.Kind == backgroundJobKind {
		r.backgroundStartMu.Lock()
		defer r.backgroundStartMu.Unlock()
		if running := r.runningBackgroundJobs(state.Session, now); running >= backgroundJobPerSession {
			return "", fmt.Errorf("这个会话已有 %d 个后台脚本 job 在跑，等它们结束或先取消一个", running)
		}
		state.Kind = backgroundKindJob
		return r.launchBackgroundJob(ctx, state, nil, nil)
	}
	state.Kind = backgroundKindTask
	state.wakeCh = make(chan struct{}, 1)
	return r.launchBackgroundAgent(ctx, state, nil, nil)
}

// runningBackgroundJobs 数这个会话里还没结束的后台脚本。
func (r *Runtime) runningBackgroundJobs(session string, now time.Time) int {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	r.pruneBackgroundAgentsLocked(now)
	running := 0
	for _, state := range r.backgroundAgents {
		if state.Session == session && state.effectiveKind() == backgroundKindJob && !backgroundAgentFinished(state.Phase) {
			running++
		}
	}
	return running
}
