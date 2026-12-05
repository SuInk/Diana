// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/assistant"
)

func TestListInboundEventDetailsFiltersPaginatesAndCountsDecisions(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-details.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	insert := func(id string, at time.Time, status, outcome, text string, duration time.Duration) {
		t.Helper()
		createdAt := at.UnixNano()
		completedAt := int64(0)
		if status == inboundStatusDone {
			completedAt = createdAt + duration.Nanoseconds()
		}
		_, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES (?, ?, 'group', 'g1', 'u1', ?, '测试成员', ?, ?, '{}', ?)
`, id, "group:g1", id, at.Unix(), text, at.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES (?, ?, 'group', 'g1', 'u1', ?, ?, '{}', 0, ?, 0, ?, ?, ?, ?, ?)
`, id, "group:g1", id, at.Unix(), status, createdAt, outcome, createdAt, createdAt, completedAt)
		if err != nil {
			t.Fatal(err)
		}
	}

	insert("replied", now.Add(-30*time.Minute), inboundStatusDone, "replied", "会回复", 1500*time.Millisecond)
	insert("ignored", now.Add(-2*time.Hour), inboundStatusDone, "ignored_member_level", "不回复", 0)
	insert("pending", now.Add(-3*time.Hour), inboundStatusPending, "", "等待中", 0)
	insert("old", now.Add(-40*24*time.Hour), inboundStatusDone, "ignored_stale", "很久以前", 0)
	for _, entry := range []applog.Entry{
		{
			Action:    "llm_usage",
			Target:    "replied",
			CreatedAt: now.Add(-20 * time.Minute),
			Metadata:  map[string]any{"input_tokens": 100, "output_tokens": 40, "total_tokens": 0, "cached_input_tokens": 75},
		},
		{
			Action:    "assistant.llm_usage",
			Target:    "ignored",
			CreatedAt: now.Add(-90 * time.Minute),
			Metadata:  map[string]any{"input_tokens": 20, "output_tokens": 10, "total_tokens": 35, "purpose": "proactive_reply_router"},
		},
		{
			Action:    "llm_usage",
			Target:    "old",
			CreatedAt: now.Add(-40 * 24 * time.Hour),
			Metadata:  map[string]any{"input_tokens": 1000, "output_tokens": 1000},
		},
	} {
		if err := store.AppendLog(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}

	rerunLogActionNameMigration(t, store)
	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-24 * time.Hour), Limit: 2, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.FilteredTotal != 3 || page.Replied != 1 || page.NotReplied != 1 || page.Pending != 1 || page.Errors != 0 {
		t.Fatalf("counts = %+v, want total/replied/not/pending/errors 3/1/1/1/0", page)
	}
	if len(page.Events) != 2 || page.Events[0].ID != "replied" || page.Events[1].ID != "ignored" {
		t.Fatalf("first page = %#v", page.Events)
	}
	if page.Events[0].SenderName != "测试成员" || page.Events[0].DurationMS != 1500 {
		t.Fatalf("replied detail = %#v", page.Events[0])
	}
	// 缓存命中量要同时出现在单条事件和页面汇总上：界面按「命中 / 输入」算命中率。
	if page.Events[0].CachedInputTokens != 75 || page.CachedInputTokens != 75 {
		t.Fatalf("cached input tokens = event %d / page %d, want 75/75", page.Events[0].CachedInputTokens, page.CachedInputTokens)
	}
	if page.Events[0].CacheRateInputTokens != 100 || page.Events[0].CacheRateCachedInputTokens != 75 || page.Events[1].CacheRateInputTokens != 0 {
		t.Fatalf("event cache rate tokens = %#v / %#v", page.Events[0], page.Events[1])
	}
	if got := page.Events[1].Purposes; len(got) != 1 || got[0] != (InboundEventPurposeUsage{Purpose: "proactive_reply_router", Calls: 1, InputTokens: 20, TotalTokens: 35}) {
		t.Fatalf("ignored purposes = %#v", got)
	}
	if got := page.Events[0].Purposes; len(got) != 1 || got[0] != (InboundEventPurposeUsage{Purpose: "unlabeled", Calls: 1, InputTokens: 100, CachedInputTokens: 75, TotalTokens: 140}) {
		t.Fatalf("replied purposes = %#v", got)
	}
	// 命中率口径剔除了回复触发判断（这里是 ignored 那次 proactive_reply_router）。
	if page.CacheRateInputTokens != 100 || page.CacheRateCachedInputTokens != 75 {
		t.Fatalf("cache rate tokens = %d/%d, want 75/100", page.CacheRateCachedInputTokens, page.CacheRateInputTokens)
	}
	if page.LLMCalls != 2 || page.InputTokens != 120 || page.OutputTokens != 50 || page.TotalTokens != 175 {
		t.Fatalf("token totals = calls:%d input:%d output:%d total:%d, want 2/120/50/175", page.LLMCalls, page.InputTokens, page.OutputTokens, page.TotalTokens)
	}
	if page.Events[0].LLMCalls != 1 || page.Events[0].TotalTokens != 140 {
		t.Fatalf("replied token usage = %#v", page.Events[0])
	}
	if page.Events[1].LLMCalls != 1 || page.Events[1].TotalTokens != 35 {
		t.Fatalf("ignored token usage = %#v", page.Events[1])
	}

	next, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-24 * time.Hour), Limit: 2, Offset: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Events) != 1 || next.Events[0].ID != "pending" {
		t.Fatalf("second page = %#v", next.Events)
	}

	for _, test := range []struct {
		name   string
		filter InboundEventResultFilter
		wantID string
	}{
		{name: "replied", filter: InboundEventResultReplied, wantID: "replied"},
		{name: "not replied", filter: InboundEventResultNotReplied, wantID: "ignored"},
		{name: "pending", filter: InboundEventResultPending, wantID: "pending"},
	} {
		t.Run(test.name, func(t *testing.T) {
			filtered, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-24 * time.Hour), Limit: 1, Offset: 0, Result: test.filter})
			if err != nil {
				t.Fatal(err)
			}
			if filtered.Total != 3 || filtered.FilteredTotal != 1 || len(filtered.Events) != 1 || filtered.Events[0].ID != test.wantID {
				t.Fatalf("filtered page = %+v, events = %#v", filtered, filtered.Events)
			}
		})
	}

	if _, err := store.db.ExecContext(ctx, `
UPDATE inbound_events
SET decision = 'error', processing_error = 'vision request failed'
WHERE id = 'ignored'
`); err != nil {
		t.Fatal(err)
	}
	errorPage, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-24 * time.Hour), Limit: 1, Offset: 0, Result: InboundEventResultError})
	if err != nil {
		t.Fatal(err)
	}
	if errorPage.Total != 3 || errorPage.Errors != 1 || errorPage.FilteredTotal != 1 || len(errorPage.Events) != 1 || errorPage.Events[0].ID != "ignored" {
		t.Fatalf("error page = %+v, events = %#v", errorPage, errorPage.Events)
	}
	if errorPage.NotReplied != 0 || errorPage.Replied+errorPage.NotReplied+errorPage.Pending+errorPage.Errors != errorPage.Total {
		t.Fatalf("result categories are not exclusive: %+v", errorPage)
	}
	if _, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-24 * time.Hour), Limit: 1, Offset: 0, Result: InboundEventResultFilter("unknown")}); err == nil {
		t.Fatal("unsupported event result filter was accepted")
	}
}

