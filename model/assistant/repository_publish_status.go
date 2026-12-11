// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const repositoryPendingDraftStatusLimit = 4

type repositoryPendingDraftStatus struct {
	DraftID      string `json:"draft_id"`
	Repository   string `json:"repository"`
	Operation    string `json:"operation"`
	Title        string `json:"title,omitempty"`
	IssueTargets []int  `json:"issue_targets,omitempty"`
}

// pendingDraftStatus gives the current reply enough information to target an
// approval. It uses local authorization data and leaves the final check to approve.
func (t *dianaGitHubTool) pendingDraftStatus(ctx context.Context) string {
	if t == nil || t.runtime == nil || t.plugin == nil || backgroundRunContext(ctx) || isBackgroundAgentRun(ctx) {
		return ""
	}
	event := t.event
	if event.Outbound || event.SenderIsBot || strings.TrimSpace(event.UserID) == "" ||
		(event.Kind != EventKindPrivate && (event.Kind != EventKindGroup || strings.TrimSpace(event.GroupID) == "")) {
		return ""
	}
	if strings.TrimSpace(event.Platform) == "" || t.runtime.eventProfileID(event) == "" {
		return ""
	}
	scope := t.draftScope()
	now := t.runtime.clock()
	cutoff := now.Add(-repositoryIssueRecentDraftWindow)
	loadCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	drafts, err := t.plugin.listDrafts(loadCtx, scope, "pending")
	if err != nil || len(drafts) == 0 {
		return ""
	}

	owner := t.runtime.effectiveConfigForEvent(event).IsOwnerEvent(event)
	role := func() GroupRole { return NormalizeGroupRole(event.SenderRole) }
	var recentCreated []repositoryIssueDraft
	checkedCreated := false
	entries := make([]repositoryPendingDraftStatus, 0, repositoryPendingDraftStatusLimit)
	for _, draft := range drafts {
		if draft.Status != "pending" || draft.GroupID != scope || draft.Platform != event.Platform || draft.ProfileID != event.ProfileID ||
			!draft.ExpiresAtOrDefault().After(now) ||
			draft.UpdatedAt.Before(cutoff) || (draft.RequestMessageID != "" && draft.RequestMessageID == event.MessageID) ||
			(event.Time > 0 && draft.CreatedAt.Unix() > event.Time) || !t.confirmsDraft(draft) {
			continue
		}
		if allowed, _, _ := repositoryPublishEventCanApprove(event, draft.Repository, owner, t.settings, role); !allowed {
			continue
		}
		if code, _ := t.validateWriteAccess(draft.Repository, owner); code != "" {
			continue
		}
		operation := repositoryIssueDraftOperation(draft)
		if operation == "star" && (!owner || !t.settings.Bool(repositoryPublishSettingStarEnabled, false)) {
			continue
		}
		if operation == "create" && !boolInput(draft.Input, "allow_duplicate") {
			if !checkedCreated {
				checkedCreated = true
				recentCreated, err = t.plugin.listDrafts(loadCtx, scope, "created")
			}
			if err != nil || repositoryDraftAlreadySubmitted(draft, recentCreated, cutoff) {
				continue
			}
		}
		title, _ := sanitizeRepositoryIssueText(configToolString(draft.Input, "title"), 100, true)
		numbers, _, _ := repositoryIssueNumbers(draft.Input)
		entries = append(entries, repositoryPendingDraftStatus{
			DraftID: draft.ID, Repository: draft.Repository, Operation: operation, Title: title, IssueTargets: numbers,
		})
		if len(entries) == repositoryPendingDraftStatusLimit {
			break
		}
	}
	if len(entries) == 0 {
		return ""
	}
	data, _ := json.Marshal(entries)
	return "当前会话近期可审批的 GitHub 草稿。仅当最新用户消息结合对话明确指向某份 GitHub 草稿并同意提交时，才用该 draft_id 调用 github approve。ID 仅供工具调用。草稿身份不明确时先查 list_drafts，仍有歧义再问用户。\n" + string(data)
}

// repositoryDraftAlreadySubmitted drops an older pending copy after the same
// requester's issue was published using a newer draft.
func repositoryDraftAlreadySubmitted(draft repositoryIssueDraft, created []repositoryIssueDraft, cutoff time.Time) bool {
	title := repositoryIssueDraftTitleKey(configToolString(draft.Input, "title"))
	for _, item := range created {
		if item.Status == "created" && item.IssueNumber > 0 &&
			item.GroupID == draft.GroupID && item.Platform == draft.Platform && item.ProfileID == draft.ProfileID &&
			repositoryIssueDraftOperation(item) == "create" && strings.EqualFold(item.Repository, draft.Repository) &&
			item.RequesterID == draft.RequesterID && item.CreatedAt.After(draft.CreatedAt) &&
			item.UpdatedAt.After(draft.UpdatedAt) && !item.UpdatedAt.Before(cutoff) &&
			repositoryIssueDraftTitleKey(configToolString(item.Input, "title")) == title {
			return true
		}
	}
	return false
}
