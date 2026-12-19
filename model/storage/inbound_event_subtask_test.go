// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

func subtaskStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "subtasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestInboundEventSubtaskLifecycle(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()
	started := time.Now().Add(-time.Minute).Truncate(time.Second)

	// 开始
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{
		EventID: "evt-1", TaskID: "img-a", Kind: "image", Name: "图片生成",
		Phase: "running", StartedAt: started, UpdatedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	// 进度
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{
		EventID: "evt-1", TaskID: "img-a", Kind: "image", Name: "图片生成",
		Phase: "running", Completed: 1, Total: 3, Detail: "正在编辑第 1/3 张",
		UpdatedAt: started.Add(10 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	// 完成
	finished := started.Add(30 * time.Second)
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{
		EventID: "evt-1", TaskID: "img-a", Kind: "image", Name: "图片生成",
		Phase: "completed", UpdatedAt: finished, FinishedAt: &finished,
	}); err != nil {
		t.Fatal(err)
	}

	loaded, err := store.LoadInboundEventSubtasks(ctx, []string{"evt-1", "evt-2"})
	if err != nil {
		t.Fatal(err)
	}
	items := loaded["evt-1"]
	if len(items) != 1 {
		t.Fatalf("subtasks = %#v", items)
	}
	item := items[0]
	if item.Phase != "completed" || item.FinishedAt == nil {
		t.Fatalf("终态没写进去：%#v", item)
	}
	// started_at 不能被后续更新往后推，否则事件页上的耗时会越看越短。
	if !item.StartedAt.Equal(started) {
		t.Fatalf("started_at 被覆盖了：want %v, got %v", started, item.StartedAt)
	}
	// 进度里的说明不该被后一次不带 detail 的更新清空。
	if item.Detail != "正在编辑第 1/3 张" {
		t.Fatalf("detail 被清空了：%q", item.Detail)
	}
	if len(loaded["evt-2"]) != 0 {
		t.Fatalf("查到了不存在的事件：%#v", loaded["evt-2"])
	}
}

func TestInboundEventSubtaskIgnoresEmptyKeys(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{TaskID: "img-a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{EventID: "evt-1"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadInboundEventSubtasks(ctx, []string{"evt-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 {
		t.Fatalf("缺少 event_id 或 task_id 的记录不该落库：%#v", loaded)
	}
}

// delivery_json 走审计写入、事件详情读出这一整条路。发媒体不发文字时它是「到底
// 发了什么」的唯一记录。
func TestInboundEventDeliveryRoundTrip(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()

	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "m-1",
		Time: time.Now().Unix(),
	}
	if _, _, err := store.EnqueueInboundEvent(ctx, "s", event); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: assistant.EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "m-1",
		Decision: "replied", Reason: "命中触发", Handled: true,
		Delivery: assistant.OutboundDelivery{Images: 9, Videos: 1, ForwardCards: 1, ForwardNodes: 10},
	}); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Time{}, Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	got := page.Events[0].Delivery
	if got.Images != 9 || got.Videos != 1 || got.ForwardCards != 1 || got.ForwardNodes != 10 {
		t.Fatalf("delivery 没有原样往返：%#v", got)
	}
}

// 什么都没发时不写占位，读出来也是零值。
func TestInboundEventDeliveryOmittedWhenNothingSent(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()
	event := assistant.MessageEvent{
		Kind: assistant.EventKindPrivate, UserID: "10001", MessageID: "m-2", Time: time.Now().Unix(),
	}
	if _, _, err := store.EnqueueInboundEvent(ctx, "s", event); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: assistant.EventKindPrivate, UserID: "10001", MessageID: "m-2", Decision: "not_replied",
	}); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Time{}, Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || !page.Events[0].Delivery.Empty() {
		t.Fatalf("没发东西却有 delivery：%#v", page.Events)
	}
}