func TestAttachInboundEventMemoriesMatchesExactBotAndConversation(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, entry := range []applog.Entry{
		{Action: "memory_retrieved", Target: "same-message", Metadata: map[string]any{
			"message_id": "same-message", "profile_id": "bot-a", "group_id": "group-1", "user_id": "user-1",
			"memories": []map[string]any{{"id": "memory-a", "kind": "fact", "topic": "住址", "content": "住在杭州", "confidence": 0.96}},
		}},
		{Action: "memory_retrieved", Target: "same-message", Metadata: map[string]any{
			"message_id": "same-message", "profile_id": "bot-b", "group_id": "group-1", "user_id": "user-1",
			"memories": []map[string]any{{"id": "memory-b", "kind": "fact", "content": "不应串到另一台机器人"}},
		}},
		{Action: "memory_temporary", Target: "same-message", Metadata: map[string]any{
			"message_id": "same-message", "profile_id": "bot-a", "group_id": "group-1", "user_id": "user-1",
			"memories": []map[string]any{{"id": "state-a", "kind": "private_thread_state", "task_kind": "guess.character", "content": map[string]any{"target": "DIO"}, "version": 2}},
		}},
	} {
		if err := store.AppendLog(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	events := []InboundEventDetail{{MessageID: "same-message", ProfileID: "bot-a", GroupID: "group-1", UserID: "user-1"}}
	if err := store.attachInboundEventMemories(ctx, events); err != nil {
		t.Fatal(err)
	}
	if len(events[0].Memories) != 1 || events[0].Memories[0].ID != "memory-a" || events[0].Memories[0].Content != "住在杭州" {
		t.Fatalf("memories = %#v", events[0].Memories)
	}
	if len(events[0].TemporaryMemories) != 1 || events[0].TemporaryMemories[0].TaskKind != "guess.character" {
		t.Fatalf("temporary memories = %#v", events[0].TemporaryMemories)
	}
}

func TestListInboundEventDetailsRendersStructuredImagesInsteadOfCQText(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-images.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	event := assistant.MessageEvent{
		Platform:  assistant.PlatformOneBotV11,
		Kind:      assistant.EventKindGroup,
		GroupID:   "group-1",
		UserID:    "user-1",
		MessageID: "image-message",
		Time:      time.Now().Unix(),
		RawMessage: "说明 [CQ:image,summary=&#91;第一张&#93;,file=first.gif,url=https://example.com/first.gif]" +
			"[CQ:image,summary=&#91;第二张&#93;,file=second.png,url=https://example.com/second.png]",
		Segments: []assistant.MessageSegment{
			{Type: "text", Data: map[string]string{"text": "说明 "}},
			{Type: "image", Data: map[string]string{"summary": "[第一张]", "cached_file": "/cache/private-first.gif", "url": "https://example.com/first.gif"}},
			{Type: "image", Data: map[string]string{"summary": "[第二张]", "image_unavailable": "true", "url": "https://example.com/second.png"}},
			{Type: "image", Data: map[string]string{"source_type": "video_frame", "cached_file": "/cache/video-frame.jpg"}},
		},
	}
	eventID, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Now().Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	got := page.Events[0]
	if got.Text != "说明" || strings.Contains(got.Text, "CQ:image") {
		t.Fatalf("display text = %q", got.Text)
	}
	if got.Platform != assistant.PlatformOneBotV11 || len(got.Images) != 2 {
		t.Fatalf("event detail = %#v", got)
	}
	if got.Images[0].Index != 1 || got.Images[0].Summary != "[第一张]" || got.Images[0].Unavailable {
		t.Fatalf("first image = %#v", got.Images[0])
	}
	if got.Images[1].Index != 2 || got.Images[1].Summary != "[第二张]" || !got.Images[1].Unavailable {
		t.Fatalf("second image = %#v", got.Images[1])
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "/cache/private-first.gif") || strings.Contains(string(encoded), "example.com/first.gif") {
		t.Fatalf("event detail leaked image source: %s", encoded)
	}

	first, found, err := store.InboundEventImageSegment(ctx, eventID, 1)
	if err != nil || !found || first.Data["cached_file"] != "/cache/private-first.gif" {
		t.Fatalf("first segment found=%v err=%v segment=%#v", found, err, first)
	}
	second, found, err := store.InboundEventImageSegment(ctx, eventID, 2)
	if err != nil || !found || second.Data["image_unavailable"] != "true" {
		t.Fatalf("second segment found=%v err=%v segment=%#v", found, err, second)
	}
	if _, found, err := store.InboundEventImageSegment(ctx, eventID, 3); err != nil || found {
		t.Fatalf("third segment found=%v err=%v", found, err)
	}
}

func TestListInboundEventDetailsFallsBackToProfileDisplayName(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-sender-name.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (user_id, display_name, favorability, message_count, memories, updated_at)
VALUES ('10001', 'Diana', 0, 0, '[]', ?)
`, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES ('profile-name', 'group:20001', 'group', '20001', '10001', 'message-1', '', ?, '测试', '{}', ?)
`, now.Unix(), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('profile-name', 'group:20001', 'group', '20001', '10001', 'message-1', ?, '{}', 0,
  'done', 0, ?, 'ignored', ?, ?, ?)
`, now.Unix(), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Minute), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].SenderName != "Diana" {
		t.Fatalf("events = %#v, want profile display name fallback", page.Events)
	}
}

func TestListInboundEventDetailsIncludesRecallNoticeAndOperator(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-recall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	recall := assistant.MessageEvent{
		Platform:     assistant.PlatformOneBotV11,
		Kind:         assistant.EventKindNotice,
		SubType:      "group_recall",
		Time:         now.Unix(),
		OriginalTime: now.Add(-time.Minute).Unix(),
		GroupID:      "group-1",
		UserID:       "user-1",
		SenderName:   "Alice",
		OperatorID:   "admin-1",
		OperatorName: "Carol",
		OperatorRole: "admin",
		MessageID:    "recalled-message",
		RawMessage:   "被撤回的正文",
	}
	if err := store.AppendMessageEvent(ctx, "group:group-1", recall); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordNoticeEvent(ctx, "group:group-1", recall); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Offset: 0, Result: InboundEventResultNotice})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Notices != 1 || page.NotReplied != 0 || page.FilteredTotal != 1 || len(page.Events) != 1 {
		t.Fatalf("recall page = %+v", page)
	}
	got := page.Events[0]
	if got.Kind != "notice" || got.SubType != "group_recall" || got.Text != "被撤回的正文" || got.SenderName != "Alice" ||
		got.OperatorID != "admin-1" || got.OperatorName != "Carol" || got.OperatorRole != "admin" || got.OriginalTime == nil {
		t.Fatalf("recall event = %#v", got)
	}
}

func TestRestoredSchemaBackfillsPersistedRecallNotices(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "event-recall-backfill.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	recall := assistant.MessageEvent{
		Kind: assistant.EventKindNotice, SubType: "group_recall", Time: now.Unix(),
		GroupID: "group-1", UserID: "user-1", OperatorID: "user-1", MessageID: "old-recall",
		RawMessage: "升级前保存的撤回消息",
	}
	if err := store.AppendMessageEvent(ctx, "group:group-1", recall); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Offset: 0, Result: InboundEventResultNotice})
	if err != nil {
		t.Fatal(err)
	}
	if page.Notices != 1 || len(page.Events) != 1 || page.Events[0].Text != "升级前保存的撤回消息" {
		t.Fatalf("backfilled recalls = %+v", page)
	}
}

func TestListInboundEventDetailsParsesLegacyCQOnlyImage(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "legacy-event-image.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	raw := "[CQ:image,summary=&#91;上吊&#93;,file=sticker.gif,url=https://example.com/sticker.gif]"
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "group-1", UserID: "user-1",
		MessageID: "legacy-image", Time: time.Now().Unix(), RawMessage: raw,
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Now().Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].Text != "" || len(page.Events[0].Images) != 1 || page.Events[0].Images[0].Summary != "[上吊]" {
		t.Fatalf("legacy image event = %#v", page.Events)
	}
}

func TestDescribeEventOutcomeExplainsReplyAndSilence(t *testing.T) {
	cases := map[string]string{
		"replied_direct_followup":      "直接回复了机器人",
		"ignored_member_level":         "最低回复等级",
		"ignored_response_suppression": "临时响应限制期",
		"ignored_ai_reply_loop":        "空转",
		"ignored_stale":                "离线恢复窗口",
		"dropped_outbound_delivery":    "投递失败",
	}
	for outcome, expected := range cases {
		_, reason, _ := assistant.DescribeEventOutcome(outcome)
		if !strings.Contains(reason, expected) {
			t.Fatalf("outcome %q reason = %q, want %q", outcome, reason, expected)
		}
	}
}

func TestRecordInboundEventAuditPersistsDecisionReasonAndReply(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	event := assistant.MessageEvent{
		Kind:       assistant.EventKindGroup,
		GroupID:    "group-1",
		UserID:     "user-1",
		MessageID:  "message-1",
		RawMessage: "这个问题怎么解决",
		Time:       time.Now().Unix(),
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	item, ok, err := store.ClaimNextInboundEvent(ctx, "audit-test", time.Now().Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, item.ID, "audit-test", "replied_proactive"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind:      event.Kind,
		GroupID:   event.GroupID,
		UserID:    event.UserID,
		MessageID: event.MessageID,
		Decision:  "replied",
		Reason:    "主动回复判断允许回复：问题明确且可回答",
		Reply:     "可以先检查错误日志。",
		Duration:  1340,
	}); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Now().Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	got := page.Events[0]
	if got.Decision != "replied" || got.Reason != "主动回复判断允许回复：问题明确且可回答" || got.Reply != "可以先检查错误日志。" || got.DurationMS != 1340 {
		t.Fatalf("audit detail = %#v", got)
	}
}

func TestInboundDeliveryAuditTracksAckAndSelfEcho(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "delivery-audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "group-1", UserID: "user-1",
		MessageID: "source-message", Time: time.Now().Unix(),
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:group-1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	for _, stage := range []assistant.OutboundDeliveryStage{
		assistant.OutboundDeliveryGenerated,
		assistant.OutboundDeliverySendAttempted,
		assistant.OutboundDeliveryAcknowledged,
	} {
		messageID := ""
		if stage == assistant.OutboundDeliveryAcknowledged {
			messageID = "outbound-42"
		}
		if err := store.RecordInboundEventDelivery(ctx, event, stage, messageID, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordInboundEventDelivery(ctx, event, assistant.OutboundDeliveryAcknowledged, "outbound-43", ""); err != nil {
		t.Fatal(err)
	}
	echo := assistant.MessageEvent{Kind: assistant.EventKindGroup, GroupID: "group-1", MessageID: "outbound-43"}
	if err := store.RecordInboundEventSelfEcho(ctx, echo, time.Now()); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: time.Now().Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	got := page.Events[0]
	if got.DeliveryStage != string(assistant.OutboundDeliveryEchoPersisted) || got.OutboundMessageID != "outbound-42,outbound-43" ||
		got.ReplyGeneratedAt == nil || got.SendAttemptedAt == nil || got.SendAckedAt == nil || got.SelfEchoAt == nil || got.DeliveryError != "" {
		t.Fatalf("delivery detail = %#v", got)
	}
}

func TestErrorRepliedRequiresDeliveryEvidenceForRepliedCount(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "error-delivery-count.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	now := time.Now()
	for index, stage := range []string{"", string(assistant.OutboundDeliveryAcknowledged)} {
		id := fmt.Sprintf("error-%d", index)
		_, err := store.db.Exec(`
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, delivery_stage, created_at, updated_at, completed_at
) VALUES (?, 'group:g', 'group', 'g', 'u', ?, ?, '{}', 0, 'done', 1, ?, 'error_replied', ?, ?, ?, ?)
`, id, id, now.Unix(), now.UnixNano(), stage, now.UnixNano(), now.UnixNano(), now.UnixNano())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(`UPDATE inbound_events SET decision = 'replied' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if page.Replied != 1 || page.NotReplied != 0 || page.Errors != 1 {
		t.Fatalf("counts = replied=%d not=%d errors=%d", page.Replied, page.NotReplied, page.Errors)
	}
	errorPage, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Offset: 0, Result: InboundEventResultError})
	if err != nil {
		t.Fatal(err)
	}
	if len(errorPage.Events) != 1 || errorPage.Events[0].ID != "error-0" {
		t.Fatalf("error events = %#v", errorPage.Events)
	}
}

