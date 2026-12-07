// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRepositoryWatchCommentsWindowPaginationAndRendering(t *testing.T) {
	since := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("since") != since.Format(time.RFC3339) {
			t.Errorf("wrong since: %s", r.URL.RawQuery)
		}
		comment := func(body, author string, created, updated time.Time) map[string]any {
			return map[string]any{"body": body, "user": map[string]string{"login": author}, "created_at": created, "updated_at": updated, "html_url": "https://github.com/acme/demo/issues/7#issuecomment-123"}
		}
		var rows []map[string]any
		switch {
		case strings.Contains(r.URL.Path, "/pulls/"):
			rows = append(rows, comment("审查意见", "reviewer", since.Add(time.Hour), since.Add(time.Hour)))
		case r.URL.Query().Get("page") == "1":
			for i := 0; i < 100; i++ {
				rows = append(rows, comment("旧评论", "old", since, since))
			}
		default:
			rows = append(rows, comment("新增正文", "alice", since.Add(time.Hour), since.Add(time.Hour)), comment("编辑后的正文", "bob", since.Add(-time.Hour), since.Add(2*time.Hour)), comment("屏蔽内容", "blocked", since, since.Add(time.Hour)))
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer server.Close()
	p := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	got, truncated, err := p.fetchRepositoryComments(context.Background(), "acme/demo", 7, true, since, []string{"blocked"}, SettingValues{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || truncated || calls != 3 {
		t.Fatalf("comments=%+v truncated=%v calls=%d", got, truncated, calls)
	}
	if !got[2].Edited {
		t.Fatal("edited comment not identified")
	}
	text := renderRepositoryWatchChanges(repositoryWatchChange{PullRequests: []repositoryWatchPullRequest{{Number: 7, Status: "updated", Comments: got}}})
	for _, want := range []string{"新增评论", "编辑评论", "新增正文", "编辑后的正文", "代码审查", "#issuecomment-123"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s: %s", want, text)
		}
	}
	for _, bad := range []string{"旧评论", "屏蔽内容"} {
		if strings.Contains(text, bad) {
			t.Errorf("unexpected %s", bad)
		}
	}
	masked := maskRepositoryWatchComments(got)
	if masked[0].Author != "" || masked[0].URL != "" || got[0].Author == "" {
		t.Fatal("mask mutates source or exposes author")
	}
	got, truncated, err = p.fetchRepositoryComments(context.Background(), "acme/demo", 7, true, since, nil, SettingValues{repositoryWatchSettingLimit: 1})
	if err != nil || !truncated || len(got) != 1 || !strings.Contains(renderRepositoryWatchComments(got, truncated), "还有评论未列出") {
		t.Fatalf("limit: %+v %v %v", got, truncated, err)
	}
}

func TestRepositoryWatchCommentFailureDoesNotReturnCheckpoint(t *testing.T) {
	at := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/comments") {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 7, "title": "discussion", "state": "open", "created_at": at.Add(-time.Hour), "updated_at": at.Add(time.Hour)}})
	}))
	defer server.Close()
	p := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	change, err := p.checkSelected(context.Background(), "acme/demo", "", repositoryWatchSnapshot{IssueCursor: at.Format(time.RFC3339) + "#7"}, repositoryWatchSelection{Issues: true}, SettingValues{})
	if err == nil || change.Snapshot.IssueCursor != "" {
		t.Fatalf("failed comments advanced checkpoint: %+v %v", change, err)
	}
}

func TestRepositoryWatchCommentNotificationQuotesPersistedAnchor(t *testing.T) {
	for _, mode := range []ReplyDecorationMode{ReplyDecorationAuto, ReplyDecorationOn, ReplyDecorationOff} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			channel := &recordingChannel{}
			runtime := NewRuntime(BotConfig{ReplyReferenceMode: mode}, channel, NewPluginManager(), nil, &stubReminderStore{}, nil, nil)
			item := Reminder{ID: "watch-comments", Kind: ReminderKindRepositoryWatch, Platform: "onebot", GroupID: "20005", OwnerID: "10001", Repository: "acme/demo", NotificationEnabled: true, WatchIssues: true, IntervalSeconds: 600}
			target := repositoryWatchDeliveryTargets(item)[0]
			item.WatchAnchorsJSON = encodeRepositoryWatchAnchors([]repositoryWatchAnchor{{Key: repositoryWatchAnchorKey(messageEventDeliveryKey(target), "issue", 7), MessageID: "-537955529"}})
			change := repositoryWatchChange{Issues: []repositoryWatchIssue{{Number: 7, Status: "updated", Comments: []repositoryWatchComment{{Body: "编辑后正文", Edited: true}}}}}
			message := renderRepositoryWatchChanges(change)
			_ = runtime.reminders.SaveReminders([]Reminder{item})
			if err := runtime.storeRepositoryWatchProgress(item.ID, repositoryWatchSnapshot{}, message, "", &change); err != nil {
				t.Fatal(err)
			}
			saved := runtime.reminders.Reminders()[0]
			if saved.PendingRepositoryAnchorsJSON == "" || strings.Contains(saved.PendingRepositoryAnchorsJSON, "编辑后正文") {
				t.Fatal("pending anchors not stored minimally")
			}
			// 模拟重启后的补投：运行时没有原通知的短期历史，只剩持久化锚点。
			if err := runtime.sendRepositoryWatch(context.Background(), saved, message); err != nil {
				t.Fatal(err)
			}
			sent := channel.sentSnapshot()
			if len(sent) != 1 || sent[0].ReplyMessageID != "-537955529" || !strings.Contains(sent[0].Text, "编辑后正文") {
				t.Fatalf("notification lost reference/body: %+v", sent)
			}
		})
	}
}
