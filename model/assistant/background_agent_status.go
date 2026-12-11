// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
)

// activeTaskStatus 把本轮发言者的在办任务投影成短状态。详情仍由 task status 读取。
func (t *dianaBackgroundTaskTool) activeTaskStatus() string {
	if t == nil || t.runtime == nil {
		return ""
	}
	event := t.event
	speaker := strings.TrimSpace(event.UserID)
	if speaker == "" {
		return ""
	}
	session, platform := sessionKey(event), NormalizePlatformID(event.Platform)
	profile, bot := strings.TrimSpace(event.ProfileID), strings.TrimSpace(event.SelfID)
	type taskStatus struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Phase     string `json:"phase"`
		startedAt time.Time
	}
	var tasks []taskStatus
	t.runtime.subagentMu.Lock()
	for _, state := range t.runtime.backgroundAgents {
		if state.Session != session || backgroundAgentFinished(state.Phase) ||
			strings.TrimSpace(state.Event.UserID) != speaker || strings.TrimSpace(state.Event.ProfileID) != profile ||
			strings.TrimSpace(state.Event.SelfID) != bot || NormalizePlatformID(state.Event.Platform) != platform {
			continue
		}
		tasks = append(tasks, taskStatus{ID: state.ID, Title: state.Title, Phase: state.Phase, startedAt: state.StartedAt})
	}
	t.runtime.subagentMu.Unlock()
	if len(tasks) == 0 {
		return ""
	}
	slices.SortFunc(tasks, func(left, right taskStatus) int {
		if order := right.startedAt.Compare(left.startedAt); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})
	tasks = tasks[:min(3, len(tasks))]
	for index := range tasks {
		title := secretmask.Text(tasks[index].Title)
		title = secretmask.PrivateKeyPattern.ReplaceAllString(title, "[REDACTED]")
		title = secretmask.TokenPattern.ReplaceAllString(title, "[REDACTED]")
		tasks[index].Title = truncateRunes(strings.Join(strings.Fields(title), " "), backgroundAgentTitleRunes)
	}
	data, err := marshalBackgroundTool(tasks)
	if err != nil {
		return ""
	}
	return "当前发言者的后台任务（详情用 task 的 status，带任务 id）\n" + data
}