// 事件列表里的 @ 只有一串账号看不出提到了谁。昵称按「最近一次发言的群名片 →
// 全局资料显示名」解析后补进正文。
func TestListInboundEventDetailsResolvesMentionNicknames(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-mentions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	stamp := now.Format(time.RFC3339Nano)

	// 90001 只有全局资料名；4200000001 还发过言，群名片应当优先。
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (user_id, display_name, favorability, message_count, memories, updated_at)
VALUES ('90001', '小满', 0, 0, '[]', ?), ('4200000001', '全局名', 0, 0, '[]', ?)
`, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES ('older-card', 'group:104970', 'group', '104970', '4200000001', 'm-old', '旧名片', ?, '早些时候', '{}', ?),
       ('latest-card', 'group:104970', 'group', '104970', '4200000001', 'm-new', '群名片', ?, '刚刚', '{}', ?)
`, now.Add(-time.Hour).Unix(), stamp, now.Unix(), stamp); err != nil {
		t.Fatal(err)
	}

	payload, err := json.Marshal(assistant.MessageEvent{
		Kind: "group", GroupID: "104970", UserID: "10001",
		Segments: []assistant.MessageSegment{
			{Type: "at", Data: map[string]string{"qq": "90001"}},
			{Type: "at", Data: map[string]string{"qq": "4200000001"}},
			{Type: "at", Data: map[string]string{"qq": "9999999999"}},
			{Type: "text", Data: map[string]string{"text": "少回复点"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES ('mention', 'group:104970', 'group', '104970', '10001', 'message-1', '发起人', ?, '', ?, ?)
`, now.Unix(), string(payload), stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('mention', 'group:104970', 'group', '104970', '10001', 'message-1', ?, '{}', 0,
  'done', 0, ?, 'replied', ?, ?, ?)
`, now.Unix(), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Minute), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	for _, event := range page.Events {
		if event.ID == "mention" {
			text = event.Text
		}
	}
	if !strings.Contains(text, "@小满（90001）") {
		t.Fatalf("profile display name not applied: %q", text)
	}
	// 群名片比全局资料名更贴近群里看到的称呼，而且要取最近一次的。
	if !strings.Contains(text, "@群名片（4200000001）") {
		t.Fatalf("latest sender card not preferred: %q", text)
	}
	// 查不到昵称时仍退回纯号码，不能把提及整个吞掉。
	if !strings.Contains(text, "@9999999999") {
		t.Fatalf("unknown mention should keep the bare id: %q", text)
	}
	if !strings.Contains(text, "少回复点") {
		t.Fatalf("message body missing: %q", text)
	}
}

// 群等级要从事件 payload 里带到详情上：回复门槛按等级卡人，排查「这条为什么没回」
// 时得能直接看到当时的等级，而不是回群里翻资料卡。
func TestInboundEventDetailExposesSenderGroupLevel(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "sender-level.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	event := assistant.MessageEvent{
		Time:             now.Unix(),
		Kind:             assistant.EventKindGroup,
		GroupID:          "g1",
		UserID:           "u1",
		MessageID:        "m1",
		SenderName:       "Alice",
		SenderRole:       "admin",
		SenderLevel:      16,
		SenderLevelLabel: "冒泡",
		RawMessage:       "在吗",
	}
	// 先入队再落历史：反过来的话入队会把这条当成已处理的重复消息直接丢掉。
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:g1", event); err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	if err := store.AppendMessageEvent(ctx, "group:g1", event); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	got := page.Events[0]
	if got.SenderLevel != 16 || got.SenderLevelLabel != "冒泡" || got.SenderRole != "admin" {
		t.Fatalf("sender level fields = %d / %q / %q", got.SenderLevel, got.SenderLevelLabel, got.SenderRole)
	}
}

// 群筛选要同时作用在列表和两个计数上：顶部统计说的是全部事件、下面列的却是
// 一个群，两个数字对不上就没法用。
func TestListInboundEventDetailsFiltersByGroup(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-group-filter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now()
	seed := []struct {
		id      string
		groupID string
	}{
		{"g1-a", "111"},
		{"g1-b", "111"},
		{"g2-a", "222"},
		{"private", ""},
	}
	for _, item := range seed {
		createdAt := now.UnixNano()
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES (?, ?, 'group', ?, 'u1', ?, ?, '{}', 0, ?, 0, ?, 'replied', ?, ?, ?)
`, item.id, "group:"+item.groupID, item.groupID, item.id, now.Unix(), inboundStatusDone, createdAt, createdAt, createdAt, createdAt); err != nil {
			t.Fatal(err)
		}
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, GroupID: "111"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 {
		t.Fatalf("events = %d, want 2", len(page.Events))
	}
	for _, event := range page.Events {
		if event.GroupID != "111" {
			t.Fatalf("leaked event from group %q", event.GroupID)
		}
	}
	if page.Total != 2 || page.FilteredTotal != 2 {
		t.Fatalf("total = %d, filtered = %d, want 2/2", page.Total, page.FilteredTotal)
	}

	// 不筛群时四条都在，证明上面的 2 是筛出来的而不是本来就只有两条。
	all, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 4 {
		t.Fatalf("total without filter = %d, want 4", all.Total)
	}

	groups, err := store.ListInboundEventGroups(ctx, now.Add(-time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	// 只列真有事件的群，按事件数从多到少；私聊没有群号，不该出现在筛选器里。
	if len(groups) != 2 || groups[0].GroupID != "111" || groups[0].Events != 2 || groups[1].GroupID != "222" {
		t.Fatalf("groups = %#v", groups)
	}
}

// 多机器人部署里，控制台按机器人筛事件必须走 SQL：profile_id 以前只躺在 payload
// 里，分页时前端筛会漏掉不在本页的记录。
func TestListInboundEventDetailsFiltersByProfile(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-profile.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	insert := func(id, profileID string, at time.Time) {
		t.Helper()
		createdAt := at.UnixNano()
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, profile_id, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES (?, ?, 'group', ?, 'g1', 'u1', ?, ?, '{}', 0, 'done', 0, ?, 'replied', ?, ?, ?)
`, id, "group:g1", profileID, id, at.Unix(), createdAt, createdAt, createdAt, createdAt); err != nil {
			t.Fatal(err)
		}
	}
	insert("onebot-1", "profile-onebot", now.Add(-10*time.Minute))
	insert("onebot-2", "profile-onebot", now.Add(-20*time.Minute))
	insert("telegram-1", "profile-telegram", now.Add(-30*time.Minute))

	all, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 || len(all.Events) != 3 {
		t.Fatalf("unscoped total=%d events=%d", all.Total, len(all.Events))
	}

	scoped, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50, ProfileID: "profile-onebot"})
	if err != nil {
		t.Fatal(err)
	}
	// 顶部统计和列表必须说的是同一批事件，否则数字和内容对不上。
	if scoped.Total != 2 || len(scoped.Events) != 2 {
		t.Fatalf("scoped total=%d events=%d", scoped.Total, len(scoped.Events))
	}
	for _, event := range scoped.Events {
		if event.ID == "telegram-1" {
			t.Fatalf("scoped listing leaked another profile: %#v", scoped.Events)
		}
	}
}

