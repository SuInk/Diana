// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestActiveTaskStatusScopesAndRedacts(t *testing.T) {
	event := MessageEvent{Kind: EventKindGroup, GroupID: "9", UserID: "1", ProfileID: "profile", Platform: PlatformOneBotV11, SelfID: "bot"}
	otherSpeaker, otherProfile, otherBot, otherPlatform, otherSession := event, event, event, event, event
	otherSpeaker.UserID = "2"
	otherProfile.ProfileID = "other"
	otherBot.SelfID = "other"
	otherPlatform.Platform = PlatformTelegram
	otherSession.GroupID = "10"
	runtime := &Runtime{backgroundAgents: map[string]*backgroundAgentState{}}
	now := time.Now()
	addTask := func(id, title, phase string, source MessageEvent, age time.Duration) {
		runtime.backgroundAgents[id] = &backgroundAgentState{
			ID: id, Title: title, Session: sessionKey(source), Event: source, Phase: phase, StartedAt: now.Add(-age),
			Goal: "只存在任务原始记录里的目标", Notes: []string{"只存在任务原始记录里的过程"},
		}
	}
	const token = "ghp_" + "SyntheticExample0123456789ABC"
	addTask("waiting", "核对\n"+token, "need_input", event, time.Second)
	addTask("running", "正在运行", "running", event, 2*time.Second)
	addTask("queued", "已经排队", "queued", event, 3*time.Second)
	addTask("earlier", "较早任务", "running", event, 4*time.Second)
	addTask("completed", "刚完成的任务", "completed", event, 0)
	addTask("other-speaker", "另一位发言者", "running", otherSpeaker, 0)
	addTask("other-profile", "另一个机器人配置", "running", otherProfile, 0)
	addTask("other-bot", "另一个机器人账号", "running", otherBot, 0)
	addTask("other-platform", "另一个平台", "running", otherPlatform, 0)
	addTask("other-session", "另一个会话", "running", otherSession, 0)

	status := newDianaBackgroundTaskTool(runtime, event).activeTaskStatus()
	_, payload, found := strings.Cut(status, "\n")
	if !found {
		t.Fatalf("expected a labeled JSON status, got %q", status)
	}
	var tasks []map[string]string
	if err := json.Unmarshal([]byte(payload), &tasks); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{
		{"id": "waiting", "title": "核对 [REDACTED]", "phase": "need_input"},
		{"id": "running", "title": "正在运行", "phase": "running"},
		{"id": "queued", "title": "已经排队", "phase": "queued"},
	}
	if !reflect.DeepEqual(tasks, want) {
		t.Fatalf("got %v, want %v", tasks, want)
	}
}
