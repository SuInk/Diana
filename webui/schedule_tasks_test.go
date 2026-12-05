// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"
)

// 任务页要看得见周期查询的前置检查命令和「已暂停」，也能改检查命令、恢复因凭证失效
// 自动暂停的任务；两个操作都和聊天里走同一条运行时路径，改完当作重新开始。
func TestScheduleTaskCheckCommandAndResumeRoutes(t *testing.T) {
	db, err := storage.NewSQLiteStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	if err := db.SaveReminders(context.Background(), []assistant.Reminder{{
		ID: "chess-01", Kind: assistant.ReminderKindQuery, OwnerID: "10001", GroupID: "123456", UserID: "10001",
		Message: "轮到黑方时走一步", IntervalSeconds: 60, TriggerAt: now.Add(time.Minute), CreatedAt: now.Add(-time.Hour),
		CheckCommand: "curl -sf https://xiangqi.example.com/api/v1/rooms/r1 | jq -e .myTurn", ConsecutiveFailures: 5,
		LastError: "前置检查命令退出码 22：returned error: 401", FailureAlertedAt: now, PausedAt: now, PauseReason: "连续 5 次鉴权失败，修好凭证后恢复",
	}}); err != nil {
		t.Fatal(err)
	}
	reminders, err := NewPersistentReminderStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	runtime := assistant.NewRuntime(assistant.BotConfig{OwnerID: "10001"}, fakeChannel{}, assistant.NewPluginManager(), nil, reminders, nil, nil)
	handler := NewBotHandler(context.Background(), runtime)
	handler.SetSQLiteStore(db)
	router := botTestRouter(handler)

	list := performJSONRequest(router, http.MethodGet, "/api/assistant/tasks", "")
	var listed botTasksResponse
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil || len(listed.Items) != 1 {
		t.Fatalf("list status=%d body=%s err=%v", list.Code, list.Body.String(), err)
	}
	if got := listed.Items[0]; got.Kind != "schedule" || got.Status != "paused" || got.CheckCommand == "" || got.PauseReason == "" || got.PausedAt.IsZero() {
		t.Fatalf("listed task = %#v", got)
	}

	resumed := performJSONRequest(router, http.MethodPost, "/api/assistant/tasks/schedules/chess-01/resume", "")
	var resumedTask botTaskPayload
	if err := json.Unmarshal(resumed.Body.Bytes(), &resumedTask); err != nil || resumed.Code != http.StatusOK {
		t.Fatalf("resume status=%d body=%s err=%v", resumed.Code, resumed.Body.String(), err)
	}
	if resumedTask.Status != "active" || resumedTask.ConsecutiveFailures != 0 || resumedTask.LastError != "" || !resumedTask.PausedAt.IsZero() {
		t.Fatalf("resumed task = %#v", resumedTask)
	}
	if again := performJSONRequest(router, http.MethodPost, "/api/assistant/tasks/schedules/chess-01/resume", ""); again.Code != http.StatusBadRequest {
		t.Fatalf("resuming a running task status=%d body=%s", again.Code, again.Body.String())
	}

	updated := performJSONRequest(router, http.MethodPut, "/api/assistant/tasks/schedules/chess-01", `{"check_command":"curl -sf https://xiangqi.example.com/api/v1/rooms/r2 | jq -e .myTurn"}`)
	var updatedTask botTaskPayload
	if err := json.Unmarshal(updated.Body.Bytes(), &updatedTask); err != nil || updated.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s err=%v", updated.Code, updated.Body.String(), err)
	}
	if updatedTask.CheckCommand != "curl -sf https://xiangqi.example.com/api/v1/rooms/r2 | jq -e .myTurn" {
		t.Fatalf("updated task = %#v", updatedTask)
	}
	saved, _, err := db.LoadReminders(context.Background())
	if err != nil || len(saved) != 1 || saved[0].CheckCommand != updatedTask.CheckCommand {
		t.Fatalf("persisted = %#v err=%v", saved, err)
	}

	cleared := performJSONRequest(router, http.MethodPut, "/api/assistant/tasks/schedules/chess-01", `{"check_command":""}`)
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if saved, _, _ := db.LoadReminders(context.Background()); saved[0].CheckCommand != "" {
		t.Fatalf("check command not cleared: %#v", saved[0])
	}
	if missing := performJSONRequest(router, http.MethodPost, "/api/assistant/tasks/schedules/nope/resume", ""); missing.Code != http.StatusNotFound {
		t.Fatalf("missing task status=%d", missing.Code)
	}
}