// 老库升级：profile_id 列是后加的，历史事件的来源只在 payload 里，迁移必须把它
// 回填出来，否则升级前的事件在按机器人筛选时会全部消失。
func TestInboundEventProfileBackfillFromPayload(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "event-backfill.db")
	store, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('legacy', 'group:g1', 'group', 'g1', 'u1', 'legacy', ?, ?, 0, 'done', 0, ?, 'replied', ?, ?, ?)
`, now.Unix(), `{"profile_id":"profile-onebot"}`, now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}
	// 模拟升级前的库：把列清空，再跑一次迁移。
	if _, err := store.db.ExecContext(ctx, `UPDATE inbound_events SET profile_id = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_inbound_events_profile_order`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE inbound_events DROP COLUMN profile_id`); err != nil {
		t.Fatal(err)
	}
	if err := store.addInboundEventProfileColumn(); err != nil {
		t.Fatal(err)
	}

	scoped, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50, ProfileID: "profile-onebot"})
	if err != nil {
		t.Fatal(err)
	}
	if scoped.Total != 1 || len(scoped.Events) != 1 || scoped.Events[0].ID != "legacy" {
		t.Fatalf("backfilled listing = %#v", scoped)
	}
	_ = store.Close()
}

// 两台机器人都见过同一个人时，事件列表不能把他的事件列两遍。
//
// user_profiles 的主键是 (bot_profile_id, user_id)，同一个 user_id 每台机器人各一行。
// 列表查询 LEFT JOIN 这张表却只按 user_id 匹配，于是每条事件被乘上这个人的画像行数；
// 而顶部计数根本不 join，两个数字对不上——界面上就是「已显示 36 / 22」加上重复的行。
func TestListInboundEventDetailsDoesNotDuplicatePerBotProfile(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-dup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	stamp := now.Format(time.RFC3339Nano)

	// 同一个 user_id 在两台机器人下各有一份画像，显示名还不一样。
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (bot_profile_id, user_id, display_name, favorability, message_count, memories, updated_at)
VALUES ('bot-a', '30002', 'A 认识的名字', 0, 0, '[]', ?),
       ('bot-b', '30002', 'B 认识的名字', 0, 0, '[]', ?)
`, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	payload, err := json.Marshal(assistant.MessageEvent{
		Kind: "group", GroupID: "20002", UserID: "30002", ProfileID: "bot-a", RawMessage: "[图片]",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (id, session, kind, profile_id, group_id, user_id, message_id, event_time, payload, priority, status, attempts, available_at, outcome, created_at, updated_at)
VALUES ('evt-1', 'group:20002', 'group', 'bot-a', '20002', '30002', '30005', ?, ?, 0, 'done', 1, ?, 'ignored', ?, ?)
`, now.Unix(), string(payload), now.Unix(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("列表返回了 %d 条，应当只有 1 条：%+v", len(page.Events), page.Events)
	}
	if page.FilteredTotal != int64(len(page.Events)) {
		t.Fatalf("计数 %d 和列表 %d 对不上", page.FilteredTotal, len(page.Events))
	}
	// 名字要取这条事件所属机器人的那一份，不能串到另一台去。
	if page.Events[0].SenderName != "A 认识的名字" {
		t.Fatalf("SenderName = %q，应当用 bot-a 的画像", page.Events[0].SenderName)
	}
}

