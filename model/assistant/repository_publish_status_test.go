// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRepositoryPendingDraftStatusProjectsOnlyActionableDrafts(t *testing.T) {
	github := newRepositoryPublishTestGitHub()
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	tool := repositoryPublishTestTool(server, "直接发", nil)
	now := time.Now()
	tool.runtime.now = func() time.Time { return now }
	tool.event = MessageEvent{
		Kind: EventKindGroup, ProfileID: "bot", Platform: PlatformOneBotV11, GroupID: "room", UserID: "approver",
		SenderRole: "admin", Time: now.Unix(), MessageID: "approval", RawMessage: "直接发",
	}
	tool.settings[repositoryPublishSettingManagerGroups] = "room=acme/demo#group_admin"
	base := repositoryIssueDraft{
		ID: "original", Platform: PlatformOneBotV11, ProfileID: "bot", GroupID: "room", Repository: "acme/demo",
		Operation: "update", RequestMessageID: "proposal", RequesterID: "proposer", Status: "pending",
		CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		Input: map[string]any{"title": "预览过的标题", "number": 17, "body": "private body", "request_text": "修改标题"},
	}
	tool.plugin.drafts[base.ID] = base
	for _, variation := range []struct {
		id     string
		change func(*repositoryIssueDraft)
	}{
		{"different-platform", func(d *repositoryIssueDraft) { d.Platform = PlatformTelegram }},
		{"different-profile", func(d *repositoryIssueDraft) { d.ProfileID = "other" }},
		{"different-room", func(d *repositoryIssueDraft) { d.GroupID = "other" }},
		{"different-repository", func(d *repositoryIssueDraft) { d.Repository = "acme/other" }},
		{"different-message", func(d *repositoryIssueDraft) { d.RequestMessageID = tool.event.MessageID }},
		{"later-draft", func(d *repositoryIssueDraft) { d.CreatedAt = now.Add(time.Minute) }},
		{"expired", func(d *repositoryIssueDraft) { d.ExpiresAt = now }},
		{"cancelled", func(d *repositoryIssueDraft) { d.Status = "cancelled" }},
	} {
		draft := base
		draft.ID = variation.id
		variation.change(&draft)
		tool.plugin.drafts[draft.ID] = draft
	}
	status := tool.pendingDraftStatus(context.Background())
	entries := readRepositoryPendingDraftStatus(t, status)
	if len(entries) != 1 || entries[0].DraftID != base.ID || entries[0].Repository != base.Repository ||
		entries[0].Title != "预览过的标题" || len(entries[0].IssueTargets) != 1 || entries[0].IssueTargets[0] != 17 {
		t.Fatalf("wrong pending projection: %#v", entries)
	}
	if strings.Contains(status, "private body") || strings.Contains(status, "修改标题") || strings.Contains(status, "proposer") {
		t.Fatalf("status included body, source text or proposer: %s", status)
	}
	if status := tool.pendingDraftStatus(context.WithValue(context.Background(), scheduledQueryRunContextKey{}, true)); status != "" {
		t.Fatalf("background received an approval candidate: %s", status)
	}
	tool.event.SenderRole = "member"
	if status := tool.pendingDraftStatus(context.Background()); status != "" {
		t.Fatalf("member received an admin approval candidate: %s", status)
	}
	if len(github.requests) != 0 {
		t.Fatalf("pending projection called GitHub: %#v", github.requests)
	}
}

func TestRepositoryPendingDraftStatusDropsSupersededCopy(t *testing.T) {
	github := newRepositoryPublishTestGitHub()
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	tool := repositoryPublishTestTool(server, "直接发", nil)
	now := time.Now()
	tool.runtime.now = func() time.Time { return now }
	tool.event.ProfileID, tool.event.Platform = "bot", PlatformOneBotV11
	base := repositoryIssueDraft{
		ID: "stale", Platform: tool.event.Platform, ProfileID: "bot", GroupID: "private:owner", Repository: "acme/demo",
		Operation: "create", RequestMessageID: "proposal", RequesterID: "owner", Status: "pending",
		CreatedAt: now.Add(-3 * time.Minute), UpdatedAt: now.Add(-3 * time.Minute), ExpiresAt: now.Add(time.Hour),
		Input: map[string]any{"title": "收藏列表排序", "request_text": "提个 issue"},
	}
	created := base
	created.ID, created.Status, created.IssueNumber = "submitted", "created", 42
	created.CreatedAt, created.UpdatedAt = now.Add(-2*time.Minute), now.Add(-time.Minute)
	later := base
	later.ID = "later"
	later.CreatedAt, later.UpdatedAt = now.Add(-20*time.Second), now.Add(-20*time.Second)
	tool.plugin.drafts[base.ID] = base
	tool.plugin.drafts[created.ID] = created
	tool.plugin.drafts[later.ID] = later
	entries := readRepositoryPendingDraftStatus(t, tool.pendingDraftStatus(context.Background()))
	if len(entries) != 1 || entries[0].DraftID != later.ID {
		t.Fatalf("wrong pending projection following duplicate submission: %#v", entries)
	}
}

func readRepositoryPendingDraftStatus(t *testing.T, status string) []repositoryPendingDraftStatus {
	t.Helper()
	_, data, _ := strings.Cut(status, "\n")
	var entries []repositoryPendingDraftStatus
	if err := json.Unmarshal([]byte(data), &entries); err != nil {
		t.Fatalf("bad pending status %q: %v", status, err)
	}
	return entries
}
