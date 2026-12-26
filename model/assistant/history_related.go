// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// history 关键词搜索顺带查的另外三路：长期记忆、人物画像、笔记本。以前这是单独的
// recall 工具（并发查聊天记录加这三路），可它查聊天那一路就是在调 chat_history 的关键词
// 搜索，模型常常 recall 一遍、再用 chat 把同一个词搜一遍（生产 12-05～12-07 用到 recall
// 的 22 条消息里有 5 条这样），还得在两个动作之间二选一。现在只有 history 一个入口，
// 关键词搜索的结果里带上 related。
const (
	historyRelatedPerSource = 3
	historyRelatedTimeout   = 4 * time.Second
	recallMemorySnippetMax  = 220
	recallNotebookBodyMax   = 220
	recallMemoryCandidates  = 48
	recallNotebookLimit     = 200
)

// historyRelatedLookup 按关键词和人查记忆、画像和笔记本。
type historyRelatedLookup struct {
	runtime            *Runtime
	event              MessageEvent
	mixed, currentOnly bool
}

type recallMemoryHit struct {
	Kind    string `json:"kind"`
	Entity  string `json:"entity,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Subject string `json:"subject,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Time    string `json:"time,omitempty"`
	Content string `json:"content"`
}

type recallProfileHit struct {
	UserID   string   `json:"user_id"`
	Name     string   `json:"name,omitempty"`
	Portrait []string `json:"portrait,omitempty"`
}

type recallNotebookHit struct {
	Title   string   `json:"title"`
	Aliases []string `json:"aliases,omitempty"`
	Content string   `json:"content"`
	// notInjected 标记当事人不在场、没有自动注入的待办（见 dropAbsentTodos）：
	// 触发词虽然出现在当前消息里，模型并没有看到它。
	notInjected bool
}

// historyRelated 是关键词搜索结果里的 related 字段。
type historyRelated struct {
	Memories []recallMemoryHit   `json:"memories,omitempty"`
	Profiles []recallProfileHit  `json:"profiles,omitempty"`
	Notebook []recallNotebookHit `json:"notebook,omitempty"`
	Note     string              `json:"note,omitempty"`
}

// lookup 三路并发查，都没命中时返回 nil。user 是发送者条件（账号或昵称），
// resolvedUsers 是聊天检索从昵称反解出的账号，画像顺带用上。
func (t *historyRelatedLookup) lookup(ctx context.Context, query, user string, resolvedUsers []string) *historyRelated {
	query, user = strings.TrimSpace(query), strings.TrimSpace(user)
	if t == nil || t.runtime == nil || (query == "" && user == "") {
		return nil
	}
	subCtx, cancel := context.WithTimeout(ctx, historyRelatedTimeout)
	defer cancel()
	crossGroup := boolValue(t.runtime.effectiveConfigForEvent(t.event).CrossGroupMemoryEnabled, false)
	var (
		wg       sync.WaitGroup
		related  historyRelated
		notebook []recallNotebookHit
	)
	wg.Add(3)
	go func() {
		defer recoverGoroutinePanic("history_related_memories")
		defer wg.Done()
		related.Memories = t.recallMemories(subCtx, query, user, historyRelatedPerSource, crossGroup)
	}()
	go func() {
		defer recoverGoroutinePanic("history_related_profiles")
		defer wg.Done()
		// 没指定人时不查画像：recallProfiles 这时会退回当前说话人，每次搜词都附上自己的画像。
		if user != "" || len(resolvedUsers) > 0 {
			related.Profiles = t.recallProfiles(subCtx, query, user, resolvedUsers)
		}
	}()
	go func() {
		defer recoverGoroutinePanic("history_related_notebook")
		defer wg.Done()
		notebook = t.recallNotebook(subCtx, query, user, historyRelatedPerSource*2)
	}()
	wg.Wait()
	related.Notebook = t.notInjectedNotebook(notebook)
	if len(related.Memories) == 0 && len(related.Profiles) == 0 && len(related.Notebook) == 0 {
		return nil
	}
	related.Note = "关键词顺带命中的长期记忆、人物画像和笔记本，各最多 " + itoa(historyRelatedPerSource) + " 条；记忆是后台提炼的摘要，可能过时，原话以聊天记录为准。"
	return &related
}

