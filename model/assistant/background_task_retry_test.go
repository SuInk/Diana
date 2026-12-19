// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type retryMemoryStore struct {
	goalMemoryStore
	rows  map[string]InboundEventSubtask
	event MessageEvent
}

func (s *retryMemoryStore) LoadInboundEventSubtask(_ context.Context, eventID, taskID string) (InboundEventSubtask, error) {
	row, ok := s.rows[eventID+"/"+taskID]
	if !ok {
		return InboundEventSubtask{}, errors.New("not found")
	}
	return row, nil
}

func (s *retryMemoryStore) LoadInboundEventMessage(context.Context, string) (MessageEvent, error) {
	return s.event, nil
}

// 事件页重试：已结束的后台脚本按存下的代码在同一条消息下再跑一遍，换新任务号，跑完照常
// 回报；旧版本只存了标题的记录、还在跑的任务都不让重试。
func TestRetryBackgroundTaskRerunsStoredScript(t *testing.T) {
	finished := time.Now().Add(-time.Minute)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001", MessageID: "message-retry"}
	store := &retryMemoryStore{event: event, rows: map[string]InboundEventSubtask{
		"evt-1/job-old":    {EventID: "evt-1", TaskID: "job-old", Kind: backgroundJobKind, Name: "后台脚本：算个和", Request: `return {sum: 40 + 2};`, Phase: "completed", FinishedAt: &finished},
		"evt-1/job-legacy": {EventID: "evt-1", TaskID: "job-legacy", Kind: backgroundJobKind, Name: "后台脚本：算个和", Request: "算个和", Phase: "completed", FinishedAt: &finished},
		"evt-1/job-live":   {EventID: "evt-1", TaskID: "job-live", Kind: backgroundJobKind, Name: "后台脚本：还在跑", Request: `return 1;`, Phase: "running"},
		"evt-1/img-1":      {EventID: "evt-1", TaskID: "img-1", Kind: "image", Name: "图片生成", Request: "画猫", Phase: "completed", FinishedAt: &finished},
	}}
	channel := &concurrentRecordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)

	for _, taskID := range []string{"job-legacy", "job-live", "img-1"} {
		if _, err := runtime.RetryBackgroundTask(context.Background(), "evt-1", taskID); err == nil {
			t.Fatalf("%s 不该能重试", taskID)
		}
	}

	id, err := runtime.RetryBackgroundTask(context.Background(), "evt-1", "job-old")
	if err != nil {
		t.Fatal(err)
	}
	if id == "job-old" || !strings.HasPrefix(id, "job-") {
		t.Fatalf("重试该换新任务号：%s", id)
	}
	runtime.subagentMu.Lock()
	state := runtime.backgroundAgents[id]
	runtime.subagentMu.Unlock()
	if state == nil || state.EventID != "evt-1" || state.Title != "算个和" || state.Goal != `return {sum: 40 + 2};` {
		t.Fatalf("重试的任务 = %+v", state)
	}
	waitForCondition(t, 5*time.Second, func() bool { return strings.Contains(sentText(channel), `"sum":42`) })
}