// 多机器人之前写的画像 bot_profile_id 是空串。这次把 join 换成按机器人取，
// 不能顺手把这些老数据的昵称丢掉——事件带着 profile_id，画像却没有，仍要兜住。
func TestListInboundEventDetailsFallsBackToLegacyUnscopedProfile(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	stamp := now.Format(time.RFC3339Nano)

	if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (bot_profile_id, user_id, display_name, favorability, message_count, memories, updated_at)
VALUES ('', '30002', '老数据里的名字', 0, 0, '[]', ?)
`, stamp); err != nil {
		t.Fatal(err)
	}

	payload, err := json.Marshal(assistant.MessageEvent{
		Kind: "group", GroupID: "20002", UserID: "30002", ProfileID: "bot-a", RawMessage: "[图片]",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (id, session, kind, profile_id, group_id, user_id, message_id, event_time, payload, priority, status, attempts, available_at, outcome, created_at, updated_at)
VALUES ('evt-legacy', 'group:20002', 'group', 'bot-a', '20002', '30002', 'm-1', ?, ?, 0, 'done', 1, ?, 'ignored', ?, ?)
`, now.Unix(), string(payload), now.Unix(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("列表返回了 %d 条：%+v", len(page.Events), page.Events)
	}
	if page.Events[0].SenderName != "老数据里的名字" {
		t.Fatalf("SenderName = %q，老数据的昵称应当仍然兜得住", page.Events[0].SenderName)
	}
}