// notInjectedNotebook 去掉当前消息已经自动带进上下文的笔记本条目：笔记本按当前消息里
// 出现的词条自动注入，标题或别名出现在当前消息里的那几条模型已经看到了。
func (t *historyRelatedLookup) notInjectedNotebook(hits []recallNotebookHit) []recallNotebookHit {
	text := strings.ToLower(memoryRetrievalText(t.event, inboundEventPlainText(t.event)))
	out := make([]recallNotebookHit, 0, min(len(hits), historyRelatedPerSource))
	for _, hit := range hits {
		injected := false
		for _, name := range append([]string{hit.Title}, hit.Aliases...) {
			if hit.notInjected {
				break
			}
			if name = strings.ToLower(strings.TrimSpace(name)); name != "" && text != "" && strings.Contains(text, name) {
				injected = true
				break
			}
		}
		if injected {
			continue
		}
		out = append(out, hit)
		if len(out) >= historyRelatedPerSource {
			break
		}
	}
	return out
}

func (t *historyRelatedLookup) recallMemories(ctx context.Context, query, user string, limit int, crossGroup bool) []recallMemoryHit {
	t.runtime.mu.RLock()
	store := t.runtime.structuredMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return nil
	}
	combined := strings.TrimSpace(strings.TrimSpace(user) + " " + strings.TrimSpace(query))
	if combined == "" {
		return nil
	}
	q := t.runtime.memoryQueryForEvent(ctx, t.event, combined, recallMemoryCandidates)
	if t.currentOnly {
		q.CurrentSessionOnly, q.CrossGroup, q.CrossPlatformGroupPrefixes, q.CrossPlatformProfiles = true, false, nil, nil
	}
	q.ExcludeKinds = nil
	q.IncludeCrossGroupThread = true
	if terms := structuredMemorySearchTerms(combined, 16); len(terms) > 0 {
		q.SearchTerms = terms
	}
	items, err := store.ListStructuredMemories(ctx, q)
	if err != nil {
		return nil
	}
	if crossGroup && (q.CrossGroup || len(q.CrossPlatformProfiles) > 0) {
		sharedQ := q
		sharedQ.SharedPublicOnly = true
		sharedQ.MaxCandidates = sharedPublicMemoryLoadLimit
		if shared, sharedErr := store.ListStructuredMemories(ctx, sharedQ); sharedErr == nil && len(shared) > 0 {
			items = mergeRetrievedMemoryCandidates(items, shared)
		}
	}
	if len(items) == 0 {
		return nil
	}
	analysis := analyzeStructuredMemoryQuery(combined)
	userLower := strings.ToLower(strings.TrimSpace(user))
	queryTerms := structuredMemorySearchTerms(combined, 12)
	type scored struct {
		item  StructuredMemoryItem
		score float64
	}
	var ranked []scored
	for _, item := range items {
		if item.Sensitive {
			continue
		}
		lexical, _, exact := structuredMemoryLexicalScore(item, analysis, nil, len(items))
		bonus := 0.0
		if exact != "" {
			bonus += 0.4
		}
		if userLower != "" && (strings.EqualFold(strings.TrimSpace(item.SubjectUserID), userLower) ||
			strings.Contains(strings.ToLower(item.SubjectName), userLower) ||
			strings.Contains(strings.ToLower(item.Entity), userLower) ||
			strings.Contains(strings.ToLower(item.Content), userLower)) {
			bonus += 0.45
		}
		if hit := memoryCueDirectTermHit(item, queryTerms); hit != "" {
			bonus += 0.3
		}
		total := lexical + bonus + item.Importance*0.15
		if total < 0.25 {
			continue
		}
		ranked = append(ranked, scored{item: item, score: total})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].item.SourceEventTime.After(ranked[j].item.SourceEventTime)
	})

	loc := profileLocation(t.event.ProfileID)
	out := make([]recallMemoryHit, 0, min(len(ranked), limit))
	seen := map[string]bool{}
	for _, r := range ranked {
		content := TruncateNotebookText(strings.TrimSpace(r.item.Content), recallMemorySnippetMax)
		if content == "" || seen[content] {
			continue
		}
		seen[content] = true
		scope := "current"
		if sharedMemoryOrigin(r.item, t.event.ContextNamespace) != "" {
			scope = "cross_platform_" + MemoryAddressOf(r.item).Scope
		} else if r.item.SourceGroupID != "" && r.item.SourceGroupID != t.event.GroupID {
			scope = "other_group"
		}
		ts := ""
		if !r.item.SourceEventTime.IsZero() {
			ts = r.item.SourceEventTime.In(loc).Format("2006-01-02")
		}
		out = append(out, recallMemoryHit{
			Kind:    string(r.item.Kind),
			Entity:  strings.TrimSpace(r.item.Entity),
			Topic:   strings.TrimSpace(r.item.Topic),
			Subject: strings.TrimSpace(r.item.SubjectName),
			Scope:   scope,
			Time:    ts,
			Content: content,
		})
		if !t.mixed && len(out) >= limit {
			break
		}
	}
	if t.mixed {
		local, other := splitGroupResults(out, func(hit recallMemoryHit) bool { return hit.Scope == "other_group" })
		return mixGroupResults(local, other, 0, limit)
	}
	return out
}

