// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "context"

// 群聊默认只混入同一机器人下的可见群。显式 all 另有主人的私聊、跨机器人权限。
const chatHistoryScopeMixed = "mixed"

// 前 n 条里其他群合计约占 30%，半条时优先本群。按全局位置交错，缩页和换页都不重置比例。
func otherGroupSlot(offset int) bool {
	i := offset % 10
	return ((i+1)*3+4)/10 > (i*3+4)/10
}

func mixGroupResults[T any](local, other []T, offset, limit int) []T {
	n := min(limit, len(local)+len(other))
	out := make([]T, 0, n)
	for len(out) < n {
		if len(local) == 0 || len(other) > 0 && otherGroupSlot(offset+len(out)) {
			out = append(out, other[0])
			other = other[1:]
		} else {
			out = append(out, local[0])
			local = local[1:]
		}
	}
	return out
}

func splitGroupResults[T any](items []T, isOther func(T) bool) (local, other []T) {
	for _, item := range items {
		if isOther(item) {
			other = append(other, item)
		} else {
			local = append(local, item)
		}
	}
	return local, other
}

// 两边各取最多一页，防止活跃群占满数据库的候选窗口。两路分别记实际已读条数，
// 包括一边耗尽后由另一边补的条目。语义候选在各自范围内融合再混排。
func (t *dianaChatHistoryTool) mixedGroupSearch(ctx context.Context, store MessageHistorySearchStore, q MessageHistorySearchQuery, page historySearchCursor, view crossGroupView) ([]MessageEvent, int, error) {
	current := q
	current.CrossSession, current.Sessions = false, nil
	current.Offset = page.Offset - page.OtherOffset
	local, total, err := store.SearchMessageEvents(ctx, current)
	if err != nil {
		return nil, 0, err
	}
	canReadOthers := !view.restricted || len(view.sessions) > 0
	var other []MessageEvent
	if canReadOthers {
		q.ExcludeSession, q.Sessions, q.Offset = q.Session, view.sessions, page.OtherOffset
		hits, count, err := store.SearchMessageEvents(ctx, q)
		if err != nil {
			return nil, 0, err
		}
		other = hits
		total += count
	}
	if q.Sort == "relevance" {
		semantic := t.runtime.semanticSearchEvents(ctx, t.event, q.Text, MessageHistoryVectorQuery{
			FromTime: q.FromTime, ThroughTime: q.ThroughTime, CrossSession: canReadOthers, Sessions: view.searchSessions(q.Session),
		})
		var here, elsewhere []MessageEvent
		for _, hit := range semantic {
			if hit.Kind != EventKindGroup || hit.GroupID == "" || hit.ContextNamespace != t.event.ContextNamespace ||
				len(q.SenderUserIDs) > 0 && !containsTrimmed(q.SenderUserIDs, hit.UserID) {
				continue
			}
			if hit.GroupID == t.event.GroupID {
				here = append(here, hit)
			} else if view.allowsSession(sessionKey(hit)) {
				elsewhere = append(elsewhere, hit)
			}
		}
		local = mergeSearchResultsRRF(local, here, q.Limit)
		local = t.expandSemanticConversationWindows(ctx, local, here, q.FromTime, q.ThroughTime, q.SenderUserIDs, false, q.Limit)
		other = mergeSearchResultsRRF(other, elsewhere, q.Limit)
	}
	out := mixGroupResults(local, other, page.Offset, q.Limit)
	return out, max(total, len(out)), nil
}