// 就算在界面上只选了其中一台机器人，重复照样发生：筛选本身是生效的（另一台的事件
// 不会出现），但另一台的画像行仍然会把这条事件扇成两行，其中一行顶着另一台认识的
// 名字——看起来就像两台都冒出来了。
//
// 修之前这个场景返回：[evt-tg/QQ 那台认识的, evt-tg/TG 那台认识的]，而 FilteredTotal=1。
func TestListInboundEventDetailsUnderBotScopeStaysSingleRow(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	stamp := now.Format(time.RFC3339Nano)

	if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (bot_profile_id, user_id, display_name, favorability, message_count, memories, updated_at)
VALUES ('bot-qq', '30002', 'QQ 那台认识的', 0, 0, '[]', ?),
       ('bot-tg', '30002', 'TG 那台认识的', 0, 0, '[]', ?)
`, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	add := func(id string, profileID string) {
		t.Helper()
		payload, err := json.Marshal(assistant.MessageEvent{Kind: "group", GroupID: "20002", UserID: "30002", ProfileID: profileID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (id, session, kind, profile_id, group_id, user_id, message_id, event_time, payload, priority, status, attempts, available_at, outcome, created_at, updated_at)
VALUES (?, 'group:20002', 'group', ?, '20002', '30002', ?, ?, ?, 0, 'done', 1, ?, 'ignored', ?, ?)
`, id, profileID, id, now.Unix(), string(payload), now.Unix(), now.UnixNano(), now.UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	add("evt-tg", "bot-tg")
	add("evt-qq", "bot-qq")

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 50, ProfileID: "bot-tg"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("只选一台机器人时返回了 %d 条：%+v", len(page.Events), page.Events)
	}
	if page.Events[0].ID != "evt-tg" {
		t.Fatalf("筛选没生效，返回的是 %q", page.Events[0].ID)
	}
	if page.Events[0].SenderName != "TG 那台认识的" {
		t.Fatalf("SenderName = %q，应当是选中那台认识的名字", page.Events[0].SenderName)
	}
	if page.FilteredTotal != int64(len(page.Events)) {
		t.Fatalf("计数 %d 和列表 %d 对不上", page.FilteredTotal, len(page.Events))
	}
}