// visibleProfileIDs 按 relationship 查画像的口径筛掉非主人看不到的人：私聊里只能看
// 自己；群里只能看本群成员（本人、被引用或在本会话近期发过言的人直接认，其他账号用群
// 成员接口核实）。画像按机器人加账号全局存，不筛的话填个账号就能读到任何人的画像。
func (t *historyRelatedLookup) visibleProfileIDs(ctx context.Context, ids []string) []string {
	if len(ids) == 0 || t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return ids
	}
	requester := strings.TrimSpace(t.event.UserID)
	groupID := strings.TrimSpace(t.event.GroupID)
	if t.event.Kind != EventKindGroup || groupID == "" {
		return slices.DeleteFunc(ids, func(id string) bool { return id != requester })
	}
	present := map[string]bool{requester: true}
	if t.event.Quoted != nil {
		present[strings.TrimSpace(t.event.Quoted.UserID)] = true
	}
	for _, id := range mentionedUserIDs(t.event.Segments) {
		present[id] = true
	}
	for _, item := range t.runtime.contextHistory(t.event) {
		present[strings.TrimSpace(item.UserID)] = true
	}
	return slices.DeleteFunc(ids, func(id string) bool {
		if present[id] {
			return false
		}
		member, err := t.runtime.getGroupMemberInfoForEvent(ctx, t.event, groupID, id)
		return err != nil || strings.TrimSpace(member.UserID) != id
	})
}

func (t *historyRelatedLookup) recallProfiles(ctx context.Context, query, user string, chatResolvedUsers []string) []recallProfileHit {
	t.runtime.mu.RLock()
	store := t.runtime.userMemory
	t.runtime.mu.RUnlock()
	if store == nil {
		return nil
	}
	var candidateIDs []string
	seen := map[string]bool{}
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		candidateIDs = append(candidateIDs, id)
	}
	if strings.EqualFold(user, "self") {
		addID(t.event.UserID)
	} else if looksLikeOpaqueOrNumericUserID(user) {
		addID(user)
	}
	// 从近期上下文里按昵称匹配目标人：先认大小写一致的，一个都没有再忽略大小写。
	if user != "" {
		userLower := strings.ToLower(user)
		var sameCase, folded []string
		for _, item := range t.runtime.contextHistory(t.event) {
			if strings.Contains(item.SenderName, user) {
				sameCase = append(sameCase, item.UserID)
			} else if strings.Contains(strings.ToLower(item.SenderName), userLower) {
				folded = append(folded, item.UserID)
			}
		}
		if len(sameCase) == 0 {
			sameCase = folded
		}
		for _, id := range sameCase {
			addID(id)
		}
	}
	for _, id := range chatResolvedUsers {
		addID(id)
	}
	// 如果没指定 user，但当前消息在问自己或引用了某人，顺手带上相关画像。
	if len(candidateIDs) == 0 {
		if t.event.Quoted != nil && strings.TrimSpace(t.event.Quoted.UserID) != "" && t.event.Quoted.UserID != t.event.SelfID {
			addID(t.event.Quoted.UserID)
		}
		addID(t.event.UserID)
	}

	candidateIDs = t.visibleProfileIDs(ctx, candidateIDs)
	out := make([]recallProfileHit, 0, min(len(candidateIDs), 4))
	for _, uid := range candidateIDs {
		if len(out) >= 4 {
			break
		}
		state, err := t.runtime.loadTargetUserMemory(ctx, store, t.event, uid)
		if err != nil || len(state.merged.Portrait) == 0 {
			continue
		}
		lines := make([]string, 0, len(state.merged.Portrait))
		for _, trait := range state.merged.Portrait {
			val := strings.TrimSpace(trait.Value)
			if val == "" {
				continue
			}
			label := strings.TrimSpace(trait.Label)
			if label == "" {
				label = PortraitFieldLabel(trait.Field)
			}
			if label != "" {
				lines = append(lines, label+"："+val)
			} else {
				lines = append(lines, val)
			}
		}
		if len(lines) == 0 {
			continue
		}
		out = append(out, recallProfileHit{
			UserID:   uid,
			Name:     strings.TrimSpace(state.merged.DisplayName),
			Portrait: lines,
		})
	}
	return out
}