// 主回复已经发完、触发的后台任务还在跑：这条消息要出现在「处理中」里，后台任务
// 结束后再退出来；进程重启后遗留的未完成任务收尾成「已中断」，也不再算处理中。
func TestInboundEventProcessingIncludesRunningSubtasks(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "m-bg", Time: time.Now().Unix(),
	}
	if _, _, err := store.EnqueueInboundEvent(ctx, "s", event); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind: assistant.EventKindGroup, GroupID: "20005", UserID: "10001", MessageID: "m-bg",
		Decision: "replied", Handled: true,
	}); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Events) != 1 {
		t.Fatalf("events = %#v", all.Events)
	}
	eventID := all.Events[0].ID

	processing := func() (int64, int) {
		t.Helper()
		page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Limit: 10, Result: InboundEventResultProcessing})
		if err != nil {
			t.Fatal(err)
		}
		return page.Processing, len(page.Events)
	}
	if count, listed := processing(); count != 0 || listed != 0 {
		t.Fatalf("没有后台任务时不该算处理中：count=%d listed=%d", count, listed)
	}

	started := time.Now().Add(-time.Minute)
	if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{
		EventID: eventID, TaskID: "job-1", Kind: "background_job", Name: "后台脚本：跑评测",
		Phase: "running", StartedAt: started, UpdatedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	if count, listed := processing(); count != 1 || listed != 1 {
		t.Fatalf("后台任务在跑时该算处理中：count=%d listed=%d", count, listed)
	}

	// 已经接着跑起来的任务沿用原来那一行，收尾时要跳过。
	if interrupted, err := store.InterruptUnfinishedInboundEventSubtasks(ctx, time.Now(), []string{"job-1"}); err != nil || interrupted != 0 {
		t.Fatalf("接着跑的任务被收尾了：interrupted=%d err=%v", interrupted, err)
	}
	if count, listed := processing(); count != 1 || listed != 1 {
		t.Fatalf("接着跑的任务该还在处理中：count=%d listed=%d", count, listed)
	}
	interrupted, err := store.InterruptUnfinishedInboundEventSubtasks(ctx, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted != 1 {
		t.Fatalf("interrupted = %d", interrupted)
	}
	if count, listed := processing(); count != 0 || listed != 0 {
		t.Fatalf("收尾后不该再算处理中：count=%d listed=%d", count, listed)
	}
	loaded, err := store.LoadInboundEventSubtasks(ctx, []string{eventID})
	if err != nil {
		t.Fatal(err)
	}
	item := loaded[eventID][0]
	if item.Phase != "interrupted" || item.FinishedAt == nil || item.Error == "" {
		t.Fatalf("遗留任务没收尾成已中断：%#v", item)
	}
}

// 后台任务的消耗和进展单独写，读列表和按任务号取都要带回来；生命周期更新不能把它们冲掉。
func TestInboundEventSubtaskProgressRoundTrip(t *testing.T) {
	store := subtaskStore(t)
	ctx := context.Background()
	started := time.Now().Add(-time.Minute)
	save := func(phase string, finished *time.Time) {
		t.Helper()
		if err := store.SaveInboundEventSubtask(ctx, assistant.InboundEventSubtask{
			EventID: "evt-bg", TaskID: "task-1", Kind: "background_agent", Name: "后台任务：整理表格", Request: "把结果整理成表格",
			Phase: phase, StartedAt: started, UpdatedAt: time.Now(), FinishedAt: finished,
		}); err != nil {
			t.Fatal(err)
		}
	}
	save("running", nil)
	if err := store.SaveInboundEventSubtaskProgress(ctx, "evt-bg", "task-1", 1200, []string{"第一轮", "第二轮"}); err != nil {
		t.Fatal(err)
	}
	// token 只增不减：晚到的旧快照不能把数字改小。
	if err := store.SaveInboundEventSubtaskProgress(ctx, "evt-bg", "task-1", 800, nil); err != nil {
		t.Fatal(err)
	}
	finished := time.Now()
	save("completed", &finished)

	item, err := store.LoadInboundEventSubtask(ctx, "evt-bg", "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if item.Tokens != 1200 || len(item.Progress) != 2 || item.Progress[1] != "第二轮" || item.Request != "把结果整理成表格" || item.FinishedAt == nil {
		t.Fatalf("取回的后台任务 = %#v", item)
	}
	listed, err := store.LoadInboundEventSubtasks(ctx, []string{"evt-bg"})
	if err != nil {
		t.Fatal(err)
	}
	if got := listed["evt-bg"]; len(got) != 1 || got[0].Tokens != 1200 || len(got[0].Progress) != 2 {
		t.Fatalf("列表里的后台任务 = %#v", got)
	}
	if _, err := store.LoadInboundEventSubtask(ctx, "evt-bg", "missing"); !errors.Is(err, ErrInboundEventSubtaskNotFound) {
		t.Fatalf("不存在的任务 err = %v", err)
	}
}