// 事件列表的正文要把 at 和引用都渲染成人能读的样子：@ 补昵称由 applyMentionNames
// 负责；引用不再夹在正文里，单独下发成 Quote，写清回的是谁的哪句话。
func TestListInboundEventDetailsRendersMentionsAndReplies(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-markers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	for _, seed := range []struct{ userID, displayName string }{
		{"90001", "小明"},
		{"10002", "阿花"},
	} {
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO user_profiles (user_id, display_name, favorability, message_count, memories, updated_at)
VALUES (?, ?, 0, 0, '[]', ?)
`, seed.userID, seed.displayName, now.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}

	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "10003", MessageID: "message-1",
		SenderName: "阿强", Time: now.Unix(),
		Segments: []assistant.MessageSegment{
			{Type: "reply", Data: map[string]string{"id": "message-0"}},
			{Type: "at", Data: map[string]string{"qq": "90001"}},
			{Type: "text", Data: map[string]string{"text": "你也去吗"}},
		},
		Quoted: &assistant.QuotedMessage{
			MessageID: "message-0", UserID: "10002",
			Segments: []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "下周要去上海出差"}}},
		},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES ('markers', 'group:20001', 'group', '20001', '10003', 'message-1', '阿强', ?, ?, ?, ?)
`, now.Unix(), "<diana-quote id=\"message-0\"/>@90001 你也去吗", string(payload), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('markers', 'group:20001', 'group', '20001', '10003', 'message-1', ?, ?, 0,
  'done', 0, ?, 'replied', ?, ?, ?)
`, now.Unix(), string(payload), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Minute), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	want := "@小明（90001） 你也去吗"
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v", page.Events)
	}
	if page.Events[0].Text != want {
		t.Fatalf("text = %q, want %q", page.Events[0].Text, want)
	}
	wantQuote := assistant.DisplayQuote{MessageID: "message-0", UserID: "10002", SenderName: "阿花", Text: "下周要去上海出差"}
	if quote := page.Events[0].Quote; quote == nil || *quote != wantQuote {
		t.Fatalf("quote = %#v, want %#v", quote, wantQuote)
	}
}

// message_events.sender_name 和画像的显示名都空时，列表上不该只剩一串账号：payload
// 里存着这条消息发出去那一刻的群名片。
func TestListInboundEventDetailsFallsBackToPayloadSenderName(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-payload-name.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	event := assistant.MessageEvent{
		Kind: assistant.EventKindGroup, GroupID: "20001", UserID: "30001", MessageID: "message-1",
		SenderName: "吊图吧群友", Time: now.Unix(),
		Segments: []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "昨天打手打了十几个小时"}}},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, sender_name, event_time, text, payload, created_at)
VALUES ('payload-name', 'group:20001', 'group', '20001', '30001', 'message-1', '', ?, ?, ?, ?)
`, now.Unix(), "昨天打手打了十几个小时", string(payload), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('payload-name', 'group:20001', 'group', '20001', '30001', 'message-1', ?, ?, 0,
  'done', 0, ?, 'ignored', ?, ?, ?)
`, now.Unix(), string(payload), now.UnixNano(), now.UnixNano(), now.UnixNano(), now.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Minute), Limit: 10, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].SenderName != "吊图吧群友" {
		t.Fatalf("events = %#v, want payload sender name", page.Events)
	}
}

func TestListInboundEventDetailsExposesCurrentEditedRevision(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "event-edited-revision.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	sentAt := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	editAt := sentAt.Add(3 * time.Minute)
	original := assistant.MessageEvent{
		Platform: assistant.PlatformTelegram, Kind: assistant.EventKindGroup,
		GroupID: "20001", UserID: "30001", MessageID: "message-edited", Time: sentAt.Unix(),
		RawMessage: "初稿正文",
		Segments:   []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "初稿正文"}}},
	}
	edited := original
	edited.Edited = true
	edited.EditTime = editAt.Unix()
	edited.RawMessage = "修改后正文"
	edited.Segments = []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "修改后正文"}}}
	originalPayload, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	editedPayload, err := json.Marshal(edited)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO message_events (id, session, kind, group_id, user_id, message_id, event_time, text, payload, created_at)
VALUES ('edited-detail', 'group:20001', 'group', '20001', '30001', 'message-edited', ?, '修改后正文', ?, ?)
`, sentAt.Unix(), string(editedPayload), sentAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO inbound_events (
  id, session, kind, group_id, user_id, message_id, event_time, payload, priority,
  status, attempts, available_at, outcome, created_at, updated_at, completed_at
)
VALUES ('edited-detail', 'group:20001', 'group', '20001', '30001', 'message-edited', ?, ?, 0,
  'done', 1, ?, 'handled', ?, ?, ?)
`, sentAt.Unix(), string(originalPayload), sentAt.UnixNano(), sentAt.UnixNano(), sentAt.UnixNano(), sentAt.UnixNano()); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: sentAt.Add(-time.Minute), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("events = %#v, want one edited event", page.Events)
	}
	got := page.Events[0]
	if !got.Edited || got.EditTime == nil || !got.EditTime.Equal(editAt) {
		t.Fatalf("edited metadata = Edited:%v EditTime:%v, want true/%s", got.Edited, got.EditTime, editAt)
	}
	if got.Text != "修改后正文" {
		t.Fatalf("text = %q, want current edited revision", got.Text)
	}
	if !got.At.Equal(sentAt) {
		t.Fatalf("event time = %s, want original send time %s", got.At, sentAt)
	}
	for _, term := range []string{"初稿正文", "修改后正文"} {
		searched, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: sentAt.Add(-time.Minute), Limit: 10, Search: term})
		if err != nil {
			t.Fatalf("search %q: %v", term, err)
		}
		if len(searched.Events) != 1 || searched.Events[0].ID != got.ID {
			t.Fatalf("search %q events = %#v, want edited event", term, searched.Events)
		}
	}
}

func TestListInboundEventDetailsRestoresQQOfficialSelfMention(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "qq-official-self-at.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now()
	// 机器人早先的自发回推消息提供机器人的显示名。
	if err := store.AppendMessageEvent(ctx, "group:G1", assistant.MessageEvent{
		Platform:   assistant.PlatformQQOfficial,
		Kind:       assistant.EventKindGroup,
		GroupID:    "G1",
		UserID:     "bot-self-id",
		SenderName: "虹夏",
		MessageID:  "m-self",
		RawMessage: "在的",
		Time:       now.Add(-time.Minute).Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// 历史入库的 QQ 官方 @ 消息没有 at 段、只有 ToMe=true。
	atEvent := assistant.MessageEvent{
		Platform:   assistant.PlatformQQOfficial,
		Kind:       assistant.EventKindGroup,
		GroupID:    "G1",
		UserID:     "member-1",
		SelfID:     "bot-self-id",
		SenderName: "小满",
		MessageID:  "m-at-self",
		RawMessage: "帮我查下天气",
		Segments:   []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "帮我查下天气"}}},
		ToMe:       true,
		Time:       now.Unix(),
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:G1", atEvent); err != nil || !inserted {
		t.Fatalf("enqueue atEvent inserted=%v err=%v", inserted, err)
	}

	// 纯引用机器人发言（没有 @）虽然 ToMe=true，不应补出假的 @ 前缀。
	quoteEvent := assistant.MessageEvent{
		Platform:   assistant.PlatformQQOfficial,
		Kind:       assistant.EventKindGroup,
		GroupID:    "G1",
		UserID:     "member-1",
		SelfID:     "bot-self-id",
		SenderName: "小满",
		MessageID:  "m-quote-self",
		RawMessage: "那明天呢",
		Segments:   []assistant.MessageSegment{{Type: "text", Data: map[string]string{"text": "那明天呢"}}},
		Quoted:     &assistant.QuotedMessage{MessageID: "m-self", UserID: "bot-self-id", RawMessage: "在的"},
		ToMe:       true,
		Time:       now.Add(time.Second).Unix(),
	}
	if _, inserted, err := store.EnqueueInboundEvent(ctx, "group:G1", quoteEvent); err != nil || !inserted {
		t.Fatalf("enqueue quoteEvent inserted=%v err=%v", inserted, err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 {
		t.Fatalf("events = %#v, want 2 events", page.Events)
	}
	if page.Events[0].Text != "那明天呢" {
		t.Fatalf("quote event text = %q, want plain text without synthetic @", page.Events[0].Text)
	}
	if page.Events[1].Text != "@虹夏（bot-self-id） 帮我查下天气" {
		t.Fatalf("at event text = %q, want restored @虹夏（bot-self-id） prefix", page.Events[1].Text)
	}
}

func TestListInboundEventDetailsScopesTokensByProfileAndCollisionSafeMessageID(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "scoped-event-tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now()
	// Telegram 两个不同群里出现相同的短数字 message_id="42"，且属于不同机器人。
	evA := assistant.MessageEvent{
		Platform: assistant.PlatformTelegram, ProfileID: "bot-a", Kind: assistant.EventKindGroup,
		GroupID: "-1001", UserID: "u1", MessageID: "42", RawMessage: "群一消息", Time: now.Unix(),
	}
	evB := assistant.MessageEvent{
		Platform: assistant.PlatformTelegram, ProfileID: "bot-b", Kind: assistant.EventKindGroup,
		GroupID: "-1002", UserID: "u2", MessageID: "42", RawMessage: "群二消息", Time: now.Add(time.Second).Unix(),
	}
	if _, _, err := store.EnqueueInboundEvent(ctx, "group:-1001", evA); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.EnqueueInboundEvent(ctx, "group:-1002", evB); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendLog(ctx, AppLogEntry{
		Action: "llm_usage", Target: "42", CreatedAt: now.UTC(),
		Metadata: map[string]any{"profile_id": "bot-a", "group_id": "-1001", "user_id": "u1", "message_id": "42", "input_tokens": 100, "output_tokens": 20, "total_tokens": 120, "model": "model-a", "purpose": "reply"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendLog(ctx, AppLogEntry{
		Action: "llm_usage", Target: "42", CreatedAt: now.Add(time.Second).UTC(),
		Metadata: map[string]any{"profile_id": "bot-b", "group_id": "-1002", "user_id": "u2", "message_id": "42", "input_tokens": 500, "output_tokens": 50, "total_tokens": 550, "model": "model-b", "purpose": "reply"},
	}); err != nil {
		t.Fatal(err)
	}

	pageA, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, ProfileID: "bot-a"})
	if err != nil {
		t.Fatal(err)
	}
	if pageA.TotalTokens != 120 || len(pageA.Events) != 1 || pageA.Events[0].TotalTokens != 120 {
		t.Fatalf("bot-a scoped page = total:%d events:%#v, want 120 tokens isolated from bot-b", pageA.TotalTokens, pageA.Events)
	}
}

func TestListInboundEventDetailsSplitsParkedProactiveQueuedAndGenerating(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "parked-pending.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().Truncate(time.Second)
	event := assistant.MessageEvent{
		Kind:       assistant.EventKindGroup,
		GroupID:    "g1",
		UserID:     "u1",
		MessageID:  "m-parked",
		SenderName: "群友",
		RawMessage: "这条刚评中正在生成",
		Time:       now.Unix(),
	}
	id, inserted, err := store.EnqueueInboundEvent(ctx, "group:g1", event)
	if err != nil || !inserted {
		t.Fatalf("enqueue inserted=%v err=%v", inserted, err)
	}
	if _, ok, err := store.ClaimNextInboundEvent(ctx, "worker-1", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.CompleteInboundEvent(ctx, id, "worker-1", parkedProactiveRouteOutcome); err != nil {
		t.Fatal(err)
	}
	// 刚挂进接话评分等待批、还没评：decision=pending，算「等待处理」。
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind:      assistant.EventKindGroup,
		GroupID:   "g1",
		UserID:    "u1",
		MessageID: "m-parked",
		Outcome:   parkedProactiveRouteOutcome,
		Decision:  "pending",
		Reason:    "排队等接话判断：等群里安静下来，和前后几条一起判断一次要不要接话。评完这里会换成结论",
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if queued.Total != 1 || queued.Pending != 1 || queued.Processing != 0 || queued.NotReplied != 0 {
		t.Fatalf("counts while queued = %+v, want total/pending/processing/not 1/1/0/0", queued)
	}

	// 评中目标、进入 Agent 生成前记为 decision=processing，算「处理中」。
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind:      assistant.EventKindGroup,
		GroupID:   "g1",
		UserID:    "u1",
		MessageID: "m-parked",
		Outcome:   parkedProactiveRouteOutcome,
		Decision:  "processing",
		Reason:    "已通过接话评分，正在生成回复",
	}); err != nil {
		t.Fatal(err)
	}

	page, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Processing != 1 || page.Pending != 0 || page.NotReplied != 0 || page.Replied != 0 {
		t.Fatalf("counts during generation = %+v, want total/processing/pending/not/replied 1/1/0/0/0", page)
	}
	processingPage, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Result: InboundEventResultProcessing})
	if err != nil {
		t.Fatal(err)
	}
	if len(processingPage.Events) != 1 || processingPage.Events[0].MessageID != "m-parked" || processingPage.Events[0].Decision != "processing" {
		t.Fatalf("processing filter events = %#v", processingPage.Events)
	}
	notRepliedPage, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10, Result: InboundEventResultNotReplied})
	if err != nil {
		t.Fatal(err)
	}
	if len(notRepliedPage.Events) != 0 {
		t.Fatalf("generating proactive event must not appear in not_replied filter: %#v", notRepliedPage.Events)
	}

	// 最终回复落库后应正常覆写为已回复。
	if err := store.RecordInboundEventAudit(ctx, assistant.EventRecord{
		Kind:      assistant.EventKindGroup,
		GroupID:   "g1",
		UserID:    "u1",
		MessageID: "m-parked",
		Outcome:   "replied_proactive",
		Decision:  "replied",
		Handled:   true,
		Reply:     "来了",
	}); err != nil {
		t.Fatal(err)
	}
	after, err := store.ListInboundEventDetails(ctx, InboundEventQuery{Since: now.Add(-time.Hour), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if after.Total != 1 || after.Replied != 1 || after.Pending != 0 || after.NotReplied != 0 {
		t.Fatalf("counts after reply = %+v, want total/replied/pending/not 1/1/0/0", after)
	}
}