func (t *historyRelatedLookup) recallNotebook(ctx context.Context, query, user string, limit int) []recallNotebookHit {
	store := t.runtime.notebookStore()
	if store == nil {
		return nil
	}
	combined := strings.TrimSpace(strings.TrimSpace(query) + " " + strings.TrimSpace(user))
	if combined == "" {
		return nil
	}
	scopes := notebookScopeKeys(t.event)
	if len(scopes) == 0 {
		return nil
	}
	entries, err := store.ListNotebookEntries(ctx, NotebookQuery{
		ScopeKeys:   scopes,
		Limit:       recallNotebookLimit,
		Now:         time.Now(),
		SharedTerms: true,
	})
	if err != nil || len(entries) == 0 {
		return nil
	}
	terms := structuredMemorySearchTerms(combined, 10)
	if len(terms) == 0 {
		terms = []string{strings.ToLower(combined)}
	}
	type scored struct {
		entry NotebookEntry
		score int
	}
	var matched []scored
	seenID := map[string]bool{}
	for _, entry := range entries {
		if seenID[entry.ID] {
			continue
		}
		seenID[entry.ID] = true
		termLower := strings.ToLower(strings.TrimSpace(entry.Term))
		meaningLower := strings.ToLower(strings.TrimSpace(entry.Meaning))
		aliasesLower := strings.ToLower(strings.Join(entry.Aliases, " "))
		score := 0
		for _, term := range terms {
			term = strings.ToLower(strings.TrimSpace(term))
			if term == "" {
				continue
			}
			if termLower == term {
				score += 6
			} else if strings.Contains(termLower, term) {
				score += 4
			}
			if strings.Contains(aliasesLower, term) {
				score += 3
			}
			if strings.Contains(meaningLower, term) {
				score += 2
			}
		}
		if score > 0 {
			matched = append(matched, scored{entry: entry, score: score})
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].score != matched[j].score {
			return matched[i].score > matched[j].score
		}
		return matched[i].entry.UpdatedAt.After(matched[j].entry.UpdatedAt)
	})
	out := make([]recallNotebookHit, 0, min(len(matched), limit))
	for _, m := range matched {
		held := len(t.runtime.dropAbsentTodos(ctx, t.event, inboundEventPlainText(t.event), []NotebookEntry{m.entry})) == 0
		out = append(out, recallNotebookHit{
			Title:       strings.TrimSpace(m.entry.Term),
			Aliases:     m.entry.Aliases,
			Content:     TruncateNotebookText(strings.TrimSpace(m.entry.Meaning), recallNotebookBodyMax),
			notInjected: held,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func looksLikeOpaqueOrNumericUserID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "u_") || strings.HasPrefix(s, "b_") {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) >= 5
}

func positiveIntValue(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, v > 0
	case int64:
		return int(v), v > 0
	case float64:
		return int(v), v >= 1
	default:
		return 0, false
	}
}
